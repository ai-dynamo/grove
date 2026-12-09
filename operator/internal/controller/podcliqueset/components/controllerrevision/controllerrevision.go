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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListControllerRevisions   grovecorev1beta1.ErrorCode = "ERR_LIST_CONTROLLER_REVISIONS"
	errCodeSyncControllerRevision    grovecorev1beta1.ErrorCode = "ERR_SYNC_CONTROLLER_REVISION"
	errCodeDeleteControllerRevisions grovecorev1beta1.ErrorCode = "ERR_DELETE_CONTROLLER_REVISIONS"

	// defaultRevisionHistoryLimit is the number of unused revisions kept when spec.revisionHistoryLimit is unset.
	defaultRevisionHistoryLimit int32 = 10
)

type _resource struct {
	client       client.Client
	expectations *pcsexpectations.ControllerRevisions
}

// New creates a new instance of the ControllerRevision component operator for PodCliqueSet.
func New(client client.Client, expectations *pcsexpectations.ControllerRevisions) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:       client,
		expectations: expectations,
	}
}

// GetExistingResourceNames returns the names of all ControllerRevisions controlled by the PodCliqueSet.
func (r *_resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, &pcsObjMeta)
	if err != nil {
		return nil, groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationGetExistingResourceNames,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name))
	}
	names := make([]string, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		names = append(names, controllerRevisions[i].Name)
	}
	return names, nil
}

// Sync ensures the ControllerRevision for the PodCliqueSet's current spec.template exists and is the newest
// in history, prunes unused revisions beyond spec.revisionHistoryLimit when no update is active, and populates
// state.TargetRevision and state.ControllerRevisions for downstream components.
//
// Whenever a ControllerRevision is created or renumbered (on rollback), Sync records an expectation and stops
// with a requeue so the next reconciliation observes the change through the informer cache before replica
// planning proceeds.
func (r *_resource) Sync(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) (pcssync.Result, error) {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationSync,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	if !r.expectations.ClearIfSatisfied(pcs.ObjectMeta, controllerRevisions) {
		logger.V(1).Info("Waiting for ControllerRevision change to become visible in the informer cache")
		return pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, nil
	}

	targetRevision, changed, err := revisionutils.EnsureForTemplate(ctx, r.client, pcs, controllerRevisions, func(revisionName string) string {
		return generationHashForNewRevision(pcs, revisionName)
	})
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
			fmt.Sprintf("could not ensure ControllerRevision of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	if changed {
		r.expectations.Record(pcs.ObjectMeta, targetRevision.Name, targetRevision.UID, targetRevision.Revision)
		logger.V(1).Info("Waiting for ControllerRevision to become visible in the informer cache",
			"revision", targetRevision.Name, "revisionNumber", targetRevision.Revision)
		return pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, nil
	}

	// Prune stale history only in steady state: not while an update is active or about to start.
	if pcs.Status.UpdateRevision == targetRevision.Name &&
		!componentutils.IsRollingUpdateInProgress(pcs) &&
		!componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		remaining, deleted, err := r.deleteStaleRevisions(ctx, pcs, controllerRevisions)
		if err != nil {
			return pcssync.Result{}, groveerr.WrapError(err, errCodeDeleteControllerRevisions, component.OperationSync,
				fmt.Sprintf("could not prune ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
		}
		if deleted > 0 {
			logger.V(1).Info("Pruned PodCliqueSet ControllerRevisions", "deleted", deleted)
			controllerRevisions = remaining
		}
	}

	state.TargetRevision = targetRevision
	state.ControllerRevisions = controllerRevisions
	return pcssync.Result{}, nil
}

// Delete removes all ControllerRevisions controlled by the PodCliqueSet.
func (r *_resource) Delete(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, &pcsObjMeta)
	if err != nil {
		return groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationDelete,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name))
	}
	var deleteErrors []error
	for i := range controllerRevisions {
		if err := client.IgnoreNotFound(r.client.Delete(ctx, &controllerRevisions[i])); err != nil {
			deleteErrors = append(deleteErrors, fmt.Errorf("failed to delete ControllerRevision %s: %w", client.ObjectKeyFromObject(&controllerRevisions[i]), err))
		}
	}
	if err := errors.Join(deleteErrors...); err != nil {
		return groveerr.WrapError(err, errCodeDeleteControllerRevisions, component.OperationDelete,
			fmt.Sprintf("could not delete ControllerRevisions of PodCliqueSet: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name))
	}
	return nil
}

// generationHashForNewRevision returns the PodCliqueSet generation hash to record on a ControllerRevision that is
// created with the name revisionName:
//   - When reconstructing a deleted UpdateRevision, the revision for spec.template gets the name of UpdateRevision
//     again. CurrentGenerationHash is preserved so rollback generation matching stays aligned with running children.
//   - When adopting an existing PodCliqueSet created before ControllerRevisions existed whose spec has not
//     changed, the existing CurrentGenerationHash is preserved.
//   - Otherwise the combined generation hash of the current spec is used.
func generationHashForNewRevision(pcs *grovecorev1beta1.PodCliqueSet, revisionName string) string {
	legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash := componentutils.ComputePCSHashes(pcs)
	if pcs.Status.CurrentGenerationHash == nil {
		return combinedGenerationHash
	}
	if revisionName == pcs.Status.UpdateRevision {
		return *pcs.Status.CurrentGenerationHash
	}
	if pcs.Status.UpdateRevision != "" {
		return combinedGenerationHash
	}
	recordedSchedulingHash := ptr.Deref(pcs.Status.AppliedSchedulingConfigurationHash, "")
	if componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		recordedSchedulingHash = ptr.Deref(pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash, "")
	}
	if *pcs.Status.CurrentGenerationHash == legacyGenerationHash &&
		(recordedSchedulingHash == "" || schedulingConfigurationHash == recordedSchedulingHash) {
		return *pcs.Status.CurrentGenerationHash
	}
	return combinedGenerationHash
}

// revisionHistoryLimit returns the maximum number of unused ControllerRevisions to retain for pcs.
func revisionHistoryLimit(pcs *grovecorev1beta1.PodCliqueSet) int {
	if pcs.Spec.RevisionHistoryLimit == nil {
		return int(defaultRevisionHistoryLimit)
	}
	return max(0, int(*pcs.Spec.RevisionHistoryLimit))
}

// deleteStaleRevisions keeps the newest revisionHistoryLimit unused revisions, and deletes the older ones.
// A revision is unused if it is not UpdateRevision, not CurrentRevision, and not referenced by a PodClique or
// PodCliqueScalingGroup; those are never deleted. Revisions are ordered by their revision number. A rollback
// renumbers an existing revision, so revision numbers can have holes, and only the count of unused revisions
// is honored.
func (r *_resource) deleteStaleRevisions(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, controllerRevisions []appsv1.ControllerRevision) ([]appsv1.ControllerRevision, int, error) {
	if revisionutils.FindByName(controllerRevisions, pcs.Status.UpdateRevision) == nil {
		return controllerRevisions, 0, nil
	}
	limit := revisionHistoryLimit(pcs)
	candidates := make([]*appsv1.ControllerRevision, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		if controllerRevision.Name == pcs.Status.UpdateRevision || controllerRevision.Name == pcs.Status.CurrentRevision {
			continue
		}
		candidates = append(candidates, controllerRevision)
	}
	// Avoid listing the children when there is nothing to delete.
	if len(candidates) <= limit {
		return controllerRevisions, 0, nil
	}
	referenced, err := r.listReferencedRevisionNames(ctx, pcs)
	if err != nil {
		return controllerRevisions, 0, err
	}
	candidates = slices.DeleteFunc(candidates, func(controllerRevision *appsv1.ControllerRevision) bool {
		return referenced.Has(controllerRevision.Name)
	})
	excess := len(candidates) - limit
	if excess <= 0 {
		return controllerRevisions, 0, nil
	}
	slices.SortFunc(candidates, func(a, b *appsv1.ControllerRevision) int {
		if c := cmp.Compare(a.Revision, b.Revision); c != 0 {
			return c
		}
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	var deleteErrors []error
	deletedNames := sets.New[string]()
	for _, controllerRevision := range candidates[:excess] {
		// Refuse to delete revisions updated since they were listed, or if the cache is not up to date.
		preconditions := client.Preconditions{UID: &controllerRevision.UID, ResourceVersion: &controllerRevision.ResourceVersion}
		if err := client.IgnoreNotFound(r.client.Delete(ctx, controllerRevision, preconditions)); err != nil {
			deleteErrors = append(deleteErrors, fmt.Errorf("failed to delete ControllerRevision %s: %w", client.ObjectKeyFromObject(controllerRevision), err))
			continue
		}
		deletedNames.Insert(controllerRevision.Name)
	}
	if deletedNames.Len() == 0 {
		return controllerRevisions, 0, errors.Join(deleteErrors...)
	}
	remaining := make([]appsv1.ControllerRevision, 0, len(controllerRevisions)-deletedNames.Len())
	for i := range controllerRevisions {
		if !deletedNames.Has(controllerRevisions[i].Name) {
			remaining = append(remaining, controllerRevisions[i])
		}
	}
	return remaining, deletedNames.Len(), errors.Join(deleteErrors...)
}

// listReferencedRevisionNames returns the revisions referenced by the PodCliques and PodCliqueScalingGroups
// of the PodCliqueSet via their revision label or status revision fields.
func (r *_resource) listReferencedRevisionNames(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet) (sets.Set[string], error) {
	referenced := sets.New[string]()
	pclqs, err := componentutils.ListPCLQsMatchingLabels(ctx, r.client, pcs.Namespace, apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name))
	if err != nil {
		return nil, err
	}
	for i := range pclqs {
		for _, name := range []string{
			pclqs[i].Labels[apicommon.LabelPodCliqueSetRevision],
			pclqs[i].Status.CurrentRevision,
			pclqs[i].Status.UpdateRevision,
		} {
			if name != "" {
				referenced.Insert(name)
			}
		}
	}
	pcsgs, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, err
	}
	for i := range pcsgs {
		for _, name := range []string{
			pcsgs[i].Labels[apicommon.LabelPodCliqueSetRevision],
			pcsgs[i].Status.CurrentRevision,
			pcsgs[i].Status.UpdateRevision,
		} {
			if name != "" {
				referenced.Insert(name)
			}
		}
	}
	return referenced, nil
}
