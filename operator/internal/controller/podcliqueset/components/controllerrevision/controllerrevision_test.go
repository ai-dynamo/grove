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
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testPCSName   = "test-pcs"
	testNamespace = "default"
)

func TestSyncCreatesRevisionAndRecordsExpectation(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	op := New(fakeClient, fakeClient, exp)

	// First Sync creates the revision, records an expectation, and stops to wait for informer observation.
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)
	require.NotNil(t, res.RequeueAfter)
	assert.False(t, exp.ClearIfSatisfied(pcs.ObjectMeta, nil), "Sync must record its creation expectation")

	// Second Sync observes the created revision through the client, clears the expectation, and succeeds.
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	assert.Nil(t, res.RequeueAfter)
	assert.Equal(t, []int64{1}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestSyncRenumbersRevisionOnRollbackAndRequeues(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	op := New(fakeClient, fakeClient, exp)

	// Create rev 1.
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, res.StopAndRequeue)
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.False(t, res.StopAndRequeue)
	initialRevisions, err := revisionutils.ListOwned(t.Context(), fakeClient, pcs)
	require.NoError(t, err)
	require.Len(t, initialRevisions, 1)
	rev1Name := initialRevisions[0].Name

	// Edit template -> create rev 2.
	pcs.Spec.Template.PriorityClassName = "high"
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, res.StopAndRequeue)
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.False(t, res.StopAndRequeue)
	preRollbackRevisions, err := revisionutils.ListOwned(t.Context(), fakeClient, pcs)
	require.NoError(t, err)
	require.Len(t, preRollbackRevisions, 2)
	assert.Equal(t, []int64{1, 2}, ownedRevisionNumbers(t, fakeClient, pcs))

	// Roll back -> renumbers rev 1 to revision 3 and stops to wait for cache observation.
	pcs.Spec.Template.PriorityClassName = ""
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)
	assert.False(t, exp.ClearIfSatisfied(pcs.ObjectMeta, preRollbackRevisions), "the pre-renumber snapshot must not satisfy the expectation")

	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	afterRollback, err := revisionutils.ListOwned(t.Context(), fakeClient, pcs)
	require.NoError(t, err)
	require.Len(t, afterRollback, 2, "rollback must reuse the original revision")
	assert.Equal(t, []int64{2, 3}, ownedRevisionNumbers(t, fakeClient, pcs))
	promoted := &appsv1.ControllerRevision{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKey{Namespace: pcs.Namespace, Name: rev1Name}, promoted))
	assert.Equal(t, int64(3), promoted.Revision)
}

func TestSyncWaitsWhileExpectationIsUnsatisfied(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	fakeClient := testutils.SetupFakeClient(pcs)
	exp := &pcsexpectations.ControllerRevisions{}
	exp.Record(pcs.ObjectMeta, "pcs-missing", uuid.NewUUID(), 1)
	op := New(fakeClient, fakeClient, exp)

	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.True(t, res.StopAndRequeue)
	assert.Empty(t, ownedRevisionNumbers(t, fakeClient, pcs), "must not create a duplicate revision while waiting on expectation")
}

func TestPruneRevisionHistoryKeepsTenOldRevisions(t *testing.T) {
	for _, count := range []int64{10, 11, 12, 15} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			pcs, controllerRevisions := newRevisionHistory(t, count)
			// Matching labels alone must not allow deleting another owner's revision.
			foreign := buildResource(pcs, []byte(`{}`), 1, 0)
			foreign.Name = "foreign"
			foreign.OwnerReferences[0].UID = uuid.NewUUID()
			fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions, foreign)...)
			op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

			res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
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
			assert.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &appsv1.ControllerRevision{}))
		})
	}
}

// A rollback renumbers an existing revision, so revision numbers can have holes. Only the count of old revisions
// decides what is deleted, not the distance of their numbers from the active revision.
func TestPruneRevisionHistoryWithSparseRevisionNumbers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		numbers  []int64
		expected []int64
	}{
		{name: "fewer old revisions than the limit", numbers: []int64{1, 4, 7, 12, 15, 20}, expected: []int64{1, 4, 7, 12, 15, 20}},
		{name: "more old revisions than the limit", numbers: []int64{1, 3, 5, 7, 9, 11, 13, 15, 17, 19, 21, 23, 40},
			expected: []int64{5, 7, 9, 11, 13, 15, 17, 19, 21, 23, 40}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs, controllerRevisions := newRevisionHistory(t, int64(len(tc.numbers)))
			for i, number := range tc.numbers {
				controllerRevisions[i].Revision = number
			}
			fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
			op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

			_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, ownedRevisionNumbers(t, fakeClient, pcs))
		})
	}
}

func TestPruneRevisionHistoryHonorsRevisionHistoryLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		limit    *int32
		count    int64
		expected []int64
	}{
		{name: "nil defaults to 10", limit: nil, count: 13, expected: []int64{3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}},
		{name: "zero deletes all old revisions", limit: new(int32(0)), count: 5, expected: []int64{5}},
		{name: "custom limit smaller than history", limit: new(int32(2)), count: 6, expected: []int64{4, 5, 6}},
		{name: "custom limit equal to old count", limit: new(int32(4)), count: 5, expected: []int64{1, 2, 3, 4, 5}},
		{name: "custom limit larger than history", limit: new(int32(20)), count: 15, expected: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
		{name: "negative clamped to zero", limit: new(int32(-1)), count: 5, expected: []int64{5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs, controllerRevisions := newRevisionHistory(t, tc.count)
			pcs.Spec.RevisionHistoryLimit = tc.limit
			fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
			op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

			_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, ownedRevisionNumbers(t, fakeClient, pcs))
		})
	}
}

func TestPruneRevisionHistoryDefersWhileUpdateInProgress(t *testing.T) {
	pcs, controllerRevisions := newRevisionHistory(t, 15)
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: metav1.Now()}
	fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 15)

	pcs.Status.UpdateProgress.UpdateEndedAt = new(metav1.Now())
	_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 11)
}

func TestPruneRevisionHistoryDeletionErrors(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("notFound=%t", missing), func(t *testing.T) {
			pcs, controllerRevisions := newRevisionHistory(t, 13)
			failing := controllerRevisions[0]
			deleteErr := errors.New("delete failed")
			if missing {
				deleteErr = apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "controllerrevisions"}, failing.Name)
			}
			fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
			op := New(interceptor.NewClient(fakeClient, interceptor.Funcs{
				Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if obj.GetName() == failing.Name {
						options := &client.DeleteOptions{}
						options.ApplyOptions(opts)
						assert.Equal(t, &metav1.Preconditions{
							UID:             new(obj.GetUID()),
							ResourceVersion: new(obj.GetResourceVersion()),
						}, options.Preconditions)
						return deleteErr
					}
					return cl.Delete(ctx, obj, opts...)
				},
			}), fakeClient, &pcsexpectations.ControllerRevisions{})

			res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
			require.NoError(t, err, "pruning errors must not fail Sync")
			assert.False(t, res.StopAndRequeue, "pruning errors must not stop downstream sync groups")
			if missing {
				assert.Nil(t, res.RequeueAfter)
			} else {
				require.NotNil(t, res.RequeueAfter)
				assert.Equal(t, constants.ComponentSyncRetryInterval, *res.RequeueAfter)
			}
			assert.True(t, apierrors.IsNotFound(fakeClient.Get(t.Context(), client.ObjectKeyFromObject(controllerRevisions[1]), &appsv1.ControllerRevision{})))
		})
	}
}

func TestPruneRevisionHistoryDefersUntilGenerationObserved(t *testing.T) {
	pcs, controllerRevisions := newRevisionHistory(t, 2)
	pcs.Spec.RevisionHistoryLimit = new(int32(0))
	pcs.Generation = 2
	pcs.Status.ObservedGeneration = new(int64(1))
	fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	assert.Equal(t, []int64{1, 2}, ownedRevisionNumbers(t, fakeClient, pcs), "must not prune before PodCliqueSetReplica observes the new generation")

	pcs.Status.ObservedGeneration = new(int64(2))
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	assert.Equal(t, []int64{2}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestPruneRevisionHistoryDefersForOnDeleteUntilConverged(t *testing.T) {
	pcs, controllerRevisions := newRevisionHistory(t, 2)
	pcs.Spec.Replicas = 2
	pcs.Spec.RevisionHistoryLimit = new(int32(0))
	pcs.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.OnDeleteStrategy}
	now := metav1.Now()
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: now, UpdateEndedAt: &now}
	pcs.Status.UpdatedReplicas = 1
	fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, ownedRevisionNumbers(t, fakeClient, pcs), "OnDelete must not prune while replicas still run the older revision")

	pcs.Status.UpdatedReplicas = 2
	_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestGetExistingResourceNamesAndDelete(t *testing.T) {
	pcs, controllerRevisions := newRevisionHistory(t, 3)
	fakeClient := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	op := New(fakeClient, fakeClient, &pcsexpectations.ControllerRevisions{})

	names, err := op.GetExistingResourceNames(t.Context(), logr.Discard(), pcs.ObjectMeta)
	require.NoError(t, err)
	assert.Len(t, names, 3)

	require.NoError(t, op.Delete(t.Context(), logr.Discard(), pcs.ObjectMeta))
	assert.Empty(t, ownedRevisionNumbers(t, fakeClient, pcs))
}

// TestCreateOrReuseRevisionCreatesMissingRevision covers construction and persisted snapshot metadata.
func TestCreateOrReuseRevisionCreatesMissingRevision(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)
	r := &_resource{client: cl, apiReader: cl}

	controllerRevision, err := r.createOrReuseRevision(t.Context(), pcs, 1)
	require.NoError(t, err)
	owned, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, owned, 1)
	assert.Equal(t, controllerRevision.Name, owned[0].Name)
	assert.Equal(t, int64(1), owned[0].Revision)
	assert.Equal(t, apicommon.LabelManagedByValue, owned[0].Labels[apicommon.LabelManagedByKey])
	assert.Equal(t, pcs.Name, owned[0].Labels[apicommon.LabelPartOfKey])
	assert.Equal(t, controllerRevision.Name, owned[0].Labels[apicommon.LabelAppNameKey])
	assert.Equal(t, apicommon.LabelComponentNameControllerRevision, owned[0].Labels[apicommon.LabelComponentKey])
	assert.Empty(t, owned[0].Annotations)
	assert.True(t, metav1.IsControlledBy(&owned[0], pcs))
	template, err := revisionutils.DecodeTemplate(owned[0].Data.Raw)
	require.NoError(t, err)
	assert.Equal(t, *revisionutils.NormalizeTemplate(&pcs.Spec.Template), *template)
}

func TestCreateOrReuseRevisionIsIdempotent(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)
	r := &_resource{client: cl, apiReader: cl}

	first, err := r.createOrReuseRevision(t.Context(), pcs, 1)
	require.NoError(t, err)
	second, err := r.createOrReuseRevision(t.Context(), pcs, 2)
	require.NoError(t, err)
	assert.Equal(t, first.Name, second.Name)
	assert.Equal(t, first.Revision, second.Revision, "collision reuse does not renumber the existing object")
	assert.Equal(t, []int64{1}, ownedRevisionNumbers(t, cl, pcs))
}

// Semantically equal templates reuse the existing revision without a write/requeue.
func TestSyncReusesSemanticallyEqualRevision(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1"),
	}
	cl := testutils.SetupFakeClient(pcs)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	result, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, result.StopAndRequeue)
	result, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.False(t, result.StopAndRequeue)
	before, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, before, 1)

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("1000m")
	result, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.False(t, result.StopAndRequeue)
	after, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, after, 1)
	assert.Equal(t, before[0].Name, after[0].Name)
	assert.Equal(t, []int64{1}, ownedRevisionNumbers(t, cl, pcs))
}

func TestCreateOrReuseRevisionRecoversFromNameCollision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*appsv1.ControllerRevision)
	}{
		{name: "foreign owner with identical data", mutate: func(controllerRevision *appsv1.ControllerRevision) {
			controllerRevision.OwnerReferences[0].UID = uuid.NewUUID()
		}},
		{name: "same owner with different data", mutate: func(controllerRevision *appsv1.ControllerRevision) {
			controllerRevision.Data.Raw = []byte("{}")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := newTestPCS()
			data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
			require.NoError(t, err)
			colliding := buildResource(pcs, data, 1, 0)
			tc.mutate(colliding)
			cl := testutils.SetupFakeClient(pcs, colliding)
			r := &_resource{client: cl, apiReader: cl}

			controllerRevision, err := r.createOrReuseRevision(t.Context(), pcs, 2)
			require.NoError(t, err)
			assert.Equal(t, generateRevisionName(pcs.Name, computeRevisionHash(data, 1)), controllerRevision.Name)
			assert.Equal(t, int64(2), controllerRevision.Revision)
			assert.True(t, metav1.IsControlledBy(controllerRevision, pcs))
			template, err := revisionutils.DecodeTemplate(controllerRevision.Data.Raw)
			require.NoError(t, err)
			assert.Equal(t, *revisionutils.NormalizeTemplate(&pcs.Spec.Template), *template)
		})
	}
}

func TestCreateOrReuseRevisionReadsCacheFirst(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cacheMiss    bool
		foreign      bool
		wantAPIReads int
	}{
		{name: "cached owned revision"},
		{name: "owned revision not yet cached", cacheMiss: true, wantAPIReads: 1},
		{name: "foreign revision excluded by cache", cacheMiss: true, foreign: true, wantAPIReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := newTestPCS()
			data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
			require.NoError(t, err)
			existing := buildResource(pcs, data, 1, 0)
			if tc.foreign {
				existing.Labels = nil
				existing.OwnerReferences = nil
			}
			storage := testutils.SetupFakeClient(pcs, existing)
			cachedClient := interceptor.NewClient(storage, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if tc.cacheMiss {
						return apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "controllerrevisions"}, key.Name)
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			})
			apiReads := 0
			apiReader := interceptor.NewClient(storage, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					apiReads++
					return cl.Get(ctx, key, obj, opts...)
				},
			})
			r := &_resource{client: cachedClient, apiReader: apiReader}

			controllerRevision, err := r.createOrReuseRevision(t.Context(), pcs, 1)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAPIReads, apiReads)
			if tc.foreign {
				assert.NotEqual(t, existing.Name, controllerRevision.Name)
				return
			}
			assert.Equal(t, existing.Name, controllerRevision.Name)
		})
	}
}

func TestCreateOrRenumberRevisionWaitsForCollisionReuse(t *testing.T) {
	t.Parallel()
	pcs, controllerRevisions := newRevisionHistory(t, 1)
	cl := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	exp := &pcsexpectations.ControllerRevisions{}
	r := &_resource{client: cl, apiReader: cl, expectations: exp}

	// A previous cached LIST missed the revision, but the collision GET sees it.
	result, err := r.createOrRenumberRevision(t.Context(), logr.Discard(), pcs, nil, 1)
	require.NoError(t, err)
	assert.True(t, result.StopAndRequeue)
	assert.False(t, exp.ClearIfSatisfied(pcs.ObjectMeta, nil))
	observed, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, observed, 1)
	assert.True(t, exp.ClearIfSatisfied(pcs.ObjectMeta, observed))
}

func TestRenumberRevisionPreservesCachedObjectAndIdentity(t *testing.T) {
	t.Parallel()
	pcs, controllerRevisions := newRevisionHistory(t, 1)
	cl := testutils.SetupFakeClient(toClientObjects(pcs, controllerRevisions)...)
	cached := &appsv1.ControllerRevision{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(controllerRevisions[0]), cached))
	before := cached.DeepCopy()
	r := &_resource{client: cl, apiReader: cl}

	updated, err := r.renumberRevision(t.Context(), cached, 3)
	require.NoError(t, err)
	assert.Equal(t, before, cached, "renumbering must not mutate the cached input")
	assert.Equal(t, int64(3), updated.Revision)
	assert.Equal(t, before.Name, updated.Name)
	assert.Equal(t, before.UID, updated.UID)
	assert.Equal(t, before.Data, updated.Data)
}

func TestGenerateRevisionNameIsLabelSafe(t *testing.T) {
	hash := strings.Repeat("b", 20)
	for _, tc := range []struct {
		name    string
		pcsName string
		want    string
	}{
		{name: "short name", pcsName: "pcs", want: "pcs-" + hash},
		{name: "long name", pcsName: strings.Repeat("a", 63), want: strings.Repeat("a", 42) + "-" + hash},
		{name: "trim separator at truncation", pcsName: strings.Repeat("a", 41) + ".rest", want: strings.Repeat("a", 41) + "-" + hash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := generateRevisionName(tc.pcsName, hash)
			assert.Equal(t, tc.want, name)
			assert.LessOrEqual(t, len(name), content.LabelValueMaxLength)
		})
	}
}

func TestGetLatestRevisionNumber(t *testing.T) {
	t.Parallel()
	assert.Zero(t, getLatestRevisionNumber(nil))
	controllerRevisions := []appsv1.ControllerRevision{{Revision: 1}, {Revision: 8}, {Revision: 3}}
	assert.Equal(t, int64(8), getLatestRevisionNumber(controllerRevisions))
}

func TestCreateOrReuseRevisionRestoresMissingLabels(t *testing.T) {
	for _, removedLabel := range []string{apicommon.LabelManagedByKey, apicommon.LabelPartOfKey} {
		t.Run("missing "+removedLabel, func(t *testing.T) {
			t.Parallel()
			pcs := newTestPCS()
			data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
			require.NoError(t, err)
			existing := buildResource(pcs, data, 1, 0)
			delete(existing.Labels, removedLabel)
			storage := testutils.SetupFakeClient(pcs, existing)
			cachedClient := interceptor.NewClient(storage, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if key.Name == existing.Name {
						return apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "controllerrevisions"}, key.Name)
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			})
			r := &_resource{client: cachedClient, apiReader: storage}

			reused, err := r.createOrReuseRevision(t.Context(), pcs, 1)
			require.NoError(t, err)
			assert.Equal(t, existing.Name, reused.Name)
			assert.Equal(t, getLabels(pcs.Name, existing.Name), reused.Labels)

			stored := &appsv1.ControllerRevision{}
			require.NoError(t, storage.Get(t.Context(), client.ObjectKeyFromObject(existing), stored))
			assert.Equal(t, getLabels(pcs.Name, existing.Name), stored.Labels)
		})
	}
}

func TestCreateOrReuseRevisionExhaustsCollisionRetries(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	objects := []client.Object{pcs}
	for count := range maxRevisionNameAttempts {
		colliding := buildResource(pcs, data, 1, count)
		colliding.OwnerReferences[0].UID = uuid.NewUUID()
		objects = append(objects, colliding)
	}
	cl := testutils.SetupFakeClient(objects...)
	r := &_resource{client: cl, apiReader: cl}

	_, err = r.createOrReuseRevision(t.Context(), pcs, 2)
	require.Error(t, err)
	var groveError *groveerr.GroveError
	require.ErrorAs(t, err, &groveError)
	assert.Equal(t, errCodeRevisionNameCollisionExhausted, groveError.Code)
}

func TestFindMatchingRevisionSkipsAndLogsUndecodableRevision(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	valid := buildResource(pcs, data, 1, 0)
	corrupt := &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "pcs-corrupt", Namespace: pcs.Namespace},
		Data:       runtime.RawExtension{Raw: []byte(`not-json`)},
		Revision:   2,
	}

	var logged []string
	logger := funcr.New(func(_, args string) {
		logged = append(logged, args)
	}, funcr.Options{Verbosity: 1})

	matched := findMatchingRevision(logger, []appsv1.ControllerRevision{*valid, *corrupt}, &pcs.Spec.Template)
	require.NotNil(t, matched)
	assert.Equal(t, valid.Name, matched.Name)
	require.Len(t, logged, 1)
	assert.Contains(t, logged[0], "Skipping undecodable ControllerRevision")
	assert.Contains(t, logged[0], corrupt.Name)
}

func newTestPCS() *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
}

// newRevisionHistory returns a converged PodCliqueSet and its ControllerRevisions numbered 1 to count.
// The last one matches pcs.Spec.Template.
func newRevisionHistory(t *testing.T, count int64) (*grovecorev1beta1.PodCliqueSet, []*appsv1.ControllerRevision) {
	t.Helper()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithGeneration(1).
		WithPodCliqueParameters("worker", 1, nil).Build()
	pcs.Status.ObservedGeneration = new(int64(1))
	pcs.Status.CurrentGenerationHash = new("gen-1")
	pcs.Status.UpdatedReplicas = pcs.Spec.Replicas
	controllerRevisions := make([]*appsv1.ControllerRevision, 0, count)
	for number := int64(1); number <= count; number++ {
		pcs.Spec.Template.PriorityClassName = fmt.Sprintf("priority-%d", number)
		data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
		require.NoError(t, err)
		controllerRevision := buildResource(pcs, data, number, 0)
		controllerRevision.UID = uuid.NewUUID()
		controllerRevisions = append(controllerRevisions, controllerRevision)
	}
	return pcs, controllerRevisions
}

func toClientObjects(pcs *grovecorev1beta1.PodCliqueSet, controllerRevisions []*appsv1.ControllerRevision, extra ...client.Object) []client.Object {
	objects := []client.Object{pcs}
	for _, controllerRevision := range controllerRevisions {
		objects = append(objects, controllerRevision)
	}
	return append(objects, extra...)
}

func ownedRevisionNumbers(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) []int64 {
	t.Helper()
	controllerRevisions, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	numbers := make([]int64, 0, len(controllerRevisions))
	for _, controllerRevision := range controllerRevisions {
		numbers = append(numbers, controllerRevision.Revision)
	}
	slices.Sort(numbers)
	return numbers
}
