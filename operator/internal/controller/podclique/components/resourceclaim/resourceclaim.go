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

package resourceclaim

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	errCodeListResourceClaims grovecorev1beta1.ErrorCode = "ERR_LIST_RESOURCE_CLAIMS"
	errCodeGetPCSReplicaIndex grovecorev1beta1.ErrorCode = "ERR_GET_PCS_REPLICA_INDEX"
	errSyncPCLQLevelRC        grovecorev1beta1.ErrorCode = "ERR_SYNC_PCLQ_RESOURCE_CLAIM"
	errDeletePCLQLevelRC      grovecorev1beta1.ErrorCode = "ERR_DELETE_PCLQ_RESOURCE_CLAIM"
)

var (
	_ component.Operator[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult] = (*_resource)(nil)
	_ component.PCSReplicaResourceObserver                                                     = (*_resource)(nil)
)

type _resource struct {
	client client.Client
	scheme *runtime.Scheme
}

// New creates a new ResourceClaim operator for managing PCLQ-level ResourceClaims.
func New(client client.Client, scheme *runtime.Scheme) component.Operator[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult] {
	return &_resource{
		client: client,
		scheme: scheme,
	}
}

// GetExistingResourceNames returns the names of PCLQ-level ResourceClaims
// by selecting on the grove.io/podclique label that Sync stamps on each RC.
func (r _resource) GetExistingResourceNames(ctx context.Context, _ logr.Logger, pclqObjMeta metav1.ObjectMeta) ([]string, error) {
	claimList := &resourcev1.ResourceClaimList{}
	if err := r.client.List(ctx,
		claimList,
		client.InNamespace(pclqObjMeta.Namespace),
		client.MatchingLabels(pclqResourceClaimLabels(pclqObjMeta)),
	); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, groveerr.WrapError(err,
			errSyncPCLQLevelRC,
			component.OperationGetExistingResourceNames,
			fmt.Sprintf("Error listing ResourceClaims for PCLQ %s", pclqObjMeta.Name),
		)
	}
	return k8sutils.FilterMapOwnedResourceNames(pclqObjMeta, claimList.Items), nil
}

// ReplicaIndicesWithRemainingResources returns requested PCS replica indices with
// remaining PCLQ-owned ResourceClaims, including terminating ResourceClaims.
// It uses a cached list and does not require the parent PodCliques to exist.
// Association uses the PCS name and replica index, conservatively including
// ResourceClaims whose PCS incarnation cannot be established.
func (r _resource) ReplicaIndicesWithRemainingResources(ctx context.Context, pcsObjectMeta metav1.ObjectMeta, pcsReplicaIndices []int) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	claimList := &resourcev1.ResourceClaimList{}
	if err := r.client.List(ctx, claimList,
		client.InNamespace(pcsObjectMeta.Namespace),
		client.MatchingLabels(resourceclaim.ResourceClaimLabels(pcsObjectMeta.Name)),
	); err != nil {
		return nil, groveerr.WrapError(
			err, errCodeListResourceClaims, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to list ResourceClaims for PodCliqueSet %v", k8sutils.GetObjectKeyFromObjectMeta(pcsObjectMeta)),
		)
	}

	return componentutils.CollectPCSReplicaIndicesWithRemainingResources(
		pcsReplicaIndices,
		claimList.Items,
		func(claim *resourcev1.ResourceClaim) (int, bool, error) {
			return getPCSReplicaIndexForPCLQOwnedResourceClaim(pcsObjectMeta.Name, claim)
		},
	)
}

// getPCSReplicaIndexForPCLQOwnedResourceClaim gets the PCS replica index only for
// ResourceClaims controlled by a Grove PodClique. Namespace and label filtering
// happen during listing. With a nil error, inScope indicates controller-scope
// membership, not requested-index membership. Invalid assignment metadata returns
// an error rather than excluding the ResourceClaim.
func getPCSReplicaIndexForPCLQOwnedResourceClaim(pcsName string, claim *resourcev1.ResourceClaim) (pcsReplicaIndex int, inScope bool, err error) {
	controller := metav1.GetControllerOf(claim)
	if controller == nil || controller.Kind != apiconstants.KindPodClique {
		return 0, false, nil
	}

	groupVersion, err := schema.ParseGroupVersion(controller.APIVersion)
	if err != nil || groupVersion.Group != grovecorev1beta1.SchemeGroupVersion.Group {
		return 0, false, nil //nolint:nilerr // Malformed controller API versions put the ResourceClaim outside this observer's scope.
	}

	pcsReplicaIndex, err = getPCSReplicaIndexForPCLQResourceClaim(pcsName, claim, controller.Name)
	if err != nil {
		return 0, false, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationObservePCSReplicaResources,
			fmt.Sprintf("failed to get PCS replica index from ResourceClaim %v", client.ObjectKeyFromObject(claim)),
		)
	}
	return pcsReplicaIndex, true, nil
}

// getPCSReplicaIndexForPCLQResourceClaim gets the PCS replica index from a
// PCLQ-owned ResourceClaim's metadata.
//
//   - A present PCS replica-index label is parsed directly.
//   - An absent label requires a matching PCLQ label and controllerName, with a
//     validated <PCS-name>-<PCS-replica-index>-<suffix> name.
//
// The suffix can identify a standalone clique or a PCSG member clique.
// Invalid metadata returns an error. Neither the ResourceClaim name nor a parent
// lookup is used to determine the PCS replica index.
func getPCSReplicaIndexForPCLQResourceClaim(pcsName string, claim *resourcev1.ResourceClaim, controllerName string) (int, error) {
	if _, exists := claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex]; exists {
		return k8sutils.GetPodCliqueSetReplicaIndex(claim.ObjectMeta)
	}

	pclqName := claim.Labels[apicommon.LabelPodClique]
	if pclqName == "" || pclqName != controllerName {
		return 0, fmt.Errorf("PCLQ label %q does not identify controller %q", pclqName, controllerName)
	}

	nameSuffix, hasPCSPrefix := strings.CutPrefix(pclqName, pcsName+"-")
	if !hasPCSPrefix {
		return 0, fmt.Errorf("PCLQ name %q does not have expected PCS name prefix %q", pclqName, pcsName+"-")
	}

	pcsReplicaIndexText, pclqNameSuffix, hasSeparator := strings.Cut(nameSuffix, "-")
	if !hasSeparator || pclqNameSuffix == "" {
		return 0, fmt.Errorf("PCLQ name %q does not contain a PCS replica index and name suffix", pclqName)
	}

	pcsReplicaIndex, err := strconv.Atoi(pcsReplicaIndexText)
	if err != nil {
		return 0, fmt.Errorf("invalid PCS replica index in PCLQ name %q: %w", pclqName, err)
	}
	if strconv.Itoa(pcsReplicaIndex) != pcsReplicaIndexText {
		return 0, fmt.Errorf("PCLQ name %q has non-canonical PCS replica index %q", pclqName, pcsReplicaIndexText)
	}
	if problems := k8svalidation.IsDNS1123Subdomain(pclqNameSuffix); len(problems) != 0 {
		return 0, fmt.Errorf("invalid PCLQ name suffix %q in PCLQ name %q: %s", pclqNameSuffix, pclqName, strings.Join(problems, ", "))
	}

	return pcsReplicaIndex, nil
}

// Sync creates or patches PCLQ-level ResourceClaims (AllReplicas + PerReplica)
// and cleans up stale PerReplica RCs from previous scale-in operations.
// The PodClique is the ownerReference target so that RCs are garbage-collected
// when the PCLQ is deleted.
// Desired ResourceClaims receive the PCS replica-index label; stale-resource
// cleanup remains compatible with older ResourceClaims that lack it.
func (r _resource) Sync(ctx context.Context, _ logr.Logger, pclq *grovecorev1beta1.PodClique, _ *component.EmptyState) (component.NoResult, error) {
	pcs, err := componentutils.GetPodCliqueSet(ctx, r.client, pclq.ObjectMeta)
	if err != nil {
		return component.NoResult{}, groveerr.WrapError(err,
			errSyncPCLQLevelRC,
			component.OperationSync,
			fmt.Sprintf("failed to get PCS for PCLQ %s", client.ObjectKeyFromObject(pclq)),
		)
	}

	cliqueName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
	if err != nil {
		return component.NoResult{}, groveerr.WrapError(err,
			errSyncPCLQLevelRC,
			component.OperationSync,
			fmt.Sprintf("failed to extract clique name from PCLQ %s", client.ObjectKeyFromObject(pclq)),
		)
	}
	pclqTemplateSpec := componentutils.FindPodCliqueTemplateSpecByName(pcs, cliqueName)
	if pclqTemplateSpec == nil || len(pclqTemplateSpec.ResourceSharing) == 0 {
		return component.NoResult{}, nil
	}
	pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
	if err != nil {
		return component.NoResult{}, groveerr.WrapError(
			err, errCodeGetPCSReplicaIndex, component.OperationSync,
			fmt.Sprintf("failed to get PCS replica index from PodClique %v", client.ObjectKeyFromObject(pclq)),
		)
	}

	resourceSharers := resourceclaim.ResourceSharersFromPCLQ(pclqTemplateSpec.ResourceSharing)
	selectorLabels := pclqResourceClaimLabels(pclq.ObjectMeta)

	// Add the PCS replica-index label when creating or updating desired ResourceClaims.
	// Cleanup must retain the old selector: stale ResourceClaims may lack this label,
	// and the ensure calls below do not update stale ResourceClaims.
	claimLabels := maps.Clone(selectorLabels)
	claimLabels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)
	currentReplicas := int(pclq.Spec.Replicas)

	if err := r.ensureAllReplicasRCs(ctx, pclq, pcs, resourceSharers, claimLabels); err != nil {
		return component.NoResult{}, err
	}
	if err := r.ensurePerReplicaRCs(ctx, pclq, pcs, resourceSharers, claimLabels, currentReplicas); err != nil {
		return component.NoResult{}, err
	}

	err = resourceclaim.CleanupStalePerReplicaRCs(
		ctx, r.client,
		pclq.Namespace, selectorLabels,
		currentReplicas,
		apicommon.LabelPodCliquePodIndex,
	)
	return component.NoResult{}, err
}

func (r _resource) ensureAllReplicasRCs(
	ctx context.Context,
	pclq *grovecorev1beta1.PodClique,
	pcs *grovecorev1beta1.PodCliqueSet,
	resourceSharers []resourceclaim.ResourceSharer,
	labels map[string]string,
) error {
	if err := resourceclaim.EnsureResourceClaims(
		ctx, r.client,
		pclq.Name, pclq.Namespace,
		resourceSharers,
		pcs.Spec.Template.ResourceClaimTemplates,
		labels,
		pclq, r.scheme,
		nil,
	); err != nil {
		return groveerr.WrapError(err,
			errSyncPCLQLevelRC,
			component.OperationSync,
			fmt.Sprintf("Error ensuring PCLQ AllReplicas RCs for %s", client.ObjectKeyFromObject(pclq)),
		)
	}
	return nil
}

func (r _resource) ensurePerReplicaRCs(
	ctx context.Context,
	pclq *grovecorev1beta1.PodClique,
	pcs *grovecorev1beta1.PodCliqueSet,
	resourceSharers []resourceclaim.ResourceSharer,
	labels map[string]string,
	currentReplicas int,
) error {
	for replicaIdx := range currentReplicas {
		idx := replicaIdx
		replicaLabels := maps.Clone(labels)
		replicaLabels[apicommon.LabelPodCliquePodIndex] = strconv.Itoa(idx)
		if err := resourceclaim.EnsureResourceClaims(
			ctx, r.client,
			pclq.Name, pclq.Namespace,
			resourceSharers,
			pcs.Spec.Template.ResourceClaimTemplates,
			replicaLabels,
			pclq, r.scheme,
			&idx,
		); err != nil {
			return groveerr.WrapError(err,
				errSyncPCLQLevelRC,
				component.OperationSync,
				fmt.Sprintf("Error ensuring PCLQ PerReplica RCs for %s rep %d", client.ObjectKeyFromObject(pclq), replicaIdx),
			)
		}
	}
	return nil
}

// pclqResourceClaimLabels returns the standard RC labels plus grove.io/podclique
// so that PCLQ-level RCs can be listed by a single label selector.
func pclqResourceClaimLabels(pclqObjMeta metav1.ObjectMeta) map[string]string {
	pcsName := componentutils.GetPodCliqueSetName(pclqObjMeta)
	labels := resourceclaim.ResourceClaimLabels(pcsName)
	labels[apicommon.LabelPodClique] = pclqObjMeta.Name
	return labels
}

// Delete explicitly deletes all PCLQ-level ResourceClaims owned by this PodClique.
// This is required because the PCLQ finalizer's verifyNoResourcesAwaitsCleanup
// blocks finalizer removal until all owned resources are gone; relying solely on
// GC would create a deadlock since GC only fires after the PCLQ is fully deleted.
func (r _resource) Delete(ctx context.Context, logger logr.Logger, pclqObjMeta metav1.ObjectMeta) error {
	labels := pclqResourceClaimLabels(pclqObjMeta)
	if err := r.client.DeleteAllOf(ctx, &resourcev1.ResourceClaim{},
		client.InNamespace(pclqObjMeta.Namespace),
		client.MatchingLabels(labels),
	); err != nil {
		if meta.IsNoMatchError(err) {
			logger.V(1).Info("ResourceClaim API not served by cluster, skipping delete", "namespace", pclqObjMeta.Namespace, "podClique", pclqObjMeta.Name, "err", err.Error())
			return nil
		}
		return groveerr.WrapError(err,
			errDeletePCLQLevelRC,
			component.OperationDelete,
			fmt.Sprintf("Error deleting PCLQ-level ResourceClaims for %s/%s", pclqObjMeta.Namespace, pclqObjMeta.Name),
		)
	}
	return nil
}
