// Copyright 2024 The Grove Authors.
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
	"fmt"

	"github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	internalconstants "github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcscomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	ctrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"

	"github.com/go-logr/logr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllogger "sigs.k8s.io/controller-runtime/pkg/log"
)

// Reconciler reconciles PodCliqueSet resources.
type Reconciler struct {
	config                          configv1beta1.PodCliqueSetControllerConfiguration
	tasConfig                       configv1beta1.TopologyAwareSchedulingConfiguration
	client                          ctrlclient.Client
	eventRecorder                   record.EventRecorder
	reconcileStatusRecorder         ctrlcommon.ReconcileErrorRecorder
	operatorRegistry                component.OperatorRegistry[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result]
	pcsGenerationStatusExpectations pcsexpectations.GenerationHashes
	controllerRevisionExpectations  pcsexpectations.ControllerRevisions
	scalingProgressExpectations     *pcsexpectations.ScalingProgress
	currentlyUpdatingExpectations   *pcsexpectations.CurrentlyUpdating
	// pcsgResourceObserver observes resources managed by the PCSG component registry.
	pcsgResourceObserver component.PCSReplicaResourceObserver
	// pclqResourceObserver observes resources managed by the PCLQ component registry.
	pclqResourceObserver component.PCSReplicaResourceObserver
}

// NewReconciler creates a new reconciler for PodCliqueSet.
// The PCSG and PCLQ registry observers are required to confirm PCS replica cleanup.
func NewReconciler(
	mgr ctrl.Manager,
	controllerCfg configv1beta1.PodCliqueSetControllerConfiguration,
	topologyAwareSchedulingConfig configv1beta1.TopologyAwareSchedulingConfiguration,
	networkConfig configv1beta1.NetworkAcceleration,
	schedRegistry scheduler.Registry,
	pcsgResourceObserver component.PCSReplicaResourceObserver,
	pclqResourceObserver component.PCSReplicaResourceObserver,
) *Reconciler {
	eventRecorder := mgr.GetEventRecorderFor(controllerName)
	client := mgr.GetClient()
	scalingProgressExpectations := &pcsexpectations.ScalingProgress{}
	currentlyUpdatingExpectations := &pcsexpectations.CurrentlyUpdating{}
	reconciler := &Reconciler{
		config:                        controllerCfg,
		tasConfig:                     topologyAwareSchedulingConfig,
		client:                        client,
		eventRecorder:                 eventRecorder,
		reconcileStatusRecorder:       ctrlcommon.NewReconcileErrorRecorder(client),
		scalingProgressExpectations:   scalingProgressExpectations,
		currentlyUpdatingExpectations: currentlyUpdatingExpectations,
		pcsgResourceObserver:          pcsgResourceObserver,
		pclqResourceObserver:          pclqResourceObserver,
	}
	reconciler.operatorRegistry = pcscomponent.CreateOperatorRegistry(mgr, eventRecorder, topologyAwareSchedulingConfig, networkConfig, schedRegistry, scalingProgressExpectations, currentlyUpdatingExpectations, &reconciler.pcsGenerationStatusExpectations, &reconciler.controllerRevisionExpectations)
	return reconciler
}

// Reconcile reconciles a PodCliqueSet resource.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := ctrllogger.FromContext(ctx).WithName(controllerName)

	pcs := &grovecorev1beta1.PodCliqueSet{}
	if result := ctrlutils.GetPodCliqueSet(ctx, r.client, logger, req.NamespacedName, pcs); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}

	if result := r.reconcileDelete(ctx, logger, pcs); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}
	if result := r.ensureGenerationStatusExpectationSatisfied(pcs); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}
	if result := r.ensureScalingProgressExpectationSatisfied(pcs); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}
	if result := r.ensureCurrentlyUpdatingExpectationSatisfied(pcs); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}

	state := &pcssync.State{}
	reconcileSpecFlowResult := r.reconcileSpec(ctx, logger, pcs, state)
	hasAllDesiredReplicaIndices := state.ReplicasPlanned && len(state.ExpectedReplicaIndices) == int(pcs.Spec.Replicas)
	hasReplicaCleanupWork := state.ReplicasPlanned && len(state.ScaleInReplicaIndices) > 0

	// Cleanup can temporarily exclude replacement targets from the expected set.
	// Keep status current while those replicas are unavailable.
	shouldReconcileStatus := hasAllDesiredReplicaIndices || hasReplicaCleanupWork
	if !shouldReconcileStatus {
		return reconcileSpecFlowResult.Result()
	}
	if statusReconcileResult := r.reconcileStatus(ctx, logger, pcs, state); ctrlcommon.ShortCircuitReconcileFlow(statusReconcileResult) {
		return statusReconcileResult.Result()
	}

	return reconcileSpecFlowResult.Result()
}

// ensureGenerationStatusExpectationSatisfied waits for the last persisted generation hashes and update revision
// before any spec work.
func (r *Reconciler) ensureGenerationStatusExpectationSatisfied(pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if r.pcsGenerationStatusExpectations.ClearIfSatisfied(pcs.ObjectMeta, pcs.Status.CurrentGenerationHash, pcs.Status.AppliedSchedulingConfigurationHash, pcs.Status.UpdateRevision) {
		return ctrlcommon.ContinueReconcile()
	}
	return ctrlcommon.ReconcileAfter(internalconstants.InformerCacheSyncRetryInterval,
		fmt.Sprintf("generation status is not up-to-date for PodCliqueSet: %v", ctrlclient.ObjectKeyFromObject(pcs)))
}

// ensureScalingProgressExpectationSatisfied waits until the informer cache contains the last persisted scaling progress.
func (r *Reconciler) ensureScalingProgressExpectationSatisfied(pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if r.scalingProgressExpectations.ClearIfSatisfied(pcs.ObjectMeta, pcs.Status.ScalingProgress) {
		return ctrlcommon.ContinueReconcile()
	}
	return ctrlcommon.ReconcileAfter(
		internalconstants.InformerCacheSyncRetryInterval,
		fmt.Sprintf("PodCliqueSet scaling progress is not yet visible in the informer cache: %v", ctrlclient.ObjectKeyFromObject(pcs)),
	)
}

// ensureCurrentlyUpdatingExpectationSatisfied waits until the informer cache reflects the last persisted
// CurrentlyUpdating selection. This chiefly prevents PCS replica recreation from planning a replacement
// against a stale selection.
func (r *Reconciler) ensureCurrentlyUpdatingExpectationSatisfied(pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	var currentlyUpdating []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress
	if pcs.Status.UpdateProgress != nil {
		currentlyUpdating = pcs.Status.UpdateProgress.CurrentlyUpdating
	}
	if r.currentlyUpdatingExpectations.ClearIfSatisfied(pcs.ObjectMeta, currentlyUpdating) {
		return ctrlcommon.ContinueReconcile()
	}
	return ctrlcommon.ReconcileAfter(
		internalconstants.InformerCacheSyncRetryInterval,
		fmt.Sprintf("PodCliqueSet CurrentlyUpdating selection is not yet visible in the informer cache: %v", ctrlclient.ObjectKeyFromObject(pcs)),
	)
}

// reconcileDelete handles PodCliqueSet deletion when a deletion timestamp is set.
func (r *Reconciler) reconcileDelete(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if !pcs.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(pcs, constants.FinalizerPodCliqueSet) {
			return ctrlcommon.DoNotRequeue()
		}
		dLog := logger.WithValues("operation", "delete")
		return r.triggerDeletionFlow(ctx, dLog, pcs)
	}
	return ctrlcommon.ContinueReconcile()
}
