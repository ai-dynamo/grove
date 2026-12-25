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

package common

import (
	"testing"
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestReconcileErrorRecorder checks the errors persisted on a PodCliqueSet after a reconcile step.
func TestReconcileErrorRecorder(t *testing.T) {
	t.Parallel()

	previous := grovecorev1beta1.LastError{
		Code: "ERR_PREVIOUS", Description: "previous failure", ObservedAt: metav1.NewTime(time.Unix(100, 0)),
	}
	createErr := &groveerr.GroveError{
		Code: "ERR_CREATE", Operation: "create", Message: "could not create PodGang", ObservedAt: time.Unix(200, 0),
	}
	updateErr := &groveerr.GroveError{
		Code: "ERR_UPDATE", Operation: "update", Message: "could not update Service", ObservedAt: time.Unix(300, 0),
	}

	for _, tt := range []struct {
		name     string
		result   *ReconcileStepResult
		patchErr *apierrors.StatusError
		want     []grovecorev1beta1.LastError
	}{
		{
			name:   "replaces previous errors with the current step errors",
			result: new(ReconcileWithErrors("sync components", createErr, updateErr)),
			want: []grovecorev1beta1.LastError{
				{Code: createErr.Code, Description: createErr.Error(), ObservedAt: metav1.NewTime(createErr.ObservedAt)},
				{Code: updateErr.Code, Description: updateErr.Error(), ObservedAt: metav1.NewTime(updateErr.ObservedAt)},
			},
		},
		{name: "clears previous errors for a nil result"},
		{name: "clears previous errors for a successful step", result: new(DoNotRequeue())},
		{
			name:     "returns the status patch error and leaves stored errors intact",
			patchErr: testutils.TestAPIInternalErr,
			want:     []grovecorev1beta1.LastError{previous},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pcs := testutils.NewPodCliqueSetBuilder("test", "default", "uid").Build()
			pcs.Status.LastErrors = []grovecorev1beta1.LastError{previous}
			key := client.ObjectKeyFromObject(pcs)
			cl := testutils.NewTestClientBuilder().
				WithObjects(pcs).
				WithStatusSubresource(pcs).
				RecordErrorForObjects(testutils.ClientMethodStatusPatch, tt.patchErr, key).
				Build()

			err := NewReconcileErrorRecorder(cl).RecordErrors(t.Context(), pcs, tt.result)
			if tt.patchErr != nil {
				require.ErrorIs(t, err, tt.patchErr)
			} else {
				require.NoError(t, err)
			}

			stored := &grovecorev1beta1.PodCliqueSet{}
			require.NoError(t, cl.Get(t.Context(), key, stored))
			if diff := cmp.Diff(tt.want, stored.Status.LastErrors); diff != "" {
				t.Errorf("stored lastErrors mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
