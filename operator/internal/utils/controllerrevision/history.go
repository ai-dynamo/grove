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
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// maxNameLength keeps a revision name usable as a label value.
const maxNameLength = 63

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

// FindForTemplate returns the revision whose stored template is semantically equal to template, or nil.
// Revisions that cannot be decoded are skipped.
func FindForTemplate(controllerRevisions []appsv1.ControllerRevision, template *grovecorev1beta1.PodCliqueSetTemplateSpec) *appsv1.ControllerRevision {
	normalized := NormalizeTemplate(template)
	var found *appsv1.ControllerRevision
	for i := range controllerRevisions {
		stored, err := Template(&controllerRevisions[i])
		if err == nil && apiequality.Semantic.DeepEqual(stored, normalized) {
			// Only one revision should match. Prefer the newest if history holds duplicates.
			if found == nil || controllerRevisions[i].Revision > found.Revision {
				found = &controllerRevisions[i]
			}
		}
	}
	return found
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

// NextRevisionNumber returns the number that the next new revision gets.
func NextRevisionNumber(controllerRevisions []appsv1.ControllerRevision) int64 {
	var next int64 = 1
	for i := range controllerRevisions {
		if controllerRevisions[i].Revision >= next {
			next = controllerRevisions[i].Revision + 1
		}
	}
	return next
}

// GenerationHash returns the PodCliqueSet generation hash recorded on the revision, or "".
func GenerationHash(controllerRevision *appsv1.ControllerRevision) string {
	return controllerRevision.Annotations[apicommon.LabelPodCliqueSetGenerationHash]
}

// EnsureForTemplate returns the revision that stores the PodCliqueSet template and is the newest in history,
// along with whether a ControllerRevision was created or renumbered.
//   - An equivalent revision is reused. It gets the next revision number if it is not the newest.
//   - Otherwise a revision is created.
//
// generationHashFor returns the generation hash recorded on a created revision, given the revision's name. It is the
// generation hash of the children built from the template. It is called only when a revision is created, since a
// reused revision keeps the one recorded when it was created.
func EnsureForTemplate(ctx context.Context, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet, controllerRevisions []appsv1.ControllerRevision, generationHashFor func(revisionName string) string) (*appsv1.ControllerRevision, bool, error) {
	nextRevisionNumber := NextRevisionNumber(controllerRevisions)
	if existing := FindForTemplate(controllerRevisions, &pcs.Spec.Template); existing != nil {
		controllerRevision := existing.DeepCopy()
		if controllerRevision.Revision == nextRevisionNumber-1 {
			return controllerRevision, false, nil
		}
		controllerRevision.Revision = nextRevisionNumber
		if err := cl.Update(ctx, controllerRevision); err != nil {
			return nil, false, err
		}
		return controllerRevision, true, nil
	}
	data, err := EncodeTemplate(&pcs.Spec.Template)
	if err != nil {
		return nil, false, err
	}
	created, err := create(ctx, cl, pcs, data, nextRevisionNumber, generationHashFor)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// create creates the revision for data. The name is a content hash plus a collision count.
// A clash with a revision of the PodCliqueSet holding the same data adopts it. Any other clash bumps the
// collision count, so a foreign object holding the hashed name cannot block creation.
func create(ctx context.Context, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet, data []byte, revisionNumber int64, generationHashFor func(revisionName string) string) (*appsv1.ControllerRevision, error) {
	for collisionCount := int32(0); ; collisionCount++ {
		controllerRevision := Build(pcs, data, revisionNumber, collisionCount)
		if generationHash := generationHashFor(controllerRevision.Name); generationHash != "" {
			controllerRevision.Annotations = map[string]string{apicommon.LabelPodCliqueSetGenerationHash: generationHash}
		}
		err := cl.Create(ctx, controllerRevision)
		if err == nil {
			return controllerRevision, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return nil, err
		}
		existing := &appsv1.ControllerRevision{}
		if getErr := cl.Get(ctx, client.ObjectKeyFromObject(controllerRevision), existing); getErr != nil {
			return nil, getErr
		}
		if bytes.Equal(existing.Data.Raw, data) && metav1.IsControlledBy(existing, pcs) {
			return existing, nil
		}
		if collisionCount == int32(1<<31-1) {
			return nil, fmt.Errorf("ControllerRevision collision count overflow for PodCliqueSet %s", client.ObjectKeyFromObject(pcs))
		}
	}
}

// Build returns a ControllerRevision of the PodCliqueSet that stores data.
func Build(pcs *grovecorev1beta1.PodCliqueSet, data []byte, revisionNumber int64, collisionCount int32) *appsv1.ControllerRevision {
	hash := hashData(data, collisionCount)
	labels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)
	labels[apicommon.LabelControllerRevisionDataHash] = hash
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      Name(pcs.Name, hash),
			Namespace: pcs.Namespace,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(pcs, schema.GroupVersionKind{
				Group: grovecorev1beta1.SchemeGroupVersion.Group, Version: grovecorev1beta1.SchemeGroupVersion.Version, Kind: apiconstants.KindPodCliqueSet,
			})},
		},
		Data:     runtime.RawExtension{Raw: data},
		Revision: revisionNumber,
	}
}

// Name returns the revision name for a PodCliqueSet and a data hash. It fits in a label value.
func Name(pcsName, hash string) string {
	suffix := "-" + hash
	maxPrefixLength := maxNameLength - len(suffix)
	if len(pcsName) > maxPrefixLength {
		pcsName = strings.TrimRight(pcsName[:maxPrefixLength], "-.")
	}
	if pcsName == "" {
		return hash
	}
	return pcsName + suffix
}

func hashData(data []byte, collisionCount int32) string {
	hasher := fnv.New64a()
	_, _ = hasher.Write(data)
	_ = binary.Write(hasher, binary.LittleEndian, collisionCount)
	return utilrand.SafeEncodeString(strconv.FormatUint(hasher.Sum64(), 10))
}
