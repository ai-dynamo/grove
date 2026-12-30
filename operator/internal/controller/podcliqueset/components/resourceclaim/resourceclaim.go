// Copyright 2025 The Grove Authors.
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

package resourceclaim

import (
	"context"
	"fmt"
	"maps"
	"strconv"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListResourceClaims   grovecorev1beta1.ErrorCode = "ERR_LIST_RESOURCE_CLAIMS"
	errCodeDeleteResourceClaims grovecorev1beta1.ErrorCode = "ERR_DELETE_RESOURCE_CLAIMS"
	errCodeGetPCSReplicaIndex   grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errCodeEnsureResourceClaims grovecorev1beta1.ErrorCode = "ERR_ENSURE_RESOURCE_CLAIMS"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                             = (*_resource)(nil)
)

type _resource struct {
	client client.Client
	scheme *runtime.Scheme
}

// New creates a new ResourceClaim operator for managing PCS-level ResourceClaims.
func New(client client.Client, scheme *runtime.Scheme) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client: client,
		scheme: scheme,
	}
}

// GetExistingResourceNames returns the names of all ResourceClaims owned by this PCS.
func (r _resource) GetExistingResourceNames(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	claimList := &resourcev1.ResourceClaimList{}
	if err := r.client.List(ctx,
		claimList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(resourceclaim.ResourceClaimLabels(pcsObjMeta.Name)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListResourceClaims,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing ResourceClaims for PCS: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name),
		)
	}
	names := k8sutils.FilterMapOwnedResourceNames(pcsObjMeta, claimList.Items)
	logger.V(1).Info("Listed existing ResourceClaims", "pcs", pcsObjMeta.Name, "count", len(names))
	return names, nil
}

// ReplicaIndicesWithRemainingResources returns the requested PCS replica indices
// that still have PCS-owned per-replica ResourceClaims. Terminating claims count
// as remaining. PCS-wide shared claims and claims owned by other controllers are
// outside this scope.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	resourceClaimsByPCSReplicaIndex, err := r.getResourceClaimsByPCSReplicaIndex(
		ctx, pcs.ObjectMeta, component.OperationObservePCSReplicaResources,
	)
	if err != nil {
		return nil, err
	}

	requestedPCSReplicaIndices := sets.New(pcsReplicaIndices...)
	pcsReplicaIndicesWithRemainingResources := sets.New[int]()
	for pcsReplicaIndex := range resourceClaimsByPCSReplicaIndex {
		if requestedPCSReplicaIndices.Has(pcsReplicaIndex) {
			pcsReplicaIndicesWithRemainingResources.Insert(pcsReplicaIndex)
		}
	}
	return sets.List(pcsReplicaIndicesWithRemainingResources), nil
}

// Sync creates or patches PCS-level ResourceClaims and deletes claims for excess replica indices.
func (r _resource) Sync(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
) (pcssync.Result, error) {
	if len(pcs.Spec.Template.ResourceSharing) == 0 {
		return pcssync.Result{}, nil
	}

	resourceClaimsByPCSReplicaIndex, err := r.getResourceClaimsByPCSReplicaIndex(ctx, pcs.ObjectMeta, component.OperationSync)
	if err != nil {
		return pcssync.Result{}, err
	}
	if err = r.triggerDeletionOfExcessResourceClaims(ctx, logger, pcs, resourceClaimsByPCSReplicaIndex, state.ExpectedReplicaIndices); err != nil {
		return pcssync.Result{}, err
	}
	if err := r.createOrUpdateResourceClaims(ctx, logger, pcs, state.ExpectedReplicaIndices); err != nil {
		return pcssync.Result{}, err
	}

	return pcssync.Result{}, nil
}

// getResourceClaimsByPCSReplicaIndex lists per-replica ResourceClaims controlled by
// the PCS and groups them by PCS replica index. PCS-wide shared claims have no
// replica-index label and are excluded.
func (r _resource) getResourceClaimsByPCSReplicaIndex(
	ctx context.Context,
	pcsObjectMeta metav1.ObjectMeta,
	operation string,
) (map[int][]resourcev1.ResourceClaim, error) {
	claimList := &resourcev1.ResourceClaimList{}
	err := r.client.List(
		ctx, claimList,
		client.InNamespace(pcsObjectMeta.Namespace),
		client.MatchingLabels(resourceclaim.ResourceClaimLabels(pcsObjectMeta.Name)),
	)
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListResourceClaims, operation,
			fmt.Sprintf("failed to list ResourceClaims for PodCliqueSet %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
		)
	}

	resourceClaimsByPCSReplicaIndex := make(map[int][]resourcev1.ResourceClaim)
	for _, claim := range claimList.Items {
		if !metav1.IsControlledBy(&claim, &pcsObjectMeta) {
			continue
		}
		pcsReplicaIndexValue, exists := claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex]
		if !exists {
			continue
		}
		pcsReplicaIndex, err := strconv.Atoi(pcsReplicaIndexValue)
		if err != nil {
			return nil, groveerr.WrapError(
				err, errCodeGetPCSReplicaIndex, operation,
				fmt.Sprintf("invalid PCS replica index label on ResourceClaim %v", client.ObjectKeyFromObject(&claim)),
			)
		}
		resourceClaimsByPCSReplicaIndex[pcsReplicaIndex] = append(resourceClaimsByPCSReplicaIndex[pcsReplicaIndex], claim)
	}
	return resourceClaimsByPCSReplicaIndex, nil
}

// triggerDeletionOfExcessResourceClaims deletes per-replica claims outside the
// expected PCS replica-index set.
func (r _resource) triggerDeletionOfExcessResourceClaims(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	resourceClaimsByPCSReplicaIndex map[int][]resourcev1.ResourceClaim,
	expectedPCSReplicaIndices []int,
) error {
	expectedPCSReplicaIndexSet := sets.New(expectedPCSReplicaIndices...)
	var deleteTasks []utils.Task
	for pcsReplicaIndex, claims := range resourceClaimsByPCSReplicaIndex {
		if expectedPCSReplicaIndexSet.Has(pcsReplicaIndex) {
			continue
		}
		for _, claim := range claims {
			claimObjectKey := client.ObjectKeyFromObject(&claim)
			deleteTasks = append(deleteTasks, utils.Task{
				Name: "DeletePCSPerReplicaResourceClaim-" + claimObjectKey.Name,
				Fn: func(ctx context.Context) error {
					return resourceclaim.DeleteResourceClaim(ctx, r.client, claimObjectKey.Name, claimObjectKey.Namespace)
				},
			})
		}
	}

	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks); runResult.HasErrors() {
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeDeleteResourceClaims,
			component.OperationSync,
			fmt.Sprintf("failed to delete excess ResourceClaims for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	return nil
}

// createOrUpdateResourceClaims creates or updates PCS-level ResourceClaims for the expected replica indices.
func (r _resource) createOrUpdateResourceClaims(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	expectedPCSReplicaIndices []int,
) error {
	resourceSharers := resourceclaim.ResourceSharersFromPCS(pcs.Spec.Template.ResourceSharing)
	claimLabels := resourceclaim.ResourceClaimLabels(pcs.Name)
	tasks := make([]utils.Task, 0, len(expectedPCSReplicaIndices)+1)
	tasks = append(tasks, utils.Task{
		Name: "EnsurePCSAllReplicasRCs",
		Fn: func(ctx context.Context) error {
			return resourceclaim.EnsureResourceClaims(
				ctx, r.client, pcs.Name, pcs.Namespace, resourceSharers,
				pcs.Spec.Template.ResourceClaimTemplates, claimLabels, pcs, r.scheme,
				resourceclaim.AllReplicas(),
			)
		},
	})

	for _, pcsReplicaIndex := range expectedPCSReplicaIndices {
		replicaLabels := maps.Clone(claimLabels)
		replicaLabels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)
		tasks = append(tasks, utils.Task{
			Name: fmt.Sprintf("EnsurePCSPerReplicaRCs-rep-%d", pcsReplicaIndex),
			Fn: func(ctx context.Context) error {
				return resourceclaim.EnsureResourceClaims(
					ctx, r.client, pcs.Name, pcs.Namespace, resourceSharers,
					pcs.Spec.Template.ResourceClaimTemplates, replicaLabels, pcs, r.scheme,
					resourceclaim.PerReplica(pcsReplicaIndex),
				)
			},
		})
	}

	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeEnsureResourceClaims,
			component.OperationSync,
			fmt.Sprintf("failed to ensure PCS-level ResourceClaims for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	logger.V(4).Info("Successfully synced PCS-level ResourceClaims")
	return nil
}

// Delete deletes all ResourceClaims associated with this PodCliqueSet (across all
// levels: PCS, PCSG, and PCLQ). This is safe because Delete is only called during
// PCS deletion when the entire hierarchy is being torn down.
func (r _resource) Delete(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	if err := r.client.DeleteAllOf(ctx, &resourcev1.ResourceClaim{},
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(resourceclaim.ResourceClaimLabels(pcsObjMeta.Name)),
	); err != nil {
		return groveerr.WrapError(err,
			errCodeDeleteResourceClaims,
			component.OperationDelete,
			fmt.Sprintf("Error deleting ResourceClaims for %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name),
		)
	}
	return nil
}
