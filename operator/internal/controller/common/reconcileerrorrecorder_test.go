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
	"errors"
	"testing"
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestRecordErrors tests that the errors of a step result replace status.lastErrors of the stored object, and
// that a result without errors clears it.
func TestRecordErrors(t *testing.T) {
	observedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	firstErr := &groveerr.GroveError{Code: "ERR_FIRST", Operation: "Sync", Message: "first failure", ObservedAt: observedAt}
	secondErr := &groveerr.GroveError{Code: "ERR_SECOND", Operation: "Delete", Message: "second failure", Cause: errors.New("root cause"), ObservedAt: observedAt.Add(time.Minute)}
	wantLastErrors := []grovecorev1beta1.LastError{
		{Code: "ERR_FIRST", Description: firstErr.Error(), ObservedAt: metav1.NewTime(firstErr.ObservedAt)},
		{Code: "ERR_SECOND", Description: secondErr.Error(), ObservedAt: metav1.NewTime(secondErr.ObservedAt)},
	}
	previousLastErrors := []grovecorev1beta1.LastError{
		{Code: "ERR_PREVIOUS", Description: "previous failure", ObservedAt: metav1.NewTime(observedAt.Add(-time.Hour))},
	}

	tests := []struct {
		name               string
		existingLastErrors []grovecorev1beta1.LastError
		result             *ReconcileStepResult
		want               []grovecorev1beta1.LastError
	}{
		{
			name:   "result with errors writes lastErrors",
			result: ptr.To(ReconcileWithErrors("sync failed", firstErr, secondErr)),
			want:   wantLastErrors,
		},
		{
			name:               "result with errors replaces previously recorded errors",
			existingLastErrors: previousLastErrors,
			result:             ptr.To(ReconcileWithErrors("sync failed", firstErr, secondErr)),
			want:               wantLastErrors,
		},
		{
			name:               "nil result clears previously recorded errors",
			existingLastErrors: previousLastErrors,
		},
		{
			name:               "result without errors clears previously recorded errors",
			existingLastErrors: previousLastErrors,
			result:             ptr.To(ContinueReconcile()),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := newPCSWithLastErrors(tc.existingLastErrors)
			cl := testutils.NewTestClientBuilder().WithObjects(pcs).WithStatusSubresource(pcs).Build()
			obj := getPCS(t, cl, pcs)

			require.NoError(t, NewReconcileErrorRecorder(cl).RecordErrors(t.Context(), obj, tc.result))

			assertLastErrors(t, tc.want, getPCS(t, cl, pcs).Status.LastErrors)
		})
	}
}

// TestRecordErrorsReturnsPatchError tests that a failed status patch is returned and leaves the stored errors as
// they were.
func TestRecordErrorsReturnsPatchError(t *testing.T) {
	previousLastErrors := []grovecorev1beta1.LastError{
		{Code: "ERR_PREVIOUS", Description: "previous failure", ObservedAt: metav1.NewTime(time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC))},
	}
	pcs := newPCSWithLastErrors(previousLastErrors)
	patchErr := apierrors.NewServiceUnavailable("status patch unavailable")
	cl := testutils.NewTestClientBuilder().
		WithObjects(pcs).
		WithStatusSubresource(pcs).
		RecordErrorForObjects(testutils.ClientMethodStatusPatch, patchErr, client.ObjectKeyFromObject(pcs)).
		Build()
	obj := getPCS(t, cl, pcs)
	result := ReconcileWithErrors("sync failed", groveerr.New("ERR_NEW", "Sync", "new failure"))

	err := NewReconcileErrorRecorder(cl).RecordErrors(t.Context(), obj, &result)

	require.ErrorIs(t, err, patchErr)
	assertLastErrors(t, previousLastErrors, getPCS(t, cl, pcs).Status.LastErrors)
}

func newPCSWithLastErrors(lastErrors []grovecorev1beta1.LastError) *grovecorev1beta1.PodCliqueSet {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "test-ns", "test-pcs-uid").Build()
	pcs.Status.LastErrors = lastErrors
	return pcs
}

// getPCS reads the stored PodCliqueSet, so that assertions see what was persisted and not the in-memory object.
func getPCS(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) *grovecorev1beta1.PodCliqueSet {
	t.Helper()
	stored := &grovecorev1beta1.PodCliqueSet{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
	return stored
}

// assertLastErrors compares ObservedAt as an instant, because a stored time is read back in the local time zone.
func assertLastErrors(t *testing.T, want, got []grovecorev1beta1.LastError) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		assert.Equal(t, want[i].Code, got[i].Code)
		assert.Equal(t, want[i].Description, got[i].Description)
		assert.True(t, want[i].ObservedAt.Equal(&got[i].ObservedAt), "observedAt: want %s, got %s", want[i].ObservedAt, got[i].ObservedAt)
	}
}
