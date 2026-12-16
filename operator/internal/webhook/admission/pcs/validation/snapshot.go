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
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"k8s.io/apimachinery/pkg/util/sets"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const (
	maxGroupSnapshotMembers         = 256
	maxGroupSnapshotDeadlineSeconds = 86400
)

func validateSnapshotConfiguration(template *v1beta1.PodCliqueSetTemplateSpec, path *field.Path) field.ErrorList {
	cliqueIndices := make(map[string]int, len(template.Cliques))
	groupedCliques := sets.New[string]()
	var errs field.ErrorList
	for i, clique := range template.Cliques {
		if clique != nil {
			cliqueIndices[clique.Name] = i
		}
	}
	for i := range template.PodCliqueScalingGroupConfigs {
		group := &template.PodCliqueScalingGroupConfigs[i]
		groupedCliques.Insert(group.CliqueNames...)
		errs = append(errs, validateGroupSnapshot(template, group, cliqueIndices, path, i)...)
	}
	for i, clique := range template.Cliques {
		if clique == nil || clique.Spec.Snapshot == nil {
			continue
		}
		snapshot := clique.Spec.Snapshot
		snapshotPath := path.Child("cliques").Index(i).Child("spec", "snapshot")
		errs = append(errs, validateSnapshotContainers(&clique.Spec, snapshotPath)...)
		if !groupedCliques.Has(clique.Name) {
			errs = append(errs, validateSnapshotRef(snapshot.SnapshotRef, snapshotPath)...)
			if len(snapshot.MemberIDs) > 0 {
				errs = append(errs, field.Forbidden(snapshotPath.Child("memberIDs"), "requires a PodCliqueScalingGroup with snapshotRef"))
			}
		}
	}
	return errs
}

func validateGroupSnapshot(template *v1beta1.PodCliqueSetTemplateSpec, group *v1beta1.PodCliqueScalingGroupConfig,
	cliqueIndices map[string]int, path *field.Path, groupIndex int) field.ErrorList {
	groupPath := path.Child("podCliqueScalingGroups").Index(groupIndex).Child("snapshot")
	var errs field.ErrorList
	var count, offset int64
	// Generated IDs have no field path. Keep the path of each override so a
	// clash can point to the field the user can change.
	ids := make(map[string]*field.Path)
	if group.Snapshot != nil {
		errs = append(errs, validateSnapshotRef(group.Snapshot.SnapshotRef, groupPath)...)
		if deadline := group.Snapshot.CaptureDeadlineSeconds; deadline != nil && *deadline > maxGroupSnapshotDeadlineSeconds {
			errs = append(errs, field.Invalid(groupPath.Child("captureDeadlineSeconds"), *deadline, "must be at most 86400 for a group capture"))
		}
	}
	for _, name := range group.CliqueNames {
		i, exists := cliqueIndices[name]
		if !exists {
			continue
		}
		clique := template.Cliques[i]
		replicas := max(int64(clique.Spec.Replicas), 0)
		start := offset
		offset += replicas
		snapshot := clique.Spec.Snapshot
		if snapshot == nil {
			continue
		}
		snapshotPath := path.Child("cliques").Index(i).Child("spec", "snapshot")
		if group.Snapshot == nil {
			errs = append(errs, field.Forbidden(snapshotPath, "requires snapshot configuration on the owning PodCliqueScalingGroup"))
			continue
		}
		if snapshot.SnapshotPolicy != (v1beta1.SnapshotPolicy{}) {
			errs = append(errs, field.Forbidden(snapshotPath, "startupPolicy, snapshotRef, and captureDeadlineSeconds belong on the owning PodCliqueScalingGroup"))
		}
		count += replicas
		if len(snapshot.MemberIDs) == 0 {
			// Only participating cliques contribute IDs. Every clique contributes to the index offsets.
			for j := range min(replicas, maxGroupSnapshotMembers) {
				id := strconv.FormatInt(start+j, 10)
				if override := ids[id]; override != nil {
					errs = append(errs, field.Duplicate(override, id))
				}
				ids[id] = nil
			}
			continue
		}
		memberPath := snapshotPath.Child("memberIDs")
		if group.Snapshot.SnapshotRef == "" {
			errs = append(errs, field.Forbidden(memberPath, "requires snapshotRef on the owning PodCliqueScalingGroup"))
		}
		if int64(len(snapshot.MemberIDs)) != replicas {
			errs = append(errs, field.Invalid(memberPath, snapshot.MemberIDs, "must have one ID per Pod in the clique"))
		}
		for j, id := range snapshot.MemberIDs {
			if _, exists := ids[id]; exists {
				errs = append(errs, field.Duplicate(memberPath.Index(j), id))
				continue
			}
			ids[id] = memberPath.Index(j)
		}
	}
	if group.Snapshot != nil {
		if count == 0 {
			errs = append(errs, field.Required(groupPath, "at least one member clique must configure snapshot"))
		} else if count > maxGroupSnapshotMembers {
			errs = append(errs, field.Invalid(groupPath, count, fmt.Sprintf("a group capture supports at most %d Pods", maxGroupSnapshotMembers)))
		}
	}
	return errs
}

func validateSnapshotContainers(spec *v1beta1.PodCliqueSpec, path *field.Path) field.ErrorList {
	names := sets.New[string]()
	targets := sets.New[string]()
	var errs field.ErrorList
	for _, container := range spec.PodSpec.Containers {
		names.Insert(container.Name)
	}
	for i, container := range spec.Snapshot.Containers {
		containerPath := path.Child("containers").Index(i)
		if !names.Has(container.Name) {
			errs = append(errs, field.NotFound(containerPath.Child("name"), container.Name))
		}
		targets.Insert(container.Name)
		if settings := container.Settings; settings != nil && len(settings.Raw) > 0 {
			var values map[string]json.RawMessage
			settingsPath := containerPath.Child("settings")
			if err := json.Unmarshal(settings.Raw, &values); err != nil {
				errs = append(errs, field.Invalid(settingsPath, nil, "must be a JSON object"))
			} else if _, exists := values["name"]; exists {
				errs = append(errs, field.Forbidden(settingsPath.Child("name"), "set the name on the snapshot container entry"))
			}
		}
	}
	for i, name := range spec.Snapshot.AdditionalContainers {
		containerPath := path.Child("additionalContainers").Index(i)
		if !names.Has(name) {
			errs = append(errs, field.NotFound(containerPath, name))
		}
		if targets.Has(name) {
			errs = append(errs, field.Forbidden(containerPath, "a capture target cannot be an additional container"))
		}
	}
	return errs
}

func validateSnapshotRef(ref string, path *field.Path) field.ErrorList {
	if ref != "" {
		if msgs := k8svalidation.IsDNS1123Subdomain(ref); len(msgs) != 0 {
			return field.ErrorList{field.Invalid(path.Child("snapshotRef"), ref, strings.Join(msgs, ", "))}
		}
	}
	return nil
}
