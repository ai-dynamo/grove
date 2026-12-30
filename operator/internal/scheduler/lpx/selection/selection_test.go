// Copyright 2026 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package selection_test

import (
	"context"
	"errors"
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/lpx/selection"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const namespace = "default"

func TestUsesLPX(t *testing.T) {
	one := resource.MustParse("1")
	container := func(name string, requests, limits corev1.ResourceList) corev1.Container {
		return corev1.Container{Name: name, Resources: corev1.ResourceRequirements{Requests: requests, Limits: limits}}
	}

	tests := []struct {
		name       string
		containers []corev1.Container
		want       bool
	}{
		{name: "no containers", want: false},
		{
			name:       "only CPU and GPU",
			containers: []corev1.Container{container("main", corev1.ResourceList{corev1.ResourceCPU: one, "nvidia.com/gpu": one}, nil)},
			want:       false,
		},
		{
			name:       "lpu.nvidia.com/lpu in requests",
			containers: []corev1.Container{container("main", corev1.ResourceList{"lpu.nvidia.com/lpu": one}, nil)},
			want:       true,
		},
		{
			name:       "lpu.nvidia.com/lpu in limits",
			containers: []corev1.Container{container("main", nil, corev1.ResourceList{"lpu.nvidia.com/lpu": one})},
			want:       true,
		},
		{
			name:       "nvidia.com/lpu in requests",
			containers: []corev1.Container{container("main", corev1.ResourceList{"nvidia.com/lpu": one}, nil)},
			want:       true,
		},
		{
			name:       "nvidia.com/lpu in limits",
			containers: []corev1.Container{container("main", nil, corev1.ResourceList{"nvidia.com/lpu": one})},
			want:       true,
		},
		{
			name: "LPX resource in a second container",
			containers: []corev1.Container{
				container("sidecar", corev1.ResourceList{corev1.ResourceCPU: one}, nil),
				container("main", nil, corev1.ResourceList{"nvidia.com/lpu": one}),
			},
			want: true,
		},
		{
			name:       "similar but different resource name",
			containers: []corev1.Container{container("main", corev1.ResourceList{"example.com/lpu": one}, nil)},
			want:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, selection.UsesLPX(corev1.PodSpec{Containers: tc.containers}))
		})
	}
}

func TestPodCliqueUsesFallback(t *testing.T) {
	tests := []struct {
		name         string
		objects      []client.Object
		key          string
		injectGetErr bool
		want         bool
		wantNotFound bool
		wantErr      bool
	}{
		{name: "PodClique without an LPX resource falls back", objects: []client.Object{podClique("cpu", false)}, key: "cpu", want: true},
		{name: "PodClique with an LPX resource stays on LPX", objects: []client.Object{podClique("lpx", true)}, key: "lpx", want: false},
		{name: "missing PodClique is an error", key: "missing", wantErr: true, wantNotFound: true},
		{name: "Get failure is an error", objects: []client.Object{podClique("cpu", false)}, key: "cpu", injectGetErr: true, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			key := client.ObjectKey{Namespace: namespace, Name: tc.key}
			builder := testutils.NewTestClientBuilder().WithObjects(tc.objects...)
			injectedErr := apierrors.NewInternalError(assert.AnError)
			if tc.injectGetErr {
				builder = builder.RecordErrorForObjects(testutils.ClientMethodGet, injectedErr, key)
			}

			got, err := selection.PodCliqueUsesFallback(context.Background(), builder.Build(), key)

			if !tc.wantErr {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.key)
			if tc.wantNotFound {
				assert.True(t, apierrors.IsNotFound(err))
			}
			if tc.injectGetErr {
				assert.True(t, errors.Is(err, injectedErr))
			}
		})
	}
}

func TestProjectPodGang(t *testing.T) {
	tests := []struct {
		name       string
		groups     []string
		objects    []client.Object
		wantGroups []string
		wantErr    bool
	}{
		{name: "no groups", wantGroups: []string{}},
		{
			name:       "keeps only the groups that fall back, in order",
			groups:     []string{"cpu-a", "lpx-a", "cpu-b", "lpx-b"},
			objects:    []client.Object{podClique("cpu-a", false), podClique("lpx-a", true), podClique("cpu-b", false), podClique("lpx-b", true)},
			wantGroups: []string{"cpu-a", "cpu-b"},
		},
		{
			name:       "every group on LPX leaves nothing to fall back",
			groups:     []string{"lpx-a"},
			objects:    []client.Object{podClique("lpx-a", true)},
			wantGroups: []string{},
		},
		{
			name:    "a group whose PodClique is missing is an error",
			groups:  []string{"cpu-a", "missing"},
			objects: []client.Object{podClique("cpu-a", false)},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			podGang := testPodGang(tc.groups...)
			original := podGang.DeepCopy()
			cl := testutils.NewTestClientBuilder().WithObjects(tc.objects...).Build()

			projected, err := selection.ProjectPodGang(context.Background(), cl, podGang)

			assert.Equal(t, original, podGang, "the input PodGang must not be modified")
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "default/gang")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, podGang.ObjectMeta, projected.ObjectMeta)
			assert.Equal(t, podGang.Spec.PriorityClassName, projected.Spec.PriorityClassName)
			names := make([]string, 0, len(projected.Spec.PodGroups))
			for _, group := range projected.Spec.PodGroups {
				names = append(names, group.Name)
				assert.Equal(t, int32(2), group.MinReplicas, "a kept group is copied whole")
			}
			assert.Equal(t, tc.wantGroups, names)
		})
	}
}

func podClique(name string, usesLPX bool) *grovecorev1beta1.PodClique {
	resources := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
	if usesLPX {
		resources["nvidia.com/lpu"] = resource.MustParse("1")
	}
	return &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: grovecorev1beta1.PodCliqueSpec{
			PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Requests: resources}}}},
		},
	}
}

func testPodGang(groups ...string) *groveschedulerv1alpha1.PodGang {
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "gang",
			Namespace:   namespace,
			Labels:      map[string]string{"app": "inference"},
			Annotations: map[string]string{"note": "kept"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{PriorityClassName: "high"},
	}
	for _, name := range groups {
		podGang.Spec.PodGroups = append(podGang.Spec.PodGroups, groveschedulerv1alpha1.PodGroup{
			Name:          name,
			MinReplicas:   2,
			PodReferences: []groveschedulerv1alpha1.NamespacedName{{Namespace: namespace, Name: name + "-0"}},
		})
	}
	return podGang
}
