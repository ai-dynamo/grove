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

package podcliquesetreplica

import (
	"testing"
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// newRevisionedPCS returns a new PodCliqueSet after its first generation change, which records its first revision.
func newRevisionedPCS(t *testing.T) (*_resource, *grovecorev1beta1.PodCliqueSet) {
	t.Helper()
	pcs := generationTestPCS()
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers = []corev1.Container{{
		Name:      "main",
		Image:     "main:v1",
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
	}}
	r := &_resource{client: testutils.SetupFakeClient(pcs.DeepCopy())}
	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, metav1.Now())
	require.NoError(t, err)
	require.True(t, initialized)
	require.NotEmpty(t, pcs.Status.UpdateRevision)
	require.Equal(t, pcs.Status.UpdateRevision, pcs.Status.CurrentRevision, "a new PodCliqueSet runs its first revision")
	return r, pcs
}

func listRevisionNames(t *testing.T, r *_resource, pcs *grovecorev1beta1.PodCliqueSet) []string {
	t.Helper()
	revisions, err := controllerrevision.ListOwned(t.Context(), r.client, pcs)
	require.NoError(t, err)
	names := make([]string, 0, len(revisions))
	for _, revision := range revisions {
		names = append(names, revision.Name)
	}
	return names
}

func TestPreparePCSGenerationChangeWithRevisions(t *testing.T) {
	tests := []struct {
		name string
		edit func(pcs *grovecorev1beta1.PodCliqueSet)
		// wantNewRevision reports that the edit stores a new template.
		wantNewRevision bool
		wantUpdate      bool
		wantRecreation  bool
	}{
		{
			name: "a quantity written differently is the same revision",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("1000m")
			},
		},
		{
			name: "changed hashing starts no update",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Status.CurrentGenerationHash = new("hash-of-an-operator-that-hashes-differently")
			},
		},
		{
			name: "a replicas edit changes nothing",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.Replicas = 4
			},
		},
		{
			// Admission accepts this edit during a PCS replica recreation, so it must not restart the recreation.
			name: "a clique pod spec priority class edit changes nothing",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.PriorityClassName = "high"
			},
		},
		{
			name: "a pod template edit starts an update",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "main:v2"
			},
			wantNewRevision: true,
			wantUpdate:      true,
		},
		{
			name: "a scheduling edit starts a recreation",
			edit: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(1))
			},
			wantNewRevision: true,
			wantUpdate:      true,
			wantRecreation:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, pcs := newRevisionedPCS(t)
			tc.edit(pcs)
			before := pcs.Status.DeepCopy()

			initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, metav1.NewTime(time.Unix(100, 0).UTC()))

			require.NoError(t, err)
			assert.False(t, initialized)
			assert.Equal(t, tc.wantNewRevision, pcs.Status.UpdateRevision != before.UpdateRevision)
			assert.Equal(t, before.CurrentRevision, pcs.Status.CurrentRevision, "CurrentRevision moves only once every replica is updated")
			if !tc.wantUpdate {
				assert.Equal(t, before.CurrentGenerationHash, pcs.Status.CurrentGenerationHash)
				assert.Nil(t, pcs.Status.UpdateProgress)
				return
			}
			assert.NotEqual(t, before.CurrentGenerationHash, pcs.Status.CurrentGenerationHash)
			require.NotNil(t, pcs.Status.UpdateProgress)
			assert.Equal(t, tc.wantRecreation, *pcs.Status.UpdateProgress.RequiresReplicaRecreation)
			assert.Equal(t, before.CurrentGenerationHash, pcs.Status.UpdateProgress.PreviousGenerationHash)
			assert.Len(t, listRevisionNames(t, r, pcs), 2)

			// The decision is stable once recorded.
			after := pcs.DeepCopy()
			_, err = r.preparePCSGenerationChange(t.Context(), pcs, metav1.NewTime(time.Unix(200, 0).UTC()))
			require.NoError(t, err)
			assert.Equal(t, after, pcs)
		})
	}
}

// Rolling back to an earlier template reuses its revision and its generation hash, so replicas that still run
// it count as updated, even when hashing changed in between.
func TestPreparePCSGenerationChangeRollbackReusesGeneration(t *testing.T) {
	r, pcs := newRevisionedPCS(t)
	originalRevision := pcs.Status.UpdateRevision
	originalGeneration := *pcs.Status.CurrentGenerationHash

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "main:v2"
	_, err := r.preparePCSGenerationChange(t.Context(), pcs, metav1.NewTime(time.Unix(100, 0).UTC()))
	require.NoError(t, err)
	require.NotEqual(t, originalGeneration, *pcs.Status.CurrentGenerationHash)

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "main:v1"
	_, err = r.preparePCSGenerationChange(t.Context(), pcs, metav1.NewTime(time.Unix(200, 0).UTC()))
	require.NoError(t, err)

	assert.Equal(t, originalRevision, pcs.Status.UpdateRevision)
	assert.Equal(t, originalGeneration, *pcs.Status.CurrentGenerationHash)
	require.NotNil(t, pcs.Status.UpdateProgress)
	assert.Nil(t, pcs.Status.UpdateProgress.UpdateEndedAt)
	assert.Len(t, listRevisionNames(t, r, pcs), 2)
}

// A PodCliqueSet reconciled by an operator without revisions is adopted from its generation hashes.
func TestPreparePCSGenerationChangeAdoptsLegacyPodCliqueSet(t *testing.T) {
	pcs := generationTestPCS()
	legacyHash, schedulingHash, _ := computePCSHashes(pcs)
	pcs.Status.CurrentGenerationHash = new(legacyHash)
	pcs.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
	cl := testutils.SetupFakeClient(pcs.DeepCopy())
	r := &_resource{client: cl}

	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, metav1.Now())

	require.NoError(t, err)
	assert.False(t, initialized)
	assert.Nil(t, pcs.Status.UpdateProgress)
	assert.Equal(t, new(legacyHash), pcs.Status.CurrentGenerationHash)
	require.NotEmpty(t, pcs.Status.UpdateRevision)
	// Replicas can still run another template, for example under OnDelete, so the status confirms convergence first.
	assert.Empty(t, pcs.Status.CurrentRevision, "an adopted PodCliqueSet gets CurrentRevision once every replica is updated")
	revisions, err := controllerrevision.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	assert.Equal(t, legacyHash, controllerrevision.GenerationHash(&revisions[0]), "the revision records the generation of the children built from it")
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(&revisions[0]), &revisions[0]))
}

func TestIsRevisionOnlyStatusChange(t *testing.T) {
	before := &grovecorev1beta1.PodCliqueSetStatus{CurrentGenerationHash: new("generation"), UpdateRevision: "a"}
	revisionOnly := before.DeepCopy()
	revisionOnly.UpdateRevision, revisionOnly.CurrentRevision = "b", "b"
	assert.True(t, isRevisionOnlyStatusChange(before, revisionOnly))

	withGeneration := revisionOnly.DeepCopy()
	withGeneration.CurrentGenerationHash = new("other")
	assert.False(t, isRevisionOnlyStatusChange(before, withGeneration))
}
