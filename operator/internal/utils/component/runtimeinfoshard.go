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
	"fmt"
	"math"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/samber/lo"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// RuntimeInfoShardNumber returns the zero-based shard number for the given PodCliqueSet replica index.
// Returns an error if replicaIndex is negative.
func RuntimeInfoShardNumber(replicaIndex int32) (int32, error) {
	if replicaIndex < 0 {
		return 0, fmt.Errorf("replica index %d must be non-negative", replicaIndex)
	}
	return replicaIndex / grovecorev1beta1.RuntimeInfoShardSize, nil
}

// RuntimeInfoShardRange returns the inclusive [start, end] replica index range covered by shardNo.
// Returns an error if shardNo is negative or its range overflows int32.
func RuntimeInfoShardRange(shardNo int32) (int32, int32, error) {
	if shardNo < 0 {
		return 0, 0, fmt.Errorf("shard number %d must be non-negative", shardNo)
	}
	start := int64(shardNo) * int64(grovecorev1beta1.RuntimeInfoShardSize)
	end := start + int64(grovecorev1beta1.RuntimeInfoShardSize) - 1
	if end > math.MaxInt32 {
		return 0, 0, fmt.Errorf("shard number %d exceeds maximum int32 replica index range", shardNo)
	}
	return int32(start), int32(end), nil
}

// ValidateReplicaIndexForShard verifies that replicaIndex falls within the range covered by shardNo.
func ValidateReplicaIndexForShard(shardNo, replicaIndex int32) error {
	if shardNo < 0 {
		return fmt.Errorf("shard number %d must be non-negative", shardNo)
	}
	actualShardNo, err := RuntimeInfoShardNumber(replicaIndex)
	if err != nil {
		return err
	}
	if actualShardNo != shardNo {
		return fmt.Errorf("replica index %d belongs to shard %d, not shard %d", replicaIndex, actualShardNo, shardNo)
	}
	return nil
}

// RuntimeInfoShardNameForReplica returns the deterministic PodCliqueSetRuntimeInfoShard name for
// the given PodCliqueSet name and replica index.
func RuntimeInfoShardNameForReplica(pcsName string, replicaIndex int32) (string, error) {
	shardNo, err := RuntimeInfoShardNumber(replicaIndex)
	if err != nil {
		return "", err
	}
	return apicommon.GeneratePodCliqueSetRuntimeInfoShardName(pcsName, shardNo), nil
}

// PodCliqueSetRuntimeInfoShardLabels returns the standard Grove labels placed on a
// PodCliqueSetRuntimeInfoShard owned by pcsName.
func PodCliqueSetRuntimeInfoShardLabels(pcsName string) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetRuntimeInfoShard,
		},
	)
}

// NewPodCliqueSetRuntimeInfoShard constructs a new PodCliqueSetRuntimeInfoShard for the given
// PodCliqueSet and shard number with deterministic naming, standard labels, and a controller OwnerReference.
func NewPodCliqueSetRuntimeInfoShard(pcs *grovecorev1beta1.PodCliqueSet, shardNo int32, scheme *runtime.Scheme) (*grovecorev1beta1.PodCliqueSetRuntimeInfoShard, error) {
	if pcs == nil {
		return nil, fmt.Errorf("owning PodCliqueSet must not be nil")
	}
	if shardNo < 0 {
		return nil, fmt.Errorf("shard number %d must be non-negative", shardNo)
	}
	shard := &grovecorev1beta1.PodCliqueSetRuntimeInfoShard{
		ObjectMeta: metav1.ObjectMeta{
			Name:      apicommon.GeneratePodCliqueSetRuntimeInfoShardName(pcs.Name, shardNo),
			Namespace: pcs.Namespace,
			Labels:    PodCliqueSetRuntimeInfoShardLabels(pcs.Name),
		},
	}
	if err := controllerutil.SetControllerReference(pcs, shard, scheme); err != nil {
		return nil, fmt.Errorf("set controller reference on PodCliqueSetRuntimeInfoShard %s/%s: %w", shard.Namespace, shard.Name, err)
	}
	return shard, nil
}

// LookupReplicaRuntimeInfo returns a pointer to the Spec.ReplicaRuntimeInfos entry for replicaIndex,
// or nil and false if no entry exists.
func LookupReplicaRuntimeInfo(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, replicaIndex int32) (*grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo, bool) {
	if shard == nil {
		return nil, false
	}
	for i := range shard.Spec.ReplicaRuntimeInfos {
		if shard.Spec.ReplicaRuntimeInfos[i].Index == replicaIndex {
			return &shard.Spec.ReplicaRuntimeInfos[i], true
		}
	}
	return nil, false
}

// UpsertReplicaRuntimeInfo inserts or updates info in shard.Spec.ReplicaRuntimeInfos, maintaining
// ascending order by Index. Returns an error if shard is nil or info.Index does not belong to shardNo.
func UpsertReplicaRuntimeInfo(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, shardNo int32, info grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo) error {
	if shard == nil {
		return fmt.Errorf("PodCliqueSetRuntimeInfoShard must not be nil")
	}
	if err := ValidateReplicaIndexForShard(shardNo, info.Index); err != nil {
		return err
	}
	for i := range shard.Spec.ReplicaRuntimeInfos {
		if shard.Spec.ReplicaRuntimeInfos[i].Index == info.Index {
			shard.Spec.ReplicaRuntimeInfos[i] = info
			return nil
		}
	}
	insertAt := len(shard.Spec.ReplicaRuntimeInfos)
	for i := range shard.Spec.ReplicaRuntimeInfos {
		if shard.Spec.ReplicaRuntimeInfos[i].Index > info.Index {
			insertAt = i
			break
		}
	}
	shard.Spec.ReplicaRuntimeInfos = slices.Insert(shard.Spec.ReplicaRuntimeInfos, insertAt, info)
	return nil
}

// DeleteReplicaRuntimeInfo removes the Spec.ReplicaRuntimeInfos entry for replicaIndex if present.
// Returns true if an entry was removed.
func DeleteReplicaRuntimeInfo(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, replicaIndex int32) bool {
	if shard == nil {
		return false
	}
	idx := slices.IndexFunc(shard.Spec.ReplicaRuntimeInfos, func(entry grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo) bool {
		return entry.Index == replicaIndex
	})
	if idx < 0 {
		return false
	}
	shard.Spec.ReplicaRuntimeInfos = slices.Delete(shard.Spec.ReplicaRuntimeInfos, idx, idx+1)
	return true
}

// LookupReplicaRuntimeState returns a pointer to the Status.ReplicaStates entry for replicaIndex,
// or nil and false if no entry exists.
func LookupReplicaRuntimeState(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, replicaIndex int32) (*grovecorev1beta1.ReplicaRuntimeState, bool) {
	if shard == nil {
		return nil, false
	}
	for i := range shard.Status.ReplicaStates {
		if shard.Status.ReplicaStates[i].Index == replicaIndex {
			return &shard.Status.ReplicaStates[i], true
		}
	}
	return nil, false
}

// UpsertReplicaRuntimeState inserts or updates state in shard.Status.ReplicaStates, maintaining
// ascending order by Index. Returns an error if shard is nil or state.Index does not belong to shardNo.
func UpsertReplicaRuntimeState(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, shardNo int32, state grovecorev1beta1.ReplicaRuntimeState) error {
	if shard == nil {
		return fmt.Errorf("PodCliqueSetRuntimeInfoShard must not be nil")
	}
	if err := ValidateReplicaIndexForShard(shardNo, state.Index); err != nil {
		return err
	}
	for i := range shard.Status.ReplicaStates {
		if shard.Status.ReplicaStates[i].Index == state.Index {
			shard.Status.ReplicaStates[i] = state
			return nil
		}
	}
	insertAt := len(shard.Status.ReplicaStates)
	for i := range shard.Status.ReplicaStates {
		if shard.Status.ReplicaStates[i].Index > state.Index {
			insertAt = i
			break
		}
	}
	shard.Status.ReplicaStates = slices.Insert(shard.Status.ReplicaStates, insertAt, state)
	return nil
}

// DeleteReplicaRuntimeState removes the Status.ReplicaStates entry for replicaIndex if present.
// Returns true if an entry was removed.
func DeleteReplicaRuntimeState(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard, replicaIndex int32) bool {
	if shard == nil {
		return false
	}
	idx := slices.IndexFunc(shard.Status.ReplicaStates, func(entry grovecorev1beta1.ReplicaRuntimeState) bool {
		return entry.Index == replicaIndex
	})
	if idx < 0 {
		return false
	}
	shard.Status.ReplicaStates = slices.Delete(shard.Status.ReplicaStates, idx, idx+1)
	return true
}

// IsRuntimeInfoShardEmpty reports whether both Spec.ReplicaRuntimeInfos and Status.ReplicaStates are empty.
func IsRuntimeInfoShardEmpty(shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard) bool {
	return shard == nil || (len(shard.Spec.ReplicaRuntimeInfos) == 0 && len(shard.Status.ReplicaStates) == 0)
}

// GetPodCliqueSetRuntimeInfoShard fetches a PodCliqueSetRuntimeInfoShard by its deterministic name
// for the given PodCliqueSet object key and shard number.
func GetPodCliqueSetRuntimeInfoShard(ctx context.Context, cl client.Client, pcsObjectKey client.ObjectKey, shardNo int32) (*grovecorev1beta1.PodCliqueSetRuntimeInfoShard, error) {
	if shardNo < 0 {
		return nil, fmt.Errorf("shard number %d must be non-negative", shardNo)
	}
	shard := &grovecorev1beta1.PodCliqueSetRuntimeInfoShard{}
	shardName := apicommon.GeneratePodCliqueSetRuntimeInfoShardName(pcsObjectKey.Name, shardNo)
	if err := cl.Get(ctx, client.ObjectKey{Namespace: pcsObjectKey.Namespace, Name: shardName}, shard); err != nil {
		return nil, err
	}
	return shard, nil
}

// GetPodCliqueSetRuntimeInfoShardForReplica fetches the PodCliqueSetRuntimeInfoShard covering
// replicaIndex for the given PodCliqueSet object key.
func GetPodCliqueSetRuntimeInfoShardForReplica(ctx context.Context, cl client.Client, pcsObjectKey client.ObjectKey, replicaIndex int32) (*grovecorev1beta1.PodCliqueSetRuntimeInfoShard, error) {
	shardNo, err := RuntimeInfoShardNumber(replicaIndex)
	if err != nil {
		return nil, err
	}
	return GetPodCliqueSetRuntimeInfoShard(ctx, cl, pcsObjectKey, shardNo)
}

// ListPodCliqueSetRuntimeInfoShardsForPCS fetches all PodCliqueSetRuntimeInfoShards controlled by
// the given PodCliqueSet. Shards controlled by an older PodCliqueSet of the same name are excluded.
func ListPodCliqueSetRuntimeInfoShardsForPCS(ctx context.Context, cl client.Client, pcsObjMeta metav1.ObjectMeta) ([]grovecorev1beta1.PodCliqueSetRuntimeInfoShard, error) {
	shardList := &grovecorev1beta1.PodCliqueSetRuntimeInfoShardList{}
	if err := cl.List(ctx, shardList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(PodCliqueSetRuntimeInfoShardLabels(pcsObjMeta.Name)),
	); err != nil {
		return nil, err
	}
	return lo.Filter(shardList.Items, func(shard grovecorev1beta1.PodCliqueSetRuntimeInfoShard, _ int) bool {
		return metav1.IsControlledBy(&shard, &pcsObjMeta)
	}), nil
}

// DeleteRuntimeInfoShardIfEmpty deletes shard when both its Spec.ReplicaRuntimeInfos and
// Status.ReplicaStates are empty. When shard carries a UID or ResourceVersion, they are
// passed as delete preconditions so a concurrent write that repopulates the shard causes a
// 409 Conflict instead of silently deleting the updated object. Returns true if the shard
// was deleted, or false if it was non-empty or already absent.
func DeleteRuntimeInfoShardIfEmpty(ctx context.Context, cl client.Client, shard *grovecorev1beta1.PodCliqueSetRuntimeInfoShard) (bool, error) {
	if shard == nil || !IsRuntimeInfoShardEmpty(shard) {
		return false, nil
	}
	var opts []client.DeleteOption
	preconditions := client.Preconditions{}
	if shard.UID != "" {
		uid := shard.UID
		preconditions.UID = &uid
	}
	if shard.ResourceVersion != "" {
		rv := shard.ResourceVersion
		preconditions.ResourceVersion = &rv
	}
	if preconditions.UID != nil || preconditions.ResourceVersion != nil {
		opts = append(opts, preconditions)
	}
	if err := cl.Delete(ctx, shard, opts...); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
