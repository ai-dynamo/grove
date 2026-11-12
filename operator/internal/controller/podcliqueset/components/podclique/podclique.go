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
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodeListPodCliques                   grovecorev1beta1.ErrorCode = "ERR_LIST_PODCLIQUES"
	errCodeDeletePodCliques                 grovecorev1beta1.ErrorCode = "ERR_DELETE_PODCLIQUES"
	errCodeCreateOrPatchPodClique           grovecorev1beta1.ErrorCode = "ERR_CREATE_OR_PATCH_PODCLIQUE"
	errCodeSetControllerReference           grovecorev1beta1.ErrorCode = "ERR_SET_CONTROLLER_REFERENCE"
	errCodeGetPCSReplicaIndex               grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errCodeGroupPodCliquesByPCSReplicaIndex grovecorev1beta1.ErrorCode = "ERR_GROUP_PODCLIQUES_BY_PCS_REPLICA_INDEX"
	errCodePodCliqueTemplateNotFound        grovecorev1beta1.ErrorCode = "ERR_PODCLIQUE_TEMPLATE_NOT_FOUND"
	errCodeResolvePCSReplicaRevision        grovecorev1beta1.ErrorCode = "ERR_RESOLVE_PCS_REPLICA_REVISION"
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

// New creates an instance of PodClique components operator.
func New(client client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:        client,
		scheme:        scheme,
		eventRecorder: eventRecorder,
	}
}

// GetExistingResourceNames returns the names of all the existing resources that the PodClique Operator manages.
func (r _resource) GetExistingResourceNames(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	logger.V(1).Info("Looking for existing PodCliques")
	pclqList := &grovecorev1beta1.PodCliqueList{}
	if err := r.client.List(ctx,
		pclqList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getPodCliqueSelectorLabels(pcsObjMeta)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodCliques,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodCliques for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pcsObjMeta, pclqList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns the requested PCS replica indices
// that still have standalone PodCliques controlled by the PCS. Terminating
// PodCliques count as remaining. PCSG-owned PodCliques are outside this scope.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	standalonePCLQs, err := componentutils.GetPodCliquesWithParentPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListPodCliques,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list standalone PodCliques for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(pcsReplicaIndices, standalonePCLQs, getPCSReplicaIndexForPodClique)
}

// getPCSReplicaIndexForPodClique resolves the PCS replica index of a standalone
// PodClique already selected by namespace, labels, and PCS controller UID.
// Successful resolution returns inScope=true because it belongs to this
// observation scope; requested-index membership is checked by the collector.
func getPCSReplicaIndexForPodClique(pclq *grovecorev1beta1.PodClique) (pcsReplicaIndex int, inScope bool, err error) {
	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from PodClique %v", client.ObjectKeyFromObject(pclq)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// Sync synchronizes all resources that the PodClique Operator manages.
func (r _resource) Sync(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) (pcssync.Result, error) {
	standalonePCLQs, err := componentutils.GetPodCliquesWithParentPCS(
		ctx, r.client, pcs.ObjectMeta,
	)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(
			err, errCodeListPodCliques, component.OperationSync,
			fmt.Sprintf("failed to list standalone PodCliques for PodCliqueSet %v",
				client.ObjectKeyFromObject(pcs)),
		)
	}

	pclqsByPCSReplicaIndex, err := componentutils.GroupPCLQsByPCSReplicaIndex(standalonePCLQs)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(
			err, errCodeGroupPodCliquesByPCSReplicaIndex, component.OperationSync,
			fmt.Sprintf("failed to group standalone PodCliques for PodCliqueSet %v",
				client.ObjectKeyFromObject(pcs)),
		)
	}

	err = r.triggerDeletionOfScaleInPCLQs(
		ctx, logger, pcs, pclqsByPCSReplicaIndex, state.ScaleInReplicaIndices,
	)
	if err != nil {
		return pcssync.Result{}, err
	}
	var existingPCLQFQNs []string
	for _, pclqs := range pclqsByPCSReplicaIndex {
		for _, pclq := range pclqs {
			existingPCLQFQNs = append(existingPCLQFQNs, pclq.Name)
		}
	}
	if err := r.createOrUpdatePCLQs(ctx, logger, pcs, existingPCLQFQNs, state.ExpectedReplicaIndices); err != nil {
		return pcssync.Result{}, err
	}

	return pcssync.Result{}, nil
}

// triggerDeletionOfScaleInPCLQs deletes standalone PodCliques for the supplied
// PCS replica cleanup indices.
func (r _resource) triggerDeletionOfScaleInPCLQs(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	pclqsByPCSReplicaIndex map[int][]grovecorev1beta1.PodClique,
	pcsReplicaIndices []int,
) error {
	var deletionCandidateNames []string
	for _, pcsReplicaIndex := range pcsReplicaIndices {
		for _, pclq := range pclqsByPCSReplicaIndex[pcsReplicaIndex] {
			deletionCandidateNames = append(deletionCandidateNames, pclq.Name)
		}
	}

	deletePCLQTasks := r.createDeleteTasks(logger, pcs, deletionCandidateNames)
	return r.triggerDeletionOfPodCliques(
		ctx, logger, client.ObjectKeyFromObject(pcs), deletePCLQTasks,
	)
}

// createOrUpdatePCLQs creates or updates all expected PodCliques for the PodCliqueSet.
func (r _resource) createOrUpdatePCLQs(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, existingPCLQFQNs []string, expectedReplicaIndices []int) error {
	expectedPCLQNames, _ := componentutils.GetExpectedPCLQNamesGroupByOwner(pcs)
	tasks := make([]utils.Task, 0, len(expectedReplicaIndices)*len(expectedPCLQNames))
	existingPCLQNameSet := sets.New(existingPCLQFQNs...)

	// A missing PodClique of a preserved replica is rebuilt from the revision the replica runs.
	replicaIndicesWithMissingPCLQs := make([]int, 0, len(expectedReplicaIndices))
	for _, pcsReplicaIndex := range expectedReplicaIndices {
		for expectedPCLQName := range expectedPCLQNames {
			if !existingPCLQNameSet.Has(apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, expectedPCLQName)) {
				replicaIndicesWithMissingPCLQs = append(replicaIndicesWithMissingPCLQs, pcsReplicaIndex)
				break
			}
		}
	}
	replicaRevisions, err := componentutils.ResolvePCSReplicaRevisions(ctx, r.client, pcs, replicaIndicesWithMissingPCLQs)
	if err != nil {
		return groveerr.WrapError(err, errCodeResolvePCSReplicaRevision, component.OperationSync,
			fmt.Sprintf("Error resolving the revisions of PodCliqueSet %v replicas", client.ObjectKeyFromObject(pcs)))
	}

	for _, pcsReplicaIndex := range expectedReplicaIndices {
		var replicaRevision *componentutils.PCSReplicaRevision
		if revision, ok := replicaRevisions[pcsReplicaIndex]; ok {
			replicaRevision = &revision
		}
		for expectedPCLQName := range expectedPCLQNames {
			pclqObjectKey := client.ObjectKey{
				Name:      apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, expectedPCLQName),
				Namespace: pcs.Namespace,
			}
			pclqExists := existingPCLQNameSet.Has(pclqObjectKey.Name)
			createOrUpdateTask := utils.Task{
				Name: fmt.Sprintf("CreateOrUpdatePodClique-%s", pclqObjectKey),
				Fn: func(ctx context.Context) error {
					return r.doCreateOrUpdate(ctx, logger, pcs, pcsReplicaIndex, pclqObjectKey, pclqExists, replicaRevision)
				},
			}
			tasks = append(tasks, createOrUpdateTask)
		}
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return runResult.GetAggregatedError()
	}
	return nil
}

// triggerDeletionOfPodCliques executes deletion tasks for PodCliques.
func (r _resource) triggerDeletionOfPodCliques(ctx context.Context, logger logr.Logger, pcsObjKey client.ObjectKey, deletionTasks []utils.Task) error {
	if len(deletionTasks) == 0 {
		return nil
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deletionTasks); runResult.HasErrors() {
		return runResult.GetAggregatedError()
	}
	logger.Info("Deleted PodCliques of PodCliqueSet", "pcsObjectKey", pcsObjKey)
	return nil
}

// createDeleteTasks generates deletion tasks for the specified PodCliques.
func (r _resource) createDeleteTasks(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, targetPCLQNames []string) []utils.Task {
	deletionTasks := make([]utils.Task, 0, len(targetPCLQNames))
	for _, pclqName := range targetPCLQNames {
		pclqObjectKey := client.ObjectKey{
			Name:      pclqName,
			Namespace: pcs.Namespace,
		}
		pclq := emptyPodClique(pclqObjectKey)
		task := utils.Task{
			Name: "DeleteExcessPodClique-" + pclqName,
			Fn: func(ctx context.Context) error {
				if err := client.IgnoreNotFound(r.client.Delete(ctx, pclq)); err != nil {
					logger.Error(err, "failed to delete excess PodClique", "objectKey", pclqObjectKey)
					r.eventRecorder.Eventf(pcs, corev1.EventTypeWarning, constants.ReasonPodCliqueDeleteFailed, "Error deleting PodClique %v: %v", pclqObjectKey, err)
					return groveerr.WrapError(err,
						errCodeDeletePodCliques,
						component.OperationSync,
						fmt.Sprintf("failed to delete PodClique %v for PodCliqueSet %v", pclqObjectKey, client.ObjectKeyFromObject(pcs)),
					)
				}
				logger.Info("Deleted PodClique", "pclqObjectKey", pclqObjectKey)
				r.eventRecorder.Eventf(pcs, corev1.EventTypeNormal, constants.ReasonPodCliqueDeleteSuccessful, "Deleted PodClique: %s", pclqName)
				return nil
			},
		}
		deletionTasks = append(deletionTasks, task)
	}
	return deletionTasks
}

// Delete deletes all resources that the PodClique Operator manages.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjectMeta metav1.ObjectMeta) error {
	logger.Info("Triggering deletion of PodCliques")
	existingPCLQNames, err := r.GetExistingResourceNames(ctx, logger, pcsObjectMeta)
	if err != nil {
		return err
	}
	deleteTasks := make([]utils.Task, 0, len(existingPCLQNames))
	for _, pclqName := range existingPCLQNames {
		pclqObjectKey := client.ObjectKey{Name: pclqName, Namespace: pcsObjectMeta.Namespace}
		task := utils.Task{
			Name: "DeletePodClique-" + pclqName,
			Fn: func(ctx context.Context) error {
				if err := client.IgnoreNotFound(r.client.Delete(ctx, emptyPodClique(pclqObjectKey))); err != nil {
					return groveerr.WrapError(err,
						errCodeDeletePodCliques,
						component.OperationDelete,
						fmt.Sprintf("failed to delete PodClique %v for PodCliqueSet %v", pclqObjectKey, k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
					)
				}
				return nil
			},
		}
		deleteTasks = append(deleteTasks, task)
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks); runResult.HasErrors() {
		logger.Error(runResult.GetAggregatedError(), "Error deleting PodCliques", "run summary", runResult.GetSummary())
		return runResult.GetAggregatedError()
	}

	logger.Info("Deleted PodCliques")
	return nil
}

// doCreateOrUpdate creates or updates a single PodClique resource.
// replicaRevision is the revision a missing PodClique of a preserved replica is rebuilt from, or nil.
func (r _resource) doCreateOrUpdate(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pclqObjectKey client.ObjectKey, pclqExists bool, replicaRevision *componentutils.PCSReplicaRevision) error {
	logger.V(1).Info("Running CreateOrUpdate PodClique", "pclqObjectKey", pclqObjectKey)
	pclq := emptyPodClique(pclqObjectKey)
	pcsObjKey := client.ObjectKeyFromObject(pcs)

	opResult, err := k8sutils.CreateOrPatchSpec(ctx, r.client, pclq, func() error {
		return r.buildResource(ctx, logger, pcs, pcsReplica, pclqExists, replicaRevision, pclq)
	})
	if err != nil {
		r.eventRecorder.Eventf(pcs, corev1.EventTypeWarning, constants.ReasonPodCliqueCreateOrUpdateFailed, "PodClique %v creation or updation failed: %v", pclqObjectKey, err)
		return groveerr.WrapError(err,
			errCodeCreateOrPatchPodClique,
			component.OperationSync,
			fmt.Sprintf("Error creating or updating PodClique: %v for PodCliqueSet: %v", pclqObjectKey, pcsObjKey),
		)
	}

	r.eventRecorder.Eventf(pcs, corev1.EventTypeNormal, constants.ReasonPodCliqueCreateOrUpdateSuccessful, "PodClique %v created or updated successfully", pclqObjectKey)
	logger.V(1).Info("triggered create or update of PodClique for PodCliqueSet", "pcs", pcsObjKey, "pclqObjectKey", pclqObjectKey, "result", opResult)
	return nil
}

// buildResource configures a PodClique with the desired state from its template.
//
// During a coherent update only the replica under update adopts the new template. Every other replica
// keeps its running revision so a pod recreated on it (crash, eviction, or scale-out) does not come up
// on the new revision alongside the old, which would break version coherence within that replica.
//
// During a PCS replica recreation only the replica being recreated (the active replacement target) adopts
// the new template. Every other replica preserves its running revision so a scheduling-configuration change
// such as MinAvailable does not propagate in place to replicas that have not yet been recreated, which would
// let them converge without the structural recreation that the change requires.
//
// A preserved PodClique keeps its spec. A missing PodClique of a preserved replica is rebuilt from replicaRevision,
// the revision its siblings run. Every other PodClique is built from spec.template.
func (r _resource) buildResource(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pclqExists bool, replicaRevision *componentutils.PCSReplicaRevision, pclq *grovecorev1beta1.PodClique) error {
	cliqueName := apicommon.ExtractPodCliqueNameFromStandalonePCLQFQN(pclq.Name, apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplica})
	preserveRevision := pclqExists && componentutils.ShouldPreservePCSReplicaRevision(pcs, pcsReplica)
	target := componentutils.PCSReplicaRevision{
		Name:           pcs.Status.UpdateRevision,
		Template:       &pcs.Spec.Template,
		GenerationHash: ptr.Deref(pcs.Status.CurrentGenerationHash, ""),
	}
	switch {
	case preserveRevision:
		// Labels and annotations come from the revision the PodClique was built from, when known.
		if name := pclq.Labels[apicommon.LabelPodCliqueSetRevision]; name != "" && name != target.Name {
			template, err := controllerrevision.GetTemplate(ctx, r.client, pcs, name)
			if err != nil && !apierrors.IsNotFound(err) {
				return groveerr.WrapError(err, errCodeResolvePCSReplicaRevision, component.OperationSync,
					fmt.Sprintf("Error getting ControllerRevision %s for PodClique: %v", name, client.ObjectKeyFromObject(pclq)))
			}
			if err == nil {
				target.Template = template
			}
		}
	case !pclqExists && replicaRevision != nil:
		target = *replicaRevision
		if target.GenerationHash == "" {
			target.GenerationHash = *pcs.Status.CurrentGenerationHash
		}
	}
	pclqTemplate := findPodCliqueTemplate(target.Template, cliqueName)
	if pclqTemplate == nil {
		return groveerr.New(errCodePodCliqueTemplateNotFound, component.OperationSync,
			fmt.Sprintf("PodCliqueTemplateSpec %q not found in PodCliqueSet: %v for PodClique: %v", cliqueName, client.ObjectKeyFromObject(pcs), client.ObjectKeyFromObject(pclq)),
		)
	}
	resourceGenerationHash := pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash]
	if preserveRevision {
		// Migrate an existing resource using only its previously reconciled generation.
		if resourceGenerationHash == "" && pclq.Status.CurrentPodCliqueSetGenerationHash != nil {
			resourceGenerationHash = *pclq.Status.CurrentPodCliqueSetGenerationHash
		}
	} else {
		resourceGenerationHash = target.GenerationHash
	}
	if err := r.setPodCliqueObjectMeta(ctx, pcs, pcsReplica, target, pclqTemplate, preserveRevision, pclq); err != nil {
		return err
	}
	componentutils.SetMaterializedPCSGenerationHash(&pclq.ObjectMeta, resourceGenerationHash)
	return setPodCliqueSpec(logger, pcs, pcsReplica, pclqTemplate, pclqExists, preserveRevision, pclq)
}

// findPodCliqueTemplate returns the named clique of template, or nil.
func findPodCliqueTemplate(template *grovecorev1beta1.PodCliqueSetTemplateSpec, cliqueName string) *grovecorev1beta1.PodCliqueTemplateSpec {
	for _, clique := range template.Cliques {
		if clique != nil && clique.Name == cliqueName {
			return clique
		}
	}
	return nil
}

// setPodCliqueObjectMeta sets the controller reference, finalizer, labels, and annotations on the
// PodClique. A preserved replica keeps its running pod-template-hash and revision labels so its pods stay on
// the old revision. Otherwise the pod-template-hash label changes only when the clique's pod template changes
// (see ResolvePodTemplateHash), and the revision label records target.
func (r _resource) setPodCliqueObjectMeta(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, target componentutils.PCSReplicaRevision, pclqTemplate *grovecorev1beta1.PodCliqueTemplateSpec, preserveRevision bool, pclq *grovecorev1beta1.PodClique) error {
	pclqObjectKey := client.ObjectKeyFromObject(pclq)
	if err := controllerutil.SetControllerReference(pcs, pclq, r.scheme); err != nil {
		return groveerr.WrapError(err, errCodeSetControllerReference, component.OperationSync,
			fmt.Sprintf("Error setting controller reference for PodClique: %v", pclqObjectKey),
		)
	}
	// Add finalizer at creation so the PodClique controller does not need a separate PATCH on first reconcile.
	controllerutil.AddFinalizer(pclq, apiconstants.FinalizerPodClique)

	// Capture the running labels before getLabels overwrites them, so the hash is carried forward or a preserved
	// replica keeps its running revision.
	runningPodTemplateHash := pclq.Labels[apicommon.LabelPodTemplateHash]
	runningRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]
	podTemplateHash, revision := runningPodTemplateHash, runningRevision
	if !preserveRevision || runningPodTemplateHash == "" {
		var err error
		podTemplateHash, err = componentutils.ResolvePodTemplateHash(ctx, r.client, pcs, target.Template, pclqTemplate.Name, pclq.Labels)
		if err != nil {
			return groveerr.WrapError(err, errCodeResolvePCSReplicaRevision, component.OperationSync,
				fmt.Sprintf("Error resolving the pod template hash for PodClique: %v", pclqObjectKey),
			)
		}
		revision = target.Name
	}
	pclq.Labels = getLabels(pcs, pcsReplica, pclqObjectKey, pclqTemplate)
	pclq.Labels[apicommon.LabelPodTemplateHash] = podTemplateHash
	if revision != "" {
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = revision
	}

	pclq.Annotations = maps.Clone(pclqTemplate.Annotations)
	// PodGang owns topology selection; do not propagate a template topology annotation to PodClique pods.
	delete(pclq.Annotations, apiconstants.AnnotationTopologyName)
	if len(pclq.Annotations) == 0 {
		pclq.Annotations = nil
	}
	return nil
}

// setPodCliqueSpec sets the PodClique spec from its template. It preserves the HPA-managed replica count
// and, for a replica not under a coherent update, the entire running revision, leaving the existing spec
// untouched. StartsAfter is user-declared desired state carried through the template, so the controller does
// not write it. MNNVL claims are injected only when a fresh template is applied, since a preserved revision
// already carries them.
func setPodCliqueSpec(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pclqTemplate *grovecorev1beta1.PodCliqueTemplateSpec, pclqExists, preserveRevision bool, pclq *grovecorev1beta1.PodClique) error {
	if pclqExists {
		// If an HPA is mutating the number of replicas, then it should not be overwritten by the template spec replicas.
		preservedReplicas := pclq.Spec.Replicas
		if !preserveRevision {
			pclq.Spec = *pclqTemplate.Spec.DeepCopy()
		}
		pclq.Spec.Replicas = preservedReplicas
	} else {
		pclq.Spec = *pclqTemplate.Spec.DeepCopy()
	}

	// This return fires only for an existing PodClique of a replica not under the coherent update, since
	// preserveRevision requires pclqExists. Such an object already carries its MNNVL claims from when it was
	// created, so skip the injection below. A recreated PodClique has preserveRevision false and takes the
	// injection path.
	if preserveRevision {
		return nil
	}
	// Inject MNNVL resourceClaims: resolve group hierarchically (PCLQ to PCS).
	if groupName, mnnvlEnabled := mnnvl.ResolveGroupNameHierarchically(pclqTemplate.Annotations, pcs.Annotations); mnnvlEnabled {
		mnnvl.InjectMNNVLIntoPodSpec(logger, &pclq.Spec.PodSpec, apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplica}, groupName)
	}
	return nil
}

// getPodCliqueSelectorLabels returns labels for selecting all PodCliques of a PodCliqueSet.
func getPodCliqueSelectorLabels(pcsObjectMeta metav1.ObjectMeta) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetPodClique,
		},
	)
}

// getLabels constructs labels for a PodClique resource. The pod template hash and revision labels are set by
// setPodCliqueObjectMeta.
func getLabels(pcs *grovecorev1beta1.PodCliqueSet, pcsReplica int, pclqObjectKey client.ObjectKey, pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec) map[string]string {
	// A standalone PodClique carries no grove.io/podgang label on its resource. Its pods can span several
	// anchor PodGangs, so the binding lives on each pod and is set by the standalone distribution flow. See
	// the PodGang label preservation contract in GREP-393.
	pclqComponentLabels := map[string]string{
		apicommon.LabelAppNameKey:               pclqObjectKey.Name,
		apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueSetPodClique,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(pcsReplica),
	}
	return lo.Assign(
		pclqTemplateSpec.Labels,
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
		pclqComponentLabels,
	)
}

// emptyPodClique creates an empty PodClique with only metadata set.
func emptyPodClique(objKey client.ObjectKey) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objKey.Name,
			Namespace: objKey.Namespace,
		},
	}
}
