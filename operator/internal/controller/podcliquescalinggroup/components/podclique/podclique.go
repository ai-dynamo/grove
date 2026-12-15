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

package podclique

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsgexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliquescalinggroup/expectations"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodeListResourceClaims                            grovecorev1beta1.ErrorCode = "ERR_LIST_RESOURCE_CLAIMS"
	errCodeGetPCSReplicaIndex                            grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errCodeListPodClique                                 grovecorev1beta1.ErrorCode = "ERR_LIST_PODCLIQUE"
	errCodeSetPodCliqueOwnerReference                    grovecorev1beta1.ErrorCode = "ERR_SET_PODCLIQUE_OWNER_REFERENCE"
	errCodePodCliqueOwnerMismatch                        grovecorev1beta1.ErrorCode = "ERR_PODCLIQUE_OWNER_MISMATCH"
	errCodeBuildPodClique                                grovecorev1beta1.ErrorCode = "ERR_BUILD_PODCLIQUE"
	errCodeCreatePodCliques                              grovecorev1beta1.ErrorCode = "ERR_CREATE_PODCLIQUES"
	errCodeDeletePodClique                               grovecorev1beta1.ErrorCode = "ERR_DELETE_PODCLIQUE"
	errCodeGetPodCliqueSet                               grovecorev1beta1.ErrorCode = "ERR_GET_PODCLIQUESET"
	errCodeMissingPCSReplicaIndex                        grovecorev1beta1.ErrorCode = "ERR_MISSING_PODCLIQUESET_REPLICA_INDEX"
	errCodePCSReplicaIndexIntConversion                  grovecorev1beta1.ErrorCode = "ERR_PODCLIQUESET_REPLICA_INDEX_CONVERSION"
	errCodeListPodCliquesForPCSG                         grovecorev1beta1.ErrorCode = "ERR_LIST_PODCLIQUE_FOR_PCSG"
	errCodeCreatePodClique                               grovecorev1beta1.ErrorCode = "ERR_CREATE_PODCLIQUE"
	errCodeParsePodCliqueScalingGroupReplicaIndex        grovecorev1beta1.ErrorCode = "ERR_PARSE_PODCLIQUESCALINGGROUP_REPLICA_INDEX"
	errCodeUpdateStatus                                  grovecorev1beta1.ErrorCode = "ERR_UPDATE_STATUS"
	errCodeComputePendingPodCliqueScalingGroupUpdateWork grovecorev1beta1.ErrorCode = "ERR_COMPUTE_PENDINGUPDATE_WORK"
	errCodeCreateOrUpdatePodCliques                      grovecorev1beta1.ErrorCode = "ERR_CREATE_OR_UPDATE_PODCLIQUES"
	errCodeSyncPCSGResourceClaim                         grovecorev1beta1.ErrorCode = "ERR_SYNC_PCSG_RESOURCE_CLAIM"
	errCodeGetPodGangMap                                 grovecorev1beta1.ErrorCode = "ERR_GET_PODGANGMAP"
	errCodeSyncPCSGPodIndexOffsets                       grovecorev1beta1.ErrorCode = "ERR_SYNC_PCSG_POD_INDEX_OFFSETS"
	errCodeCreatePCSGExpectationsStoreKey                grovecorev1beta1.ErrorCode = "ERR_CREATE_PODCLIQUESCALINGGROUP_EXPECTATIONS_STORE_KEY"
	errCodeReconcileReplicaPlacement                     grovecorev1beta1.ErrorCode = "ERR_RECONCILE_PCSG_REPLICA_PLACEMENT"
	errCodeResolveMemberRevision                         grovecorev1beta1.ErrorCode = "ERR_RESOLVE_MEMBER_REVISION"
	errCodeRelabelPodClique                              grovecorev1beta1.ErrorCode = "ERR_RELABEL_PODCLIQUE"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueScalingGroup, component.EmptyState, component.NoResult] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                                                 = (*_resource)(nil)

	errPCCGMinAvailableBreached = errors.New("minAvailable has been breached for PodCliqueScalingGroup")
)

type _resource struct {
	client            client.Client
	scheme            *runtime.Scheme
	eventRecorder     record.EventRecorder
	expectationsStore *expect.ExpectationsStore
}

// New creates a new PodClique operator for managing PodClique resources within PodCliqueScalingGroups
func New(client client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder, expStore *expect.ExpectationsStore) component.Operator[grovecorev1beta1.PodCliqueScalingGroup, component.EmptyState, component.NoResult] {
	return &_resource{
		client:            client,
		scheme:            scheme,
		eventRecorder:     eventRecorder,
		expectationsStore: expStore,
	}
}

// GetExistingResourceNames returns the names of all the existing resources that the PodClique Operator manages.
// GetExistingResourceNames returns the names of all existing PodCliques managed by the specified PodCliqueScalingGroup
func (r _resource) GetExistingResourceNames(ctx context.Context, logger logr.Logger, pcsgObjMeta metav1.ObjectMeta) ([]string, error) {
	logger.V(1).Info("Looking for existing PodCliques managed by PodCliqueScalingGroup")
	pclqList := &grovecorev1beta1.PodCliqueList{}
	if err := r.client.List(ctx,
		pclqList,
		client.InNamespace(pcsgObjMeta.Namespace),
		client.MatchingLabels(getPodCliqueSelectorLabels(pcsgObjMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodClique,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodCliques for PodCliqueScalingGroup: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsgObjMeta)),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pcsgObjMeta, pclqList.Items), nil
}

// ReplicaIndicesWithRemainingResources observes member PodCliques and PCSG-owned
// ResourceClaims associated with the requested PCS replica indices.
// Parent PCSGs need not exist. Association uses the PCS name and replica index,
// conservatively including descendants whose PCS incarnation cannot be established.
func (r _resource) ReplicaIndicesWithRemainingResources(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	pcsObjectKey := client.ObjectKeyFromObject(pcs)
	pclqSelectorLabels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)
	pclqSelectorLabels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodCliqueScalingGroupPodClique

	pclqList := &grovecorev1beta1.PodCliqueList{}
	if err := r.client.List(ctx, pclqList, client.InNamespace(pcs.Namespace), client.MatchingLabels(pclqSelectorLabels)); err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListPodClique, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list PCSG member PodCliques for PodCliqueSet %v", pcsObjectKey),
		)
	}

	pcsReplicaIndicesWithPodCliques, err := componentutils.CollectPCSReplicaIndicesWithRemainingResources(
		pcsReplicaIndices,
		pclqList.Items,
		getPCSReplicaIndexForPCSGOwnedPodClique,
	)
	if err != nil {
		return nil, err
	}

	claimList := &resourcev1.ResourceClaimList{}
	if err := r.client.List(ctx, claimList, client.InNamespace(pcs.Namespace), client.MatchingLabels(resourceclaim.ResourceClaimLabels(pcs.Name))); err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListResourceClaims, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list ResourceClaims for PodCliqueSet %v", pcsObjectKey),
		)
	}

	pcsReplicaIndicesWithResourceClaims, err := componentutils.CollectPCSReplicaIndicesWithRemainingResources(
		pcsReplicaIndices,
		claimList.Items,
		func(claim *resourcev1.ResourceClaim) (int, bool, error) {
			return getPCSReplicaIndexForPCSGOwnedResourceClaim(pcs.Name, claim)
		},
	)
	if err != nil {
		return nil, err
	}

	pcsReplicaIndicesWithRemainingResources := sets.New(pcsReplicaIndicesWithPodCliques...)
	pcsReplicaIndicesWithRemainingResources.Insert(pcsReplicaIndicesWithResourceClaims...)
	return sets.List(pcsReplicaIndicesWithRemainingResources), nil
}

// getPCSReplicaIndexForPCSGOwnedPodClique resolves the PCS replica index only for
// PodCliques controlled by a Grove PCSG. Namespace and label filtering happen
// during listing. With a nil error, inScope indicates controller-scope membership,
// not requested-index membership. The controller object need not exist.
func getPCSReplicaIndexForPCSGOwnedPodClique(pclq *grovecorev1beta1.PodClique) (pcsReplicaIndex int, inScope bool, err error) {
	if pcsgControllerOf(pclq) == nil {
		return 0, false, nil
	}

	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from PodClique %v", client.ObjectKeyFromObject(pclq)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// getPCSReplicaIndexForPCSGOwnedResourceClaim resolves the PCS replica index only for
// ResourceClaims controlled by a Grove PCSG. Namespace and label filtering happen
// during listing. With a nil error, inScope indicates controller-scope membership,
// not requested-index membership. Legacy index resolution needs no parent lookup.
func getPCSReplicaIndexForPCSGOwnedResourceClaim(pcsName string, claim *resourcev1.ResourceClaim) (pcsReplicaIndex int, inScope bool, err error) {
	controller := pcsgControllerOf(claim)
	if controller == nil {
		return 0, false, nil
	}

	pcsReplicaIndex, err = pcsReplicaIndexForPCSGResourceClaim(pcsName, claim, controller.Name)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from ResourceClaim %v", client.ObjectKeyFromObject(claim)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// pcsgControllerOf returns obj's controller reference if it identifies a Grove
// PodCliqueScalingGroup, or nil otherwise. The controller object need not exist.
func pcsgControllerOf(obj metav1.Object) *metav1.OwnerReference {
	controller := metav1.GetControllerOf(obj)
	if controller == nil || controller.Kind != apiconstants.KindPodCliqueScalingGroup {
		return nil
	}

	groupVersion, err := schema.ParseGroupVersion(controller.APIVersion)
	if err != nil || groupVersion.Group != grovecorev1beta1.SchemeGroupVersion.Group {
		return nil
	}
	return controller
}

// pcsReplicaIndexForPCSGResourceClaim resolves the PCS replica index of a PCSG-owned claim.
//
//   - A present PCS replica-index label is parsed directly.
//   - An absent label requires a matching PCSG label and controllerName, from which
//     the index is extracted using the canonical PCSG naming format.
//
// Invalid metadata returns an error. The parent PCSG need not exist.
func pcsReplicaIndexForPCSGResourceClaim(pcsName string, claim *resourcev1.ResourceClaim, controllerName string) (int, error) {
	if _, exists := claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex]; exists {
		return k8sutils.GetPodCliqueSetReplicaIndex(claim.ObjectMeta)
	}

	// Legacy claims may lack the PCS replica-index label. Their PCSG label and
	// controller reference must agree before recovering the index from the PCSG
	// name. This does not require the parent PCSG to still exist.
	pcsgName := claim.Labels[apicommon.LabelPodCliqueScalingGroup]
	if pcsgName == "" || pcsgName != controllerName {
		return 0, fmt.Errorf("PCSG label %q does not identify controller %q", pcsgName, controllerName)
	}

	nameSuffix, hasPCSPrefix := strings.CutPrefix(pcsgName, pcsName+"-")
	if !hasPCSPrefix {
		return 0, fmt.Errorf("PCSG name %q does not have expected PCS name prefix %q", pcsgName, pcsName+"-")
	}

	pcsReplicaIndexText, scalingGroupName, hasSeparator := strings.Cut(nameSuffix, "-")
	if !hasSeparator || scalingGroupName == "" {
		return 0, fmt.Errorf("PCSG name %q does not contain a PCS replica index and scaling-group name", pcsgName)
	}

	pcsReplicaIndex, err := strconv.Atoi(pcsReplicaIndexText)
	if err != nil {
		return 0, fmt.Errorf("invalid PCS replica index in PCSG name %q: %w", pcsgName, err)
	}
	if strconv.Itoa(pcsReplicaIndex) != pcsReplicaIndexText {
		return 0, fmt.Errorf("PCSG name %q has non-canonical PCS replica index %q", pcsgName, pcsReplicaIndexText)
	}
	if problems := k8svalidation.IsDNS1123Subdomain(scalingGroupName); len(problems) != 0 {
		return 0, fmt.Errorf("invalid scaling-group name %q in PCSG name %q: %s", scalingGroupName, pcsgName, strings.Join(problems, ", "))
	}

	return pcsReplicaIndex, nil
}

// Sync synchronizes all resources that the PodClique Operator manages.
// Sync ensures that the desired PodCliques exist for the PodCliqueScalingGroup with proper scaling and dependencies
func (r _resource) Sync(ctx context.Context, logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup, _ *component.EmptyState) (component.NoResult, error) {
	syncCtx, err := r.prepareSyncContext(ctx, logger, pcsg)
	if err != nil {
		return component.NoResult{}, err
	}
	logger.V(1).Info("Starting PodCliqueScalingGroup Sync", "pcsgObjectKey", client.ObjectKeyFromObject(syncCtx.pcsg))
	if err = r.runSyncFlow(ctx, logger, syncCtx); err != nil {
		return component.NoResult{}, err
	}
	return component.NoResult{}, nil
}

// Delete deletes all resources that the PodClique Operator manages.
// Delete removes all PodCliques managed by the specified PodCliqueScalingGroup
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsgObjectMeta metav1.ObjectMeta) error {
	logger.Info("Triggering deletion of PodCliques managed by PodCliqueScalingGroup")
	existingPCLQNames, err := r.GetExistingResourceNames(ctx, logger, pcsgObjectMeta)
	if err != nil {
		return groveerr.WrapError(err,
			errCodeListPodClique,
			component.OperationDelete,
			fmt.Sprintf("Unable to fetch existing PodClique names for PodCliqueScalingGroup: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsgObjectMeta)),
		)
	}
	deleteTasks := make([]utils.Task, 0, len(existingPCLQNames))
	for _, pclqName := range existingPCLQNames {
		pclqObjectKey := client.ObjectKey{Name: pclqName, Namespace: pcsgObjectMeta.Namespace}
		task := utils.Task{
			Name: "DeletePodClique-" + pclqName,
			Fn: func(ctx context.Context) error {
				if err := client.IgnoreNotFound(r.client.Delete(ctx, emptyPodClique(pclqObjectKey))); err != nil {
					return groveerr.WrapError(err,
						errCodeDeletePodClique,
						component.OperationDelete,
						fmt.Sprintf("Failed to delete PodClique: %v for PodCliqueScalingGroup: %v", pclqObjectKey, k8sutils.GetObjectKeyFromObjectMeta(pcsgObjectMeta)),
					)
				}
				return nil
			},
		}
		deleteTasks = append(deleteTasks, task)
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks); runResult.HasErrors() {
		logger.Error(runResult.GetAggregatedError(), "Error deleting PodCliques", "run summary", runResult.GetSummary())
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeDeletePodClique,
			component.OperationDelete,
			fmt.Sprintf("Error deleting PodCliques for PodCliqueScalingGroup: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsgObjectMeta)),
		)
	}

	logger.Info("Deleted PodCliques belonging to PodCliqueScalingGroup")
	return nil
}

// triggerDeletionOfPodCliques executes concurrent deletion tasks for PodCliques and handles any resulting errors
func (r _resource) triggerDeletionOfPodCliques(ctx context.Context, logger logr.Logger, pcsgObjectKey client.ObjectKey, deletionTasks []utils.Task) error {
	if len(deletionTasks) == 0 {
		return nil
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deletionTasks); runResult.HasErrors() {
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeDeletePodClique,
			component.OperationSync,
			fmt.Sprintf("Error deleting PodCliques for PodCliqueScalingGroup: %v", pcsgObjectKey),
		)
	}
	logger.Info("Deleted PodCliques of PodCliqueScalingGroup", "pcsgObjectKey", pcsgObjectKey)
	return nil
}

// createDeleteTasks creates deletion tasks for PodCliques belonging to specific PCSG replica indices.
// Each task records delete expectations for the disrupted replica's member PodCliques so the rolling
// update budget treats that replica as unavailable immediately, independent of the eventually
// consistent informer cache.
func (r _resource) createDeleteTasks(logger logr.Logger, sc *syncSnapshot, pcsgReplicasToDelete []string, reason string) ([]utils.Task, error) {
	pcs, pcsgName := sc.pcs, sc.pcsg.Name
	membersByReplicaIndex, err := componentutils.GroupPCLQsByPCSGReplicaIndex(sc.existingPCLQs)
	if err != nil {
		return nil, err
	}
	deletionTasks := make([]utils.Task, 0, len(pcsgReplicasToDelete))
	for _, pcsgReplicaIndex := range pcsgReplicasToDelete {
		replicaIndex, convErr := strconv.Atoi(pcsgReplicaIndex)
		if convErr != nil {
			return nil, groveerr.WrapError(convErr, errCodeParsePodCliqueScalingGroupReplicaIndex, component.OperationSync,
				fmt.Sprintf("invalid PodCliqueScalingGroup replica index %q for %v", pcsgReplicaIndex, client.ObjectKeyFromObject(sc.pcsg)))
		}
		members := membersByReplicaIndex[replicaIndex]
		task := utils.Task{
			Name: "DeletePCSGReplicaPodCliques-" + pcsgReplicaIndex,
			Fn: func(ctx context.Context) error {
				if err := r.client.DeleteAllOf(ctx,
					&grovecorev1beta1.PodClique{},
					client.InNamespace(pcs.Namespace),
					client.MatchingLabels(getLabelsToDeletePCSGReplicaIndexPCLQs(pcs.Name, pcsgName, pcsgReplicaIndex))); err != nil {
					r.eventRecorder.Eventf(pcs, corev1.EventTypeWarning, constants.ReasonPodCliqueScalingGroupReplicaDeleteFailed, "Error deleting PodCliqueScalingGroup %s ReplicaIndex %s : %v", pcsgName, pcsgReplicaIndex, err)
					logger.Error(err, "failed to delete PodCliques for PCSG replica index", "pcsgReplicaIndex", pcsgReplicaIndex, "reason", reason)
					return err
				}
				// Treat the disrupted replica as unavailable immediately by recording delete expectations for
				// its member PodCliques. The delete already happened, so a failure here is logged, not fatal;
				// the expectations sync and the cache reconcile it on a later pass.
				if err := pcsgexpectations.RecordPCSGReplicaDeleteExpectations(logger, r.expectationsStore, sc.expectationsStoreKey, members); err != nil {
					utilruntime.HandleErrorWithLogger(logger, err, "could not record replica delete expectations", "pcsg", client.ObjectKeyFromObject(sc.pcsg), "replicaIndex", pcsgReplicaIndex)
				}
				logger.Info("Deleting PodCliqueScalingGroup replica", "pcsgName", pcsgName, "pcsgReplicaIndex", pcsgReplicaIndex)
				r.eventRecorder.Eventf(pcs, corev1.EventTypeNormal, constants.ReasonPodCliqueScalingGroupReplicaDeleteSuccessful, "Deleted PodCliqueScalingGroup %s replicaIndex: %s", pcsgName, pcsgReplicaIndex)
				return nil
			},
		}
		deletionTasks = append(deletionTasks, task)
	}
	return deletionTasks, nil
}

// getLabelsToDeletePCSGReplicaIndexPCLQs creates label selectors for identifying PodCliques to delete for a specific PCSG replica
func getLabelsToDeletePCSGReplicaIndexPCLQs(pcsName, pcsgName, pcsgReplicaIndex string) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelComponentKey:                      apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
			apicommon.LabelPodCliqueScalingGroup:             pcsgName,
			apicommon.LabelPodCliqueScalingGroupReplicaIndex: pcsgReplicaIndex,
		},
	)
}

// getPCSGTemplateNumPods calculates the total number of pods across all PodCliques in the PodCliqueScalingGroup template
func (r _resource) getPCSGTemplateNumPods(pcsTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec, pcsg *grovecorev1beta1.PodCliqueScalingGroup) int {
	var pcsgTemplateNumPods int
	pcMap := make(map[string]*grovecorev1beta1.PodCliqueTemplateSpec, len(pcsTemplate.Cliques))
	for _, pclqTemplateSpec := range pcsTemplate.Cliques {
		pcMap[pclqTemplateSpec.Name] = pclqTemplateSpec
	}
	for _, pclqTemplateName := range pcsg.Spec.CliqueNames {
		pclqTemplateSpec, ok := pcMap[pclqTemplateName]
		if !ok {
			continue
		}
		pcsgTemplateNumPods += int(pclqTemplateSpec.Spec.Replicas)
	}
	return pcsgTemplateNumPods
}

// doCreate creates or updates a PodClique resource with proper configuration from PCS and PCSG templates
func (r _resource) doCreate(ctx context.Context, logger logr.Logger, ss *syncSnapshot, pcsgReplicaIndex int, pclqObjectKey client.ObjectKey) error {
	logger.V(1).Info("Running CreateOrUpdate PodClique", "pclqObjectKey", pclqObjectKey)
	pclq := emptyPodClique(pclqObjectKey)
	pcsgObjKey := client.ObjectKeyFromObject(pclq)
	if err := r.buildResource(logger, ss, pcsgReplicaIndex, pclq, false); err != nil {
		return err
	}
	if err := r.client.Create(ctx, pclq); err != nil {
		if apierrors.IsAlreadyExists(err) {
			logger.V(1).Info("PodClique creation failed as it already exists", "pclq", pclqObjectKey)
			return nil
		}
		r.eventRecorder.Eventf(ss.pcsg, corev1.EventTypeWarning, constants.ReasonPodCliqueCreateFailed, "PodClique %v creation failed: %v", pclqObjectKey, err)
		return groveerr.WrapError(err,
			errCodeCreatePodClique,
			component.OperationSync,
			fmt.Sprintf("Error creating PodClique: %v for PodCliqueScalingGroup: %v", pclqObjectKey, pcsgObjKey),
		)
	}
	r.eventRecorder.Eventf(ss.pcsg, corev1.EventTypeNormal, constants.ReasonPodCliqueCreateSuccessful, "PodClique %v created successfully", pclqObjectKey)
	logger.Info("Successfully created PodClique", "pclqObjectKey", pclqObjectKey)
	return nil
}

// doCreateOrUpdate creates or updates a PodClique resource using CreateOrPatch.
// This preserves the existing replicas value to avoid overwriting HPA-managed scaling.
func (r _resource) doCreateOrUpdate(ctx context.Context, logger logr.Logger, ss *syncSnapshot, pcsgReplicaIndex int, pclqObjectKey client.ObjectKey, pclqExists bool) error {
	logger.V(1).Info("Running CreateOrUpdate PodClique", "pclqObjectKey", pclqObjectKey)
	pclq := emptyPodClique(pclqObjectKey)
	pcsgObjKey := client.ObjectKeyFromObject(ss.pcsg)

	opResult, err := k8sutils.CreateOrPatchSpec(ctx, r.client, pclq, func() error {
		return r.buildResource(logger, ss, pcsgReplicaIndex, pclq, pclqExists)
	})
	if errors.Is(err, componentutils.ErrPreservedRevisionNotFound) {
		// Retrying does not bring a deleted revision back. The PodClique keeps running its revision, and is built
		// from spec.template once an update moves its PodCliqueSet replica to UpdateRevision.
		pcsRevision := componentutils.PreservedPodCliqueRevision(pclq)
		logger.Info("Left PodClique unchanged, since the ControllerRevision it was built from no longer exists",
			"pclqObjectKey", pclqObjectKey, "revision", pcsRevision)
		r.eventRecorder.Eventf(ss.pcsg, corev1.EventTypeWarning, constants.ReasonPodCliqueRevisionNotFound,
			"PodClique %v was left unchanged, since the ControllerRevision %s it was built from no longer exists", pclqObjectKey, pcsRevision)
		return nil
	}
	if err != nil {
		r.eventRecorder.Eventf(ss.pcsg, corev1.EventTypeWarning, constants.ReasonPodCliqueCreateOrUpdateFailed, "PodClique %v creation or update failed: %v", pclqObjectKey, err)
		return groveerr.WrapError(err,
			errCodeCreateOrUpdatePodCliques,
			component.OperationSync,
			fmt.Sprintf("Error creating or updating PodClique: %v for PodCliqueScalingGroup: %v", pclqObjectKey, pcsgObjKey),
		)
	}

	r.eventRecorder.Eventf(ss.pcsg, corev1.EventTypeNormal, constants.ReasonPodCliqueCreateOrUpdateSuccessful, "PodClique %v created or updated successfully", pclqObjectKey)
	logger.V(1).Info("Triggered create or update of PodClique for PodCliqueScalingGroup", "pcsgObjKey", pcsgObjKey, "pclqObjectKey", pclqObjectKey, "result", opResult)
	return nil
}

// buildResource constructs a PodClique resource from templates, setting up metadata, labels, dependencies and environment variables.
// When pclqExists is true, the current replicas value is preserved to avoid overwriting HPA-managed scaling.
func (r _resource) buildResource(logger logr.Logger, ss *syncSnapshot, pcsgReplicaIndex int, pclq *grovecorev1beta1.PodClique, pclqExists bool) error {
	pcs, pcsg, pcsReplicaIndex := ss.pcs, ss.pcsg, ss.pcsReplicaIndex
	pclqObjectKey, pcsObjectKey := client.ObjectKeyFromObject(pclq), client.ObjectKeyFromObject(pcs)
	if pclq.UID != "" && !metav1.IsControlledBy(pclq, pcsg) {
		return groveerr.New(
			errCodePodCliqueOwnerMismatch,
			component.OperationSync,
			fmt.Sprintf(
				"existing PodClique %v is not controlled by PodCliqueScalingGroup %v with UID %q",
				pclqObjectKey, client.ObjectKeyFromObject(pcsg), pcsg.UID,
			),
		)
	}
	preserveRevision := pclqExists && componentutils.ShouldPreservePCSReplicaRevision(pcs, pcsReplicaIndex)
	target, err := ss.targetRevisionForMember(pclq, preserveRevision)
	if err != nil {
		return err
	}
	// Match the full name, since a clique name can be a suffix of another, for example "a" of "za".
	pcsgReplica := apicommon.ResourceNameReplica{Name: pcsg.Name, Replica: pcsgReplicaIndex}
	pclqTemplateSpec, ok := lo.Find(target.pcsTemplate.Cliques, func(pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec) bool {
		return pclq.Name == apicommon.GeneratePodCliqueName(pcsgReplica, pclqTemplateSpec.Name)
	})
	if !ok {
		logger.Info("Error building PodClique resource, PodClique template spec not found in PodCliqueSet", "podCliqueObjectKey", pclqObjectKey, "podCliqueSetObjectKey", pcsObjectKey)
		return groveerr.New(errCodeBuildPodClique,
			component.OperationSync,
			fmt.Sprintf("Error building PodClique resource, PodCliqueTemplateSpec for PodClique: %v not found in PodCliqueSet: %v", pclqObjectKey, pcsObjectKey),
		)
	}
	// Set PodClique.ObjectMeta
	// ------------------------------------
	if err := controllerutil.SetControllerReference(pcsg, pclq, r.scheme); err != nil {
		return groveerr.WrapError(err,
			errCodeSetPodCliqueOwnerReference,
			component.OperationSync,
			fmt.Sprintf("Error setting controller reference for PodClique: %v", client.ObjectKeyFromObject(pclq)),
		)
	}
	// Add finalizer at creation so PCLQ controller does not need a separate PATCH on first reconcile.
	controllerutil.AddFinalizer(pclq, apiconstants.FinalizerPodClique)

	rnr := apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}
	podGangName, err := resolvePodGangName(ss.pgm, rnr, pcsg, int32(pcsgReplicaIndex))
	if err != nil {
		return groveerr.WrapError(err,
			errCodeBuildPodClique,
			component.OperationSync,
			fmt.Sprintf("failed to resolve PodGang name for PodClique: %v", pclqObjectKey),
		)
	}

	podTemplateHash := target.podTemplateHash(pclqTemplateSpec)
	pcsRevision := target.name
	resourceGenerationHash := pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash]
	if preserveRevision {
		// Migrate an existing resource using only its previously reconciled generation.
		if resourceGenerationHash == "" && pclq.Status.CurrentPodCliqueSetGenerationHash != nil {
			resourceGenerationHash = *pclq.Status.CurrentPodCliqueSetGenerationHash
		}
		// A preserved member keeps the Pods it runs and its running revision.
		if existingPodTemplateHash := pclq.Labels[apicommon.LabelPodTemplateHash]; existingPodTemplateHash != "" {
			podTemplateHash = existingPodTemplateHash
		}
		pcsRevision = componentutils.PreservedPodCliqueRevision(pclq)
	} else {
		resourceGenerationHash = target.generationHash
	}
	pclq.Labels = getLabels(pcs, pcsReplicaIndex, pcsg, pcsgReplicaIndex, pclqObjectKey, pclqTemplateSpec, podGangName, podTemplateHash)
	if pcsRevision != "" {
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = pcsRevision
	}
	componentutils.SetMaterializedPCSGenerationHash(&pclq.ObjectMeta, resourceGenerationHash)
	pclq.Annotations = maps.Clone(pclqTemplateSpec.Annotations)
	if pclq.Annotations == nil {
		pclq.Annotations = make(map[string]string)
	}
	pcsgPodIndexOffset, err := getPCSGPodIndexOffset(ss, pcsgReplicaIndex, pclqTemplateSpec.Name)
	if err != nil {
		return groveerr.WrapError(err,
			errCodeBuildPodClique,
			component.OperationSync,
			fmt.Sprintf("Error computing PodCliqueScalingGroup pod index offset for PodClique: %v", pclqObjectKey),
		)
	}
	pclq.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset] = strconv.Itoa(pcsgPodIndexOffset)
	// PodGang owns topology selection; do not propagate a template topology annotation to PodClique pods.
	delete(pclq.Annotations, apiconstants.AnnotationTopologyName)
	// Frozen members retain their running spec, including injected environment and resource claims.
	if preserveRevision {
		return nil
	}
	// set PodCliqueSpec
	// ------------------------------------
	if pclqExists {
		// If an HPA is mutating the number of replicas, then it should not be overwritten by the template spec replicas.
		currentPCLQReplicas := pclq.Spec.Replicas
		pclq.Spec = *pclqTemplateSpec.Spec.DeepCopy()
		pclq.Spec.Replicas = currentPCLQReplicas
	} else {
		pclq.Spec = *pclqTemplateSpec.Spec.DeepCopy()
	}
	pcsgTemplateNumPods := r.getPCSGTemplateNumPods(target.pcsTemplate, pcsg)
	r.addEnvironmentVariablesToPodContainerSpecs(pclq, pcsgTemplateNumPods)

	// Inject MNNVL resourceClaims: resolve group hierarchically (PCLQ → PCSG).
	// PCS-level annotations are already propagated onto the PCSG by the PCS
	// controller via propagateMNNVLAnnotations, so a two-layer check suffices.
	groupName, mnnvlEnabled := mnnvl.ResolveGroupNameHierarchically(pclqTemplateSpec.Annotations, pcsg.Annotations)
	if mnnvlEnabled {
		mnnvl.InjectMNNVLIntoPodSpec(logger, &pclq.Spec.PodSpec, apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, groupName)
	}

	return nil
}

// resolvePodGangName returns the PodGang name for a PodCliqueScalingGroup replica by reading its entry
// from the PodGangMap. The entry's role determines whether the replica belongs to an anchor or a
// non-anchor PodGang.
func resolvePodGangName(pgm *grovecorev1beta1.PodGangMap, rnr apicommon.ResourceNameReplica, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pcsgReplicaIndex int32) (string, error) {
	pcsgConfigName, err := apicommon.ExtractScalingGroupNameFromPCSGFQN(pcsg.Name, rnr)
	if err != nil {
		return "", err
	}
	return componentutils.PodGangNameForPCSGReplica(pgm, rnr, pcsgConfigName, pcsgReplicaIndex)
}

// addEnvironmentVariablesToPodContainerSpecs injects PCSG-specific environment variables into all containers in the PodClique
func (r _resource) addEnvironmentVariablesToPodContainerSpecs(pclq *grovecorev1beta1.PodClique, pcsgTemplateNumPods int) {
	pcsgEnvVars := []corev1.EnvVar{
		{
			Name: apiconstants.EnvVarPodCliqueScalingGroupName,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliqueScalingGroup),
				},
			},
		},
		{
			Name:  apiconstants.EnvVarPodCliqueScalingGroupTemplateNumPods,
			Value: strconv.Itoa(pcsgTemplateNumPods),
		},
		{
			Name: apiconstants.EnvVarPodCliqueScalingGroupIndex,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliqueScalingGroupReplicaIndex),
				},
			},
		},
	}
	pclqObjPodSpec := &pclq.Spec.PodSpec
	componentutils.PrependEnvVarsToContainers(pclqObjPodSpec.Containers, pcsgEnvVars)
	componentutils.PrependEnvVarsToContainers(pclqObjPodSpec.InitContainers, pcsgEnvVars)
}

// getPCSReplicaFromPCSG extracts the PodCliqueSet replica index from PodCliqueScalingGroup labels
func getPCSReplicaFromPCSG(pcsg *grovecorev1beta1.PodCliqueScalingGroup) (int, error) {
	pcsReplicaIndex, ok := pcsg.GetLabels()[apicommon.LabelPodCliqueSetReplicaIndex]
	if !ok {
		return 0, groveerr.New(errCodeMissingPCSReplicaIndex, component.OperationSync, fmt.Sprintf("failed to get the PodCliqueSet replica ind value from the labels for PodCliqueScalingGroup %s", client.ObjectKeyFromObject(pcsg)))
	}
	pcsReplica, err := strconv.Atoi(pcsReplicaIndex)
	if err != nil {
		return 0, groveerr.WrapError(err,
			errCodePCSReplicaIndexIntConversion,
			component.OperationSync,
			"failed to convert replica index value from string to integer",
		)
	}
	return pcsReplica, nil
}

// getPodCliqueSelectorLabels creates label selector map for identifying PodCliques belonging to a PodCliqueScalingGroup
func getPodCliqueSelectorLabels(pcsgObjectMeta metav1.ObjectMeta) map[string]string {
	pcsName := componentutils.GetPodCliqueSetName(pcsgObjectMeta)
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
			apicommon.LabelPodCliqueScalingGroup: pcsgObjectMeta.Name,
		},
	)
}

// getLabels constructs the complete set of labels for a PodClique including Grove-specific, component, and template labels
func getLabels(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pcsgReplicaIndex int, pclqObjectKey client.ObjectKey, pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec, podGangName, podTemplateHash string) map[string]string {
	pclqComponentLabels := map[string]string{
		apicommon.LabelAppNameKey:                        pclqObjectKey.Name,
		apicommon.LabelComponentKey:                      apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
		apicommon.LabelPodCliqueScalingGroup:             pcsg.Name,
		apicommon.LabelPodGang:                           podGangName,
		apicommon.LabelPodCliqueSetReplicaIndex:          strconv.Itoa(pcsReplicaIndex),
		apicommon.LabelPodCliqueScalingGroupReplicaIndex: strconv.Itoa(pcsgReplicaIndex),
		apicommon.LabelPodTemplateHash:                   podTemplateHash,
	}

	return lo.Assign(
		pclqTemplateSpec.Labels,
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
		pclqComponentLabels,
	)
}

// emptyPodClique creates a new empty PodClique resource with basic metadata
func emptyPodClique(objKey client.ObjectKey) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objKey.Name,
			Namespace: objKey.Namespace,
		},
	}
}
