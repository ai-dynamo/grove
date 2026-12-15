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

package controllerrevision

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/utils/lru"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// decodedTemplateCacheSize bounds how many decoded templates are kept in memory.
const decodedTemplateCacheSize = 256

// decodedTemplates memoizes decoded templates by ControllerRevision UID. The data of a ControllerRevision is
// immutable, so an entry never goes stale.
var decodedTemplates = lru.New(decodedTemplateCacheSize)

// revisionPayload is the versioned template snapshot stored in ControllerRevision.Data.
type revisionPayload struct {
	APIVersion string                                    `json:"apiVersion"`
	Template   grovecorev1beta1.PodCliqueSetTemplateSpec `json:"podCliqueSetTemplateSpec"`
}

// Template returns the template stored in the revision. The returned template is shared, so callers must not
// mutate it. It holds only the fields NormalizeTemplate keeps.
func Template(revision *appsv1.ControllerRevision) (*grovecorev1beta1.PodCliqueSetTemplateSpec, error) {
	// Objects created without a UID, as in unit tests, are decoded every time.
	if revision.UID != "" {
		if cached, ok := decodedTemplates.Get(revision.UID); ok {
			return cached.(*grovecorev1beta1.PodCliqueSetTemplateSpec), nil
		}
	}
	template, err := DecodeTemplate(revision.Data.Raw)
	if err != nil {
		return nil, fmt.Errorf("could not decode ControllerRevision %s: %w", client.ObjectKeyFromObject(revision), err)
	}
	if revision.UID != "" {
		decodedTemplates.Add(revision.UID, template)
	}
	return template, nil
}

// DecodeTemplate decodes a versioned PodCliqueSet template snapshot.
//
// Decoding tolerates unknown fields so a revision written by a newer operator that stores
// additional payload fields can still be read by an older operator: the extra keys are ignored
// and the template is recovered. A breaking payload change must instead bump the apiVersion, which
// the version gate below rejects. Any additive field must therefore remain safe to read as its
// zero value here.
func DecodeTemplate(data []byte) (*grovecorev1beta1.PodCliqueSetTemplateSpec, error) {
	var payload revisionPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("could not decode PodCliqueSet revision: %w", err)
	}
	if payload.APIVersion != grovecorev1beta1.SchemeGroupVersion.String() {
		return nil, fmt.Errorf("unsupported PodCliqueSet revision API version %q", payload.APIVersion)
	}
	return NormalizeTemplate(&payload.Template), nil
}

// NormalizeTemplate returns the fields of template that roll Pods. A revision stores, names and compares only these:
//   - the priority class name.
//   - the name, labels, annotations, pod spec and minAvailable of each clique.
//   - the name and minAvailable of each PodCliqueScalingGroup.
//
// Every other field is left zero, so editing it, for example replicas, does not change the revision.
// Cliques and PodCliqueScalingGroups are sorted by name, so their order does not change it either.
//
// A revision is therefore not a complete template for the children of a PodCliqueSet replica, and it does not need
// to be. Each field left out falls into one of these groups:
//   - It applies to every replica without an update, such as replicas and autoscaling, so its latest value in
//     spec.template is the right one for every replica.
//   - It cannot be changed, such as startsAfter, so spec.template holds the value that every revision would.
//   - It is the annotations of a PodCliqueScalingGroup config. A PodCliqueScalingGroup of a replica that keeps its
//     running revision keeps its own annotations instead.
//
// The labels and annotations of the PodCliqueSet are not part of the template. They are mirrored onto PodGangs as
// they change, so that a scheduler backend acts on them without an update.
//
// The priority class name in each clique's pod spec is left empty. The pod template hash and the validation of
// updates during PCS replica recreation treat the template's priority class name as overriding it, so a revision
// does so too. Otherwise an edit that admission accepts during recreation would start another update.
func NormalizeTemplate(template *grovecorev1beta1.PodCliqueSetTemplateSpec) *grovecorev1beta1.PodCliqueSetTemplateSpec {
	normalized := &grovecorev1beta1.PodCliqueSetTemplateSpec{
		PriorityClassName: template.PriorityClassName,
		Cliques:           make([]*grovecorev1beta1.PodCliqueTemplateSpec, 0, len(template.Cliques)),
	}
	for _, clique := range template.Cliques {
		if clique == nil {
			continue
		}
		normalizedClique := &grovecorev1beta1.PodCliqueTemplateSpec{
			Name:        clique.Name,
			Labels:      maps.Clone(clique.Labels),
			Annotations: maps.Clone(clique.Annotations),
			Spec:        grovecorev1beta1.PodCliqueSpec{PodSpec: *clique.Spec.PodSpec.DeepCopy()},
		}
		normalizedClique.Spec.PodSpec.PriorityClassName = ""
		// The CRD defaults minAvailable and admission rejects a missing value, so it is copied as is.
		if clique.Spec.MinAvailable != nil {
			normalizedClique.Spec.MinAvailable = new(*clique.Spec.MinAvailable)
		}
		normalized.Cliques = append(normalized.Cliques, normalizedClique)
	}
	slices.SortFunc(normalized.Cliques, func(a, b *grovecorev1beta1.PodCliqueTemplateSpec) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, config := range template.PodCliqueScalingGroupConfigs {
		normalizedConfig := grovecorev1beta1.PodCliqueScalingGroupConfig{Name: config.Name}
		if config.MinAvailable != nil {
			normalizedConfig.MinAvailable = new(*config.MinAvailable)
		}
		normalized.PodCliqueScalingGroupConfigs = append(normalized.PodCliqueScalingGroupConfigs, normalizedConfig)
	}
	slices.SortFunc(normalized.PodCliqueScalingGroupConfigs, func(a, b grovecorev1beta1.PodCliqueScalingGroupConfig) int {
		return strings.Compare(a.Name, b.Name)
	})
	return normalized
}

// EncodeTemplate encodes the normalized PodCliqueSet template, see NormalizeTemplate.
func EncodeTemplate(template *grovecorev1beta1.PodCliqueSetTemplateSpec) ([]byte, error) {
	payload := revisionPayload{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Template:   *NormalizeTemplate(template),
	}
	data, err := json.Marshal(&payload)
	if err != nil {
		return nil, fmt.Errorf("could not encode PodCliqueSet revision: %w", err)
	}
	return data, nil
}
