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

package component

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ReplicaReadySince returns the beginning of a validated aggregate Ready interval.
func ReplicaReadySince(record grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness) time.Time {
	c := meta.FindStatusCondition(record.Conditions, "Ready")
	if c == nil || c.Status != metav1.ConditionTrue {
		return time.Time{}
	}
	return c.LastTransitionTime.Time
}

// PCSGMinReadyDuration resolves the component configuration from its PCS template.
func PCSGMinReadyDuration(pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup) time.Duration {
	index, err := k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta)
	if err != nil {
		return 0
	}
	rnr, err := apicommon.ExtractScalingGroupNameFromPCSGFQN(pcsg.Name, apicommon.ResourceNameReplica{Name: pcs.Name, Replica: index})
	if err != nil {
		return 0
	}
	for _, config := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if config.Name == rnr {
			return MinReadyDuration(config.RollingUpdate)
		}
	}
	return 0
}

// ObservePCSGReplicaReadiness validates current Pod evidence without writing status.
// Both budget consumers call this, so Coherent cannot trust stale persisted Ready after a restart.
// Only the PCSG controller persists the result.
func ObservePCSGReplicaReadiness(ctx context.Context, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup, index int, members []grovecorev1beta1.PodClique, gang string, now time.Time) (grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness, error) {
	record := grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness{ReplicaIndex: int32(index), ObservedAt: metav1.NewTime(now)}
	condition := metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "ReadinessThresholdNotMet", Message: "Waiting for target-revision member Pods in the expected placement", LastTransitionTime: metav1.NewTime(now)}
	record.Conditions = []metav1.Condition{condition}
	if pcs.Status.CurrentGenerationHash == nil || len(members) != len(pcsg.Spec.CliqueNames) || len(members) == 0 {
		return record, nil
	}
	target := *pcs.Status.CurrentGenerationHash
	hashes := make(map[string]string, len(pcsg.Spec.CliqueNames))
	for _, name := range pcsg.Spec.CliqueNames {
		if template := FindPodCliqueTemplateSpecByName(pcs, name); template != nil {
			memberName := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcsg.Name, Replica: index}, name)
			hashes[memberName] = ComputePCLQPodTemplateHash(template, pcs.Spec.Template.PriorityClassName)
		}
	}
	var supported time.Time
	identities := make([]string, 0, len(members))
	for i := range members {
		member := &members[i]
		hash := hashes[member.Name]
		if hash == "" || member.DeletionTimestamp != nil || member.Labels[apicommon.LabelPodTemplateHash] != hash || member.Labels[apicommon.LabelPodCliqueSetGenerationHash] != target || (gang != "" && member.Labels[apicommon.LabelPodGang] != gang) {
			return record, nil
		}
		expectedGang := member.Labels[apicommon.LabelPodGang]
		if expectedGang == "" {
			return record, nil
		}
		identities = append(identities, fmt.Sprintf("%s/%s/%s/%s/%d", member.Name, member.UID, hash, expectedGang, ptr.Deref(member.Spec.MinAvailable, 1)))
		pods, err := GetPCLQPods(ctx, cl, member)
		if err != nil {
			return record, err
		}
		required := int(ptr.Deref(member.Spec.MinAvailable, 1))
		// A zero threshold is ready without Pods. For a missing transition timestamp,
		// current readiness is usable only from this observation.
		times := make([]time.Time, 0, len(pods))
		for _, pod := range pods {
			if pod.DeletionTimestamp != nil || pod.Labels[apicommon.LabelPodTemplateHash] != hash || pod.Labels[apicommon.LabelPodGang] != expectedGang {
				continue
			}
			for _, c := range pod.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					since := c.LastTransitionTime.Time
					if since.IsZero() {
						since = now
					}
					if pod.CreationTimestamp.After(since) {
						since = pod.CreationTimestamp.Time
					}
					times = append(times, since)
				}
			}
		}
		if len(times) < required {
			return record, nil
		}
		slices.SortFunc(times, time.Time.Compare)
		if required > 0 && times[required-1].After(supported) {
			supported = times[required-1]
		}
	}
	if supported.IsZero() {
		supported = now
	}
	slices.Sort(identities)
	record.Identity = strings.Join(identities, ";")
	// Recovered Pod intervals are a lower bound even if the component controller
	// has not yet recorded this target. Never inherit evidence from another target.
	if progress := pcsg.Status.UpdateProgress; progress != nil && progress.PodCliqueSetGenerationHash == target {
		for _, previous := range progress.ReplicaReadiness {
			if previous.ReplicaIndex != int32(index) {
				continue
			}
			prior := meta.FindStatusCondition(previous.Conditions, "Ready")
			if previous.Identity != "" && previous.Identity != record.Identity {
				supported = now
			} else if prior != nil {
				if previous.Identity == record.Identity && prior.Status == metav1.ConditionTrue && !previous.ObservedAt.IsZero() && !supported.After(previous.ObservedAt.Time) {
					supported = prior.LastTransitionTime.Time
				} else if prior.Status == metav1.ConditionFalse && supported.Before(prior.LastTransitionTime.Time) {
					supported = prior.LastTransitionTime.Time
				}
			}
			break
		}
	}
	record.Conditions[0] = metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "ReadinessThresholdMet", Message: "All expected members meet their target-revision readiness thresholds", LastTransitionTime: metav1.NewTime(supported)}
	return record, nil
}
