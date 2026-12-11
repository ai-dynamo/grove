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
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/utils/ptr"
)

// SetMaterializedPCSGenerationHash records the PCS generation whose template was applied to a resource.
// An unknown generation leaves the marker absent.
func SetMaterializedPCSGenerationHash(objectMeta *metav1.ObjectMeta, generationHash string) {
	if generationHash == "" {
		delete(objectMeta.Labels, apicommon.LabelPodCliqueSetGenerationHash)
		return
	}
	if objectMeta.Labels == nil {
		objectMeta.Labels = make(map[string]string)
	}
	objectMeta.Labels[apicommon.LabelPodCliqueSetGenerationHash] = generationHash
}

// ComputePCSHashes computes the legacy generation, scheduling configuration,
// and combined generation hashes from the current PodCliqueSet specification.
func ComputePCSHashes(pcs *grovecorev1beta1.PodCliqueSet) (
	legacyGenerationHash string,
	schedulingConfigurationHash string,
	generationHash string,
) {
	legacyGenerationHash = computeLegacyPCSGenerationHash(pcs)
	schedulingConfig := buildPCSSchedulingConfig(pcs)
	schedulingConfigurationHash = computePCSSchedulingConfigurationHash(schedulingConfig)
	generationHash = computePCSConfigurationHash("generation-v1", legacyGenerationHash, schedulingConfigurationHash)
	return
}

type pcsResourceSchedulingInfo struct {
	name         string
	minAvailable int32
}

type pcsSchedulingConfig struct {
	podCliques             []pcsResourceSchedulingInfo
	podCliqueScalingGroups []pcsResourceSchedulingInfo
}

func buildPCSSchedulingConfig(pcs *grovecorev1beta1.PodCliqueSet) pcsSchedulingConfig {
	podCliques := make([]pcsResourceSchedulingInfo, 0, len(pcs.Spec.Template.Cliques))
	for _, clique := range pcs.Spec.Template.Cliques {
		podCliques = append(podCliques, pcsResourceSchedulingInfo{
			name:         clique.Name,
			minAvailable: ptr.Deref(clique.Spec.MinAvailable, clique.Spec.Replicas),
		})
	}
	sort.Slice(podCliques, func(i, j int) bool {
		return podCliques[i].name < podCliques[j].name
	})

	podCliqueScalingGroups := make([]pcsResourceSchedulingInfo, 0, len(pcs.Spec.Template.PodCliqueScalingGroupConfigs))
	for _, scalingGroup := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		podCliqueScalingGroups = append(podCliqueScalingGroups, pcsResourceSchedulingInfo{
			name:         scalingGroup.Name,
			minAvailable: ptr.Deref(scalingGroup.MinAvailable, int32(1)),
		})
	}
	sort.Slice(podCliqueScalingGroups, func(i, j int) bool {
		return podCliqueScalingGroups[i].name < podCliqueScalingGroups[j].name
	})

	return pcsSchedulingConfig{
		podCliques:             podCliques,
		podCliqueScalingGroups: podCliqueScalingGroups,
	}
}

func computeLegacyPCSGenerationHash(pcs *grovecorev1beta1.PodCliqueSet) string {
	podTemplateSpecs := lo.Map(pcs.Spec.Template.Cliques, func(pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec, _ int) *corev1.PodTemplateSpec {
		podTemplateSpec := &corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels:      pclqTemplateSpec.Labels,
				Annotations: pclqTemplateSpec.Annotations,
			},
			Spec: pclqTemplateSpec.Spec.PodSpec,
		}
		podTemplateSpec.Spec.PriorityClassName = pcs.Spec.Template.PriorityClassName
		return podTemplateSpec
	})
	return k8sutils.ComputeHash(podTemplateSpecs...)
}

func computePCSSchedulingConfigurationHash(config pcsSchedulingConfig) string {
	values := []string{"scheduling-v1", "podCliques", strconv.Itoa(len(config.podCliques))}
	for _, clique := range config.podCliques {
		values = append(values, clique.name, strconv.FormatInt(int64(clique.minAvailable), 10))
	}
	values = append(values, "podCliqueScalingGroups", strconv.Itoa(len(config.podCliqueScalingGroups)))
	for _, scalingGroup := range config.podCliqueScalingGroups {
		values = append(values, scalingGroup.name, strconv.FormatInt(int64(scalingGroup.minAvailable), 10))
	}
	return computePCSConfigurationHash(values...)
}

func computePCSConfigurationHash(values ...string) string {
	hasher := fnv.New64a()
	for _, value := range values {
		_, _ = fmt.Fprintf(hasher, "%d:%s", len(value), value)
	}
	return rand.SafeEncodeString(strconv.FormatUint(hasher.Sum64(), 10))
}
