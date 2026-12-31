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
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

// Only persisted status and current Pods carry evidence between observations.
func TestReplicaReadinessTurnoverAndRecovery(t *testing.T) {
	base := time.Unix(1000, 0)
	at := func(seconds int) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "ns", "pcs-uid").WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithMinAvailable(1).WithReplicas(2).Build()).Build()
	pcs.Status.CurrentGenerationHash = ptr.To("target")
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-workers", "ns", "pcs", 0).WithReplicas(1).Build()
	pcsg.Spec.CliqueNames = []string{"worker"}
	pcsg.Status.UpdateProgress = &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{PodCliqueSetGenerationHash: "target"}
	member := testutils.NewPCSGPodCliqueBuilder("pcs-0-workers-0-worker", "ns", "pcs", pcsg.Name, 0, 0).WithMinAvailable(1).Build()
	member.UID = "member-uid"
	hash := GetPCLQTemplateHashes(pcs, pcsg)[member.Name]
	member.Labels[apicommon.LabelPodTemplateHash] = hash
	member.Labels[apicommon.LabelPodCliqueSetGenerationHash] = "target"
	member.Labels[apicommon.LabelPodGang] = "target-gang"
	pod := func(name string, since int) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(name), OwnerReferences: []metav1.OwnerReference{{UID: member.UID, Controller: ptr.To(true)}}, Labels: map[string]string{apicommon.LabelPodTemplateHash: hash, apicommon.LabelPodGang: "target-gang"}}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at(since))}}}}
	}
	observe := func(now int, pods ...*corev1.Pod) grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness {
		builder := testutils.NewTestClientBuilder().WithPodControllerUIDIndex()
		for _, p := range pods {
			builder = builder.WithObjects(p)
		}
		record, err := ObservePCSGReplicaReadiness(t.Context(), builder.Build(), pcs, pcsg, 0, []grovecorev1beta1.PodClique{*member}, "target-gang", at(now))
		require.NoError(t, err)
		return record
	}
	save := func(record grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness) {
		pcsg.Status.UpdateProgress.ReplicaReadiness = []grovecorev1beta1.PodCliqueScalingGroupReplicaReadiness{record}
	}
	original := pod("original", 0)
	record := observe(0, original)
	require.Equal(t, at(0), ReplicaReadySince(record))
	save(record)
	replacement := pod("replacement", 5)
	record = observe(10, original, replacement)
	save(record)
	record = observe(12, replacement)
	require.Equal(t, at(0), ReplicaReadySince(record), "turnover above the threshold preserves the observed interval")
	save(record)
	// Restart with PCS reconciling first: downtime contains a loss at 15 and recovery at 20.
	replacement.Status.Conditions[0].LastTransitionTime = metav1.NewTime(at(20))
	record = observe(40, replacement)
	require.Equal(t, at(20), ReplicaReadySince(record))
	require.True(t, at(40).Before(ReplicaReadySince(record).Add(30*time.Second)))
	require.Equal(t, at(50), ReplicaReadySince(record).Add(30*time.Second))
	// The same restart without a readiness loss recovers the full interval.
	replacement.Status.Conditions[0].LastTransitionTime = metav1.NewTime(at(0))
	record = observe(40, replacement)
	require.Equal(t, at(0), ReplicaReadySince(record))
	save(record)
	record = observe(41)
	require.True(t, ReplicaReadySince(record).IsZero())
	save(record)
	replacement.Status.Conditions[0].LastTransitionTime = metav1.NewTime(at(42))
	record = observe(45, replacement)
	require.Equal(t, at(42), ReplicaReadySince(record))
	save(record)
	member.UID = "recreated-member"
	replacement.OwnerReferences[0].UID = member.UID
	record = observe(50, replacement)
	require.Equal(t, at(50), ReplicaReadySince(record))
	save(record)
	replacement.Status.Conditions[0].LastTransitionTime = metav1.Time{}
	require.Equal(t, at(60), ReplicaReadySince(observe(60, replacement)), "missing earlier evidence starts at the observation")
	replacement.Labels[apicommon.LabelPodGang] = "wrong-placement"
	require.True(t, ReplicaReadySince(observe(70, replacement)).IsZero())
}
