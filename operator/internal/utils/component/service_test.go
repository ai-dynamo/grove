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
	"maps"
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

// TestGetHeadlessServicesByPCSReplicaIndex tests which headless Services are selected for a PodCliqueSet and
// how they are grouped by replica index.
func TestGetHeadlessServicesByPCSReplicaIndex(t *testing.T) {
	pcsObjectMeta := metav1.ObjectMeta{Name: "test-pcs", Namespace: "test-ns", UID: "current-pcs-uid"}
	const previousPCSUID = types.UID("previous-pcs-uid")

	tests := []struct {
		name     string
		services []client.Object
		// wantNames maps each expected replica index to the names of the Services in that group.
		wantNames map[int][]string
		// wantErrContains lists the substrings expected in the error. No error is expected when it is empty.
		wantErrContains []string
	}{
		{
			name: "groups Services by replica index",
			services: []client.Object{
				newTestHeadlessService("svc-a", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "0"}),
				newTestHeadlessService("svc-b", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "0"}),
				newTestHeadlessService("svc-c", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "2"}),
			},
			wantNames: map[int][]string{0: {"svc-a", "svc-b"}, 2: {"svc-c"}},
		},
		{
			name: "ignores a Service with matching labels but a different controller",
			services: []client.Object{
				newTestHeadlessService("current", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "0"}),
				newTestHeadlessService("previous", pcsObjectMeta, previousPCSUID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "0"}),
			},
			wantNames: map[int][]string{0: {"current"}},
		},
		{
			name: "ignores a Service of another component",
			services: []client.Object{
				newTestHeadlessService("other-component", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{
					apicommon.LabelComponentKey:             "other-component",
					apicommon.LabelPodCliqueSetReplicaIndex: "0",
				}),
			},
			wantNames: map[int][]string{},
		},
		{
			name: "missing replica-index label is an error",
			services: []client.Object{
				newTestHeadlessService("no-index", pcsObjectMeta, pcsObjectMeta.UID, nil),
			},
			wantErrContains: []string{"test-ns/no-index", "has no " + apicommon.LabelPodCliqueSetReplicaIndex + " label"},
		},
		{
			name: "non-integer replica-index label is an error",
			services: []client.Object{
				newTestHeadlessService("bad-index", pcsObjectMeta, pcsObjectMeta.UID, map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "abc"}),
			},
			wantErrContains: []string{"test-ns/bad-index", apicommon.LabelPodCliqueSetReplicaIndex, `not a valid integer: "abc"`},
		},
		{
			name:      "no Services returns an empty map",
			wantNames: map[int][]string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := testutils.SetupFakeClient(tc.services...)

			servicesByIndex, err := GetHeadlessServicesByPCSReplicaIndex(t.Context(), cl, pcsObjectMeta)

			if len(tc.wantErrContains) > 0 {
				require.Error(t, err)
				for _, want := range tc.wantErrContains {
					assert.Contains(t, err.Error(), want)
				}
				assert.Nil(t, servicesByIndex)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, servicesByIndex)
			require.Len(t, servicesByIndex, len(tc.wantNames))
			for replicaIndex, wantNames := range tc.wantNames {
				var names []string
				for _, service := range servicesByIndex[replicaIndex] {
					names = append(names, service.Name)
				}
				assert.ElementsMatch(t, wantNames, names, "replica index %d", replicaIndex)
			}
		})
	}
}

func TestGetHeadlessServicesByPCSReplicaIndexPropagatesListError(t *testing.T) {
	pcsObjectMeta := metav1.ObjectMeta{Name: "test-pcs", Namespace: "test-ns", UID: "current-pcs-uid"}
	selectorLabels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name)
	selectorLabels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService
	listErr := apierrors.NewServiceUnavailable("service list unavailable")
	cl := testutils.NewTestClientBuilder().RecordErrorForObjectsMatchingLabels(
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

// newTestHeadlessService returns a Service carrying the headless Service labels of the given PodCliqueSet and
// controlled by a PodCliqueSet of the same name with controllerUID. Entries in extraLabels are added last, so
// they can override the defaults.
func newTestHeadlessService(name string, pcsObjectMeta metav1.ObjectMeta, controllerUID types.UID, extraLabels map[string]string) *corev1.Service {
	labels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjectMeta.Name)
	labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService
	maps.Copy(labels, extraLabels)
	return &corev1.Service{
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
	}
}
