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
	kubeletconfig "k8s.io/kubernetes/pkg/kubelet/apis/config"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/nodeconfig"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
	tu "sigs.k8s.io/scheduler-plugins/test/util"
)

func TestPassthroughGetCachedNRTCopy(t *testing.T) {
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
		func(client ctrlclient.WithWatch, _ podprovider.Lister) (Interface, error) {
			return NewPassthrough(testr.New(t), client, nil, apiconfig.PreemptionDisabled), nil
		},
		testCases...,
	)
}

func TestPassthroughPlacementCacheLazyDecode(t *testing.T) {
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

	pt := NewPassthrough(testr.New(t), fakeClient, fpl, apiconfig.PreemptionEnabled).(*Passthrough)

	first := pt.GetCachedNUMAPlacementInfo(t.Context(), nodeName)
	if first == nil {
		t.Fatal("GetCachedNUMAPlacementInfo returned nil")
	}

	second := pt.GetCachedNUMAPlacementInfo(t.Context(), nodeName)
	if first != second {
		t.Fatal("second GetCachedNUMAPlacementInfo should return cached pointer")
	}

	if len(pt.placementByNode) != 1 {
		t.Fatalf("expected one placement entry, got %d", len(pt.placementByNode))
	}
	entry := pt.placementByNode[nodeName]
	if entry.nrtResourceVersion != "42" {
		t.Fatalf("cached resourceVersion: got %q want 42", entry.nrtResourceVersion)
	}
}

func TestPassthroughPlacementDecode(t *testing.T) {
	nrt := passthroughTestNRTWithPlacement()
	nodeName := nrt.Name

	fpl := &fakePodLister{}
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-0", map[string]int64{"container-0": 20}))
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-1", map[string]int64{"container-1": 20, "container-2": 20}))

	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}

	pt := NewPassthrough(testr.New(t), fakeClient, fpl, apiconfig.PreemptionEnabled).(*Passthrough)

	placement := pt.GetCachedNUMAPlacementInfo(t.Context(), nodeName)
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

func TestPassthroughDropStalePlacement(t *testing.T) {
	pt := NewPassthrough(testr.New(t), nil, nil, apiconfig.PreemptionEnabled).(*Passthrough)
	empty := numaplacement.EncodedInfo{}
	pt.placementByNode["node-a"] = passthroughPlacementEntry{
		nrtResourceVersion: "1",
		placement:          &empty,
	}

	pt.dropStalePlacement("node-a", "2")
	if _, ok := pt.placementByNode["node-a"]; ok {
		t.Fatal("dropStalePlacement should remove entry when resourceVersion changes")
	}

	pt.placementByNode["node-b"] = passthroughPlacementEntry{
		nrtResourceVersion: "5",
		placement:          &empty,
	}
	pt.dropStalePlacement("node-b", "5")
	if _, ok := pt.placementByNode["node-b"]; !ok {
		t.Fatal("dropStalePlacement should keep entry when resourceVersion matches")
	}
}

func TestPassthroughGetCachedNRTCopyDropsStalePlacement(t *testing.T) {
	nodeName := "node-0"
	nrt := passthroughTestNRTWithPlacement()
	fpl := &fakePodLister{}
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-0", map[string]int64{"container-0": 20}))
	fpl.AddPod(guaranteedMultiContainerPodOnNode(nodeName, "ns-0", "pod-1", map[string]int64{"container-1": 20, "container-2": 20}))

	fakeClient, err := tu.NewFakeClient(nrt)
	if err != nil {
		t.Fatal(err)
	}
	pt := NewPassthrough(testr.New(t), fakeClient, fpl, apiconfig.PreemptionEnabled).(*Passthrough)
	pt.placementByNode[nodeName] = passthroughPlacementEntry{
		nrtResourceVersion: "stale-rv",
		placement:          &numaplacement.EncodedInfo{},
	}

	ctx := context.Background()
	if _, info := pt.GetCachedNRTCopy(ctx, nodeName, nil); !info.Fresh {
		t.Fatal("expected fresh NRT")
	}
	if _, ok := pt.placementByNode[nodeName]; ok {
		t.Fatal("GetCachedNRTCopy should invalidate placement when live NRT resourceVersion differs")
	}
}

func passthroughTestNRTWithPlacement() *topologyv1alpha2.NodeResourceTopology {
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
	for ctrName, cpu := range containers {
		qty := resource.MustParse("1")
		if cpu != 1 {
			qty = *resource.NewQuantity(cpu, resource.DecimalSI)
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
