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
	"testing"
	"time"

	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// TestListOwnedSkipsForeignRevisions verifies that a revision of another PodCliqueSet with the same name is not listed.
func TestListOwnedSkipsForeignRevisions(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).Build()
	owned := testutils.NewControllerRevision("owned", pcs, []byte("{}"), 1)
	foreign := testutils.NewControllerRevision("foreign", pcs, []byte("{}"), 2)
	foreign.OwnerReferences[0].UID = uuid.NewUUID()
	cl := testutils.SetupFakeClient(pcs, owned, foreign)

	controllerRevisions, err := ListOwned(t.Context(), cl, pcs)

	require.NoError(t, err)
	require.Len(t, controllerRevisions, 1)
	assert.Equal(t, owned.Name, controllerRevisions[0].Name)
	assert.Equal(t, owned.UID, controllerRevisions[0].UID)
}

func TestSortNewestFirst(t *testing.T) {
	t.Parallel()
	t1 := metav1.NewTime(time.Unix(100, 0).UTC())
	t2 := metav1.NewTime(time.Unix(200, 0).UTC())
	input := []appsv1.ControllerRevision{
		{ObjectMeta: metav1.ObjectMeta{Name: "rev-a", CreationTimestamp: t1}, Revision: 2},
		{ObjectMeta: metav1.ObjectMeta{Name: "rev-b", CreationTimestamp: t1}, Revision: 2},
		{ObjectMeta: metav1.ObjectMeta{Name: "rev-c", CreationTimestamp: t2}, Revision: 2},
		{ObjectMeta: metav1.ObjectMeta{Name: "rev-low", CreationTimestamp: t2}, Revision: 1},
		{ObjectMeta: metav1.ObjectMeta{Name: "rev-high", CreationTimestamp: t1}, Revision: 5},
	}
	firstBefore := input[0].Name

	ordered := SortNewestFirst(input)

	require.Len(t, ordered, 5)
	assert.Equal(t, []string{"rev-high", "rev-c", "rev-b", "rev-a", "rev-low"}, []string{
		ordered[0].Name, ordered[1].Name, ordered[2].Name, ordered[3].Name, ordered[4].Name,
	})
	assert.Equal(t, firstBefore, input[0].Name, "input slice order must not be mutated")
}
