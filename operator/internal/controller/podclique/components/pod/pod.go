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

package pod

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
	"github.com/ai-dynamo/grove/operator/internal/controller/podclique/expectations"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// constants for error codes
const (
	errCodeGetPod                              grovecorev1beta1.ErrorCode = "ERR_GET_POD"
	errCodeDeletePod                           grovecorev1beta1.ErrorCode = "ERR_DELETE_POD"
	errCodeGetAvailablePodHostNameIndices      grovecorev1beta1.ErrorCode = "ERR_GET_AVAILABLE_POD_HOSTNAME_INDICES"
	errCodeGetPodGang                          grovecorev1beta1.ErrorCode = "ERR_GET_PODGANG"
	errCodeGetPodGangMap                       grovecorev1beta1.ErrorCode = "ERR_GET_PODGANGMAP"
	errCodePodGangMapNotFound                  grovecorev1beta1.ErrorCode = "ERR_PODGANGMAP_NOT_FOUND"
	errCodeGetPodCliqueSet                     grovecorev1beta1.ErrorCode = "ERR_GET_PODCLIQUESET"
	errCodeListPod                             grovecorev1beta1.ErrorCode = "ERR_LIST_POD"
	errCodeRemovePodSchedulingGate             grovecorev1beta1.ErrorCode = "ERR_REMOVE_POD_SCHEDULING_GATE"
	errCodeRemovePodFinalizers                 grovecorev1beta1.ErrorCode = "ERR_REMOVE_POD_FINALIZERS"
	errCodeCreatePod                           grovecorev1beta1.ErrorCode = "ERR_CREATE_POD"
	errCodeMissingPodGangLabelOnPCLQ           grovecorev1beta1.ErrorCode = "ERR_MISSING_PODGANG_LABEL_ON_PODCLIQUE"
	errCodeInitContainerImageEnvVarMissing     grovecorev1beta1.ErrorCode = "ERR_INITCONTAINER_ENVIRONMENT_VARIABLE_MISSING"
	errCodeCreatePodCliqueExpectationsStoreKey grovecorev1beta1.ErrorCode = "ERR_CREATE_PODCLIQUE_EXPECTATIONS_STORE_KEY"
	errCodeDeletePodCliqueExpectations         grovecorev1beta1.ErrorCode = "ERR_DELETE_PODCLIQUE_EXPECTATIONS_STORE_KEY"
	errCodeGetPodCliqueSetReplicaIndex         grovecorev1beta1.ErrorCode = "ERR_GET_PODCLIQUESET_REPLICA_INDEX"
	errCodeSetControllerReference              grovecorev1beta1.ErrorCode = "ERR_SET_CONTROLLER_REFERENCE"
	errCodeBuildPodResource                    grovecorev1beta1.ErrorCode = "ERR_BUILD_POD_RESOURCE"
	errCodeMissingPodCliqueTemplate            grovecorev1beta1.ErrorCode = "ERR_MISSING_PODCLIQUE_TEMPLATE"
	errCodeGetPodCliqueTemplate                grovecorev1beta1.ErrorCode = "ERR_GET_PODCLIQUE_TEMPLATE"
	errCodeGetPCSGPodIndex                     grovecorev1beta1.ErrorCode = "ERR_GET_PCSG_POD_INDEX"
	errCodeUpdatePCSGPodIndexLabel             grovecorev1beta1.ErrorCode = "ERR_UPDATE_PCSG_POD_INDEX_LABEL"
	errCodeUpdatePodCliqueStatus               grovecorev1beta1.ErrorCode = "ERR_UPDATE_PODCLIQUE_STATUS"
	errCodeLabelPod                            grovecorev1beta1.ErrorCode = "ERR_LABEL_POD"
	errCodeRegisterExpectationsIndexers        grovecorev1beta1.ErrorCode = "ERR_REGISTER_EXPECTATIONS_INDEXERS"
	errCodeResolveStartupDependencies          grovecorev1beta1.ErrorCode = "ERR_RESOLVE_STARTUP_DEPS"
)

const (
	podGangSchedulingGate = "grove.io/podgang-pending-creation"
)

var (
	_ component.Operator[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                                     = (*_resource)(nil)
)

type _resource struct {
	client            client.Client
	scheme            *runtime.Scheme
	eventRecorder     record.EventRecorder
	expectationsStore *expect.ExpectationsStore
	schedRegistry     scheduler.Registry
}

// New creates a new Pod operator for managing Pod resources within PodCliques
func New(client client.Client,
	scheme *runtime.Scheme,
	eventRecorder record.EventRecorder,
	expectationsStore *expect.ExpectationsStore,
	schedRegistry scheduler.Registry) (component.Operator[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult], error) {
	// The pod component groups its create and delete expectations by owning PodClique so it can clear
	// them per PodClique in one call regardless of how many PodGangs a PodClique's pods span.
	if err := expectationsStore.AddIndexers(expectations.PodCliqueExpectationsIndexers()); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeRegisterExpectationsIndexers,
			component.OperationSync,
			"failed to register PodClique expectations indexers on the expectations store",
		)
	}
	return &_resource{
		client:            client,
		scheme:            scheme,
		eventRecorder:     eventRecorder,
		expectationsStore: expectationsStore,
		schedRegistry:     schedRegistry,
	}, nil
}

// GetExistingResourceNames returns the names of all the existing pods for the given PodClique.
// NOTE: Since we do not currently support Jobs, therefore we do not have to filter the pods that are reached their final state.
// Pods created for Jobs can reach corev1.PodSucceeded state or corev1.PodFailed state but these are not relevant for us at the moment.
// In future when these states become relevant then we have to list the pods and filter on their status.Phase.
func (r _resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pclqObjMeta metav1.ObjectMeta) ([]string, error) {
	podList := &corev1.PodList{}
	if err := r.client.List(ctx,
		podList,
		client.InNamespace(pclqObjMeta.Namespace),
		client.MatchingLabels(getSelectorLabelsForPods(pclqObjMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeGetPod,
			component.OperationGetExistingResourceNames,
			"failed to list pods",
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pclqObjMeta, podList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns requested PCS replica indices with
// remaining Grove PCLQ-controlled Pods, including terminating Pods.
// It uses a cached list and does not require the parent PodCliques to exist.
// Association uses the PCS name and replica-index label, conservatively counting
// Pods whose PCS incarnation cannot be established.
func (r _resource) ReplicaIndicesWithRemainingResources(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	podList := &corev1.PodList{}
	if err := r.client.List(ctx, podList,
		client.InNamespace(pcs.Namespace),
		client.MatchingLabels(apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)),
	); err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListPod,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list Pods for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(
		pcsReplicaIndices,
		podList.Items,
		getPCSReplicaIndexForPCLQControlledPod,
	)
}

// getPCSReplicaIndexForPCLQControlledPod resolves the PCS replica index only for
// Pods controlled by a Grove PodClique. Namespace and PCS-label filtering happen
// during listing. With a nil error, inScope is true for such Pods and false for
// other Pods; it does not indicate whether the PCS replica index was requested.
// Missing or malformed PCS replica-index labels on in-scope Pods return an error.
func getPCSReplicaIndexForPCLQControlledPod(pod *corev1.Pod) (pcsReplicaIndex int, inScope bool, err error) {
	controller := metav1.GetControllerOf(pod)
	if controller == nil || controller.Kind != apiconstants.KindPodClique {
		return 0, false, nil
	}

	groupVersion, err := schema.ParseGroupVersion(controller.APIVersion)
	if err != nil || groupVersion.Group != grovecorev1beta1.SchemeGroupVersion.Group {
		return 0, false, nil //nolint:nilerr // Malformed controller API versions put the Pod outside this observer's scope.
	}

	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(pod.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err,
			errCodeGetPodCliqueSetReplicaIndex,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from Pod %v", client.ObjectKeyFromObject(pod)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// Sync ensures that the desired number of Pods exist for the PodClique with the correct configuration
func (r _resource) Sync(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique, _ *component.EmptyState) (component.NoResult, error) {
	sc, err := r.prepareSyncFlow(ctx, logger, pclq)
	if err != nil {
		return component.NoResult{}, err
	}
	if err = r.syncPCSGPodIndexLabels(ctx, sc); err != nil {
		return component.NoResult{}, err
	}
	result := r.runSyncFlow(ctx, logger, sc)
	if result.hasErrors() {
		return component.NoResult{}, result.getAggregatedError()
	}
	if result.hasPendingScheduleGatedPods() {
		return component.NoResult{}, groveerr.NewRequeueAfter(
			component.OperationSync,
			"some pods are still schedule gated. requeuing request to retry removal of scheduling gates",
			constants.ComponentSyncRetryInterval,
		)
	}
	return component.NoResult{}, nil
}

// buildResource constructs a Pod resource from PodClique specifications, setting up metadata, labels, scheduling gates, and dependencies
func (r _resource) buildResource(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique, podGangName string, pod *corev1.Pod, podIndex int, pgm *grovecorev1beta1.PodGangMap) error {
	// Extract PCS replica index from PodClique FQN
	pcsName := componentutils.GetPodCliqueSetName(pclq.ObjectMeta)
	pcsReplicaIndex, err := componentutils.GetPodCliqueSetReplicaIndexFromPodCliqueFQN(pcsName, pclq.Name)
	if err != nil {
		return groveerr.WrapError(err,
			errCodeGetPodCliqueSetReplicaIndex,
			component.OperationSync,
			fmt.Sprintf("error extracting PCS replica index for PodClique %v", client.ObjectKeyFromObject(pclq)),
		)
	}

	pcsgPodIndex, err := getPCSGPodIndex(pclq, podIndex)
	if err != nil {
		return groveerr.WrapError(err,
			errCodeGetPCSGPodIndex,
			component.OperationSync,
			fmt.Sprintf("error computing PodCliqueScalingGroup pod index for PodClique %v", client.ObjectKeyFromObject(pclq)),
		)
	}

	labels := getLabels(pclq.ObjectMeta, pcsName, podGangName, pcsReplicaIndex, podIndex, pcsgPodIndex)
	annotations := maps.Clone(pclq.Annotations)
	delete(annotations, apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset)
	pod.ObjectMeta = metav1.ObjectMeta{
		GenerateName: fmt.Sprintf("%s-", pclq.Name),
		Namespace:    pclq.Namespace,
		Labels:       labels,
		Annotations:  annotations,
	}
	if err = controllerutil.SetControllerReference(pclq, pod, r.scheme); err != nil {
		return groveerr.WrapError(err,
			errCodeSetControllerReference,
			component.OperationSync,
			fmt.Sprintf("error setting controller reference of PodClique: %v on Pod", client.ObjectKeyFromObject(pclq)),
		)
	}
	pod.Spec = *pclq.Spec.PodSpec.DeepCopy()
	if !hasPodGangSchedulingGate(pod) {
		pod.Spec.SchedulingGates = append(pod.Spec.SchedulingGates, corev1.PodSchedulingGate{Name: podGangSchedulingGate})
	}

	// Resolve scheduler: from template or default backend; then prepare pod (schedulerName, annotations, etc.)
	schedulerName := pclq.Spec.PodSpec.SchedulerName
	backend := r.schedRegistry.GetOrDefault(schedulerName)
	if backend == nil {
		// Ideally this should never happen.
		return groveerr.WrapError(
			fmt.Errorf("scheduler backend not found or not initialized: %q", schedulerName),
			errCodeBuildPodResource,
			component.OperationSync,
			"failed to prepare pod spec with scheduler backend",
		)
	}
	if err = backend.PreparePod(pod); err != nil {
		return groveerr.WrapError(
			err,
			errCodeBuildPodResource,
			component.OperationSync,
			"failed to prepare pod spec with scheduler backend",
		)
	}

	// Add GROVE specific Pod environment variables
	addEnvironmentVariables(pod, pclq, pcsName, pcsReplicaIndex)
	// Configure hostname and subdomain for service discovery
	configurePodHostname(pcsName, pcsReplicaIndex, pclq.Name, pod, podIndex)
	// Inject all ResourceClaim refs (PCS, PCSG, PCLQ) at every scope into the pod
	if err = injectAllResourceClaimRefs(pcs, pclq, &pod.Spec, pcsReplicaIndex, podIndex); err != nil {
		return err
	}
	// Enforce startup ordering only when this pod has startup dependencies in its own PodGang to wait on. The
	// dependencies come from the PodCliqueSet startup configuration resolved against the pod's own PodGang,
	// not from pclq.Spec.StartsAfter (which is user desired state and empty under InOrder).
	initContainerArgs, err := generateArgsForInitContainer(pcs, pclq, pod, pgm)
	if err != nil {
		return err
	}
	if len(initContainerArgs) == 0 {
		return nil
	}
	return configurePodInitContainer(pcsName, pod, initContainerArgs)
}

// getPCSGPodIndex returns the pod's zero-based index within its PodCliqueScalingGroup replica.
// Standalone PodCliques return nil because they have no group-wide index.
func getPCSGPodIndex(pclq *grovecorev1beta1.PodClique, podIndex int) (*int, error) {
	if pclq.Labels[apicommon.LabelPodCliqueScalingGroup] == "" {
		return nil, nil
	}

	offsetValue, ok := pclq.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset]
	if !ok {
		return nil, fmt.Errorf("PodClique is missing required annotation %q", apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset)
	}
	offset, err := strconv.Atoi(offsetValue)
	if err != nil || offset < 0 {
		return nil, fmt.Errorf("PodClique has invalid %s value %q", apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset, offsetValue)
	}
	index := offset + podIndex
	return &index, nil
}

// injectAllResourceClaimRefs is the single consolidated injection point for all
// ResourceClaim references into a Pod's spec. It injects refs from every level
// of the hierarchy: PCS, PCSG (if applicable), and PCLQ.
func injectAllResourceClaimRefs(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique, podSpec *corev1.PodSpec, pcsReplicaIndex, podIndex int) error {
	cliqueName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
	if err != nil {
		return fmt.Errorf("failed to get PodClique name: %w", err)
	}
	pclqTemplateSpec := componentutils.FindPodCliqueTemplateSpecByName(&pcs.Spec.Template, cliqueName)
	if pclqTemplateSpec == nil {
		return fmt.Errorf("PodClique template %q not found in PCS spec", cliqueName)
	}

	matchNames := []string{pclqTemplateSpec.Name}

	pcsgName := pclq.Labels[apicommon.LabelPodCliqueScalingGroup]
	var pcsgConfig *grovecorev1beta1.PodCliqueScalingGroupConfig
	var pcsgReplicaIndex int
	if pcsgName != "" {
		pcsgConfig = resourceclaim.FindPCSGConfigByName(pcs, pcsgName, pcsReplicaIndex)
		if pcsgConfig == nil {
			return fmt.Errorf("PCSG label %q present on PodClique %q but no matching PodCliqueScalingGroupConfig found in PCS %q",
				pcsgName, pclq.Name, pcs.Name)
		}
		matchNames = append(matchNames, pcsgConfig.Name)
		idxStr, exists := pclq.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex]
		if !exists {
			return fmt.Errorf("missing PCSG replica index label %q for PodCliqueScalingGroup %q", apicommon.LabelPodCliqueScalingGroupReplicaIndex, pcsgName)
		}
		pcsgReplicaIndex, err = strconv.Atoi(idxStr)
		if err != nil {
			return fmt.Errorf("invalid PCSG replica index label %q: %w", idxStr, err)
		}
	}

	injectPCSResourceClaimRefs(podSpec, pcs, pcsReplicaIndex, matchNames)
	injectPCSGResourceClaimRefs(podSpec, pcsgConfig, pcsgName, pcsgReplicaIndex, pclqTemplateSpec.Name)
	injectPCLQResourceClaimRefs(podSpec, pclq.Name, pclqTemplateSpec.ResourceSharing, podIndex)
	return nil
}

func injectPCSResourceClaimRefs(podSpec *corev1.PodSpec, pcs *grovecorev1beta1.PodCliqueSet, replicaIndex int, matchNames []string) {
	if len(pcs.Spec.Template.ResourceSharing) == 0 {
		return
	}
	resourceSharers := resourceclaim.ResourceSharersFromPCS(pcs.Spec.Template.ResourceSharing)
	resourceclaim.InjectResourceClaimRefs(podSpec, pcs.Name, resourceSharers, nil, matchNames...)
	resourceclaim.InjectResourceClaimRefs(podSpec, pcs.Name, resourceSharers, &replicaIndex, matchNames...)
}

func injectPCSGResourceClaimRefs(podSpec *corev1.PodSpec, pcsgConfig *grovecorev1beta1.PodCliqueScalingGroupConfig, pcsgName string, replicaIndex int, cliqueName string) {
	if pcsgConfig == nil || len(pcsgConfig.ResourceSharing) == 0 {
		return
	}
	resourceSharers := resourceclaim.ResourceSharersFromPCSG(pcsgConfig.ResourceSharing)
	resourceclaim.InjectResourceClaimRefs(podSpec, pcsgName, resourceSharers, nil, cliqueName)
	resourceclaim.InjectResourceClaimRefs(podSpec, pcsgName, resourceSharers, &replicaIndex, cliqueName)
}

func injectPCLQResourceClaimRefs(podSpec *corev1.PodSpec, pclqName string, resourceSharing []grovecorev1beta1.ResourceSharingSpec, podIndex int) {
	if len(resourceSharing) == 0 {
		return
	}
	resourceSharers := resourceclaim.ResourceSharersFromPCLQ(resourceSharing)
	resourceclaim.InjectResourceClaimRefs(podSpec, pclqName, resourceSharers, nil)
	resourceclaim.InjectResourceClaimRefs(podSpec, pclqName, resourceSharers, &podIndex)
}

// Delete removes all Pods associated with the specified PodClique
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pclqObjectMeta metav1.ObjectMeta) error {
	logger.Info("Triggering delete of all pods for the PodClique")
	if err := r.client.DeleteAllOf(ctx,
		&corev1.Pod{},
		client.InNamespace(pclqObjectMeta.Namespace),
		client.MatchingLabels(getSelectorLabelsForPods(pclqObjectMeta))); err != nil {
		return groveerr.WrapError(err,
			errCodeDeletePod,
			component.OperationDelete,
			fmt.Sprintf("failed to delete all pods for PodClique %v", k8sutils.GetObjectKeyFromObjectMeta(pclqObjectMeta)),
		)
	}
	if err := expectations.ClearPodCliqueExpectations(logger, r.expectationsStore, pclqObjectMeta); err != nil {
		return groveerr.WrapError(err,
			errCodeDeletePodCliqueExpectations,
			component.OperationDelete,
			fmt.Sprintf("failed to delete expectations store for PodClique %v", pclqObjectMeta.Name))
	}
	logger.Info("Successfully deleted all pods for the PodClique")
	return nil
}

// getSelectorLabelsForPods creates label selector map for identifying pods belonging to a PodClique.
// NOTE: We must get the PCS name from labels, not from owner reference.
// For PCSG-owned PodCliques, the owner is the PodCliqueScalingGroup (not PodCliqueSet),
// but pods are always labeled with the PCS name via LabelPartOfKey.
// Using GetFirstOwnerName() would return the PCSG name, causing a label mismatch
// that prevents pods from being deleted during PodClique cleanup.
func getSelectorLabelsForPods(pclqObjectMeta metav1.ObjectMeta) map[string]string {
	pcsName := pclqObjectMeta.Labels[apicommon.LabelPartOfKey]
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelPodClique: pclqObjectMeta.Name,
		},
	)
}

// getLabels constructs the complete set of labels for a pod including Grove-specific and template labels
func getLabels(pclqObjectMeta metav1.ObjectMeta, pcsName, podGangName string, pcsReplicaIndex, podIndex int, pcsgPodIndex *int) map[string]string {
	labels := map[string]string{
		apicommon.LabelPodClique:                pclqObjectMeta.Name,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(pcsReplicaIndex),
		apicommon.LabelPodGang:                  podGangName,
		apicommon.LabelPodCliquePodIndex:        strconv.Itoa(podIndex),
	}
	if pcsgPodIndex != nil {
		labels[apicommon.LabelPodCliqueScalingGroupPodIndex] = strconv.Itoa(*pcsgPodIndex)
	}
	podLabels := lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		pclqObjectMeta.Labels,
		labels,
	)
	// The revision label can move without replacing Pods, so a Pod would carry a stale value.
	delete(podLabels, apicommon.LabelPodCliqueSetRevision)
	return podLabels
}

// addEnvironmentVariables adds Grove-specific environment variables to all containers and init-containers.
func addEnvironmentVariables(pod *corev1.Pod, pclq *grovecorev1beta1.PodClique, pcsName string, pcsReplicaIndex int) {
	groveEnvVars := []corev1.EnvVar{
		{
			Name:  apiconstants.EnvVarPodCliqueSetName,
			Value: pcsName,
		},
		{
			Name:  apiconstants.EnvVarPodCliqueSetIndex,
			Value: strconv.Itoa(pcsReplicaIndex),
		},
		{
			Name:  apiconstants.EnvVarPodCliqueName,
			Value: pclq.Name,
		},
		{
			Name: apiconstants.EnvVarHeadlessService,
			Value: apicommon.GenerateHeadlessServiceAddress(
				apicommon.ResourceNameReplica{Name: pcsName, Replica: pcsReplicaIndex},
				pod.Namespace),
		},
		{
			Name: apiconstants.EnvVarPodIndex,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliquePodIndex),
				},
			},
		},
	}
	if pclq.Labels[apicommon.LabelPodCliqueScalingGroup] != "" {
		groveEnvVars = append(groveEnvVars, corev1.EnvVar{
			Name: apiconstants.EnvVarPodCliqueScalingGroupPodIndex,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliqueScalingGroupPodIndex),
				},
			},
		})
	}
	componentutils.PrependEnvVarsToContainers(pod.Spec.Containers, groveEnvVars)
	componentutils.PrependEnvVarsToContainers(pod.Spec.InitContainers, groveEnvVars)
}

// configurePodHostname sets the pod hostname and subdomain for service discovery
func configurePodHostname(pcsName string, pcsReplicaIndex int, pclqName string, pod *corev1.Pod, podIndex int) {
	// Set hostname for service discovery (e.g., "my-pclq-0")
	pod.Spec.Hostname = fmt.Sprintf("%s-%d", pclqName, podIndex)

	// Set subdomain to headless service name (reusing existing logic)
	pod.Spec.Subdomain = apicommon.GenerateHeadlessServiceName(
		apicommon.ResourceNameReplica{Name: pcsName, Replica: pcsReplicaIndex})
}
