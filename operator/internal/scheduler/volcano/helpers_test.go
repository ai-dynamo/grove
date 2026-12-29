// Copyright 2026 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package volcano

import (
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestValidateTopologyConstraints(t *testing.T) {
	constraint := &grovecorev1beta1.TopologyConstraint{}
	tests := []struct {
		name        string
		template    grovecorev1beta1.PodCliqueSetTemplateSpec
		errContains string
	}{
		{
			name: "no constraints",
			template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques:                      []*grovecorev1beta1.PodCliqueTemplateSpec{{Name: "worker"}},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{{Name: "sg"}},
			},
		},
		{
			name:        "constraint on the PodCliqueSet",
			template:    grovecorev1beta1.PodCliqueSetTemplateSpec{TopologyConstraint: constraint},
			errContains: "topologyConstraint on PodCliqueSet",
		},
		{
			name: "constraint on a PodClique",
			template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{{Name: "leader"}, {Name: "worker", TopologyConstraint: constraint}},
			},
			errContains: `topologyConstraint on PodClique "worker"`,
		},
		{
			name: "constraint on a PodCliqueScalingGroup",
			template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques:                      []*grovecorev1beta1.PodCliqueTemplateSpec{{Name: "worker"}},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{{Name: "sg", TopologyConstraint: constraint}},
			},
			errContains: `topologyConstraint on PodCliqueScalingGroup "sg"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{Spec: grovecorev1beta1.PodCliqueSetSpec{Template: tc.template}}
			err := validateTopologyConstraints(pcs)
			if tc.errContains == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}

func TestMinMemberForPodGang(t *testing.T) {
	tests := []struct {
		name        string
		minReplicas []int32
		want        int32
	}{
		{name: "no groups", want: 1},
		{name: "every group at zero", minReplicas: []int32{0, 0}, want: 1},
		{name: "sum of the groups", minReplicas: []int32{2, 0, 3}, want: 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, minMemberForPodGang(podGangWithMinReplicas(tc.minReplicas...)))
		})
	}
}

func TestSubGroupPoliciesForPodGang(t *testing.T) {
	tests := []struct {
		name        string
		minReplicas []int32
		wantSizes   []int32
	}{
		{name: "no groups", wantSizes: []int32{}},
		{name: "a group at zero gets size one", minReplicas: []int32{0, 4}, wantSizes: []int32{1, 4}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			policies := subGroupPoliciesForPodGang(podGangWithMinReplicas(tc.minReplicas...))
			sizes := make([]int32, 0, len(policies))
			for _, policy := range policies {
				require.NotNil(t, policy.SubGroupSize)
				sizes = append(sizes, *policy.SubGroupSize)
				require.NotNil(t, policy.MinSubGroups)
				assert.Equal(t, int32(1), *policy.MinSubGroups)
			}
			assert.Equal(t, tc.wantSizes, sizes)
		})
	}
}

func TestSubGroupPoliciesForPodGangSelectsTheGroupsPods(t *testing.T) {
	policies := subGroupPoliciesForPodGang(podGangWithMinReplicas(2))
	require.Len(t, policies, 1)

	policy := policies[0]
	assert.Equal(t, "a", policy.Name)
	assert.Equal(t, &metav1.LabelSelector{MatchLabels: map[string]string{apicommon.LabelPodClique: "a"}}, policy.LabelSelector)
	assert.Equal(t, []string{apicommon.LabelPodClique}, policy.MatchLabelKeys)
}

func TestPodGroupCRDHasSubGroupPolicy(t *testing.T) {
	withSpec := func(specProperties map[string]apiextensionsv1.JSONSchemaProps) *apiextensionsv1.CustomResourceValidation {
		return &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
			Properties: map[string]apiextensionsv1.JSONSchemaProps{"spec": {Properties: specProperties}},
		}}
	}
	withSubGroupPolicy := withSpec(map[string]apiextensionsv1.JSONSchemaProps{"subGroupPolicy": {}})

	tests := []struct {
		name     string
		versions []apiextensionsv1.CustomResourceDefinitionVersion
		want     bool
	}{
		{
			name:     "served v1beta1 with subGroupPolicy",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: true, Schema: withSubGroupPolicy}},
			want:     true,
		},
		{
			name:     "served v1beta1 without subGroupPolicy",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: true, Schema: withSpec(nil)}},
			want:     false,
		},
		{
			name: "schema without spec",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: true, Schema: &apiextensionsv1.CustomResourceValidation{
				OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Properties: map[string]apiextensionsv1.JSONSchemaProps{"status": {}}},
			}}},
			want: false,
		},
		{
			name:     "v1beta1 not served",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: false, Schema: withSubGroupPolicy}},
			want:     false,
		},
		{
			name:     "v1beta1 without a schema",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: true}},
			want:     false,
		},
		{
			name:     "v1beta1 schema without an OpenAPI schema",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1beta1", Served: true, Schema: &apiextensionsv1.CustomResourceValidation{}}},
			want:     false,
		},
		{
			name:     "no matching version",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1alpha1", Served: true, Schema: withSubGroupPolicy}},
			want:     false,
		},
		{
			name: "matching version after another version",
			versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1alpha1", Served: true, Schema: withSpec(nil)},
				{Name: "v1beta1", Served: true, Schema: withSubGroupPolicy},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			crd := &apiextensionsv1.CustomResourceDefinition{Spec: apiextensionsv1.CustomResourceDefinitionSpec{Versions: tc.versions}}
			assert.Equal(t, tc.want, podGroupCRDHasSubGroupPolicy(crd))
		})
	}
}

func podGangWithMinReplicas(minReplicas ...int32) *groveschedulerv1alpha1.PodGang {
	podGang := &groveschedulerv1alpha1.PodGang{}
	for i, n := range minReplicas {
		podGang.Spec.PodGroups = append(podGang.Spec.PodGroups, groveschedulerv1alpha1.PodGroup{Name: string(rune('a' + i)), MinReplicas: n})
	}
	return podGang
}
