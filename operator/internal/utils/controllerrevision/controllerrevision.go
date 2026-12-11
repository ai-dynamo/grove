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

// Package controllerrevision reads Grove-owned ControllerRevisions and encodes and decodes their
// PodCliqueSet template snapshots. Snapshots contain only the fields selected by NormalizeTemplate.
package controllerrevision

import (
	"context"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ListOwned returns the ControllerRevisions controlled by the PodCliqueSet.
// A revision left behind by a deleted PodCliqueSet of the same name is skipped.
func ListOwned(ctx context.Context, reader client.Reader, pcs metav1.Object) ([]appsv1.ControllerRevision, error) {
	list := &appsv1.ControllerRevisionList{}
	if err := reader.List(ctx, list, client.InNamespace(pcs.GetNamespace()), client.MatchingLabels(apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.GetName()))); err != nil {
		return nil, err
	}
	owned := make([]appsv1.ControllerRevision, 0, len(list.Items))
	for i := range list.Items {
		if metav1.IsControlledBy(&list.Items[i], pcs) {
			owned = append(owned, list.Items[i])
		}
	}
	return owned, nil
}

// FindByName returns the revision with the given name, or nil.
func FindByName(controllerRevisions []appsv1.ControllerRevision, name string) *appsv1.ControllerRevision {
	for i := range controllerRevisions {
		if controllerRevisions[i].Name == name {
			return &controllerRevisions[i]
		}
	}
	return nil
}

// FindByGenerationHash returns the newest revision recorded with generationHash, or nil. Revisions of one generation
// share their pod templates and scheduling configuration.
func FindByGenerationHash(controllerRevisions []appsv1.ControllerRevision, generationHash string) *appsv1.ControllerRevision {
	var found *appsv1.ControllerRevision
	for i := range controllerRevisions {
		if GenerationHash(&controllerRevisions[i]) != generationHash {
			continue
		}
		if found == nil || controllerRevisions[i].Revision > found.Revision {
			found = &controllerRevisions[i]
		}
	}
	return found
}

// GenerationHash returns the PodCliqueSet generation hash recorded on the revision, or "".
func GenerationHash(controllerRevision *appsv1.ControllerRevision) string {
	return controllerRevision.Annotations[apiconstants.AnnotationPodCliqueSetGenerationHash]
}
