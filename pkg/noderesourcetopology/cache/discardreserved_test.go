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
	"testing"

	"github.com/go-logr/logr/testr"
	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/numaplacement"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubeletconfig "k8s.io/kubernetes/pkg/kubelet/apis/config"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/nodeconfig"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
	tu "sigs.k8s.io/scheduler-plugins/test/util"
)

func TestDiscardReservedNodesGetCachedNRTCopy(t *testing.T) {
	testNodeName := "worker-node-1"
	nrt := makeTestNRT(testNodeName)

	testCases := []testCaseGetCachedNRTCopy{
		{
			name: "data present with foreign pods",
			nodeTopologies: []*topologyv1alpha2.NodeResourceTopology{
				nrt,
			},
			nodeName:       testNodeName,
			hasForeignPods: true,
			expectedNRT:    nrt,
			expectedOK:     true,
		},
	}

	checkGetCachedNRTCopy(
		t,
		func(client ctrlclient.WithWatch, podLister podprovider.Lister) (Interface, error) {
			return NewDiscardReserved(testr.New(t), client, podLister, apiconfig.PreemptionDisabled)
		},
		testCases...,
	)
}

func TestNewDiscardReservedNilPodLister(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	_, err = NewDiscardReserved(testr.New(t), fakeClient, nil, apiconfig.PreemptionDisabled)
	if err == nil {
		t.Fatal("accepted nil pod lister")
	}
}

func TestDiscardReservedNodesGetNRTCopyFails(t *testing.T) {
	nrtCache := DiscardReserved{
		reservationMap: map[string]map[types.UID]bool{
			"node1": {
				types.UID("some-uid"): true,
			},
		},
	}

	nrtObj, nrtInfo := nrtCache.GetCachedNRTCopy(context.Background(), "node1", &corev1.Pod{})
	if nrtInfo.Fresh {
		t.Fatal("expected false\ngot true\n")
	}
	if nrtObj != nil {
		t.Fatalf("non-empty object")
	}
}

func TestDiscardReservedNodesReserveNodeResources(t *testing.T) {
	nrtCache := DiscardReserved{
		reservationMap: make(map[string]map[types.UID]bool),
	}

	nrtCache.ReserveNodeResources("node1", &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod",
			Namespace: "test",
			UID:       "some-uid",
		},
	})
	nodePods, ok := nrtCache.reservationMap["node1"]
	if !ok {
		t.Fatal("expected reservationMap to have entry for node1")
	}

	if len(nodePods) != 1 {
		t.Fatalf("expected reservationMap entry for node1 to have len 1 not: %d", len(nodePods))
	}

	pod, ok := nodePods[types.UID("some-uid")]
	if !ok {
		t.Fatal("expected reservationMap for node1 to have some-uid")
	}

	if !pod {
		t.Fatal("expected reservationMap entry node1 to have some-uid set to true not false")
	}
}

func TestDiscardReservedNodesRemoveReservationForNode(t *testing.T) {
	nrtCache := DiscardReserved{
		reservationMap: make(map[string]map[types.UID]bool),
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod",
			Namespace: "test",
			UID:       "some-uid",
		},
	}

	nrtCache.ReserveNodeResources("node1", pod)
	nodePods, ok := nrtCache.reservationMap["node1"]
	if !ok {
		t.Fatal("expected reservationMap to have entry for node1")
	}

	if len(nodePods) != 1 {
		t.Fatalf("expected reservationMap entry for node1 to have len 1 not: %d", len(nodePods))
	}

	podExists, ok := nodePods[types.UID("some-uid")]
	if !ok {
		t.Fatal("expected reservationMap for node1 to have some-uid")
	}

	if !podExists {
		t.Fatal("expected reservationMap entry node1 to have some-uid set to true not false")
	}

	nrtCache.removeReservationForNode("node1", pod)
	nodePods, ok = nrtCache.reservationMap["node1"]
	if !ok {
		t.Fatal("expected reservationMap to have entry for node1")
	}

	if len(nodePods) != 0 {
		t.Fatalf("expected reservationMap entry for node1 to have len 0 not: %d", len(nodePods))
	}
}

func TestDiscardReservedPlacementCacheLazyDecode(t *testing.T) {
	nodeName := "node-lazy-test"
	nrt := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta: metav1.ObjectMeta{
			Name:            nodeName,
			ResourceVersion: "42",
		},
		Attributes: []topologyv1alpha2.AttributeInfo{
			{Name: numaplacement.AttributeMetadata, Value: "npv0v001::ve=leb89::cc=3::nn=2::bn=1"},
			{Name: nodeconfig.AttributePolicy, Value: kubeletconfig.SingleNumaNodeTopologyManagerPolicy},
		},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Attributes: []topologyv1alpha2.AttributeInfo{
					{Name: numaplacement.AttributeVector, Value: "!"},
				},
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo("cpu", "4", "4"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Attributes: []topologyv1alpha2.AttributeInfo{
					{Name: numaplacement.AttributeVector, Value: ""},
				},
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo("cpu", "4", "4"),
				},
			},
		},
	}

	fpl := &fakePodLister{}
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-0", map[string]int64{"container-0": 1}))
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-1", map[string]int64{"container-1": 1, "container-2": 1}))

	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}

	dr := mustDiscardReserved(t, fakeClient, fpl, apiconfig.PreemptionEnabled)

	first := dr.GetCachedNUMAPlacementInfo(context.Background(), nodeName)
	if first == nil {
		t.Fatal("GetCachedNUMAPlacementInfo returned nil")
	}

	second := dr.GetCachedNUMAPlacementInfo(context.Background(), nodeName)
	if first != second {
		t.Fatal("second GetCachedNUMAPlacementInfo should return cached pointer")
	}

	if len(dr.placementByNode) != 1 {
		t.Fatalf("expected one placement entry, got %d", len(dr.placementByNode))
	}
	entry := dr.placementByNode[nodeName]
	if entry.nrtResourceVersion != "42" {
		t.Fatalf("cached resourceVersion: got %q want 42", entry.nrtResourceVersion)
	}
}

func TestDiscardReservedPlacementDecode(t *testing.T) {
	nrt := discardReservedTestNRTWithPlacement()
	nodeName := nrt.Name

	fpl := &fakePodLister{}
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-0", map[string]int64{"container-0": 20}))
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-1", map[string]int64{"container-1": 20, "container-2": 20}))

	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}

	dr := mustDiscardReserved(t, fakeClient, fpl, apiconfig.PreemptionEnabled)

	placement := dr.GetCachedNUMAPlacementInfo(context.Background(), nodeName)
	if placement == nil {
		t.Fatal("missing NUMA placement")
	}
	if placement.Containers() != 3 {
		t.Fatalf("containers: got %d want 3", placement.Containers())
	}

	cnt0 := numaplacement.ContainerID{Namespace: "ns-0", PodName: "pod-0", ContainerName: "container-0"}
	cnt1 := numaplacement.ContainerID{Namespace: "ns-0", PodName: "pod-1", ContainerName: "container-1"}
	cnt2 := numaplacement.ContainerID{Namespace: "ns-0", PodName: "pod-1", ContainerName: "container-2"}

	numa, err := placement.NUMAAffinity(cnt0)
	if err != nil || numa != 1 {
		t.Fatalf("cnt0: numa=%d err=%v want 1", numa, err)
	}
	numa, err = placement.NUMAAffinity(cnt1)
	if err != nil || numa != 0 {
		t.Fatalf("cnt1: numa=%d err=%v want 0", numa, err)
	}
	numa, err = placement.NUMAAffinity(cnt2)
	if err != nil || numa != 1 {
		t.Fatalf("cnt2: numa=%d err=%v want 1", numa, err)
	}
}

func TestDiscardReservedDropStalePlacement(t *testing.T) {
	dr := mustDiscardReserved(t, nil, &fakePodLister{}, apiconfig.PreemptionEnabled)
	empty := numaplacement.EncodedInfo{}
	dr.placementByNode["node-a"] = discardReservedPlacementEntry{
		nrtResourceVersion: "1",
		placement:          &empty,
	}

	dr.dropStalePlacement("node-a", "2")
	if _, ok := dr.placementByNode["node-a"]; ok {
		t.Fatal("dropStalePlacement should remove entry when resourceVersion changes")
	}

	dr.placementByNode["node-b"] = discardReservedPlacementEntry{
		nrtResourceVersion: "5",
		placement:          &empty,
	}
	dr.dropStalePlacement("node-b", "5")
	if _, ok := dr.placementByNode["node-b"]; !ok {
		t.Fatal("dropStalePlacement should keep entry when resourceVersion matches")
	}
}

func TestDiscardReservedGetCachedNRTCopyDropsStalePlacement(t *testing.T) {
	nodeName := "node-0"
	nrt := discardReservedTestNRTWithPlacement()
	fpl := &fakePodLister{}
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-0", map[string]int64{"container-0": 20}))
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-1", map[string]int64{"container-1": 20, "container-2": 20}))

	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}
	dr := mustDiscardReserved(t, fakeClient, fpl, apiconfig.PreemptionEnabled)
	dr.placementByNode[nodeName] = discardReservedPlacementEntry{
		nrtResourceVersion: "stale-rv",
		placement:          &numaplacement.EncodedInfo{},
	}

	ctx := context.Background()
	if _, info := dr.GetCachedNRTCopy(ctx, nodeName, nil); !info.Fresh {
		t.Fatal("expected fresh NRT")
	}
	if _, ok := dr.placementByNode[nodeName]; ok {
		t.Fatal("GetCachedNRTCopy should invalidate placement when live NRT resourceVersion differs")
	}
}

func TestDiscardReservedPlacementListError(t *testing.T) {
	nrt := discardReservedTestNRTWithPlacement()
	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}
	fpl := &fakePodLister{err: context.DeadlineExceeded}

	dr := mustDiscardReserved(t, fakeClient, fpl, apiconfig.PreemptionEnabled)
	if placement := dr.GetCachedNUMAPlacementInfo(context.Background(), nrt.Name); placement != nil {
		t.Fatal("expected nil placement when pod list fails")
	}
}

func mustDiscardReserved(t *testing.T, client ctrlclient.Client, podLister podprovider.Lister, preemptionMode apiconfig.PreemptionMode) *DiscardReserved {
	t.Helper()
	obj, err := NewDiscardReserved(testr.New(t), client, podLister, preemptionMode)
	if err != nil {
		t.Fatalf("unexpected error creating cache: %v", err)
	}
	dr, ok := obj.(*DiscardReserved)
	if !ok {
		t.Fatalf("unexpected cache type %T", obj)
	}
	return dr
}

func discardReservedTestNRTWithPlacement() *topologyv1alpha2.NodeResourceTopology {
	return &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node-0",
		},
		Attributes: []topologyv1alpha2.AttributeInfo{
			{Name: numaplacement.AttributeMetadata, Value: "npv0v001::ve=leb89::cc=3::nn=2::bn=1"},
			{Name: nodeconfig.AttributePolicy, Value: kubeletconfig.SingleNumaNodeTopologyManagerPolicy},
		},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Attributes: []topologyv1alpha2.AttributeInfo{
					{Name: numaplacement.AttributeVector, Value: "!"},
				},
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "20", "20"),
					MakeTopologyResInfo(memory, "32Gi", "32Gi"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "20", "20"),
					MakeTopologyResInfo(memory, "32Gi", "32Gi"),
					MakeTopologyResInfo(nicName, "8", "8"),
				},
			},
		},
	}
}

func guaranteedMultiContainerPodOnNode(nodeName, namespace, name string, containers map[string]int64) *corev1.Pod {
	ctrSpecs := make([]corev1.Container, 0, len(containers))
	for ctrName, cpuQty := range containers {
		qty := resource.MustParse("1")
		if cpuQty != 1 {
			qty = *resource.NewQuantity(cpuQty, resource.DecimalSI)
		}
		ctrSpecs = append(ctrSpecs, corev1.Container{
			Name: ctrName,
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    qty,
					corev1.ResourceMemory: resource.MustParse("1Gi"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    qty,
					corev1.ResourceMemory: resource.MustParse("1Gi"),
				},
			},
		})
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{
			NodeName:   nodeName,
			Containers: ctrSpecs,
		},
	}
}
