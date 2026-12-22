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

package podcliquescalinggroup

import (
	"context"

	"github.com/ai-dynamo/grove/operator/api/common/constants"
	groveconfigv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsgcomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliquescalinggroup/components"
	ctrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/internal/podgangmigrator"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllogger "sigs.k8s.io/controller-runtime/pkg/log"
)

// Reconciler reconciles PodCliqueScalingGroup objects.
type Reconciler struct {
	config                  groveconfigv1beta1.PodCliqueScalingGroupControllerConfiguration
	client                  ctrlclient.Client
	eventRecorder           record.EventRecorder
	reconcileStatusRecorder ctrlcommon.ReconcileErrorRecorder
	operatorRegistry        component.OperatorRegistry[grovecorev1beta1.PodCliqueScalingGroup, component.EmptyState, component.NoResult]
	expectationStore        *expect.ExpectationsStore
}

// NewReconciler creates a new instance of the PodClique Reconciler.
func NewReconciler(mgr ctrl.Manager, controllerCfg groveconfigv1beta1.PodCliqueScalingGroupControllerConfiguration) *Reconciler {
	eventRecorder := mgr.GetEventRecorderFor(controllerName)
	client := mgr.GetClient()
	expectationStore := expect.NewExpectationsStore()
	return &Reconciler{
		config:                  controllerCfg,
		client:                  client,
		eventRecorder:           eventRecorder,
		reconcileStatusRecorder: ctrlcommon.NewReconcileErrorRecorder(client),
		operatorRegistry:        pcsgcomponent.CreateOperatorRegistry(mgr, eventRecorder, expectationStore),
		expectationStore:        expectationStore,
	}
}

// GetPCSReplicaResourceObserver returns the existing PodCliqueScalingGroup
// component registry's read-only observer for PCS replica resources.
func (r *Reconciler) GetPCSReplicaResourceObserver() component.PCSReplicaResourceObserver {
	return r.operatorRegistry
}

// Reconcile reconciles a PodCliqueScalingGroup resource.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := ctrllogger.FromContext(ctx).WithName(controllerName)

	// GetPodCliqueSet is called 3× per reconcile (spec, status, podclique sync) — memoize.
	ctx = componentutils.WithPodCliqueSetCache(ctx)

	pcsg := &grovecorev1beta1.PodCliqueScalingGroup{}
	if result := ctrlutils.GetPodCliqueScalingGroup(ctx, r.client, logger, req.NamespacedName, pcsg); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result.Result()
	}

	// Check if the deletion timestamp has not been set, do not handle if it is
	var deletionOrSpecReconcileFlowResult ctrlcommon.ReconcileStepResult
	if !pcsg.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(pcsg, constants.FinalizerPodCliqueScalingGroup) {
			return ctrlcommon.DoNotRequeue().Result()
		}
		dLog := logger.WithValues("operation", "delete")
		deletionOrSpecReconcileFlowResult = r.triggerDeletionFlow(ctx, dLog, pcsg)
	} else {
		// While the owning PodCliqueSet is being migrated to the epoch-based PodGang scheme, do not act on
		// spec changes (scaling), so scaling does not interleave with the migration. Deletion is allowed to
		// proceed so cleanup is never blocked. The gate condition is set before the manager starts, so it is
		// already observed on the first reconcile of a legacy PodCliqueSet.
		pcs, err := componentutils.GetPodCliqueSet(ctx, r.client, pcsg.ObjectMeta)
		if err != nil {
			return ctrlcommon.ReconcileWithErrors("failed to get owner PodCliqueSet for PodGang migration gate check", err).Result()
		}
		if podgangmigrator.IsMigrationInProgress(pcs) {
			logger.Info("PodGang migration in progress for owner PodCliqueSet; requeuing without acting", "podCliqueSet", ctrlclient.ObjectKeyFromObject(pcs))
			return ctrlcommon.ReconcileAfter(podgangmigrator.MigrationRequeueInterval, "PodGang migration in progress for owner PodCliqueSet").Result()
		}
		specLog := logger.WithValues("operation", "specReconcile")
		deletionOrSpecReconcileFlowResult = r.reconcileSpec(ctx, specLog, pcsg)
	}

	if statusReconcileResult := r.reconcileStatus(ctx, logger, ctrlclient.ObjectKeyFromObject(pcsg)); ctrlcommon.ShortCircuitReconcileFlow(statusReconcileResult) {
		return statusReconcileResult.Result()
	}

	if ctrlcommon.ShortCircuitReconcileFlow(deletionOrSpecReconcileFlowResult) {
		return deletionOrSpecReconcileFlowResult.Result()
	}

	return ctrlcommon.DoNotRequeue().Result()
}
