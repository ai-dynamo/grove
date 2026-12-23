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
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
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
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListControllerRevisions        grovecorev1beta1.ErrorCode = "ERR_LIST_CONTROLLER_REVISIONS"
	errCodeListLegacyChildResources       grovecorev1beta1.ErrorCode = "ERR_LIST_LEGACY_CHILD_RESOURCES"
	errCodeDeleteControllerRevisions      grovecorev1beta1.ErrorCode = "ERR_DELETE_CONTROLLER_REVISIONS"
	errCodeEncodeRevisionData             grovecorev1beta1.ErrorCode = "ERR_ENCODE_REVISION_DATA"
	errCodeCreateControllerRevision       grovecorev1beta1.ErrorCode = "ERR_CREATE_CONTROLLER_REVISION"
	errCodeGetControllerRevision          grovecorev1beta1.ErrorCode = "ERR_GET_CONTROLLER_REVISION"
	errCodeUpdateControllerRevision       grovecorev1beta1.ErrorCode = "ERR_UPDATE_CONTROLLER_REVISION"
	errCodeRenumberControllerRevision     grovecorev1beta1.ErrorCode = "ERR_RENUMBER_CONTROLLER_REVISION"
	errCodeRevisionNameCollisionExhausted grovecorev1beta1.ErrorCode = "ERR_REVISION_NAME_COLLISION_EXHAUSTED"

	// defaultRevisionHistoryLimit is the number of old revisions kept when spec.revisionHistoryLimit is unset.
	defaultRevisionHistoryLimit int32 = 10
	// maxRevisionNameAttempts bounds how many revision names, including collision-disambiguated ones, are tried in one Sync.
	maxRevisionNameAttempts int32 = 10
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

// Sync ensures the ControllerRevision for the PodCliqueSet's current revision-owned config exists and is the newest
// in history, and prunes old revisions beyond spec.revisionHistoryLimit once the PodCliqueSet has converged.
// Pruning failures are logged and retried without blocking later components.
//
// Whenever a ControllerRevision is created or renumbered (on rollback), Sync records an expectation and stops
// with a requeue so the next reconciliation observes the change through the informer cache before continuing.
func (r *_resource) Sync(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, _ *pcssync.State) (pcssync.Result, error) {
	controllerRevisions, err := revisionutils.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return pcssync.Result{}, groveerr.WrapError(err, errCodeListControllerRevisions, component.OperationSync,
			fmt.Sprintf("could not list ControllerRevisions of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	if !r.expectations.ClearIfSatisfied(pcs.ObjectMeta, controllerRevisions) {
		logger.V(1).Info("Waiting for ControllerRevision change to become visible in the informer cache")
		return pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, nil
	}

	decodedHistory := decodeRevisionHistory(logger, controllerRevisions)
	desiredConfig := revisionutils.BuildRevisionConfig(&pcs.Spec.Template)
	matchingRevision := findMatchingRevision(decodedHistory, desiredConfig)
	latestRevisionNumber := getLatestRevisionNumber(controllerRevisions)
	// matchingRevision is nil when no ControllerRevision exists for the desired revision config.
	// matchingRevision.Revision < latestRevisionNumber when the matching ControllerRevision is an older revision suggesting rollback.
	if matchingRevision == nil || matchingRevision.Revision < latestRevisionNumber {
		return r.createOrRenumberRevision(ctx, logger, pcs, decodedHistory, desiredConfig, matchingRevision, latestRevisionNumber+1)
	}

	// Prune stale history only when excess old revisions exist and the PCS has converged.
	// Pruning is housekeeping and must not block reconciliation; on error, continue and retry after a delay.
	limit := getRevisionHistoryLimit(pcs)
	if len(controllerRevisions)-1 > limit && canPruneRevisionHistory(pcs) {
		deleted, err := r.pruneRevisionHistory(ctx, logger, matchingRevision.Name, controllerRevisions, limit)
		if err != nil {
			logger.Error(err, "Failed to prune PodCliqueSet ControllerRevisions; will retry")
			return pcssync.Result{RequeueAfter: new(constants.ComponentSyncRetryInterval)}, nil
		}
		if deleted > 0 {
			logger.V(1).Info("Pruned PodCliqueSet ControllerRevisions", "deleted", deleted)
		}
	}

	return pcssync.Result{}, nil
}

// findMatchingRevision returns the newest ControllerRevision in history whose stored config is
// semantically equal to desiredConfig, or nil.
func findMatchingRevision(history []decodedRevision, desiredConfig *revisionutils.RevisionConfig) *appsv1.ControllerRevision {
	for i := range history {
		if apiequality.Semantic.DeepEqual(&history[i].data.Config, desiredConfig) {
			return history[i].revision
		}
	}
	return nil
}

// getLatestRevisionNumber returns the highest revision number, or zero when there are no existing ControllerRevisions.
func getLatestRevisionNumber(controllerRevisions []appsv1.ControllerRevision) int64 {
	var latest int64
	for i := range controllerRevisions {
		latest = max(latest, controllerRevisions[i].Revision)
	}
	return latest
}

// createOrRenumberRevision creates or reuses a ControllerRevision when matchingRevision is
// nil, otherwise renumbers the matching ControllerRevision. On success, it records an
// expectation and stops to wait for informer observation.
func (r *_resource) createOrRenumberRevision(ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	history []decodedRevision,
	desiredConfig *revisionutils.RevisionConfig,
	matchingRevision *appsv1.ControllerRevision,
	revisionNumber int64) (pcssync.Result, error) {
	var (
		targetRevision *appsv1.ControllerRevision
		err            error
	)

	if matchingRevision == nil {
		targetRevision, err = r.createOrReuseRevision(ctx, logger, pcs, history, desiredConfig, revisionNumber)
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

// createOrReuseRevision creates a ControllerRevision, reuses an owned revision with a matching config
// encountered on collision, or retries with another name for an incompatible collision.
func (r *_resource) createOrReuseRevision(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	history []decodedRevision,
	desiredConfig *revisionutils.RevisionConfig,
	revisionNumber int64,
) (*appsv1.ControllerRevision, error) {
	identities, err := r.resolveIdentities(ctx, logger, pcs, history, desiredConfig)
	if err != nil {
		return nil, err
	}
	configBytes, err := revisionutils.EncodeRevisionConfig(desiredConfig)
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeEncodeRevisionData, component.OperationSync,
			fmt.Sprintf("could not encode revision config for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	data, err := revisionutils.EncodeRevisionData(desiredConfig, identities)
	if err != nil {
		return nil, groveerr.WrapError(
			err, errCodeEncodeRevisionData, component.OperationSync,
			fmt.Sprintf("could not encode revision data for PodCliqueSet %v", client.ObjectKeyFromObject(pcs)),
		)
	}
	for collisionCount := range maxRevisionNameAttempts {
		controllerRevision := buildResource(pcs, configBytes, data, revisionNumber, collisionCount)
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
		if isReusableCollisionRevision(existingRevision, pcs, desiredConfig) {
			wantLabels := getLabels(pcs.Name, existingRevision.Name)
			if !labels.SelectorFromSet(wantLabels).Matches(labels.Set(existingRevision.Labels)) {
				updated := existingRevision.DeepCopy()
				updated.Labels = lo.Assign(updated.Labels, wantLabels)
				if err := r.client.Update(ctx, updated); err != nil {
					return nil, groveerr.WrapError(err,
						errCodeUpdateControllerRevision,
						component.OperationSync,
						fmt.Sprintf("could not restore labels of ControllerRevision %v", revisionKey),
					)
				}
				existingRevision = updated
			}
			return existingRevision, nil
		}
	}
	return nil, groveerr.New(
		errCodeRevisionNameCollisionExhausted, component.OperationSync,
		fmt.Sprintf("controller revision name attempts (%d) exhausted for PodCliqueSet %v", maxRevisionNameAttempts, client.ObjectKeyFromObject(pcs)),
	)
}

// buildResource constructs a ControllerRevision named from configBytes and storing data.
func buildResource(pcs *grovecorev1beta1.PodCliqueSet, configBytes, data []byte, revisionNumber int64, collisionCount int32) *appsv1.ControllerRevision {
	revisionHash := computeRevisionHash(configBytes, collisionCount)
	revisionName := generateRevisionName(pcs.Name, revisionHash)
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      revisionName,
			Namespace: pcs.Namespace,
			Labels:    getLabels(pcs.Name, revisionName),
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

func computeRevisionHash(configBytes []byte, collisionCount int32) string {
	hasher := fnv.New64a()
	_, _ = hasher.Write(configBytes)
	_ = binary.Write(hasher, binary.LittleEndian, collisionCount)
	return utilrand.SafeEncodeString(strconv.FormatUint(hasher.Sum64(), 10))
}

// generateRevisionName preserves the hash suffix while keeping the name label-safe.
func generateRevisionName(pcsName, revisionHash string) string {
	suffix := "-" + revisionHash
	maxPrefixLength := content.LabelValueMaxLength - len(suffix)
	if len(pcsName) > maxPrefixLength {
		pcsName = strings.TrimRight(pcsName[:maxPrefixLength], "-.")
	}
	if pcsName == "" {
		return revisionHash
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

// isReusableCollisionRevision reports whether an existing ControllerRevision encountered on name
// collision belongs to pcs, is not terminating, carries a valid payload, and semantically matches desiredConfig.
func isReusableCollisionRevision(existing *appsv1.ControllerRevision, pcs *grovecorev1beta1.PodCliqueSet, desiredConfig *revisionutils.RevisionConfig) bool {
	if !metav1.IsControlledBy(existing, pcs) || !existing.DeletionTimestamp.IsZero() {
		return false
	}
	existingData, err := revisionutils.DecodeRevisionData(existing.Data.Raw)
	if err != nil {
		return false
	}
	return apiequality.Semantic.DeepEqual(&existingData.Config, desiredConfig)
}

// renumberRevision updates the sequence number without mutating the cached ControllerRevision.
func (r *_resource) renumberRevision(ctx context.Context, controllerRevision *appsv1.ControllerRevision, revisionNumber int64) (*appsv1.ControllerRevision, error) {
	updatedRevision := controllerRevision.DeepCopy()
	updatedRevision.Revision = revisionNumber
	if err := r.client.Update(ctx, updatedRevision); err != nil {
		return nil, groveerr.WrapError(
			err, errCodeRenumberControllerRevision, component.OperationSync,
			fmt.Sprintf("could not renumber ControllerRevision %v to %d", client.ObjectKeyFromObject(updatedRevision), revisionNumber),
		)
	}
	return updatedRevision, nil
}

// getRevisionHistoryLimit returns the maximum number of old ControllerRevisions to retain for pcs.
func getRevisionHistoryLimit(pcs *grovecorev1beta1.PodCliqueSet) int {
	if pcs.Spec.RevisionHistoryLimit == nil {
		return int(defaultRevisionHistoryLimit)
	}
	return max(0, int(*pcs.Spec.RevisionHistoryLimit))
}

// canPruneRevisionHistory reports whether the PodCliqueSet has fully converged to the current spec generation,
// so no older ControllerRevision is still in use. status.updatedReplicas counts a replica only when all of its
// PodCliques and PodCliqueScalingGroups have converged, so child state need not be inspected here.
func canPruneRevisionHistory(pcs *grovecorev1beta1.PodCliqueSet) bool {
	// Wait until PodCliqueSetReplica (G1) has observed this spec generation. G0 runs before G1, so without this
	// check the previous revision would be pruned before G1 detects the template edit and resets updatedReplicas.
	if pcs.Status.ObservedGeneration == nil || *pcs.Status.ObservedGeneration != pcs.Generation {
		return false
	}
	if pcs.Status.CurrentGenerationHash == nil {
		return false
	}
	if componentutils.IsRollingUpdateInProgress(pcs) ||
		componentutils.IsPCSReplicaRecreationInProgress(pcs) ||
		pcs.Status.ScalingProgress != nil {
		return false
	}
	// Under OnDelete, IsRollingUpdateInProgress is false even while replicas still run old Pods.
	return pcs.Status.UpdatedReplicas >= pcs.Spec.Replicas
}

// pruneRevisionHistory preserves matchingRevisionName, retains the newest limit old revisions,
// and deletes the older ones. Ordering uses revision numbers, and gaps left by rollback renumbering do not
// consume the limit.
func (r *_resource) pruneRevisionHistory(
	ctx context.Context,
	logger logr.Logger,
	matchingRevisionName string,
	controllerRevisions []appsv1.ControllerRevision,
	limit int,
) (int, error) {
	oldRevisions := make([]*appsv1.ControllerRevision, 0, len(controllerRevisions))
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		if controllerRevision.Name != matchingRevisionName {
			oldRevisions = append(oldRevisions, controllerRevision)
		}
	}

	excess := len(oldRevisions) - limit
	if excess <= 0 {
		return 0, nil
	}
	slices.SortFunc(oldRevisions, func(a, b *appsv1.ControllerRevision) int {
		if c := cmp.Compare(a.Revision, b.Revision); c != 0 {
			return c
		}
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	deleteTasks := make([]utils.Task, 0, excess)
	for _, controllerRevision := range oldRevisions[:excess] {
		deleteTasks = append(deleteTasks, utils.Task{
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
	return len(runResult.SuccessfulTasks), runResult.GetAggregatedError()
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
