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

package controllerrevision

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListControllerRevisions        grovecorev1beta1.ErrorCode = "ERR_LIST_CONTROLLER_REVISIONS"
	errCodeDeleteControllerRevisions      grovecorev1beta1.ErrorCode = "ERR_DELETE_CONTROLLER_REVISIONS"
	errCodeListPCLQs                      grovecorev1beta1.ErrorCode = "ERR_LIST_PCLQS"
	errCodeListPCSGs                      grovecorev1beta1.ErrorCode = "ERR_LIST_PCSGS"
	errCodeEncodeRevisionTemplate         grovecorev1beta1.ErrorCode = "ERR_ENCODE_REVISION_TEMPLATE"
	errCodeCreateControllerRevision       grovecorev1beta1.ErrorCode = "ERR_CREATE_CONTROLLER_REVISION"
	errCodeGetControllerRevision          grovecorev1beta1.ErrorCode = "ERR_GET_CONTROLLER_REVISION"
	errCodeRenumberControllerRevision     grovecorev1beta1.ErrorCode = "ERR_RENUMBER_CONTROLLER_REVISION"
	errCodeRevisionNameCollisionExhausted grovecorev1beta1.ErrorCode = "ERR_REVISION_NAME_COLLISION_EXHAUSTED"

	// defaultRevisionHistoryLimit is the number of unused revisions kept when spec.revisionHistoryLimit is unset.
	defaultRevisionHistoryLimit int32 = 10
)

type _resource struct {
	client       client.Client
	apiReader    client.Reader
	expectations *pcsexpectations.ControllerRevisions
}

// New creates a ControllerRevision component. apiReader must bypass the informer
// cache; it is used only when a creation collision cannot be read from the cache.
func New(cl client.Client, apiReader client.Reader, expectations *pcsexpectations.ControllerRevisions) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:       cl,
		apiReader:    apiReader,
		expectations: expectations,
	}
}

// GetExistingResourceNames returns the names of all ControllerRevisions controlled by the PodCliqueSet.
func (r *_resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, &pcsObjMeta)
	if err != nil {
		return nil, groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationGetExistingResourceNames,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name))
	}
	names := make([]string, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		names = append(names, controllerRevisions[i].Name)
	}
	return names, nil
}

// Sync ensures the ControllerRevision for the PodCliqueSet's current spec.template exists and is the newest
// in history, prunes unused revisions beyond spec.revisionHistoryLimit when no update is active, and populates
// state.TargetRevision and state.ControllerRevisions for downstream components.
//
// Whenever a ControllerRevision is created or renumbered (on rollback), Sync records an expectation and stops
// with a requeue so the next reconciliation observes the change through the informer cache before replica
// planning proceeds.
func (r *_resource) Sync(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) (pcssync.Result, error) {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationSync,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	if !r.expectations.ClearIfSatisfied(pcs.ObjectMeta, controllerRevisions) {
		logger.V(1).Info("Waiting for ControllerRevision change to become visible in the informer cache")
		return pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, nil
	}

	targetRevision := findForTemplate(controllerRevisions, &pcs.Spec.Template)
	latestRevisionNum := getLatestRevisionNumber(controllerRevisions)
	// targetRevision is nil when no ControllerRevision exists for the PCS spec template.
	// targetRevision < latestRevisionNum when the matching ControllerRevision is an older revision suggesting rollback.
	if targetRevision == nil || targetRevision.Revision < latestRevisionNum {
		return r.createOrRenumberRevision(ctx, logger, pcs, targetRevision, latestRevisionNum+1)
	}

	// Prune stale history only in steady state, not while an update is active or about to start.
	if pcs.Status.UpdateRevision == targetRevision.Name &&
		!componentutils.IsRollingUpdateInProgress(pcs) &&
		!componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		remaining, deleted, err := r.deleteStaleRevisions(ctx, logger, pcs, controllerRevisions)
		if err != nil {
			return pcssync.Result{}, err
		}
		if deleted > 0 {
			logger.V(1).Info("Pruned PodCliqueSet ControllerRevisions", "deleted", deleted)
			controllerRevisions = remaining
		}
	}

	state.TargetRevision = targetRevision
	state.ControllerRevisions = controllerRevisions
	return pcssync.Result{}, nil
}

// findForTemplate returns the revision whose stored template is semantically equal to template, or nil.
// Revisions that cannot be decoded are skipped.
func findForTemplate(controllerRevisions []appsv1.ControllerRevision, template *grovecorev1beta1.PodCliqueSetTemplateSpec) *appsv1.ControllerRevision {
	normalized := revisionutils.NormalizeTemplate(template)
	var found *appsv1.ControllerRevision
	for i := range controllerRevisions {
		stored, err := revisionutils.Template(&controllerRevisions[i])
		if err == nil && apiequality.Semantic.DeepEqual(stored, normalized) {
			// Only one revision should match. Prefer the newest if history holds duplicates.
			if found == nil || controllerRevisions[i].Revision > found.Revision {
				found = &controllerRevisions[i]
			}
		}
	}
	return found
}

// getLatestRevisionNumber returns the highest revision number, or zero when there are no existing controller revisions.
func getLatestRevisionNumber(controllerRevisions []appsv1.ControllerRevision) int64 {
	var latest int64
	for i := range controllerRevisions {
		latest = max(latest, controllerRevisions[i].Revision)
	}
	return latest
}

// createOrRenumberRevision creates or reuses a revision when matchingRevision is
// nil, otherwise renumbers the matching revision. On success, it records an
// expectation and stops before publishing the revision to downstream components.
func (r *_resource) createOrRenumberRevision(ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	matchingRevision *appsv1.ControllerRevision,
	revisionNumber int64) (pcssync.Result, error) {
	var (
		targetRevision *appsv1.ControllerRevision
		err            error
	)

	if matchingRevision == nil {
		targetRevision, err = r.createOrReuseRevision(ctx, pcs, revisionNumber)
	} else {
		targetRevision, err = r.renumberRevision(ctx, matchingRevision, revisionNumber)
	}
	if err != nil {
		return pcssync.Result{}, err
	}

	// Collision reuse also needs observation. The revision was absent from the cached history
	// used to select this creation path.
	r.expectations.Record(pcs.ObjectMeta, targetRevision.Name, targetRevision.UID, targetRevision.Revision)
	logger.V(1).Info("Waiting for ControllerRevision to become visible in the informer cache", "revision", targetRevision.Name, "revisionNumber", targetRevision.Revision)
	return pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, nil
}

// createOrReuseRevision creates a revision, reuses an identical owned revision
// encountered on collision, or retries with another name for an incompatible collision.
func (r *_resource) createOrReuseRevision(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, revisionNumber int64) (*appsv1.ControllerRevision, error) {
	data, err := revisionutils.EncodeTemplate(&pcs.Spec.Template)
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeEncodeRevisionTemplate, component.OperationSync,
			fmt.Sprintf("could not encode revision template for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	for collisionCount := int32(0); ; collisionCount++ {
		controllerRevision := buildResource(pcs, data, revisionNumber, collisionCount)
		err = r.client.Create(ctx, controllerRevision)
		if err == nil {
			return controllerRevision, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return nil, groveerr.WrapError(err,
				errCodeCreateControllerRevision,
				component.OperationSync,
				fmt.Sprintf("could not create ControllerRevision %v", client.ObjectKeyFromObject(controllerRevision)),
			)
		}

		existingRevision := &appsv1.ControllerRevision{}
		revisionKey := client.ObjectKeyFromObject(controllerRevision)
		err = r.client.Get(ctx, revisionKey, existingRevision)
		if apierrors.IsNotFound(err) {
			// The colliding object may be excluded by the Grove-managed informer
			// selector rather than merely delayed in the cache.
			err = r.apiReader.Get(ctx, revisionKey, existingRevision)
		}
		if err != nil {
			return nil, groveerr.WrapError(
				err, errCodeGetControllerRevision,
				component.OperationSync,
				fmt.Sprintf("could not read colliding ControllerRevision %v", revisionKey),
			)
		}
		if metav1.IsControlledBy(existingRevision, pcs) && bytes.Equal(existingRevision.Data.Raw, data) {
			return existingRevision, nil
		}

		// Stop before the next increment would overflow the collision counter.
		if collisionCount == math.MaxInt32 {
			return nil, groveerr.New(
				errCodeRevisionNameCollisionExhausted, component.OperationSync,
				fmt.Sprintf("controller revision collision count exhausted for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
			)
		}
	}
}

// buildResource constructs a revision from an encoded PCS template.
func buildResource(pcs *grovecorev1beta1.PodCliqueSet, data []byte, revisionNumber int64, collisionCount int32) *appsv1.ControllerRevision {
	dataHash := hashData(data, collisionCount)
	revisionName := generateRevisionName(pcs.Name, dataHash)
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      revisionName,
			Namespace: pcs.Namespace,
			Labels:    getLabels(pcs.Name, revisionName),
			Annotations: map[string]string{
				apiconstants.AnnotationPodCliqueSetGenerationHash: generationHashForNewRevision(pcs, revisionName),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(pcs, schema.GroupVersionKind{
					Group:   grovecorev1beta1.SchemeGroupVersion.Group,
					Version: grovecorev1beta1.SchemeGroupVersion.Version,
					Kind:    apiconstants.KindPodCliqueSet,
				}),
			},
		},
		Data:     runtime.RawExtension{Raw: data},
		Revision: revisionNumber,
	}
}

func hashData(data []byte, collisionCount int32) string {
	hasher := fnv.New64a()
	_, _ = hasher.Write(data)
	_ = binary.Write(hasher, binary.LittleEndian, collisionCount)
	return utilrand.SafeEncodeString(strconv.FormatUint(hasher.Sum64(), 10))
}

// generateRevisionName preserves the hash suffix while keeping the name label-safe.
func generateRevisionName(pcsName, dataHash string) string {
	suffix := "-" + dataHash
	maxPrefixLength := content.LabelValueMaxLength - len(suffix)
	if len(pcsName) > maxPrefixLength {
		pcsName = strings.TrimRight(pcsName[:maxPrefixLength], "-.")
	}
	if pcsName == "" {
		return dataHash
	}
	return pcsName + suffix
}

// getLabels constructs labels for a ControllerRevision.
func getLabels(pcsName, revisionName string) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNameControllerRevision,
			apicommon.LabelAppNameKey:   revisionName,
		},
	)
}

// generationHashForNewRevision returns the PodCliqueSet generation hash to record on a ControllerRevision that is
// created with the name revisionName:
//   - When reconstructing a deleted UpdateRevision, the revision for spec.template gets the name of UpdateRevision
//     again. CurrentGenerationHash is preserved so rollback generation matching stays aligned with running children.
//   - When adopting an existing PodCliqueSet created before ControllerRevisions existed whose spec has not
//     changed, the existing CurrentGenerationHash is preserved.
//   - Otherwise the combined generation hash of the current spec is used.
func generationHashForNewRevision(pcs *grovecorev1beta1.PodCliqueSet, revisionName string) string {
	legacyGenerationHash, schedulingConfigurationHash, combinedGenerationHash := componentutils.ComputePCSHashes(pcs)
	if pcs.Status.CurrentGenerationHash == nil {
		return combinedGenerationHash
	}
	if revisionName == pcs.Status.UpdateRevision {
		return *pcs.Status.CurrentGenerationHash
	}
	if pcs.Status.UpdateRevision != "" {
		return combinedGenerationHash
	}
	recordedSchedulingHash := ptr.Deref(pcs.Status.AppliedSchedulingConfigurationHash, "")
	if componentutils.IsRollingUpdateInProgress(pcs) || componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		recordedSchedulingHash = ptr.Deref(pcs.Status.UpdateProgress.TargetSchedulingConfigurationHash, "")
	}
	if *pcs.Status.CurrentGenerationHash == legacyGenerationHash &&
		(recordedSchedulingHash == "" || schedulingConfigurationHash == recordedSchedulingHash) {
		return *pcs.Status.CurrentGenerationHash
	}
	return combinedGenerationHash
}

// renumberRevision updates the sequence number without mutating the cached revision.
func (r *_resource) renumberRevision(ctx context.Context, revision *appsv1.ControllerRevision, revisionNumber int64) (*appsv1.ControllerRevision, error) {
	updatedRevision := revision.DeepCopy()
	updatedRevision.Revision = revisionNumber
	if err := r.client.Update(ctx, updatedRevision); err != nil {
		return nil, groveerr.WrapError(
			err, errCodeRenumberControllerRevision, component.OperationSync,
			fmt.Sprintf("could not renumber ControllerRevision %v to %d", client.ObjectKeyFromObject(updatedRevision), revisionNumber),
		)
	}
	return updatedRevision, nil
}

// deleteStaleRevisions preserves all revisions referenced by PCS status or child revision labels/status,
// then retains the newest revisionHistoryLimit unreferenced revisions and deletes the older ones.
// The limit applies only to unreferenced history, not the total number of retained revisions; referenced
// revisions do not count toward it. Ordering uses revision numbers, but gaps do not consume the limit.
func (r *_resource) deleteStaleRevisions(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	controllerRevisions []appsv1.ControllerRevision,
) ([]appsv1.ControllerRevision, int, error) {
	referenced, err := r.listReferencedRevisionNames(ctx, pcs)
	if err != nil {
		return controllerRevisions, 0, err
	}
	unusedRevisions := make([]*appsv1.ControllerRevision, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		if !referenced.Has(controllerRevision.Name) {
			unusedRevisions = append(unusedRevisions, controllerRevision)
		}
	}

	limit := revisionHistoryLimit(pcs)
	excess := len(unusedRevisions) - limit
	if excess <= 0 {
		return controllerRevisions, 0, nil
	}
	slices.SortFunc(unusedRevisions, func(a, b *appsv1.ControllerRevision) int {
		if c := cmp.Compare(a.Revision, b.Revision); c != 0 {
			return c
		}
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	deleteTasks := make([]utils.Task, 0, excess)
	for _, controllerRevision := range unusedRevisions[:excess] {
		deleteTasks = append(deleteTasks, utils.Task{
			// Task names identify revisions in the successful-task results.
			Name: controllerRevision.Name,
			Fn: func(ctx context.Context) error {
				// Refuse to delete a revision replaced or changed since it was listed.
				preconditions := client.Preconditions{UID: &controllerRevision.UID, ResourceVersion: &controllerRevision.ResourceVersion}
				if err := client.IgnoreNotFound(r.client.Delete(ctx, controllerRevision, preconditions)); err != nil {
					return groveerr.WrapError(
						err, errCodeDeleteControllerRevisions, component.OperationSync,
						fmt.Sprintf("could not delete ControllerRevision %v", client.ObjectKeyFromObject(controllerRevision)),
					)
				}
				return nil
			},
		})
	}
	runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks)
	deletedNames := sets.New(runResult.SuccessfulTasks...)
	if deletedNames.Len() == 0 {
		return controllerRevisions, 0, runResult.GetAggregatedError()
	}
	remaining := make([]appsv1.ControllerRevision, 0, len(controllerRevisions)-deletedNames.Len())
	for i := range controllerRevisions {
		if !deletedNames.Has(controllerRevisions[i].Name) {
			remaining = append(remaining, controllerRevisions[i])
		}
	}
	return remaining, deletedNames.Len(), runResult.GetAggregatedError()
}

// listReferencedRevisionNames returns nonempty revision names referenced by PCS current/update status
// and its PodCliques' and PodCliqueScalingGroups' revision labels and current/update status.
func (r *_resource) listReferencedRevisionNames(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet) (sets.Set[string], error) {
	referenced := sets.New[string]()
	for _, name := range []string{pcs.Status.CurrentRevision, pcs.Status.UpdateRevision} {
		if name != "" {
			referenced.Insert(name)
		}
	}
	pclqs, err := componentutils.ListPCLQsMatchingLabels(ctx, r.client, pcs.Namespace, apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name))
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListPCLQs, component.OperationSync,
			fmt.Sprintf("could not list PodCliques of PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	for i := range pclqs {
		for _, name := range []string{
			pclqs[i].Labels[apicommon.LabelPodCliqueSetRevision],
			pclqs[i].Status.CurrentRevision,
			pclqs[i].Status.UpdateRevision,
		} {
			if name != "" {
				referenced.Insert(name)
			}
		}
	}
	pcsgs, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListPCSGs, component.OperationSync,
			fmt.Sprintf("could not list PodCliqueScalingGroups of PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	for i := range pcsgs {
		for _, name := range []string{
			pcsgs[i].Labels[apicommon.LabelPodCliqueSetRevision],
			pcsgs[i].Status.CurrentRevision,
			pcsgs[i].Status.UpdateRevision,
		} {
			if name != "" {
				referenced.Insert(name)
			}
		}
	}
	return referenced, nil
}

// revisionHistoryLimit returns the maximum number of unused ControllerRevisions to retain for pcs.
func revisionHistoryLimit(pcs *grovecorev1beta1.PodCliqueSet) int {
	if pcs.Spec.RevisionHistoryLimit == nil {
		return int(defaultRevisionHistoryLimit)
	}
	return max(0, int(*pcs.Spec.RevisionHistoryLimit))
}

// Delete concurrently removes all ControllerRevisions controlled by the PodCliqueSet.
func (r *_resource) Delete(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, &pcsObjMeta)
	if err != nil {
		return groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationDelete,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %s/%s", pcsObjMeta.Namespace, pcsObjMeta.Name))
	}
	deleteTasks := make([]utils.Task, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		deleteTasks = append(deleteTasks, utils.Task{
			Name: controllerRevision.Name,
			Fn: func(ctx context.Context) error {
				if err := client.IgnoreNotFound(r.client.Delete(ctx, controllerRevision)); err != nil {
					return groveerr.WrapError(
						err, errCodeDeleteControllerRevisions, component.OperationDelete,
						fmt.Sprintf("could not delete ControllerRevision %v", client.ObjectKeyFromObject(controllerRevision)),
					)
				}
				return nil
			},
		})
	}
	runResult := utils.RunConcurrentlyAndWait(ctx, logger, deleteTasks)
	return runResult.GetAggregatedError()
}
