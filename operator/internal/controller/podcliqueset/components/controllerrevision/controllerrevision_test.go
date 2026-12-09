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
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testPCSName   = "test-pcs"
	testNamespace = "default"
)

func TestSyncCreatesRevisionRecordsExpectationAndPopulatesState(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	op := New(fakeClient, exp)

	// First Sync creates the revision, records an expectation, and stops to wait for informer observation.
	state := &pcssync.State{}
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)
	require.NotNil(t, res.RequeueAfter)
	assert.Nil(t, state.TargetRevision)

	// Second Sync observes the created revision through the client, clears the expectation, and populates state.
	state = &pcssync.State{}
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	assert.Nil(t, res.RequeueAfter)
	require.NotNil(t, state.TargetRevision)
	assert.Len(t, state.ControllerRevisions, 1)
	assert.Equal(t, state.TargetRevision.Name, state.ControllerRevisions[0].Name)
}

func TestSyncRenumbersRevisionOnRollbackAndRequeues(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	op := New(fakeClient, exp)

	// Create rev 1.
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, res.StopAndRequeue)
	state1 := &pcssync.State{}
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, state1)
	require.NoError(t, err)
	require.False(t, res.StopAndRequeue)
	rev1Name := state1.TargetRevision.Name

	// Edit template -> create rev 2.
	pcs.Spec.Template.PriorityClassName = "high"
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, res.StopAndRequeue)
	state2 := &pcssync.State{}
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, state2)
	require.NoError(t, err)
	require.False(t, res.StopAndRequeue)
	require.NotEqual(t, rev1Name, state2.TargetRevision.Name)

	// Roll back -> renumbers rev 1 to revision 3 and stops to wait for cache observation.
	pcs.Spec.Template.PriorityClassName = ""
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)

	state3 := &pcssync.State{}
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, state3)
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	require.NotNil(t, state3.TargetRevision)
	assert.Equal(t, rev1Name, state3.TargetRevision.Name)
	assert.Equal(t, int64(3), state3.TargetRevision.Revision)
}

func TestSyncWaitsWhileExpectationIsUnsatisfied(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	exp.Record(pcs.ObjectMeta, "pcs-missing", uuid.NewUUID(), 1)
	op := New(fakeClient, exp)

	state := &pcssync.State{}
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)
	assert.Nil(t, state.TargetRevision)
	assert.Empty(t, ownedRevisionNumbers(t, fakeClient, pcs), "must not create a duplicate revision while waiting on expectation")
}

// TestSyncReconstructsDeletedUpdateRevisionWithCurrentGenerationHash verifies that a deleted UpdateRevision is
// created again under its name and keeps CurrentGenerationHash, so it still matches the children built from it.
func TestSyncReconstructsDeletedUpdateRevisionWithCurrentGenerationHash(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	pcs.Status.UpdateRevision = revisionutils.Build(pcs, data, 1, 0).Name
	pcs.Status.CurrentGenerationHash = new("previous-build-generation-hash")
	fakeClient := testutils.SetupFakeClient(pcs)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)

	controllerRevisions, err := revisionutils.ListOwned(t.Context(), fakeClient, pcs)
	require.NoError(t, err)
	require.Len(t, controllerRevisions, 1)
	assert.Equal(t, pcs.Status.UpdateRevision, controllerRevisions[0].Name)
	assert.Equal(t, "previous-build-generation-hash", revisionutils.GenerationHash(&controllerRevisions[0]))
}

func TestCleanupControllerRevisionsKeepsTenUnusedRevisions(t *testing.T) {
	for _, count := range []int64{10, 11, 12, 15} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, count)
			// Matching labels alone must not allow deleting another owner's revision.
			foreign := revisionutils.Build(pcs, []byte(`{}`), 1, 0)
			foreign.Name = "foreign"
			foreign.OwnerReferences[0].UID = uuid.NewUUID()
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, foreign)...)
			op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

			state := &pcssync.State{}
			res, err := op.Sync(t.Context(), logr.Discard(), pcs, state)
			require.NoError(t, err)
			assert.False(t, res.StopAndRequeue)
			res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err)
			assert.False(t, res.StopAndRequeue)

			var expected []int64
			for number := max(int64(1), count-10); number <= count; number++ {
				expected = append(expected, number)
			}
			assert.Equal(t, expected, ownedRevisionNumbers(t, fakeClient, pcs))
			assert.Len(t, state.ControllerRevisions, len(expected), "state.ControllerRevisions excludes pruned revisions")
			assert.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &appsv1.ControllerRevision{}))
		})
	}
}

// A rollback renumbers an existing revision, so revision numbers can have holes. Only the count of unused revisions
// decides what is deleted, not the distance of their numbers from UpdateRevision.
func TestCleanupControllerRevisionsWithSparseRevisionNumbers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		numbers  []int64
		expected []int64
	}{
		{name: "fewer unused revisions than the limit", numbers: []int64{1, 4, 7, 12, 15, 20}, expected: []int64{1, 4, 7, 12, 15, 20}},
		{name: "more unused revisions than the limit", numbers: []int64{1, 3, 5, 7, 9, 11, 13, 15, 17, 19, 21, 23, 40},
			expected: []int64{5, 7, 9, 11, 13, 15, 17, 19, 21, 23, 40}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, int64(len(tc.numbers)))
			for i, number := range tc.numbers {
				revisions[i].Revision = number
			}
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
			op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

			_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, ownedRevisionNumbers(t, fakeClient, pcs))
		})
	}
}

func TestCleanupControllerRevisionsHonorsRevisionHistoryLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		limit    *int32
		count    int64
		expected []int64
	}{
		{name: "nil defaults to 10", limit: nil, count: 13, expected: []int64{3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}},
		{name: "zero deletes all unused", limit: new(int32(0)), count: 5, expected: []int64{5}},
		{name: "custom limit smaller than history", limit: new(int32(2)), count: 6, expected: []int64{4, 5, 6}},
		{name: "custom limit equal to unused count", limit: new(int32(4)), count: 5, expected: []int64{1, 2, 3, 4, 5}},
		{name: "custom limit larger than history", limit: new(int32(20)), count: 15, expected: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
		{name: "negative clamped to zero", limit: new(int32(-1)), count: 5, expected: []int64{5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, tc.count)
			pcs.Spec.RevisionHistoryLimit = tc.limit
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
			op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

			_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, ownedRevisionNumbers(t, fakeClient, pcs))
		})
	}
}

// Even with revisionHistoryLimit set to 0, UpdateRevision, CurrentRevision, and child-referenced revisions are kept.
func TestCleanupControllerRevisionsZeroLimitKeepsReferencedRevisions(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 5)
	pcs.Spec.RevisionHistoryLimit = new(int32(0))
	pcs.Status.CurrentRevision = revisions[0].Name
	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcs.UID, "worker", testNamespace, 0).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[1].Name}).
		Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSName+"-0-sga", testNamespace, testPCSName, 0).
		WithOwnerReference(apiconstants.KindPodCliqueSet, testPCSName, pcs.UID).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[2].Name}).
		Build()
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, pclq, pcsg)...)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3, 5}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestCleanupControllerRevisionsDefersWhileUpdateInProgress(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 15)
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: metav1.Now()}
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 15)

	pcs.Status.UpdateProgress.UpdateEndedAt = new(metav1.Now())
	_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 11)
}

// CurrentRevision and revisions that children were built from are never deleted.
func TestCleanupControllerRevisionsKeepsReferencedRevisions(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 15)
	pcs.Status.CurrentRevision = revisions[0].Name
	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcs.UID, "worker", testNamespace, 0).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[1].Name}).
		Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSName+"-0-sga", testNamespace, testPCSName, 0).
		WithOwnerReference(apiconstants.KindPodCliqueSet, testPCSName, pcs.UID).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[2].Name}).
		Build()
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, pclq, pcsg)...)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, ownedRevisionNumbers(t, fakeClient, pcs))
}

// TestCleanupControllerRevisionsKeepsChildStatusReferencedRevisions verifies revisions named in child
// Status.CurrentRevision and Status.UpdateRevision are retained even when labels already moved.
func TestCleanupControllerRevisionsKeepsChildStatusReferencedRevisions(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 6)
	pcs.Spec.RevisionHistoryLimit = new(int32(0))
	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcs.UID, "worker", testNamespace, 0).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[5].Name}).
		Build()
	pclq.Status.CurrentRevision = revisions[0].Name
	pclq.Status.UpdateRevision = revisions[1].Name
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSName+"-0-sga", testNamespace, testPCSName, 0).
		WithOwnerReference(apiconstants.KindPodCliqueSet, testPCSName, pcs.UID).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[5].Name}).
		Build()
	pcsg.Status.CurrentRevision = revisions[2].Name
	pcsg.Status.UpdateRevision = revisions[3].Name
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, pclq, pcsg)...)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3, 4, 6}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestCleanupControllerRevisionsDeletionErrors(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("notFound=%t", missing), func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, 13)
			failing := revisions[0]
			deleteErr := errors.New("delete failed")
			if missing {
				deleteErr = apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "controllerrevisions"}, failing.Name)
			}
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
			op := New(interceptor.NewClient(fakeClient, interceptor.Funcs{
				Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if obj.GetName() == failing.Name {
						options := &client.DeleteOptions{}
						options.ApplyOptions(opts)
						require.NotNil(t, options.Preconditions)
						assert.Equal(t, obj.GetUID(), *options.Preconditions.UID)
						assert.Equal(t, obj.GetResourceVersion(), *options.Preconditions.ResourceVersion)
						return deleteErr
					}
					return cl.Delete(ctx, obj, opts...)
				},
			}), &pcsexpectations.ControllerRevisions{})

			_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			assert.Equal(t, !missing, err != nil)
			assert.True(t, apierrors.IsNotFound(fakeClient.Get(t.Context(), client.ObjectKeyFromObject(revisions[1]), &appsv1.ControllerRevision{})))
		})
	}
}

func TestGetExistingResourceNamesAndDelete(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 3)
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
	op := New(fakeClient, &pcsexpectations.ControllerRevisions{})

	names, err := op.GetExistingResourceNames(t.Context(), logr.Discard(), pcs.ObjectMeta)
	require.NoError(t, err)
	assert.Len(t, names, 3)

	require.NoError(t, op.Delete(t.Context(), logr.Discard(), pcs.ObjectMeta))
	assert.Empty(t, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestGenerationHashForNewRevision(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	legacyHash, schedulingHash, combinedHash := componentutils.ComputePCSHashes(pcs)

	t.Run("new PCS uses combined generation hash", func(t *testing.T) {
		assert.Equal(t, combinedHash, generationHashForNewRevision(pcs.DeepCopy(), "new-revision"))
	})

	t.Run("legacy PCS adoption preserves legacy generation hash", func(t *testing.T) {
		legacyPCS := pcs.DeepCopy()
		legacyPCS.Status.CurrentGenerationHash = new(legacyHash)
		legacyPCS.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
		assert.Equal(t, legacyHash, generationHashForNewRevision(legacyPCS, "new-revision"))
	})

	t.Run("legacy PCS with pending edit uses combined generation hash", func(t *testing.T) {
		editedPCS := pcs.DeepCopy()
		editedPCS.Status.CurrentGenerationHash = new(legacyHash)
		editedPCS.Status.AppliedSchedulingConfigurationHash = new(schedulingHash)
		editedPCS.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
		_, _, wantCombined := componentutils.ComputePCSHashes(editedPCS)
		assert.Equal(t, wantCombined, generationHashForNewRevision(editedPCS, "new-revision"))
	})

	t.Run("reconstructing a deleted UpdateRevision preserves CurrentGenerationHash", func(t *testing.T) {
		reconstructPCS := pcs.DeepCopy()
		reconstructPCS.Status.UpdateRevision = "update-revision"
		reconstructPCS.Status.CurrentGenerationHash = new("previous-build-generation-hash")
		assert.Equal(t, "previous-build-generation-hash", generationHashForNewRevision(reconstructPCS, "update-revision"))
	})

	t.Run("a revision for a changed template uses combined generation hash", func(t *testing.T) {
		changedPCS := pcs.DeepCopy()
		changedPCS.Status.UpdateRevision = "update-revision"
		changedPCS.Status.CurrentGenerationHash = new("previous-build-generation-hash")
		assert.Equal(t, combinedHash, generationHashForNewRevision(changedPCS, "new-revision"))
	})
}

// newRevisionHistory returns a PodCliqueSet and its revisions numbered 1 to count. The last one matches
// pcs.Spec.Template and is recorded as UpdateRevision.
func newRevisionHistory(t *testing.T, count int64) (*grovecorev1beta1.PodCliqueSet, []*appsv1.ControllerRevision) {
	t.Helper()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	revisions := make([]*appsv1.ControllerRevision, 0, count)
	for number := int64(1); number <= count; number++ {
		pcs.Spec.Template.PriorityClassName = fmt.Sprintf("priority-%d", number)
		data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
		require.NoError(t, err)
		revision := revisionutils.Build(pcs, data, number, 0)
		revision.UID = uuid.NewUUID()
		revisions = append(revisions, revision)
		pcs.Status.UpdateRevision = revision.Name
	}
	return pcs, revisions
}

func revisionObjects(pcs *grovecorev1beta1.PodCliqueSet, revisions []*appsv1.ControllerRevision, extra ...client.Object) []client.Object {
	objects := []client.Object{pcs}
	for _, revision := range revisions {
		objects = append(objects, revision)
	}
	return append(objects, extra...)
}

func ownedRevisionNumbers(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) []int64 {
	t.Helper()
	revisions, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	numbers := make([]int64, 0, len(revisions))
	for _, revision := range revisions {
		numbers = append(numbers, revision.Revision)
	}
	slices.Sort(numbers)
	return numbers
}
