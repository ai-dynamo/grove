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

package runtimeinfoshard

import (
	"context"
	"errors"
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testNamespace = "default"
	testPCSName   = "test-pcs"
)

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	return scheme
}

func newTestPCS(name string, uid types.UID) *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(name, testNamespace, uid).Build()
}

func newShard(t *testing.T, scheme *runtime.Scheme, pcs *grovecorev1beta1.PodCliqueSet, shardNo int32, specIndices, statusIndices []int32) *grovecorev1beta1.PodCliqueSetRuntimeInfoShard {
	t.Helper()
	shard, err := componentutils.NewPodCliqueSetRuntimeInfoShard(pcs, shardNo, scheme)
	require.NoError(t, err)
	for _, idx := range specIndices {
		require.NoError(t, componentutils.UpsertReplicaRuntimeInfo(shard, shardNo, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: idx}))
	}
	for _, idx := range statusIndices {
		require.NoError(t, componentutils.UpsertReplicaRuntimeState(shard, shardNo, grovecorev1beta1.ReplicaRuntimeState{Index: idx}))
	}
	return shard
}

func newFakeClient(t *testing.T, scheme *runtime.Scheme, funcs interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&grovecorev1beta1.PodCliqueSetRuntimeInfoShard{}).
		WithInterceptorFuncs(funcs).
		WithObjects(objs...).
		Build()
}

func TestGetExistingResourceNames(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	oldPCS := newTestPCS(testPCSName, "pcs-uid-old")
	otherPCS := newTestPCS("other-pcs", "pcs-uid-other")

	shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
	shard1 := newShard(t, scheme, pcs, 1, []int32{1000}, nil)
	staleShard := newShard(t, scheme, oldPCS, 2, []int32{2000}, nil)
	otherShard := newShard(t, scheme, otherPCS, 0, []int32{0}, nil)

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0, shard1, staleShard, otherShard)
	op := New(cl)

	names, err := op.GetExistingResourceNames(t.Context(), logr.Discard(), pcs.ObjectMeta)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{shard0.Name, shard1.Name}, names)
}

func TestGetExistingResourceNamesError(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	cl := newFakeClient(t, scheme, interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("list failed")
		},
	})
	op := New(cl)

	names, err := op.GetExistingResourceNames(t.Context(), logr.Discard(), pcs.ObjectMeta)
	require.Error(t, err)
	assert.Nil(t, names)
}

func TestSyncLazyNoOpWhenNoShardsExist(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	cl := newFakeClient(t, scheme, interceptor.Funcs{})
	op := New(cl)

	res, err := op.Sync(t.Context(), logr.Discard(), pcs, nil)
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, res)

	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: []int{0, 1, 2},
		ScaleOutReplicaIndices: []int{0, 1, 2},
	})
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, res)

	shards, err := componentutils.ListPodCliqueSetRuntimeInfoShardsForPCS(t.Context(), cl, pcs.ObjectMeta)
	require.NoError(t, err)
	assert.Empty(t, shards, "Sync must never eagerly create empty shards")
}

func TestSyncPrunesEntriesAndDeletesEmptyShards(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	// shard0 retains index 0 in spec and index 2 in status after pruning index 1.
	shard0 := newShard(t, scheme, pcs, 0, []int32{0, 1}, []int32{1, 2})
	// shard1 becomes completely empty after pruning indices 1000 and 1001 and must be deleted.
	shard1 := newShard(t, scheme, pcs, 1, []int32{1000}, []int32{1001})

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0, shard1)
	op := New(cl)

	// ExpectedReplicaIndices contains 0 and 2; indices 1, 1000, and 1001 are not expected and must be pruned.
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: []int{0, 2},
		ScaleInReplicaIndices:  []int{1, 1000, 1001, 2000},
	})
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, res)

	gotShard0, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
	require.NoError(t, err)
	assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}}, gotShard0.Spec.ReplicaRuntimeInfos)
	assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{{Index: 2}}, gotShard0.Status.ReplicaStates)

	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
	assert.True(t, apierrors.IsNotFound(err), "empty shard1 must be deleted")
}

func TestSyncPrunesOrphanedEntriesAndLeftoverEmptyShards(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	// shard0 has live index 0 plus orphaned index 5 (spec) and orphaned index 6 (status).
	shard0 := newShard(t, scheme, pcs, 0, []int32{0, 5}, []int32{0, 6})
	// shard1 is a leftover empty shard (e.g. a consumer cleared its last entry and crashed before delete).
	shard1 := newShard(t, scheme, pcs, 1, nil, nil)
	// shard2 has only orphaned entries and no ScaleInReplicaIndices.
	shard2 := newShard(t, scheme, pcs, 2, []int32{2003}, []int32{2004})

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0, shard1, shard2)
	op := New(cl)

	// ScaleInReplicaIndices is empty; Sync must still converge against ExpectedReplicaIndices.
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: []int{0},
	})
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, res)

	gotShard0, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
	require.NoError(t, err)
	assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}}, gotShard0.Spec.ReplicaRuntimeInfos)
	assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{{Index: 0}}, gotShard0.Status.ReplicaStates)

	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
	assert.True(t, apierrors.IsNotFound(err), "leftover empty shard1 must be deleted")
	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 2)
	assert.True(t, apierrors.IsNotFound(err), "orphaned shard2 must be deleted once emptied")
}

func TestSyncPrunesSpecOnlyAndStatusOnlyShards(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	specOnlyShard := newShard(t, scheme, pcs, 0, []int32{3}, nil)
	statusOnlyShard := newShard(t, scheme, pcs, 1, nil, []int32{1005})

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, specOnlyShard, statusOnlyShard)
	op := New(cl)

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ScaleInReplicaIndices: []int{3, 1005},
	})
	require.NoError(t, err)

	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
	assert.True(t, apierrors.IsNotFound(err), "spec-only shard must be deleted once emptied")
	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
	assert.True(t, apierrors.IsNotFound(err), "status-only shard must be deleted once emptied")
}

func TestSyncSkipsUnownedAndTerminatingShards(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-new")
	oldPCS := newTestPCS(testPCSName, "pcs-uid-old")

	// shard0 is controlled by an older PCS with the same name.
	unownedShard := newShard(t, scheme, oldPCS, 0, []int32{0}, []int32{0})
	// shard1 is controlled by pcs but already terminating with a finalizer.
	terminatingShard := newShard(t, scheme, pcs, 1, []int32{1000}, []int32{1000})
	now := metav1.Now()
	terminatingShard.DeletionTimestamp = &now
	terminatingShard.Finalizers = []string{"test.grove.io/hold"}

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, unownedShard, terminatingShard)
	op := New(cl)

	_, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ScaleInReplicaIndices: []int{0, 1000},
	})
	require.NoError(t, err)

	gotUnowned, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
	require.NoError(t, err)
	assert.Len(t, gotUnowned.Spec.ReplicaRuntimeInfos, 1, "unowned shard must not be modified")
	assert.Len(t, gotUnowned.Status.ReplicaStates, 1, "unowned shard status must not be modified")

	gotTerminating, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
	require.NoError(t, err)
	assert.Len(t, gotTerminating.Spec.ReplicaRuntimeInfos, 1, "terminating shard must not be patched")
}

func TestSyncErrors(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	t.Run("list error", func(t *testing.T) {
		t.Parallel()
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errors.New("list failed")
			},
		})
		_, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0}})
		require.Error(t, err)
	})

	t.Run("spec patch error", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				return errors.New("spec patch failed")
			},
		}, shard0)
		_, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{ScaleInReplicaIndices: []int{0}})
		require.Error(t, err)
	})

	t.Run("status patch error", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, nil, []int32{0})
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
				return errors.New("status patch failed")
			},
		}, shard0)
		_, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{ScaleInReplicaIndices: []int{0}})
		require.Error(t, err)
	})

	t.Run("delete empty shard error", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return errors.New("delete failed")
			},
		}, shard0)
		_, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{ScaleInReplicaIndices: []int{0}})
		require.Error(t, err)
	})
}

func TestSyncConflictRetriesWithoutErrorAndContinuesOtherShards(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	conflictErr := apierrors.NewConflict(schema.GroupResource{Group: "grove.io", Resource: "podcliquesetruntimeinfoshards"}, "test-pcs-runtime-shard-0", errors.New("resourceVersion mismatch"))

	t.Run("spec patch conflict requeues softly and still reconciles other shards", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
		shard1 := newShard(t, scheme, pcs, 1, []int32{1000}, nil)
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if obj.GetName() == shard0.Name {
					return conflictErr
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}, shard0, shard1)

		res, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
		require.NoError(t, err)
		require.NotNil(t, res.RequeueAfter)
		assert.Equal(t, constants.ComponentSyncRetryInterval, *res.RequeueAfter)
		assert.False(t, res.StopAndRequeue)

		// shard1 was still pruned and deleted despite shard0 conflicting.
		_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
		assert.True(t, apierrors.IsNotFound(err))
	})

	t.Run("status patch conflict requeues softly and still reconciles other shards", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, nil, []int32{0})
		shard1 := newShard(t, scheme, pcs, 1, nil, []int32{1000})
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if obj.GetName() == shard0.Name {
					return conflictErr
				}
				return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		}, shard0, shard1)

		res, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
		require.NoError(t, err)
		require.NotNil(t, res.RequeueAfter)
		assert.Equal(t, constants.ComponentSyncRetryInterval, *res.RequeueAfter)
		assert.False(t, res.StopAndRequeue)

		_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
		assert.True(t, apierrors.IsNotFound(err))
	})

	t.Run("empty shard delete conflict requeues softly and still reconciles other shards", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
		shard1 := newShard(t, scheme, pcs, 1, []int32{1000}, nil)
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if obj.GetName() == shard0.Name {
					return conflictErr
				}
				return c.Delete(ctx, obj, opts...)
			},
		}, shard0, shard1)

		res, err := New(cl).Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
		require.NoError(t, err)
		require.NotNil(t, res.RequeueAfter)
		assert.Equal(t, constants.ComponentSyncRetryInterval, *res.RequeueAfter)
		assert.False(t, res.StopAndRequeue)

		_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 1)
		assert.True(t, apierrors.IsNotFound(err))
	})
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	oldPCS := newTestPCS(testPCSName, "pcs-uid-old")

	// shard0: index 0 in spec only, index 1 in status only, index 2 in both, index 3 absent.
	shard0 := newShard(t, scheme, pcs, 0, []int32{0, 2}, []int32{1, 2})
	// shard1: terminating shard (no entries left, but DeletionTimestamp is set).
	shard1 := newShard(t, scheme, pcs, 1, nil, nil)
	now := metav1.Now()
	shard1.DeletionTimestamp = &now
	shard1.Finalizers = []string{"test.grove.io/hold"}
	// shard2: controlled by older PCS UID (out of scope).
	shard2 := newShard(t, scheme, oldPCS, 2, []int32{2000}, []int32{2000})
	// shard3: controlled by pcs but missing required managed labels (out of scope for both Sync and observer).
	unlabeledShard := newShard(t, scheme, pcs, 3, []int32{3000}, []int32{3000})
	unlabeledShard.Labels = nil

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0, shard1, shard2, unlabeledShard)
	op := New(cl)
	observer := op.(component.PCSReplicaResourceObserver)

	// Empty request returns nil without error.
	got, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, nil)
	require.NoError(t, err)
	assert.Nil(t, got)

	// Index 4000 is in non-existent shard4 -> absent; 3000 is in unlabeled shard3 -> absent;
	// 2000 is in unowned shard2 -> absent; 1005 is in terminating shard1 -> remaining;
	// 0, 1, 2 are in shard0 -> remaining; 3 is absent.
	got, err = observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{4000, 3000, 2000, 1005, 3, 2, 1, 0})
	require.NoError(t, err)
	assert.Equal(t, []int{0, 1, 2, 1005}, got)

	// Sync also skips the unlabeled shard, confirming symmetric scope with the observer.
	_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0, 1, 2}})
	require.NoError(t, err)
	gotUnlabeled, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 3)
	require.NoError(t, err)
	assert.Len(t, gotUnlabeled.Spec.ReplicaRuntimeInfos, 1)
}

func TestSyncAndObserverRetainActiveSameIndexReplacement(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)

	t.Run("active same-index replacement retains entries and does not block observer", func(t *testing.T) {
		t.Parallel()
		pcs := newTestPCS(testPCSName, "pcs-uid-1")
		pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
			RequiresReplicaRecreation: new(true),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
				{
					ReplicaIndex: 0,
					Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
						TargetReplicaIndex:          0,
						RetiredSourceReplicaIndices: []int32{3},
					},
				},
				{
					ReplicaIndex: 2,
					Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
						TargetReplicaIndex: 1,
					},
				},
			},
		}

		// Index 0: active same-index replacement (must be retained & not block observer).
		// Index 1: active different-index target (expected, must be retained).
		// Index 2: active different-index source (leaving permanently, must be pruned & observed).
		// Index 3: retired source (leaving permanently, must be pruned & observed).
		shard0 := newShard(t, scheme, pcs, 0, []int32{0, 1, 2, 3}, []int32{0, 1, 2, 3})
		cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0)
		op := New(cl)
		observer := op.(component.PCSReplicaResourceObserver)

		// Before Sync: observer ignores index 0 (retained) and reports 2 and 3 (permanently leaving).
		remaining, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0, 2, 3})
		require.NoError(t, err)
		assert.Equal(t, []int{2, 3}, remaining)

		// Sync runs with index 0 absent from ExpectedReplicaIndices during its cleanup barrier.
		res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
			ExpectedReplicaIndices: []int{1},
			ScaleInReplicaIndices:  []int{0, 2, 3},
		})
		require.NoError(t, err)
		assert.Equal(t, pcssync.Result{}, res)

		gotShard, err := componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}, {Index: 1}}, gotShard.Spec.ReplicaRuntimeInfos)
		assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{{Index: 0}, {Index: 1}}, gotShard.Status.ReplicaStates)

		// After Sync: observer confirms all cleanup indices (including retained index 0) are clear.
		remaining, err = observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0, 2, 3})
		require.NoError(t, err)
		assert.Empty(t, remaining)
	})

	t.Run("canceled same-index replacement and scale-in supersede retention", func(t *testing.T) {
		t.Parallel()
		now := metav1.Now()
		pcs := newTestPCS(testPCSName, "pcs-uid-1")
		pcs.Status.ScalingProgress = &grovecorev1beta1.PodCliqueSetScalingProgress{
			ScaleInReplicaIndices: []int32{1},
		}
		pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
			RequiresReplicaRecreation: new(true),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
				{
					ReplicaIndex: 0,
					Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
						TargetReplicaIndex: 0,
						CanceledAt:         &now,
					},
				},
				{
					ReplicaIndex: 1,
					Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
						TargetReplicaIndex: 1,
					},
				},
			},
		}

		shard0 := newShard(t, scheme, pcs, 0, []int32{0, 1}, []int32{0, 1})
		cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0)
		op := New(cl)
		observer := op.(component.PCSReplicaResourceObserver)

		// Both 0 (canceled) and 1 (ordinary scale-in precedence) must block cleanup before Sync.
		remaining, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0, 1})
		require.NoError(t, err)
		assert.Equal(t, []int{0, 1}, remaining)

		_, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
			ScaleInReplicaIndices: []int{0, 1},
		})
		require.NoError(t, err)

		_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(pcs), 0)
		assert.True(t, apierrors.IsNotFound(err), "shard0 must be deleted once canceled and scaled-in entries are pruned")
	})
}

func TestReplicaIndicesWithRemainingResourcesErrors(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	t.Run("negative replica index", func(t *testing.T) {
		t.Parallel()
		observer := New(newFakeClient(t, scheme, interceptor.Funcs{})).(component.PCSReplicaResourceObserver)
		got, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{-1})
		require.Error(t, err)
		assert.Nil(t, got)
	})

	t.Run("get error", func(t *testing.T) {
		t.Parallel()
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return errors.New("get failed")
			},
		})
		observer := New(cl).(component.PCSReplicaResourceObserver)
		got, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0})
		require.Error(t, err)
		assert.Nil(t, got)
	})
}

func TestDelete(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")
	oldPCS := newTestPCS(testPCSName, "pcs-uid-old")
	otherPCS := newTestPCS("other-pcs", "pcs-uid-other")

	shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
	shard1 := newShard(t, scheme, pcs, 1, []int32{1000}, nil)
	staleShard := newShard(t, scheme, oldPCS, 2, []int32{2000}, nil)
	otherShard := newShard(t, scheme, otherPCS, 0, []int32{0}, nil)

	cl := newFakeClient(t, scheme, interceptor.Funcs{}, shard0, shard1, staleShard, otherShard)
	op := New(cl)

	require.NoError(t, op.Delete(t.Context(), logr.Discard(), pcs.ObjectMeta))

	ownedRemaining, err := componentutils.ListPodCliqueSetRuntimeInfoShardsForPCS(t.Context(), cl, pcs.ObjectMeta)
	require.NoError(t, err)
	assert.Empty(t, ownedRemaining)

	// Unowned and other-PCS shards must remain untouched.
	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(oldPCS), 2)
	require.NoError(t, err)
	_, err = componentutils.GetPodCliqueSetRuntimeInfoShard(t.Context(), cl, client.ObjectKeyFromObject(otherPCS), 0)
	require.NoError(t, err)
}

func TestDeleteErrors(t *testing.T) {
	t.Parallel()
	scheme := newTestScheme(t)
	pcs := newTestPCS(testPCSName, "pcs-uid-1")

	t.Run("list error", func(t *testing.T) {
		t.Parallel()
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errors.New("list failed")
			},
		})
		require.Error(t, New(cl).Delete(t.Context(), logr.Discard(), pcs.ObjectMeta))
	})

	t.Run("delete error", func(t *testing.T) {
		t.Parallel()
		shard0 := newShard(t, scheme, pcs, 0, []int32{0}, nil)
		cl := newFakeClient(t, scheme, interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return errors.New("delete failed")
			},
		}, shard0)
		require.Error(t, New(cl).Delete(t.Context(), logr.Discard(), pcs.ObjectMeta))
	})
}
