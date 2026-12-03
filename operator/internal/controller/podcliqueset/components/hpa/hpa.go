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

package hpa

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errListHPA   grovecorev1beta1.ErrorCode = "ERR_LIST_HPA"
	errSyncHPA   grovecorev1beta1.ErrorCode = "ERR_SYNC_HPA"
	errDeleteHPA grovecorev1beta1.ErrorCode = "ERR_DELETE_HPA"
)

// defaultCPUUtilizationPercent is the target the API server defaults an HPA without metrics to.
const defaultCPUUtilizationPercent int32 = 80

type _resource struct {
	client client.Client
	scheme *runtime.Scheme
}

// New creates an instance of HPA components operator.
func New(client client.Client, scheme *runtime.Scheme) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client: client,
		scheme: scheme,
	}
}

// GetExistingResourceNames returns the names of all the existing resources that the HPA Operator manages.
func (r _resource) GetExistingResourceNames(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	logger.V(1).Info("Looking for existing HPA resources")
	existingHPAs, err := r.listExistingHPAs(ctx, pcsObjMeta)
	if err != nil {
		return nil, err
	}
	return lo.Map(existingHPAs, func(hpa autoscalingv2.HorizontalPodAutoscaler, _ int) string { return hpa.Name }), nil
}

// Sync synchronizes all resources that the HPA Operator manages.
func (r _resource) Sync(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) (pcssync.Result, error) {
	existingHPAs, err := r.listExistingHPAs(ctx, pcs.ObjectMeta)
	if err != nil {
		return pcssync.Result{}, err
	}
	existingHPANames := lo.Map(existingHPAs, func(hpa autoscalingv2.HorizontalPodAutoscaler, _ int) string { return hpa.Name })

	expectedHPAInfos := r.computeExpectedHPAs(pcs, state.ExpectedReplicaIndices)
	replicaIndicesAwaitingResourceCleanup, err := r.getScaleInPCSReplicaIndicesAwaitingHPACleanup(ctx, existingHPAs, state.ScaleInReplicaIndices)
	if err != nil {
		return pcssync.Result{}, err
	}
	tasks := make([]utils.Task, 0, len(existingHPANames)+len(expectedHPAInfos))
	tasks = append(tasks, r.deleteExcessHPATasks(logger, pcs, existingHPANames, expectedHPAInfos)...)
	tasks = append(tasks, r.createOrUpdateHPATasks(logger, pcs, expectedHPAInfos)...)

	if runResult := utils.RunConcurrentlyWithSlowStart(ctx, logger, 1, tasks); runResult.HasErrors() {
		return pcssync.Result{}, groveerr.WrapError(runResult.GetAggregatedError(),
			errSyncHPA,
			component.OperationSync,
			fmt.Sprintf("Error CreateOrUpdate HorizontalPodAutoscalers for PodCliqueSet: %v, run summary: %s", client.ObjectKeyFromObject(pcs), runResult.GetSummary()),
		)
	}
	logger.V(1).Info("Successfully synced HorizontalPodAutoscalers for PodCliqueSet")
	return pcssync.Result{
		ScaleInReplicaIndicesAwaitingResourceCleanup: replicaIndicesAwaitingResourceCleanup,
	}, nil
}

// listExistingHPAs lists HPAs controlled by the PodCliqueSet.
func (r _resource) listExistingHPAs(ctx context.Context, pcsObjectMeta metav1.ObjectMeta) ([]autoscalingv2.HorizontalPodAutoscaler, error) {
	hpaList := &autoscalingv2.HorizontalPodAutoscalerList{}
	if err := r.client.List(ctx,
		hpaList,
		client.InNamespace(pcsObjectMeta.Namespace),
		client.MatchingLabels(getPodCliqueHPASelectorLabels(pcsObjectMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errListHPA,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing HorizontalPodAutoscaler for PodCliques belonging to PodCliqueSet: %s", k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
		)
	}
	return lo.Filter(hpaList.Items, func(hpa autoscalingv2.HorizontalPodAutoscaler, _ int) bool {
		return metav1.IsControlledBy(&hpa, &pcsObjectMeta)
	}), nil
}

// getScaleInPCSReplicaIndicesAwaitingHPACleanup returns scale-in PCS replica indices for which at least one HPA still exists.
func (r _resource) getScaleInPCSReplicaIndicesAwaitingHPACleanup(ctx context.Context, existingHPAs []autoscalingv2.HorizontalPodAutoscaler, scaleInReplicaIndices []int) ([]int, error) {
	scaleInPCSReplicaIndices := sets.New(scaleInReplicaIndices...)
	pcsReplicaIndicesAwaitingResourceCleanup := sets.New[int]()
	for i := range existingHPAs {
		pcsReplicaIndex, found, err := r.pcsReplicaIndexForHPA(ctx, &existingHPAs[i])
		if err != nil {
			return nil, err
		}
		if found && scaleInPCSReplicaIndices.Has(pcsReplicaIndex) {
			pcsReplicaIndicesAwaitingResourceCleanup.Insert(pcsReplicaIndex)
		}
	}
	return sets.List(pcsReplicaIndicesAwaitingResourceCleanup), nil
}

// pcsReplicaIndexForHPA returns the PCS replica index associated with an HPA.
func (r _resource) pcsReplicaIndexForHPA(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler) (int, bool, error) {
	if _, exists := hpa.Labels[apicommon.LabelPodCliqueSetReplicaIndex]; exists {
		pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(hpa.ObjectMeta)
		return pcsReplicaIndex, true, err
	}
	return r.pcsReplicaIndexFromScaleTarget(ctx, hpa)
}

// pcsReplicaIndexFromScaleTarget returns the PCS replica index from an HPA's scale target.
// This compatibility function can be removed once all existing HPAs carry LabelPodCliqueSetReplicaIndex.
func (r _resource) pcsReplicaIndexFromScaleTarget(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler) (int, bool, error) {
	targetObjectKey := client.ObjectKey{Namespace: hpa.Namespace, Name: hpa.Spec.ScaleTargetRef.Name}
	switch hpa.Spec.ScaleTargetRef.Kind {
	case constants.KindPodClique:
		pclq := &grovecorev1beta1.PodClique{}
		if err := r.client.Get(ctx, targetObjectKey, pclq); err != nil {
			if errors.IsNotFound(err) {
				return 0, false, nil
			}
			return 0, false, err
		}
		pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
		return pcsReplicaIndex, true, err
	case constants.KindPodCliqueScalingGroup:
		pcsg := &grovecorev1beta1.PodCliqueScalingGroup{}
		if err := r.client.Get(ctx, targetObjectKey, pcsg); err != nil {
			if errors.IsNotFound(err) {
				return 0, false, nil
			}
			return 0, false, err
		}
		pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta)
		return pcsReplicaIndex, true, err
	default:
		return 0, false, fmt.Errorf("unsupported scale target kind %q on HorizontalPodAutoscaler %v", hpa.Spec.ScaleTargetRef.Kind, client.ObjectKeyFromObject(hpa))
	}
}

// Delete deletes all resources that the HPA Operator manages.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	logger.Info("Triggering delete of HPA(s)")
	if err := r.client.DeleteAllOf(ctx,
		&autoscalingv2.HorizontalPodAutoscaler{},
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getPodCliqueHPASelectorLabels(pcsObjMeta)),
	); err != nil {
		return groveerr.WrapError(err,
			errDeleteHPA,
			component.OperationDelete,
			fmt.Sprintf("Error deleting HPA for PodCliqueSet %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	logger.Info("Deleted HPA(s)")
	return nil
}

// hpaInfo holds the state for a HPA resource. This will be used during sync run for HPA resources.
type hpaInfo struct {
	replicaIndex            int
	objectKey               client.ObjectKey
	targetScaleResourceKind string
	targetScaleResourceName string
	scaleConfig             grovecorev1beta1.AutoScalingConfig
}

// computeExpectedHPAs calculates the HPAs that should exist for the given PCS replica indices.
func (r _resource) computeExpectedHPAs(pcs *grovecorev1beta1.PodCliqueSet, replicaIndices []int) []hpaInfo {
	expectedHPAInfos := make([]hpaInfo, 0, (len(pcs.Spec.Template.Cliques)+len(pcs.Spec.Template.PodCliqueScalingGroupConfigs))*len(replicaIndices))
	for _, replicaIndex := range replicaIndices {
		expectedHPAInfos = append(expectedHPAInfos, computeExpectedHPAsForReplica(pcs, replicaIndex)...)
	}
	return expectedHPAInfos
}

// computeExpectedHPAsForReplica calculates the HPAs that should exist for one PCS replica index.
func computeExpectedHPAsForReplica(pcs *grovecorev1beta1.PodCliqueSet, replicaIndex int) []hpaInfo {
	var expectedHPAInfos []hpaInfo
	for _, pclqTemplateSpec := range pcs.Spec.Template.Cliques {
		if pclqTemplateSpec.Spec.ScaleConfig == nil {
			continue
		}
		pclqFQN := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replicaIndex}, pclqTemplateSpec.Name)
		expectedHPAInfos = append(expectedHPAInfos, hpaInfo{
			replicaIndex:            replicaIndex,
			objectKey:               client.ObjectKey{Namespace: pcs.Namespace, Name: pclqFQN},
			targetScaleResourceKind: constants.KindPodClique,
			targetScaleResourceName: pclqFQN,
			scaleConfig:             *pclqTemplateSpec.Spec.ScaleConfig,
		})
	}
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if pcsgConfig.ScaleConfig == nil {
			continue
		}
		pcsgFQN := apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replicaIndex}, pcsgConfig.Name)
		expectedHPAInfos = append(expectedHPAInfos, hpaInfo{
			replicaIndex:            replicaIndex,
			objectKey:               client.ObjectKey{Namespace: pcs.Namespace, Name: pcsgFQN},
			targetScaleResourceKind: constants.KindPodCliqueScalingGroup,
			targetScaleResourceName: pcsgFQN,
			scaleConfig:             *pcsgConfig.ScaleConfig,
		})
	}
	return expectedHPAInfos
}

// createOrUpdateHPATasks generates tasks to create or update HPAs.
func (r _resource) createOrUpdateHPATasks(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, expectedHPAInfos []hpaInfo) []utils.Task {
	createOrUpdateTasks := make([]utils.Task, 0, len(expectedHPAInfos))
	for _, expectedHPAInfo := range expectedHPAInfos {
		task := utils.Task{
			Name: fmt.Sprintf("CreateOrUpdateHPA-%s", expectedHPAInfo.objectKey.Name),
			Fn: func(ctx context.Context) error {
				return r.doCreateOrUpdateHPA(ctx, logger, pcs, expectedHPAInfo)
			},
		}
		logger.V(4).Info("Adding task to create or update HPA", "taskName", task.Name, "hpaObjectKey", expectedHPAInfo.objectKey, "targetResourceKind", expectedHPAInfo.targetScaleResourceKind, "targetResourceName", expectedHPAInfo.targetScaleResourceName)
		createOrUpdateTasks = append(createOrUpdateTasks, task)
	}
	return createOrUpdateTasks
}

// deleteExcessHPATasks generates tasks to delete HPAs that are no longer needed.
func (r _resource) deleteExcessHPATasks(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, existingHPANames []string, expectedHPAInfos []hpaInfo) []utils.Task {
	deleteTasks := make([]utils.Task, 0)
	expectedHPANames := lo.Map(expectedHPAInfos, func(h hpaInfo, _ int) string {
		return h.objectKey.Name
	})
	excessHPANames := lo.Filter(existingHPANames, func(existingHPAName string, _ int) bool {
		return !slices.Contains(expectedHPANames, existingHPAName)
	})
	for _, excessHPA := range excessHPANames {
		objectKey := client.ObjectKey{
			Namespace: pcs.Namespace,
			Name:      excessHPA,
		}
		task := utils.Task{
			Name: fmt.Sprintf("DeleteHPA-%s", excessHPA),
			Fn: func(ctx context.Context) error {
				return r.doDeleteHPA(ctx, logger, pcs.ObjectMeta, objectKey)
			},
		}
		logger.V(4).Info("Adding task to delete HPA", "taskName", task.Name, "hpaObjectKey", objectKey)
		deleteTasks = append(deleteTasks, task)
	}
	return deleteTasks
}

// doCreateOrUpdateHPA creates or updates a single HPA resource.
func (r _resource) doCreateOrUpdateHPA(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, expectedHPAInfo hpaInfo) error {
	logger.V(1).Info("Running CreateOrUpdate HPA", "targetScaleResourceKind", expectedHPAInfo.targetScaleResourceKind, "targetScaleResourceName", expectedHPAInfo.targetScaleResourceName, "hpaObjectKey", expectedHPAInfo.objectKey)
	hpa := emptyHPA(expectedHPAInfo.objectKey)
	opResult, err := k8sutils.CreateOrPatchSpec(ctx, r.client, hpa, func() error {
		return r.buildResource(pcs, hpa, expectedHPAInfo)
	})
	if err != nil {
		return groveerr.WrapError(err,
			errSyncHPA,
			component.OperationSync,
			fmt.Sprintf("Error creating or updating HPA: %v for [Kind: %s, Name: %s]", expectedHPAInfo.objectKey, expectedHPAInfo.targetScaleResourceKind, expectedHPAInfo.targetScaleResourceName),
		)
	}
	logger.V(1).Info("Triggered create or update of HPA", "hpaObjectKey", expectedHPAInfo.objectKey, "result", opResult)
	return nil
}

// doDeleteHPA deletes a single HPA resource.
func (r _resource) doDeleteHPA(ctx context.Context, logger logr.Logger, pcsObjectMeta metav1.ObjectMeta, objectKey client.ObjectKey) error {
	logger.Info("Running Delete HPA", "hpaObjectKey", objectKey)
	if err := r.client.Delete(ctx, emptyHPA(objectKey)); err != nil {
		if errors.IsNotFound(err) {
			logger.Info("HPA not found, deletion is a no-op", "objectKey", objectKey)
			return nil
		}
		return groveerr.WrapError(err,
			errDeleteHPA,
			component.OperationSync,
			fmt.Sprintf("Error deleting excess HPA for PodCliqueSet %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
		)
	}
	logger.Info("Triggered Delete of HPA", "hpaObjectKey", objectKey)
	return nil
}

// buildResource configures an HPA with the desired state.
func (r _resource) buildResource(pcs *grovecorev1beta1.PodCliqueSet, hpa *autoscalingv2.HorizontalPodAutoscaler, expectedHPAInfo hpaInfo) error {
	// MinReplicas is always set by defaulting webhook
	hpa.Spec.MinReplicas = expectedHPAInfo.scaleConfig.MinReplicas
	hpa.Spec.MaxReplicas = expectedHPAInfo.scaleConfig.MaxReplicas
	hpa.Spec.ScaleTargetRef = autoscalingv2.CrossVersionObjectReference{
		Kind:       expectedHPAInfo.targetScaleResourceKind,
		Name:       expectedHPAInfo.targetScaleResourceName,
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
	}
	hpa.Spec.Metrics = expectedHPAInfo.scaleConfig.Metrics
	if len(hpa.Spec.Metrics) == 0 {
		// The API server fills an empty metrics list with this default. Setting it here keeps the
		// desired spec equal to the stored one, so an unchanged HPA is not patched on every sync.
		hpa.Spec.Metrics = defaultMetrics()
	}
	hpa.Labels = getLabels(pcs.Name, hpa.Name, expectedHPAInfo.replicaIndex)
	if err := controllerutil.SetControllerReference(pcs, hpa, r.scheme); err != nil {
		return groveerr.WrapError(err,
			errSyncHPA,
			component.OperationSync,
			fmt.Sprintf("Error setting owner reference of HPA %s to PodGang %s", hpa.Name, pcs.Name),
		)
	}
	return nil
}

// defaultMetrics returns the metric the API server sets on an autoscaling/v2 HPA that has none:
// 80% average CPU utilization. See AutoScalingConfig.Metrics.
func defaultMetrics() []autoscalingv2.MetricSpec {
	return []autoscalingv2.MetricSpec{
		{
			Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricSource{
				Name: corev1.ResourceCPU,
				Target: autoscalingv2.MetricTarget{
					Type:               autoscalingv2.UtilizationMetricType,
					AverageUtilization: ptr.To(defaultCPUUtilizationPercent),
				},
			},
		},
	}
}

// getLabels constructs labels for an HPA resource.
func getLabels(pcsName, hpaName string, replicaIndex int) map[string]string {
	hpaComponentLabels := map[string]string{
		apicommon.LabelAppNameKey:               hpaName,
		apicommon.LabelComponentKey:             apicommon.LabelComponentNameHorizontalPodAutoscaler,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(replicaIndex),
	}
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		hpaComponentLabels,
	)
}

// getPodCliqueHPASelectorLabels returns labels for selecting all HPAs of a PodCliqueSet.
func getPodCliqueHPASelectorLabels(pcsObjectMeta metav1.ObjectMeta) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNameHorizontalPodAutoscaler,
		},
	)
}

// emptyHPA creates an empty HPA with only metadata set.
func emptyHPA(objKey client.ObjectKey) *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objKey.Name,
			Namespace: objKey.Namespace,
		},
	}
}
