/*
Copyright 2022 The Kubernetes Authors.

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
	"sync"

	"github.com/go-logr/logr"
	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/numaplacement"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
)

// passthroughPlacementEntry caches decoded numaplacement for one node at one NRT resourceVersion.
// placement is nil only before the first successful decode attempt for that entry.
type passthroughPlacementEntry struct {
	nrtResourceVersion string
	placement          *numaplacement.EncodedInfo
}

type Passthrough struct {
	client         ctrlclient.Client
	podLister      podprovider.Lister
	preemptionMode apiconfig.PreemptionMode
	lh             logr.Logger

	placementMu     sync.Mutex
	placementByNode map[string]passthroughPlacementEntry
}

func NewPassthrough(lh logr.Logger, client ctrlclient.Client, podLister podprovider.Lister, preemptionMode apiconfig.PreemptionMode) Interface {
	if preemptionMode == apiconfig.PreemptionEnabled && podLister == nil {
		lh.V(2).Info("passthrough cache: NUMA preemption enabled without pod lister; placement decode disabled")
	}
	return &Passthrough{
		client:          client,
		podLister:       podLister,
		preemptionMode:  preemptionMode,
		lh:              lh,
		placementByNode: make(map[string]passthroughPlacementEntry),
	}
}

func (pt *Passthrough) GetCachedNRTCopy(ctx context.Context, nodeName string, _ *corev1.Pod) (*topologyv1alpha2.NodeResourceTopology, CachedNRTInfo) {
	pt.lh.V(5).Info("lister for NRT plugin")
	info := CachedNRTInfo{Fresh: true}
	nrt := &topologyv1alpha2.NodeResourceTopology{}
	if err := pt.client.Get(ctx, types.NamespacedName{Name: nodeName}, nrt); err != nil {
		pt.lh.V(5).Error(err, "cannot get nrts from lister")
		return nil, info
	}
	pt.dropStalePlacement(nodeName, nrt.ResourceVersion)
	return nrt, info
}

func (pt *Passthrough) GetCachedNUMAPlacementInfo(ctx context.Context, nodeName string) *numaplacement.EncodedInfo {
	nrt := &topologyv1alpha2.NodeResourceTopology{}
	if err := pt.client.Get(ctx, types.NamespacedName{Name: nodeName}, nrt); err != nil {
		pt.lh.V(5).Error(err, "cannot get NRT for numaplacement", "node", nodeName)
		return nil
	}
	rv := nrt.ResourceVersion

	pt.placementMu.Lock()
	defer pt.placementMu.Unlock()

	if placement, ok := pt.cachedPlacementLocked(nodeName, rv); ok {
		return placement
	}

	pods, err := pt.podLister.ListByNode(pt.lh, nodeName)
	if err != nil {
		pt.lh.V(5).Error(err, "cannot list pods for numaplacement", "node", nodeName)
		return nil
	}

	nrtResources := ResourceNamesFromNRT(nrt)
	podDataList := make([]podData, 0, len(pods))
	for _, pod := range pods {
		podDataList = append(podDataList, categorizePodForPreemption(pod, nrtResources))
	}

	info := getNUMAPlacementInfo(pt.lh, *nrt, podDataList)
	pt.placementByNode[nodeName] = passthroughPlacementEntry{
		nrtResourceVersion: rv,
		placement:          &info,
	}
	return &info
}

// dropStalePlacement drops the cached placement for a node if the resource version has changed.
func (pt *Passthrough) dropStalePlacement(nodeName, resourceVersion string) {
	pt.placementMu.Lock()
	defer pt.placementMu.Unlock()

	entry, ok := pt.placementByNode[nodeName]
	if !ok || entry.nrtResourceVersion == resourceVersion {
		return
	}
	delete(pt.placementByNode, nodeName)
}

// cachedPlacementLocked reports whether a decode for nodeName at resourceVersion is cached.
// Caller must hold placementMu.
func (pt *Passthrough) cachedPlacementLocked(nodeName, resourceVersion string) (*numaplacement.EncodedInfo, bool) {
	entry, ok := pt.placementByNode[nodeName]
	if !ok || entry.nrtResourceVersion != resourceVersion || entry.placement == nil {
		return nil, false
	}
	return entry.placement, true
}

func (pt *Passthrough) NodeMaybeOverReserved(nodeName string, pod *corev1.Pod)  {}
func (pt *Passthrough) NodeHasForeignPods(nodeName string, pod *corev1.Pod)     {}
func (pt *Passthrough) ReserveNodeResources(nodeName string, pod *corev1.Pod)   {}
func (pt *Passthrough) UnreserveNodeResources(nodeName string, pod *corev1.Pod) {}
func (pt *Passthrough) PostBind(nodeName string, pod *corev1.Pod)               {}
func (pt *Passthrough) Close()                                                  {}
