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
	"slices"
	"strings"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
)

// revisionPayload is the versioned template snapshot stored in ControllerRevision.Data.
type revisionPayload struct {
	APIVersion string                                    `json:"apiVersion"`
	Template   grovecorev1beta1.PodCliqueSetTemplateSpec `json:"podCliqueSetTemplateSpec"`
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

// NormalizeTemplate returns a canonical deep copy of template for deterministic encoding and semantic comparison.
// All fields of PodCliqueSetTemplateSpec are preserved. Cliques are sorted by name only when StartupType is
// nil or CliqueStartupTypeAnyOrder; InOrder and Explicit preserve clique order because startup chains depend on it.
// PodCliqueScalingGroupConfigs are sorted by name so slice order does not produce different revisions.
// PodCliqueSet metadata.labels and metadata.annotations are outside spec.template and are not included in the
// revision snapshot.
func NormalizeTemplate(template *grovecorev1beta1.PodCliqueSetTemplateSpec) *grovecorev1beta1.PodCliqueSetTemplateSpec {
	normalized := template.DeepCopy()
	normalized.Cliques = slices.DeleteFunc(normalized.Cliques, func(clique *grovecorev1beta1.PodCliqueTemplateSpec) bool {
		return clique == nil
	})
	if componentutils.StartupOrderingFor(normalized.StartupType).CanSortCliques() {
		slices.SortFunc(normalized.Cliques, func(a, b *grovecorev1beta1.PodCliqueTemplateSpec) int {
			return strings.Compare(a.Name, b.Name)
		})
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
