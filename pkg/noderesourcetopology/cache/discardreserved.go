/*
Copyright 2023 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cache

import (
	"context"
	"fmt"
	"sync"

	"github.com/go-logr/logr"
	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/numaplacement"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/logging"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
)

// DiscardReserved is intended to solve similiar problem as Overreserve Cache,
// which is to minimize amount of incorrect scheduling decisions based on stale NRT data.
// Unfortunately Overreserve cache only works for single-numa-node Topology Manager policy.
// Dis tries to minimize amount of Admission Errors and non-optimal placement
// when NodeResourceTopologyMatch plugin is used to schedule PODs requesting resources from multiple NUMA domains.
// There are scenarios where using DiscardReserved won't mitigate drawbacks of using Passthrough cache.
// NRT update is expected once PostBind triggers, but there's no guarantee about when this will happen.
// In cases like:
// - NFD(or any other component that advertises NRT) can be nonfunctional
// - network can be slow
// - Pod being scheduled after PostBind trigger and before NRT update
// in those cases DiscardReserved cache will act same as Passthrough cache

// discardReservedPlacementEntry caches decoded numaplacement for one node at one NRT resourceVersion.
// placement is nil only before the first successful decode attempt for that entry.
type discardReservedPlacementEntry struct {
	nrtResourceVersion string
	placement          *numaplacement.EncodedInfo
}

type DiscardReserved struct {
	rMutex         sync.RWMutex
	reservationMap map[string]map[types.UID]bool // Key is NodeName, value is Pod UID : reserved status
	client         ctrlclient.Client
	podLister      podprovider.Lister
	preemptionMode apiconfig.PreemptionMode
	lh             logr.Logger

	placementMu     sync.Mutex
	placementByNode map[string]discardReservedPlacementEntry
}

func NewDiscardReserved(lh logr.Logger, client ctrlclient.Client, podLister podprovider.Lister, preemptionMode apiconfig.PreemptionMode) (Interface, error) {
	if podLister == nil {
		return nil, fmt.Errorf("pod lister is nil")
	}
	return &DiscardReserved{
		client:          client,
		podLister:       podLister,
		preemptionMode:  preemptionMode,
		reservationMap:  make(map[string]map[types.UID]bool),
		lh:              lh,
		placementByNode: make(map[string]discardReservedPlacementEntry),
	}, nil
}

func (dr *DiscardReserved) GetCachedNRTCopy(ctx context.Context, nodeName string, _ *corev1.Pod) (*topologyv1alpha2.NodeResourceTopology, CachedNRTInfo) {
	dr.rMutex.RLock()
	defer dr.rMutex.RUnlock()
	if t, ok := dr.reservationMap[nodeName]; ok {
		if len(t) > 0 {
			return nil, CachedNRTInfo{}
		}
	}

	info := CachedNRTInfo{Fresh: true}
	nrt := &topologyv1alpha2.NodeResourceTopology{}
	if err := dr.client.Get(ctx, types.NamespacedName{Name: nodeName}, nrt); err != nil {
		return nil, info
	}
	dr.dropStalePlacement(nodeName, nrt.ResourceVersion)
	return nrt, info
}

func (dr *DiscardReserved) GetCachedNUMAPlacementInfo(ctx context.Context, nodeName string) *numaplacement.EncodedInfo {
	nrt := &topologyv1alpha2.NodeResourceTopology{}
	if err := dr.client.Get(ctx, types.NamespacedName{Name: nodeName}, nrt); err != nil {
		dr.lh.V(5).Error(err, "cannot get NRT for numaplacement", "node", nodeName)
		return nil
	}
	rv := nrt.ResourceVersion

	dr.placementMu.Lock()
	defer dr.placementMu.Unlock()

	if placement, ok := dr.cachedPlacementLocked(nodeName, rv); ok {
		return placement
	}

	pods, err := dr.podLister.ListByNode(dr.lh, nodeName)
	if err != nil {
		dr.lh.V(5).Error(err, "cannot list pods for numaplacement", "node", nodeName)
		return nil
	}

	nrtResources := ResourceNamesFromNRT(nrt)
	podDataList := make([]podData, 0, len(pods))
	for _, pod := range pods {
		podDataList = append(podDataList, categorizePodForPreemption(pod, nrtResources))
	}

	info := getNUMAPlacementInfo(dr.lh, *nrt, podDataList)
	dr.placementByNode[nodeName] = discardReservedPlacementEntry{
		nrtResourceVersion: rv,
		placement:          &info,
	}
	return &info
}

// dropStalePlacement drops the cached placement for a node if the resource version has changed.
func (dr *DiscardReserved) dropStalePlacement(nodeName, resourceVersion string) {
	dr.placementMu.Lock()
	defer dr.placementMu.Unlock()

	entry, ok := dr.placementByNode[nodeName]
	if !ok || entry.nrtResourceVersion == resourceVersion {
		return
	}
	delete(dr.placementByNode, nodeName)
}

// cachedPlacementLocked reports whether a decode for nodeName at resourceVersion is cached.
// Caller must hold placementMu.
func (dr *DiscardReserved) cachedPlacementLocked(nodeName, resourceVersion string) (*numaplacement.EncodedInfo, bool) {
	entry, ok := dr.placementByNode[nodeName]
	if !ok || entry.nrtResourceVersion != resourceVersion || entry.placement == nil {
		return nil, false
	}
	return entry.placement, true
}

func (dr *DiscardReserved) NodeMaybeOverReserved(nodeName string, pod *corev1.Pod) {}
func (dr *DiscardReserved) NodeHasForeignPods(nodeName string, pod *corev1.Pod)    {}

func (dr *DiscardReserved) ReserveNodeResources(nodeName string, pod *corev1.Pod) {
	dr.lh.V(5).Info("NRT Reserve", logging.KeyPod, klog.KObj(pod), logging.KeyPodUID, logging.PodUID(pod), logging.KeyNode, nodeName)
	dr.rMutex.Lock()
	defer dr.rMutex.Unlock()

	if dr.reservationMap[nodeName] == nil {
		dr.reservationMap[nodeName] = make(map[types.UID]bool)
	}
	dr.reservationMap[nodeName][pod.GetUID()] = true
}

func (dr *DiscardReserved) UnreserveNodeResources(nodeName string, pod *corev1.Pod) {
	dr.lh.V(5).Info("NRT Unreserve", logging.KeyPod, klog.KObj(pod), logging.KeyPodUID, logging.PodUID(pod), logging.KeyNode, nodeName)

	dr.removeReservationForNode(nodeName, pod)
}

// PostBind is invoked to cleanup reservationMap
func (dr *DiscardReserved) PostBind(nodeName string, pod *corev1.Pod) {
	dr.lh.V(5).Info("NRT PostBind", logging.KeyPod, klog.KObj(pod), logging.KeyPodUID, logging.PodUID(pod), logging.KeyNode, nodeName)

	dr.removeReservationForNode(nodeName, pod)
}

func (dr *DiscardReserved) Close() {}

func (dr *DiscardReserved) removeReservationForNode(nodeName string, pod *corev1.Pod) {
	dr.rMutex.Lock()
	defer dr.rMutex.Unlock()

	delete(dr.reservationMap[nodeName], pod.GetUID())
}
