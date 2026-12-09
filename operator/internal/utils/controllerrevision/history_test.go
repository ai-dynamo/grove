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
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestEnsureForTemplateCreatesMissingRevision(t *testing.T) {
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)

	revision, changed, err := EnsureForTemplate(t.Context(), cl, pcs, nil, recordGenerationHash("generation"))
	require.NoError(t, err)
	assert.True(t, changed)

	owned := listOwned(t, cl, pcs)
	require.Len(t, owned, 1)
	assert.Equal(t, revision.Name, owned[0].Name)
	assert.Equal(t, int64(1), owned[0].Revision)
	assert.Equal(t, apicommon.LabelManagedByValue, owned[0].Labels[apicommon.LabelManagedByKey])
	assert.Equal(t, pcs.Name, owned[0].Labels[apicommon.LabelPartOfKey])
	assert.NotEmpty(t, owned[0].Labels[apicommon.LabelControllerRevisionDataHash])
	assert.Equal(t, "generation", GenerationHash(&owned[0]))
	assert.True(t, metav1.IsControlledBy(&owned[0], pcs))
	template, err := DecodeTemplate(owned[0].Data.Raw)
	require.NoError(t, err)
	assert.Equal(t, *NormalizeTemplate(&pcs.Spec.Template), *template)
}

func TestEnsureForTemplateIsIdempotent(t *testing.T) {
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)

	first, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash("generation"))
	require.NoError(t, err)
	assert.True(t, changed)
	second, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash("generation"))
	require.NoError(t, err)
	assert.False(t, changed)

	assert.Equal(t, first.Name, second.Name)
	assert.Len(t, listOwned(t, cl, pcs), 1)
}

func TestEnsureForTemplateCreatesRevisionPerTemplate(t *testing.T) {
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)
	first, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash(""))
	require.NoError(t, err)
	assert.True(t, changed)

	pcs.Spec.Template.PriorityClassName = "high-priority"
	second, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash(""))
	require.NoError(t, err)
	assert.True(t, changed)

	assert.NotEqual(t, first.Name, second.Name)
	assert.Equal(t, int64(2), second.Revision)
	assert.Len(t, listOwned(t, cl, pcs), 2)
}

// A semantically equal template, such as a quantity written differently, reuses the revision.
func TestEnsureForTemplateReusesSemanticallyEqualRevision(t *testing.T) {
	pcs := newTestPCS()
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
	cl := testutils.SetupFakeClient(pcs)
	first, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash(""))
	require.NoError(t, err)
	assert.True(t, changed)

	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1000m")}
	second, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash(""))
	require.NoError(t, err)
	assert.False(t, changed)

	assert.Equal(t, first.Name, second.Name)
	assert.Len(t, listOwned(t, cl, pcs), 1)
}

// Returning to an older template reuses its revision, makes it the newest and keeps its generation hash.
func TestEnsureForTemplateReusesOlderRevision(t *testing.T) {
	pcs := newTestPCS()
	cl := testutils.SetupFakeClient(pcs)
	original, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash("original-generation"))
	require.NoError(t, err)
	assert.True(t, changed)
	pcs.Spec.Template.PriorityClassName = "high-priority"
	_, changed, err = EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash("new-generation"))
	require.NoError(t, err)
	assert.True(t, changed)

	pcs.Spec.Template.PriorityClassName = ""
	reused, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), recordGenerationHash("other-generation"))
	require.NoError(t, err)
	assert.True(t, changed)

	assert.Equal(t, original.Name, reused.Name)
	assert.Equal(t, int64(3), reused.Revision)
	assert.Equal(t, "original-generation", GenerationHash(reused))
	stored := &appsv1.ControllerRevision{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(original), stored))
	assert.Equal(t, int64(3), stored.Revision)
}

// A foreign object that holds the hashed name bumps the collision count instead of blocking creation.
func TestEnsureForTemplateRecoversFromNameCollision(t *testing.T) {
	pcs := newTestPCS()
	data, err := EncodeTemplate(&pcs.Spec.Template)
	require.NoError(t, err)
	colliding := Build(pcs, []byte(`{"apiVersion":"grove.io/v1beta1","podCliqueSetTemplateSpec":{"priorityClassName":"other"}}`), 1, 0)
	colliding.Name = Name(pcs.Name, hashData(data, 0))
	colliding.OwnerReferences[0].UID = uuid.NewUUID()
	cl := testutils.SetupFakeClient(pcs, colliding)

	revision, changed, err := EnsureForTemplate(t.Context(), cl, pcs, listOwned(t, cl, pcs), func(revisionName string) string {
		return "generation-of-" + revisionName
	})
	require.NoError(t, err)
	assert.True(t, changed)

	assert.NotEqual(t, colliding.Name, revision.Name)
	assert.Equal(t, "generation-of-"+revision.Name, GenerationHash(revision), "the generation hash is chosen for the name the revision gets")
	owned := listOwned(t, cl, pcs)
	require.Len(t, owned, 1)
	template, err := DecodeTemplate(owned[0].Data.Raw)
	require.NoError(t, err)
	assert.Equal(t, *NormalizeTemplate(&pcs.Spec.Template), *template)
}

// A revision of another PodCliqueSet with the same name is not listed.
func TestListOwnedSkipsForeignRevisions(t *testing.T) {
	pcs := newTestPCS()
	foreign := Build(pcs, []byte(`{}`), 1, 0)
	foreign.OwnerReferences[0].UID = uuid.NewUUID()
	cl := testutils.SetupFakeClient(pcs, foreign)

	assert.Empty(t, listOwned(t, cl, pcs))
}

func TestNameIsLabelSafe(t *testing.T) {
	name := Name(strings.Repeat("a", 63), strings.Repeat("b", 20))
	assert.LessOrEqual(t, len(name), maxNameLength)
	assert.True(t, strings.HasSuffix(name, "-"+strings.Repeat("b", 20)))
}

func newTestPCS() *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
}

func listOwned(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) []appsv1.ControllerRevision {
	t.Helper()
	controllerRevisions, err := ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	return controllerRevisions
}

// recordGenerationHash returns a generationHashFor function for EnsureForTemplate that records generationHash on
// every created revision.
func recordGenerationHash(generationHash string) func(string) string {
	return func(string) string { return generationHash }
}
