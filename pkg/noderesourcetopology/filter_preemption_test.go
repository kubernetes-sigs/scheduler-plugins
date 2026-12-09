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

func TestFilterPreemption_OverReserve(t *testing.T) {
	const nodeName = "node-preempt"

	nrt := makePreemptionNRT(nodeName)
	node := makeNodeFromNRT(nrt)
	victim := makeGuaranteedPod("default", "victim", containerName, 4, "1Gi")
	numaPlacement := makeEncodedInfoForPod(victim, 0)
	victimOtherNS := makeGuaranteedPod("ns-2", "victim2", containerName, 4, "1Gi")
	nonExclusive0 := makeBestEffortPod("default", "non-exclusive-0", containerName)
	nonExclusive1 := makeBestEffortPod("default", "non-exclusive-1", containerName)
	exclusiveVictim := makeGuaranteedPod("default", "exclusive-victim", containerName, 4, "1Gi")
	placedPod := makeGuaranteedPod("default", "placed-pod", containerName, 2, "512Mi")
	placementForOtherPod := makeEncodedInfoForPod(placedPod, 0)
	preemptor := makeGuaranteedPod("default", "preemptor", containerName, 4, "1Gi")
	preemptorTooLarge := makeGuaranteedPod("default", "too-large", containerName, 8, "1Gi")

	nodeInfo := framework.NewNodeInfo()
	nodeInfo.SetNode(node)

	type testCase struct {
		name                        string
		preemptionMode              apiconfig.PreemptionMode
		numaPlacement               *numaplacement.EncodedInfo
		victims                     []*v1.Pod
		preemptorPod                *v1.Pod
		expectStatus                *fwk.Status
		expectNodeMaybeOverReserved bool
	}

	tests := []testCase{
		{
			name:                        "without preemption pod remains unschedulable",
			preemptionMode:              apiconfig.PreemptionDisabled,
			numaPlacement:               numaPlacement,
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: true,
		},
		{
			name:                        "without preemption victims, pod is unschedulable",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               numaPlacement,
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: true,
		},
		{
			name:                        "victim eviction makes node schedulable",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               numaPlacement,
			victims:                     []*v1.Pod{victim},
			preemptorPod:                preemptor,
			expectStatus:                nil,
			expectNodeMaybeOverReserved: false,
		},
		{
			name:                        "victims without NUMA placement preserve normal Filter behavior",
			preemptionMode:              apiconfig.PreemptionEnabled,
			victims:                     []*v1.Pod{victim},
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: false,
		},
		{
			name:                        "preemption disabled preserves normal Filter behavior with victims",
			preemptionMode:              apiconfig.PreemptionDisabled,
			numaPlacement:               numaPlacement,
			victims:                     []*v1.Pod{victim},
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: true,
		},
		{
			name:                        "eviction simulation failure marks node over-reserved",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               numaPlacement,
			victims:                     []*v1.Pod{victimOtherNS},
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "eviction simulation in NRT is not possible: missing NUMA mapping"),
			expectNodeMaybeOverReserved: true,
		},
		{
			name:                        "only non-exclusive victims continue filtering without resync",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               placementForOtherPod,
			victims:                     []*v1.Pod{nonExclusive0, nonExclusive1},
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: false,
		},
		{
			name:                        "mixed victims fail eviction simulation and trigger resync",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               placementForOtherPod,
			victims:                     []*v1.Pod{nonExclusive0, nonExclusive1, exclusiveVictim},
			preemptorPod:                preemptor,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "eviction simulation in NRT is not possible: missing NUMA mapping"),
			expectNodeMaybeOverReserved: true,
		},
		{
			name:                        "unschedulable preemptor skips over-reserve marking",
			preemptionMode:              apiconfig.PreemptionEnabled,
			numaPlacement:               numaPlacement,
			victims:                     []*v1.Pod{victim},
			preemptorPod:                preemptorTooLarge,
			expectStatus:                fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
			expectNodeMaybeOverReserved: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cache := &overReserveStubCache{nrt: nrt, numaPlacement: tc.numaPlacement}
			tm := TopologyMatch{nrtCache: cache, preemptionMode: tc.preemptionMode}

			var cycleState fwk.CycleState
			if len(tc.victims) > 0 {
				cycleState = cycleStateWithVictims(t, tc.victims...)
			} else {
				cycleState = framework.NewCycleState()
			}

			status := tm.Filter(t.Context(), cycleState, tc.preemptorPod, nodeInfo)
			if !quasiEqualStatus(status, tc.expectStatus) {
				t.Fatalf("unexpected Filter status: got %v, want %v", status, tc.expectStatus)
			}
			nodeMarked := len(cache.maybeOverReserved) == 1 && cache.maybeOverReserved[0] == nodeName
			if nodeMarked != tc.expectNodeMaybeOverReserved {
				t.Fatalf("marking the node with MaybeOverreserved does not match the expectations: got %v (%v), want %v", nodeMarked, cache.maybeOverReserved, tc.expectNodeMaybeOverReserved)
			}
		})
	}
}

type liveCacheTestPodLister struct {
	pods []*v1.Pod
}

func (p liveCacheTestPodLister) List(_ logr.Logger, _ labels.Selector) ([]*v1.Pod, error) {
	return p.pods, nil
}

func (p liveCacheTestPodLister) ListByNode(_ logr.Logger, nodeName string) ([]*v1.Pod, error) {
	var out []*v1.Pod
	for _, pod := range p.pods {
		if pod.Spec.NodeName == nodeName {
			out = append(out, pod)
		}
	}
	return out, nil
}

func podOnNode(pod *v1.Pod, nodeName string) *v1.Pod {
	p := pod.DeepCopy()
	p.Spec.NodeName = nodeName
	return p
}

func containerAffinityForPod(pod *v1.Pod, numaNode int) numaplacement.ContainerAffinity {
	return numaplacement.ContainerAffinity{
		ID: numaplacement.ContainerID{
			Namespace:     pod.Namespace,
			PodName:       pod.Name,
			ContainerName: pod.Spec.Containers[0].Name,
		},
		NUMANode: numaNode,
	}
}

func TestFilterPreemption_DiscardReserved(t *testing.T) {
	const nodeName = "node-preempt"

	node := makeNodeFromNRT(makePreemptionNRT(nodeName))
	nodeInfo := framework.NewNodeInfo()
	nodeInfo.SetNode(node)

	victimOnNode := podOnNode(makeGuaranteedPod("default", "victim", containerName, 4, "1Gi"), nodeName)
	victimOtherNS := makeGuaranteedPod("ns-2", "victim2", containerName, 4, "1Gi")
	preemptor := makeGuaranteedPod("default", "preemptor", containerName, 4, "1Gi")
	reservedPod := makeGuaranteedPod("default", "reserved", containerName, 1, "1Gi")
	placedPod := podOnNode(makeGuaranteedPod("default", "placed-pod", containerName, 2, "512Mi"), nodeName)
	nonExclusive0 := podOnNode(makeBestEffortPod("default", "non-exclusive-0", containerName), nodeName)
	nonExclusive1 := podOnNode(makeBestEffortPod("default", "non-exclusive-1", containerName), nodeName)

	victimPlacement := []numaplacement.ContainerAffinity{containerAffinityForPod(victimOnNode, 0)}
	placedPodPlacement := []numaplacement.ContainerAffinity{containerAffinityForPod(placedPod, 0)}

	type testCase struct {
		name                string
		placementAffinities []numaplacement.ContainerAffinity
		podsOnNode          []*v1.Pod
		victims             []*v1.Pod
		preemptionMode      apiconfig.PreemptionMode
		reservedPod         *v1.Pod
		postBindReserved    bool
		expectStatus        *fwk.Status
	}

	tests := []testCase{
		{
			name:                "victim eviction makes node schedulable",
			placementAffinities: victimPlacement,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionEnabled,
			expectStatus:        nil,
		},
		{
			name:                "active reservation rejects filter before placement",
			placementAffinities: victimPlacement,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionEnabled,
			reservedPod:         reservedPod,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "invalid node topology data"),
		},
		{
			name:                "postbind clears reservation and preemption succeeds",
			placementAffinities: victimPlacement,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionEnabled,
			reservedPod:         reservedPod,
			postBindReserved:    true,
			expectStatus:        nil,
		},
		{
			name:                "no pods on node skips eviction simulation",
			placementAffinities: victimPlacement,
			podsOnNode:          nil,
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionEnabled,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
		},
		{
			name:                "NRT without placement attributes skips eviction simulation",
			placementAffinities: nil,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionEnabled,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
		},
		{
			name:                "victim missing from decoded placement fails eviction simulation",
			placementAffinities: victimPlacement,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOtherNS},
			preemptionMode:      apiconfig.PreemptionEnabled,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "eviction simulation in NRT is not possible: missing NUMA mapping"),
		},
		{
			name:                "preemption disabled preserves normal Filter behavior",
			placementAffinities: victimPlacement,
			podsOnNode:          []*v1.Pod{victimOnNode},
			victims:             []*v1.Pod{victimOnNode},
			preemptionMode:      apiconfig.PreemptionDisabled,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
		},
		{
			name:                "only non-exclusive victims continue normal filtering",
			placementAffinities: placedPodPlacement,
			podsOnNode:          []*v1.Pod{placedPod, nonExclusive0, nonExclusive1},
			victims:             []*v1.Pod{nonExclusive0, nonExclusive1},
			preemptionMode:      apiconfig.PreemptionEnabled,
			expectStatus:        fwk.NewStatus(fwk.Unschedulable, "cannot align container"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nrt := makePreemptionNRT(nodeName)
			nrt.Attributes = append(nrt.Attributes, topologyv1alpha2.AttributeInfo{
				Name:  nodeconfig.AttributePolicy,
				Value: kubeletconfig.SingleNumaNodeTopologyManagerPolicy,
			})
			if tc.placementAffinities != nil {
				applyNUMAPlacementToNRT(t, nrt, 2, tc.placementAffinities)
			}

			fakeClient, err := tu.NewFakeClient(nrt.DeepCopy())
			if err != nil {
				t.Fatalf("NewFakeClient: %v", err)
			}

			cacheIface, err := nrtcache.NewDiscardReserved(testr.New(t), fakeClient, liveCacheTestPodLister{pods: tc.podsOnNode}, tc.preemptionMode)
			if err != nil {
				t.Fatalf("NewDiscardReserved: %v", err)
			}
			cache := cacheIface.(*nrtcache.DiscardReserved)

			if tc.reservedPod != nil {
				cache.ReserveNodeResources(nodeName, tc.reservedPod)
				if tc.postBindReserved {
					cache.PostBind(nodeName, tc.reservedPod)
				}
			}

			tm := TopologyMatch{nrtCache: cache, preemptionMode: tc.preemptionMode}

			var cycleState fwk.CycleState
			if len(tc.victims) > 0 {
				cycleState = cycleStateWithVictims(t, tc.victims...)
			} else {
				cycleState = framework.NewCycleState()
			}

			status := tm.Filter(t.Context(), cycleState, preemptor, nodeInfo)
			if !quasiEqualStatus(status, tc.expectStatus) {
				t.Fatalf("unexpected Filter status: got %v, want %v", status, tc.expectStatus)
			}
		})
	}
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
