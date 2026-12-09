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
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const errCodeSyncControllerRevision grovecorev1beta1.ErrorCode = "ERR_SYNC_CONTROLLER_REVISION"

// preparePCSGenerationChange prepares generation metadata, the update revision and update progress on the owned
// working copy using the target revision and history populated in state by the ControllerRevision component.
// A true result means baseline metadata was initialized and must be persisted before further planning.
// A false result can still include a newly prepared update. The status is not persisted here.
func (r *_resource) preparePCSGenerationChange(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State, reconcileTime metav1.Time) (bool, error) {
	legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash := componentutils.ComputePCSHashes(pcs)
	var targetRevision *appsv1.ControllerRevision
	var controllerRevisions []appsv1.ControllerRevision
	var targetRevisionName string
	if state != nil && state.TargetRevision != nil {
		targetRevision = state.TargetRevision
		controllerRevisions = state.ControllerRevisions
		targetRevisionName = targetRevision.Name
	}

	if initializePCSGenerationBaseline(pcs, schedulingConfigurationHash, combinedGenerationHash, targetRevisionName) {
		return true, nil
	}

	// Steady state: spec.template already matches the recorded UpdateRevision.
	if targetRevision != nil && pcs.Status.UpdateRevision == targetRevision.Name {
		return false, nil
	}

	// Determine whether spec.template starts an update, and decode the previous template for Coherent scope.
	startUpdate := false
	var previousTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec
	if pcs.Status.UpdateRevision != "" {
		previousRevision := controllerrevision.FindByName(controllerRevisions, pcs.Status.UpdateRevision)
		if previousRevision != nil {
			var err error
			previousTemplate, err = controllerrevision.Template(previousRevision)
			if err != nil {
				return false, groveerr.WrapError(err, errCodeSyncControllerRevision, component.OperationSync,
					fmt.Sprintf("could not decode ControllerRevision %s of PodCliqueSet: %v", pcs.Status.UpdateRevision, client.ObjectKeyFromObject(pcs)))
			}
			if !apiequality.Semantic.DeepEqual(previousTemplate, controllerrevision.NormalizeTemplate(&pcs.Spec.Template)) {
				startUpdate = true
			}
		} else {
			// Previous UpdateRevision no longer exists; fall back to generation hashes.
			startUpdate = generationHashesDiffer(pcs, legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash)
		}
	} else {
		// Legacy PodCliqueSet adopted from an operator without revisions; compare generation hashes.
		startUpdate = generationHashesDiffer(pcs, legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash)
	}

	if !startUpdate {
		if targetRevisionName != "" {
			pcs.Status.UpdateRevision = targetRevisionName
		}
		return false, nil
	}

	var scope updateScope
	if !requiresPCSReplicaRecreation(pcs, schedulingConfigurationHash) && componentutils.IsCoherentStrategy(pcs) {
		var err error
		scope, err = r.computeCoherentUpdateScope(ctx, pcs, previousTemplate)
		if err != nil {
			return false, groveerr.WrapError(err, errCodeComputeCoherentUpdateScope, component.OperationSync,
				fmt.Sprintf("could not compute coherent update scope for PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
		}
	}
	pcs.Status.UpdateProgress = preparePCSUpdateProgress(pcs, schedulingConfigurationHash, scope, reconcileTime)
	pcs.Status.CurrentGenerationHash = new(targetGenerationHash(targetRevision, combinedGenerationHash))
	pcs.Status.UpdatedReplicas = 0
	if targetRevisionName != "" {
		pcs.Status.UpdateRevision = targetRevisionName
	}
	return false, nil
}

// generationHashesDiffer reports whether the desired specification differs from the recorded generation hashes.
func generationHashesDiffer(pcs *grovecorev1beta1.PodCliqueSet, legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash string) bool {
	recordedSchedulingConfigurationHash := *pcs.Status.AppliedSchedulingConfigurationHash
	if componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		recordedSchedulingConfigurationHash = ptr.Deref(pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash, "")
	}
	matchesCombinedGeneration := *pcs.Status.CurrentGenerationHash == combinedGenerationHash
	isUnchangedLegacyGeneration := *pcs.Status.CurrentGenerationHash == legacyGenerationHash &&
		schedulingConfigurationHash == recordedSchedulingConfigurationHash
	return !matchesCombinedGeneration && !isUnchangedLegacyGeneration
}

// targetGenerationHash returns the generation hash of an update to targetRevision. A reused revision keeps the
// generation hash recorded on it, so a rollback matches replicas still running it even when hashing changed since.
// Otherwise it is the freshly computed hash.
func targetGenerationHash(targetRevision *appsv1.ControllerRevision, combinedGenerationHash string) string {
	if targetRevision != nil {
		if generationHash := controllerrevision.GenerationHash(targetRevision); generationHash != "" {
			return generationHash
		}
	}
	return combinedGenerationHash
}

// initializePCSGenerationBaseline fills missing metadata without rewriting an existing identity or target.
// A new PodCliqueSet has no replicas yet, so UpdateRevision and CurrentRevision are initialized together from
// targetRevisionName. An existing legacy PodCliqueSet leaves CurrentRevision empty until replica convergence is
// confirmed. Admission rejects scheduling changes until the applied baseline exists, so desired scheduling is a
// valid fallback for legacy objects without any recorded scheduling metadata.
func initializePCSGenerationBaseline(pcs *grovecorev1beta1.PodCliqueSet, schedulingConfigurationHash, combinedGenerationHash, targetRevisionName string) bool {
	initialized := false
	if pcs.Status.CurrentGenerationHash == nil {
		pcs.Status.CurrentGenerationHash = new(combinedGenerationHash)
		if targetRevisionName != "" {
			pcs.Status.UpdateRevision = targetRevisionName
			pcs.Status.CurrentRevision = targetRevisionName
		}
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
