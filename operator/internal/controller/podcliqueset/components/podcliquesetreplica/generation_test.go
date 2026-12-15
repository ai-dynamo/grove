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
	"errors"
	"fmt"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestInitializePCSGenerationBaseline verifies legacy metadata initialization without overwriting recorded
// identities.
func TestInitializePCSGenerationBaseline(t *testing.T) {
	t.Parallel()
	startedAt := metav1.NewTime(time.Unix(100, 0).UTC())
	tests := []struct {
		name            string
		currentHash     *string
		appliedHash     *string
		progress        *grovecorev1beta1.PodCliqueSetUpdateProgress
		wantInitialized bool
		wantCurrent     string
		wantApplied     string
		wantTarget      string
	}{
		{name: "fresh PCS", wantInitialized: true, wantCurrent: "combined", wantApplied: "desired"},
		{name: "idle legacy identity is preserved", currentHash: new("legacy"), wantInitialized: true, wantCurrent: "legacy", wantApplied: "desired"},
		{
			name: "active legacy target is filled from the applied baseline", currentHash: new("legacy"), appliedHash: new("applied"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "applied", wantTarget: "applied",
		},
		{
			name: "active empty target is filled from the applied baseline", currentHash: new("legacy"), appliedHash: new("applied"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, TargetSchedulingConfigurationHash: new("")},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "applied", wantTarget: "applied",
		},
		{
			name: "empty target does not reconstruct the applied baseline", currentHash: new("legacy"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, TargetSchedulingConfigurationHash: new("")},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "desired", wantTarget: "desired",
		},
		{
			name: "recorded target reconstructs missing applied metadata", currentHash: new("legacy"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, TargetSchedulingConfigurationHash: new("recorded")},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "recorded", wantTarget: "recorded",
		},
		{
			name: "missing applied metadata and target are filled together", currentHash: new("legacy"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "desired", wantTarget: "desired",
		},
		{
			name: "completed history is preserved", currentHash: new("legacy"),
			progress:        &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, UpdateEndedAt: &startedAt, TargetSchedulingConfigurationHash: new("recorded")},
			wantInitialized: true, wantCurrent: "legacy", wantApplied: "recorded", wantTarget: "recorded",
		},
		{
			name: "existing fields are not overwritten", currentHash: new("combined"), appliedHash: new("applied"),
			progress:    &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, TargetSchedulingConfigurationHash: new("target")},
			wantCurrent: "combined", wantApplied: "applied", wantTarget: "target",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithPodCliqueSetGenerationHash(tc.currentHash).
				WithAppliedSchedulingConfigurationHash(tc.appliedHash).
				WithUpdateProgress(tc.progress.DeepCopy()).Build()

			assert.Equal(t, tc.wantInitialized, initializePCSGenerationBaseline(pcs, "desired", "combined", ""))
			assert.Equal(t, new(tc.wantCurrent), pcs.Status.CurrentGenerationHash)
			assert.Equal(t, new(tc.wantApplied), pcs.Status.AppliedSchedulingConfigurationHash)
			if tc.progress == nil {
				assert.Nil(t, pcs.Status.UpdateProgress)
			} else {
				wantProgress := tc.progress.DeepCopy()
				wantProgress.TargetSchedulingConfigurationHash = new(tc.wantTarget)
				assert.Equal(t, wantProgress, pcs.Status.UpdateProgress)
			}
			assert.False(t, initializePCSGenerationBaseline(pcs, "new-desired", "new-combined", ""), "baseline initialization is idempotent")
		})
	}
}

// TestPreparePCSGenerationChange verifies generation detection and preparation of the appropriate update mode.
func TestPreparePCSGenerationChange(t *testing.T) {
	t.Parallel()
	startedAt := metav1.NewTime(time.Unix(100, 0).UTC())
	reconcileTime := metav1.NewTime(time.Unix(200, 0).UTC())
	tests := []struct {
		name         string
		configure    func(*grovecorev1beta1.PodCliqueSet)
		wantUpdate   bool
		wantRecreate bool
		wantEnded    bool
	}{
		{name: "idle legacy identity remains unchanged"},
		{name: "count-only edits preserve legacy identity", configure: func(pcs *grovecorev1beta1.PodCliqueSet) { pcs.Spec.Replicas = 4 }},
		{name: "matching combined identity is retained", configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			_, _, combinedHash := componentutils.ComputePCSHashes(pcs)
			pcs.Status.CurrentGenerationHash = new(combinedHash)
		}},
		{name: "active legacy update keeps selections and history", configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				TargetSchedulingConfigurationHash: new(*pcs.Status.AppliedSchedulingConfigurationHash),
				UpdateStartedAt:                   startedAt,
				CurrentlyUpdating:                 []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, UpdateStartedAt: startedAt, InFlightEpochs: []string{"epoch"}, Message: new("waiting")}},
			}
		}},
		{name: "completed legacy update is not converted later", configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				TargetSchedulingConfigurationHash: new(*pcs.Status.AppliedSchedulingConfigurationHash),
				UpdateStartedAt:                   startedAt, UpdateEndedAt: &startedAt,
			}
		}},
		{name: "OnDelete recreation compares its active target", configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.OnDeleteStrategy
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				RequiresReplicaRecreation: new(true), TargetSchedulingConfigurationHash: new(*pcs.Status.AppliedSchedulingConfigurationHash),
				UpdateStartedAt: startedAt,
			}
			pcs.Status.AppliedSchedulingConfigurationHash = new("previous-scheduling")
		}},
		{name: "workload edit establishes a combined target", wantUpdate: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
		}},
		{name: "scheduling edit starts recreation", wantUpdate: true, wantRecreate: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(1))
		}},
		{name: "OnDelete workload edit is not orchestrated", wantUpdate: true, wantEnded: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.OnDeleteStrategy
			pcs.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
		}},
		{name: "OnDelete scheduling edit is orchestrated", wantUpdate: true, wantRecreate: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.OnDeleteStrategy
			pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(1))
		}},
		{name: "combined workload and scheduling edit starts recreation", wantUpdate: true, wantRecreate: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
			pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(1))
		}},
		{name: "recreation remains required on scheduling rollback", wantUpdate: true, wantRecreate: true, configure: func(pcs *grovecorev1beta1.PodCliqueSet) {
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				RequiresReplicaRecreation: new(true), TargetSchedulingConfigurationHash: new("superseded-scheduling"), UpdateStartedAt: startedAt,
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := generationTestPCS()
			legacyHash, schedulingHash, _ := componentutils.ComputePCSHashes(pcs)
			pcs.Status.CurrentGenerationHash = new(legacyHash)
			pcs.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
			pcs.Status.UpdatedReplicas = 2
			if tc.configure != nil {
				tc.configure(pcs)
			}
			before := pcs.DeepCopy()
			cl := testutils.SetupFakeClient(pcs.DeepCopy())
			r := &_resource{client: cl}

			state := ensureRevisionState(t, cl, pcs)
			baselineInitialized, err := r.preparePCSGenerationChange(t.Context(), pcs, state, reconcileTime)

			require.NoError(t, err)
			assert.False(t, baselineInitialized, "a genuine update must not be mistaken for baseline initialization")
			assert.NotEmpty(t, pcs.Status.UpdateRevision, "the update revision must be recorded")
			if !tc.wantUpdate {
				// Adopting a PodCliqueSet without an update revision only records the revisions.
				adopted := pcs.DeepCopy()
				adopted.Status.UpdateRevision, adopted.Status.CurrentRevision = "", ""
				assert.Equal(t, before, adopted)
				return
			}
			_, targetSchedulingHash, combinedHash := componentutils.ComputePCSHashes(pcs)
			assert.Equal(t, new(combinedHash), pcs.Status.CurrentGenerationHash)
			assert.Zero(t, pcs.Status.UpdatedReplicas)
			assert.Equal(t, before.Status.AppliedSchedulingConfigurationHash, pcs.Status.AppliedSchedulingConfigurationHash)
			require.NotNil(t, pcs.Status.UpdateProgress)
			assert.Equal(t, before.Status.CurrentGenerationHash, pcs.Status.UpdateProgress.PreviousGenerationHash)
			assert.Equal(t, new(targetSchedulingHash), pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash)
			assert.Equal(t, new(tc.wantRecreate), pcs.Status.UpdateProgress.RequiresReplicaRecreation)
			assert.Equal(t, reconcileTime, pcs.Status.UpdateProgress.UpdateStartedAt)
			assert.Equal(t, tc.wantEnded, pcs.Status.UpdateProgress.UpdateEndedAt != nil)
			after := pcs.DeepCopy()
			initializedAgain, err := r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, cl, pcs), metav1.NewTime(reconcileTime.Add(time.Minute)))
			require.NoError(t, err)
			assert.False(t, initializedAgain)
			assert.Equal(t, after, pcs, "the same configuration must not reset progress")
		})
	}
}

// TestBaselineDoesNotSwallowNewWorkloadEdit verifies that legacy initialization preserves a pending workload update.
func TestBaselineDoesNotSwallowNewWorkloadEdit(t *testing.T) {
	t.Parallel()
	pcs := generationTestPCS()
	legacyHash, _, _ := componentutils.ComputePCSHashes(pcs)
	pcs.Status.CurrentGenerationHash = new(legacyHash)
	pcs.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
	cl := testutils.SetupFakeClient(pcs.DeepCopy())
	r := &_resource{client: cl}
	reconcileTime := metav1.NewTime(time.Unix(200, 0).UTC())

	state := ensureRevisionState(t, cl, pcs)
	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, state, reconcileTime)
	require.NoError(t, err)
	require.True(t, initialized)
	assert.Equal(t, new(legacyHash), pcs.Status.CurrentGenerationHash)
	assert.Nil(t, pcs.Status.UpdateProgress)

	initialized, err = r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, cl, pcs), reconcileTime)
	require.NoError(t, err)
	assert.False(t, initialized)
	require.NotNil(t, pcs.Status.UpdateProgress)
	assert.Equal(t, new(legacyHash), pcs.Status.UpdateProgress.PreviousGenerationHash)
	assert.NotEqual(t, new(legacyHash), pcs.Status.CurrentGenerationHash)
}

func TestPreparePCSGenerationChangeLeavesStatusUnchangedOnScopeReadFailure(t *testing.T) {
	t.Parallel()
	pcs := generationTestPCS()
	_, schedulingHash, generationHash := componentutils.ComputePCSHashes(pcs)
	pcs.Status.CurrentGenerationHash = new(generationHash)
	pcs.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
	pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.CoherentStrategy
	pcs.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
	readError := apierrors.NewInternalError(errors.New("scope read failed"))
	cl := testutils.NewTestClientBuilder().WithObjects(pcs).WithStatusSubresource(pcs).
		RecordErrorForObjectsMatchingLabels(testutils.ClientMethodList, client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"), apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name), readError).Build()
	r := &_resource{client: cl}
	before := pcs.DeepCopy()

	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, cl, pcs), metav1.Now())

	var groveError *groveerr.GroveError
	require.ErrorAs(t, err, &groveError)
	assert.Equal(t, errCodeComputeCoherentUpdateScope, groveError.Code)
	assert.ErrorContains(t, err, "scope read failed")
	assert.False(t, initialized)
	assert.Equal(t, before, pcs, "scope must be calculated before preparing the new identity or update progress")
	stored := &grovecorev1beta1.PodCliqueSet{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
	assert.Equal(t, before.Status, stored.Status)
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

			initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, r.client, pcs), metav1.NewTime(time.Unix(100, 0).UTC()))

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
			_, err = r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, r.client, pcs), metav1.NewTime(time.Unix(200, 0).UTC()))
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
	originalGeneration := "previous-build-generation-hash"
	pcs.Status.CurrentGenerationHash = new(originalGeneration)
	revisions, err := controllerrevision.ListOwned(t.Context(), r.client, pcs)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	revisions[0].Annotations[apiconstants.AnnotationPodCliqueSetGenerationHash] = originalGeneration
	require.NoError(t, r.client.Update(t.Context(), &revisions[0]))

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "main:v2"
	_, err = r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, r.client, pcs), metav1.NewTime(time.Unix(100, 0).UTC()))
	require.NoError(t, err)
	require.NotEqual(t, originalGeneration, *pcs.Status.CurrentGenerationHash)

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "main:v1"
	_, err = r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, r.client, pcs), metav1.NewTime(time.Unix(200, 0).UTC()))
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
	legacyHash, schedulingHash, _ := componentutils.ComputePCSHashes(pcs)
	pcs.Status.CurrentGenerationHash = new(legacyHash)
	pcs.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
	cl := testutils.SetupFakeClient(pcs.DeepCopy())
	r := &_resource{client: cl}

	state := ensureRevisionStateWithHash(t, cl, pcs, legacyHash)
	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, state, metav1.Now())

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

func generationTestPCS() *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
		WithReplicas(2).WithTerminationDelay(time.Minute).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(3).WithMinAvailable(2).Build()).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).Build()
}

// newRevisionedPCS returns a new PodCliqueSet after its first generation change, which records its first revision.
func newRevisionedPCS(t *testing.T) (*_resource, *grovecorev1beta1.PodCliqueSet) {
	t.Helper()
	pcs := generationTestPCS()
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers = []corev1.Container{{
		Name:      "main",
		Image:     "main:v1",
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
	}}
	cl := testutils.SetupFakeClient(pcs.DeepCopy())
	r := &_resource{client: cl}
	initialized, err := r.preparePCSGenerationChange(t.Context(), pcs, ensureRevisionState(t, cl, pcs), metav1.Now())
	require.NoError(t, err)
	require.True(t, initialized)
	require.NotEmpty(t, pcs.Status.UpdateRevision)
	require.Equal(t, pcs.Status.UpdateRevision, pcs.Status.CurrentRevision, "a new PodCliqueSet runs its first revision")
	return r, pcs
}

func ensureRevisionState(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) *pcssync.State {
	t.Helper()
	_, _, combinedHash := componentutils.ComputePCSHashes(pcs)
	return ensureRevisionStateWithHash(t, cl, pcs, combinedHash)
}

// ensureRevisionStateWithHash supplies prepared history fixtures; revision creation
// and rollback renumbering are tested in the ControllerRevision component.
func ensureRevisionStateWithHash(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet, generationHash string) *pcssync.State {
	t.Helper()
	controllerRevisions, err := controllerrevision.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	normalizedTemplate := controllerrevision.NormalizeTemplate(&pcs.Spec.Template)
	for i := range controllerRevisions {
		storedTemplate, err := controllerrevision.Template(&controllerRevisions[i])
		require.NoError(t, err)
		if apiequality.Semantic.DeepEqual(storedTemplate, normalizedTemplate) {
			return &pcssync.State{
				TargetRevision:      &controllerRevisions[i],
				ControllerRevisions: controllerRevisions,
			}
		}
	}

	data, err := controllerrevision.EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	number := int64(len(controllerRevisions) + 1)
	target := testutils.NewControllerRevision(fmt.Sprintf("%s-rev-%d", pcs.Name, number), pcs, data, number)
	target.Annotations = map[string]string{apiconstants.AnnotationPodCliqueSetGenerationHash: generationHash}
	require.NoError(t, cl.Create(t.Context(), target))
	return &pcssync.State{
		TargetRevision:      target,
		ControllerRevisions: append(controllerRevisions, *target),
	}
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
