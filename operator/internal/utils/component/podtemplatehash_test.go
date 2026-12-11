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

package component

import (
	"fmt"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
)

func TestResolvePodTemplateHash(t *testing.T) {
	pcs := newRevisionTestPCS()
	revision := storeRevision(t, pcs, 1)
	revision.Annotations = map[string]string{apicommon.LabelPodCliqueSetGenerationHash: "original-generation"}
	computed := ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[0], pcs.Spec.Template.PriorityClassName)
	changed := pcs.DeepCopy()
	changed.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
	changedHash := ComputePCLQPodTemplateHash(changed.Spec.Template.Cliques[0], changed.Spec.Template.PriorityClassName)
	changedRevision := storeRevision(t, changed, 2)
	revisions := []appsv1.ControllerRevision{*revision, *changedRevision}

	// Revision without the generation-hash annotation, to test rollback when that annotation is absent.
	unannotatedPCS := newRevisionTestPCS()
	unannotatedRevision := storeRevision(t, unannotatedPCS, 1)
	unannotatedChanged := unannotatedPCS.DeepCopy()
	unannotatedChanged.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
	unannotatedChangedRevision := storeRevision(t, unannotatedChanged, 2)
	unannotatedRevisions := []appsv1.ControllerRevision{*unannotatedRevision, *unannotatedChangedRevision}

	tests := []struct {
		name           string
		revisions      []appsv1.ControllerRevision
		pcs            *grovecorev1beta1.PodCliqueSet
		template       *grovecorev1beta1.PodCliqueSetTemplateSpec
		existingLabels map[string]string
		// convergedHash, convergedRevision and convergedGeneration are the status fields recorded on existing.
		convergedHash       string
		convergedRevision   string
		convergedGeneration string
		wantHash            string
		wantReason          PodTemplateHashResolutionReason
	}{
		{
			name:     "a rolled back update keeps the hash its Pods converged to via Status.CurrentRevision",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:     "hash-of-another-build",
			convergedRevision: revision.Name,
			wantHash:          "hash-of-another-build",
			wantReason:        PodTemplateHashReasonPreserved,
		},
		{
			name:      "a rolled back update with Status.CurrentRevision succeeds even when the generation-hash annotation is removed",
			revisions: unannotatedRevisions,
			pcs:       unannotatedPCS,
			template:  &unannotatedPCS.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: unannotatedChangedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedRevision:   unannotatedRevision.Name,
			convergedGeneration: "original-generation",
			wantHash:            "hash-of-another-build",
			wantReason:          PodTemplateHashReasonPreserved,
		},
		{
			name:     "a legacy rolled back update without Status.CurrentRevision resolves via generation-hash annotation",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "original-generation",
			wantHash:            "hash-of-another-build",
			wantReason:          PodTemplateHashReasonPreserved,
		},
		{
			name:      "a legacy rolled back update with the generation-hash annotation removed falls back with history unavailable",
			revisions: unannotatedRevisions,
			pcs:       unannotatedPCS,
			template:  &unannotatedPCS.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: unannotatedChangedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "original-generation",
			wantHash:            computed,
			wantReason:          PodTemplateHashReasonHistoryUnavailableFallback,
		},
		{
			name:     "the hash Pods converged to wins over an equivalent label hash",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-computed-from-another-spelling",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedRevision:   revision.Name,
			convergedGeneration: "original-generation",
			wantHash:            "hash-of-another-build",
			wantReason:          PodTemplateHashReasonPreserved,
		},
		{
			name:     "Pods of an unknown generation fall back with history unavailable",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "unknown-generation",
			wantHash:            computed,
			wantReason:          PodTemplateHashReasonHistoryUnavailableFallback,
		},
		{
			name:       "a new PodClique gets the computed hash",
			template:   &pcs.Spec.Template,
			wantHash:   computed,
			wantReason: PodTemplateHashReasonComputed,
		},
		{
			name:     "an unchanged pod template keeps a hash computed differently",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			wantHash:   "hash-of-another-build",
			wantReason: PodTemplateHashReasonPreserved,
		},
		{
			name:     "a changed pod template gets the computed hash",
			template: &changed.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			wantHash:   changedHash,
			wantReason: PodTemplateHashReasonTemplateChanged,
		},
		{
			name:           "a PodClique without a revision uses legacy fallback",
			template:       &pcs.Spec.Template,
			existingLabels: map[string]string{apicommon.LabelPodTemplateHash: "hash-of-another-build"},
			wantHash:       computed,
			wantReason:     PodTemplateHashReasonLegacyFallback,
		},
		{
			name:                "a legacy PodClique with converged generation hash but no revision markers uses legacy fallback",
			template:            &changed.Spec.Template,
			existingLabels:      map[string]string{apicommon.LabelPodTemplateHash: "hash-of-another-build"},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "legacy-generation-not-in-revisions",
			wantHash:            changedHash,
			wantReason:          PodTemplateHashReasonLegacyFallback,
		},
		{
			name:     "a deleted revision falls back to the computed hash with history unavailable",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: "deleted",
			},
			wantHash:   computed,
			wantReason: PodTemplateHashReasonHistoryUnavailableFallback,
		},
		{
			name:     "a deleted Status.CurrentRevision falls back with history unavailable",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:     "hash-of-another-build",
			convergedRevision: "deleted",
			wantHash:          computed,
			wantReason:        PodTemplateHashReasonHistoryUnavailableFallback,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testRevisions := revisions
			if tc.revisions != nil {
				testRevisions = tc.revisions
			}
			testPCS := pcs
			if tc.pcs != nil {
				testPCS = tc.pcs
			}
			var existing *grovecorev1beta1.PodClique
			if tc.existingLabels != nil {
				existing = testutils.NewPodCliqueBuilder("pcs", testPCS.UID, "worker", "default", 0).WithLabels(tc.existingLabels).Build()
				if tc.convergedHash != "" {
					existing.Status.CurrentPodTemplateHash = &tc.convergedHash
				}
				if tc.convergedRevision != "" {
					existing.Status.CurrentRevision = tc.convergedRevision
				}
				if tc.convergedGeneration != "" {
					existing.Status.CurrentPodCliqueSetGenerationHash = &tc.convergedGeneration
				}
			}
			resolution, err := ResolvePodTemplateHash(testRevisions, tc.template, "worker", existing)
			require.NoError(t, err)
			assert.Equal(t, tc.wantHash, resolution.Hash)
			assert.Equal(t, tc.wantReason, resolution.Reason)
		})
	}
}

// All members of a clique share the hash carried forward from an existing member.
func TestResolvePCSGPodTemplateHashes(t *testing.T) {
	pcs := newRevisionTestPCS()
	revision := storeRevision(t, pcs, 1)
	changed := pcs.DeepCopy()
	changed.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
	changedRevision := storeRevision(t, changed, 2)
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithCliqueNames([]string{"worker", "leader"}).WithReplicas(2).Build()

	t.Run("carries forward hash from an unchanged member to all replicas of the clique", func(t *testing.T) {
		member := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-0-worker", "default", "pcs", pcsg.Name, 0, 0).
			WithLabels(map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			}).Build()

		res, err := ResolvePCSGPodTemplateHashes([]appsv1.ControllerRevision{*revision}, &pcs.Spec.Template, pcsg, []grovecorev1beta1.PodClique{*member})

		require.NoError(t, err)
		assert.Equal(t, map[string]string{
			"worker": "hash-of-another-build",
			"leader": ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[1], pcs.Spec.Template.PriorityClassName),
		}, res.HashByClique)
		assert.Empty(t, res.HistoryUnavailableCliques)
		assert.Equal(t, "hash-of-another-build", GetPCLQTemplateHashes(pcsg, res.HashByClique)["pcs-0-sg-1-worker"])
	})

	t.Run("skips a member whose template differs and adopts a later matching member on rollback", func(t *testing.T) {
		member0 := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-0-worker", "default", "pcs", pcsg.Name, 0, 0).
			WithLabels(map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-changed-build",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			}).Build()
		member1 := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-1-worker", "default", "pcs", pcsg.Name, 0, 1).
			WithLabels(map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-original-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			}).Build()

		res, err := ResolvePCSGPodTemplateHashes(
			[]appsv1.ControllerRevision{*revision, *changedRevision},
			&pcs.Spec.Template,
			pcsg,
			[]grovecorev1beta1.PodClique{*member0, *member1},
		)

		require.NoError(t, err)
		assert.Equal(t, "hash-of-original-build", res.HashByClique["worker"])
		assert.Empty(t, res.HistoryUnavailableCliques)
	})

	t.Run("reports cliques that fell back due to unavailable revision history", func(t *testing.T) {
		member := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-0-worker", "default", "pcs", pcsg.Name, 0, 0).
			WithLabels(map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: "deleted-revision",
			}).Build()

		res, err := ResolvePCSGPodTemplateHashes([]appsv1.ControllerRevision{*revision}, &pcs.Spec.Template, pcsg, []grovecorev1beta1.PodClique{*member})

		require.NoError(t, err)
		assert.Equal(t, ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[0], pcs.Spec.Template.PriorityClassName), res.HashByClique["worker"])
		assert.Equal(t, []string{"worker"}, res.HistoryUnavailableCliques)
	})
}

func TestCliqueTemplatesEqual(t *testing.T) {
	base := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		WithPodCliqueParameters("leader", 1, nil).
		Build().Spec.Template

	tests := []struct {
		name     string
		mutate   func(template *grovecorev1beta1.PodCliqueSetTemplateSpec)
		expected bool
	}{
		{name: "identical", mutate: func(*grovecorev1beta1.PodCliqueSetTemplateSpec) {}, expected: true},
		{
			name: "changed image",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
			},
			expected: false,
		},
		{
			name: "changed labels",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Labels = map[string]string{"k": "v"}
			},
			expected: false,
		},
		{
			name: "changed annotations",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Annotations = map[string]string{"k": "v"}
			},
			expected: false,
		},
		{
			name:     "changed priority class",
			mutate:   func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) { template.PriorityClassName = "high" },
			expected: false,
		},
		{
			name: "changed clique pod spec priority class is ignored",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.PodSpec.PriorityClassName = "high"
			},
			expected: true,
		},
		{
			name:     "changed replicas are ignored",
			mutate:   func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) { template.Cliques[0].Spec.Replicas = 7 },
			expected: true,
		},
		{
			name: "changed other clique is ignored",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[1].Spec.PodSpec.Containers[0].Image = "other"
			},
			expected: true,
		},
		{
			name: "empty labels equal missing labels",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Labels = map[string]string{}
				template.Cliques[0].Spec.PodSpec.Tolerations = []corev1.Toleration{}
			},
			expected: true,
		},
		{
			name: "reordered cliques are equal",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0], template.Cliques[1] = template.Cliques[1], template.Cliques[0]
			},
			expected: true,
		},
		{
			name: "missing clique",
			mutate: func(template *grovecorev1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques = template.Cliques[1:]
			},
			expected: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			changed := base.DeepCopy()
			tc.mutate(changed)
			assert.Equal(t, tc.expected, CliqueTemplatesEqual(&base, changed, base.Cliques[0].Name))
		})
	}
	assert.False(t, CliqueTemplatesEqual(nil, &base, base.Cliques[0].Name))
}

func newRevisionTestPCS() *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder("pcs", "default", uuid.NewUUID()).
		WithReplicas(2).
		WithPodCliqueParameters("worker", 1, nil).
		WithPodCliqueParameters("leader", 1, nil).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}).
		Build()
}

// storeRevision stores the template of pcs in a ControllerRevision and returns it.
func storeRevision(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet, number int64) *appsv1.ControllerRevision {
	t.Helper()
	data, err := controllerrevision.EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	return testutils.NewControllerRevision(fmt.Sprintf("%s-rev-%d", pcs.Name, number), pcs, data, number)
}
