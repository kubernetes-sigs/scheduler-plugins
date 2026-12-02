/*
Copyright The Kubernetes Authors.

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

package noderesourcetopology

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2/helper/numanode"
	"github.com/k8stopologyawareschedwg/numaplacement"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	fwk "k8s.io/kube-scheduler/framework"
	podutil "k8s.io/kubernetes/pkg/api/v1/pod"
	kubeletconfig "k8s.io/kubernetes/pkg/kubelet/apis/config"
	"k8s.io/kubernetes/pkg/scheduler/framework"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	nrtcache "sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/cache"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/nodeconfig"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
	tu "sigs.k8s.io/scheduler-plugins/test/util"
)

// overReserveStubCache is a minimal cache.Interface for Filter preemption tests.
// It injects NRT and pre-decoded placement as OverReserve would expose after flush,
// without exercising the OverReserve implementation (see cache/overreserve_test.go).
type overReserveStubCache struct {
	nrt               *topologyv1alpha2.NodeResourceTopology
	numaPlacement     *numaplacement.EncodedInfo
	maybeOverReserved []string
}

func (c *overReserveStubCache) GetCachedNRTCopy(_ context.Context, _ string, _ *v1.Pod) (*topologyv1alpha2.NodeResourceTopology, nrtcache.CachedNRTInfo) {
	if c.nrt == nil {
		return nil, nrtcache.CachedNRTInfo{Fresh: true}
	}
	return c.nrt.DeepCopy(), nrtcache.CachedNRTInfo{Fresh: true, Generation: 1}
}

func (c *overReserveStubCache) GetCachedNUMAPlacementInfo(_ context.Context, _ string) *numaplacement.EncodedInfo {
	return c.numaPlacement
}

func (c *overReserveStubCache) NodeMaybeOverReserved(nodeName string, _ *v1.Pod) {
	c.maybeOverReserved = append(c.maybeOverReserved, nodeName)
}

func (c *overReserveStubCache) NodeHasForeignPods(string, *v1.Pod)     {}
func (c *overReserveStubCache) ReserveNodeResources(string, *v1.Pod)   {}
func (c *overReserveStubCache) UnreserveNodeResources(string, *v1.Pod) {}
func (c *overReserveStubCache) PostBind(string, *v1.Pod)               {}
func (c *overReserveStubCache) Close()                                 {}

type passthroughTestPodLister struct {
	pods []*v1.Pod
}

func (p passthroughTestPodLister) List(_ logr.Logger, _ labels.Selector) ([]*v1.Pod, error) {
	return p.pods, nil
}

func (p passthroughTestPodLister) ListByNode(_ logr.Logger, nodeName string) ([]*v1.Pod, error) {
	var out []*v1.Pod
	for _, pod := range p.pods {
		if pod.Spec.NodeName == nodeName {
			out = append(out, pod)
		}
	}
	return out, nil
}

func makePodWithQoS(namespace, name, containerName string, qos v1.PodQOSClass, cpu int64, memory string) *v1.Pod {
	p := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
		Spec: v1.PodSpec{
			Containers: []v1.Container{{
				Name: containerName,
			}},
		},
	}
	if qos == v1.PodQOSBestEffort {
		return p
	}

	req := v1.ResourceList{
		v1.ResourceCPU:    *resource.NewQuantity(cpu, resource.DecimalSI),
		v1.ResourceMemory: resource.MustParse(memory),
	}
	switch qos {
	case v1.PodQOSGuaranteed:
		p.Spec.Containers[0].Resources = v1.ResourceRequirements{
			Requests: req,
			Limits:   req,
		}
	case v1.PodQOSBurstable:
		p.Spec.Containers[0].Resources = v1.ResourceRequirements{
			Requests: req,
		}
	}
	return p
}

func makeBestEffortPod(namespace, name, containerName string) *v1.Pod {
	return makePodWithQoS(namespace, name, containerName, v1.PodQOSBestEffort, 0, "0")
}

func makeGuaranteedPod(namespace, name, containerName string, cpu int64, memory string) *v1.Pod {
	return makePodWithQoS(namespace, name, containerName, v1.PodQOSGuaranteed, cpu, memory)
}

func makeTopologyResInfoWithAllocatable(name, capacity, available string) topologyv1alpha2.ResourceInfo {
	qty := resource.MustParse(capacity)
	return topologyv1alpha2.ResourceInfo{
		Name:        name,
		Capacity:    qty,
		Allocatable: qty,
		Available:   resource.MustParse(available),
	}
}

func makePreemptionNRT(nodeName string) *topologyv1alpha2.NodeResourceTopology {
	return &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta:       metav1.ObjectMeta{Name: nodeName},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					makeTopologyResInfoWithAllocatable(cpu, "4", "0"),
					makeTopologyResInfoWithAllocatable(memory, "8Gi", "7Gi"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					makeTopologyResInfoWithAllocatable(cpu, "4", "2"),
					makeTopologyResInfoWithAllocatable(memory, "8Gi", "8Gi"),
				},
			},
		},
	}
}

func makeNodeFromNRT(nrt *topologyv1alpha2.NodeResourceTopology) *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: nrt.Name},
		Status: v1.NodeStatus{
			Capacity:    makeResourceListFromZones(nrt.Zones),
			Allocatable: makeResourceListFromZones(nrt.Zones),
		},
	}
}

func makeEncodedInfoForPod(pod *v1.Pod, numaNode int) *numaplacement.EncodedInfo {
	affinities := make([]numaplacement.ContainerAffinity, 0, len(pod.Spec.Containers))
	for container := range podutil.ContainerIter(&pod.Spec, podutil.Containers) {
		affinities = append(affinities, numaplacement.ContainerAffinity{
			ID: numaplacement.ContainerID{
				Namespace:     pod.Namespace,
				PodName:       pod.Name,
				ContainerName: container.Name,
			},
			NUMANode: numaNode,
		})
	}

	enc, err := numaplacement.NewEncoder(2, affinities...)
	if err != nil {
		panic(err)
	}
	payload, err := enc.Result()
	if err != nil {
		panic(err)
	}

	ids := make([]numaplacement.ContainerID, len(affinities))
	for i, affinity := range affinities {
		ids[i] = affinity.ID
	}
	dec, err := numaplacement.NewDecoder(payload, ids...)
	if err != nil {
		panic(err)
	}
	info, err := dec.Result()
	if err != nil {
		panic(err)
	}
	encoded, ok := info.(*numaplacement.EncodedInfo)
	if !ok {
		panic("unexpected numaplacement info type")
	}
	return encoded
}

func applyNUMAPlacementToNRT(t *testing.T, nrt *topologyv1alpha2.NodeResourceTopology, numNUMANodes int, affinities []numaplacement.ContainerAffinity) {
	t.Helper()

	enc, err := numaplacement.NewEncoder(numNUMANodes, affinities...)
	if err != nil {
		t.Fatalf("applyNUMAPlacementToNRT: NewEncoder: %v", err)
	}
	pl, err := enc.Result()
	if err != nil {
		t.Fatalf("applyNUMAPlacementToNRT: encoder Result: %v", err)
	}

	metaAttr := topologyv1alpha2.AttributeInfo{
		Name:  numaplacement.AttributeMetadata,
		Value: pl.PackMetadata(),
	}
	replaced := false
	for i, attr := range nrt.Attributes {
		if attr.Name == numaplacement.AttributeMetadata {
			nrt.Attributes[i] = metaAttr
			replaced = true
			break
		}
	}
	if !replaced {
		nrt.Attributes = append(nrt.Attributes, metaAttr)
	}

	for i, zone := range nrt.Zones {
		numaID, err := numanode.NameToID(zone.Name)
		if err != nil {
			continue
		}
		vector, ok := pl.Vectors[numaID]
		if !ok {
			var filtered []topologyv1alpha2.AttributeInfo
			for _, attr := range nrt.Zones[i].Attributes {
				if attr.Name != numaplacement.AttributeVector {
					filtered = append(filtered, attr)
				}
			}
			nrt.Zones[i].Attributes = filtered
			continue
		}
		vectorAttr := topologyv1alpha2.AttributeInfo{Name: numaplacement.AttributeVector, Value: vector}
		attrReplaced := false
		for j, attr := range nrt.Zones[i].Attributes {
			if attr.Name == numaplacement.AttributeVector {
				nrt.Zones[i].Attributes[j] = vectorAttr
				attrReplaced = true
				break
			}
		}
		if !attrReplaced {
			nrt.Zones[i].Attributes = append(nrt.Zones[i].Attributes, vectorAttr)
		}
	}
}

func cycleStateWithVictims(t *testing.T, victims ...*v1.Pod) fwk.CycleState {
	t.Helper()
	tm := &TopologyMatch{}
	cycleState := framework.NewCycleState()
	if _, status := tm.PreFilter(context.Background(), cycleState, nil, nil); !status.IsSuccess() {
		t.Fatalf("PreFilter failed: %v", status)
	}
	for _, victim := range victims {
		if status := tm.RemovePod(context.Background(), cycleState, nil, makeTestPodInfo(victim), nil); !status.IsSuccess() {
			t.Fatalf("RemovePod failed for %s/%s: %v", victim.Namespace, victim.Name, status)
		}
	}
	return cycleState
}

func TestFilter_PreemptionFlow(t *testing.T) {
	const nodeName = "node-preempt"

	nrt := makePreemptionNRT(nodeName)
	node := makeNodeFromNRT(nrt)
	victim := makeGuaranteedPod("default", "victim", containerName, 4, "1Gi")
	numaPlacement := makeEncodedInfoForPod(victim, 0)

	preemptor := makeGuaranteedPod("default", "preemptor", containerName, 4, "1Gi")

	nodeInfo := framework.NewNodeInfo()
	nodeInfo.SetNode(node)

	t.Run("OverReserve_stub", func(t *testing.T) {
		t.Run("without preemption (default mode) pod remains unschedulable", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionDisabled}

			status := tm.Filter(context.Background(), framework.NewCycleState(), preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable without preemption, got %v", status)
			}
			if len(cache.maybeOverReserved) != 1 || cache.maybeOverReserved[0] != nodeName {
				t.Fatalf("expected node marked over-reserved, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("without preemption victims (default mode) pod is unschedulable", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}

			status := tm.Filter(context.Background(), framework.NewCycleState(), preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable without preemption, got %v", status)
			}
			if len(cache.maybeOverReserved) != 1 || cache.maybeOverReserved[0] != nodeName {
				t.Fatalf("expected node marked over-reserved, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("victim eviction makes node schedulable", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			cycleState := cycleStateWithVictims(t, victim)

			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, nil) {
				t.Fatalf("expected schedulable with victim eviction, got %v", status)
			}
			if len(cache.maybeOverReserved) != 0 {
				t.Fatalf("preemption flow must not mark node over-reserved, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("victims without NUMA placement info preserve the normal Filter behavior - no preemption effect", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			cycleState := cycleStateWithVictims(t, victim)

			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable without NUMA placement info, got %v", status)
			}
		})

		t.Run("preemption mode is disabled, preserve the normal Filter behavior even if eviction seems like a solution - no preemption effect", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionDisabled}
			cycleState := cycleStateWithVictims(t, victim)

			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable without NUMA placement info, got %v", status)
			}
		})

		t.Run("preemption with eviction simulation failure results in unschedulable", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			victim2 := makeGuaranteedPod("ns-2", "victim2", containerName, 4, "1Gi")
			cycleState := cycleStateWithVictims(t, victim2)

			tooLarge := makeGuaranteedPod("default", "preemptor", containerName, 4, "1Gi")
			status := tm.Filter(context.Background(), cycleState, tooLarge, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "eviction simulation in NRT is not possible: missing NUMA mapping")) {
				t.Fatalf("expected unschedulable preemptor, got %v", status)
			}
			if len(cache.maybeOverReserved) == 0 || cache.maybeOverReserved[0] != nodeName {
				t.Fatalf("preemption flow must mark node over-reserved on failure, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("preemption with only non-exclusive victims continues filtering without resync", func(t *testing.T) {
			nonExclusive0 := makeBestEffortPod("default", "non-exclusive-0", containerName)
			nonExclusive1 := makeBestEffortPod("default", "non-exclusive-1", containerName)
			placedPod := makeGuaranteedPod("default", "placed-pod", containerName, 2, "512Mi")
			placementForOtherPod := makeEncodedInfoForPod(placedPod, 0)

			cache := &overReserveStubCache{nrt: nrt, numaPlacement: placementForOtherPod}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			cycleState := cycleStateWithVictims(t, nonExclusive0, nonExclusive1)

			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable preemptor, got %v", status)
			}
			if len(cache.maybeOverReserved) != 0 {
				t.Fatalf("preemption with only non-exclusive victims must not mark node over-reserved, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("preemption with mixed victims fails eviction simulation and triggers resync", func(t *testing.T) {
			nonExclusive0 := makeBestEffortPod("default", "non-exclusive-0", containerName)
			nonExclusive1 := makeBestEffortPod("default", "non-exclusive-1", containerName)
			exclusiveVictim := makeGuaranteedPod("default", "exclusive-victim", containerName, 4, "1Gi")
			placedPod := makeGuaranteedPod("default", "placed-pod", containerName, 2, "512Mi")
			placementForOtherPod := makeEncodedInfoForPod(placedPod, 0)

			cache := &overReserveStubCache{nrt: nrt, numaPlacement: placementForOtherPod}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			cycleState := cycleStateWithVictims(t, nonExclusive0, nonExclusive1, exclusiveVictim)

			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "eviction simulation in NRT is not possible: missing NUMA mapping")) {
				t.Fatalf("expected unschedulable preemptor, got %v", status)
			}
			if len(cache.maybeOverReserved) != 1 || cache.maybeOverReserved[0] != nodeName {
				t.Fatalf("preemption flow must mark node over-reserved on eviction simulation failure, got %v", cache.maybeOverReserved)
			}
		})

		t.Run("preemption with unschedulable result skips over-reserve marking", func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}
			cycleState := cycleStateWithVictims(t, victim)

			tooLarge := makeGuaranteedPod("default", "too-large", containerName, 8, "1Gi")
			status := tm.Filter(context.Background(), cycleState, tooLarge, nodeInfo)
			if !quasiEqualStatus(status, fwk.NewStatus(fwk.Unschedulable, "cannot align container")) {
				t.Fatalf("expected unschedulable preemptor, got %v", status)
			}
			if len(cache.maybeOverReserved) != 0 {
				t.Fatalf("preemption flow must not mark node over-reserved on failure, got %v", cache.maybeOverReserved)
			}
		})
	})

	t.Run("Passthrough", func(t *testing.T) {
		nrtPassthrough := makePreemptionNRT(nodeName)
		nrtPassthrough.Attributes = append(nrtPassthrough.Attributes, topologyv1alpha2.AttributeInfo{
			Name:  nodeconfig.AttributePolicy,
			Value: kubeletconfig.SingleNumaNodeTopologyManagerPolicy,
		})

		victimOnNode := makeGuaranteedPod("default", "victim", containerName, 4, "1Gi")
		victimOnNode.Spec.NodeName = nodeName
		applyNUMAPlacementToNRT(t, nrtPassthrough, 2, []numaplacement.ContainerAffinity{{
			ID: numaplacement.ContainerID{
				Namespace:     victimOnNode.Namespace,
				PodName:       victimOnNode.Name,
				ContainerName: victimOnNode.Spec.Containers[0].Name,
			},
			NUMANode: 0,
		}})

		fakeClient, err := tu.NewFakeClient(nrtPassthrough.DeepCopy())
		if err != nil {
			t.Fatal(err)
		}

		var _ podprovider.Lister = passthroughTestPodLister{pods: []*v1.Pod{victimOnNode}}
		cache := nrtcache.NewPassthrough(testr.New(t), fakeClient, passthroughTestPodLister{pods: []*v1.Pod{victimOnNode}}, apiconfig.PreemptionEnabled)
		tm := TopologyMatch{nrtCache: cache, preemptionMode: apiconfig.PreemptionEnabled}

		t.Run("victim eviction makes node schedulable", func(t *testing.T) {
			cycleState := cycleStateWithVictims(t, victimOnNode)
			status := tm.Filter(context.Background(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, nil) {
				t.Fatalf("expected schedulable with passthrough placement decode, got %v", status)
			}
		})
	})
}

func TestGetVictimPods(t *testing.T) {
	victim := makeGuaranteedPod("default", "victim", containerName, 1, "1Gi")
	cycleState := cycleStateWithVictims(t, victim)

	got, err := getVictimPods(cycleState, apiconfig.PreemptionEnabled)
	if err != nil {
		t.Fatalf("getVictimPods failed: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 victim, got %d", len(got))
	}
	if got[0].Name != victim.Name || got[0].Namespace != victim.Namespace {
		t.Fatalf("unexpected victim: %+v", got[0])
	}
}
