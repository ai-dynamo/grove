// Copyright 2026 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package lpx

import (
	"context"
	"errors"
	"fmt"
	"slices"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/lpx/selection"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type schedulerBackend struct {
	client           client.Client
	name             string
	secondaryBackend scheduler.Backend
}

var (
	errTopologyConstraintsUnsupported = errors.New(
		"lpx-scheduler does not support Grove topology constraints; " +
			"placement topology must be expressed through the LPX workload contract",
	)

	_ scheduler.Backend = (*schedulerBackend)(nil)

	resourcesLPX = selection.Resources
)

// New creates an LPX scheduler backend.
func New(cl client.Client, profile configv1beta1.SchedulerProfile, secondaryBackend scheduler.Backend) scheduler.Backend {
	return &schedulerBackend{
		client:           cl,
		name:             string(profile.Name),
		secondaryBackend: secondaryBackend,
	}
}

// Name returns the pod-facing scheduler name (lpx-scheduler), for lookup and logging.
func (b *schedulerBackend) Name() string {
	return b.name
}

// Init defers to the fallback backend.
func (b *schedulerBackend) Init(directClient client.Client) error {
	if b.secondaryBackend != nil {
		return b.secondaryBackend.Init(directClient)
	}

	return nil
}

// SyncPodGang creates no new resources of LPX pod groups.
// Any non-LPX pod groups are passed to the fallback backend SyncPodGang.
func (b *schedulerBackend) SyncPodGang(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) error {
	if podGang == nil {
		return fmt.Errorf("podGang is nil")
	}

	if b.secondaryBackend == nil {
		return nil
	}
	// KAI resolves remaining membership from PodGangMap. A terminating trigger needs
	// no projection, and its PodCliques may already be gone during PCS deletion.
	if !podGang.DeletionTimestamp.IsZero() {
		return b.secondaryBackend.SyncPodGang(ctx, podGang)
	}

	newPodGang, err := b.fallbackPodGang(ctx, podGang)
	if err != nil {
		return err
	}

	return b.secondaryBackend.SyncPodGang(ctx, newPodGang)
}

// PreparePod adds LPX-scheduler-specific or fallback scheduler backend configuration to the Pod,
// depending on if the pod requests LPX resources.
func (b *schedulerBackend) PreparePod(pod *corev1.Pod) error {
	if usesLPX(pod.Spec) {
		pod.Spec.SchedulerName = b.name
		return nil
	}

	if b.secondaryBackend != nil {
		return b.secondaryBackend.PreparePod(pod)
	}

	pod.Spec.SchedulerName = corev1.DefaultSchedulerName

	return nil
}

// ValidatePodCliqueSet runs LPX-specific validations on the PodCliqueSet as well as any fallback backend validations, if necessary.
func (b *schedulerBackend) ValidatePodCliqueSet(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) error {
	if pcs.Spec.Template.TopologyConstraint != nil {
		return fmt.Errorf("PodCliqueSet template: %w", errTopologyConstraintsUnsupported)
	}

	for _, clique := range pcs.Spec.Template.Cliques {
		if clique.TopologyConstraint != nil {
			return fmt.Errorf("PodClique %q: %w", clique.Name, errTopologyConstraintsUnsupported)
		}
	}

	for _, scalingGroup := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if scalingGroup.TopologyConstraint != nil {
			return fmt.Errorf("PodCliqueScalingGroup %q: %w", scalingGroup.Name, errTopologyConstraintsUnsupported)
		}
	}

	if b.secondaryBackend != nil {
		if slices.ContainsFunc(pcs.Spec.Template.Cliques, func(clique *grovecorev1beta1.PodCliqueTemplateSpec) bool { return !usesLPX(clique.Spec.PodSpec) }) {
			return b.secondaryBackend.ValidatePodCliqueSet(ctx, pcs, opts...)
		}
	}

	return nil
}

// fallbackPodGang constructs a new PodGang object without any LPX pod groups.
// It is then passed to the SyncPodGang function of the fallback backend.
func (b *schedulerBackend) fallbackPodGang(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) (*groveschedulerv1alpha1.PodGang, error) {
	return selection.ProjectPodGang(ctx, b.client, podGang)
}

// usesLPX applies the same routing policy used for group projection.
func usesLPX(podSpec corev1.PodSpec) bool {
	return selection.UsesLPX(podSpec)
}
