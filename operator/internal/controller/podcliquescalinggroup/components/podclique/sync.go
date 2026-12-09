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
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsgexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliquescalinggroup/expectations"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type syncSnapshot struct {
	pcs                            *grovecorev1beta1.PodCliqueSet
	pcsg                           *grovecorev1beta1.PodCliqueScalingGroup
	pcsgConfig                     *grovecorev1beta1.PodCliqueScalingGroupConfig
	pcsReplicaIndex                int
	pgm                            *grovecorev1beta1.PodGangMap
	existingPCLQs                  []grovecorev1beta1.PodClique
	existingPCLQNameSet            sets.Set[string]
	expectationsStoreKey           string
	expectedPCLQFQNsPerPCSGReplica map[int][]string
	expectedPCLQPodTemplateHashMap map[string]string
	// latestRevision is spec.template. New members, and members of a PodCliqueSet replica that is not preserved,
	// are built from it.
	latestRevision memberRevision
	// templatesByRevision holds the templates of the revisions on the existing members.
	templatesByRevision map[string]*grovecorev1beta1.PodCliqueSetTemplateSpec
}

// memberRevision is a PodCliqueSet revision that member PodCliques are built from.
type memberRevision struct {
	// name is the ControllerRevision name. It is empty while the PodCliqueSet has no revision.
	name string
	// pcsTemplate is the PodCliqueSet template of the revision.
	pcsTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec
	// generationHash is the PodCliqueSet generation of members built from the revision.
	generationHash string
	// hashByClique is the pod template hash of the members of each clique built from the revision.
	hashByClique map[string]string
}

// targetRevisionForMember returns the revision a member PodClique is built from.
//   - A preserved member keeps its spec and hash. Its labels and annotations come from the revision it was built
//     from. When that revision no longer exists, componentutils.ErrPreservedRevisionNotFound is returned and the
//     member is left unchanged.
//   - Every other member is built from spec.template.
func (ss *syncSnapshot) targetRevisionForMember(pclq *grovecorev1beta1.PodClique, preserveRevision bool) (memberRevision, error) {
	latest := ss.latestRevision
	if !preserveRevision {
		return latest, nil
	}
	pcsRevision := componentutils.PreservedPodCliqueRevision(pclq)
	if pcsTemplate, ok := ss.templatesByRevision[pcsRevision]; ok {
		return memberRevision{name: pcsRevision, pcsTemplate: pcsTemplate, generationHash: latest.generationHash, hashByClique: latest.hashByClique}, nil
	}
	if pcsRevision != "" && pcsRevision != latest.name {
		return memberRevision{}, fmt.Errorf("%w: ControllerRevision %s of PodClique %v", componentutils.ErrPreservedRevisionNotFound, pcsRevision, client.ObjectKeyFromObject(pclq))
	}
	return latest, nil
}

// podTemplateHash returns the pod template hash of members of the clique built from the revision.
func (m memberRevision) podTemplateHash(cliqueTemplate *grovecorev1beta1.PodCliqueTemplateSpec) string {
	if hash, ok := m.hashByClique[cliqueTemplate.Name]; ok {
		return hash
	}
	return componentutils.ComputePCLQPodTemplateHash(cliqueTemplate, m.pcsTemplate.PriorityClassName)
}

// resolveMemberRevisions fills the revisions that member PodCliques are built from, see targetRevisionForMember, and
// the expected pod template hash of each member PodClique in expectedPCLQPodTemplateHashMap. ControllerRevisions
// owned by the PodCliqueSet are listed once and shared across hash resolution and preserved member template decoding.
func (r _resource) resolveMemberRevisions(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	pcs, pcsg := ss.pcs, ss.pcsg
	controllerRevisions, err := controllerrevision.ListOwned(ctx, r.client, pcs)
	if err != nil {
		return groveerr.WrapError(err, errCodeResolveMemberRevision, component.OperationSync,
			fmt.Sprintf("failed to list ControllerRevisions for PodCliqueScalingGroup %v", client.ObjectKeyFromObject(pcsg)))
	}
	hashResolution, err := componentutils.ResolvePCSGPodTemplateHashes(controllerRevisions, &pcs.Spec.Template, pcsg, ss.existingPCLQs)
	if err != nil {
		return groveerr.WrapError(err, errCodeResolveMemberRevision, component.OperationSync,
			fmt.Sprintf("failed to resolve the pod template hashes of members for PodCliqueScalingGroup %v", client.ObjectKeyFromObject(pcsg)))
	}
	if len(hashResolution.HistoryUnavailableCliques) > 0 {
		logger.Info("ControllerRevision history unavailable while resolving member pod template hashes; falling back to freshly computed hashes",
			"podCliqueScalingGroup", client.ObjectKeyFromObject(pcsg), "cliques", hashResolution.HistoryUnavailableCliques)
	}
	ss.latestRevision = memberRevision{
		name:           pcs.Status.UpdateRevision,
		pcsTemplate:    &pcs.Spec.Template,
		generationHash: *pcs.Status.CurrentGenerationHash,
		hashByClique:   hashResolution.HashByClique,
	}
	ss.expectedPCLQPodTemplateHashMap = componentutils.GetPCLQTemplateHashes(pcsg, hashResolution.HashByClique)

	ss.templatesByRevision = make(map[string]*grovecorev1beta1.PodCliqueSetTemplateSpec)
	for i := range ss.existingPCLQs {
		pcsRevision := componentutils.PreservedPodCliqueRevision(&ss.existingPCLQs[i])
		if pcsRevision == "" {
			continue
		}
		if _, ok := ss.templatesByRevision[pcsRevision]; ok {
			continue
		}
		matchedRevision := controllerrevision.FindByName(controllerRevisions, pcsRevision)
		// A missing revision is reported for each preserved member that was built from it, see
		// targetRevisionForMember.
		if matchedRevision == nil {
			continue
		}
		pcsTemplate, err := controllerrevision.Template(matchedRevision)
		if err != nil {
			return groveerr.WrapError(err, errCodeResolveMemberRevision, component.OperationSync,
				fmt.Sprintf("failed to decode ControllerRevision %s for PodCliqueScalingGroup %v", pcsRevision, client.ObjectKeyFromObject(pcsg)))
		}
		ss.templatesByRevision[pcsRevision] = pcsTemplate
	}
	return nil
}

// relabelUnchangedPCLQs sets the revision label to UpdateRevision, and the materialized-generation label to
// CurrentGenerationHash, on this PCSG's member PodCliques whose pod-template hash already matches the target hash.
// Only these two labels are changed. PodClique specs and existing Pods are left unchanged. Terminating member
// PodCliques are skipped. The PodClique controller advances its applied-generation status once it observes the
// materialized-generation label, so the update completes for these members without replacing their Pods.
// It does nothing if the owning PCS replica must retain its previous revision.
func (r _resource) relabelUnchangedPCLQs(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	target := ss.latestRevision
	if target.name == "" || componentutils.ShouldPreservePCSReplicaRevision(ss.pcs, ss.pcsReplicaIndex) {
		return nil
	}
	for i := range ss.existingPCLQs {
		pclq := &ss.existingPCLQs[i]
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) ||
			(pclq.Labels[apicommon.LabelPodCliqueSetRevision] == target.name &&
				pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] == target.generationHash) {
			continue
		}
		expectedPodTemplateHash, ok := ss.expectedPCLQPodTemplateHashMap[pclq.Name]
		if !ok || pclq.Labels[apicommon.LabelPodTemplateHash] != expectedPodTemplateHash {
			continue
		}
		patch := client.MergeFrom(pclq.DeepCopy())
		if pclq.Labels == nil {
			pclq.Labels = map[string]string{}
		}
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = target.name
		componentutils.SetMaterializedPCSGenerationHash(&pclq.ObjectMeta, target.generationHash)
		if err := r.client.Patch(ctx, pclq, patch); err != nil {
			return groveerr.WrapError(err, errCodeRelabelPodClique, component.OperationSync,
				fmt.Sprintf("failed to move PodClique %v to the update revision", client.ObjectKeyFromObject(pclq)))
		}
		logger.V(1).Info("Moved PodClique to the update revision without replacing its Pods", "pclq", client.ObjectKeyFromObject(pclq),
			"revision", target.name, "generationHash", target.generationHash)
	}
	return nil
}

// prepareSyncContext creates and initializes the synchronization context with all necessary data for PCSG reconciliation
func (r _resource) prepareSyncContext(ctx context.Context, logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup) (*syncSnapshot, error) {
	var (
		syncSnap = &syncSnapshot{
			pcsg: pcsg,
		}
		err error
	)

	// The expectations store key is the same for the whole PodCliqueScalingGroup, so build it once here.
	// Failing to build it means disrupted replicas cannot be recorded as unavailable, which would make
	// MaxUnavailable accounting non-deterministic, so abort the reconcile.
	syncSnap.expectationsStoreKey, err = pcsgexpectations.PCSGScopedExpectationsStoreKey(pcsg.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(err,
			errCodeCreatePCSGExpectationsStoreKey,
			component.OperationSync,
			fmt.Sprintf("failed to build expectations store key for PodCliqueScalingGroup %v", client.ObjectKeyFromObject(pcsg)))
	}

	// get the PodCliqueSet
	syncSnap.pcs, err = componentutils.GetPodCliqueSet(ctx, r.client, pcsg.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(err,
			errCodeGetPodCliqueSet,
			component.OperationSync,
			fmt.Sprintf("failed to get owner PodCliqueSet for PodCliqueScalingGroup %s", client.ObjectKeyFromObject(pcsg)),
		)
	}

	if syncSnap.pcs.Status.CurrentGenerationHash == nil {
		return nil, groveerr.NewRequeueAfter(component.OperationSync,
			"waiting for PCS generation initialization", constants.InformerCacheSyncRetryInterval)
	}

	// Resolve PCS replica index and matching PCSG config for resource sharing
	syncSnap.pcsReplicaIndex, err = getPCSReplicaFromPCSG(pcsg)
	if err != nil {
		return nil, err
	}
	syncSnap.pcsgConfig = resourceclaim.FindPCSGConfig(syncSnap.pcs, pcsg, syncSnap.pcsReplicaIndex)

	// The PodGangMap for this PCS replica is the authority for PodGang names. It is created by the
	// PodGangMap component of the PodCliqueSet reconciler before any PodClique is created, so it is
	// expected to exist; a missing PodGangMap is requeued rather than resolved to a legacy name.
	syncSnap.pgm, err = componentutils.GetPodGangMap(ctx, r.client, client.ObjectKeyFromObject(syncSnap.pcs), syncSnap.pcsReplicaIndex)
	if err != nil {
		return nil, groveerr.WrapError(err,
			errCodeGetPodGangMap,
			component.OperationSync,
			fmt.Sprintf("failed to get PodGangMap for PCS: %v, PCS replica Index: %d", client.ObjectKeyFromObject(syncSnap.pcs), syncSnap.pcsReplicaIndex),
		)
	}

	// compute the expected state and get existing state.
	syncSnap.expectedPCLQFQNsPerPCSGReplica = getExpectedPodCliqueFQNsByPCSGReplica(pcsg)
	syncSnap.existingPCLQs, err = r.getExistingPCLQs(ctx, pcsg)
	if err != nil {
		return nil, err
	}
	syncSnap.existingPCLQNameSet = componentutils.PodCliqueNameSet(syncSnap.existingPCLQs)

	// pre-compute the revisions and expected PodTemplateHash for each PCLQ
	if err = r.resolveMemberRevisions(ctx, logger, syncSnap); err != nil {
		return nil, err
	}

	return syncSnap, nil
}

// runSyncFlow executes the main synchronization logic for PodCliqueScalingGroup including replica management and updates
func (r _resource) runSyncFlow(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	// Segment MinAvailable-breached replicas from the PodCliques observed at the start of this reconcile:
	// those past TerminationDelay are gang-terminated, those still within it trigger a requeue. Computed
	// here rather than stored on the snapshot since it is used only within this flow.
	pcsgIndicesToTerminate, pcsgIndicesToRequeue, err := getMinAvailableBreachedPCSGIndices(logger, ss.existingPCLQs, ss.pcs.Spec.Template.TerminationDelay.Duration)
	if err != nil {
		return err
	}

	// Ensure PCSG-level ResourceClaims before creating any PodCliques
	if err := r.ensurePCSGResourceClaims(ctx, ss); err != nil {
		return err
	}

	// If there are excess PodCliques than expected, delete the ones that are no longer expected but existing.
	// This can happen when PCSG replicas have been scaled-in.
	if err := r.triggerDeletionOfExcessPCSGReplicas(ctx, logger, ss); err != nil {
		return err
	}
	if err := r.syncPCSGPodIndexOffsets(ctx, ss); err != nil {
		return err
	}
	// Create or update the expected PodCliques as per the PodCliqueScalingGroup configurations defined in the PodCliqueSet.
	if err := r.reconcileExpectedPodCliques(ctx, logger, ss); err != nil {
		return err
	}

	// While an update is in progress, drive it per the update strategy. Otherwise check for a possibility
	// of gang termination and execute it only if the pcsg.spec.minAvailable is not breached.
	if componentutils.IsPCSGUpdateInProgress(ss.pcsg) {
		if err := r.reconcileInProgressUpdate(ctx, logger, ss); err != nil {
			return err
		}
	} else if err := r.processMinAvailableBreachedPCSGReplicas(ctx, logger, ss, pcsgIndicesToTerminate, pcsgIndicesToRequeue); err != nil {
		if errors.Is(err, errPCCGMinAvailableBreached) {
			logger.Info("Skipping further reconciliation as MinAvailable for the PCSG has been breached. This can potentially trigger PCS replica deletion.")
			return nil
		}
		return err
	}

	// If there are any PCSG replicas which have minAvailableBreached but the terminationDelay has not yet expired, then
	// requeue the event after a fixed delay.
	if len(pcsgIndicesToRequeue) > 0 {
		return groveerr.NewRequeueAfter(
			component.OperationSync,
			"Requeuing to re-process PCLQs that have breached MinAvailable but not crossed TerminationDelay",
			constants.ComponentSyncRetryInterval,
		)
	}
	return nil
}

// reconcileExpectedPodCliques materializes the PodCliqueScalingGroup's member PodCliques. OnDelete updates
// existing PodCliques in place with createOrUpdatePCLQs. RollingRecreate and Coherent only create missing
// PodCliques with createExpectedPCLQs, since their rolls replace whole replicas rather than mutate a
// PodClique in place. They move a member whose pod template is unchanged to UpdateRevision first.
func (r _resource) reconcileExpectedPodCliques(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	if !componentutils.IsRollingUpdateStrategy(ss.pcs) {
		return r.createOrUpdatePCLQs(ctx, logger, ss)
	}
	if err := r.relabelUnchangedPCLQs(ctx, logger, ss); err != nil {
		return err
	}
	return r.createExpectedPCLQs(ctx, logger, ss)
}

// reconcileInProgressUpdate drives an in-progress update of the PodCliqueScalingGroup per the update
// strategy. Under Coherent the PodGangMap orchestrates the roll and is the single authority for what moves
// and when, so this reconciler is a pure executor that realizes the committed placement and marks the
// update ended once every replica has converged. It never runs the hash driven processPendingUpdates
// cadence, which would replace replicas on its own schedule disjoint from the PodGangMap. Under
// RollingRecreate the reconciler paces its own hash driven replacement.
func (r _resource) reconcileInProgressUpdate(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	if err := requeueIfPCSGUpdateTargetIsStale(ss); err != nil {
		return err
	}

	if componentutils.IsCoherentUpdateInProgress(ss.pcs) {
		if err := r.reconcileReplicasToCommittedPodGangs(ctx, logger, ss); err != nil {
			return err
		}
		return r.markCoherentUpdateEndIfConverged(ctx, logger, ss)
	}
	if componentutils.IsRollingUpdateStrategy(ss.pcs) {
		return r.processPendingUpdates(ctx, logger, ss)
	}
	return nil
}

// requeueIfPCSGUpdateTargetIsStale delays RollingRecreate and Coherent processing when the PCSG update
// target differs from the current PCS generation. A new PCS revision replaces the PCS update progress
// immediately, while PCSG processUpdate can reset the child target only after the PCS selects this PCSG's
// replica in UpdateProgress.CurrentlyUpdating. Requeueing gives processUpdate another opportunity to perform
// that reset and prevents the superseded PCSG update from replacing replicas or being marked complete against
// the new PCS template in the meantime.
func requeueIfPCSGUpdateTargetIsStale(ss *syncSnapshot) error {
	updateTarget := ss.pcsg.Status.UpdateProgress.PodCliqueSetGenerationHash
	currentTarget := *ss.pcs.Status.CurrentGenerationHash
	if updateTarget == currentTarget {
		return nil
	}

	return groveerr.NewContinueReconcileAndRequeue(
		component.OperationSync,
		fmt.Sprintf("PodCliqueScalingGroup update target %q is stale; current PodCliqueSet generation is %q", updateTarget, currentTarget),
	)
}

// syncPCSGPodIndexOffsets reconciles internal offsets on existing PodCliques without recreating them.
func (r _resource) syncPCSGPodIndexOffsets(ctx context.Context, ss *syncSnapshot) error {
	for i := range ss.existingPCLQs {
		pclq := &ss.existingPCLQs[i]
		pcsgReplicaIndexValue, ok := pclq.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex]
		if !ok {
			return groveerr.New(
				errCodeSyncPCSGPodIndexOffsets,
				component.OperationSync,
				fmt.Sprintf("PodClique %v is missing required label %q", client.ObjectKeyFromObject(pclq), apicommon.LabelPodCliqueScalingGroupReplicaIndex),
			)
		}
		pcsgReplicaIndex, err := strconv.Atoi(pcsgReplicaIndexValue)
		if err != nil {
			return groveerr.WrapError(
				err,
				errCodeSyncPCSGPodIndexOffsets,
				component.OperationSync,
				fmt.Sprintf("PodClique %v has invalid %s value %q", client.ObjectKeyFromObject(pclq), apicommon.LabelPodCliqueScalingGroupReplicaIndex, pcsgReplicaIndexValue),
			)
		}
		cliqueName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
		if err != nil {
			return groveerr.WrapError(err, errCodeSyncPCSGPodIndexOffsets, component.OperationSync, "failed to get PodClique name")
		}
		offset, err := getPCSGPodIndexOffset(ss, pcsgReplicaIndex, cliqueName)
		if err != nil {
			return groveerr.WrapError(err, errCodeSyncPCSGPodIndexOffsets, component.OperationSync, "failed to compute PodCliqueScalingGroup pod index offset")
		}
		expectedValue := strconv.Itoa(offset)
		if pclq.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset] == expectedValue {
			continue
		}

		pclqBeforePatch := pclq.DeepCopy()
		if pclq.Annotations == nil {
			pclq.Annotations = make(map[string]string)
		}
		pclq.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset] = expectedValue
		if err = r.client.Patch(ctx, pclq, client.MergeFrom(pclqBeforePatch)); err != nil {
			return groveerr.WrapError(
				err,
				errCodeSyncPCSGPodIndexOffsets,
				component.OperationSync,
				fmt.Sprintf("failed to update PodCliqueScalingGroup pod index offset on PodClique %v", client.ObjectKeyFromObject(pclq)),
			)
		}
	}
	return nil
}

// getPCSGPodIndexOffset computes a member PodClique's offset from the current sizes in one PCSG replica.
func getPCSGPodIndexOffset(ss *syncSnapshot, pcsgReplicaIndex int, cliqueName string) (int, error) {
	offset := 0
	for _, memberCliqueName := range ss.pcsg.Spec.CliqueNames {
		if memberCliqueName == cliqueName {
			return offset, nil
		}

		replicas := int32(0)
		pclqName := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: ss.pcsg.Name, Replica: pcsgReplicaIndex}, memberCliqueName)
		if existingPCLQ, ok := lo.Find(ss.existingPCLQs, func(pclq grovecorev1beta1.PodClique) bool {
			return pclq.Name == pclqName
		}); ok {
			replicas = existingPCLQ.Spec.Replicas
		} else if template := componentutils.FindPodCliqueTemplateSpecByName(&ss.pcs.Spec.Template, memberCliqueName); template != nil {
			replicas = template.Spec.Replicas
		} else {
			return 0, fmt.Errorf("PodClique template %q not found in PodCliqueSet %q", memberCliqueName, ss.pcs.Name)
		}
		offset += int(replicas)
	}
	return 0, fmt.Errorf("PodClique %q is not a member of PodCliqueScalingGroup %q", cliqueName, ss.pcsg.Name)
}

// triggerDeletionOfExcessPCSGReplicas removes PCSG replicas that exceed the desired replica count due to scale-down
func (r _resource) triggerDeletionOfExcessPCSGReplicas(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	existingPCSGReplicas := getExistingNonTerminatingPCSGReplicas(ss.existingPCLQs)
	// Check if the number of existing PodCliques is greater than expected, if so, we need to delete the extra ones.
	diff := existingPCSGReplicas - int(ss.pcsg.Spec.Replicas)
	if diff > 0 {
		pcsgObjectKey := client.ObjectKeyFromObject(ss.pcsg)
		logger.Info("Found more PodCliques than expected, triggering deletion of excess PodCliques", "expected", int(ss.pcsg.Spec.Replicas), "existing", existingPCSGReplicas, "diff", diff)
		reason := "Delete excess PodCliqueScalingGroup replicas"
		replicaIndicesToDelete := computePCSGReplicasToDelete(existingPCSGReplicas, int(ss.pcsg.Spec.Replicas))
		deletionTasks, err := r.createDeleteTasks(logger, ss, replicaIndicesToDelete, reason)
		if err != nil {
			return err
		}
		if err := r.triggerDeletionOfPodCliques(ctx, logger, pcsgObjectKey, deletionTasks); err != nil {
			return err
		}

		return ss.refreshExistingPCLQs(ss.pcsg)
	}
	return nil
}

// getExistingNonTerminatingPCSGReplicas counts the number of unique PCSG replica indices from non-terminating PodCliques
func getExistingNonTerminatingPCSGReplicas(existingPCLQs []grovecorev1beta1.PodClique) int {
	existingIndices := make([]string, 0, len(existingPCLQs))
	for _, pclq := range existingPCLQs {
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			continue
		}
		pcsgReplicaIndex, ok := pclq.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex]
		if !ok {
			continue
		}
		existingIndices = append(existingIndices, pcsgReplicaIndex)
	}
	return len(lo.Uniq(existingIndices))
}

// computePCSGReplicasToDelete generates the replica indices that should be deleted when scaling down
func computePCSGReplicasToDelete(existingReplicas, expectedReplicas int) []string {
	indices := make([]string, 0, existingReplicas-expectedReplicas)
	for i := expectedReplicas; i < existingReplicas; i++ {
		indices = append(indices, strconv.Itoa(i))
	}
	return indices
}

// createExpectedPCLQs creates any missing PodCliques needed to satisfy the desired PCSG replica configuration
func (r _resource) createExpectedPCLQs(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	var tasks []utils.Task
	for pcsgReplicaIndex, expectedPCLQNames := range ss.expectedPCLQFQNsPerPCSGReplica {
		for _, pclqFQN := range expectedPCLQNames {
			if ss.existingPCLQNameSet.Has(pclqFQN) {
				continue
			}
			pclqObjectKey := client.ObjectKey{
				Name:      pclqFQN,
				Namespace: ss.pcsg.Namespace,
			}
			createTask := utils.Task{
				Name: fmt.Sprintf("CreatePodClique-%s", pclqObjectKey),
				Fn: func(ctx context.Context) error {
					return r.doCreate(ctx, logger, ss, pcsgReplicaIndex, pclqObjectKey)
				},
			}
			tasks = append(tasks, createTask)
		}
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeCreatePodCliques,
			component.OperationSync,
			fmt.Sprintf("Error Create of PodCliques for PodCliqueScalingGroup: %v, run summary: %s", client.ObjectKeyFromObject(ss.pcsg), runResult.GetSummary()),
		)
	}
	return nil
}

// createOrUpdatePCLQs creates or updates all expected PodCliques for the PodCliqueScalingGroup.
// This is used for the OnDelete update strategy where changes are applied in place rather than through recreation.
func (r _resource) createOrUpdatePCLQs(ctx context.Context, logger logr.Logger, ss *syncSnapshot) error {
	var tasks []utils.Task
	for pcsgReplicaIndex, expectedPCLQNames := range ss.expectedPCLQFQNsPerPCSGReplica {
		for _, pclqFQN := range expectedPCLQNames {
			pclqObjectKey := client.ObjectKey{
				Name:      pclqFQN,
				Namespace: ss.pcsg.Namespace,
			}
			pclqExists := ss.existingPCLQNameSet.Has(pclqFQN)
			createOrUpdateTask := utils.Task{
				Name: fmt.Sprintf("CreateOrUpdatePodClique-%s", pclqObjectKey),
				Fn: func(ctx context.Context) error {
					return r.doCreateOrUpdate(ctx, logger, ss, pcsgReplicaIndex, pclqObjectKey, pclqExists)
				},
			}
			tasks = append(tasks, createOrUpdateTask)
		}
	}
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return groveerr.WrapError(runResult.GetAggregatedError(),
			errCodeCreateOrUpdatePodCliques,
			component.OperationSync,
			fmt.Sprintf("Error CreateOrUpdate of PodCliques for PodCliqueScalingGroup: %v, run summary: %s", client.ObjectKeyFromObject(ss.pcsg), runResult.GetSummary()),
		)
	}
	return nil
}

// processMinAvailableBreachedPCSGReplicas handles gang termination of PCSG replicas that have breached minimum availability requirements
func (r _resource) processMinAvailableBreachedPCSGReplicas(ctx context.Context, logger logr.Logger, ss *syncSnapshot, pcsgIndicesToTerminate, pcsgIndicesToRequeue []string) error {
	// If pcsg.spec.minAvailable is breached, then delegate the responsibility to the PodCliqueSet reconciler which after
	// termination delay terminate the PodCliqueSet replica. No further processing is required to be done here.
	minAvailableBreachedPCSGReplicas := len(pcsgIndicesToTerminate) + len(pcsgIndicesToRequeue)
	if int(ss.pcsg.Spec.Replicas)-minAvailableBreachedPCSGReplicas < int(*ss.pcsg.Spec.MinAvailable) {
		return errPCCGMinAvailableBreached
	}
	// If pcsg.spec.minAvailable is not breached but if there is one more PCSG replica for which there is at least one PCLQ that has
	// its minAvailable breached for a duration > terminationDelay then gang terminate such PCSG replicas.
	if len(pcsgIndicesToTerminate) > 0 {
		logger.Info("Identified PodCliqueScalingGroup indices for gang termination", "indices", pcsgIndicesToTerminate)
		reason := fmt.Sprintf("Delete PodCliques %v for PodCliqueScalingGroup %v which have breached MinAvailable longer than TerminationDelay: %s", pcsgIndicesToTerminate, client.ObjectKeyFromObject(ss.pcsg), ss.pcs.Spec.Template.TerminationDelay.Duration)
		pclqGangTerminationTasks, err := r.createDeleteTasks(logger, ss, pcsgIndicesToTerminate, reason)
		if err != nil {
			return err
		}
		if err := r.triggerDeletionOfPodCliques(ctx, logger, client.ObjectKeyFromObject(ss.pcsg), pclqGangTerminationTasks); err != nil {
			return err
		}
		return groveerr.NewRequeueAfter(
			component.OperationSync,
			fmt.Sprintf("Requeuing post gang termination of PodCliqueScalingGroup replicas: %v", pclqGangTerminationTasks),
			constants.ComponentSyncRetryInterval,
		)
	}
	return nil
}

// getMinAvailableBreachedPCSGIndices categorizes PCSG replicas based on MinAvailable breach status and termination delay
func getMinAvailableBreachedPCSGIndices(logger logr.Logger, existingPCLQs []grovecorev1beta1.PodClique, terminationDelay time.Duration) (pcsgIndicesToTerminate []string, pcsgIndicesToRequeue []string, err error) {
	now := time.Now()
	// group existing PCLQs by PCSG replica index. These are PCLQs that belong to one replica of PCSG.
	pcsgReplicaIndexPCLQs, err := componentutils.GroupPCLQsByPCSGReplicaIndex(existingPCLQs)
	if err != nil {
		return nil, nil, err
	}
	// For each PCSG replica check if minAvailable for any constituent PCLQ has been violated. Those PCSG replicas should be marked for termination.
	for pcsgReplicaIndex, pclqs := range pcsgReplicaIndexPCLQs {
		pclqNames, minWaitFor := componentutils.GetMinAvailableBreachedPCLQInfo(pclqs, terminationDelay, now)
		if len(pclqNames) > 0 {
			pcsgReplicaIndexStr := strconv.Itoa(pcsgReplicaIndex)
			logger.Info("minAvailable breached for PCLQs", "pcsgReplicaIndex", pcsgReplicaIndexStr, "pclqNames", pclqNames, "minWaitFor", minWaitFor)
			if minWaitFor <= 0 {
				pcsgIndicesToTerminate = append(pcsgIndicesToTerminate, pcsgReplicaIndexStr)
			} else {
				pcsgIndicesToRequeue = append(pcsgIndicesToRequeue, pcsgReplicaIndexStr)
			}
		}
	}
	return
}

// It returns a map with the key being the PCSG replica index and the value is the expected PCLQ FQNs for that replica. In addition
// it also returns the total number of expected PCLQs.
func getExpectedPodCliqueFQNsByPCSGReplica(pcsg *grovecorev1beta1.PodCliqueScalingGroup) map[int][]string {
	var (
		expectedPCLQFQNs = make(map[int][]string)
	)
	for pcsgReplicaIndex := range int(pcsg.Spec.Replicas) {
		pclqFQNs := lo.Map(pcsg.Spec.CliqueNames, func(cliqueName string, _ int) string {
			return apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{
				Name:    pcsg.Name,
				Replica: pcsgReplicaIndex,
			}, cliqueName)
		})
		expectedPCLQFQNs[pcsgReplicaIndex] = pclqFQNs
	}
	return expectedPCLQFQNs
}

// getExistingPCLQs retrieves all PodCliques owned by the specified PodCliqueScalingGroup
func (r _resource) getExistingPCLQs(ctx context.Context, pcsg *grovecorev1beta1.PodCliqueScalingGroup) ([]grovecorev1beta1.PodClique, error) {
	existingPCLQs, err := componentutils.GetPCLQsByOwner(ctx, r.client, pcsg.ObjectMeta, getPodCliqueSelectorLabels(pcsg.ObjectMeta))
	if err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodCliquesForPCSG,
			component.OperationSync,
			fmt.Sprintf("Unable to fetch existing PodCliques for PodCliqueScalingGroup: %v", client.ObjectKeyFromObject(pcsg)),
		)
	}
	return existingPCLQs, nil
}

// refreshExistingPCLQs removes all the excess PCLQs that belong to any PCSG replica > expectedPCSGReplicas.
// After every successful delete operation of PCSG replica(s), this method will be called to ensure that further processing
// operates on a consistent state of existing PCLQs.
// NOTE: We will be adding expectations usage in this components as well. Then all deletions will be captured
// as expectations and after every deletion of PCSG we will re-queued.
// refreshExistingPCLQs updates the sync context to remove PodCliques belonging to deleted PCSG replicas
func (ss *syncSnapshot) refreshExistingPCLQs(pcsg *grovecorev1beta1.PodCliqueScalingGroup) error {
	revisedExistingPCLQs := make([]grovecorev1beta1.PodClique, 0, len(ss.existingPCLQs))
	for _, pclq := range ss.existingPCLQs {
		pcsgReplicaIndexStr, ok := pclq.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex]
		if !ok {
			continue
		}
		pcsgReplicaIndex, err := strconv.Atoi(pcsgReplicaIndexStr)
		if err != nil {
			return groveerr.WrapError(err,
				errCodeParsePodCliqueScalingGroupReplicaIndex,
				component.OperationSync,
				fmt.Sprintf("invalid pcsg replica index label value found on PodClique: %v", client.ObjectKeyFromObject(&pclq)),
			)
		}
		if pcsgReplicaIndex < int(pcsg.Spec.Replicas) {
			revisedExistingPCLQs = append(revisedExistingPCLQs, pclq)
		}
	}
	ss.existingPCLQs = revisedExistingPCLQs
	ss.existingPCLQNameSet = componentutils.PodCliqueNameSet(revisedExistingPCLQs)
	return nil
}

// ensurePCSGResourceClaims creates PCSG-level AllReplicas and PerReplica ResourceClaims and cleans up stale PerReplica
// ResourceClaims from previous scale-in operations.
func (r _resource) ensurePCSGResourceClaims(ctx context.Context, ss *syncSnapshot) error {
	if ss.pcsgConfig == nil || len(ss.pcsgConfig.ResourceSharing) == 0 {
		return nil
	}
	resourceSharers := resourceclaim.ResourceSharersFromPCSG(ss.pcsgConfig.ResourceSharing)
	selectorLabels := resourceclaim.ResourceClaimLabels(ss.pcs.Name)
	selectorLabels[apicommon.LabelPodCliqueScalingGroup] = ss.pcsg.Name

	// claimLabels adds the PCS replica-index label when creating or updating desired claims. Cleanup must use
	// selectorLabels without that additional label. Stale claims created before this label was introduced may not have it,
	// and the ensure calls below do not update stale claims. Using claimLabels for cleanup would therefore skip those
	// claims instead of deleting them.
	claimLabels := maps.Clone(selectorLabels)
	claimLabels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(ss.pcsReplicaIndex)

	if err := r.ensurePCSGAllReplicasRCs(ctx, ss, resourceSharers, claimLabels); err != nil {
		return err
	}
	if err := r.ensurePCSGPerReplicaRCs(ctx, ss, resourceSharers, claimLabels); err != nil {
		return err
	}

	return resourceclaim.CleanupStalePerReplicaRCs(
		ctx, r.client,
		ss.pcsg.Namespace, selectorLabels,
		int(ss.pcsg.Spec.Replicas),
		apicommon.LabelPodCliqueScalingGroupReplicaIndex,
	)
}

func (r _resource) ensurePCSGAllReplicasRCs(ctx context.Context, ss *syncSnapshot, resourceSharers []resourceclaim.ResourceSharer, labels map[string]string) error {
	if err := resourceclaim.EnsureResourceClaims(
		ctx, r.client,
		ss.pcsg.Name, ss.pcsg.Namespace,
		resourceSharers,
		ss.pcs.Spec.Template.ResourceClaimTemplates,
		labels,
		ss.pcsg, r.scheme,
		nil,
	); err != nil {
		return groveerr.WrapError(err,
			errCodeSyncPCSGResourceClaim,
			component.OperationSync,
			fmt.Sprintf("Error ensuring PCSG-level AllReplicas ResourceClaims for %s", client.ObjectKeyFromObject(ss.pcsg)),
		)
	}
	return nil
}

func (r _resource) ensurePCSGPerReplicaRCs(ctx context.Context, ss *syncSnapshot, resourceSharers []resourceclaim.ResourceSharer, labels map[string]string) error {
	for pcsgReplicaIndex := range int(ss.pcsg.Spec.Replicas) {
		repIdx := pcsgReplicaIndex
		replicaLabels := maps.Clone(labels)
		replicaLabels[apicommon.LabelPodCliqueScalingGroupReplicaIndex] = strconv.Itoa(repIdx)
		if err := resourceclaim.EnsureResourceClaims(
			ctx, r.client,
			ss.pcsg.Name, ss.pcsg.Namespace,
			resourceSharers,
			ss.pcs.Spec.Template.ResourceClaimTemplates,
			replicaLabels,
			ss.pcsg, r.scheme,
			&repIdx,
		); err != nil {
			return groveerr.WrapError(err,
				errCodeSyncPCSGResourceClaim,
				component.OperationSync,
				fmt.Sprintf("Error ensuring PCSG-level PerReplica ResourceClaims for %s rep %d", client.ObjectKeyFromObject(ss.pcsg), pcsgReplicaIndex),
			)
		}
	}
	return nil
}
