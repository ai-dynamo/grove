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
	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
)

func TestTemplate(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	data, err := EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)

	t.Run("decodes revision and memoizes by UID", func(t *testing.T) {
		rev := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "rev-1", Namespace: pcs.Namespace, UID: uuid.NewUUID()},
			Data:       runtime.RawExtension{Raw: data},
		}
		first, err := Template(rev)
		require.NoError(t, err)
		assert.Equal(t, *NormalizeTemplate(&pcs.Spec.Template), *first)
		second, err := Template(rev)
		require.NoError(t, err)
		assert.Same(t, first, second)
	})

	t.Run("does not memoize revision without UID", func(t *testing.T) {
		rev := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "rev-no-uid", Namespace: pcs.Namespace, UID: types.UID("")},
			Data:       runtime.RawExtension{Raw: data},
		}
		first, err := Template(rev)
		require.NoError(t, err)
		second, err := Template(rev)
		require.NoError(t, err)
		assert.NotSame(t, first, second)
	})

	t.Run("returns error on invalid data", func(t *testing.T) {
		rev := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "rev-bad", Namespace: pcs.Namespace, UID: uuid.NewUUID()},
			Data:       runtime.RawExtension{Raw: []byte(`not-json`)},
		}
		_, err := Template(rev)
		require.ErrorContains(t, err, "could not decode ControllerRevision")
	})
}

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

// TestNormalizeTemplate verifies that a revision keeps only the fields that roll Pods.
func TestNormalizeTemplate(t *testing.T) {
	newTemplate := func() *grovecorev1beta1.PodCliqueSetTemplateSpec {
		pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
			WithPodCliqueParameters("leader", 1, nil).
			WithScalingGroupConfig("sg", []string{"worker"}, 2, 1).
			Build()
		for _, clique := range pcs.Spec.Template.Cliques {
			clique.Spec.MinAvailable = new(int32(1))
		}
		return &pcs.Spec.Template
	}
	base := NormalizeTemplate(newTemplate())
	tests := []struct {
		name        string
		edit        func(template *grovecorev1beta1.PodCliqueSetTemplateSpec)
		wantChanged bool
	}{
		{name: "clique replicas", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { tpl.Cliques[1].Spec.Replicas = 5 }},
		{name: "autoscaling", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.ScaleConfig = &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 4}
		}},
		{name: "termination delay", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.TerminationDelay = &metav1.Duration{Duration: time.Minute}
		}},
		{name: "scaling group replicas", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].Replicas = new(int32(4))
		}},
		{name: "clique order", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { slices.Reverse(tpl.Cliques) }},
		{name: "pod spec", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.PodSpec.NodeSelector = map[string]string{"pool": "gpu"}
		}},
		{name: "clique labels", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Labels = map[string]string{"app": "other"}
		}},
		{name: "priority class", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) { tpl.PriorityClassName = "high" }},
		// The template's priority class name overrides the one in a clique's pod spec.
		{name: "clique pod spec priority class", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.PodSpec.PriorityClassName = "high"
		}},
		{name: "clique minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.MinAvailable = new(int32(2))
		}},
		{name: "scaling group minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].MinAvailable = new(int32(2))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			template := newTemplate()
			tc.edit(template)
			assert.Equal(t, tc.wantChanged, !apiequality.Semantic.DeepEqual(base, NormalizeTemplate(template)))
		})
	}

	// minAvailable is copied as is. A missing value is not defaulted, since admission rejects it.
	template := newTemplate()
	template.Cliques[1].Spec.MinAvailable = nil
	template.Cliques[1].Spec.Replicas = 3
	assert.Nil(t, NormalizeTemplate(template).Cliques[1].Spec.MinAvailable)
}
