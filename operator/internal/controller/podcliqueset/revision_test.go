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

package podcliqueset

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// newRevisionHistory returns a PodCliqueSet and its revisions numbered 1 to count. The last one is UpdateRevision.
func newRevisionHistory(t *testing.T, count int64) (*grovecorev1beta1.PodCliqueSet, []*appsv1.ControllerRevision) {
	t.Helper()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).Build()
	revisions := make([]*appsv1.ControllerRevision, 0, count)
	for number := int64(1); number <= count; number++ {
		template := pcs.Spec.Template.DeepCopy()
		template.PriorityClassName = fmt.Sprintf("priority-%d", number)
		data, err := controllerrevision.EncodeTemplate(template)
		require.NoError(t, err)
		revision := controllerrevision.Build(pcs, data, number, 0)
		revision.UID = uuid.NewUUID()
		revisions = append(revisions, revision)
		pcs.Status.UpdateRevision = revision.Name
	}
	return pcs, revisions
}

func revisionObjects(pcs *grovecorev1beta1.PodCliqueSet, revisions []*appsv1.ControllerRevision, extra ...client.Object) []client.Object {
	objects := []client.Object{pcs}
	for _, revision := range revisions {
		objects = append(objects, revision)
	}
	return append(objects, extra...)
}

func ownedRevisionNumbers(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) []int64 {
	t.Helper()
	revisions, err := controllerrevision.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	numbers := make([]int64, 0, len(revisions))
	for _, revision := range revisions {
		numbers = append(numbers, revision.Revision)
	}
	slices.Sort(numbers)
	return numbers
}

func TestCleanupControllerRevisionsKeepsTenBeforeUpdateRevision(t *testing.T) {
	for _, count := range []int64{10, 11, 12, 15} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, count)
			// Matching labels alone must not allow deleting another owner's revision.
			foreign := controllerrevision.Build(pcs, []byte(`{}`), 1, 0)
			foreign.Name = "foreign"
			foreign.OwnerReferences[0].UID = uuid.NewUUID()
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, foreign)...)
			r := &Reconciler{client: fakeClient}

			require.False(t, r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs).HasErrors())
			require.False(t, r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs).HasErrors())

			var expected []int64
			for number := max(int64(1), count-10); number <= count; number++ {
				expected = append(expected, number)
			}
			assert.Equal(t, expected, ownedRevisionNumbers(t, fakeClient, pcs))
			assert.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), &appsv1.ControllerRevision{}))
		})
	}
}

func TestCleanupControllerRevisionsDefersWhileUpdateInProgress(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 15)
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: metav1.Now()}
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
	r := &Reconciler{client: fakeClient}

	require.False(t, r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs).HasErrors())
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 15)

	pcs.Status.UpdateProgress.UpdateEndedAt = new(metav1.Now())
	require.False(t, r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs).HasErrors())
	assert.Len(t, ownedRevisionNumbers(t, fakeClient, pcs), 11)
}

// CurrentRevision and revisions that children were built from are never deleted.
func TestCleanupControllerRevisionsKeepsReferencedRevisions(t *testing.T) {
	pcs, revisions := newRevisionHistory(t, 15)
	pcs.Status.CurrentRevision = revisions[0].Name
	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcs.UID, "worker", testNamespace, 0).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[1].Name}).
		Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSName+"-0-sga", testNamespace, testPCSName, 0).
		WithOwnerReference(apiconstants.KindPodCliqueSet, testPCSName, pcs.UID).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: revisions[2].Name}).
		Build()
	fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions, pclq, pcsg)...)
	r := &Reconciler{client: fakeClient}

	require.False(t, r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs).HasErrors())
	assert.Equal(t, []int64{1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, ownedRevisionNumbers(t, fakeClient, pcs))
}

func TestCleanupControllerRevisionsDeletionErrors(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("notFound=%t", missing), func(t *testing.T) {
			pcs, revisions := newRevisionHistory(t, 13)
			failing := revisions[0]
			deleteErr := errors.New("delete failed")
			if missing {
				deleteErr = apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "controllerrevisions"}, failing.Name)
			}
			fakeClient := testutils.SetupFakeClient(revisionObjects(pcs, revisions)...)
			r := &Reconciler{client: interceptor.NewClient(fakeClient, interceptor.Funcs{
				Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if obj.GetName() == failing.Name {
						options := &client.DeleteOptions{}
						options.ApplyOptions(opts)
						require.NotNil(t, options.Preconditions)
						assert.Equal(t, obj.GetUID(), *options.Preconditions.UID)
						assert.Equal(t, obj.GetResourceVersion(), *options.Preconditions.ResourceVersion)
						return deleteErr
					}
					return cl.Delete(ctx, obj, opts...)
				},
			})}

			result := r.cleanupControllerRevisions(t.Context(), logr.Discard(), pcs)
			assert.Equal(t, !missing, result.HasErrors())
			assert.True(t, apierrors.IsNotFound(fakeClient.Get(t.Context(), client.ObjectKeyFromObject(revisions[1]), &appsv1.ControllerRevision{})))
		})
	}
}
