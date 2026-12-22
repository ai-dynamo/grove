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

package controller

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/satokensecret"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// secretPathPattern matches the API paths of Secrets. The group holds the name segment and is
// empty for a collection, which is what a list or a watch addresses.
var secretPathPattern = regexp.MustCompile(`^/api/v1(?:/namespaces/[^/]+)?/secrets(/[^/]+)?$`)

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// secretRequestRecorder records the requests for Secrets that a REST client sends.
type secretRequestRecorder struct {
	mu       sync.Mutex
	requests []string
}

// wrap returns a transport that records every Secret request before passing it to delegate.
func (r *secretRequestRecorder) wrap(delegate http.RoundTripper) http.RoundTripper {
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		r.record(req)
		return delegate.RoundTrip(req)
	})
}

// record notes a Secret request as its HTTP method and path. A GET of a collection is noted
// as LIST, or as WATCH when it asks for a watch.
func (r *secretRequestRecorder) record(req *http.Request) {
	match := secretPathPattern.FindStringSubmatch(req.URL.Path)
	if match == nil {
		return
	}
	verb := req.Method
	if req.Method == http.MethodGet && match[1] == "" {
		verb = "LIST"
		if req.URL.Query().Get("watch") == "true" {
			verb = "WATCH"
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, verb+" "+req.URL.Path)
}

// take returns the requests recorded since the previous call.
func (r *secretRequestRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	requests := r.requests
	r.requests = nil
	return requests
}

// TestSecretsAreReadOnDemand starts a manager built from createManagerOptions and runs the
// service account token component of the PodCliqueSet controller through the manager's client.
// It verifies that the manager reads Secrets by name and never lists or watches them, which is
// what a cached read would do for every Secret in the cluster. This is an integration test that
// requires a real API server (envtest).
func TestSecretsAreReadOnDemand(t *testing.T) {
	testEnv := &envtest.Environment{}
	envCfg, err := testEnv.Start()
	if err != nil {
		t.Skipf("Skipping test: kubebuilder test environment not available: %v", err)
		return
	}
	t.Cleanup(func() { require.NoError(t, testEnv.Stop()) })

	recorder := &secretRequestRecorder{}
	mgrCfg := rest.CopyConfig(envCfg)
	mgrCfg.Wrap(recorder.wrap)

	// Port 0 lets the operating system pick free ports for the metrics and health probe listeners.
	// The webhook server never starts because nothing asks the manager for it.
	operatorCfg := &configv1beta1.OperatorConfiguration{
		Server: configv1beta1.ServerConfiguration{
			Metrics:      &configv1beta1.Server{BindAddress: "127.0.0.1", Port: 0},
			HealthProbes: &configv1beta1.Server{BindAddress: "127.0.0.1", Port: 0},
		},
	}
	mgr, err := ctrl.NewManager(mgrCfg, createManagerOptions(operatorCfg))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	mgrDone := make(chan error, 1)
	go func() { mgrDone <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-mgrDone)
	})
	require.True(t, mgr.GetCache().WaitForCacheSync(ctx), "cache failed to sync")

	// The setup client is not recorded, so the recorder holds only what the manager sends.
	setupClient, err := client.New(envCfg, client.Options{Scheme: groveclientscheme.Scheme})
	require.NoError(t, err)

	const namespace = "token-secrets"
	const secretsPath = "/api/v1/namespaces/" + namespace + "/secrets"
	require.NoError(t, setupClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))

	// The token component uses only the name, namespace and UID of a PodCliqueSet, so the
	// PodCliqueSets of this test do not have to exist in the API server.
	newPCS := func(name string) *grovecorev1beta1.PodCliqueSet {
		return &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID(name + "-uid")},
		}
	}
	tokenKey := func(pcs *grovecorev1beta1.PodCliqueSet) client.ObjectKey {
		return client.ObjectKey{Namespace: namespace, Name: apicommon.GenerateInitContainerSATokenSecretName(pcs.Name)}
	}

	// requireReadsByName fails unless the manager read the token of pcs by name and sent no
	// Secret request other than reads by name and creates. A cached read is served by an
	// informer, which sends a list or a watch for all Secrets and no read by name.
	requireReadsByName := func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet) {
		t.Helper()
		requests := recorder.take()
		t.Logf("Secret requests sent by the manager: %v", requests)
		require.Contains(t, requests, "GET "+secretsPath+"/"+tokenKey(pcs).Name)
		for _, request := range requests {
			if request != "POST "+secretsPath {
				require.True(t, strings.HasPrefix(request, "GET "+secretsPath+"/"), "unexpected Secret request: %s", request)
			}
		}
	}

	// The token component ignores the sync state, so every Sync below passes nil for it.
	tokens := satokensecret.New(mgr.GetClient(), mgr.GetScheme())

	t.Run("creates the token and then reads it by name", func(t *testing.T) {
		pcs := newPCS("create")

		// A new token has no data yet, so the component asks for a requeue. How it asks is
		// covered by the tests of the component, so only another error fails here.
		_, err := tokens.Sync(ctx, logr.Discard(), pcs, nil)
		require.True(t, err == nil || groveerr.IsRequeueAfter(err), "unexpected error: %v", err)
		requireReadsByName(t, pcs)

		token := &corev1.Secret{}
		require.NoError(t, setupClient.Get(ctx, tokenKey(pcs), token))
		assert.True(t, metav1.IsControlledBy(token, pcs))
		assert.Equal(t, apicommon.LabelManagedByValue, token.Labels[apicommon.LabelManagedByKey])

		// envtest runs no token controller, so the test fills in the token.
		token.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("token")}
		require.NoError(t, setupClient.Update(ctx, token))

		_, err = tokens.Sync(ctx, logr.Discard(), pcs, nil)
		require.NoError(t, err)
		requireReadsByName(t, pcs)
	})

	t.Run("finds an owned token without the managed-by label", func(t *testing.T) {
		pcs := newPCS("unlabeled")
		token := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        tokenKey(pcs).Name,
				Namespace:   namespace,
				Annotations: map[string]string{corev1.ServiceAccountNameKey: apicommon.GeneratePodServiceAccountName(pcs.Name)},
			},
			Type: corev1.SecretTypeServiceAccountToken,
			Data: map[string][]byte{corev1.ServiceAccountTokenKey: []byte("token")},
		}
		require.NoError(t, controllerutil.SetControllerReference(pcs, token, mgr.GetScheme()))
		require.NoError(t, setupClient.Create(ctx, token))

		// The token is found by name, so the component does not try to create it again.
		_, err := tokens.Sync(ctx, logr.Discard(), pcs, nil)
		require.NoError(t, err)
		requireReadsByName(t, pcs)
	})

	t.Run("reports a conflict for a foreign Secret with the token name", func(t *testing.T) {
		pcs := newPCS("conflict")
		foreign := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenKey(pcs).Name, Namespace: namespace},
			Data:       map[string][]byte{"payload": []byte("foreign")},
		}
		require.NoError(t, setupClient.Create(ctx, foreign))

		_, err := tokens.Sync(ctx, logr.Discard(), pcs, nil)
		var groveErr *groveerr.GroveError
		require.ErrorAs(t, err, &groveErr)
		assert.Equal(t, grovecorev1beta1.ErrorCode("ERR_SECRET_CONFLICT"), groveErr.Code)
		requireReadsByName(t, pcs)

		observed := &corev1.Secret{}
		require.NoError(t, setupClient.Get(ctx, client.ObjectKeyFromObject(foreign), observed))
		assert.Equal(t, foreign.UID, observed.UID)
		assert.Equal(t, foreign.ResourceVersion, observed.ResourceVersion, "the foreign Secret must be left untouched")
	})
}
