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
	"fmt"
	"maps"
	"strconv"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodeListPodCliqueScalingGroups         grovecorev1beta1.ErrorCode = "ERR_LIST_PODCLIQUESCALINGGROUPS"
	errCodeDeletePodCliqueScalingGroups       grovecorev1beta1.ErrorCode = "ERR_DELETE_PODCLIQUESCALINGGROUPS"
	errCodeCreateOrPatchPodCliqueScalingGroup grovecorev1beta1.ErrorCode = "ERR_CREATE_OR_PATCH_PODCLIQUESCALINGGROUP"
	errCodeSetControllerReference             grovecorev1beta1.ErrorCode = "ERR_SET_CONTROLLER_REFERENCE"
	errCodeGetPCSReplicaIndex                 grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errCodeGroupPCSGsByPCSReplicaIndex        grovecorev1beta1.ErrorCode = "ERR_GROUP_PCSGS_BY_PCS_REPLICA_INDEX"
	errCodeResolvePCSReplicaRevision          grovecorev1beta1.ErrorCode = "ERR_RESOLVE_PCS_REPLICA_REVISION"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                             = (*_resource)(nil)
)

type _resource struct {
	client        client.Client
	scheme        *runtime.Scheme
	eventRecorder record.EventRecorder
}

// New creates an instance of PodCliqueScalingGroup components operator.
func New(client client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:        client,
		scheme:        scheme,
		eventRecorder: eventRecorder,
	}
}

// GetExistingResourceNames returns the names of all the existing resources that the PodCliqueScalingGroup Operator manages.
func (r _resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	pcsgList := &grovecorev1beta1.PodCliqueScalingGroupList{}
	if err := r.client.List(ctx,
		pcsgList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getPodCliqueScalingGroupSelectorLabels(pcsObjMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodCliqueScalingGroups,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodCliqueScalingGroup for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pcsObjMeta, pcsgList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns the requested PCS replica indices
// that still have PodCliqueScalingGroups controlled by the PCS. Terminating
// PodCliqueScalingGroups count as remaining. Their descendants are outside this scope.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	pcsgs, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListPodCliqueScalingGroups,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list PodCliqueScalingGroups for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(pcsReplicaIndices, pcsgs, getPCSReplicaIndexForPodCliqueScalingGroup)
}

// getPCSReplicaIndexForPodCliqueScalingGroup resolves the PCS replica index of a
// PodCliqueScalingGroup already selected by namespace, labels, and PCS controller
// UID. Successful resolution returns inScope=true because it belongs to this
// observation scope; requested-index membership is checked by the collector.
func getPCSReplicaIndexForPodCliqueScalingGroup(pcsg *grovecorev1beta1.PodCliqueScalingGroup) (pcsReplicaIndex int, inScope bool, err error) {
	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from PodCliqueScalingGroup %v", client.ObjectKeyFromObject(pcsg)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// Sync synchronizes all resources that the PodCliqueScalingGroup Operator manages.
func (r _resource) Sync(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
) (pcssync.Result, error) {
	pcsgs, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(
			err, errCodeListPodCliqueScalingGroups, component.OperationSync,
			fmt.Sprintf("failed to list PodCliqueScalingGroups for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}

	pcsgsByPCSReplicaIndex, err := componentutils.GroupPCSGsByPCSReplicaIndex(pcsgs)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(
			err, errCodeGroupPCSGsByPCSReplicaIndex, component.OperationSync,
			fmt.Sprintf("failed to group PodCliqueScalingGroups for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}

	expectedPCSGFQNsByPCSReplicaIndex := componentutils.GetPCSGFQNsForPCSReplicaIndices(
		pcs, state.ExpectedReplicaIndices,
	)
	err = r.triggerDeletionOfExcessPCSGs(
		ctx, logger, pcs, pcsgsByPCSReplicaIndex, expectedPCSGFQNsByPCSReplicaIndex,
	)
	if err != nil {
		return pcssync.Result{}, err
	}
	if err := r.createOrUpdatePCSGs(ctx, logger, pcs, pcsgsByPCSReplicaIndex, state.ExpectedReplicaIndices); err != nil {
		return pcssync.Result{}, err
	}

	return pcssync.Result{}, nil
}

// triggerDeletionOfExcessPCSGs deletes PodCliqueScalingGroups that are not expected.
func (r _resource) triggerDeletionOfExcessPCSGs(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsgsByPCSReplicaIndex map[int][]grovecorev1beta1.PodCliqueScalingGroup,
	expectedPCSGFQNsByPCSReplicaIndex map[int][]string,
) error {
	expectedPCSGFQNs := sets.New[string]()
	for _, replicaPCSGFQNs := range expectedPCSGFQNsByPCSReplicaIndex {
		expectedPCSGFQNs.Insert(replicaPCSGFQNs...)
	}

	var deleteTasks []utils.Task
	for _, pcsgs := range pcsgsByPCSReplicaIndex {
		for _, pcsg := range pcsgs {
			if expectedPCSGFQNs.Has(pcsg.Name) {
				continue
			}
			pcsgObjectKey := client.ObjectKeyFromObject(&pcsg)
			deleteTasks = append(deleteTasks, utils.Task{
				Name: fmt.Sprintf("DeletePodCliqueScalingGroup-%s", pcsgObjectKey),
				Fn: func(ctx context.Context) error {
					return r.doDelete(ctx, logger, pcs, pcsgObjectKey)
				},
			})
		}
	}

	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks); runResult.HasErrors() {
		return runResult.GetAggregatedError()
	}
	return nil
}

// createOrUpdatePCSGs creates or updates the expected PodCliqueScalingGroups.
func (r _resource) createOrUpdatePCSGs(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsgsByReplicaIndex map[int][]grovecorev1beta1.PodCliqueScalingGroup, expectedReplicaIndices []int) error {
	existingPCSGFQNs := sets.New[string]()
	for _, pcsgs := range pcsgsByReplicaIndex {
		for _, pcsg := range pcsgs {
			existingPCSGFQNs.Insert(pcsg.Name)
		}
	}

	// A missing PodCliqueScalingGroup of a preserved replica is rebuilt from the revision the replica runs.
	replicaIndicesWithMissingPCSGs := make([]int, 0, len(expectedReplicaIndices))
	for _, replicaIndex := range expectedReplicaIndices {
		for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
			if !existingPCSGFQNs.Has(apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replicaIndex}, pcsgConfig.Name)) {
				replicaIndicesWithMissingPCSGs = append(replicaIndicesWithMissingPCSGs, replicaIndex)
				break
			}
		}
	}
	replicaRevisions, err := componentutils.ResolvePCSReplicaRevisions(ctx, r.client, pcs, replicaIndicesWithMissingPCSGs)
	if err != nil {
		return groveerr.WrapError(err, errCodeResolvePCSReplicaRevision, component.OperationSync,
			fmt.Sprintf("Error resolving the revisions of PodCliqueSet %v replicas", client.ObjectKeyFromObject(pcs)))
	}

	var tasks []utils.Task
	for _, replicaIndex := range expectedReplicaIndices {
		var replicaRevision *componentutils.PCSReplicaRevision
		if revision, ok := replicaRevisions[replicaIndex]; ok {
			replicaRevision = &revision
		}
		for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
			pcsgFQN := apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replicaIndex}, pcsgConfig.Name)
			pcsgObjectKey := client.ObjectKey{Name: pcsgFQN, Namespace: pcs.Namespace}
			pcsgExists := existingPCSGFQNs.Has(pcsgFQN)
			tasks = append(tasks, utils.Task{
				Name: fmt.Sprintf("CreateOrUpdatePodCliqueScalingGroup-%s", pcsgObjectKey),
				Fn: func(ctx context.Context) error {
					return r.doCreateOrUpdate(ctx, logger, pcs, replicaIndex, pcsgObjectKey, pcsgConfig, pcsgExists, replicaRevision)
				},
			})
		}
	}

	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return runResult.GetAggregatedError()
	}
	logger.V(1).Info("Successfully synced PodCliqueScalingGroups for PodCliqueSet")
	return nil
}

// Delete deletes all resources that the PodCliqueScalingGroup Operator manages.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	logger.Info("Triggering delete of PodCliqueScalingGroups")
	if err := r.client.DeleteAllOf(ctx,
		&grovecorev1beta1.PodCliqueScalingGroup{},
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getPodCliqueScalingGroupSelectorLabels(pcsObjMeta))); err != nil {
		return groveerr.WrapError(err,
			errCodeDeletePodCliqueScalingGroups,
			component.OperationDelete,
			fmt.Sprintf("Error deleting PodCliqueScalingGroup for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	logger.Info("Deleted PodCliqueScalingGroups")
	return nil
}

// doCreateOrUpdate creates or updates a single PCSG resource.
func (r _resource) doCreateOrUpdate(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplica int,
	pcsgObjectKey client.ObjectKey,
	pcsgConfig grovecorev1beta1.PodCliqueScalingGroupConfig,
	pcsgExists bool,
	replicaRevision *componentutils.PCSReplicaRevision,
) error {
	logger.V(1).Info("CreateOrUpdate PodCliqueScalingGroup", "objectKey", pcsgObjectKey)
	pcsg := emptyPodCliqueScalingGroup(pcsgObjectKey)

	_, err := k8sutils.CreateOrPatchSpec(ctx, r.client, pcsg, func() error {
		return r.buildResource(pcsg, pcs, pcsReplica, pcsgConfig, pcsgExists, replicaRevision)
	})
	if err != nil {
		r.eventRecorder.Eventf(pcs, corev1.EventTypeWarning, constants.ReasonPodCliqueScalingGroupCreateOrUpdateFailed, "Error creating or updating PodCliqueScalingGroup %v: %v", pcsgObjectKey, err)
		return groveerr.WrapError(
			err,
			errCodeCreateOrPatchPodCliqueScalingGroup,
			component.OperationSync,
			fmt.Sprintf("Error creating or updating PodCliqueScalingGroup: %v for PodCliqueSet: %v", pcsgObjectKey, client.ObjectKeyFromObject(pcs)),
		)
	}

	r.eventRecorder.Eventf(pcs, corev1.EventTypeNormal, constants.ReasonPodCliqueScalingGroupCreateSuccessful, "Created PodCliqueScalingGroup %v", pcsgObjectKey)
	logger.V(1).Info("Created or updated PodCliqueScalingGroup", "objectKey", pcsgObjectKey)
	return nil
}

// doDelete deletes a single PCSG resource.
func (r _resource) doDelete(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsgObjectKey client.ObjectKey) error {
	logger.Info("Delete PodCliqueScalingGroup", "objectKey", pcsgObjectKey)
	pcsg := emptyPodCliqueScalingGroup(pcsgObjectKey)
	if err := r.client.Delete(ctx, pcsg); err != nil {
		r.eventRecorder.Eventf(pcs, corev1.EventTypeWarning, constants.ReasonPodCliqueScalingGroupDeleteFailed, "Error deleting PodCliqueScalingGroup %v: %v", pcsgObjectKey, err)
		return groveerr.WrapError(err,
			errCodeDeletePodCliqueScalingGroups,
			component.OperationSync,
			fmt.Sprintf("Error in delete of PodCliqueScalingGroup: %v", pcsg),
		)
	}
	r.eventRecorder.Eventf(pcs, corev1.EventTypeNormal, constants.ReasonPodCliqueScalingGroupDeleteSuccessful, "Deleted PodCliqueScalingGroup %v", pcsgObjectKey)
	logger.Info("Triggered delete of PodCliqueScalingGroup", "objectKey", pcsgObjectKey)
	return nil
}

// buildResource configures a PCSG with the desired state from the template. A preserved PCSG keeps its spec and
// revision. A missing PCSG of a preserved replica is rebuilt from replicaRevision, the revision its siblings run, so
// its members are built from that revision too. Every other PCSG is built from spec.template.
func (r _resource) buildResource(pcsg *grovecorev1beta1.PodCliqueScalingGroup, pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pcsgConfig grovecorev1beta1.PodCliqueScalingGroupConfig, pcsgExists bool, replicaRevision *componentutils.PCSReplicaRevision) error {
	revision := pcs.Status.UpdateRevision
	generationHash := *pcs.Status.CurrentGenerationHash
	if !pcsgExists && replicaRevision != nil {
		if revisionConfig, ok := lo.Find(replicaRevision.Template.PodCliqueScalingGroupConfigs, func(config grovecorev1beta1.PodCliqueScalingGroupConfig) bool {
			return config.Name == pcsgConfig.Name
		}); ok {
			pcsgConfig = revisionConfig
			revision = replicaRevision.Name
			if replicaRevision.GenerationHash != "" {
				generationHash = replicaRevision.GenerationHash
			}
		}
	}
	if err := controllerutil.SetControllerReference(pcs, pcsg, r.scheme); err != nil {
		return groveerr.WrapError(err,
			errCodeSetControllerReference,
			component.OperationSync,
			fmt.Sprintf("Error setting controller reference for PodCliqueScalingGroup: %v", client.ObjectKeyFromObject(pcsg)),
		)
	}
	// Add finalizer at creation so PCSG controller does not need a separate PATCH on first reconcile.
	controllerutil.AddFinalizer(pcsg, apiconstants.FinalizerPodCliqueScalingGroup)
	// Only set replicas when creating the PCSG to allow external scaling (HPA, direct patching)
	// Post-creation scaling must be done directly on the PCSG resource, not via PCS template
	if !pcsgExists {
		pcsg.Spec.Replicas = *pcsgConfig.Replicas
	}
	preserveRevision := pcsgExists && componentutils.ShouldPreservePCSReplicaRevision(pcs, pcsReplica)
	resourceGenerationHash := pcsg.Labels[apicommon.LabelPodCliqueSetGenerationHash]
	if preserveRevision {
		// Migrate an existing resource using only its previously reconciled generation.
		if resourceGenerationHash == "" && pcsg.Status.CurrentPodCliqueSetGenerationHash != nil {
			resourceGenerationHash = *pcsg.Status.CurrentPodCliqueSetGenerationHash
		}
		revision = pcsg.Labels[apicommon.LabelPodCliqueSetRevision]
	} else {
		resourceGenerationHash = generationHash
		pcsg.Spec.MinAvailable = pcsgConfig.MinAvailable
		pcsg.Spec.CliqueNames = pcsgConfig.CliqueNames
	}
	pcsg.Labels = getLabels(pcs, pcsReplica, client.ObjectKeyFromObject(pcsg))
	if revision != "" {
		pcsg.Labels[apicommon.LabelPodCliqueSetRevision] = revision
	}
	componentutils.SetMaterializedPCSGenerationHash(&pcsg.ObjectMeta, resourceGenerationHash)
	pcsg.Annotations = getAnnotations(pcsgConfig)
	pcsg.Annotations = propagateMNNVLAnnotations(pcsg.Annotations, pcs.Annotations)
	// A PCS pod-template change does not necessarily change the PCSG spec, so it would not trigger
	// the PCSG's primary watch. Under OnDelete, changing this annotation wakes the actual PCSG resource
	// so it can propagate the latest template to its member PodCliques without deriving sparse PCS
	// replica identities from spec.replicas or deleting any Pods.
	if !componentutils.IsRollingUpdateStrategy(pcs) && pcs.Status.CurrentGenerationHash != nil {
		if pcsg.Annotations == nil {
			pcsg.Annotations = make(map[string]string)
		}
		pcsg.Annotations[apiconstants.AnnotationOnDeletePodCliqueSetGenerationHash] = *pcs.Status.CurrentGenerationHash
	} else {
		delete(pcsg.Annotations, apiconstants.AnnotationOnDeletePodCliqueSetGenerationHash)
	}

	return nil
}

// propagateMNNVLAnnotations inherits the MNNVL group annotation from the parent PCS
// onto the target annotations when it is not already present.
func propagateMNNVLAnnotations(annotations map[string]string, pcsAnnotations map[string]string) map[string]string {
	annotations = propagateAnnotation(annotations, pcsAnnotations, mnnvl.AnnotationMNNVLGroup)
	return annotations
}

// propagateAnnotation copies the annotation identified by key from source to
// target when it exists in source and is not already present in target.
func propagateAnnotation(target map[string]string, source map[string]string, key string) map[string]string {
	val, found := source[key]
	if !found {
		return target
	}
	if _, exists := target[key]; exists {
		return target
	}
	if target == nil {
		target = make(map[string]string)
	}
	target[key] = val
	return target
}

// getAnnotations constructs annotations for a PodCliqueScalingGroup resource.
func getAnnotations(pcsgConfig grovecorev1beta1.PodCliqueScalingGroupConfig) map[string]string {
	if len(pcsgConfig.Annotations) == 0 {
		return nil
	}
	annotations := make(map[string]string, len(pcsgConfig.Annotations))
	maps.Copy(annotations, pcsgConfig.Annotations)
	return annotations
}

// getLabels constructs labels for a PodCliqueScalingGroup resource.
func getLabels(pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pclqScalingGroupObjKey client.ObjectKey) map[string]string {
	componentLabels := map[string]string{
		apicommon.LabelAppNameKey:               pclqScalingGroupObjKey.Name,
		apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueScalingGroup,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(pcsReplica),
	}
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
		componentLabels,
	)
}

// getPodCliqueScalingGroupSelectorLabels returns labels for selecting all PCSGs of a PodCliqueSet.
func getPodCliqueScalingGroupSelectorLabels(pcsObjMeta metav1.ObjectMeta) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjMeta.Name),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
		},
	)
}

// emptyPodCliqueScalingGroup creates an empty PCSG with only metadata set.
func emptyPodCliqueScalingGroup(objKey client.ObjectKey) *grovecorev1beta1.PodCliqueScalingGroup {
	return &grovecorev1beta1.PodCliqueScalingGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objKey.Name,
			Namespace: objKey.Namespace,
		},
	}
}
