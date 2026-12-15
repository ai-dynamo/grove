// /*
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
// */

package kueue

import (
	"context"
	"fmt"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

const (
	// maxPodSetsPerTopologyGroup is how many PodSets of one podSetGroupName Kueue TAS places together: it reads only
	// the first two as leader and workers (findLeaderAndWorkers) and ignores the rest (ai-dynamo/grove#867).
	maxPodSetsPerTopologyGroup = 2
	// topologyGroupLeaderPodCount is the Pod count Kueue TAS assumes for the leader of a two-PodSet group: it places
	// a single leader Pod whatever the PodSet's count (ai-dynamo/grove#867).
	topologyGroupLeaderPodCount = 1
)

// topologyGroup is a set of PodSets that a PodGang asks to be packed into one topology domain, together with that
// domain. Membership comes from the PodGang's explicit group configs, not from PodSets that happen to share a topology
// request: a group is one PodCliqueScalingGroup replica with a pack constraint, such as a leader and its workers.
// PodGroups covered only by the PodCliqueSet-wide constraint are not grouped; each keeps its own placement.
//
// For example, a PodCliqueScalingGroup "w" with a rack pack constraint, cliques "leader" (1 Pod) and "worker" (2 Pods),
// and minAvailable 2 produces one Workload with two leader/worker pairs:
//
//	PodSets:       demo-0-w-0-leader, demo-0-w-0-worker, demo-0-w-1-leader, demo-0-w-1-worker
//	group configs: demo-0-w-0 = {demo-0-w-0-leader, demo-0-w-0-worker}
//	               demo-0-w-1 = {demo-0-w-1-leader, demo-0-w-1-worker}
//
// Each pair forms its own topology group, so each pair is packed into one rack, but the two pairs may occupy different
// racks. Kueue compatibility is checked per group (see unsupportedReason). A group Kueue cannot place as asked falls
// back to independent per-PodSet placement, without affecting the other groups.
//
// The PodCliqueSet webhook checks the same group in the PodCliqueSet's own terms (see scalingGroupTopologyGroups): the
// domains are topology domain names rather than node label keys, and the members are PodCliques rather than PodSets.
type topologyGroup struct {
	name      string
	required  string
	preferred string
	members   []topologyGroupMember
}

// topologyGroupMember is one member of a topologyGroup: a Workload PodSet, or the PodClique it is built from.
type topologyGroupMember struct {
	name      string
	podCount  int32
	required  string
	preferred string
	// podSet is the Workload PodSet of the member. It is nil when the group is built from a PodCliqueSet.
	podSet *kueuev1beta2.PodSet
}

// applyTopologyGroups sets podSetGroupName on the members of each topology group of podGang that Kueue TAS can place
// together as asked, so a group such as a tensor-parallel leader and its workers lands in one domain. Any other group
// keeps per-PodSet placement. podSets are the Workload's PodSets, one per PodGroup of podGang.
func applyTopologyGroups(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang, podSets []kueuev1beta2.PodSet) {
	for _, group := range resolveTopologyGroups(podGang, podSets) {
		if reason := group.unsupportedReason(); reason != "" {
			// The webhook rejects such a required group, so this is a preferred group, or a required one admitted
			// while enablePodSetGroupTopology was disabled.
			log.FromContext(ctx).V(1).Info("Placing the PodSets of a topology group independently because Kueue cannot place them together as asked",
				"podGang", client.ObjectKeyFromObject(podGang), "topologyGroup", group.name, "reason", reason)
			continue
		}
		for _, member := range group.members {
			member.podSet.TopologyRequest.PodSetGroupName = ptr.To(group.name)
		}
	}
}

// resolveTopologyGroups returns a topology group for each TopologyConstraintGroupConfig of podGang with a pack
// constraint, with members taken from podSets.
func resolveTopologyGroups(podGang *groveschedulerv1alpha1.PodGang, podSets []kueuev1beta2.PodSet) []topologyGroup {
	podSetByName := make(map[kueuev1beta2.PodSetReference]*kueuev1beta2.PodSet, len(podSets))
	for i := range podSets {
		podSetByName[podSets[i].Name] = &podSets[i]
	}
	var groups []topologyGroup
	for _, config := range podGang.Spec.TopologyConstraintGroupConfigs {
		if config.TopologyConstraint == nil || config.TopologyConstraint.PackConstraint == nil {
			continue
		}
		groups = append(groups, topologyGroup{
			name:      config.Name,
			required:  ptr.Deref(config.TopologyConstraint.PackConstraint.Required, ""),
			preferred: ptr.Deref(config.TopologyConstraint.PackConstraint.Preferred, ""),
			members:   podSetMembers(podSetByName, config.PodGroupNames),
		})
	}
	return groups
}

// podSetMembers returns the members built from the PodSets of the named PodGroups, skipping any that has no PodSet.
func podSetMembers(podSetByName map[kueuev1beta2.PodSetReference]*kueuev1beta2.PodSet, podGroupNames []string) []topologyGroupMember {
	members := make([]topologyGroupMember, 0, len(podGroupNames))
	for _, name := range podGroupNames {
		podSet := podSetByName[kueuev1beta2.NewPodSetReference(name)]
		if podSet == nil {
			continue
		}
		member := topologyGroupMember{name: string(podSet.Name), podCount: podSet.Count, podSet: podSet}
		if request := podSet.TopologyRequest; request != nil {
			member.required = ptr.Deref(request.Required, "")
			member.preferred = ptr.Deref(request.Preferred, "")
		}
		members = append(members, member)
	}
	return members
}

// scalingGroupTopologyGroups returns a topology group for each PodCliqueScalingGroup of pcs with a pack constraint,
// in the PodCliqueSet's terms. Each member is a PodClique of the scaling group, with its constraint resolved from the
// same layout the PodCliqueSet controller gives a PodGang (see podGangTopologyPreview).
func scalingGroupTopologyGroups(pcs *grovecorev1beta1.PodCliqueSet) []topologyGroup {
	preview := podGangTopologyPreview(pcs)
	groups := make([]topologyGroup, 0, len(preview.Spec.TopologyConstraintGroupConfigs))
	for _, config := range preview.Spec.TopologyConstraintGroupConfigs {
		group := topologyGroup{
			name:      config.Name,
			required:  ptr.Deref(config.TopologyConstraint.PackConstraint.Required, ""),
			preferred: ptr.Deref(config.TopologyConstraint.PackConstraint.Preferred, ""),
		}
		for _, cliqueName := range config.PodGroupNames {
			clique := componentutils.FindPodCliqueTemplateSpecByName(&pcs.Spec.Template, cliqueName)
			if clique == nil {
				continue
			}
			group.members = append(group.members, topologyGroupMember{
				name:      cliqueName,
				podCount:  clique.Spec.Replicas,
				required:  scheduler.RequiredTopologyKeyForPodGroup(preview, cliqueName, ""),
				preferred: scheduler.PreferredTopologyKeyForPodGroup(preview, cliqueName),
			})
		}
		groups = append(groups, group)
	}
	return groups
}

// unsupportedReason returns why Kueue TAS cannot place the group's members together exactly as the group asks, or ""
// if it can. Kueue supports only part of this (ai-dynamo/grove#867):
//   - the group must ask for a required or preferred domain, since Kueue rejects podSetGroupName otherwise;
//   - it may have at most maxPodSetsPerTopologyGroup members, since Kueue silently ignores the rest;
//   - a two-member group needs a member with topologyGroupLeaderPodCount Pods, since Kueue places only that many Pods
//     of the leader, the member with the smaller count;
//   - every member's topology request must be the group's own, since Kueue places the whole group using the workers'
//     request. A narrower member constraint, such as workers packed onto one host within a rack-packed group, would
//     force the leader onto the workers' host as well and could leave a Workload that fits the rack pending.
func (g topologyGroup) unsupportedReason() string {
	if g.required == "" && g.preferred == "" {
		return "it requests no topology domain"
	}
	if len(g.members) > maxPodSetsPerTopologyGroup {
		return fmt.Sprintf("it has %d members and Kueue places at most %d together", len(g.members), maxPodSetsPerTopologyGroup)
	}
	if len(g.members) == maxPodSetsPerTopologyGroup && !g.hasSinglePodLeader() {
		return fmt.Sprintf("neither %q nor %q has exactly %d Pod, and Kueue places only %d Pod of the smaller one, the leader",
			g.members[0].name, g.members[1].name, topologyGroupLeaderPodCount, topologyGroupLeaderPodCount)
	}
	for _, member := range g.members {
		if member.required != g.required || member.preferred != g.preferred {
			return fmt.Sprintf("%q packs into required %q, preferred %q rather than the group's required %q, preferred %q, and Kueue places the whole group by one member's constraint",
				member.name, member.required, member.preferred, g.required, g.preferred)
		}
	}
	return ""
}

func (g topologyGroup) hasSinglePodLeader() bool {
	for _, member := range g.members {
		if member.podCount == topologyGroupLeaderPodCount {
			return true
		}
	}
	return false
}

// checkTopologyGroups checks, when enablePodSetGroupTopology is enabled, the topology group of each
// PodCliqueScalingGroup of pcs that Kueue cannot place as asked. A required group is an error, so that a constraint the
// user requires is never silently weakened. A preferred group is a warning, and its PodCliques are placed independently.
// On update, a required group that was already unplaceable in the old PodCliqueSet is a warning rather than an error,
// so that enabling the option does not block updates of PodCliqueSets admitted while it was disabled.
func (b *schedulerBackend) checkTopologyGroups(pcs *grovecorev1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) (errs, warnings []string) {
	if !ptr.Deref(b.config.EnablePodSetGroupTopology, false) {
		return nil, nil
	}
	alreadyUnplaceable := sets.New[string]()
	if oldPCS := scheduler.NewValidateOptions(opts...).OldPCS; oldPCS != nil {
		for _, group := range scalingGroupTopologyGroups(oldPCS) {
			if group.required != "" && group.unsupportedReason() != "" {
				alreadyUnplaceable.Insert(group.name)
			}
		}
	}
	for _, group := range scalingGroupTopologyGroups(pcs) {
		reason := group.unsupportedReason()
		switch {
		case reason == "":
		case group.required == "":
			warnings = append(warnings, fmt.Sprintf("PodCliqueScalingGroup %q prefers to pack each replica into one %q domain, but Kueue cannot place it as one group because %s; its PodCliques are placed independently",
				group.name, group.preferred, reason))
		case alreadyUnplaceable.Has(group.name):
			warnings = append(warnings, fmt.Sprintf("PodCliqueScalingGroup %q requires each replica to be packed into one %q domain, but Kueue cannot place it as one group because %s; it was admitted while enablePodSetGroupTopology was disabled, so its PodCliques are still placed independently",
				group.name, group.required, reason))
		default:
			errs = append(errs, fmt.Sprintf("PodCliqueScalingGroup %q requires each replica to be packed into one %q domain, but Kueue cannot place it as one group because %s; make the domain preferred to allow independent placement",
				group.name, group.required, reason))
		}
	}
	return errs, warnings
}

// WarnPodCliqueSet returns the admission warnings for pcs: the PodCliqueScalingGroups that Kueue will not place as one
// topology group (see checkTopologyGroups).
func (b *schedulerBackend) WarnPodCliqueSet(_ context.Context, pcs *grovecorev1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) []string {
	_, warnings := b.checkTopologyGroups(pcs, opts...)
	return warnings
}
