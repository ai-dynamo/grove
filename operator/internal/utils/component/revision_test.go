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
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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
	revision := controllerrevision.Build(pcs, data, number, 0)
	revision.UID = uuid.NewUUID()
	return revision
}

func TestResolvePodTemplateHash(t *testing.T) {
	pcs := newRevisionTestPCS()
	revision := storeRevision(t, pcs, 1)
	revision.Annotations = map[string]string{apicommon.LabelPodCliqueSetGenerationHash: "original-generation"}
	computed := ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[0], pcs.Spec.Template.PriorityClassName)
	changed := pcs.DeepCopy()
	changed.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
	changedHash := ComputePCLQPodTemplateHash(changed.Spec.Template.Cliques[0], changed.Spec.Template.PriorityClassName)
	changedRevision := storeRevision(t, changed, 2)
	cl := testutils.SetupFakeClient(pcs, revision, changedRevision)

	tests := []struct {
		name           string
		template       *grovecorev1beta1.PodCliqueSetTemplateSpec
		existingLabels map[string]string
		// convergedHash and convergedGeneration are the hash and generation all Pods converged to.
		convergedHash       string
		convergedGeneration string
		want                string
	}{
		{
			name:     "a rolled back update keeps the hash its Pods converged to",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "original-generation",
			want:                "hash-of-another-build",
		},
		{
			name:     "the hash Pods converged to wins over an equivalent label hash",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-computed-from-another-spelling",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "original-generation",
			want:                "hash-of-another-build",
		},
		{
			name:     "Pods of another generation are not carried forward",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-the-superseded-update",
				apicommon.LabelPodCliqueSetRevision: changedRevision.Name,
			},
			convergedHash:       "hash-of-another-build",
			convergedGeneration: "unknown-generation",
			want:                computed,
		},
		{name: "a new PodClique gets the computed hash", template: &pcs.Spec.Template, want: computed},
		{
			name:     "an unchanged pod template keeps a hash computed differently",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			want: "hash-of-another-build",
		},
		{
			name:     "a changed pod template gets the computed hash",
			template: &changed.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: revision.Name,
			},
			want: changedHash,
		},
		{
			name:           "a PodClique without a revision gets the computed hash",
			template:       &pcs.Spec.Template,
			existingLabels: map[string]string{apicommon.LabelPodTemplateHash: "hash-of-another-build"},
			want:           computed,
		},
		{
			name:     "a deleted revision counts as a change",
			template: &pcs.Spec.Template,
			existingLabels: map[string]string{
				apicommon.LabelPodTemplateHash:      "hash-of-another-build",
				apicommon.LabelPodCliqueSetRevision: "deleted",
			},
			want: computed,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var existing *grovecorev1beta1.PodClique
			if tc.existingLabels != nil {
				existing = testutils.NewPodCliqueBuilder("pcs", pcs.UID, "worker", "default", 0).WithLabels(tc.existingLabels).Build()
				if tc.convergedHash != "" {
					existing.Status.CurrentPodTemplateHash = &tc.convergedHash
					existing.Status.CurrentPodCliqueSetGenerationHash = &tc.convergedGeneration
				}
			}
			hash, err := ResolvePodTemplateHash(t.Context(), cl, pcs, tc.template, "worker", existing)
			require.NoError(t, err)
			assert.Equal(t, tc.want, hash)
		})
	}
}

// All members of a clique share the hash carried forward from an existing member.
func TestResolvePCSGPodTemplateHashes(t *testing.T) {
	pcs := newRevisionTestPCS()
	revision := storeRevision(t, pcs, 1)
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithCliqueNames([]string{"worker", "leader"}).WithReplicas(2).Build()
	member := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-0-worker", "default", "pcs", pcsg.Name, 0, 0).
		WithLabels(map[string]string{
			apicommon.LabelPodTemplateHash:      "hash-of-another-build",
			apicommon.LabelPodCliqueSetRevision: revision.Name,
		}).Build()
	cl := testutils.SetupFakeClient(pcs, revision)

	hashes, err := ResolvePCSGPodTemplateHashes(t.Context(), cl, pcs, &pcs.Spec.Template, pcsg, []grovecorev1beta1.PodClique{*member})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"worker": "hash-of-another-build",
		"leader": ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[1], pcs.Spec.Template.PriorityClassName),
	}, hashes)
	assert.Equal(t, "hash-of-another-build", GetPCLQTemplateHashes(pcsg, hashes)["pcs-0-sg-1-worker"])
}

func TestResolvePCSReplicaRevisions(t *testing.T) {
	pcs := newRevisionTestPCS()
	running := storeRevision(t, pcs, 1)
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
	update := storeRevision(t, pcs, 2)
	pcs.Status.CurrentGenerationHash = new("new-generation")
	pcs.Status.UpdateRevision = update.Name
	// Replica 1 is under the coherent update, replica 0 keeps its running revision.
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
		UpdateStartedAt:   metav1.Now(),
		CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}},
	}
	labelled := func(replica int32, revision, generation string) client.Object {
		return testutils.NewPodCliqueBuilder("pcs", pcs.UID, "leader", "default", replica).
			WithLabels(map[string]string{
				apicommon.LabelPodCliqueSetRevision:       revision,
				apicommon.LabelPodCliqueSetGenerationHash: generation,
			}).Build()
	}
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithOwnerReference(apiconstants.KindPodCliqueSet, "pcs", pcs.UID).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: running.Name, apicommon.LabelPodCliqueSetGenerationHash: "old-generation"}).
		Build()
	cl := testutils.SetupFakeClient(pcs, running, update, labelled(0, running.Name, "old-generation"), labelled(1, running.Name, "old-generation"), pcsg)

	revisions, err := ResolvePCSReplicaRevisions(t.Context(), cl, pcs, []int{0, 1, 2})

	require.NoError(t, err)
	require.Len(t, revisions, 1, "replica 1 is under update and replica 2 has no resources")
	assert.Equal(t, running.Name, revisions[0].Name)
	assert.Equal(t, "old-generation", revisions[0].GenerationHash)
	assert.NotEqual(t, "other", revisions[0].Template.Cliques[0].Spec.PodSpec.Containers[0].Image, "the running template is returned")
}

// Without an active update no replica is preserved, so nothing is listed.
func TestResolvePCSReplicaRevisionsWithoutUpdate(t *testing.T) {
	pcs := newRevisionTestPCS()
	cl := testutils.SetupFakeClient(pcs)

	revisions, err := ResolvePCSReplicaRevisions(t.Context(), cl, pcs, []int{0, 1})

	require.NoError(t, err)
	assert.Empty(t, revisions)
}
