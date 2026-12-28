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

package controllerrevision

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
)

func TestEncodeDecodeTemplateRoundTrips(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()

	data, err := EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)

	// Preserve the exact payload shape and field order: these bytes determine the revision name.
	templateData, err := json.Marshal(NormalizeTemplate(&pcs.Spec.Template))
	require.NoError(t, err)
	assert.Equal(t, `{"apiVersion":"grove.io/v1beta1","podCliqueSetTemplateSpec":`+string(templateData)+`}`, string(data))

	decoded, err := DecodeTemplate(data)
	require.NoError(t, err)
	assert.Equal(t, *NormalizeTemplate(&pcs.Spec.Template), *decoded)
}

func TestDecodeTemplateRejectsUnknownAPIVersion(t *testing.T) {
	_, err := DecodeTemplate([]byte(`{"apiVersion":"other/v1","podCliqueSetTemplateSpec":{}}`))
	require.ErrorContains(t, err, "unsupported PodCliqueSet revision API version")
}

func TestDecodeTemplateRejectsTrailingData(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	data, err := EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)

	_, err = DecodeTemplate(append(data, []byte(`{}`)...))
	require.Error(t, err)
}

// TestDecodeTemplateToleratesUnknownFields verifies that a revision written by a future operator,
// carrying payload fields this binary does not know about, is still decoded: the extra keys are
// ignored and the template is recovered. This is the forward-compatibility guarantee relied on
// during operator version skew.
func TestDecodeTemplateToleratesUnknownFields(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	data, err := EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)

	// Inject an unknown top-level field, mimicking a newer payload shape.
	var payload map[string]any
	require.NoError(t, json.Unmarshal(data, &payload))
	payload["futureField"] = "value"
	withUnknown, err := json.Marshal(payload)
	require.NoError(t, err)

	decoded, err := DecodeTemplate(withUnknown)
	require.NoError(t, err)
	assert.Equal(t, *NormalizeTemplate(&pcs.Spec.Template), *decoded)
}

// TestNormalizeTemplate verifies that the full PodCliqueSetTemplateSpec is preserved while slice order
// of cliques and scaling groups is canonicalized.
func TestNormalizeTemplate(t *testing.T) {
	base := NormalizeTemplate(newTestTemplate())
	tests := []struct {
		name        string
		edit        func(template *grovecorev1beta1.PodCliqueSetTemplateSpec)
		wantChanged bool
	}{
		{name: "clique order", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { slices.Reverse(tpl.Cliques) }},
		{name: "scaling group order", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { slices.Reverse(tpl.PodCliqueScalingGroupConfigs) }},
		{name: "clique replicas", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { tpl.Cliques[1].Spec.Replicas = 5 }},
		{name: "autoscaling", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.ScaleConfig = &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 4}
		}},
		{name: "termination delay", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.TerminationDelay = &metav1.Duration{Duration: time.Minute}
		}},
		{name: "scaling group replicas", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].Replicas = new(int32(4))
		}},
		{name: "scaling group annotations", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].Annotations = map[string]string{"key": "value"}
		}},
		{name: "pod spec", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.PodSpec.NodeSelector = map[string]string{"pool": "gpu"}
		}},
		{name: "clique labels", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Labels = map[string]string{"app": "other"}
		}},
		{name: "priority class", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { tpl.PriorityClassName = "high" }},
		{name: "clique minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.MinAvailable = new(int32(2))
		}},
		{name: "scaling group minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].MinAvailable = new(int32(2))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			template := newTestTemplate()
			tc.edit(template)
			assert.Equal(t, tc.wantChanged, !apiequality.Semantic.DeepEqual(base, NormalizeTemplate(template)))
		})
	}

	// minAvailable is copied as is. A missing value is not defaulted, since admission rejects it.
	template := newTestTemplate()
	template.Cliques[1].Spec.MinAvailable = nil
	template.Cliques[1].Spec.Replicas = 3
	normalized := NormalizeTemplate(template)
	assert.Nil(t, normalized.Cliques[1].Spec.MinAvailable)

	// Input slice order is not mutated.
	unsorted := newTestTemplate()
	slices.Reverse(unsorted.Cliques)
	firstBefore := unsorted.Cliques[0].Name
	_ = NormalizeTemplate(unsorted)
	assert.Equal(t, firstBefore, unsorted.Cliques[0].Name)
}

func TestNormalizeTemplateStartupTypeCliqueOrder(t *testing.T) {
	for _, tc := range []struct {
		name        string
		startupType *grovecorev1beta1.CliqueStartupType
		wantSorted  bool
	}{
		{name: "nil startup type sorts cliques", startupType: nil, wantSorted: true},
		{name: "AnyOrder sorts cliques", startupType: new(grovecorev1beta1.CliqueStartupTypeAnyOrder), wantSorted: true},
		{name: "InOrder preserves clique order", startupType: new(grovecorev1beta1.CliqueStartupTypeInOrder), wantSorted: false},
		{name: "Explicit preserves clique order", startupType: new(grovecorev1beta1.CliqueStartupTypeExplicit), wantSorted: false},
		{name: "unknown startup type preserves clique order", startupType: new(grovecorev1beta1.CliqueStartupType("unknown")), wantSorted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := newTestTemplate()
			original.StartupType = tc.startupType
			reversed := newTestTemplate()
			reversed.StartupType = tc.startupType
			slices.Reverse(reversed.Cliques)

			normalizedOriginal := NormalizeTemplate(original)
			normalizedReversed := NormalizeTemplate(reversed)
			assert.Equal(t, tc.wantSorted, apiequality.Semantic.DeepEqual(normalizedOriginal, normalizedReversed))
			if !tc.wantSorted {
				assert.Equal(t, reversed.Cliques[0].Name, normalizedReversed.Cliques[0].Name)
			}
		})
	}
}

func newTestTemplate() *grovecorev1beta1.PodCliqueSetTemplateSpec {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("leader", 1, nil).
		WithScalingGroupConfig("sg-a", []string{"worker"}, 2, 1).
		WithScalingGroupConfig("sg-b", []string{"worker-b"}, 1, 1).
		Build()
	for _, clique := range pcs.Spec.Template.Cliques {
		clique.Spec.MinAvailable = new(int32(1))
	}
	return &pcs.Spec.Template
}
