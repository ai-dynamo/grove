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

package podgangmap

import (
	"context"
	"fmt"
	"strconv"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodeListPodGangMaps                   grovecorev1beta1.ErrorCode = "ERR_LIST_PODGANGMAPS"
	errCodeDeletePodGangMaps                 grovecorev1beta1.ErrorCode = "ERR_DELETE_PODGANGMAPS"
	errCodeCreateOrPatchPodGangMap           grovecorev1beta1.ErrorCode = "ERR_CREATE_OR_PATCH_PODGANGMAP"
	errCodeSetControllerReference            grovecorev1beta1.ErrorCode = "ERR_SET_CONTROLLER_REFERENCE"
	errCodeListPCLQs                         grovecorev1beta1.ErrorCode = "ERR_LIST_PCLQS"
	errCodeListPCSGs                         grovecorev1beta1.ErrorCode = "ERR_LIST_PCSGS"
	errCodeListPodGangs                      grovecorev1beta1.ErrorCode = "ERR_LIST_PODGANGS"
	errCodeGroupPodGangsByReplica            grovecorev1beta1.ErrorCode = "ERR_GROUP_PODGANGS_BY_REPLICA"
	errCodeInvalidEpoch                      grovecorev1beta1.ErrorCode = "ERR_INVALID_EPOCH"
	errCodeExtractPCSGName                   grovecorev1beta1.ErrorCode = "ERR_EXTRACT_PCSG_NAME"
	errCodeListPods                          grovecorev1beta1.ErrorCode = "ERR_LIST_PODS"
	errCodeGetPCSReplicaIndex                grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errCodeGroupPodGangMapsByPCSReplicaIndex grovecorev1beta1.ErrorCode = "ERR_GROUP_PODGANGMAPS_BY_PCS_REPLICA_INDEX"
)

var (
	_ component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                             = (*_resource)(nil)
)

type _resource struct {
	client        client.Client
	scheme        *runtime.Scheme
	clk           clock.Clock
	eventRecorder record.EventRecorder
}

// New creates a new instance of the PodGangMap component operator.
func New(cl client.Client, scheme *runtime.Scheme, recorder record.EventRecorder, clk clock.Clock) component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	return &_resource{
		client:        cl,
		scheme:        scheme,
		clk:           clk,
		eventRecorder: recorder,
	}
}

// GetExistingResourceNames returns the names of existing PodGangMap resources owned by the PodCliqueSet.
func (r _resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pcsObjMeta metav1.ObjectMeta) ([]string, error) {
	podGangMapList := &grovecorev1beta1.PodGangMapList{}
	if err := r.client.List(ctx,
		podGangMapList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getSelectorLabels(pcsObjMeta.Name)),
	); err != nil {
		return nil, groveerr.WrapError(err,
			errCodeListPodGangMaps,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing PodGangMap for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pcsObjMeta, podGangMapList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns the requested PCS replica indices
// that still have PodGangMaps controlled by the PCS. Terminating PodGangMaps count
// as remaining. Resources referenced by their entries are outside this scope.
func (r _resource) ReplicaIndicesWithRemainingResources(
	ctx context.Context,
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndices []int,
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	pgms, err := componentutils.ListPodGangMapsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(
			err,
			errCodeListPodGangMaps,
			component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list PodGangMaps for PodCliqueSet %v",
				client.ObjectKeyFromObject(pcs)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(pcsReplicaIndices, pgms, getPCSReplicaIndexForPodGangMap)
}

// getPCSReplicaIndexForPodGangMap resolves the PCS replica index of a PodGangMap
// already selected by namespace, labels, and PCS controller UID.
// Successful resolution returns inScope=true because it belongs to this
// observation scope; requested-index membership is checked by the collector.
func getPCSReplicaIndexForPodGangMap(pgm *grovecorev1beta1.PodGangMap) (pcsReplicaIndex int, inScope bool, err error) {
	pcsReplicaIndex, err = k8sutils.GetPodCliqueSetReplicaIndex(pgm.ObjectMeta)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from PodGangMap %v", client.ObjectKeyFromObject(pgm)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// Sync reconciles the PodGangMap for every PCS replica. It takes a snapshot once,
// authors the PodGangMap resources in the bootstrap and steady-state flows and
// cleans up PodGangMaps orphaned by a PCS replica scale-in.
func (r _resource) Sync(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
) (pcssync.Result, error) {
	logger.V(4).Info("Syncing PodGangMap resources")
	syncSnap, err := r.takeSnapshot(ctx, logger, pcs, state)
	if err != nil {
		return pcssync.Result{}, err
	}
	return r.runSyncFlow(ctx, syncSnap)
}

// Delete removes all PodGangMap resources owned by the PodCliqueSet.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pcsObjMeta metav1.ObjectMeta) error {
	logger.Info("Triggering deletion of PodGangMaps")
	if err := r.client.DeleteAllOf(ctx,
		&grovecorev1beta1.PodGangMap{},
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(getSelectorLabels(pcsObjMeta.Name)),
	); err != nil {
		return groveerr.WrapError(err,
			errCodeDeletePodGangMaps,
			component.OperationDelete,
			fmt.Sprintf("Error deleting PodGangMaps for PodCliqueSet: %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjMeta)),
		)
	}
	logger.Info("Deleted PodGangMaps")
	return nil
}

// getSelectorLabels returns labels for selecting all PodGangMaps of a PodCliqueSet.
func getSelectorLabels(pcsName string) map[string]string {
	return lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodGangMap,
		},
	)
}

// getLabels returns labels for a PodGangMap resource of a PCS replica.
func getLabels(pcsName string, replicaIndex int) map[string]string {
	return lo.Assign(
		getSelectorLabels(pcsName),
		map[string]string{
			apicommon.LabelAppNameKey:               fmt.Sprintf("%s-%d", pcsName, replicaIndex),
			apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(replicaIndex),
		},
	)
}

// buildResource configures the PodGangMap with the desired entries.
func (r _resource) buildResource(pgm *grovecorev1beta1.PodGangMap, pcs *grovecorev1beta1.PodCliqueSet, replicaIndex int, entries []grovecorev1beta1.PodGangEntry) error {
	if err := controllerutil.SetControllerReference(pcs, pgm, r.scheme); err != nil {
		return groveerr.WrapError(err,
			errCodeSetControllerReference,
			component.OperationSync,
			fmt.Sprintf("Error setting controller reference on PodGangMap %s", pgm.Name),
		)
	}
	pgm.Labels = getLabels(pcs.Name, replicaIndex)
	pgm.Spec.PodCliqueSetReplicaIndex = int32(replicaIndex)
	if err := sortEntriesByEpoch(entries); err != nil {
		return err
	}
	pgm.Spec.Entries = entries
	return nil
}

// emptyPodGangMap creates an empty PodGangMap with only metadata set.
func emptyPodGangMap(objKey client.ObjectKey) *grovecorev1beta1.PodGangMap {
	return &grovecorev1beta1.PodGangMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objKey.Name,
			Namespace: objKey.Namespace,
		},
	}
}
