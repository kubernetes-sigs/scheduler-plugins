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
	"testing"

	"github.com/go-logr/logr/testr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
)

func TestIsForeignPod(t *testing.T) {
	tests := []struct {
		name          string
		profileNames  []string
		pod           *corev1.Pod
		nrtResources  sets.Set[corev1.ResourceName]
		exclusiveOnly bool
		expected      bool
	}{
		{
			name: "empty",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
			},
		},
		{
			name:         "no-node-no-profile",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
			},
		},
		{
			name:         "node-no-profile-no-devs",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:         "node-no-profile-no-devs",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					InitContainers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:         "node-no-profile-devs-only",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:         "node-no-profile-devs-only",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					InitContainers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:         "node-profile",
			profileNames: []string{"secondary-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "secondary-scheduler",
				},
			},
		},
		{
			name:         "node-multi-profile",
			profileNames: []string{"secondary-scheduler-A", "secondary-scheduler-B", "fancy-scheduler"},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "secondary-scheduler-B",
				},
			},
		},
		{
			name:          "exclusive-only-dev-in-nrt",
			profileNames:  []string{"secondary-scheduler"},
			exclusiveOnly: true,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			nrtResources: sets.New(corev1.ResourceName("veryfast.io/fpga")),
			expected:     true,
		},
		{
			name:          "exclusive-only-dev-not-in-nrt",
			profileNames:  []string{"secondary-scheduler"},
			exclusiveOnly: true,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, profileName := range tt.profileNames {
				RegisterSchedulerProfileName(testr.New(t), profileName)
			}
			defer CleanRegisteredSchedulerProfileNames()
			defer TrackAllForeignPods()

			if tt.exclusiveOnly {
				TrackOnlyForeignPodsWithExclusiveResources()
			}

			got := IsForeignPod(tt.pod, tt.nrtResources)
			if got != tt.expected {
				t.Errorf("%s: pod %q foreign status got %v expected %v", tt.name, tt.pod.Name, got, tt.expected)
			}
		})
	}
}

func TestIsOwnPod(t *testing.T) {
	const thisProfile = "secondary-scheduler"

	tests := []struct {
		name         string
		profileName  string
		pod          *corev1.Pod
		nrtResources sets.Set[corev1.ResourceName]
		expected     bool
	}{
		{
			name:        "empty",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
			},
		},
		{
			name:        "no-node-with-matching-scheduler",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					SchedulerName: thisProfile,
				},
			},
		},
		{
			name:        "node-other-scheduler-with-exclusive",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "other-scheduler",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
		},
		{
			name:        "node-matching-profile-without-exclusive",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: thisProfile,
				},
			},
		},
		{
			name:        "node-matching-profile-guaranteed-cpu-memory",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: thisProfile,
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:        "node-matching-profile-regular-init-containers-not-exclusive",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: thisProfile,
					InitContainers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
		},
		{
			name:        "other-nrt-profile-is-not-own",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "secondary-scheduler-B",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
		},
		{
			name:        "matching-profile-dev-in-nrt",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: thisProfile,
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			nrtResources: sets.New(corev1.ResourceName("veryfast.io/fpga")),
			expected:     true,
		},
		{
			name:        "matching-profile-dev-not-in-nrt",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: thisProfile,
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
		},
		{
			name:        "other-scheduler-dev-in-nrt",
			profileName: thisProfile,
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "other-scheduler",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceName("veryfast.io/fpga"): resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
			nrtResources: sets.New(corev1.ResourceName("veryfast.io/fpga")),
		},
		{
			name:        "default-scheduler-profile-match",
			profileName: "default-scheduler",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName:      "random-node",
					SchedulerName: "default-scheduler",
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name:        "default-scheduler-profile-empty-scheduler-name-not-own",
			profileName: "default-scheduler",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					NodeName: "random-node",
					// empty SchedulerName does not match "default-scheduler" (strict equality)
					Containers: []corev1.Container{
						{
							Name: "cnt",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("4"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsOwnPod(tt.pod, tt.profileName, tt.nrtResources)
			if got != tt.expected {
				t.Errorf("%s: pod %q own status got %v expected %v", tt.name, tt.pod.Name, got, tt.expected)
			}
		})
	}
}
