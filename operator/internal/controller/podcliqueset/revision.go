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

package podcliqueset

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// defaultRevisionHistoryLimit is the number of unused revisions kept when spec.revisionHistoryLimit is unset.
const defaultRevisionHistoryLimit int32 = 10

// revisionHistoryLimit returns the maximum number of unused ControllerRevisions to retain for pcs.
func revisionHistoryLimit(pcs *grovecorev1beta1.PodCliqueSet) int {
	if pcs.Spec.RevisionHistoryLimit == nil {
		return int(defaultRevisionHistoryLimit)
	}
	return max(0, int(*pcs.Spec.RevisionHistoryLimit))
}

// cleanupControllerRevisions prunes the revision history of the PodCliqueSet. The PodCliqueSetReplica component
// creates revisions. History is retained while an update is in progress.
func (r *Reconciler) cleanupControllerRevisions(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if pcs.Status.UpdateRevision == "" || componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		return ctrlcommon.ContinueReconcile()
	}
	revisions, err := controllerrevision.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors("failed to list ControllerRevisions", err)
	}
	deleted, err := r.deleteStaleRevisions(ctx, pcs, revisions)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors("failed to clean up ControllerRevisions", err)
	}
	if deleted > 0 {
		logger.V(1).Info("Pruned PodCliqueSet ControllerRevisions", "deleted", deleted)
	}
	return ctrlcommon.ContinueReconcile()
}

// deleteStaleRevisions keeps the newest revisionHistoryLimit unused revisions, and deletes the older ones.
// A revision is unused if it is not UpdateRevision, not CurrentRevision, and not referenced by a PodClique or
// PodCliqueScalingGroup; those are never deleted. Revisions are ordered by their revision number. A rollback renumbers
// an existing revision, so revision numbers can have holes, and only the count of unused revisions is honored.
func (r *Reconciler) deleteStaleRevisions(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, revisions []appsv1.ControllerRevision) (int, error) {
	if !slices.ContainsFunc(revisions, func(revision appsv1.ControllerRevision) bool {
		return revision.Name == pcs.Status.UpdateRevision
	}) {
		return 0, nil
	}
	limit := revisionHistoryLimit(pcs)
	candidates := make([]*appsv1.ControllerRevision, 0, len(revisions))
	for i := range revisions {
		revision := &revisions[i]
		if revision.Name == pcs.Status.UpdateRevision || revision.Name == pcs.Status.CurrentRevision {
			continue
		}
		candidates = append(candidates, revision)
	}
	// Avoid listing the children when there is nothing to delete.
	if len(candidates) <= limit {
		return 0, nil
	}
	referenced, err := r.listReferencedRevisionNames(ctx, pcs)
	if err != nil {
		return 0, err
	}
	candidates = slices.DeleteFunc(candidates, func(revision *appsv1.ControllerRevision) bool {
		return referenced.Has(revision.Name)
	})
	excess := len(candidates) - limit
	if excess <= 0 {
		return 0, nil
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
	deleted := 0
	for _, revision := range candidates[:excess] {
		// Refuse to delete revisions updated since they were listed, or if the cache is not up to date.
		preconditions := client.Preconditions{UID: &revision.UID, ResourceVersion: &revision.ResourceVersion}
		if err := client.IgnoreNotFound(r.client.Delete(ctx, revision, preconditions)); err != nil {
			deleteErrors = append(deleteErrors, fmt.Errorf("failed to delete ControllerRevision %s: %w", client.ObjectKeyFromObject(revision), err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(deleteErrors...)
}

// listReferencedRevisionNames returns the revisions that the PodCliques and PodCliqueScalingGroups of the
// PodCliqueSet were built from.
func (r *Reconciler) listReferencedRevisionNames(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet) (sets.Set[string], error) {
	referenced := sets.New[string]()
	pclqs, err := componentutils.ListPCLQsMatchingLabels(ctx, r.client, pcs.Namespace, apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name))
	if err != nil {
		return nil, err
	}
	for i := range pclqs {
		if name := pclqs[i].Labels[apicommon.LabelPodCliqueSetRevision]; name != "" {
			referenced.Insert(name)
		}
	}
	pcsgs, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, err
	}
	for i := range pcsgs {
		if name := pcsgs[i].Labels[apicommon.LabelPodCliqueSetRevision]; name != "" {
			referenced.Insert(name)
		}
	}
	return referenced, nil
}
