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

package validation

import (
	"testing"

	"github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestValidateSnapshotConfiguration(t *testing.T) {
	leader := createPodCliqueTemplate("leader")
	leader.Spec.PodSpec.Containers = []corev1.Container{{Name: "engine"}, {Name: "helper"}}
	leader.Spec.PodSpec.InitContainers = []corev1.Container{{Name: "init"}}
	leader.Spec.Snapshot = &v1beta1.PodCliqueSnapshot{
		Containers: []v1beta1.SnapshotContainer{{
			Name:     "engine",
			Settings: &runtime.RawExtension{Raw: []byte(`{"checkpointReadinessProbe":{"file":{"path":"/tmp/checkpoint-ready"}}}`)},
		}},
		AdditionalContainers: []string{"helper"},
	}
	metrics := createPodCliqueTemplate("metrics")
	worker := leader.DeepCopy()
	worker.Name = "worker"
	group := createScalingGroupConfig("model", []string{"leader", "metrics", "worker"})
	group.Snapshot = &v1beta1.SnapshotPolicy{SnapshotRef: "saved-model"}

	template := &v1beta1.PodCliqueSetTemplateSpec{
		Cliques:                      []*v1beta1.PodCliqueTemplateSpec{leader, metrics, worker},
		PodCliqueScalingGroupConfigs: []v1beta1.PodCliqueScalingGroupConfig{group},
	}
	path := field.NewPath("spec", "template")
	assert.Empty(t, validateSnapshotConfiguration(template, path))

	t.Run("standalone clique can set policy", func(t *testing.T) {
		clique := leader.DeepCopy()
		clique.Spec.Snapshot.StartupPolicy = v1beta1.SnapshotStartupWaitForCheckpoint
		standalone := &v1beta1.PodCliqueSetTemplateSpec{Cliques: []*v1beta1.PodCliqueTemplateSpec{clique}}
		assert.Empty(t, validateSnapshotConfiguration(standalone, path))
	})

	tests := []struct {
		name      string
		change    func(*v1beta1.PodCliqueSetTemplateSpec)
		errorPath string
	}{
		{
			name: "only regular containers are targets",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.Snapshot.Containers[0].Name = "init"
			},
			errorPath: "spec.template.cliques[0].spec.snapshot.containers[0].name",
		},
		{
			name: "a target cannot also be a helper",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.Snapshot.AdditionalContainers = []string{"engine"}
			},
			errorPath: "spec.template.cliques[0].spec.snapshot.additionalContainers[0]",
		},
		{
			name: "settings cannot specify a second target name",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.Snapshot.Containers[0].Settings.Raw = []byte(`{"name":"helper"}`)
			},
			errorPath: "spec.template.cliques[0].spec.snapshot.containers[0].settings.name",
		},
		{
			name: "the group owns startup policy",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.Snapshot.StartupPolicy = v1beta1.SnapshotStartupImmediate
			},
			errorPath: "spec.template.cliques[0].spec.snapshot",
		},
		{
			name: "member IDs require an existing group snapshot",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.PodCliqueScalingGroupConfigs[0].Snapshot.SnapshotRef = ""
				template.Cliques[0].Spec.Snapshot.MemberIDs = []string{"saved-head"}
			},
			errorPath: "spec.template.cliques[0].spec.snapshot.memberIDs",
		},
		{
			name: "an override cannot collide with an index after an excluded clique",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[0].Spec.Snapshot.MemberIDs = []string{"2"}
			},
			errorPath: "spec.template.cliques[0].spec.snapshot.memberIDs[0]",
		},
		{
			name: "an override cannot collide with an earlier default index",
			change: func(template *v1beta1.PodCliqueSetTemplateSpec) {
				template.Cliques[2].Spec.Snapshot.MemberIDs = []string{"0"}
			},
			errorPath: "spec.template.cliques[2].spec.snapshot.memberIDs[0]",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := template.DeepCopy()
			test.change(spec)
			errs := validateSnapshotConfiguration(spec, path)
			if assert.Len(t, errs, 1) {
				assert.Equal(t, test.errorPath, errs[0].Field)
			}
		})
	}
}
