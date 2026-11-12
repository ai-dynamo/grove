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

package podcliquesetreplica

import (
	"context"
	"fmt"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const errCodeSyncControllerRevision grovecorev1beta1.ErrorCode = "ERR_SYNC_CONTROLLER_REVISION"

// generationChange describes how spec.template relates to the current update target.
type generationChange struct {
	// revisionChanged reports that spec.template is no longer stored in UpdateRevision.
	revisionChanged bool
	// startUpdate reports that the change replaces Pods or replicas.
	startUpdate bool
	// previousTemplate is the template of the previous UpdateRevision. It is nil when that revision is unknown.
	previousTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec
}

// preparePCSGenerationChange prepares generation metadata, the update revision and update progress on the owned
// working copy. A true result means baseline metadata was initialized and must be persisted before further planning.
// A false result can still include a newly prepared update. Only the ControllerRevision is written here. The status
// is not persisted.
func (r *_resource) preparePCSGenerationChange(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, reconcileTime metav1.Time) (bool, error) {
	legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash := computePCSHashes(pcs)
	isNewPCS := pcs.Status.CurrentGenerationHash == nil
	if initializePCSGenerationBaseline(pcs, schedulingConfigurationHash, combinedGenerationHash) {
		// A new PodCliqueSet runs spec.template from the start. An existing one is compared with its hashes first.
		if isNewPCS {
			if err := r.recordUpdateRevision(ctx, pcs, nil); err != nil {
				return false, err
			}
		}
		return true, nil
	}

	change, err := r.detectGenerationChange(ctx, pcs, legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash)
	if err != nil {
		return false, groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
			fmt.Sprintf("could not compare spec.template with the update revision of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	if !change.startUpdate {
		if !change.revisionChanged {
			return false, nil
		}
		return false, r.recordUpdateRevision(ctx, pcs, nil)
	}

	revisions, err := controllerrevision.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return false, groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	var scope updateScope
	if !requiresPCSReplicaRecreation(pcs, schedulingConfigurationHash) && componentutils.IsCoherentStrategy(pcs) {
		scope, err = r.computeCoherentUpdateScope(ctx, pcs, change.previousTemplate)
		if err != nil {
			return false, groveerr.WrapError(err, errCodeComputeCoherentUpdateScope, component.OperationSync,
				fmt.Sprintf("could not compute coherent update scope for PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
		}
	}
	pcs.Status.UpdateProgress = preparePCSUpdateProgress(pcs, schedulingConfigurationHash, scope, reconcileTime)
	pcs.Status.CurrentGenerationHash = new(targetGenerationHash(revisions, &pcs.Spec.Template, combinedGenerationHash))
	pcs.Status.UpdatedReplicas = 0
	return false, r.recordUpdateRevision(ctx, pcs, revisions)
}

// detectGenerationChange decides whether spec.template starts an update.
//   - With a known UpdateRevision, an update starts only when a pod template or the scheduling configuration differs
//     semantically from it. Other edits, such as replicas, only move UpdateRevision.
//   - Without one, the PodCliqueSet was last reconciled by an operator without revisions, or the revision is gone.
//     The generation hashes decide.
func (r *_resource) detectGenerationChange(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash string) (generationChange, error) {
	if pcs.Status.UpdateRevision != "" {
		previous, err := controllerrevision.GetTemplate(ctx, r.client, pcs, pcs.Status.UpdateRevision)
		switch {
		case err == nil:
			if apiequality.Semantic.DeepEqual(previous, controllerrevision.NormalizeTemplate(&pcs.Spec.Template)) {
				return generationChange{}, nil
			}
			startUpdate := !controllerrevision.PodTemplatesEqual(previous, &pcs.Spec.Template) ||
				computeSchedulingConfigurationHash(buildSchedulingConfig(previous)) != schedulingConfigurationHash
			return generationChange{revisionChanged: true, startUpdate: startUpdate, previousTemplate: previous}, nil
		case !apierrors.IsNotFound(err):
			return generationChange{}, err
		}
	}

	recordedSchedulingConfigurationHash := *pcs.Status.AppliedSchedulingConfigurationHash
	if componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		recordedSchedulingConfigurationHash = ptr.Deref(pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash, "")
	}
	matchesCombinedGeneration := *pcs.Status.CurrentGenerationHash == combinedGenerationHash
	isUnchangedLegacyGeneration := *pcs.Status.CurrentGenerationHash == legacyGenerationHash &&
		schedulingConfigurationHash == recordedSchedulingConfigurationHash
	return generationChange{
		revisionChanged: true,
		startUpdate:     !matchesCombinedGeneration && !isUnchangedLegacyGeneration,
	}, nil
}

// targetGenerationHash returns the generation hash of an update to template. A revision that already stores the
// template keeps the generation hash recorded on it, so a rollback matches the replicas still running it even when
// hashing changed since. Otherwise it is the freshly computed hash.
func targetGenerationHash(revisions []appsv1.ControllerRevision, template *grovecorev1beta1.PodCliqueSetTemplateSpec, combinedGenerationHash string) string {
	if existing := controllerrevision.FindForTemplate(revisions, template); existing != nil {
		if generationHash := controllerrevision.GenerationHash(existing); generationHash != "" {
			return generationHash
		}
	}
	return combinedGenerationHash
}

// recordUpdateRevision ensures the ControllerRevision of spec.template and records it as UpdateRevision. The
// revision records CurrentGenerationHash, the generation of the children built from it. Without an active
// update and a CurrentRevision, every replica runs this revision, so it also becomes CurrentRevision. revisions
// is listed when nil.
func (r *_resource) recordUpdateRevision(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, revisions []appsv1.ControllerRevision) error {
	if revisions == nil {
		var err error
		if revisions, err = controllerrevision.ListOwned(ctx, r.client, pcs); err != nil {
			return groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
				fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
		}
	}
	revision, err := controllerrevision.EnsureForTemplate(ctx, r.client, pcs, revisions, ptr.Deref(pcs.Status.CurrentGenerationHash, ""))
	if err != nil {
		return groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
			fmt.Sprintf("could not ensure the ControllerRevision of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	pcs.Status.UpdateRevision = revision.Name
	isUpdateActive := componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs)
	if pcs.Status.CurrentRevision == "" && !isUpdateActive {
		pcs.Status.CurrentRevision = revision.Name
	}
	return nil
}

// initializePCSGenerationBaseline fills missing metadata without rewriting an existing identity or target.
// Admission rejects scheduling changes until the applied baseline exists, so desired scheduling is a valid
// fallback for legacy objects without any recorded scheduling metadata.
func initializePCSGenerationBaseline(pcs *grovecorev1beta1.PodCliqueSet, schedulingConfigurationHash, combinedGenerationHash string) bool {
	initialized := false
	if pcs.Status.CurrentGenerationHash == nil {
		pcs.Status.CurrentGenerationHash = new(combinedGenerationHash)
		initialized = true
	}
	if pcs.Status.AppliedSchedulingConfigurationHash == nil {
		appliedSchedulingConfigurationHash := schedulingConfigurationHash
		if progress := pcs.Status.UpdateProgress; progress != nil && ptr.Deref(progress.TargetSchedulingConfigurationHash, "") != "" {
			appliedSchedulingConfigurationHash = *progress.TargetSchedulingConfigurationHash
		}
		pcs.Status.AppliedSchedulingConfigurationHash = new(appliedSchedulingConfigurationHash)
		initialized = true
	}
	isUpdateActive := componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs)
	if isUpdateActive && ptr.Deref(pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash, "") == "" {
		pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash = new(*pcs.Status.AppliedSchedulingConfigurationHash)
		initialized = true
	}
	return initialized
}
