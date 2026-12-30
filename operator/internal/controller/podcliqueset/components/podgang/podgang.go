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

package podgang

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/go-logr/logr"
	"github.com/samber/lo"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodeListPodGangs            grovecorev1beta1.ErrorCode = "ERR_LIST_PODGANGS"
	errCodeDeletePodGangs          grovecorev1beta1.ErrorCode = "ERR_DELETE_PODGANGS"
	errCodeDeleteExcessPodGang     grovecorev1beta1.ErrorCode = "ERR_DELETE_EXCESS_PODGANG"
	errCodeListPods                grovecorev1beta1.ErrorCode = "ERR_LIST_PODS_FOR_PODCLIQUESET"
	errCodeListPodCliques          grovecorev1beta1.ErrorCode = "ERR_LIST_PODCLIQUES_FOR_PODCLIQUESET"
	errCodeComputeExistingPodGangs grovecorev1beta1.ErrorCode = "ERR_COMPUTE_EXISTING_PODGANG"
	errCodeSetControllerReference  grovecorev1beta1.ErrorCode = "ERR_SET_CONTROLLER_REFERENCE"
	errCodeCreateOrPatchPodGang    grovecorev1beta1.ErrorCode = "ERR_CREATE_OR_PATCH_PODGANG"
	errCodeResolveTopologyLevels   grovecorev1beta1.ErrorCode = "ERR_RESOLVE_TOPOLOGY_LEVELS"
	errCodeUpdatePodGangStatus     grovecorev1beta1.ErrorCode = "ERR_UPDATE_PODGANG_STATUS"
	errCodeGetPCSReplicaIndex      grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                             = (*_resource)(nil)
)

type _resource struct {
	client        client.Client
	scheme        *runtime.Scheme
	eventRecorder record.EventRecorder
	tasConfig     configv1beta1.TopologyAwareSchedulingConfiguration
	schedRegistry scheduler.Registry
}

// New creates a new instance of PodGang components operator.
func New(client client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder, tasConfig configv1beta1.TopologyAwareSchedulingConfiguration, schedRegistry scheduler.Registry) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:        client,
		scheme:        scheme,
		eventRecorder: eventRecorder,
		tasConfig:     tasConfig,
		schedRegistry: schedRegistry,
	}
}

// GetExistingResourceNames returns the names of existing PodGang resources for the PodCliqueSet.
func (r _resource) GetExistingResourceNames(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	logger.V(1).Info("Looking for existing PodGang resources created per replica of PodCliqueSet")
	podGangList := &groveschedulerv1alpha1.PodGangList{}
	if err := r.client.List(ctx,
		podGangList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(componentutils.GetPodGangSelectorLabels(pcsObjMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodGangs,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodGang for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pcsObjMeta, podGangList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns the requested PCS replica indices
// that still have PodGangs controlled by the PCS. Terminating and legacy PodGangs
// count as remaining. Pods and scheduler-created resources are outside this scope.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	podGangs, err := componentutils.GetExistingPodGangs(ctx, r.client, pcs.ObjectMeta, pcs.Namespace)
	if err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListPodGangs,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list PodGangs for PodCliqueSet %v",
				client.ObjectKeyFromObject(pcs)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(pcsReplicaIndices, podGangs, getPCSReplicaIndexForPodGang)
}

// getPCSReplicaIndexForPodGang resolves the PCS replica index of a PodGang already
// selected by namespace, labels, and PCS controller UID.
// Successful resolution returns inScope=true because it belongs to this
// observation scope; requested-index membership is checked by the collector.
func getPCSReplicaIndexForPodGang(podGang *groveschedulerv1alpha1.PodGang) (pcsReplicaIndex int, inScope bool, err error) {
	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(podGang.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from PodGang %v", client.ObjectKeyFromObject(podGang)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// Sync creates, updates, or deletes PodGang resources to match the desired state.
// NEW FLOW: PodGangs are created with empty podReferences before Pods are created.
func (r _resource) Sync(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
) (pcssync.Result, error) {
	logger.V(1).Info("Syncing PodGang resources")
	ss, err := r.prepareSyncFlow(ctx, logger, pcs, state)
	if err != nil {
		return pcssync.Result{}, err
	}

	syncResult := r.runSyncFlow(ctx, ss)
	if syncResult.hasErrors() {
		return pcssync.Result{}, syncResult.getAggregatedError()
	}

	result := pcssync.Result{}
	if syncResult.podsPending {
		result.RequeueAfter = new(constants.ComponentSyncRetryInterval)
	}
	return result, nil
}

// Delete removes all PodGang resources managed by the PodCliqueSet.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjectMeta metav1.ObjectMeta) error {
	logger.Info("Triggering deletion of PodGangs")
	if err := r.client.DeleteAllOf(ctx,
		&groveschedulerv1alpha1.PodGang{},
		client.InNamespace(pcsObjectMeta.Namespace),
		client.MatchingLabels(getPodGangSelectorLabels(pcsObjectMeta))); err != nil {
		return groveerr.WrapError(err,
			errCodeDeletePodGangs,
			component.OperationDelete,
			fmt.Sprintf("Failed to delete PodGangs for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
		)
	}
	logger.Info("Deleted PodGangs")
	return nil
}

// buildResource configures a PodGang with pod groups and priority.
func (r _resource) buildResource(pcs *grovecorev1beta1.PodCliqueSet, pgi *podGangInfo, pg *groveschedulerv1alpha1.PodGang) error {
	// Mirror PCS labels and annotations onto the PodGang so the PCS owns the
	// non-grove.io namespace exclusively — additions and removals on the PCS
	// propagate. grove.io/-prefixed entries are operator-managed and have a
	// lifecycle independent of the PCS, so they are preserved across reconciles
	// and (for PCS keys with that prefix) skipped on mirror.
	pg.Labels = mirrorPCSMetadata(pg.Labels, pcs.Labels, r.buildLabels(pcs, pgi, r.getSchedulerNameForPCS(pcs)))
	pg.Annotations = mirrorPCSMetadata(pg.Annotations, pcs.Annotations, nil)
	if r.tasConfig.Enabled && podGangHasTranslatedTopologyConstraints(pgi) {
		if topologyName, err := componentutils.FindExplicitTopologyNameForPodCliqueSet(pcs); err == nil && topologyName != "" {
			if pg.Annotations == nil {
				pg.Annotations = make(map[string]string)
			}
			pg.Annotations[apicommonconstants.AnnotationTopologyName] = topologyName
		} else {
			delete(pg.Annotations, apicommonconstants.AnnotationTopologyName)
		}
	} else {
		delete(pg.Annotations, apicommonconstants.AnnotationTopologyName)
	}
	if err := controllerutil.SetControllerReference(pcs, pg, r.scheme); err != nil {
		return groveerr.WrapError(
			err,
			errCodeSetControllerReference,
			component.OperationSync,
			fmt.Sprintf("failed to set the controller reference on PodGang %s to PodCliqueSet %v", pgi.fqn, client.ObjectKeyFromObject(pcs)),
		)
	}
	pg.Spec.PodGroups = createPodGroupsForPodGang(pg.Namespace, pgi)
	pg.Spec.PriorityClassName = podGangPriorityClassName(pcs)
	pg.Spec.TopologyConstraint = pgi.topologyConstraint
	pg.Spec.TopologyConstraintGroupConfigs = pgi.pcsgTopologyConstraints

	return nil
}

func createPodGroupsForPodGang(namespace string, pgInfo *podGangInfo) []groveschedulerv1alpha1.PodGroup {
	podGroups := lo.Map(pgInfo.pclqs, func(pi pclqInfo, _ int) groveschedulerv1alpha1.PodGroup {
		namespacedNames := lo.Map(pi.associatedPodNames, func(associatedPodName string, _ int) groveschedulerv1alpha1.NamespacedName {
			return groveschedulerv1alpha1.NamespacedName{
				Namespace: namespace,
				Name:      associatedPodName,
			}
		})
		// sorting the slice of NamespaceName. This prevents unnecessary updates to the PodGang resource if the only thing
		// that is difference is the order of NamespaceNames.
		sort.Slice(namespacedNames, func(i, j int) bool {
			return namespacedNames[i].Name < namespacedNames[j].Name
		})
		return groveschedulerv1alpha1.PodGroup{
			Name:               pi.fqn,
			PodReferences:      namespacedNames,
			MinReplicas:        pi.minAvailable,
			TopologyConstraint: pi.topologyConstraint,
		}
	})
	return podGroups
}

// getPodGangSelectorLabels returns labels for selecting all PodGangs of a PodCliqueSet.
func getPodGangSelectorLabels(pcsObjMeta metav1.ObjectMeta) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjMeta.Name),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodGang,
		})
}

// emptyPodGang creates an empty PodGang with only metadata set.
func emptyPodGang(objKey client.ObjectKey) *groveschedulerv1alpha1.PodGang {
	return &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: objKey.Namespace,
			Name:      objKey.Name,
		},
	}
}

func (r _resource) buildLabels(pcs *grovecorev1beta1.PodCliqueSet, pgi *podGangInfo, schedulerName string) map[string]string {
	pgLabels := map[string]string{
		apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodGang,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(pgi.pcsReplicaIndex),
		apicommon.LabelSchedulerName:            schedulerName,
	}
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
		pgLabels,
		pgi.extraLabels,
	)
}

// mirrorPCSMetadata returns the result of mirroring PCS-owned labels or annotations
// onto the PodGang. grove.io/-prefixed entries on the PodGang (operator-managed) are
// preserved; grove.io/-prefixed entries on the PCS are ignored. Operator-computed
// entries passed via operatorManaged are layered on top and always win.
func mirrorPCSMetadata(existingPodGangEntries, pcsEntries, operatorManaged map[string]string) map[string]string {
	preservedGrove := lo.PickBy(existingPodGangEntries, func(k, _ string) bool {
		return strings.HasPrefix(k, apicommonconstants.GroveDomainPrefix)
	})
	mirroredFromPCS := lo.OmitBy(pcsEntries, func(k, _ string) bool {
		return strings.HasPrefix(k, apicommonconstants.GroveDomainPrefix)
	})
	return lo.Assign(preservedGrove, mirroredFromPCS, operatorManaged)
}

func podGangHasTranslatedTopologyConstraints(pgi *podGangInfo) bool {
	if pgi.topologyConstraint != nil {
		return true
	}
	for _, tc := range pgi.pcsgTopologyConstraints {
		if tc.TopologyConstraint != nil {
			return true
		}
	}
	for _, pclq := range pgi.pclqs {
		if pclq.topologyConstraint != nil {
			return true
		}
	}
	return false
}

// getSchedulerNameForPCS returns the scheduler backend name for the PodCliqueSet:
// First check the PodClique templates to find any schedulerName configured. Validating webhook ensures
// that there cannot be more than one scheduler name configured for a PCS.
// the template's schedulerName if set (same across all cliques per validation), else the default backend.
func (r _resource) getSchedulerNameForPCS(pcs *grovecorev1beta1.PodCliqueSet) string {
	for _, c := range pcs.Spec.Template.Cliques {
		if c != nil && c.Spec.PodSpec.SchedulerName != "" {
			return c.Spec.PodSpec.SchedulerName
		}
	}
	return r.schedRegistry.GetDefault().Name()
}

// podGangPriorityClassName is the priority class a PodGang is scheduled at.
//
// The PodCliqueSet-level priorityClassName wins. A producer that sets the class
// only on the pod templates (Dynamo does, per component) leaves it empty, and
// then the PodGroup a scheduler builds from the PodGang carries no priority at
// all, so the whole gang is scheduled and preempted as if it were the lowest
// class even though every one of its pods asks for a high one. Fall back to the
// class the cliques agree on; if they disagree, or none names one, leave it empty
// rather than pick a winner.
func podGangPriorityClassName(pcs *grovecorev1beta1.PodCliqueSet) string {
	if name := pcs.Spec.Template.PriorityClassName; name != "" {
		return name
	}
	common := ""
	for _, clique := range pcs.Spec.Template.Cliques {
		if clique == nil {
			continue
		}
		name := clique.Spec.PodSpec.PriorityClassName
		switch {
		case name == "":
			continue
		case common == "":
			common = name
		case common != name:
			return ""
		}
	}
	return common
}
