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
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/google/go-cmp/cmp"
	topologyv1alpha2 "github.com/k8stopologyawareschedwg/noderesourcetopology-api/pkg/apis/topology/v1alpha2"
	"github.com/k8stopologyawareschedwg/podfingerprint"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/podprovider"
	tu "sigs.k8s.io/scheduler-plugins/test/util"
)

const (
	cpu             = string(corev1.ResourceCPU)
	memory          = string(corev1.ResourceMemory)
	nicResourceName = "vendor.com/nic1"
)

func TestGetCacheResyncMethod(t *testing.T) {
	resyncAutodetect := apiconfig.CacheResyncAutodetect
	resyncAll := apiconfig.CacheResyncAll
	resyncOnlyExclusiveResources := apiconfig.CacheResyncOnlyExclusiveResources

	testCases := []struct {
		description string
		cfg         *apiconfig.NodeResourceTopologyCache
		expected    apiconfig.CacheResyncMethod
	}{
		{
			description: "nil config",
			expected:    apiconfig.CacheResyncAutodetect,
		},
		{
			description: "empty config",
			cfg:         &apiconfig.NodeResourceTopologyCache{},
			expected:    apiconfig.CacheResyncAutodetect,
		},
		{
			description: "explicit all",
			cfg: &apiconfig.NodeResourceTopologyCache{
				ResyncMethod: &resyncAll,
			},
			expected: apiconfig.CacheResyncAll,
		},
		{
			description: "explicit autodetect",
			cfg: &apiconfig.NodeResourceTopologyCache{
				ResyncMethod: &resyncAutodetect,
			},
			expected: apiconfig.CacheResyncAutodetect,
		},
		{
			description: "explicit OnlyExclusiveResources",
			cfg: &apiconfig.NodeResourceTopologyCache{
				ResyncMethod: &resyncOnlyExclusiveResources,
			},
			expected: apiconfig.CacheResyncOnlyExclusiveResources,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.description, func(t *testing.T) {
			got := getCacheResyncMethod(testr.New(t), testCase.cfg)
			if got != testCase.expected {
				t.Errorf("cache resync method got %v expected %v", got, testCase.expected)
			}
		})
	}
}
func TestInitEmptyLister(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}
	ctx := context.Background()
	_, err = NewOverReserve(ctx, testr.New(t), nil, nil, fakePodLister, apiconfig.PreemptionDisabled)
	if err == nil {
		t.Fatalf("accepted nil lister")
	}

	_, err = NewOverReserve(ctx, testr.New(t), nil, fakeClient, nil, apiconfig.PreemptionDisabled)
	if err == nil {
		t.Fatalf("accepted nil indexer")
	}
}

func TestGetDesyncedNodesCount(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)
	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if dirtyNodes.DirtyCount() != 0 {
		t.Errorf("dirty nodes from pristine cache: %v", dirtyNodes)
	}
}

func TestDirtyNodesMarkDiscarded(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	expectedNodes := []string{
		"node-1",
		"node-4",
	}

	for _, nodeName := range expectedNodes {
		nrtCache.ReserveNodeResources(nodeName, &corev1.Pod{})
	}

	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if dirtyNodes.Len() != 0 {
		t.Errorf("dirty nodes from pristine cache: %v", dirtyNodes)
	}

	for _, nodeName := range expectedNodes {
		nrtCache.NodeMaybeOverReserved(nodeName, &corev1.Pod{})
	}

	dirtyNodes = nrtCache.GetDesyncedNodes(testr.New(t))
	sort.Strings(dirtyNodes.MaybeOverReserved)

	if !reflect.DeepEqual(dirtyNodes.MaybeOverReserved, expectedNodes) {
		t.Errorf("got=%v expected=%v", dirtyNodes, expectedNodes)
	}
}

func TestDirtyNodesNotUnmarkedOnReserve(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	availNodes := []string{
		"node-1",
		"node-4",
	}

	// NRTs must be in the store for Reserve to track assumed resources
	for _, nodeName := range availNodes {
		nrtCache.TestOnlyUpdateNRT(makeTestNRT(nodeName))
	}

	for _, nodeName := range availNodes {
		nrtCache.ReserveNodeResources(nodeName, &corev1.Pod{})
	}

	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if dirtyNodes.Len() != 0 {
		t.Errorf("dirty nodes from pristine cache: %v", dirtyNodes)
	}

	for _, nodeName := range availNodes {
		nrtCache.NodeMaybeOverReserved(nodeName, &corev1.Pod{})
	}

	// Reserve does NOT clear the dirty flag; only FlushNodes does.
	nrtCache.ReserveNodeResources("node-4", &corev1.Pod{})

	dirtyNodes = nrtCache.GetDesyncedNodes(testr.New(t))

	if dirtyNodes.DirtyCount() != 2 {
		t.Errorf("both nodes should still be dirty after Reserve, got: %v", dirtyNodes.MaybeOverReserved)
	}
}

func TestReserveSkipsWithoutNRT(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	nrtCache := mustOverReserve(t, fakeClient, &fakePodLister{})

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pod", Namespace: "default"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}

	nrtCache.ReserveNodeResources("ghost-node", testPod)

	nrtObj, _ := nrtCache.GetCachedNRTCopy(context.Background(), "ghost-node", testPod)
	if nrtObj != nil {
		t.Errorf("expected nil NRT for ghost node, got %v", nrtObj)
	}

	realNodeName := nodeTopologies[0].Name
	nrtObj, _ = nrtCache.GetCachedNRTCopy(context.Background(), realNodeName, testPod)
	if nrtObj == nil {
		t.Fatalf("expected NRT for %q, got nil", realNodeName)
	}
	if !isNRTEqual(nrtObj, nodeTopologies[0]) {
		t.Errorf("NRT for %q should be unchanged after ghost-node reserve:\ngot:  %v\nwant: %v", realNodeName, dumpNRT(nrtObj), dumpNRT(nodeTopologies[0]))
	}
}

func TestOverreserveGetCachedNRTCopy(t *testing.T) {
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
			expectedNRT:    nil,
			expectedOK:     false,
		},
	}

	checkGetCachedNRTCopy(
		t,
		func(client ctrlclient.WithWatch, podLister podprovider.Lister) (Interface, error) {
			return NewOverReserve(context.Background(), testr.New(t), nil, client, podLister, apiconfig.PreemptionDisabled)
		},
		testCases...,
	)
}

func TestGetCachedNRTCopyReserve(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.ReserveNodeResources("node1", testPod)

	nrtObj, _ := nrtCache.GetCachedNRTCopy(context.Background(), "node1", testPod)
	for _, zone := range nrtObj.Zones {
		for _, zoneRes := range zone.Resources {
			switch zoneRes.Name {
			case string(corev1.ResourceCPU):
				if zoneRes.Available.Cmp(resource.MustParse("22")) != 0 {
					t.Errorf("quantity mismatch in zone %q", zoneRes.Name)
				}
			case string(corev1.ResourceMemory):
				if zoneRes.Available.Cmp(resource.MustParse("44Gi")) != 0 {
					t.Errorf("quantity mismatch in zone %q", zoneRes.Name)
				}
			}
		}
	}
}

func TestGetCachedNRTCopyReleaseNone(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.UnreserveNodeResources("node1", testPod)

	nrtObj, _ := nrtCache.GetCachedNRTCopy(context.Background(), "node1", testPod)
	if !reflect.DeepEqual(nrtObj, nodeTopologies[0]) {
		t.Fatalf("unexpected object from cache\ngot: %s\nexpected: %s\n", dumpNRT(nrtObj), dumpNRT(nodeTopologies[0]))
	}
}

func TestGetCachedNRTCopyReserveRelease(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.ReserveNodeResources("node1", testPod)
	nrtCache.UnreserveNodeResources("node1", testPod)

	nrtObj, _ := nrtCache.GetCachedNRTCopy(context.Background(), "node1", testPod)
	if !reflect.DeepEqual(nrtObj, nodeTopologies[0]) {
		t.Fatalf("unexpected object from cache\ngot: %s\nexpected: %s\n", dumpNRT(nrtObj), dumpNRT(nodeTopologies[0]))
	}
}

func TestFlush(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "assumed", Namespace: "default"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}

	terminatedPod := testPod.DeepCopy()
	terminatedPod.Name = "terminated"

	nrtCache.ReserveNodeResources("node1", testPod)
	nrtCache.NodeMaybeOverReserved("node1", testPod)
	nrtCache.RemoveAssumedPodOnTermination("node1", terminatedPod)
	withTerminatedBeforeFlush := nrtCache.nodesWithTerminatedPods.Len()
	if withTerminatedBeforeFlush != 1 {
		t.Fatalf("expected 1 terminated pod, got %d", withTerminatedBeforeFlush)
	}

	expectedNodeTopology := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta:       metav1.ObjectMeta{Name: "node1"},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "22"),
					MakeTopologyResInfo(memory, "64Gi", "44Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
		},
	}

	lh := testr.New(t)

	expectedGen := nrtCache.generation + 1
	gen1 := nrtCache.FlushNodes(lh, nrtUpdate{
		nrt: expectedNodeTopology.DeepCopy(),
	})
	if gen1 != expectedGen {
		t.Fatalf("generation is expected to increase once after flushing a dirty node\ngot %d expected %d", gen1, expectedGen)
	}

	dirtyNodes := nrtCache.GetDesyncedNodes(lh)
	if dirtyNodes.Len() != 0 {
		t.Errorf("dirty nodes after flush: %v", dirtyNodes)
	}
	nrtObj, nrtInfo := nrtCache.GetCachedNRTCopy(t.Context(), "node1", testPod)
	if !reflect.DeepEqual(nrtObj, expectedNodeTopology) {
		t.Fatalf("unexpected object from cache\ngot: %s\nexpected: %s\n", dumpNRT(nrtObj), dumpNRT(nodeTopologies[0]))
	}

	expectedNrtInfo := CachedNRTInfo{
		Fresh:          true,
		Generation:     expectedGen,
		Underestimated: false,
	}
	if !reflect.DeepEqual(nrtInfo, expectedNrtInfo) {
		t.Fatalf("unexpected NRT info from cache\ngot: %+v\nexpected: %+v\n", nrtInfo, expectedNrtInfo)
	}

	// flush again without dirty nodes
	gen2 := nrtCache.FlushNodes(lh)
	if gen2 != expectedGen {
		t.Fatalf("generation shouldn't change with no dirty nodes\ngot %d expected %d", gen2, expectedGen)
	}
}

func TestResyncNoPodFingerprint(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "namespace1",
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.ReserveNodeResources("node1", testPod)
	nrtCache.NodeMaybeOverReserved("node1", testPod)

	expectedNodeTopology := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node1",
		},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "22"),
					MakeTopologyResInfo(memory, "64Gi", "44Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
		},
	}

	fakeClient.Create(context.Background(), expectedNodeTopology)

	nrtCache.Resync()

	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))

	if dirtyNodes.Len() != 1 || dirtyNodes.MaybeOverReserved[0] != "node1" {
		t.Errorf("cleaned nodes after resyncing with bad data: %v", dirtyNodes.MaybeOverReserved)
	}
}

func TestResyncMatchFingerprint(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "namespace1",
		},
		Spec: corev1.PodSpec{
			NodeName: "node1",
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.ReserveNodeResources("node1", testPod)
	nrtCache.NodeMaybeOverReserved("node1", testPod)

	expectedNodeTopology := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node1",
			Annotations: map[string]string{
				podfingerprint.Annotation: "pfp0v0019e0420efb37746c6",
			},
		},
		Attributes: topologyv1alpha2.AttributeList{
			{
				Name:  podfingerprint.Attribute,
				Value: "pfp0v0019e0420efb37746c6",
			},
		},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "22"),
					MakeTopologyResInfo(memory, "64Gi", "44Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
		},
	}

	runningPod := testPod.DeepCopy()
	runningPod.Status.Phase = corev1.PodRunning

	if err := fakeClient.Create(context.Background(), expectedNodeTopology); err != nil {
		t.Fatal(err)
	}
	fakePodLister.AddPod(runningPod)

	nrtCache.Resync()

	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if dirtyNodes.Len() > 0 {
		t.Errorf("node still dirty after resyncing with good data: %v", dirtyNodes)
	}

	nrtObj, _ := nrtCache.GetCachedNRTCopy(context.Background(), "node1", testPod)
	if !isNRTEqual(nrtObj, expectedNodeTopology) {
		t.Fatalf("unexpected nrt from cache\ngot: %v\nexpected: %v\n",
			dumpNRT(nrtObj), dumpNRT(expectedNodeTopology))
	}
}

func isNRTEqual(a, b *topologyv1alpha2.NodeResourceTopology) bool {
	return equality.Semantic.DeepDerivative(a.Zones, b.Zones) &&
		equality.Semantic.DeepDerivative(a.TopologyPolicies, b.TopologyPolicies) &&
		equality.Semantic.DeepDerivative(a.Attributes, b.Attributes)
}

func TestResyncFingerprintMismatchKeepsNodeDirty(t *testing.T) {
	// Create the NRT in the fake client at init time so the watcher
	// (started by mustOverReserve) sees it already in the store and
	// does not queue an Added event that would race with our test.
	initialNRT := makeTestNRT("node1")
	objs := []runtime.Object{initialNRT}
	fakeClient, err := tu.NewFakeClient(objs...)
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "namespace1",
		},
		Spec: corev1.PodSpec{
			NodeName: "node1",
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}
	// simulate this pod passes filtering
	nrtCache.ReserveNodeResources("node1", testPod)

	// simulate some time after the node is marked overreserved
	nrtCache.NodeMaybeOverReserved("node1", &corev1.Pod{})

	// Update the NRT on the API server with a fingerprint that does NOT
	// match the pods in the lister. This forces a fingerprint check
	// failure in Resync(). Using Update (not Create) so the watcher
	// sees a Modified event; since the TopologyManager config is unchanged,
	// areAttrsChanged returns false and no ConfigChanged signal is queued.
	nrtWithBadFingerprint := initialNRT.DeepCopy()
	nrtWithBadFingerprint.Annotations = map[string]string{
		podfingerprint.Annotation: "pfp0vFFFFdeadbeef000000",
	}
	nrtWithBadFingerprint.Attributes = append(nrtWithBadFingerprint.Attributes,
		topologyv1alpha2.AttributeInfo{
			Name:  podfingerprint.Attribute,
			Value: "pfp0vFFFFdeadbeef000000",
		},
	)

	runningPod := testPod.DeepCopy()
	runningPod.Status.Phase = corev1.PodRunning

	if err := fakeClient.Update(context.Background(), nrtWithBadFingerprint); err != nil {
		t.Fatal(err)
	}
	fakePodLister.AddPod(runningPod)

	nrtCache.Resync()

	dirtyNodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if dirtyNodes.Len() != 1 || dirtyNodes.MaybeOverReserved[0] != "node1" {
		t.Errorf("node should stay dirty after fingerprint mismatch, got: %v", dirtyNodes.MaybeOverReserved)
	}
}

func TestResyncReserveInterleaved(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := makeDefaultTestTopology()
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	initialPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "namespace1",
		},
		Spec: corev1.PodSpec{
			NodeName: "node1",
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}

	// Step 1: pod passes filtering, node gets marked dirty.
	nrtCache.ReserveNodeResources("node1", initialPod)
	nrtCache.NodeMaybeOverReserved("node1", &corev1.Pod{}) // pod is only for logging purposes here

	// NRT on the API server has a fingerprint that does NOT match
	// the pods in the lister, forcing a fingerprint mismatch in
	// MakeNRTUpdates (resync cannot flush).
	nrtWithBadFingerprint := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node1",
		},
		Attributes: topologyv1alpha2.AttributeList{
			{
				Name:  podfingerprint.Attribute,
				Value: "pfp0vFFFFdeadbeef000000",
			},
		},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
			{
				Name: "node-1",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
					MakeTopologyResInfo(nicResourceName, "16", "16"),
				},
			},
		},
	}

	runningPod := initialPod.DeepCopy()
	runningPod.Status.Phase = corev1.PodRunning

	if err := fakeClient.Create(ctx, nrtWithBadFingerprint); err != nil {
		t.Fatal(err)
	}
	fakePodLister.AddPod(runningPod)

	// Step 2: Resync begins: get dirty nodes, then compute NRT updates.
	// The fingerprint mismatch means nrtUpdates will be empty for node1.
	lh := testr.New(t)
	nodes := nrtCache.GetDesyncedNodes(lh)
	nrtUpdates := nrtCache.MakeNRTUpdates(ctx, lh, nodes)

	if len(nrtUpdates) != 0 {
		t.Fatalf("expected no NRT updates due to fingerprint mismatch, got %d", len(nrtUpdates))
	}

	// Step 3: concurrent Reserve() arrives between MakeNRTUpdatesForNodes and FlushNodes
	concurrentPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod2",
			Namespace: "namespace1",
		},
		Spec: corev1.PodSpec{
			NodeName: "node1",
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("4"),
							corev1.ResourceMemory: resource.MustParse("8Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("4"),
							corev1.ResourceMemory: resource.MustParse("8Gi"),
						},
					},
				},
			},
		},
	}
	nrtCache.ReserveNodeResources("node1", concurrentPod)

	// Step 4: FlushNodes with the (empty) update list.
	nrtCache.FlushNodes(lh, nrtUpdates...)

	// Verify: node1 must still be dirty, because the resync failed (fingerprint mismatch)
	// and Reserve must NOT have cleared the dirty bit.
	dirtyNodes := nrtCache.GetDesyncedNodes(lh)
	if dirtyNodes.DirtyCount() != 1 {
		t.Errorf("node should stay dirty after failed resync + concurrent reserve, got dirty count: %d", dirtyNodes.DirtyCount())
	}

	// Verify: assumed resources from BOTH pods must still be tracked.
	// initialPod reserved 8 CPU + 16Gi per zone, concurrentPod reserved
	// 4 CPU + 8Gi per zone. The base topology has 30 CPU / 60Gi available
	// per zone, so we expect 30-8-4=18 CPU and 60Gi-16Gi-8Gi=36Gi.
	nrtObj, _ := nrtCache.GetCachedNRTCopy(ctx, "node1", concurrentPod)
	if nrtObj == nil {
		t.Fatal("expected cached NRT for node1, got nil")
	}
	for _, zone := range nrtObj.Zones {
		for _, zoneRes := range zone.Resources {
			switch zoneRes.Name {
			case cpu:
				if expected := resource.MustParse("18"); zoneRes.Available.Cmp(expected) != 0 {
					t.Errorf("zone %s: expected %s available CPU, got %s", zone.Name, expected.String(), zoneRes.Available.String())
				}
			case memory:
				if expected := resource.MustParse("36Gi"); zoneRes.Available.Cmp(expected) != 0 {
					t.Errorf("zone %s: expected %s available memory, got %s", zone.Name, expected.String(), zoneRes.Available.String())
				}
			}
		}
	}
}

// TestNewNRTIngestedViaConfigChanged verifies the full end-to-end path for
// NRTs created after the scheduler starts (bootstrap deadlock fix):
//  1. nrtStore starts empty (NRT was created after scheduler init)
//  2. Watcher signals via nodesWithAttrUpdate (simulated by direct Incr)
//  3. Resync processes ConfigChanged: fetches NRT from API, calls FlushNodes
//  4. FlushNodes adds NRT to nrtStore and bumps generation
//  5. Reserve and GetCachedNRTCopy now work for the node
func TestNewNRTIngestedViaConfigChanged(t *testing.T) {
	testNodeName := "late-arrival-node"

	nrt := &topologyv1alpha2.NodeResourceTopology{
		ObjectMeta:       metav1.ObjectMeta{Name: testNodeName},
		TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
		Zones: topologyv1alpha2.ZoneList{
			{
				Name: "node-0",
				Type: "Node",
				Resources: topologyv1alpha2.ResourceInfoList{
					MakeTopologyResInfo(cpu, "32", "30"),
					MakeTopologyResInfo(memory, "64Gi", "60Gi"),
				},
			},
		},
	}

	logger := testr.New(t)
	ctx := context.Background()

	// Create the cache with an empty client (no NRTs at startup),
	// then add the NRT to the API server afterward. This simulates
	// the bootstrap scenario: the NRT was created by the node agent
	// after NewOverReserve ran its initial client.List.
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}
	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	pod := &corev1.Pod{}
	// Verify the store is empty for this node
	nrtObj, _ := nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if nrtObj != nil {
		t.Fatalf("store should NOT contain %q at startup", testNodeName)
	}

	// Verify Reserve is a no-op without NRT
	nrtCache.ReserveNodeResources(testNodeName, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pod", Namespace: "default"},
	})

	// ensure same state as prior the reserve
	nrtObj, _ = nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if nrtObj != nil {
		t.Fatalf("store should NOT contain %q at startup", testNodeName)
	}

	// NRT arrives in the API server after the scheduler started
	if err := fakeClient.Create(ctx, nrt); err != nil {
		t.Fatal(err)
	}

	// Simulate the watcher signal: the fake client watch doesn't deliver
	// events for objects created after the watch starts, so we push the
	// event directly into the channel as the watcher would.
	nrtCache.nrtUpdateCh <- NRTEvent{Reason: WatchReasonNewlyAdded, NodeName: testNodeName}

	// Capture generation before Resync via GetCachedNRTCopy on a known node.
	// The node is not in the store yet, so info.Generation is the current value.
	_, infoBefore := nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	genBefore := infoBefore.Generation

	// Run Resync: drains the channel, processes NewlyAdded nodes,
	// fetches NRT from API, and calls FlushNodes to ingest it.
	nrtCache.Resync()

	// Verify: NRT is now in the store and generation was bumped
	nrtObj, infoAfter := nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if nrtObj == nil {
		t.Fatalf("NRT should not be nil after ingestion")
	}
	if !infoAfter.Fresh {
		t.Errorf("NRT data should be fresh")
	}
	if infoAfter.Generation <= genBefore {
		t.Errorf("generation should have increased: before=%d after=%d", genBefore, infoAfter.Generation)
	}
	if len(nrtObj.Zones) != 1 {
		t.Errorf("expected 1 zone, got %d", len(nrtObj.Zones))
	}

	// Verify: nodesNewlyAdded was cleared by FlushNodes.
	dirtyNodes := nrtCache.GetDesyncedNodes(logger)
	if len(dirtyNodes.NewlyAdded) != 0 {
		t.Errorf("nodesNewlyAdded should be cleared after FlushNodes, got NewlyAdded: %v", dirtyNodes.NewlyAdded)
	}

	// Verify: Reserve now works for this node
	testPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "real-pod", Namespace: "default"},
	}
	nrtCache.ReserveNodeResources(testNodeName, testPod)
	nrtObj, _ = nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if nrtObj == nil {
		t.Fatalf("NRT should not be nil after post-start NRT ingestion and reserve")
	}
}

func TestUnknownNodeWithForeignPods(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nrtCache.NodeHasForeignPods("node-bogus", &corev1.Pod{})

	nodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if nodes.Len() != 0 {
		t.Errorf("non-existent node has foreign pods!")
	}
}

func TestNodeWithForeignPods(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	fakePodLister := &fakePodLister{}

	nrtCache := mustOverReserve(t, fakeClient, fakePodLister)

	nodeTopologies := []*topologyv1alpha2.NodeResourceTopology{
		{
			ObjectMeta:       metav1.ObjectMeta{Name: "node1"},
			TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
			Zones: topologyv1alpha2.ZoneList{
				{
					Name: "node1-0",
					Type: "Node",
					Resources: topologyv1alpha2.ResourceInfoList{
						MakeTopologyResInfo(cpu, "32", "30"),
						MakeTopologyResInfo(memory, "64Gi", "60Gi"),
						MakeTopologyResInfo(nicResourceName, "16", "16"),
					},
				},
				{
					Name: "node1-1",
					Type: "Node",
					Resources: topologyv1alpha2.ResourceInfoList{
						MakeTopologyResInfo(cpu, "32", "30"),
						MakeTopologyResInfo(memory, "64Gi", "60Gi"),
						MakeTopologyResInfo(nicResourceName, "16", "16"),
					},
				},
			},
		},
		{
			ObjectMeta:       metav1.ObjectMeta{Name: "node2"},
			TopologyPolicies: []string{string(topologyv1alpha2.SingleNUMANodeContainerLevel)},
			Zones: topologyv1alpha2.ZoneList{
				{
					Name: "node2-0",
					Type: "Node",
					Resources: topologyv1alpha2.ResourceInfoList{
						MakeTopologyResInfo(cpu, "32", "30"),
						MakeTopologyResInfo(memory, "64Gi", "60Gi"),
						MakeTopologyResInfo(nicResourceName, "16", "16"),
					},
				},
				{
					Name: "node2-1",
					Type: "Node",
					Resources: topologyv1alpha2.ResourceInfoList{
						MakeTopologyResInfo(cpu, "32", "30"),
						MakeTopologyResInfo(memory, "64Gi", "60Gi"),
						MakeTopologyResInfo(nicResourceName, "16", "16"),
					},
				},
			},
		},
	}
	for _, obj := range nodeTopologies {
		nrtCache.TestOnlyUpdateNRT(obj)
	}

	target := "node2"
	nrtCache.NodeHasForeignPods(target, &corev1.Pod{})

	nodes := nrtCache.GetDesyncedNodes(testr.New(t))
	if nodes.Len() != 1 || nodes.MaybeOverReserved[0] != target {
		t.Errorf("unexpected dirty nodes: %v", nodes.MaybeOverReserved)
	}

	_, info := nrtCache.GetCachedNRTCopy(context.Background(), target, &corev1.Pod{})
	if info.Fresh {
		t.Errorf("succesfully got node with foreign pods!")
	}
}

func mustOverReserve(t *testing.T, client ctrlclient.WithWatch, podLister podprovider.Lister) *OverReserve {
	t.Helper()
	obj, err := NewOverReserve(context.Background(), testr.New(t), nil, client, podLister, apiconfig.PreemptionDisabled)
	if err != nil {
		t.Fatalf("unexpected error creating cache: %v", err)
	}
	t.Cleanup(obj.Close)
	return obj
}

func TestOverReserveCloseStopsWatcher(t *testing.T) {
	fakeClient, err := tu.NewFakeClient()
	if err != nil {
		t.Fatal(err)
	}

	nrtCache := mustOverReserve(t, fakeClient, &fakePodLister{})

	if got := nrtCache.TestOnlyWatcherStatus(); got != WatcherStatusRunning {
		t.Fatalf("expected watcher running before Close(), got %q", got)
	}

	closed := make(chan struct{})
	go func() {
		nrtCache.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close() did not return in time; the watcher goroutine likely did not stop")
	}

	// Close() returning only proves our call unblocked; check the watcher's own
	// status to confirm its goroutine actually exited, not just that Wait()
	// happened to return.
	if got := nrtCache.TestOnlyWatcherStatus(); got != WatcherStatusStopped {
		t.Fatalf("expected watcher stopped after Close(), got %q", got)
	}
}

func TestGetNodeData(t *testing.T) {
	tcases := []struct {
		description   string
		pods          []*corev1.Pod
		isPodRelevant podprovider.PodFilterFunc
		err           error
		expectedPods  []podData
	}{
		{
			description:   "empty pod list - shared",
			isPodRelevant: podprovider.IsPodRelevantShared,
			expectedPods:  []podData{},
		},
		{
			description:   "empty pod list - dedicated",
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods:  []podData{},
		},
		{
			description: "single pod NOT running - succeeded (kubernetes jobs) - dedicated",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodSucceeded,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
		{
			description: "single pod NOT running - failed",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodFailed,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
		{
			description: "single pod NOT running - succeeded (kubernetes jobs) - shared",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodSucceeded,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantShared,
			expectedPods:  []podData{},
		},
		{
			description: "single pod NOT running - failed - shared",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodFailed,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantShared,
			expectedPods:  []podData{},
		},
		{
			description: "single pod running - dedicated",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
		{
			description: "single pod running - shared",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
		{
			description: "few pods, single node running - dedicated",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace2",
						Name:      "pod2",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace2",
						Name:      "pod3",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
					},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
				},
			},
			isPodRelevant: podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
				{
					Namespace:          "namespace2",
					Name:               "pod2",
					ExclusiveResources: ExclusiveResourceNone,
				},
				{
					Namespace:          "namespace2",
					Name:               "pod3",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			podLister := &fakePodLister{
				pods:   tcase.pods,
				err:    tcase.err,
				filter: tcase.isPodRelevant,
			}
			fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
			if err != nil {
				t.Fatal(err)
			}
			nrtCache := mustOverReserve(t, fakeClient, podLister)
			gotNRT, gotPods, err := nrtCache.getNodeData(context.Background(), testr.New(t), "node1", true)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotNRT == nil || gotNRT.Name != "node1" {
				t.Fatalf("expected NRT for node1, got %+v", gotNRT)
			}
			if diff := cmp.Diff(gotPods, tcase.expectedPods); diff != "" {
				t.Errorf("unexpected result: %v", diff)
			}
		})
	}
}

func TestGetNodeDataWithExclusiveResources(t *testing.T) {
	podspec := corev1.PodSpec{
		NodeName: "node1",
		Containers: []corev1.Container{
			{
				Name: "container1",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					},
				},
			},
		},
		InitContainers: []corev1.Container{
			{
				Name: "initcontainer1",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					},
				},
				RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
			},
		},
	}

	tcases := []struct {
		description    string
		pods           []*corev1.Pod
		isPodRelevant  podprovider.PodFilterFunc
		preemptionMode apiconfig.PreemptionMode
		err            error
		expectedPods   []podData
	}{
		{
			description: "few pods, shared without exclusive resources, preemption is disabled",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: podspec,
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSBestEffort,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionDisabled,
			isPodRelevant:  podprovider.IsPodRelevantShared,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceNone,
				},
			},
		},
		{
			description: "few pods, shared with exclusive resources, preemption is disabled",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: podspec,
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSGuaranteed,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionDisabled,
			isPodRelevant:  podprovider.IsPodRelevantShared,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceAlloc,
				},
			},
		},
		{
			description: "few pods, shared with exclusive resources, preemption is enabled",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: podspec,
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSGuaranteed,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionEnabled,
			isPodRelevant:  podprovider.IsPodRelevantShared,
			expectedPods: []podData{
				{
					Namespace:        "namespace1",
					Name:             "pod1",
					PinnedContainers: []string{"initcontainer1", "container1"},
				},
			},
		},
		{
			description: "few pods, dedicated with exclusive resources, preemption is disabled",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: podspec,
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSGuaranteed,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionDisabled,
			isPodRelevant:  podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceAlloc,
				},
			},
		},
		{
			description: "few pods, dedicated with exclusive resources, preemption is enabled",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: podspec,
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSGuaranteed,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionEnabled,
			isPodRelevant:  podprovider.IsPodRelevantDedicated,
			expectedPods: []podData{
				{
					Namespace:        "namespace1",
					Name:             "pod1",
					PinnedContainers: []string{"initcontainer1", "container1"},
				},
			},
		},
		{
			description: "few pods, shared with exclusive resources,preemption is disabled, side car init container should be skipped",
			pods: []*corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "namespace1",
						Name:      "pod1",
					},
					Spec: corev1.PodSpec{
						NodeName: "node1",
						Containers: []corev1.Container{
							{
								Name: "container1",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("1"),
										corev1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
						InitContainers: []corev1.Container{
							{
								Name: "initcontainer1",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("1"),
										corev1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
								// default restart policy -> is a sidecar
							},
						},
					},
					Status: corev1.PodStatus{
						Phase:    corev1.PodRunning,
						QOSClass: corev1.PodQOSGuaranteed,
					},
				},
			},
			preemptionMode: apiconfig.PreemptionDisabled,
			isPodRelevant:  podprovider.IsPodRelevantShared,
			expectedPods: []podData{
				{
					Namespace:          "namespace1",
					Name:               "pod1",
					ExclusiveResources: ExclusiveResourceAlloc,
				},
			},
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			podLister := &fakePodLister{
				pods:   tcase.pods,
				err:    tcase.err,
				filter: tcase.isPodRelevant,
			}
			fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
			if err != nil {
				t.Fatal(err)
			}
			mode := tcase.preemptionMode
			if mode == "" {
				mode = apiconfig.PreemptionDisabled
			}
			nrtCache, err := NewOverReserve(context.Background(), testr.New(t), nil, fakeClient, podLister, mode)
			if err != nil {
				t.Fatalf("unexpected error creating cache: %v", err)
			}
			t.Cleanup(nrtCache.Close)
			gotNRT, gotPods, err := nrtCache.getNodeData(context.Background(), testr.New(t), "node1", true)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotNRT == nil || gotNRT.Name != "node1" {
				t.Fatalf("expected NRT for node1, got %+v", gotNRT)
			}
			if diff := cmp.Diff(gotPods, tcase.expectedPods); diff != "" {
				t.Errorf("unexpected result: %v", diff)
			}
		})
	}
}

func TestGetNodeDataWithUnfoundNRT(t *testing.T) {
	podLister := &fakePodLister{
		pods:   []*corev1.Pod{},
		filter: podprovider.IsPodRelevantShared,
	}
	fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
	if err != nil {
		t.Fatal(err)
	}
	nrtCache := mustOverReserve(t, fakeClient, podLister)

	gotNRT, gotPods, err := nrtCache.getNodeData(context.Background(), testr.New(t), "node-not-found", false)
	if err == nil {
		t.Errorf("expected error, got nil")
	}
	if gotNRT != nil {
		t.Errorf("expected nil NRT, got %+v", gotNRT)
	}
	if gotPods != nil {
		t.Errorf("expected nil pods, got %+v", gotPods)
	}
}

func TestGetNodeDataWithoutPods(t *testing.T) {
	listerErr := errors.New("pod lister should not be called")

	tcases := []struct {
		description   string
		nodeName      string
		wantErr       bool
		wantNRTName   string
		wantPodsEmpty bool
	}{
		{
			description:   "returns NRT without listing pods when withPods is false",
			nodeName:      "node1",
			wantNRTName:   "node1",
			wantPodsEmpty: true,
		},
		{
			description: "still requires NRT to exist",
			nodeName:    "node-not-found",
			wantErr:     true,
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			podLister := &fakePodLister{
				pods: []*corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: "namespace1",
							Name:      "pod1",
						},
						Spec: corev1.PodSpec{
							NodeName: "node1",
						},
						Status: corev1.PodStatus{
							Phase: corev1.PodRunning,
						},
					},
				},
				err:    listerErr,
				filter: podprovider.IsPodRelevantShared,
			}
			fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
			if err != nil {
				t.Fatal(err)
			}
			nrtCache := mustOverReserve(t, fakeClient, podLister)

			gotNRT, gotPods, err := nrtCache.getNodeData(context.Background(), testr.New(t), tcase.nodeName, false)
			if tcase.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if gotNRT != nil {
					t.Errorf("expected nil NRT, got %+v", gotNRT)
				}
				if gotPods != nil {
					t.Errorf("expected nil pods, got %+v", gotPods)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotNRT == nil || gotNRT.Name != tcase.wantNRTName {
				t.Fatalf("expected NRT for %s, got %+v", tcase.wantNRTName, gotNRT)
			}
			if tcase.wantPodsEmpty && gotPods != nil {
				t.Errorf("expected nil pods when withPods is false, got %+v", gotPods)
			}
		})
	}
}

func TestMakeNRTUpdatesConfigChangedPods(t *testing.T) {
	listerErr := errors.New("pod lister should not be called when withPods is false")
	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "namespace1",
			Name:      "pod1",
		},
		Spec: corev1.PodSpec{
			NodeName: "node1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
		},
	}

	tcases := []struct {
		description    string
		preemptionMode apiconfig.PreemptionMode
		podLister      *fakePodLister
		wantUpdates    int
		wantPods       bool
	}{
		{
			description:    "preemption disabled skips pod listing for config changed nodes",
			preemptionMode: apiconfig.PreemptionDisabled,
			podLister: &fakePodLister{
				err:    listerErr,
				filter: podprovider.IsPodRelevantShared,
			},
			wantUpdates: 1,
		},
		{
			description:    "preemption enabled lists pods for config changed nodes",
			preemptionMode: apiconfig.PreemptionEnabled,
			podLister: &fakePodLister{
				pods:   []*corev1.Pod{runningPod},
				filter: podprovider.IsPodRelevantShared,
			},
			wantUpdates: 1,
			wantPods:    true,
		},
		{
			description:    "preemption enabled fails when pod listing fails",
			preemptionMode: apiconfig.PreemptionEnabled,
			podLister: &fakePodLister{
				err:    listerErr,
				filter: podprovider.IsPodRelevantShared,
			},
			wantUpdates: 0,
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
			if err != nil {
				t.Fatal(err)
			}
			nrtCache, err := NewOverReserve(context.Background(), testr.New(t), nil, fakeClient, tcase.podLister, tcase.preemptionMode)
			if err != nil {
				t.Fatalf("unexpected error creating cache: %v", err)
			}
			t.Cleanup(nrtCache.Close)

			updates := nrtCache.MakeNRTUpdates(context.Background(), testr.New(t), DesyncedNodes{
				ConfigChanged: []string{"node1"},
			})
			if len(updates) != tcase.wantUpdates {
				t.Fatalf("expected %d updates, got %d", tcase.wantUpdates, len(updates))
			}
			if tcase.wantUpdates == 0 {
				return
			}
			if updates[0].nrt == nil || updates[0].nrt.Name != "node1" {
				t.Fatalf("expected NRT for node1, got %+v", updates[0].nrt)
			}
			if tcase.wantPods {
				if len(updates[0].pods) != 1 {
					t.Fatalf("expected pods in update, got %+v", updates[0].pods)
				}
			} else if len(updates[0].pods) != 0 {
				t.Errorf("expected no pods in update, got %+v", updates[0].pods)
			}
		})
	}
}

func TestGetNodeDataPodListerError(t *testing.T) {
	podLister := &fakePodLister{
		err:    errors.New("failed to list pods"),
		filter: podprovider.IsPodRelevantShared,
	}
	fakeClient, err := tu.NewFakeClient(makeTestNRT("node1"))
	if err != nil {
		t.Fatal(err)
	}
	nrtCache := mustOverReserve(t, fakeClient, podLister)

	gotNRT, gotPods, err := nrtCache.getNodeData(context.Background(), testr.New(t), "node1", true)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if gotNRT != nil {
		t.Errorf("expected nil NRT on pod lister error, got %+v", gotNRT)
	}
	if gotPods != nil {
		t.Errorf("expected nil pods on pod lister error, got %+v", gotPods)
	}
}

func TestNRTUpdateForFlush(t *testing.T) {
	nrt := makeTestNRT("node1")
	pods := []podData{{
		Namespace:          "namespace1",
		Name:               "pod1",
		ExclusiveResources: ExclusiveResourceAlloc,
	}}

	tcases := []struct {
		description    string
		preemptionMode apiconfig.PreemptionMode
		wantPods       bool
	}{
		{
			description:    "preemption disabled drops pods",
			preemptionMode: apiconfig.PreemptionDisabled,
		},
		{
			description:    "preemption enabled keeps pods",
			preemptionMode: apiconfig.PreemptionEnabled,
			wantPods:       true,
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			fakeClient, err := tu.NewFakeClient(nrt)
			if err != nil {
				t.Fatal(err)
			}
			nrtCache, err := NewOverReserve(context.Background(), testr.New(t), nil, fakeClient, &fakePodLister{}, tcase.preemptionMode)
			if err != nil {
				t.Fatalf("unexpected error creating cache: %v", err)
			}
			t.Cleanup(nrtCache.Close)

			got := nrtCache.nrtUpdateForFlush(nrt, pods)
			if got.nrt != nrt {
				t.Fatalf("NRT should not change %p, got %p", nrt, got.nrt)
			}
			if tcase.wantPods {
				if diff := cmp.Diff(got.pods, pods); diff != "" {
					t.Errorf("unexpected pods: %s", diff)
				}
			} else if len(got.pods) != 0 {
				t.Errorf("expected no pods, got %v", got.pods)
			}
		})
	}
}

func TestOverresevedGetCachedNRTCopyWithForeignPods(t *testing.T) {
	testNodeName := "worker-node-G"
	nrt := makeTestNRT(testNodeName)
	pod := &corev1.Pod{} // API placeholder
	fakePodLister := &fakePodLister{}

	objs := []runtime.Object{nrt}
	fakeClient, err := tu.NewFakeClient(objs...)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	lh := testr.New(t)
	nrtCache, err := NewOverReserve(ctx, lh, nil, fakeClient, fakePodLister, apiconfig.PreemptionDisabled)
	if err != nil {
		t.Fatalf("unexpected error creating cache: %v", err)
	}
	t.Cleanup(nrtCache.Close)

	expectedNrtInfo := CachedNRTInfo{
		Generation: 0,
		Fresh:      true,
	}
	_, gotInfo := nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if !reflect.DeepEqual(gotInfo, expectedNrtInfo) {
		t.Errorf("mismatched nrt info from cache, got %+v expected %+v", gotInfo, expectedNrtInfo)
	}

	// pointless, but will force a generation increase
	gen := nrtCache.FlushNodes(lh, nrtUpdate{
		nrt: nrt,
	})
	if gen == 0 {
		t.Fatalf("FlushNodes didn't increase the generation")
	}

	// expected to mark cached data as stale (!fresh)
	nrtCache.NodeHasForeignPods(testNodeName, pod)

	_, gotInfo = nrtCache.GetCachedNRTCopy(ctx, testNodeName, pod)
	if gotInfo.Generation != gen {
		t.Errorf("mismatched generation, got %v expected %v", gotInfo.Generation, gen)
	}
	if gotInfo.Fresh {
		t.Errorf("cached data reported fresh when node has foreign pods")
	}
}

func TestRemoveAssumedPodOnTermination(t *testing.T) {
	const nodeName = "node1"

	pod1 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "cnt",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("8"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	}

	pod2 := pod1.DeepCopy()
	pod2.Name = "test2"

	tcases := []struct {
		description                string
		targetNode                 string
		podToReserve               *corev1.Pod
		podToTerminate             *corev1.Pod
		expectedClearedAssumed     bool
		expectedWithTerminatedPods bool
	}{
		{
			description:                "clears assumed overlay without WithTerminatedPods",
			targetNode:                 nodeName,
			podToReserve:               pod1,
			podToTerminate:             pod1,
			expectedClearedAssumed:     true,
			expectedWithTerminatedPods: false,
		},
		{
			description:                "marks WithTerminatedPods when not in assumed",
			targetNode:                 nodeName,
			podToReserve:               pod2,
			podToTerminate:             pod1,
			expectedClearedAssumed:     false,
			expectedWithTerminatedPods: true,
		},
		{
			description:                "ignores missing nrt node",
			targetNode:                 "ghost-node",
			podToTerminate:             pod1,
			expectedClearedAssumed:     true,
			expectedWithTerminatedPods: false,
		},
	}

	for _, tcase := range tcases {
		t.Run(tcase.description, func(t *testing.T) {
			fakeClient, err := tu.NewFakeClient()
			if err != nil {
				t.Fatal(err)
			}
			nrtCache := mustOverReserve(t, fakeClient, &fakePodLister{})
			nodeTopologies := makeDefaultTestTopology()
			for _, obj := range nodeTopologies {
				nrtCache.TestOnlyUpdateNRT(obj)
			}

			if tcase.podToReserve != nil {
				nrtCache.ReserveNodeResources(tcase.targetNode, tcase.podToReserve)
			}

			nrtCache.RemoveAssumedPodOnTermination(tcase.targetNode, tcase.podToTerminate)

			_, infoAfter := nrtCache.GetCachedNRTCopy(t.Context(), tcase.targetNode, tcase.podToTerminate)

			if tcase.expectedWithTerminatedPods && !infoAfter.Underestimated {
				t.Fatalf("expected WithTerminatedPods when not in assumed")
			}
			if tcase.expectedClearedAssumed && infoAfter.Underestimated {
				t.Fatalf("expected WithTerminatedPods to be false because pod is in assumed resources")
			}
		})
	}
}
