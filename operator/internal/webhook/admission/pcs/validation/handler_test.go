// Copyright 2024 The Grove Authors.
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

package validation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ai-dynamo/grove/operator/api/common/constants"
	groveconfigv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/kueue"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/lpx"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// TestNewHandler tests the creation of a new validation handler.
func TestNewHandler(t *testing.T) {
	cl := testutils.NewTestClientBuilder().Build()
	mgr := &testutils.FakeManager{
		Client: cl,
		Scheme: cl.Scheme(),
		Logger: logr.Discard(),
	}

	cfg := groveconfigv1beta1.OperatorConfiguration{
		TopologyAwareScheduling: getDefaultTASConfig(),
		Network:                 getDefaultNetworkConfig(),
		Scheduler:               groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)},
	}
	handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())
	require.NotNil(t, handler)
	assert.NotNil(t, handler.logger)
}

// TestValidateCreate tests validation of PodCliqueSet creation requests.
func TestValidateCreate(t *testing.T) {
	tests := []struct {
		// name identifies this test case
		name string
		// obj is the runtime object to validate
		obj runtime.Object
		// expectError indicates whether validation should fail
		expectError bool
		// errorContains is a substring expected in the error message
		errorContains string
	}{
		{
			name: "valid PodCliqueSet passes validation",
			obj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			expectError: false,
		},
		{
			name: "invalid PodCliqueSet with nil startup type fails validation",
			obj: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						StartupType: nil,
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{
								Name: "test-pclq",
								Spec: grovecorev1beta1.PodCliqueSpec{
									RoleName: "test-pclq",
									PodSpec:  testutils.NewPodWithBuilderWithDefaultSpec("test-pclq-xs345", "default").Build().Spec,
									Replicas: 1,
								},
							},
						},
					},
				},
			},
			expectError:   true,
			errorContains: "field is required",
		},
		{
			name:          "wrong object type fails validation",
			obj:           &corev1.Pod{},
			expectError:   true,
			errorContains: "failed to cast object to PodCliqueSet",
		},
		{
			name: "unsupported schedulerName fails validation without panic",
			obj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						WithPodSpec(testutils.NewPodWithBuilderWithDefaultSpec("test-pod", "default").
							WithSchedulerName(string(groveconfigv1beta1.SchedulerNameVolcano)).
							Build().Spec).
						Build()).
				Build(),
			expectError:   true,
			errorContains: "schedulerName must be an enabled scheduler backend",
		},
		{
			name: "unknown scheduler name returns error without panic",
			obj: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Replicas: 1,
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						TerminationDelay: ptr.To(metav1.Duration{Duration: 4 * time.Hour}),
						StartupType:      ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{
								Name: "test-pclq",
								Spec: grovecorev1beta1.PodCliqueSpec{
									RoleName:     "test-role",
									Replicas:     1,
									MinAvailable: ptr.To(int32(1)),
									PodSpec: corev1.PodSpec{
										SchedulerName: "unknown-scheduler",
										Containers: []corev1.Container{{
											Name:  "test",
											Image: "test",
										}},
									},
								},
							},
						},
					},
				},
			},
			expectError:   true,
			errorContains: "schedulerName must be an enabled scheduler backend",
		},
		{
			name: "empty cliques reports the missing clique without panic",
			obj: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Replicas: 1,
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						TerminationDelay: ptr.To(metav1.Duration{Duration: 4 * time.Hour}),
						StartupType:      ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
						Cliques:          []*grovecorev1beta1.PodCliqueTemplateSpec{},
					},
				},
			},
			expectError:   true,
			errorContains: "at least one PodClique must be defined",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.NewTestClientBuilder().Build()
			mgr := &testutils.FakeManager{
				Client: cl,
				Scheme: cl.Scheme(),
				Logger: logr.Discard(),
			}

			cfg := groveconfigv1beta1.OperatorConfiguration{
				TopologyAwareScheduling: getDefaultTASConfig(),
				Network:                 getDefaultNetworkConfig(),
				Scheduler: groveconfigv1beta1.SchedulerConfiguration{
					Profiles: []groveconfigv1beta1.SchedulerProfile{
						{Name: groveconfigv1beta1.SchedulerNameKube},
					},
					DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
				},
			}
			handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())

			ctx := context.Background()
			warnings, err := handler.ValidateCreate(ctx, tt.obj)

			if tt.expectError {
				require.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
				assert.Empty(t, warnings)
			}
		})
	}
}

func TestValidatePodCliqueSetWithLPXBackend(t *testing.T) {
	profile := groveconfigv1beta1.SchedulerProfile{Name: groveconfigv1beta1.SchedulerNameLPX}
	registry := &testutils.FakeSchedulerRegistry{
		Backends: map[string]scheduler.Backend{
			string(groveconfigv1beta1.SchedulerNameKube): testutils.NewFakeSchedulerBackend(
				string(groveconfigv1beta1.SchedulerNameKube),
			),
			string(groveconfigv1beta1.SchedulerNameLPX): lpx.New(nil, profile,
				testutils.NewFakeSchedulerBackend(string(groveconfigv1beta1.SchedulerNameKai))),
		},
		DefaultBackend: string(groveconfigv1beta1.SchedulerNameKube),
	}
	handler := &Handler{schedRegistry: registry}
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithRoleName("worker").
				WithReplicas(1).
				WithPodSpec(corev1.PodSpec{
					SchedulerName: string(groveconfigv1beta1.SchedulerNameLPX),
					Containers: []corev1.Container{{
						Name:  "worker",
						Image: "worker",
					}},
				}).
				Build(),
		).
		Build()

	_, err := handler.validatePodCliqueSetWithBackend(context.Background(), pcs)
	require.NoError(t, err)

	pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{}
	_, err = handler.validatePodCliqueSetWithBackend(context.Background(), pcs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support Grove topology constraints")
}

// warningBackend is a scheduler backend that returns fixed admission warnings and records the old PodCliqueSet it saw.
type warningBackend struct {
	scheduler.Backend
	warnings []string
	gotOld   *grovecorev1beta1.PodCliqueSet
}

func (b *warningBackend) WarnPodCliqueSet(_ context.Context, _ *grovecorev1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) []string {
	b.gotOld = scheduler.NewValidateOptions(opts...).OldPCS
	return b.warnings
}

// TestValidatePodCliqueSetWithBackendReturnsWarnings tests that the warnings of a backend implementing
// scheduler.PodCliqueSetWarner are returned with the backend's options, alongside its validation result.
func TestValidatePodCliqueSetWithBackendReturnsWarnings(t *testing.T) {
	backend := &warningBackend{Backend: testutils.NewFakeSchedulerBackend("warner"), warnings: []string{"placed independently"}}
	handler := &Handler{schedRegistry: &testutils.FakeSchedulerRegistry{
		Backends:       map[string]scheduler.Backend{"warner": backend},
		DefaultBackend: "warner",
	}}
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(1).Build()).
		Build()
	oldPCS := pcs.DeepCopy()

	warnings, err := handler.validatePodCliqueSetWithBackend(context.Background(), pcs, scheduler.WithOldPodCliqueSet(oldPCS))
	require.NoError(t, err)
	assert.Equal(t, admission.Warnings{"placed independently"}, warnings)
	assert.Same(t, oldPCS, backend.gotOld)
}

// TestValidateUpdatePassesOldPodCliqueSetToBackend tests that the scheduler backend sees the PodCliqueSet before an update.
func TestValidateUpdatePassesOldPodCliqueSetToBackend(t *testing.T) {
	cl := testutils.NewTestClientBuilder().Build()
	mgr := &testutils.FakeManager{Client: cl, Scheme: cl.Scheme(), Logger: logr.Discard()}
	kueueBackend := kueue.New(cl, cl.Scheme(), record.NewFakeRecorder(10),
		groveconfigv1beta1.SchedulerProfile{Name: groveconfigv1beta1.SchedulerNameKueue})
	require.NoError(t, kueueBackend.Init(nil))
	cfg := groveconfigv1beta1.OperatorConfiguration{
		TopologyAwareScheduling: getDefaultTASConfig(),
		Network:                 getDefaultNetworkConfig(),
	}
	handler := NewHandler(mgr, &cfg, &testutils.FakeSchedulerRegistry{
		Backends:       map[string]scheduler.Backend{string(groveconfigv1beta1.SchedulerNameKueue): kueueBackend},
		DefaultBackend: string(groveconfigv1beta1.SchedulerNameKueue),
	})
	newPCS := func(queueName string) *grovecorev1beta1.PodCliqueSet {
		pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
			WithReplicas(1).
			WithTerminationDelay(4 * time.Hour).
			WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("test").
					WithReplicas(1).
					WithRoleName("test-role").
					WithMinAvailable(1).
					Build()).
			Build()
		pcs.Labels = map[string]string{"kueue.x-k8s.io/queue-name": queueName}
		return pcs
	}

	_, err := handler.ValidateUpdate(context.Background(), newPCS("a"), newPCS("a"))
	require.NoError(t, err)
	_, err = handler.ValidateUpdate(context.Background(), newPCS("a"), newPCS("b"))
	require.ErrorContains(t, err, `does not support changing label "kueue.x-k8s.io/queue-name" ("a" -> "b")`)
}

type rejectingBackend struct {
	scheduler.Backend
	err error
}

func (b *rejectingBackend) ValidatePodCliqueSet(_ context.Context, _ *grovecorev1beta1.PodCliqueSet, _ ...scheduler.ValidateOption) error {
	return b.err
}

// TestBackendRejectionReportsOnlyTheReason tests that a scheduler backend's rejection is reported with its reason
// alone, on create and on update, and that the PodCliqueSet spec is not printed as the rejected value.
func TestBackendRejectionReportsOnlyTheReason(t *testing.T) {
	const reason = `PodCliqueSet default/test-pcs must set label "kueue.x-k8s.io/queue-name" for Kueue queue selection`
	cl := testutils.NewTestClientBuilder().Build()
	mgr := &testutils.FakeManager{Client: cl, Scheme: cl.Scheme(), Logger: logr.Discard()}
	cfg := groveconfigv1beta1.OperatorConfiguration{
		TopologyAwareScheduling: getDefaultTASConfig(),
		Network:                 getDefaultNetworkConfig(),
	}
	handler := NewHandler(mgr, &cfg, &testutils.FakeSchedulerRegistry{
		Backends:       map[string]scheduler.Backend{"rejecter": &rejectingBackend{Backend: testutils.NewFakeSchedulerBackend("rejecter"), err: errors.New(reason)}},
		DefaultBackend: "rejecter",
	})
	newPCS := func() *grovecorev1beta1.PodCliqueSet {
		return testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
			WithReplicas(1).
			WithTerminationDelay(4 * time.Hour).
			WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("test").
					WithReplicas(1).
					WithRoleName("test-role").
					WithMinAvailable(1).
					Build()).
			Build()
	}

	_, createErr := handler.ValidateCreate(context.Background(), newPCS())
	_, updateErr := handler.ValidateUpdate(context.Background(), newPCS(), newPCS())

	for name, err := range map[string]error{"create": createErr, "update": updateErr} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, err)
			assert.Contains(t, err.Error(), "spec: Invalid value: "+reason)
			assert.NotContains(t, err.Error(), `"cliques"`)
			assert.NotContains(t, err.Error(), `"replicas"`)
		})
	}
}

// TestValidateUpdate tests validation of PodCliqueSet update requests.
func TestValidateUpdate(t *testing.T) {
	startupType := ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)
	tests := []struct {
		// name identifies this test case
		name string
		// newObj is the new version of the object
		newObj runtime.Object
		// oldObj is the old version of the object
		oldObj runtime.Object
		// expectError indicates whether validation should fail
		expectError bool
		// errorContains is a substring expected in the error message
		errorContains string
	}{
		{
			name: "valid update passes validation",
			oldObj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(2).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(startupType).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			newObj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(startupType).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			expectError: false,
		},
		{
			name:   "wrong new object type fails validation",
			oldObj: &corev1.Pod{},
			newObj: testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			expectError:   true,
			errorContains: "failed to cast new object to PodCliqueSet",
		},
		{
			name: "wrong old object type fails validation",
			oldObj: testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			newObj:        &corev1.Pod{},
			expectError:   true,
			errorContains: "failed to cast old object to PodCliqueSet",
		},
		{
			name: "invalid update with changed startup type fails validation",
			oldObj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeInOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			newObj: testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			expectError:   true,
			errorContains: "field is immutable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.NewTestClientBuilder().Build()
			mgr := &testutils.FakeManager{
				Client: cl,
				Scheme: cl.Scheme(),
				Logger: logr.Discard(),
			}

			cfg := groveconfigv1beta1.OperatorConfiguration{
				TopologyAwareScheduling: getDefaultTASConfig(),
				Network:                 getDefaultNetworkConfig(),
				Scheduler: groveconfigv1beta1.SchedulerConfiguration{
					Profiles: []groveconfigv1beta1.SchedulerProfile{
						{Name: groveconfigv1beta1.SchedulerNameKube},
					},
					DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
				},
			}
			handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())

			ctx := context.Background()
			warnings, err := handler.ValidateUpdate(ctx, tt.newObj, tt.oldObj)

			if tt.expectError {
				require.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
				assert.Empty(t, warnings)
			}
		})
	}
}

// TestValidateUpdateTemplateReplicasChange tests that changing replicas under spec.template is admitted with a
// warning per changed clique or scaling group.
func TestValidateUpdateTemplateReplicasChange(t *testing.T) {
	newPCS := func(standaloneReplicas, memberReplicas, pcsgReplicas int32) *grovecorev1beta1.PodCliqueSet {
		return testutils.NewPodCliqueSetBuilder("test-pcs", "default", uuid.NewUUID()).
			WithReplicas(1).
			WithTerminationDelay(4 * time.Hour).
			WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("standalone").
					WithReplicas(standaloneReplicas).
					WithRoleName("standalone-role").
					WithMinAvailable(1).
					Build()).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("member").
					WithReplicas(memberReplicas).
					WithRoleName("member-role").
					WithMinAvailable(1).
					Build()).
			WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:         "sg",
				CliqueNames:  []string{"member"},
				Replicas:     ptr.To(pcsgReplicas),
				MinAvailable: ptr.To(int32(1)),
			}).
			Build()
	}

	tests := []struct {
		// name identifies this test case
		name string
		// oldObj is the old version of the object
		oldObj *grovecorev1beta1.PodCliqueSet
		// newObj is the new version of the object
		newObj *grovecorev1beta1.PodCliqueSet
		// expectedWarnings are substrings expected in the warnings, in order
		expectedWarnings []string
	}{
		{
			name:   "unchanged replicas produce no warning",
			oldObj: newPCS(2, 2, 1),
			newObj: newPCS(2, 2, 1),
		},
		{
			name:   "standalone clique, member clique and scaling group replicas changes each produce a warning",
			oldObj: newPCS(2, 2, 1),
			newObj: newPCS(3, 4, 2),
			expectedWarnings: []string{
				"spec.template.cliques[standalone].spec.replicas changed from 2 to 3: the new value applies only to PodCliques created from now on; existing ones must be scaled directly with kubectl scale pclq",
				"spec.template.cliques[member].spec.replicas changed from 2 to 4: the new value applies only to PodCliques created from now on; existing ones must be scaled directly with kubectl scale pclq",
				"spec.template.podCliqueScalingGroups[sg].replicas changed from 1 to 2: the new value applies only to PodCliqueScalingGroups created from now on; existing ones must be scaled directly with kubectl scale pcsg",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.NewTestClientBuilder().Build()
			mgr := &testutils.FakeManager{
				Client: cl,
				Scheme: cl.Scheme(),
				Logger: logr.Discard(),
			}
			cfg := groveconfigv1beta1.OperatorConfiguration{
				TopologyAwareScheduling: getDefaultTASConfig(),
				Network:                 getDefaultNetworkConfig(),
				Scheduler:               groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)},
			}
			handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())

			ctx := admission.NewContextWithRequest(context.Background(), admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update},
			})
			warnings, err := handler.ValidateUpdate(ctx, tt.oldObj, tt.newObj)
			require.NoError(t, err)

			require.Len(t, warnings, len(tt.expectedWarnings))
			for i, expected := range tt.expectedWarnings {
				assert.Contains(t, warnings[i], expected)
			}
		})
	}
}

// TestValidateDelete tests validation of PodCliqueSet deletion requests.
func TestValidateDelete(t *testing.T) {
	cl := testutils.NewTestClientBuilder().Build()
	mgr := &testutils.FakeManager{
		Client: cl,
		Scheme: cl.Scheme(),
		Logger: logr.Discard(),
	}

	cfg := groveconfigv1beta1.OperatorConfiguration{
		TopologyAwareScheduling: getDefaultTASConfig(),
		Network:                 getDefaultNetworkConfig(),
		Scheduler:               groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)},
	}
	handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())

	// Deletion validation always succeeds
	ctx := context.Background()
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithReplicas(1).
		WithTerminationDelay(4 * time.Hour).
		WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("test").
				WithReplicas(1).
				WithRoleName("test-role").
				WithMinAvailable(1).
				Build()).
		Build()
	warnings, err := handler.ValidateDelete(ctx, pcs)
	assert.NoError(t, err)
	assert.Empty(t, warnings)
}

// TestDeletingPodCliqueSetWithHPANameCollision tests that a PodCliqueSet admitted before the HPA name collision check,
// which has an autoscaled PodClique and an autoscaled PodCliqueScalingGroup with the same name, can still be deleted:
// the delete is admitted, and so is the operator's update that removes the finalizer. Rejecting every collision on
// update instead of only new ones would leave such a PodCliqueSet stuck on its finalizer.
func TestDeletingPodCliqueSetWithHPANameCollision(t *testing.T) {
	cl := testutils.NewTestClientBuilder().Build()
	mgr := &testutils.FakeManager{
		Client: cl,
		Scheme: cl.Scheme(),
		Logger: logr.Discard(),
	}
	cfg := groveconfigv1beta1.OperatorConfiguration{
		TopologyAwareScheduling: getDefaultTASConfig(),
		Network:                 getDefaultNetworkConfig(),
		Scheduler:               groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)},
	}
	handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())
	ctx := context.Background()

	scaleConfig := func() *grovecorev1beta1.AutoScalingConfig {
		return &grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3}
	}
	colliding := createTestPodCliqueSet("inference")
	prefill := createPodCliqueTemplate("prefill")
	prefill.Spec.ScaleConfig = scaleConfig()
	colliding.Spec.Template.Cliques = append(colliding.Spec.Template.Cliques, prefill, createPodCliqueTemplate("pworker"))
	colliding.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{{
		Name:         "prefill",
		CliqueNames:  []string{"pworker"},
		Replicas:     ptr.To(int32(1)),
		MinAvailable: ptr.To(int32(1)),
		ScaleConfig:  scaleConfig(),
	}}
	colliding.Finalizers = []string{constants.FinalizerPodCliqueSet}

	// The check itself still rejects creating this PodCliqueSet.
	_, err := handler.ValidateCreate(ctx, colliding)
	require.Error(t, err)
	require.Contains(t, err.Error(), "HorizontalPodAutoscaler inference-<replica>-prefill")

	warnings, err := handler.ValidateDelete(ctx, colliding)
	assert.NoError(t, err)
	assert.Empty(t, warnings)

	deleting := colliding.DeepCopy()
	deleting.DeletionTimestamp = ptr.To(metav1.Now())
	finalizerRemoved := deleting.DeepCopy()
	finalizerRemoved.Finalizers = nil
	_, err = handler.ValidateUpdate(ctx, deleting, finalizerRemoved)
	assert.NoError(t, err)
}

// TestCastToPodCliqueSet tests casting runtime.Object to PodCliqueSet.
func TestCastToPodCliqueSet(t *testing.T) {
	tests := []struct {
		// name identifies this test case
		name string
		// obj is the runtime object to cast
		obj runtime.Object
		// expectError indicates whether casting should fail
		expectError bool
	}{
		{
			name: "valid PodCliqueSet casts successfully",
			obj: testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test").
						WithReplicas(1).
						WithRoleName("test-role").
						WithMinAvailable(1).
						Build()).
				Build(),
			expectError: false,
		},
		{
			name:        "Pod object fails to cast",
			obj:         &corev1.Pod{},
			expectError: true,
		},
		{
			name:        "nil object fails to cast",
			obj:         nil,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs, err := castToPodCliqueSet(tt.obj)
			if tt.expectError {
				require.Error(t, err)
				assert.Nil(t, pcs)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, pcs)
			}
		})
	}
}

// TestLogValidatorFunctionInvocation tests logging of validation request details.
func TestLogValidatorFunctionInvocation(t *testing.T) {
	tests := []struct {
		// name identifies this test case
		name string
		// ctx is the context to use
		ctx context.Context
		// expectError indicates if an error should be logged
		expectError bool
	}{
		{
			name: "valid context with admission request logs successfully",
			ctx: admission.NewContextWithRequest(context.Background(), admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Name:      "test-pcs",
					Namespace: "default",
					Operation: admissionv1.Create,
					UserInfo: authenticationv1.UserInfo{
						Username: "test-user",
					},
				},
			}),
			expectError: false,
		},
		{
			name:        "context without admission request logs error",
			ctx:         context.Background(),
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.NewTestClientBuilder().Build()
			mgr := &testutils.FakeManager{
				Client: cl,
				Scheme: cl.Scheme(),
				Logger: logr.Discard(),
			}

			cfg := groveconfigv1beta1.OperatorConfiguration{
				TopologyAwareScheduling: getDefaultTASConfig(),
				Network:                 getDefaultNetworkConfig(),
				Scheduler:               groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)},
			}
			handler := NewHandler(mgr, &cfg, testutils.NewDefaultFakeRegistry())

			// This function doesn't return an error, but we can verify it doesn't panic
			assert.NotPanics(t, func() {
				handler.logValidatorFunctionInvocation(tt.ctx)
			})
		})
	}
}

// ---------------------------- Helper Functions ----------------------------

// getDefaultTASConfig returns a default TAS configuration with TAS disabled.
func getDefaultTASConfig() groveconfigv1beta1.TopologyAwareSchedulingConfiguration {
	return groveconfigv1beta1.TopologyAwareSchedulingConfiguration{
		Enabled: false,
	}
}

// getDefaultNetworkConfig returns a default network configuration with MNNVL disabled.
func getDefaultNetworkConfig() groveconfigv1beta1.NetworkAcceleration {
	return groveconfigv1beta1.NetworkAcceleration{
		AutoMNNVLEnabled: false,
	}
}
