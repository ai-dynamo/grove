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
	"context"
	"errors"
	"fmt"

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

// previousControllerRevisionsToKeep is the number of revisions kept before UpdateRevision.
// It is kept at 10 for now. We can make this configurable at some point.
const previousControllerRevisionsToKeep int64 = 10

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

// deleteStaleRevisions deletes revisions older than the ten revision numbers before UpdateRevision.
// It never deletes UpdateRevision, CurrentRevision, or a revision a PodClique or PodCliqueScalingGroup references.
func (r *Reconciler) deleteStaleRevisions(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, revisions []appsv1.ControllerRevision) (int, error) {
	var updateRevisionNumber int64 = -1
	for i := range revisions {
		if revisions[i].Name == pcs.Status.UpdateRevision {
			updateRevisionNumber = revisions[i].Revision
		}
	}
	oldestToKeep := updateRevisionNumber - previousControllerRevisionsToKeep
	if updateRevisionNumber < 0 || oldestToKeep <= 0 {
		return 0, nil
	}
	candidates := make([]*appsv1.ControllerRevision, 0, len(revisions))
	for i := range revisions {
		revision := &revisions[i]
		if revision.Name == pcs.Status.UpdateRevision || revision.Name == pcs.Status.CurrentRevision || revision.Revision >= oldestToKeep {
			continue
		}
		candidates = append(candidates, revision)
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	referenced, err := r.listReferencedRevisionNames(ctx, pcs)
	if err != nil {
		return 0, err
	}
	var deleteErrors []error
	deleted := 0
	for _, revision := range candidates {
		if referenced.Has(revision.Name) {
			continue
		}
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
