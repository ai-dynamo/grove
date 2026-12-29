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
	"slices"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestGetHeadlessServicesByPCSReplicaIndex(t *testing.T) {
	pcsObjectMeta := metav1.ObjectMeta{Name: "test-pcs", Namespace: "test-ns", UID: "current-pcs-uid"}
	withoutReplicaIndexLabel := func(svc *corev1.Service) {
		delete(svc.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
	}
	inOtherNamespace := func(svc *corev1.Service) {
		svc.Namespace = "other-ns"
	}
	withOtherComponent := func(svc *corev1.Service) {
		svc.Labels[apicommon.LabelComponentKey] = "other-service"
	}

	tests := []struct {
		name             string
		services         []client.Object
		wantNamesByIndex map[int][]string
		wantErrContains  []string
	}{
		{
			name: "groups Services by PCS replica index",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0-a", "0", pcsObjectMeta.UID),
				newHeadlessService(pcsObjectMeta, "svc-0-b", "0", pcsObjectMeta.UID),
				newHeadlessService(pcsObjectMeta, "svc-1", "1", pcsObjectMeta.UID),
			},
			wantNamesByIndex: map[int][]string{0: {"svc-0-a", "svc-0-b"}, 1: {"svc-1"}},
		},
		{
			name: "ignores Services with matching labels but a different controller",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0", "0", pcsObjectMeta.UID),
				newHeadlessService(pcsObjectMeta, "svc-previous-owner", "1", "previous-pcs-uid"),
			},
			wantNamesByIndex: map[int][]string{0: {"svc-0"}},
		},
		{
			name: "ignores Services in a different namespace",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0", "0", pcsObjectMeta.UID),
				newHeadlessService(pcsObjectMeta, "svc-other-namespace", "1", pcsObjectMeta.UID, inOtherNamespace),
			},
			wantNamesByIndex: map[int][]string{0: {"svc-0"}},
		},
		{
			name: "ignores Services of a different component",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0", "0", pcsObjectMeta.UID),
				newHeadlessService(pcsObjectMeta, "svc-other-component", "1", pcsObjectMeta.UID, withOtherComponent),
			},
			wantNamesByIndex: map[int][]string{0: {"svc-0"}},
		},
		{
			name: "missing replica-index label is an error",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0", "0", pcsObjectMeta.UID, withoutReplicaIndexLabel),
			},
			wantErrContains: []string{"test-ns/svc-0", "has no " + apicommon.LabelPodCliqueSetReplicaIndex + " label"},
		},
		{
			name: "non-integer replica-index label is an error",
			services: []client.Object{
				newHeadlessService(pcsObjectMeta, "svc-0", "abc", pcsObjectMeta.UID),
			},
			wantErrContains: []string{"test-ns/svc-0", apicommon.LabelPodCliqueSetReplicaIndex, "is not a valid integer", `"abc"`},
		},
		{
			name:             "returns an empty map when no Services exist",
			wantNamesByIndex: map[int][]string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := testutils.SetupFakeClient(tc.services...)

			servicesByIndex, err := GetHeadlessServicesByPCSReplicaIndex(t.Context(), cl, pcsObjectMeta)

			if len(tc.wantErrContains) > 0 {
				require.Error(t, err)
				for _, want := range tc.wantErrContains {
					assert.ErrorContains(t, err, want)
				}
				assert.Nil(t, servicesByIndex)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, servicesByIndex)
			namesByIndex := make(map[int][]string, len(servicesByIndex))
			for index, services := range servicesByIndex {
				for _, svc := range services {
					namesByIndex[index] = append(namesByIndex[index], svc.Name)
				}
				slices.Sort(namesByIndex[index])
			}
			assert.Equal(t, tc.wantNamesByIndex, namesByIndex)
		})
	}
}

func TestGetHeadlessServicesByPCSReplicaIndexPropagatesListError(t *testing.T) {
	pcsObjectMeta := metav1.ObjectMeta{Name: "test-pcs", Namespace: "test-ns", UID: "current-pcs-uid"}
	selectorLabels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name)
	selectorLabels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService
	listErr := apierrors.NewServiceUnavailable("service list unavailable")
	cl := testutils.NewTestClientBuilder().
		WithObjects(newHeadlessService(pcsObjectMeta, "svc-0", "0", pcsObjectMeta.UID)).
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcsObjectMeta.Namespace},
			corev1.SchemeGroupVersion.WithKind("ServiceList"),
			selectorLabels,
			listErr,
		).Build()

	servicesByIndex, err := GetHeadlessServicesByPCSReplicaIndex(t.Context(), cl, pcsObjectMeta)

	require.ErrorIs(t, err, listErr)
	assert.Nil(t, servicesByIndex)
}

func newHeadlessService(pcsObjectMeta metav1.ObjectMeta, name, pcsReplicaIndex string, controllerUID types.UID, opts ...func(*corev1.Service)) *corev1.Service {
	labels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name)
	labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService
	labels[apicommon.LabelPodCliqueSetReplicaIndex] = pcsReplicaIndex
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: pcsObjectMeta.Namespace,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
				Kind:       constants.KindPodCliqueSet,
				Name:       pcsObjectMeta.Name,
				UID:        controllerUID,
				Controller: ptr.To(true),
			}},
		},
		Spec: corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone},
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}
