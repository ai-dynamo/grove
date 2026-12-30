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

package volcano

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	volcanov1beta1 "volcano.sh/apis/pkg/apis/scheduling/v1beta1"
)

const (
	// QueueAnnotationKey is the workload-scoped annotation used to select a Volcano queue.
	QueueAnnotationKey = "scheduling.grove.io/volcano-queue"
	// DefaultQueue is the default Volcano queue used when no queue annotation is specified.
	DefaultQueue = "default"
)

// errConflictingQueueAnnotations indicates that global and clique-level queue annotations disagree.
var errConflictingQueueAnnotations = errors.New("conflicting volcano queue annotations")

// effectiveQueueFromAnnotations returns the effective Volcano queue for the given annotations.
// If the queue annotation is missing or empty, it defaults to "default".
func effectiveQueueFromAnnotations(annotations map[string]string) string {
	if annotations == nil {
		return DefaultQueue
	}
	queue := strings.TrimSpace(annotations[QueueAnnotationKey])
	if queue == "" {
		return DefaultQueue
	}
	return queue
}

// queueForPodGang returns the effective Volcano queue for the PodGang.
// The PodGang mirrors the PodCliqueSet metadata annotations, so a queue set there is read from
// the PodGang directly. A queue set only on the PodClique templates is not mirrored onto the
// PodGang, so it is resolved from the controlling PodCliqueSet the same way the validating
// webhook resolves it. Without either, the queue defaults to "default".
//
// Unlike the kai backend, which returns an error when the controlling PodCliqueSet is missing or
// cannot be read, a PodGang that is not controlled by a PodCliqueSet, whose PodCliqueSet is not
// found, or whose PodCliqueSet has a different UID deliberately resolves to "default". This keeps
// the existing volcano fallback and avoids retrying forever on an orphaned PodGang. Other read
// errors are returned so the sync is retried.
func queueForPodGang(ctx context.Context, k8sClient client.Reader, podGang *groveschedulerv1alpha1.PodGang) (string, error) {
	if queue := strings.TrimSpace(podGang.Annotations[QueueAnnotationKey]); queue != "" {
		return queue, nil
	}
	owner := metav1.GetControllerOf(podGang)
	if owner == nil || owner.Kind != constants.KindPodCliqueSet ||
		schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group != grovecorev1beta1.SchemeGroupVersion.Group {
		return DefaultQueue, nil
	}
	pcs := &grovecorev1beta1.PodCliqueSet{}
	if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: podGang.Namespace, Name: owner.Name}, pcs); err != nil {
		if apierrors.IsNotFound(err) {
			return DefaultQueue, nil
		}
		return "", fmt.Errorf("failed to get PodCliqueSet %s/%s to resolve the volcano queue: %w", podGang.Namespace, owner.Name, err)
	}
	if pcs.UID != owner.UID {
		return DefaultQueue, nil
	}
	return queueForPodCliqueSet(pcs), nil
}

// queueForPodCliqueSet returns the effective Volcano queue for the PodCliqueSet. The validating
// webhook guarantees that every PodClique resolves to the same queue, so the first queue found on
// the PodCliqueSet metadata or on a PodClique template is the effective queue.
func queueForPodCliqueSet(pcs *grovecorev1beta1.PodCliqueSet) string {
	if queue := strings.TrimSpace(pcs.Annotations[QueueAnnotationKey]); queue != "" {
		return queue
	}
	for _, cliqueTemplateSpec := range pcs.Spec.Template.Cliques {
		if cliqueTemplateSpec == nil {
			continue
		}
		if queue := strings.TrimSpace(cliqueTemplateSpec.Annotations[QueueAnnotationKey]); queue != "" {
			return queue
		}
	}
	return DefaultQueue
}

// resolvePodCliqueQueue returns the effective queue after applying the
// global object queue value and the clique-local queue value.
// If both queue values are set, they must match.
func resolvePodCliqueQueue(globalQueue, cliqueQueue string) (string, error) {
	switch {
	case globalQueue == "" && cliqueQueue == "":
		return DefaultQueue, nil
	case globalQueue == "":
		return cliqueQueue, nil
	case cliqueQueue == "":
		return globalQueue, nil
	case globalQueue != cliqueQueue:
		return "", fmt.Errorf("%w: PodCliqueSet has %q, PodClique has %q", errConflictingQueueAnnotations, globalQueue, cliqueQueue)
	default:
		return globalQueue, nil
	}
}

// validateQueueName validates the effective Volcano queue name.
func validateQueueName(queue string) []string {
	return validation.IsDNS1123Subdomain(queue)
}

// validateQueueAnnotations validates the Volcano queue annotations of the PodCliqueSet and, when the workload
// is new or moves to another queue, that the resolved queue exists and is Open. oldPCS is nil on create.
//
// On update, PodGroups the workload already has stay in their queue, so the queue's state only matters when
// the resolved queue changes. Checking it on every update would reject scaling down, editing or removing the
// finalizer of a PodCliqueSet whose queue an admin has closed or deleted, leaving it stuck in Terminating.
func validateQueueAnnotations(ctx context.Context, k8sClient client.Reader, pcs, oldPCS *grovecorev1beta1.PodCliqueSet) error {
	queue, err := resolvePodCliqueSetQueue(pcs)
	if err != nil {
		return err
	}
	if oldPCS != nil {
		if !pcs.DeletionTimestamp.IsZero() {
			return nil
		}
		if oldQueue, err := resolvePodCliqueSetQueue(oldPCS); err == nil && oldQueue == queue {
			return nil
		}
	}
	return validateQueueExistsAndIsOpen(ctx, k8sClient, queue)
}

// resolvePodCliqueSetQueue validates the queue annotations of the PodCliqueSet and its PodClique templates and
// returns the queue they resolve to.
func resolvePodCliqueSetQueue(pcs *grovecorev1beta1.PodCliqueSet) (string, error) {
	var errs []error
	pcsQueue := strings.TrimSpace(pcs.Annotations[QueueAnnotationKey])
	if pcsQueue != "" {
		if msgs := validateQueueName(pcsQueue); len(msgs) > 0 {
			return "", fmt.Errorf("metadata.annotations[%s]: %s", QueueAnnotationKey, strings.Join(msgs, "; "))
		}
	}
	if len(pcs.Spec.Template.Cliques) == 0 {
		return effectiveQueueFromAnnotations(pcs.Annotations), nil
	}

	var resolvedQueue string
	for i, cliqueTemplateSpec := range pcs.Spec.Template.Cliques {
		cliqueQueue := strings.TrimSpace(cliqueTemplateSpec.Annotations[QueueAnnotationKey])
		if cliqueQueue != "" {
			if msgs := validateQueueName(cliqueQueue); len(msgs) > 0 {
				errs = append(errs, fmt.Errorf("spec.template.cliques[%d].annotations[%s]: %s", i, QueueAnnotationKey, strings.Join(msgs, "; ")))
			}
		}

		queue, err := resolvePodCliqueQueue(pcsQueue, cliqueQueue)
		if err != nil {
			errs = append(errs, fmt.Errorf("spec.template.cliques[%d].annotations[%s]: %w", i, QueueAnnotationKey, err))
			continue
		}
		if resolvedQueue == "" {
			resolvedQueue = queue
			continue
		}
		if resolvedQueue != queue {
			errs = append(errs, fmt.Errorf("spec.template.cliques[%d].annotations[%s]: all PodCliques in a PodCliqueSet using volcano scheduler must resolve to the same queue", i, QueueAnnotationKey))
		}
	}

	if len(errs) > 0 {
		return "", utilerrors.NewAggregate(errs)
	}
	return resolvedQueue, nil
}

// validateQueueExistsAndIsOpen verifies that the resolved Volcano queue exists
// in the cluster and that its status is Open before admitting the workload.
func validateQueueExistsAndIsOpen(ctx context.Context, k8sClient client.Reader, queue string) error {
	if queue == "" {
		queue = DefaultQueue
	}

	volcanoQueue := &volcanov1beta1.Queue{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: queue}, volcanoQueue); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("volcano queue %q does not exist", queue)
		}
		return fmt.Errorf("failed to get volcano queue %q: %w", queue, err)
	}

	if volcanoQueue.Status.State != volcanov1beta1.QueueStateOpen {
		return fmt.Errorf("volcano queue %q is not Open (state: %q)", queue, volcanoQueue.Status.State)
	}

	return nil
}
