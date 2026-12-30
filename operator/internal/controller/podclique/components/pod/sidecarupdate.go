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

package pod

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grove "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const sidecarProgress = "grove.io/sidecar-update-progress"

var sidecarDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type sidecarRequest struct {
	Clique    string    `json:"clique"`
	Container string    `json:"container"`
	Image     string    `json:"image"`
	PodUID    types.UID `json:"podUID"`
}

// Store the kubelet identities in the same write as the image. A new reconciler
// must not treat a stale Ready condition as proof that the new image is running.
type sidecarCheckpoint struct {
	Container     string
	OriginalImage string
	TargetImage   string
	PreviousID    string
	MainID        string
	MainRestarts  int32
}

func waitForSidecar(reason string) error {
	return groveerr.NewRequeueAfter(component.OperationSync, reason, constants.ComponentSyncRetryInterval)
}

// reconcileSidecarUpdate honors one explicit, post-drain authorization on a
// standalone OnDelete clique. It never initiates a delete or a gang transition.
func (r _resource) reconcileSidecarUpdate(ctx context.Context, ss *syncSnapshot) error {
	if !ss.isStandalonePCLQ || componentutils.ResolveUpdateStrategyType(ss.pcs) != grove.OnDeleteStrategy {
		return nil
	}
	var req sidecarRequest
	if raw := ss.pcs.Annotations[apiconstants.AnnotationSidecarUpdate]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			return fmt.Errorf("invalid sidecar update request: %w", err)
		}
		if req.Clique == "" || req.Container == "" || req.Image == "" || req.PodUID == "" {
			return fmt.Errorf("incomplete sidecar update request")
		}
	}

	// Finish observing an accepted write even after revocation or a UID change.
	// Only a request for the same Pod can authorize a rollback.
	var selected *v1.Pod
	var checkpoint *sidecarCheckpoint
	for _, pod := range ss.existingPCLQPods {
		if pod.UID == req.PodUID && checkpoint == nil {
			selected = pod
		}
		raw := pod.Annotations[sidecarProgress]
		if raw == "" {
			continue
		}
		if checkpoint != nil {
			return fmt.Errorf("multiple pending sidecar updates")
		}
		checkpoint = &sidecarCheckpoint{}
		if err := json.Unmarshal([]byte(raw), checkpoint); err != nil {
			return fmt.Errorf("invalid sidecar checkpoint: %w", err)
		}
		selected = pod
		if req.Clique != ss.cliqueName || req.PodUID != pod.UID {
			req = sidecarRequest{
				Clique: ss.cliqueName, PodUID: pod.UID,
				Container: checkpoint.Container, Image: checkpoint.TargetImage,
			}
		}
	}
	if req.Clique != ss.cliqueName {
		return nil
	}
	if selected == nil {
		return fmt.Errorf("authorized sidecar pod UID is no longer present")
	}
	if checkpoint == nil && selected.Labels[apicommon.LabelPodTemplateHash] == ss.expectedPodTemplateHash {
		return nil
	}
	if !metav1.IsControlledBy(ss.pclq, ss.pcs) || !metav1.IsControlledBy(selected, ss.pclq) {
		return fmt.Errorf("invalid sidecar update owner")
	}
	if ss.pcs.DeletionTimestamp != nil || ss.pclq.DeletionTimestamp != nil || selected.DeletionTimestamp != nil {
		return nil
	}
	if ss.pclq.Labels[apicommon.LabelPodTemplateHash] != ss.expectedPodTemplateHash {
		return waitForSidecar("waiting for the PodClique template")
	}
	return r.advanceSidecar(ctx, ss, selected, req, checkpoint)
}

func sidecarStatus(statuses []v1.ContainerStatus, name string) *v1.ContainerStatus {
	for i := range statuses {
		if statuses[i].Name == name {
			return &statuses[i]
		}
	}
	return nil
}

// A newer PCS authorization can reach the informer before a previous Pod
// write. Check both directly before changing an image, including on rollback.
func (r _resource) confirmSidecarWrite(ctx context.Context, ss *syncSnapshot, selected *v1.Pod) error {
	if ss.pcs.Spec.Replicas != 1 || ss.pclq.Spec.Replicas < 2 {
		return fmt.Errorf("sidecar update requires one PCS replica with redundant pods")
	}
	rollback := selected.Annotations[sidecarProgress] != ""
	if !rollback && ptr.Deref(ss.pclq.Spec.MinAvailable, ss.pclq.Spec.Replicas) >= ss.pclq.Spec.Replicas {
		return fmt.Errorf("no sidecar disruption budget")
	}

	live := &grove.PodCliqueSet{}
	if err := r.apiReader.Get(ctx, client.ObjectKeyFromObject(ss.pcs), live); err != nil {
		return err
	}
	if live.UID != ss.pcs.UID || live.Generation != ss.pcs.Generation || live.DeletionTimestamp != nil ||
		live.Annotations[apiconstants.AnnotationSidecarUpdate] != ss.pcs.Annotations[apiconstants.AnnotationSidecarUpdate] ||
		componentutils.IsPCSReplicaRecreationInProgress(live) {
		return waitForSidecar("waiting for the current sidecar authorization")
	}
	pods := &v1.PodList{}
	selector := client.MatchingLabels{apicommon.LabelPodClique: ss.pclq.Name}
	if err := r.apiReader.List(ctx, pods, client.InNamespace(ss.pclq.Namespace), selector); err != nil {
		return err
	}
	found := false
	for i := range pods.Items {
		p := &pods.Items[i]
		if !metav1.IsControlledBy(p, ss.pclq) || p.DeletionTimestamp != nil {
			return waitForSidecar("waiting for stable live membership")
		}
		if p.UID == selected.UID {
			found = p.ResourceVersion == selected.ResourceVersion
		} else if p.Annotations[sidecarProgress] != "" || (!rollback && !k8sutils.IsPodReady(p)) {
			return waitForSidecar("another live pod is unavailable or updating")
		}
	}
	if !found || len(pods.Items) != int(ss.pclq.Spec.Replicas) {
		return waitForSidecar("waiting for the current pod membership")
	}
	return nil
}

// sidecarIndex accepts only native sidecars whose restart cannot trigger a Pod restart.
func sidecarIndex(spec *v1.PodSpec, name string) (int, error) {
	if len(spec.Containers) != 1 {
		return 0, fmt.Errorf("expected one main container")
	}
	index := slices.IndexFunc(spec.InitContainers, func(c v1.Container) bool { return c.Name == name })
	if index < 0 {
		return 0, fmt.Errorf("missing init container %q", name)
	}
	c := spec.InitContainers[index]
	if ptr.Deref(c.RestartPolicy, "") != v1.ContainerRestartPolicyAlways || len(c.RestartPolicyRules) > 0 {
		return 0, fmt.Errorf("expected a restartable init container without restart rules")
	}
	return index, nil
}

// Reconstruct the previous template to rule out any other change hidden by
// advancing the Pod's hash, even if the API server defaulted the live Pod.
func (req sidecarRequest) validateTemplate(ss *syncSnapshot, pod *v1.Pod, original string) error {
	template := componentutils.FindPodCliqueTemplateSpecByName(ss.pcs, ss.cliqueName)
	if template == nil {
		return fmt.Errorf("missing template for clique %q", ss.cliqueName)
	}
	index, err := sidecarIndex(&template.Spec.PodSpec, req.Container)
	if err != nil {
		return err
	}
	if template.Spec.PodSpec.InitContainers[index].Image != req.Image {
		return fmt.Errorf("sidecar request does not match the desired template")
	}
	before := template.DeepCopy()
	before.Spec.PodSpec.InitContainers[index].Image = original
	if componentutils.ComputePCLQPodTemplateHash(before, ss.pcs.Spec.Template.PriorityClassName) != pod.Labels[apicommon.LabelPodTemplateHash] {
		return fmt.Errorf("old template differs beyond the requested sidecar image")
	}
	return nil
}

func (r _resource) advanceSidecar(ctx context.Context, ss *syncSnapshot, pod *v1.Pod, req sidecarRequest, state *sidecarCheckpoint) error {
	index, err := sidecarIndex(&pod.Spec, req.Container)
	if err != nil {
		return err
	}
	image := pod.Spec.InitContainers[index].Image
	main := sidecarStatus(pod.Status.ContainerStatuses, pod.Spec.Containers[0].Name)
	sidecar := sidecarStatus(pod.Status.InitContainerStatuses, req.Container)
	if main == nil || main.ContainerID == "" || main.State.Running == nil || sidecar == nil {
		return waitForSidecar("waiting for container identities")
	}

	if state == nil {
		if image == req.Image {
			return fmt.Errorf("sidecar image already changed without a checkpoint")
		}
		if sidecar.ContainerID == "" || sidecar.State.Running == nil || !sidecar.Ready || !k8sutils.IsPodReady(pod) {
			return waitForSidecar("waiting for a healthy source pod")
		}
		state = &sidecarCheckpoint{
			Container: req.Container, OriginalImage: image,
			MainID: main.ContainerID, MainRestarts: main.RestartCount,
		}
	} else {
		if state.MainID != main.ContainerID || state.MainRestarts != main.RestartCount {
			return fmt.Errorf("main container changed during update")
		}
		if state.Container != req.Container || state.TargetImage != image {
			return fmt.Errorf("sidecar changed outside the active update")
		}
		if image != req.Image && req.Image != state.OriginalImage {
			return fmt.Errorf("only rollback is allowed during an active sidecar update")
		}
	}
	if err := req.validateTemplate(ss, pod, state.OriginalImage); err != nil {
		return err
	}
	ref, digest, _ := strings.Cut(req.Image, "@")
	oldRef, oldDigest, _ := strings.Cut(state.OriginalImage, "@")
	if ref == "" || oldRef != ref || !sidecarDigest.MatchString(oldDigest) || !sidecarDigest.MatchString(digest) {
		return fmt.Errorf("expected a digest update of the same image reference")
	}

	if image == req.Image {
		if !main.Ready || !state.ready(pod, sidecar, digest) {
			return waitForSidecar("waiting for the expected sidecar digest and readiness")
		}
		next := pod.DeepCopy()
		next.Labels[apicommon.LabelPodTemplateHash] = ss.expectedPodTemplateHash
		delete(next.Annotations, sidecarProgress)
		return r.patchSidecar(ctx, pod, next)
	}

	if err := r.confirmSidecarWrite(ctx, ss, pod); err != nil {
		return err
	}
	state.TargetImage = req.Image
	state.PreviousID = sidecar.ContainerID
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	next := pod.DeepCopy()
	metav1.SetMetaDataAnnotation(&next.ObjectMeta, sidecarProgress, string(encoded))
	next.Spec.InitContainers[index].Image = req.Image
	return r.patchSidecar(ctx, pod, next)
}

func (r _resource) patchSidecar(ctx context.Context, pod, next *v1.Pod) error {
	if err := r.client.Patch(ctx, next, client.StrategicMergeFrom(pod, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	return waitForSidecar("waiting for the pod cache to observe the sidecar update")
}

func (s sidecarCheckpoint) ready(pod *v1.Pod, status *v1.ContainerStatus, digest string) bool {
	if pod.Status.ObservedGeneration < pod.Generation || !k8sutils.IsPodReady(pod) {
		return false
	}
	if status.ContainerID == "" || !status.Ready || status.State.Running == nil || !ptr.Deref(status.Started, false) {
		return false
	}
	// A rapid rollback may keep the original process. Accept its ID only
	// after the kubelet has acknowledged the rollback generation.
	if status.ContainerID == s.PreviousID && (s.TargetImage != s.OriginalImage || pod.Generation == 0) {
		return false
	}
	return status.ImageID == digest || strings.HasSuffix(status.ImageID, "@"+digest)
}
