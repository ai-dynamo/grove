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

// Package controllerrevision lists Grove-owned ControllerRevisions and encodes and decodes
// their immutable PodCliqueSet revision config and hash identities.
package controllerrevision

import (
	"cmp"
	"context"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"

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

// SortNewestFirst returns pointers to revisions ordered newest-first by Revision descending,
// CreationTimestamp descending, and Name descending, without mutating the input slice.
func SortNewestFirst(revisions []appsv1.ControllerRevision) []*appsv1.ControllerRevision {
	ordered := make([]*appsv1.ControllerRevision, len(revisions))
	for i := range revisions {
		ordered[i] = &revisions[i]
	}
	slices.SortFunc(ordered, func(a, b *appsv1.ControllerRevision) int {
		if c := cmp.Compare(b.Revision, a.Revision); c != 0 {
			return c
		}
		if c := b.CreationTimestamp.Compare(a.CreationTimestamp.Time); c != 0 {
			return c
		}
		return cmp.Compare(b.Name, a.Name)
	})
	return ordered
}
