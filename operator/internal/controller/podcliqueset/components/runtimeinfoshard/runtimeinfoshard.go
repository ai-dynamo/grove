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
	"fmt"
	"math"
	"slices"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListRuntimeInfoShards       grovecorev1beta1.ErrorCode = "ERR_LIST_RUNTIME_INFO_SHARDS"
	errCodeGetRuntimeInfoShard         grovecorev1beta1.ErrorCode = "ERR_GET_RUNTIME_INFO_SHARD"
	errCodePatchRuntimeInfoShard       grovecorev1beta1.ErrorCode = "ERR_PATCH_RUNTIME_INFO_SHARD"
	errCodePatchRuntimeInfoShardStatus grovecorev1beta1.ErrorCode = "ERR_PATCH_RUNTIME_INFO_SHARD_STATUS"
	errCodeDeleteRuntimeInfoShard      grovecorev1beta1.ErrorCode = "ERR_DELETE_RUNTIME_INFO_SHARD"
	errCodeInvalidReplicaIndex         grovecorev1beta1.ErrorCode = "ERR_INVALID_REPLICA_INDEX"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                             = (*_resource)(nil)
)

type _resource struct {
	client client.Client
}

// New creates a new instance of the PodCliqueSetRuntimeInfoShard component operator.
func New(cl client.Client) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client: cl,
	}
}

// GetExistingResourceNames returns the names of existing PodCliqueSetRuntimeInfoShard resources
// controlled by the PodCliqueSet.
func (r _resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	shards, err := componentutils.ListPodCliqueSetRuntimeInfoShardsForPCS(ctx, r.client, pcsObjMeta)
	if err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListRuntimeInfoShards,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodCliqueSetRuntimeInfoShards for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	names := make([]string, 0, len(shards))
	for i := range shards {
		names = append(names, shards[i].Name)
	}
	return names, nil
}

// Sync converges all PodCliqueSetRuntimeInfoShards controlled by pcs against retained replica indices
// (state.ExpectedReplicaIndices plus any active same-index replacement indices): it prunes Spec.ReplicaRuntimeInfos
// and Status.ReplicaStates entries for indices that are permanently leaving (ordinary scale-in, different-index
// replacement sources, canceled replacements, retired sources, and orphaned entries), and deletes any shard that
// is empty. Shard creation remains strictly lazy: Sync never creates empty shards.
func (r _resource) Sync(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
) (pcssync.Result, error) {
	if state == nil {
		return pcssync.Result{}, nil
	}

	pcsObjKey := client.ObjectKeyFromObject(pcs)
	shards, err := componentutils.ListPodCliqueSetRuntimeInfoShardsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(
			err,
			errCodeListRuntimeInfoShards,
			component.OperationSync,
			fmt.Sprintf("failed to list PodCliqueSetRuntimeInfoShards for PodCliqueSet %v", pcsObjKey),
		)
	}
	if len(shards) == 0 {
		return pcssync.Result{}, nil
	}

	retainedIndices := sets.New(state.ExpectedReplicaIndices...).Union(activeSameIndexReplacementIndices(pcs))
	anyConflicted := false
	for i := range shards {
		conflicted, err := r.reconcileShard(ctx, logger, &shards[i], retainedIndices)
		if err != nil {
			return pcssync.Result{}, err
		}
		if conflicted {
			anyConflicted = true
		}
	}
	if anyConflicted {
		return pcssync.Result{RequeueAfter: new(constants.ComponentSyncRetryInterval)}, nil
	}
	return pcssync.Result{}, nil
}

// ReplicaIndicesWithRemainingResources returns the subset of pcsReplicaIndices that still have
// an entry in Spec.ReplicaRuntimeInfos or Status.ReplicaStates of their owning shard, or whose
// owning shard is currently terminating. Only shards matching both the controller OwnerReference
// and PodCliqueSetRuntimeInfoShardLabels are in scope, matching Sync. Active same-index replacement
// indices are intentionally retained across in-place recreation and do not block replica cleanup.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	retainedSameIndex := activeSameIndexReplacementIndices(pcs)
	eligibleIndices := make([]int, 0, len(pcsReplicaIndices))
	for _, idx := range pcsReplicaIndices {
		if !retainedSameIndex.Has(idx) {
			eligibleIndices = append(eligibleIndices, idx)
		}
	}
	if len(eligibleIndices) == 0 {
		return nil, nil
	}

	indicesByShard, shardNos, err := groupReplicaIndicesByShard(eligibleIndices, component.OperationObservePCSReplicaResources)
	if err != nil {
		return nil, err
	}

	pcsObjKey := client.ObjectKeyFromObject(pcs)
	expectedLabels := labels.SelectorFromSet(componentutils.PodCliqueSetRuntimeInfoShardLabels(pcs.Name))
	remaining := sets.New[int]()
	for _, shardNo := range shardNos {
		shard, err := componentutils.GetPodCliqueSetRuntimeInfoShard(ctx, r.client, pcsObjKey, shardNo)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, groveerr.WrapError(
				err,
				errCodeGetRuntimeInfoShard,
				component.OperationObservePCSReplicaResources,
				fmt.Sprintf("failed to get PodCliqueSetRuntimeInfoShard %d for PodCliqueSet %v", shardNo, pcsObjKey),
			)
		}
		if !metav1.IsControlledBy(shard, pcs) || !expectedLabels.Matches(labels.Set(shard.Labels)) {
			continue
		}
		if !shard.DeletionTimestamp.IsZero() {
			for _, idx := range indicesByShard[shardNo] {
				remaining.Insert(int(idx))
			}
			continue
		}
		for _, idx := range indicesByShard[shardNo] {
			_, hasSpec := componentutils.LookupReplicaRuntimeInfo(shard, idx)
			_, hasStatus := componentutils.LookupReplicaRuntimeState(shard, idx)
			if hasSpec || hasStatus {
				remaining.Insert(int(idx))
			}
		}
	}
	return sets.List(remaining), nil
}

// Delete deletes all PodCliqueSetRuntimeInfoShard resources controlled by the PodCliqueSet.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	pcsObjKey := k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)
	shards, err := componentutils.ListPodCliqueSetRuntimeInfoShardsForPCS(ctx, r.client, pcsObjMeta)
	if err != nil {
		return groveerr.WrapError(
			err,
			errCodeListRuntimeInfoShards,
			component.OperationDelete,
			fmt.Sprintf("Error listing PodCliqueSetRuntimeInfoShards for PodCliqueSet: %v", pcsObjKey),
		)
	}
	for i := range shards {
		shard := &shards[i]
		if err := r.client.Delete(ctx, shard); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return groveerr.WrapError(
				err,
				errCodeDeleteRuntimeInfoShard,
				component.OperationDelete,
				fmt.Sprintf("Error deleting PodCliqueSetRuntimeInfoShard %v for PodCliqueSet: %v", client.ObjectKeyFromObject(shard), pcsObjKey),
			)
		}
		logger.Info("Deleted PodCliqueSetRuntimeInfoShard", "shard", client.ObjectKeyFromObject(shard))
	}
	return nil
}

func (r _resource) reconcileShard(
	ctx context.Context,
	logger logr.Logger,
	shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard,
	expectedIndices sets.Set[int],
) (bool, error) {
	if !shard.DeletionTimestamp.IsZero() {
		return false, nil
	}

	specToRemove := unexpectedSpecIndices(shard.Spec.ReplicaRuntimeInfos, expectedIndices)
	if len(specToRemove) > 0 {
		originalSpec := shard.DeepCopy()
		for _, idx := range specToRemove {
			componentutils.DeleteReplicaRuntimeInfo(shard, idx)
		}
		patch := client.MergeFromWithOptions(originalSpec, client.MergeFromWithOptimisticLock{})
		if err := r.client.Patch(ctx, shard, patch); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			if apierrors.IsConflict(err) {
				logger.V(1).Info("Conflict pruning spec entries from PodCliqueSetRuntimeInfoShard, will retry", "shard", client.ObjectKeyFromObject(shard))
				return true, nil
			}
			return false, groveerr.WrapError(
				err,
				errCodePatchRuntimeInfoShard,
				component.OperationSync,
				fmt.Sprintf("failed to prune spec entries from PodCliqueSetRuntimeInfoShard %v", client.ObjectKeyFromObject(shard)),
			)
		}
		logger.V(1).Info("Pruned spec entries from PodCliqueSetRuntimeInfoShard", "shard", client.ObjectKeyFromObject(shard), "replicaIndices", specToRemove)
	}

	statusToRemove := unexpectedStatusIndices(shard.Status.ReplicaStates, expectedIndices)
	if len(statusToRemove) > 0 {
		originalStatus := shard.DeepCopy()
		for _, idx := range statusToRemove {
			componentutils.DeleteReplicaRuntimeState(shard, idx)
		}
		patch := client.MergeFromWithOptions(originalStatus, client.MergeFromWithOptimisticLock{})
		if err := r.client.Status().Patch(ctx, shard, patch); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			if apierrors.IsConflict(err) {
				logger.V(1).Info("Conflict pruning status entries from PodCliqueSetRuntimeInfoShard, will retry", "shard", client.ObjectKeyFromObject(shard))
				return true, nil
			}
			return false, groveerr.WrapError(
				err,
				errCodePatchRuntimeInfoShardStatus,
				component.OperationSync,
				fmt.Sprintf("failed to prune status entries from PodCliqueSetRuntimeInfoShard %v", client.ObjectKeyFromObject(shard)),
			)
		}
		logger.V(1).Info("Pruned status entries from PodCliqueSetRuntimeInfoShard", "shard", client.ObjectKeyFromObject(shard), "replicaIndices", statusToRemove)
	}

	deleted, err := componentutils.DeleteRuntimeInfoShardIfEmpty(ctx, r.client, shard)
	if err != nil {
		if apierrors.IsConflict(err) {
			logger.V(1).Info("Conflict deleting empty PodCliqueSetRuntimeInfoShard, will retry", "shard", client.ObjectKeyFromObject(shard))
			return true, nil
		}
		return false, groveerr.WrapError(
			err,
			errCodeDeleteRuntimeInfoShard,
			component.OperationSync,
			fmt.Sprintf("failed to delete empty PodCliqueSetRuntimeInfoShard %v", client.ObjectKeyFromObject(shard)),
		)
	}
	if deleted {
		logger.Info("Deleted empty PodCliqueSetRuntimeInfoShard", "shard", client.ObjectKeyFromObject(shard))
	}
	return false, nil
}

func unexpectedSpecIndices(entries []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo, expectedIndices sets.Set[int]) []int32 {
	var toRemove []int32
	for i := range entries {
		if !expectedIndices.Has(int(entries[i].Index)) {
			toRemove = append(toRemove, entries[i].Index)
		}
	}
	return toRemove
}

func unexpectedStatusIndices(entries []grovecorev1beta1.ReplicaRuntimeState, expectedIndices sets.Set[int]) []int32 {
	var toRemove []int32
	for i := range entries {
		if !expectedIndices.Has(int(entries[i].Index)) {
			toRemove = append(toRemove, entries[i].Index)
		}
	}
	return toRemove
}

// activeSameIndexReplacementIndices returns replica indices undergoing an active same-index
// replacement (source == target, unfinished, not canceled), excluding any index that also has
// a superseding permanent cleanup obligation (ordinary scale-in, canceled replacement, or
// retired source). RuntimeInfoShard entries for these indices are intentionally retained
// across in-place recreation rather than pruned or treated as a cleanup barrier.
func activeSameIndexReplacementIndices(pcs *grovecorev1beta1.PodCliqueSet) sets.Set[int] {
	retained := sets.New[int]()
	if !componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		return retained
	}
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		replacement := replicaProgress.Replacement
		if replicaProgress.UpdateEndedAt != nil || replacement == nil || replacement.CanceledAt != nil {
			continue
		}
		if replicaProgress.ReplicaIndex == replacement.TargetReplicaIndex {
			retained.Insert(int(replicaProgress.ReplicaIndex))
		}
	}
	// Permanent cleanup obligations take precedence over same-index retention.
	if pcs.Status.ScalingProgress != nil {
		for _, idx := range pcs.Status.ScalingProgress.ScaleInReplicaIndices {
			retained.Delete(int(idx))
		}
	}
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		replacement := replicaProgress.Replacement
		if replicaProgress.UpdateEndedAt != nil || replacement == nil {
			continue
		}
		if replacement.CanceledAt != nil {
			retained.Delete(int(replicaProgress.ReplicaIndex), int(replacement.TargetReplicaIndex))
		}
		for _, retiredSource := range replacement.RetiredSourceReplicaIndices {
			retained.Delete(int(retiredSource))
		}
	}
	return retained
}

func groupReplicaIndicesByShard(replicaIndices []int, operation string) (map[int32][]int32, []int32, error) {
	indicesByShard := make(map[int32][]int32)
	for _, replicaIndex := range replicaIndices {
		if replicaIndex < 0 || replicaIndex > math.MaxInt32 {
			return nil, nil, groveerr.New(
				errCodeInvalidReplicaIndex,
				operation,
				fmt.Sprintf("replica index %d must be between 0 and %d", replicaIndex, math.MaxInt32),
			)
		}
		idx32 := int32(replicaIndex)
		shardNo := idx32 / grovecorev1beta1.RuntimeInfoShardSize
		indicesByShard[shardNo] = append(indicesByShard[shardNo], idx32)
	}
	shardNos := make([]int32, 0, len(indicesByShard))
	for shardNo := range indicesByShard {
		shardNos = append(shardNos, shardNo)
	}
	slices.Sort(shardNos)
	return indicesByShard, shardNos, nil
}
