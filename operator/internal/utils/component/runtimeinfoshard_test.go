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
	"context"
	"math"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestRuntimeInfoShardNumber(t *testing.T) {
	tests := []struct {
		name         string
		replicaIndex int32
		wantShardNo  int32
		wantErr      bool
	}{
		{name: "index 0", replicaIndex: 0, wantShardNo: 0},
		{name: "index 999 (upper boundary of shard 0)", replicaIndex: 999, wantShardNo: 0},
		{name: "index 1000 (lower boundary of shard 1)", replicaIndex: 1000, wantShardNo: 1},
		{name: "index 1999 (upper boundary of shard 1)", replicaIndex: 1999, wantShardNo: 1},
		{name: "index 2000 (lower boundary of shard 2)", replicaIndex: 2000, wantShardNo: 2},
		{name: "negative index rejected", replicaIndex: -1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shardNo, err := RuntimeInfoShardNumber(tt.replicaIndex)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantShardNo, shardNo)
		})
	}
}

func TestRuntimeInfoShardRange(t *testing.T) {
	tests := []struct {
		name      string
		shardNo   int32
		wantStart int32
		wantEnd   int32
		wantErr   bool
	}{
		{name: "shard 0", shardNo: 0, wantStart: 0, wantEnd: 999},
		{name: "shard 1", shardNo: 1, wantStart: 1000, wantEnd: 1999},
		{name: "shard 2", shardNo: 2, wantStart: 2000, wantEnd: 2999},
		{name: "negative shard rejected", shardNo: -1, wantErr: true},
		{name: "overflowing shard rejected", shardNo: math.MaxInt32, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, err := RuntimeInfoShardRange(tt.shardNo)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantStart, start)
			assert.Equal(t, tt.wantEnd, end)
		})
	}
}

func TestValidateReplicaIndexForShard(t *testing.T) {
	tests := []struct {
		name         string
		shardNo      int32
		replicaIndex int32
		wantErr      bool
	}{
		{name: "shard 0 lower bound", shardNo: 0, replicaIndex: 0},
		{name: "shard 0 upper bound", shardNo: 0, replicaIndex: 999},
		{name: "shard 1 lower bound", shardNo: 1, replicaIndex: 1000},
		{name: "shard 1 upper bound", shardNo: 1, replicaIndex: 1999},
		{name: "index too high for shard 0", shardNo: 0, replicaIndex: 1000, wantErr: true},
		{name: "index too low for shard 1", shardNo: 1, replicaIndex: 999, wantErr: true},
		{name: "negative replica index", shardNo: 0, replicaIndex: -1, wantErr: true},
		{name: "negative shard number", shardNo: -1, replicaIndex: 0, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateReplicaIndexForShard(tt.shardNo, tt.replicaIndex)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestRuntimeInfoShardNameForReplica(t *testing.T) {
	name, err := RuntimeInfoShardNameForReplica("my-pcs", 0)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-0", name)

	name, err = RuntimeInfoShardNameForReplica("my-pcs", 999)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-0", name)

	name, err = RuntimeInfoShardNameForReplica("my-pcs", 1000)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-1", name)

	name, err = RuntimeInfoShardNameForReplica("my-pcs", 2500)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-2", name)

	_, err = RuntimeInfoShardNameForReplica("my-pcs", -1)
	assert.Error(t, err)
}

func TestNewPodCliqueSetRuntimeInfoShard(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-pcs",
			Namespace: "test-ns",
			UID:       types.UID("pcs-uid-1"),
		},
	}

	shard, err := NewPodCliqueSetRuntimeInfoShard(pcs, 1, groveclientscheme.Scheme)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-1", shard.Name)
	assert.Equal(t, "test-ns", shard.Namespace)
	assert.Equal(t, map[string]string{
		apicommon.LabelPartOfKey:    "my-pcs",
		apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
		apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetRuntimeInfoShard,
	}, shard.Labels)
	require.Len(t, shard.OwnerReferences, 1)
	ownerRef := shard.OwnerReferences[0]
	assert.Equal(t, grovecorev1beta1.SchemeGroupVersion.String(), ownerRef.APIVersion)
	assert.Equal(t, "PodCliqueSet", ownerRef.Kind)
	assert.Equal(t, "my-pcs", ownerRef.Name)
	assert.Equal(t, pcs.UID, ownerRef.UID)
	assert.Equal(t, ptr.To(true), ownerRef.Controller)
	assert.Equal(t, ptr.To(true), ownerRef.BlockOwnerDeletion)

	_, err = NewPodCliqueSetRuntimeInfoShard(nil, 0, groveclientscheme.Scheme)
	assert.Error(t, err)

	_, err = NewPodCliqueSetRuntimeInfoShard(pcs, -1, groveclientscheme.Scheme)
	assert.Error(t, err)
}

func TestReplicaRuntimeInfoSparseListHelpers(t *testing.T) {
	shard := &grovecorev1beta1.PodCliqueSetRuntimeInfoShard{}
	assert.True(t, IsRuntimeInfoShardEmpty(shard))

	// Nil safety
	_, found := LookupReplicaRuntimeInfo(nil, 0)
	assert.False(t, found)
	assert.False(t, DeleteReplicaRuntimeInfo(nil, 0))
	assert.Error(t, UpsertReplicaRuntimeInfo(nil, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 0}))

	// Out-of-range index rejected
	assert.Error(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 1000}))
	assert.Error(t, UpsertReplicaRuntimeInfo(shard, 1, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 999}))
	assert.Error(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: -1}))
	assert.True(t, IsRuntimeInfoShardEmpty(shard))

	// Insert out of order -> stored in sorted index order
	require.NoError(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 500}))
	require.NoError(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 10}))
	require.NoError(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 999}))
	assert.False(t, IsRuntimeInfoShardEmpty(shard))
	assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{
		{Index: 10},
		{Index: 500},
		{Index: 999},
	}, shard.Spec.ReplicaRuntimeInfos)

	// Upsert existing index does not duplicate
	require.NoError(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 500}))
	assert.Len(t, shard.Spec.ReplicaRuntimeInfos, 3)

	// Lookup hit and miss
	got, ok := LookupReplicaRuntimeInfo(shard, 500)
	require.True(t, ok)
	assert.Equal(t, int32(500), got.Index)
	_, ok = LookupReplicaRuntimeInfo(shard, 42)
	assert.False(t, ok)

	// Delete hit and miss
	assert.False(t, DeleteReplicaRuntimeInfo(shard, 42))
	assert.True(t, DeleteReplicaRuntimeInfo(shard, 500))
	assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 10}, {Index: 999}}, shard.Spec.ReplicaRuntimeInfos)
	assert.True(t, DeleteReplicaRuntimeInfo(shard, 10))
	assert.True(t, DeleteReplicaRuntimeInfo(shard, 999))
	assert.True(t, IsRuntimeInfoShardEmpty(shard))
}

func TestReplicaRuntimeStateSparseListHelpers(t *testing.T) {
	shard := &grovecorev1beta1.PodCliqueSetRuntimeInfoShard{}
	assert.True(t, IsRuntimeInfoShardEmpty(shard))

	// Nil safety
	_, found := LookupReplicaRuntimeState(nil, 1000)
	assert.False(t, found)
	assert.False(t, DeleteReplicaRuntimeState(nil, 1000))
	assert.Error(t, UpsertReplicaRuntimeState(nil, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 1000}))

	// Out-of-range index rejected
	assert.Error(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 999}))
	assert.Error(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 2000}))
	assert.True(t, IsRuntimeInfoShardEmpty(shard))

	// Insert out of order -> stored in sorted index order
	require.NoError(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 1500}))
	require.NoError(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 1000}))
	require.NoError(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 1999}))
	assert.False(t, IsRuntimeInfoShardEmpty(shard))
	assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{
		{Index: 1000},
		{Index: 1500},
		{Index: 1999},
	}, shard.Status.ReplicaStates)

	// Upsert existing index does not duplicate
	require.NoError(t, UpsertReplicaRuntimeState(shard, 1, grovecorev1beta1.ReplicaRuntimeState{Index: 1500}))
	assert.Len(t, shard.Status.ReplicaStates, 3)

	// Lookup hit and miss
	got, ok := LookupReplicaRuntimeState(shard, 1500)
	require.True(t, ok)
	assert.Equal(t, int32(1500), got.Index)
	_, ok = LookupReplicaRuntimeState(shard, 1234)
	assert.False(t, ok)

	// Delete hit and miss
	assert.False(t, DeleteReplicaRuntimeState(shard, 1234))
	assert.True(t, DeleteReplicaRuntimeState(shard, 1500))
	assert.True(t, DeleteReplicaRuntimeState(shard, 1000))
	assert.True(t, DeleteReplicaRuntimeState(shard, 1999))
	assert.True(t, IsRuntimeInfoShardEmpty(shard))
}

func TestRuntimeInfoShardClientHelpers(t *testing.T) {
	ctx := context.Background()
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-pcs",
			Namespace: "default",
			UID:       types.UID("uid-current"),
		},
	}
	stalePCS := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-pcs",
			Namespace: "default",
			UID:       types.UID("uid-stale"),
		},
	}

	shard0, err := NewPodCliqueSetRuntimeInfoShard(pcs, 0, groveclientscheme.Scheme)
	require.NoError(t, err)
	require.NoError(t, UpsertReplicaRuntimeInfo(shard0, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 0}))

	shard1Empty, err := NewPodCliqueSetRuntimeInfoShard(pcs, 1, groveclientscheme.Scheme)
	require.NoError(t, err)

	// Stale shard with same labels but owned by an older PodCliqueSet UID.
	staleShard2, err := NewPodCliqueSetRuntimeInfoShard(stalePCS, 2, groveclientscheme.Scheme)
	require.NoError(t, err)

	cl := testutils.NewTestClientBuilder().
		WithObjects(shard0, shard1Empty, staleShard2).
		Build()

	pcsKey := client.ObjectKeyFromObject(pcs)

	// Direct Get by shard number and by replica index
	got0, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, pcsKey, 0)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-0", got0.Name)

	gotForReplica, err := GetPodCliqueSetRuntimeInfoShardForReplica(ctx, cl, pcsKey, 999)
	require.NoError(t, err)
	assert.Equal(t, "my-pcs-runtime-shard-0", gotForReplica.Name)

	// NotFound for absent shard
	_, err = GetPodCliqueSetRuntimeInfoShardForReplica(ctx, cl, pcsKey, 3500)
	assert.True(t, apierrors.IsNotFound(err))

	// Invalid negative indices/shards return errors
	_, err = GetPodCliqueSetRuntimeInfoShard(ctx, cl, pcsKey, -1)
	assert.Error(t, err)
	_, err = GetPodCliqueSetRuntimeInfoShardForReplica(ctx, cl, pcsKey, -1)
	assert.Error(t, err)

	// List excludes shards owned by an older PCS UID
	shards, err := ListPodCliqueSetRuntimeInfoShardsForPCS(ctx, cl, pcs.ObjectMeta)
	require.NoError(t, err)
	require.Len(t, shards, 2)
	assert.ElementsMatch(t, []string{"my-pcs-runtime-shard-0", "my-pcs-runtime-shard-1"}, []string{shards[0].Name, shards[1].Name})

	// DeleteRuntimeInfoShardIfEmpty keeps non-empty shard and deletes empty shard
	deleted, err := DeleteRuntimeInfoShardIfEmpty(ctx, cl, got0)
	require.NoError(t, err)
	assert.False(t, deleted)

	deleted, err = DeleteRuntimeInfoShardIfEmpty(ctx, cl, shard1Empty)
	require.NoError(t, err)
	assert.True(t, deleted)

	_, err = GetPodCliqueSetRuntimeInfoShard(ctx, cl, pcsKey, 1)
	assert.True(t, apierrors.IsNotFound(err))

	// Deleting an already-deleted empty shard is idempotent
	deleted, err = DeleteRuntimeInfoShardIfEmpty(ctx, cl, shard1Empty)
	require.NoError(t, err)
	assert.False(t, deleted)
}
