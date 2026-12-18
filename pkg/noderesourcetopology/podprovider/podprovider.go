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

package podprovider

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	coreinformers "k8s.io/client-go/informers/core/v1"
	podlisterv1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	k8scache "k8s.io/client-go/tools/cache"
	fwk "k8s.io/kube-scheduler/framework"

	apiconfig "sigs.k8s.io/scheduler-plugins/apis/config"
	"sigs.k8s.io/scheduler-plugins/pkg/noderesourcetopology/logging"
)

// PodNodeNameIndex is the informer index name for pod.Spec.NodeName.
const PodNodeNameIndex = "spec.nodeName"

type PodFilterFunc func(lh logr.Logger, pod *corev1.Pod) bool

type Lister interface {
	List(lh logr.Logger, selector labels.Selector) ([]*corev1.Pod, error)
	ListByNode(lh logr.Logger, nodeName string) ([]*corev1.Pod, error)
}

type filteredLister struct {
	lister  podlisterv1.PodLister
	indexer cache.Indexer
	filter  PodFilterFunc
}

func (fl *filteredLister) List(lh logr.Logger, selector labels.Selector) ([]*corev1.Pod, error) {
	pods, err := fl.lister.List(selector)
	if err != nil {
		return nil, err
	}
	ret := []*corev1.Pod{}
	for _, pod := range pods {
		if !fl.filter(lh, pod) {
			continue
		}
		ret = append(ret, pod)
	}
	return ret, nil
}

func (fl *filteredLister) ListByNode(lh logr.Logger, nodeName string) ([]*corev1.Pod, error) {
	objs, err := fl.indexer.ByIndex(PodNodeNameIndex, nodeName)
	if err != nil {
		return nil, err
	}
	ret := make([]*corev1.Pod, 0, len(objs))
	for _, obj := range objs {
		pod, ok := obj.(*corev1.Pod)
		if !ok {
			return nil, fmt.Errorf("expected pod, got unexpected object type %T", obj)
		}
		if !fl.filter(lh, pod) {
			continue
		}
		ret = append(ret, pod)
	}
	return ret, nil
}

// PodNodeNameIndexFunc indexes pods by Spec.NodeName. Unbound pods are omitted.
func PodNodeNameIndexFunc(obj interface{}) ([]string, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return []string{}, nil
	}
	if pod.Spec.NodeName == "" {
		return []string{}, nil
	}
	return []string{pod.Spec.NodeName}, nil
}

func NewFromHandle(lh logr.Logger, handle fwk.Handle, cacheConf *apiconfig.NodeResourceTopologyCache) (k8scache.SharedIndexInformer, Lister, error) {
	dedicated := wantsDedicatedInformer(cacheConf)
	if !dedicated {
		podHandle := handle.SharedInformerFactory().Core().V1().Pods() // shortcut
		podInformer := podHandle.Informer()
		indexer := podInformer.GetIndexer()
		if err := podInformer.AddIndexers(cache.Indexers{
			PodNodeNameIndex: PodNodeNameIndexFunc,
		}); err != nil {
			// Another scheduler profile can already have registered this index.
			if _, lookupErr := indexer.IndexKeys(PodNodeNameIndex, ""); lookupErr != nil || podInformer.IsStopped() {
				return nil, nil, fmt.Errorf("add pod node name indexer: %w", err)
			}
		}
		return podInformer, &filteredLister{
			lister:  podHandle.Lister(),
			indexer: indexer,
			filter:  IsPodRelevantShared,
		}, nil
	}

	podInformer := coreinformers.NewFilteredPodInformer(handle.ClientSet(), metav1.NamespaceAll, 0, cache.Indexers{
		PodNodeNameIndex: PodNodeNameIndexFunc,
	}, nil)
	podLister := podlisterv1.NewPodLister(podInformer.GetIndexer())

	lh.V(5).Info("start custom pod informer")
	ctx := context.Background()
	go podInformer.Run(ctx.Done())

	lh.V(5).Info("syncing custom pod informer")
	cache.WaitForCacheSync(ctx.Done(), podInformer.HasSynced)
	lh.V(5).Info("synced custom pod informer")

	return podInformer, &filteredLister{
		lister:  podLister,
		indexer: podInformer.GetIndexer(),
		filter:  IsPodRelevantDedicated,
	}, nil
}

func IsPodRelevantShared(lh logr.Logger, pod *corev1.Pod) bool {
	// we are interested only about nodes which consume resources
	return pod.Status.Phase == corev1.PodRunning
}

func IsPodRelevantDedicated(lh logr.Logger, pod *corev1.Pod) bool {
	// Every other phase we're interested into (see https://github.com/kubernetes-sigs/scheduler-plugins/pull/599).
	// Note PodUnknown is deprecated and reportedly no longer set since 2015 (!!)
	if pod.Status.Phase == corev1.PodPending {
		// this is unexpected, so we're loud about it
		lh.V(2).Info("listed pod in Pending phase, ignored", logging.KeyPodUID, logging.PodUID(pod))
		return false
	}
	if pod.Spec.NodeName == "" {
		// this is very unexpected, so we're louder about it
		lh.Info("listed pod unbound, ignored", logging.KeyPodUID, logging.PodUID(pod))
		return false
	}
	return true
}

func wantsDedicatedInformer(cacheConf *apiconfig.NodeResourceTopologyCache) bool {
	if cacheConf == nil {
		return false
	}
	if cacheConf.InformerMode == nil {
		return false
	}
	infMode := *cacheConf.InformerMode
	return infMode == apiconfig.CacheInformerDedicated
}
