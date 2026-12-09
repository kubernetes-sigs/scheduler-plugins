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

	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/numaplacement"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fwk "k8s.io/kube-scheduler/framework"
	podutil "k8s.io/kubernetes/pkg/api/v1/pod"
	"k8s.io/kubernetes/pkg/scheduler/framework"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	nrtcache "sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/cache"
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
