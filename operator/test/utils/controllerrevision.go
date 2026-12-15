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

package utils

import (
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// NewControllerRevision constructs an owned revision fixture with an explicit name
// and encoded data. It does not reproduce the controller's naming or history policy.
func NewControllerRevision(name string, pcs *grovecorev1beta1.PodCliqueSet, data []byte, revisionNumber int64) *appsv1.ControllerRevision {
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: pcs.Namespace,
			UID:       uuid.NewUUID(),
			Labels:    apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(pcs, grovecorev1beta1.SchemeGroupVersion.WithKind(apiconstants.KindPodCliqueSet)),
			},
		},
		Data:     runtime.RawExtension{Raw: slices.Clone(data)},
		Revision: revisionNumber,
	}
}
