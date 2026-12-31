// Copyright 2025 The Grove Authors.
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
	"fmt"
	"strings"
	"testing"
	"time"

	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	groveconfigv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/kai"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestResourceNamingValidation(t *testing.T) {
	testCases := []struct {
		description   string
		pcsName       string
		cliqueNames   []string
		scalingGroups []grovecorev1beta1.PodCliqueScalingGroupConfig
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			description: "Valid resource names",
			pcsName:     "inference",
			cliqueNames: []string{"prefill", "decode"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				createScalingGroupConfig("workers", []string{"prefill", "decode"}),
			},
		},
		{
			description: "PodClique template name exceeds character limit",
			pcsName:     "verylongpodcliquesetnamethatisverylong",
			cliqueNames: []string{"verylongpodcliquenamethatexceedslimit"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				createScalingGroupConfig("workers-1", []string{"prefill-1", "decode-1"}),
				createScalingGroupConfig("verylongpodcliquenamethatexceedslimit-2", []string{"prefill", "decode"}),
				createScalingGroupConfig("verylongpodcliquenamethatexceedslimit-3", []string{"prefill", "decode"}),
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].name"},
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[1].name"},
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[2].name"},
			},
		},
		{
			description: "Empty PodClique template name",
			pcsName:     "inference",
			cliqueNames: []string{""},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.cliques[0].name"},
			},
		},
		{
			description: "PodClique template name with invalid characters",
			pcsName:     "inference",
			cliqueNames: []string{"prefill_worker"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].name"},
			},
		},
		{
			description: "PodCliqueSet name with a dot, invalid in a Pod hostname",
			pcsName:     "demo.v1",
			cliqueNames: []string{"test"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "metadata.name"},
			},
		},
		{
			description: "PodClique template name with a dot, invalid in a Pod hostname",
			pcsName:     "demo",
			cliqueNames: []string{"worker.v1"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].name"},
			},
		},
		{
			description:   "Scaling group name with a dot, invalid in a Pod hostname",
			pcsName:       "demo",
			cliqueNames:   []string{"test"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{createScalingGroupConfig("model.v1", []string{"test"})},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].name"},
			},
		},
		{
			description:   "Scaling group with long names",
			pcsName:       "verylongpodcliquesetname",
			cliqueNames:   []string{"verylongpodcliquename"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{createScalingGroupConfig("verylongscalinggroup", []string{"verylongpodcliquename"})},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].name"},
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].cliqueNames[0].name"},
				{ErrorType: field.ErrorTypeInvalid, Field: "metadata.name"},
			},
		},
		{
			description:   "Scaling group referencing non-existent PodClique",
			pcsName:       "inference",
			cliqueNames:   []string{"prefill"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{createScalingGroupConfig("workers", []string{"nonexistent"})},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].cliqueNames"},
			},
		},
		{
			description:   "Maximum valid character usage",
			pcsName:       "pcs",
			cliqueNames:   []string{"cliquename20charssss"},
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{createScalingGroupConfig("sg", []string{"cliquename20charssss"})},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcsBuilder := testutils.NewPodCliqueSetBuilder(tc.pcsName, "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder))

			// Add PodClique templates
			for _, cliqueName := range tc.cliqueNames {
				clique := testutils.NewPodCliqueTemplateSpecBuilder(cliqueName).
					WithReplicas(1).
					WithRoleName(fmt.Sprintf("dummy-%s-role", cliqueName)).
					WithMinAvailable(1).
					Build()
				pcsBuilder = pcsBuilder.WithPodCliqueTemplateSpec(clique)
			}

			// Add scaling groups
			for _, config := range tc.scalingGroups {
				pcsBuilder = pcsBuilder.WithPodCliqueScalingGroupConfig(config)
			}

			pcs := pcsBuilder.Build()

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			}, nil, testutils.NewDefaultFakeRegistry())
			warnings, errs := validator.validate()

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.NoError(t, errs.ToAggregate(), "Expected no validation error for test case: %s", tc.description)
			}

			assert.Empty(t, warnings, "No warnings expected for these test cases")
		})
	}
}

// TestUpdateKeepsObjectsWithDottedNames checks that a PodCliqueSet created before
// its names had to be DNS labels can still be updated: its names are immutable,
// so refusing them on update would also block the controller's finalizer removal.
func TestUpdateKeepsObjectsWithDottedNames(t *testing.T) {
	build := func() *grovecorev1beta1.PodCliqueSet {
		clique := testutils.NewPodCliqueTemplateSpecBuilder("worker.v1").
			WithReplicas(1).
			WithRoleName("dummy-worker-role").
			WithMinAvailable(1).
			Build()
		return testutils.NewPodCliqueSetBuilder("demo.v1", "default", uuid.NewUUID()).
			WithReplicas(1).
			WithTerminationDelay(4 * time.Hour).
			WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
			WithPodCliqueTemplateSpec(clique).
			WithPodCliqueScalingGroupConfig(createScalingGroupConfig("model.v1", []string{"worker.v1"})).
			Build()
	}
	schedulerConfig := groveconfigv1beta1.SchedulerConfiguration{
		Profiles:           []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}},
		DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
	}

	_, createErrs := newPCSValidator(build(), admissionv1.Create, defaultTASConfig(), schedulerConfig, nil, testutils.NewDefaultFakeRegistry()).validate()
	testutils.AssertErrorMatches(t, createErrs, []testutils.ErrorMatcher{
		{ErrorType: field.ErrorTypeInvalid, Field: "metadata.name"},
		{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].name"},
		{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].name"},
	})

	oldPCS, newPCS := build(), build()
	oldPCS.Finalizers = []string{apiconstants.FinalizerPodCliqueSet}
	newPCS.Finalizers = nil
	v := newPCSValidator(newPCS, admissionv1.Update, defaultTASConfig(), schedulerConfig, nil, testutils.NewDefaultFakeRegistry())
	_, updateErrs := v.validate()
	assert.NoError(t, updateErrs.ToAggregate())
	assert.NoError(t, v.validateUpdate(oldPCS))
}

func TestValidatePriorityClassName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{name: "empty", valid: true},
		{name: "hyphenated", value: "high-priority", valid: true},
		{name: "dotted", value: "high.priority", valid: true},
		{name: "system node", value: "system-node-critical", valid: true},
		{name: "system cluster", value: "system-cluster-critical", valid: true},
		{name: "maximum length", value: strings.Repeat("a.", 126) + "a", valid: true},
		{name: "uppercase and space", value: "High Priority"},
		{name: "too long", value: strings.Repeat("a.", 126) + "aa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("test")
			pcs.Spec.Template.PriorityClassName = tc.value
			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(),
				groveconfigv1beta1.SchedulerConfiguration{}, nil, testutils.NewDefaultFakeRegistry())
			_, errs := validator.validate()
			if tc.valid {
				require.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.Equal(t, field.ErrorTypeInvalid, errs[0].Type)
			assert.Equal(t, "spec.template.priorityClassName", errs[0].Field)
			assert.Equal(t, tc.value, errs[0].BadValue)
			assert.NotEmpty(t, errs[0].Detail)
		})
	}
}

func TestValidateSchedulerNames(t *testing.T) {
	specPath := field.NewPath("cliques").Child("spec").Child("podSpec").Child("schedulerName")
	tests := []struct {
		name                 string
		schedulerConfig      groveconfigv1beta1.SchedulerConfiguration
		schedulerNames       []string
		expectErrors         int
		expectInvalidSame    bool
		expectInvalidEnabled bool
	}{
		{
			name: "all same default-scheduler (kube default)",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames: []string{"default-scheduler", "default-scheduler"},
			expectErrors:   0,
		},
		{
			name: "all empty with default default-scheduler",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames: []string{"", ""},
			expectErrors:   0,
		},
		{
			name: "all empty with default kai-scheduler (kai default)",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKai),
			},
			schedulerNames: []string{"", ""},
			expectErrors:   0,
		},
		{
			name: "mixed empty and default-scheduler",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames: []string{"", "default-scheduler"},
			expectErrors:   0,
		},
		{
			name: "mixed default-scheduler and kai-scheduler",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames:       []string{"default-scheduler", "kai-scheduler"},
			expectErrors:         1,
			expectInvalidSame:    true,
			expectInvalidEnabled: false,
		},
		{
			name: "single kai-scheduler when enabled (kube+kai)",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames: []string{"kai-scheduler"},
			expectErrors:   0,
		},
		{
			name: "single lpx-scheduler when enabled",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameLPX},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames: []string{"lpx-scheduler"},
			expectErrors:   0,
		},
		{
			name: "single default-scheduler when enabled (kube only)",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles:           []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames:       []string{"kai-scheduler"},
			expectErrors:         1,
			expectInvalidSame:    false,
			expectInvalidEnabled: true,
		},
		{
			name: "unknown scheduler not enabled",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames:       []string{"volcano"},
			expectErrors:         1,
			expectInvalidSame:    false,
			expectInvalidEnabled: true,
		},
		{
			name: "mixed empty and kai when default is default-scheduler",
			schedulerConfig: groveconfigv1beta1.SchedulerConfiguration{
				Profiles: []groveconfigv1beta1.SchedulerProfile{
					{Name: groveconfigv1beta1.SchedulerNameKube},
					{Name: groveconfigv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			},
			schedulerNames:       []string{"", "kai-scheduler"},
			expectErrors:         1,
			expectInvalidSame:    true,
			expectInvalidEnabled: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcsBuilder := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder))
			for i := 0; i < len(tt.schedulerNames); i++ {
				clique := createPodCliqueTemplate(fmt.Sprintf("c%d", i))
				clique.Spec.PodSpec.SchedulerName = tt.schedulerNames[i]
				pcsBuilder = pcsBuilder.WithPodCliqueTemplateSpec(clique)
			}
			pcs := pcsBuilder.Build()
			reg := &testutils.FakeSchedulerRegistry{Backends: make(map[string]scheduler.Backend), DefaultBackend: tt.schedulerConfig.DefaultProfileName}
			for _, p := range tt.schedulerConfig.Profiles {
				reg.Backends[string(p.Name)] = testutils.NewFakeSchedulerBackend(string(p.Name))
			}
			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), tt.schedulerConfig, nil, reg)
			fldPath := field.NewPath("cliques")
			errs := validator.validateSchedulerNames(tt.schedulerNames, fldPath)

			assert.Len(t, errs, tt.expectErrors, "validation errors: %v", errs)
			if tt.expectErrors > 0 {
				msgs := lo.Map(errs, func(e *field.Error, _ int) string { return e.ErrorBody() })
				if tt.expectInvalidSame {
					assert.Contains(t, strings.Join(msgs, " "), "have to be the same")
				}
				if tt.expectInvalidEnabled {
					assert.Contains(t, strings.Join(msgs, " "), "not enabled")
				}
			}
			for _, e := range errs {
				assert.Equal(t, specPath.String(), e.Field, "error field path")
			}
		})
	}
}

func TestPodCliqueScalingGroupConfigValidation(t *testing.T) {
	testCases := []struct {
		description     string
		pcsName         string
		scalingGroups   []grovecorev1beta1.PodCliqueScalingGroupConfig
		cliqueTemplates []string
		errorMatchers   []testutils.ErrorMatcher
	}{
		{
			description: "Valid scaling group with Replicas and MinAvailable",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(2)),
				},
			},
			cliqueTemplates: []string{"prefill"},
		},
		{
			description: "Invalid Replicas (negative value)",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(-1)),
					MinAvailable: ptr.To(int32(1)),
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].replicas"},
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].minAvailable"},
			},
		},
		{
			description: "Invalid MinAvailable (zero value)",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(0)),
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].minAvailable"},
			},
		},
		{
			description: "Invalid MinAvailable > Replicas",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(2)),
					MinAvailable: ptr.To(int32(4)),
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].minAvailable"},
			},
		},
		{
			description: "Invalid ScaleConfig.MinReplicas < MinAvailable",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(3)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 10,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].scaleConfig.minReplicas"},
			},
		},
		{
			description: "Valid ScaleConfig.MaxReplicas == MinReplicas",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(1)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(4)),
						MaxReplicas: 4,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
		},
		{
			description: "Invalid ScaleConfig.MaxReplicas < MinReplicas",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(1)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(4)),
						MaxReplicas: 2,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].scaleConfig.maxReplicas"},
			},
		},
		{
			description: "Invalid ScaleConfig.MaxReplicas of zero",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(1)),
					MinAvailable: ptr.To(int32(1)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(1)),
						MaxReplicas: 0,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].scaleConfig.maxReplicas"},
			},
		},
		{
			description: "Valid ScaleConfig.MaxReplicas == Replicas with MinReplicas below Replicas",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(1)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 4,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
		},
		{
			description: "Invalid ScaleConfig.MaxReplicas < Replicas",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "workers",
					CliqueNames:  []string{"prefill"},
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(1)),
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 3,
					},
				},
			},
			cliqueTemplates: []string{"prefill"},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].scaleConfig.maxReplicas"},
			},
		},
		{
			description: "Valid with partial configuration",
			pcsName:     "inference",
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:        "workers",
					CliqueNames: []string{"prefill"},
					Replicas:    ptr.To(int32(4)),
				},
			},
			cliqueTemplates: []string{"prefill"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := createTestPodCliqueSet(tc.pcsName)

			// Add PodClique templates
			for _, cliqueName := range tc.cliqueTemplates {
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, createPodCliqueTemplate(cliqueName))
			}

			// Add scaling groups
			pcs.Spec.Template.PodCliqueScalingGroupConfigs = tc.scalingGroups

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(),
				groveconfigv1beta1.SchedulerConfiguration{
					Profiles: []groveconfigv1beta1.SchedulerProfile{
						{Name: groveconfigv1beta1.SchedulerNameKube},
					},
					DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
				}, nil, testutils.NewDefaultFakeRegistry())
			warnings, errs := validator.validate()

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.NoError(t, errs.ToAggregate(), "Expected no validation error for test case: %s", tc.description)
			}
			assert.Empty(t, warnings, "No warnings expected for these test cases")
		})
	}
}

// TestHPANameCollisionValidation tests that an autoscaled PodClique and an autoscaled PodCliqueScalingGroup cannot
// share a name, since the operator would give both the same HorizontalPodAutoscaler.
func TestHPANameCollisionValidation(t *testing.T) {
	scaleConfig := func() *grovecorev1beta1.AutoScalingConfig {
		return &grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3}
	}
	// newPCS returns a PodCliqueSet with a standalone clique "prefill" and a scaling group "prefill" made of the
	// clique "pworker", each autoscaled when asked.
	newPCS := func(cliqueAutoscaled, scalingGroupAutoscaled bool) *grovecorev1beta1.PodCliqueSet {
		pcs := createTestPodCliqueSet("inference")
		prefill := createPodCliqueTemplate("prefill")
		if cliqueAutoscaled {
			prefill.Spec.ScaleConfig = scaleConfig()
		}
		pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, prefill, createPodCliqueTemplate("pworker"))
		scalingGroup := grovecorev1beta1.PodCliqueScalingGroupConfig{
			Name:         "prefill",
			CliqueNames:  []string{"pworker"},
			Replicas:     ptr.To(int32(1)),
			MinAvailable: ptr.To(int32(1)),
		}
		if scalingGroupAutoscaled {
			scalingGroup.ScaleConfig = scaleConfig()
		}
		pcs.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{scalingGroup}
		return pcs
	}
	newValidator := func(pcs *grovecorev1beta1.PodCliqueSet, operation admissionv1.Operation) *pcsValidator {
		return newPCSValidator(pcs, operation, defaultTASConfig(),
			groveconfigv1beta1.SchedulerConfiguration{
				Profiles:           []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}},
				DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
			}, nil, testutils.NewDefaultFakeRegistry())
	}
	collisionError := []testutils.ErrorMatcher{
		{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.podCliqueScalingGroups[0].name"},
	}

	t.Run("create", func(t *testing.T) {
		testCases := []struct {
			description            string
			cliqueAutoscaled       bool
			scalingGroupAutoscaled bool
			errorMatchers          []testutils.ErrorMatcher
		}{
			{description: "both autoscaled is rejected", cliqueAutoscaled: true, scalingGroupAutoscaled: true, errorMatchers: collisionError},
			{description: "only the clique autoscaled is allowed", cliqueAutoscaled: true},
			{description: "only the scaling group autoscaled is allowed", scalingGroupAutoscaled: true},
			{description: "neither autoscaled is allowed"},
		}
		for _, tc := range testCases {
			t.Run(tc.description, func(t *testing.T) {
				_, errs := newValidator(newPCS(tc.cliqueAutoscaled, tc.scalingGroupAutoscaled), admissionv1.Create).validate()
				if tc.errorMatchers != nil {
					testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
				} else {
					assert.NoError(t, errs.ToAggregate())
				}
			})
		}
	})

	t.Run("create with different names is allowed", func(t *testing.T) {
		pcs := newPCS(true, true)
		pcs.Spec.Template.PodCliqueScalingGroupConfigs[0].Name = "prefill-group"
		_, errs := newValidator(pcs, admissionv1.Create).validate()
		assert.NoError(t, errs.ToAggregate())
	})

	t.Run("update that adds the second scaleConfig is rejected", func(t *testing.T) {
		v := newValidator(newPCS(true, true), admissionv1.Update)
		_, errs := v.validate()
		require.NoError(t, errs.ToAggregate())
		err := v.validateUpdate(newPCS(true, false))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.template.podCliqueScalingGroups[0].name")
		assert.Contains(t, err.Error(), "HorizontalPodAutoscaler inference-<replica>-prefill")
	})

	t.Run("update of a PodCliqueSet that already had the collision is allowed", func(t *testing.T) {
		v := newValidator(newPCS(true, true), admissionv1.Update)
		_, errs := v.validate()
		require.NoError(t, errs.ToAggregate())
		assert.NoError(t, v.validateUpdate(newPCS(true, true)))
	})

	t.Run("update that removes one scaleConfig is allowed", func(t *testing.T) {
		v := newValidator(newPCS(true, false), admissionv1.Update)
		_, errs := v.validate()
		require.NoError(t, errs.ToAggregate())
		assert.NoError(t, v.validateUpdate(newPCS(true, true)))
	})
}

func TestPodCliqueUpdateValidation(t *testing.T) {
	testCases := []struct {
		name           string
		startupType    *grovecorev1beta1.CliqueStartupType
		oldCliques     []*grovecorev1beta1.PodCliqueTemplateSpec
		newCliques     []*grovecorev1beta1.PodCliqueTemplateSpec
		expectError    bool
		expectedErrMsg string
	}{
		{
			name:        "Valid: same cliques in different order with AnyOrder",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("decode"),
				createPodCliqueTemplate("prefill"),
			},
			expectError: false,
		},
		{
			name:        "Invalid: adding new clique",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			expectError:    true,
			expectedErrMsg: "not allowed to change clique composition",
		},
		{
			name:        "Invalid: removing clique",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
			},
			expectError:    true,
			expectedErrMsg: "not allowed to change clique composition",
		},
		{
			name:        "Invalid: InOrder doesn't allow order change",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeInOrder),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("decode"),
				createPodCliqueTemplate("prefill"),
			},
			expectError:    true,
			expectedErrMsg: "clique order cannot be changed when StartupType is InOrder or Explicit",
		},
		{
			name:        "Invalid: Explicit doesn't allow order change",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeExplicit),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("decode"),
				createPodCliqueTemplate("prefill"),
			},
			expectError:    true,
			expectedErrMsg: "clique order cannot be changed when StartupType is InOrder or Explicit",
		},
		{
			name:        "Valid: InOrder allows same order",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeInOrder),
			oldCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			newCliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				createPodCliqueTemplate("prefill"),
				createPodCliqueTemplate("decode"),
			},
			expectError: false,
		},
		{
			name:        "Edge case: empty arrays",
			startupType: ptr.To(grovecorev1beta1.CliqueStartupTypeInOrder),
			oldCliques:  []*grovecorev1beta1.PodCliqueTemplateSpec{},
			newCliques:  []*grovecorev1beta1.PodCliqueTemplateSpec{},
			expectError: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create old and new PCS objects
			oldPCS := createTestPodCliqueSet("test")
			oldPCS.Spec.Template.StartupType = tc.startupType
			oldPCS.Spec.Template.Cliques = tc.oldCliques

			newPCS := createTestPodCliqueSet("test")
			newPCS.Spec.Template.StartupType = tc.startupType
			newPCS.Spec.Template.Cliques = tc.newCliques

			// Create validator and validate update
			validator := newPCSValidator(newPCS, admissionv1.Update, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec").Child("template").Child("cliques")
			validationErrors := validator.validatePodCliqueUpdate(oldPCS, fldPath)

			if tc.expectError {
				assert.NotEmpty(t, validationErrors, "Expected validation errors for test case: %s", tc.name)
				var errorMessages []string
				for _, err := range validationErrors {
					errorMessages = append(errorMessages, err.Error())
				}
				errorString := fmt.Sprintf("%v", errorMessages)
				assert.Contains(t, errorString, tc.expectedErrMsg, "Error message should contain expected text")
			} else {
				assert.Empty(t, validationErrors, "Expected no validation errors for test case: %s", tc.name)
			}
		})
	}
}

func TestImmutableFieldsValidation(t *testing.T) {
	testCases := []struct {
		name           string
		setupOldPCS    func() *grovecorev1beta1.PodCliqueSet
		setupNewPCS    func() *grovecorev1beta1.PodCliqueSet
		expectError    bool
		expectedErrMsg string
	}{
		{
			name: "Valid: PriorityClassName can be updated",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.PriorityClassName = "old-priority"
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.PriorityClassName = "new-priority"
				return pcs
			},
			expectError: false,
		},
		{
			name: "Invalid: RoleName is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.RoleName = "old-role"
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.RoleName = "new-role"
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Valid: MinAvailable can be updated",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Status.AppliedSchedulingConfigurationHash = new("initialized")
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = ptr.To(int32(1))
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = ptr.To(int32(2))
				return pcs
			},
			expectError: false,
		},
		{
			name: "Invalid: StartsAfter is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.StartupType = ptr.To(grovecorev1beta1.CliqueStartupTypeExplicit)
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, createPodCliqueTemplate("clique2"))
				pcs.Spec.Template.Cliques[0].Spec.StartsAfter = []string{}
				pcs.Spec.Template.Cliques[1].Spec.StartsAfter = []string{"test"}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.StartupType = ptr.To(grovecorev1beta1.CliqueStartupTypeExplicit)
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, createPodCliqueTemplate("clique2"))
				pcs.Spec.Template.Cliques[0].Spec.StartsAfter = []string{}
				pcs.Spec.Template.Cliques[1].Spec.StartsAfter = []string{"test", "another"}
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Edge case: Multiple immutable field violations",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.RoleName = "old-role"
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = ptr.To(int32(1))
				pcs.Spec.Template.Cliques[0].Spec.StartsAfter = []string{"dep1"}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.RoleName = "new-role"
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = ptr.To(int32(2))
				pcs.Spec.Template.Cliques[0].Spec.StartsAfter = []string{"dep1", "dep2"}
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Invalid: schedulerName is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.SchedulerName = ""
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.SchedulerName = "default-scheduler"
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Invalid: PCS resourceClaimTemplates is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceClaimTemplates = []grovecorev1beta1.ResourceClaimTemplateConfig{
					{Name: "tpl-a", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{}},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceClaimTemplates = []grovecorev1beta1.ResourceClaimTemplateConfig{
					{Name: "tpl-b", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{}},
				}
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Invalid: PCS resourceSharing is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceSharing = []grovecorev1beta1.PCSResourceSharingSpec{
					{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceSharing = []grovecorev1beta1.PCSResourceSharingSpec{
					{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopePerReplica}},
				}
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Invalid: PCLQ resourceSharing is immutable",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].ResourceSharing = []grovecorev1beta1.ResourceSharingSpec{
					{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].ResourceSharing = []grovecorev1beta1.ResourceSharingSpec{
					{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopePerReplica},
				}
				return pcs
			},
			expectError:    true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "Valid: PCS resourceClaimTemplates unchanged",
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceClaimTemplates = []grovecorev1beta1.ResourceClaimTemplateConfig{
					{Name: "tpl-a", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{}},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.ResourceClaimTemplates = []grovecorev1beta1.ResourceClaimTemplateConfig{
					{Name: "tpl-a", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{}},
				}
				return pcs
			},
			expectError: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			oldPCS := tc.setupOldPCS()
			newPCS := tc.setupNewPCS()

			validator := newPCSValidator(newPCS, admissionv1.Update, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			err := validator.validateUpdate(oldPCS)

			if tc.expectError {
				assert.Error(t, err, "Expected validation error for test case: %s", tc.name)
				assert.Contains(t, err.Error(), tc.expectedErrMsg, "Error message should contain expected text")
			} else {
				assert.NoError(t, err, "Expected no validation error for test case: %s", tc.name)
			}
		})
	}
}

// TestMinAvailableUpdatesRequireSchedulingBaseline verifies admission uses the old PCS's applied baseline.
// Effective defaults are compared by value, and scheduling changes remain allowed after initialization even
// when ObservedGeneration is nil. The guard must not block unrelated template changes.
func TestMinAvailableUpdatesRequireSchedulingBaseline(t *testing.T) {
	t.Parallel()
	components := []struct {
		name                string
		cliqueName          string
		scalingGroupName    string
		defaultMinAvailable int32
		fieldPath           string
	}{
		{name: "standalone clique", cliqueName: "frontend", defaultMinAvailable: 3, fieldPath: "spec.template.cliques[0].spec.minAvailable"},
		{name: "scaling-group member clique", cliqueName: "worker", defaultMinAvailable: 3, fieldPath: "spec.template.cliques[1].spec.minAvailable"},
		{name: "scaling group", scalingGroupName: "sg-y", defaultMinAvailable: 1, fieldPath: "spec.template.podCliqueScalingGroups[1].minAvailable"},
	}
	for _, component := range components {
		t.Run(component.name, func(t *testing.T) {
			t.Parallel()
			buildPCS := func(appliedHash *string, minAvailable *int32) *grovecorev1beta1.PodCliqueSet {
				builder := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
					WithPodCliqueSetGenerationHash(new("legacy")).
					WithAppliedSchedulingConfigurationHash(appliedHash)
				for _, name := range []string{"frontend", "worker", "peer"} {
					cliqueMinAvailable := new(int32(1))
					if name == component.cliqueName {
						cliqueMinAvailable = minAvailable
					}
					clique := testutils.NewPodCliqueTemplateSpecBuilder(name).WithReplicas(3)
					if cliqueMinAvailable != nil {
						clique.WithMinAvailable(*cliqueMinAvailable)
					}
					builder.WithPodCliqueTemplateSpec(clique.Build())
				}
				for _, config := range []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "sg-x", CliqueNames: []string{"worker"}, Replicas: new(int32(2)), MinAvailable: new(int32(1))},
					{Name: "sg-y", CliqueNames: []string{"peer"}, Replicas: new(int32(2)), MinAvailable: new(int32(1))},
				} {
					if config.Name == component.scalingGroupName {
						config.MinAvailable = minAvailable
					}
					builder.WithPodCliqueScalingGroupConfig(config)
				}
				return builder.Build()
			}
			tests := []struct {
				name              string
				oldAppliedHash    *string
				newAppliedHash    *string
				oldMinAvailable   *int32
				newMinAvailable   *int32
				changeAnnotations bool
				wantForbidden     bool
			}{
				{name: "missing baseline rejects an increase", oldMinAvailable: new(int32(1)), newMinAvailable: new(int32(2)), wantForbidden: true},
				{name: "missing baseline rejects a decrease", oldMinAvailable: new(int32(2)), newMinAvailable: new(int32(1)), wantForbidden: true},
				{name: "initialized baseline permits a change", oldAppliedHash: new("initialized"), newMinAvailable: new(int32(2)), oldMinAvailable: new(int32(1))},
				{name: "unchanged value needs no baseline", oldMinAvailable: new(int32(1)), newMinAvailable: new(int32(1))},
				{name: "new status cannot claim initialization", newAppliedHash: new("claimed"), oldMinAvailable: new(int32(1)), newMinAvailable: new(int32(2)), wantForbidden: true},
				{name: "old initialized status permits a change even when new status omits it", oldAppliedHash: new("initialized"), oldMinAvailable: new(int32(1)), newMinAvailable: new(int32(2))},
				{name: "nil and explicit default are equivalent", newMinAvailable: new(component.defaultMinAvailable)},
				{name: "explicit default and nil are equivalent", oldMinAvailable: new(component.defaultMinAvailable)},
				{name: "nil defaults are unchanged"},
				{name: "changed effective default needs a baseline", newMinAvailable: new(component.defaultMinAvailable + 1), wantForbidden: true},
				{name: "unrelated annotations need no baseline", oldMinAvailable: new(int32(1)), newMinAvailable: new(int32(1)), changeAnnotations: true},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					oldPCS := buildPCS(tc.oldAppliedHash, tc.oldMinAvailable)
					newPCS := buildPCS(tc.newAppliedHash, tc.newMinAvailable)
					if tc.changeAnnotations {
						newPCS.Spec.Template.Cliques[0].Annotations = map[string]string{"revision": "new"}
					}
					beforeOld, beforeNew := oldPCS.DeepCopy(), newPCS.DeepCopy()
					validator := newPCSValidator(newPCS, admissionv1.Update, defaultTASConfig(),
						groveconfigv1beta1.SchedulerConfiguration{}, nil, testutils.NewDefaultFakeRegistry())

					errs := validator.validatePodCliqueSetTemplateSpecUpdate(oldPCS, field.NewPath("spec", "template"))

					if tc.wantForbidden {
						require.Len(t, errs, 1)
						assert.Equal(t, field.ErrorTypeForbidden, errs[0].Type)
						assert.Equal(t, component.fieldPath, errs[0].Field)
						assert.Equal(t, "scheduling configuration is not initialized yet. Retry after Grove initializes it", errs[0].Detail)
					} else {
						assert.Empty(t, errs, "unchanged or initialized scheduling must be admitted")
					}
					assert.Equal(t, beforeOld, oldPCS, "admission must not mutate the old object")
					assert.Equal(t, beforeNew, newPCS, "admission must not mutate the new object")
				})
			}
		})
	}
}

func TestPodCliqueScalingGroupConfigsUpdateValidation(t *testing.T) {
	tests := []struct {
		name           string
		oldConfigs     []grovecorev1beta1.PodCliqueScalingGroupConfig
		newConfigs     []grovecorev1beta1.PodCliqueScalingGroupConfig
		expectedErrors bool
		expectedErrMsg string
	}{
		{
			name: "same configs - should pass",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			expectedErrors: false,
		},
		{
			name: "different clique names - should fail",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique3"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			expectedErrors: true,
			expectedErrMsg: "field is immutable",
		},
		{
			name: "different min available - should pass",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1", "clique2"},
					MinAvailable: ptr.To(int32(2)),
				},
			},
			expectedErrors: false,
		},
		{
			name: "adding new config - should fail",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
				},
				{
					CliqueNames:  []string{"clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			expectedErrors: true,
			expectedErrMsg: "not allowed to add or remove",
		},
		{
			name: "removing config - should fail",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
				},
				{
					CliqueNames:  []string{"clique2"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			expectedErrors: true,
			expectedErrMsg: "not allowed to add or remove",
		},
		{
			name:           "nil to empty slice - should pass",
			oldConfigs:     nil,
			newConfigs:     []grovecorev1beta1.PodCliqueScalingGroupConfig{},
			expectedErrors: false,
		},
		{
			name:           "empty slice to nil - should pass",
			oldConfigs:     []grovecorev1beta1.PodCliqueScalingGroupConfig{},
			newConfigs:     nil,
			expectedErrors: false,
		},
		{
			name: "nil min available in both - should pass",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: nil,
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: nil,
				},
			},
			expectedErrors: false,
		},
		{
			name: "nil to non-nil min available - should pass",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: nil,
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
				},
			},
			expectedErrors: false,
		},
		{
			name: "same resourceSharing - should pass",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "sg1",
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
					ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
						{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}},
					},
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "sg1",
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
					ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
						{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}},
					},
				},
			},
			expectedErrors: false,
		},
		{
			name: "different resourceSharing - should fail",
			oldConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "sg1",
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
					ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
						{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}},
					},
				},
			},
			newConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:         "sg1",
					CliqueNames:  []string{"clique1"},
					MinAvailable: ptr.To(int32(1)),
					ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
						{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "share-a", Scope: grovecorev1beta1.ResourceSharingScopePerReplica}},
					},
				},
			},
			expectedErrors: true,
			expectedErrMsg: "field is immutable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Create old and new PCS objects
			oldPCS := createTestPodCliqueSet("test")
			oldPCS.Spec.Template.PodCliqueScalingGroupConfigs = tc.oldConfigs
			oldPCS.Status.AppliedSchedulingConfigurationHash = new("initialized")

			newPCS := createTestPodCliqueSet("test")
			newPCS.Spec.Template.PodCliqueScalingGroupConfigs = tc.newConfigs

			// Create validator and validate update
			validator := newPCSValidator(newPCS, admissionv1.Update, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec", "template", "podCliqueScalingGroupConfigs")
			validationErrors := validator.validatePodCliqueScalingGroupConfigsUpdate(oldPCS, fldPath)

			if tc.expectedErrors {
				assert.NotEmpty(t, validationErrors, "Expected validation errors for test case: %s", tc.name)
				var errorMessages []string
				for _, err := range validationErrors {
					errorMessages = append(errorMessages, err.Error())
				}
				errorString := fmt.Sprintf("%v", errorMessages)
				assert.Contains(t, errorString, tc.expectedErrMsg, "Error message should contain expected text")
			} else {
				assert.Empty(t, validationErrors, "Expected no validation errors for test case: %s", tc.name)
			}
		})
	}
}

// TestValidateCliqueDependencies tests validation of clique dependencies for cycles and unknown cliques.
func TestValidateCliqueDependencies(t *testing.T) {
	fldPath := field.NewPath("spec", "template", "cliques")

	tests := []struct {
		// name identifies this test case
		name string
		// cliques is the list of clique templates to validate
		cliques []*grovecorev1beta1.PodCliqueTemplateSpec
		// expectError indicates whether validation should fail
		expectError bool
		// errorContains is a substring expected in the error message
		errorContains string
	}{
		{
			name: "valid dependencies with no cycles",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{
					Name: "clique1",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{},
					},
				},
				{
					Name: "clique2",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique1"},
					},
				},
			},
			expectError: false,
		},
		{
			name: "circular dependency between two cliques",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{
					Name: "clique1",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique2"},
					},
				},
				{
					Name: "clique2",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique1"},
					},
				},
			},
			expectError:   true,
			errorContains: "circular dependencies",
		},
		{
			name: "dependency on unknown clique",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{
					Name: "clique1",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"unknown-clique"},
					},
				},
			},
			expectError:   true,
			errorContains: "unknown clique names found",
		},
		{
			name: "three-way circular dependency",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{
					Name: "clique1",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique3"},
					},
				},
				{
					Name: "clique2",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique1"},
					},
				},
				{
					Name: "clique3",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{"clique2"},
					},
				},
			},
			expectError:   true,
			errorContains: "circular dependencies",
		},
		{
			name: "no dependencies passes validation",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{
					Name: "clique1",
					Spec: grovecorev1beta1.PodCliqueSpec{
						StartsAfter: []string{},
					},
				},
			},
			expectError: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateCliqueDependencies(test.cliques, fldPath)
			if test.expectError {
				assert.NotEmpty(t, errs)
				if test.errorContains != "" {
					errorString := ""
					for _, err := range errs {
						errorString += err.Error()
					}
					assert.Contains(t, errorString, test.errorContains)
				}
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

// TestValidateScaleConfig tests validation of autoscaling configuration.
func TestValidateScaleConfig(t *testing.T) {
	fldPath := field.NewPath("spec", "autoScalingConfig")

	tests := []struct {
		// name identifies this test case
		name string
		// scaleConfig is the autoscaling configuration to validate
		scaleConfig *grovecorev1beta1.AutoScalingConfig
		// minAvailable is the minimum available pods
		minAvailable int32
		// expectError indicates whether validation should fail
		expectError bool
		// errorContains is a substring expected in the error message
		errorContains string
	}{
		{
			name: "valid scale config",
			scaleConfig: &grovecorev1beta1.AutoScalingConfig{
				MinReplicas: ptr.To(int32(2)),
				MaxReplicas: 5,
			},
			minAvailable: 1,
			expectError:  false,
		},
		{
			name: "minReplicas less than minAvailable returns error",
			scaleConfig: &grovecorev1beta1.AutoScalingConfig{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 5,
			},
			minAvailable:  2,
			expectError:   true,
			errorContains: "must be greater than or equal to podCliqueSpec.minAvailable",
		},
		{
			name: "maxReplicas less than minReplicas returns error",
			scaleConfig: &grovecorev1beta1.AutoScalingConfig{
				MinReplicas: ptr.To(int32(5)),
				MaxReplicas: 3,
			},
			minAvailable:  1,
			expectError:   true,
			errorContains: "must be greater than or equal to podCliqueSpec.minReplicas",
		},
		{
			name: "minReplicas equal to maxReplicas passes validation",
			scaleConfig: &grovecorev1beta1.AutoScalingConfig{
				MinReplicas: ptr.To(int32(5)),
				MaxReplicas: 5,
			},
			minAvailable: 1,
			expectError:  false,
		},
		{
			// The CRD marks scaleConfig.minReplicas optional with no schema default, so the
			// validating webhook can observe it unset whenever defaulting did not run. Validation
			// must report the missing field instead of panicking on the nil dereference.
			name: "nil minReplicas reports field required without panicking",
			scaleConfig: &grovecorev1beta1.AutoScalingConfig{
				MaxReplicas: 5,
			},
			minAvailable:  1,
			expectError:   true,
			errorContains: "field is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateScaleConfig(tt.scaleConfig, tt.minAvailable, fldPath)
			if tt.expectError {
				assert.NotEmpty(t, errs)
				if tt.errorContains != "" {
					errorString := ""
					for _, err := range errs {
						errorString += err.Error()
					}
					assert.Contains(t, errorString, tt.errorContains)
				}
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestEnvVarValidation(t *testing.T) {
	testCases := []struct {
		description    string
		containers     []corev1.Container
		initContainers []corev1.Container
		errorMatchers  []testutils.ErrorMatcher
	}{
		{
			description: "Valid env var names",
			containers: []corev1.Container{
				{
					Name:  "main",
					Image: "test:latest",
					Env: []corev1.EnvVar{
						{Name: "MY_VAR"},
						{Name: "_PRIVATE"},
						{Name: "Var123"},
						{Name: "MY-VAR"},
						{Name: "my.var"},
					},
				},
			},
		},
		{
			description: "Env var name starting with digit",
			containers: []corev1.Container{
				{
					Name:  "main",
					Image: "test:latest",
					Env:   []corev1.EnvVar{{Name: "1VAR"}},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].spec.podSpec.containers[0].env[0].name"},
			},
		},
		{
			description: "Duplicate env var names in same container",
			containers: []corev1.Container{
				{
					Name:  "main",
					Image: "test:latest",
					Env: []corev1.EnvVar{
						{Name: "MY_VAR"},
						{Name: "MY_VAR"},
					},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.cliques[0].spec.podSpec.containers[0].env"},
			},
		},
		{
			description: "Duplicate env var names in initContainers",
			initContainers: []corev1.Container{
				{
					Name:  "init",
					Image: "test:latest",
					Env: []corev1.EnvVar{
						{Name: "INIT_VAR"},
						{Name: "INIT_VAR"},
					},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.cliques[0].spec.podSpec.initContainers[0].env"},
			},
		},
		{
			description: "Same env var name in different containers is valid",
			containers: []corev1.Container{
				{
					Name:  "first",
					Image: "test:latest",
					Env:   []corev1.EnvVar{{Name: "SHARED_VAR"}},
				},
				{
					Name:  "second",
					Image: "test:latest",
					Env:   []corev1.EnvVar{{Name: "SHARED_VAR"}},
				},
			},
		},
		{
			description: "Empty env list",
			containers: []corev1.Container{
				{
					Name:  "main",
					Image: "test:latest",
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			clique := testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithReplicas(1).
				WithRoleName("dummy-worker-role").
				WithMinAvailable(1)

			for _, c := range tc.containers {
				clique = clique.WithContainer(c)
			}
			for _, c := range tc.initContainers {
				clique = clique.WithInitContainer(c)
			}

			pcs := testutils.NewPodCliqueSetBuilder("inference", "default", uuid.NewUUID()).
				WithReplicas(1).
				WithTerminationDelay(4 * time.Hour).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithPodCliqueTemplateSpec(clique.Build()).
				Build()

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			_, errs := validator.validate()

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.NoError(t, errs.ToAggregate(), "Expected no validation error for test case: %s", tc.description)
			}
		})
	}
}

// Test that only unique container names are allowed for a PodCliqueSet
// Failures must be detected at the PodCliqueSet validation stage
func TestContainerNameValidation(t *testing.T) {
	testCases := []struct {
		description    string
		containers     []corev1.Container
		initContainers []corev1.Container
		errorMatchers  []testutils.ErrorMatcher
		duplicateNames []string
	}{
		{
			description: "Duplicate ctr names within containers",
			containers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
				{Name: "main", Image: "test:latest"},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.cliques[0].spec.podSpec.containers"},
			},
			duplicateNames: []string{"main"},
		},
		{
			description: "Duplicate ctr names within initContainers",
			containers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
			},
			initContainers: []corev1.Container{
				{Name: "setup", Image: "test:latest"},
				{Name: "setup", Image: "test:latest"},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.cliques[0].spec.podSpec.initContainers"},
			},
			duplicateNames: []string{"setup"},
		},
		{
			description: "Duplicate ctr names within containers and initContainers",
			containers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
			},
			initContainers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.cliques[0].spec.podSpec.initContainers"},
			},
			duplicateNames: []string{"main"},
		},
		{
			description: "Unique ctr names",
			containers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
				{Name: "sidecar", Image: "test:latest"},
			},
			initContainers: []corev1.Container{
				{Name: "setup", Image: "test:latest"},
				{Name: "prepare", Image: "test:latest"},
			},
		},
		{
			description: "Unique ctr names (without initContainers)",
			containers: []corev1.Container{
				{Name: "main", Image: "test:latest"},
				{Name: "sidecar", Image: "test:latest"},
			},
		},
	}

	for _, operation := range []admissionv1.Operation{admissionv1.Create, admissionv1.Update} {
		t.Run(string(operation), func(t *testing.T) {
			for _, tc := range testCases {
				t.Run(tc.description, func(t *testing.T) {
					clique := testutils.NewPodCliqueTemplateSpecBuilder("worker").
						WithReplicas(1).
						WithRoleName("dummy-worker-role").
						WithMinAvailable(1)

					for _, c := range tc.containers {
						clique = clique.WithContainer(c)
					}
					for _, c := range tc.initContainers {
						clique = clique.WithInitContainer(c)
					}

					pcs := testutils.NewPodCliqueSetBuilder("inference", "default", uuid.NewUUID()).
						WithReplicas(1).
						WithTerminationDelay(4 * time.Hour).
						WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
						WithPodCliqueTemplateSpec(clique.Build()).
						Build()

					validator := newPCSValidator(pcs, operation, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
					_, errs := validator.validate()

					if tc.errorMatchers != nil {
						testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
						require.Len(t, errs, len(tc.errorMatchers))
						assert.Equal(t, tc.duplicateNames, errs[0].BadValue)
					} else {
						assert.NoError(t, errs.ToAggregate(), "Expected no validation error for test case: %s", tc.description)
					}
				})
			}
		})
	}
}

// ---------------------------- Resource Sharing Validation Tests ----------------------------

func TestValidateResourceClaimTemplates(t *testing.T) {
	tests := []struct {
		name          string
		templates     []grovecorev1beta1.ResourceClaimTemplateConfig
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			name: "valid unique names",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{
				{Name: "gpu-mps", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{{Name: "gpu"}}}}}},
				{Name: "shared-mem", TemplateSpec: resourcev1.ResourceClaimTemplateSpec{Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{{Name: "mem"}}}}}},
			},
		},
		{
			name: "empty name",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{
				{Name: ""},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceClaimTemplates[0].name"},
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceClaimTemplates[0].templateSpec.spec.devices.requests"},
			},
		},
		{
			name: "empty template spec",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{
				{Name: "gpu-mps"},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceClaimTemplates[0].templateSpec.spec.devices.requests"},
			},
		},
		{
			name: "duplicate names",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{
				{Name: "gpu-mps"},
				{Name: "gpu-mps"},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceClaimTemplates[0].templateSpec.spec.devices.requests"},
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceClaimTemplates[1].templateSpec.spec.devices.requests"},
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.resourceClaimTemplates.name"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("my-pcs")
			pcs.Spec.Template.ResourceClaimTemplates = tc.templates

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec", "template", "resourceClaimTemplates")
			errs := validator.validateResourceClaimTemplates(fldPath)

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidateResourceSharingSpecs(t *testing.T) {
	tests := []struct {
		name          string
		templates     []grovecorev1beta1.ResourceClaimTemplateConfig
		refs          []grovecorev1beta1.ResourceSharingSpec
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			name:      "valid refs",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{{Name: "gpu-mps"}},
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
			},
		},
		{
			name: "empty ref name",
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceSharing[0].name"},
			},
		},
		{
			name:      "duplicate refs",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{{Name: "gpu-mps"}},
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
				{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeDuplicate, Field: "spec.template.resourceSharing[1].name"},
			},
		},
		{
			name:      "namespace set for internal template",
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{{Name: "gpu-mps"}},
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "gpu-mps", Namespace: "other-ns", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.resourceSharing[0].namespace"},
			},
		},
		{
			name: "external ref (no internal match) with namespace is valid",
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "external-tpl", Namespace: "shared-ns", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
			},
		},
		{
			name: "invalid scope",
			refs: []grovecorev1beta1.ResourceSharingSpec{
				{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScope("BadScope")},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeNotSupported, Field: "spec.template.resourceSharing[0].scope"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("my-pcs")
			pcs.Spec.Template.ResourceClaimTemplates = tc.templates
			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec", "template", "resourceSharing")
			errs := validator.validateResourceSharingSpecs(tc.refs, fldPath)

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidatePCSResourceSharing(t *testing.T) {
	tests := []struct {
		name          string
		cliqueNames   []string
		groupConfigs  []grovecorev1beta1.PodCliqueScalingGroupConfig
		refs          []grovecorev1beta1.PCSResourceSharingSpec
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			name:        "valid filter with known clique name",
			cliqueNames: []string{"worker"},
			refs: []grovecorev1beta1.PCSResourceSharingSpec{
				{
					ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
					Filter:              &grovecorev1beta1.PCSResourceSharingFilter{ChildCliqueNames: []string{"worker"}},
				},
			},
		},
		{
			name:        "valid filter with known group name",
			cliqueNames: []string{"worker"},
			groupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "sga", CliqueNames: []string{"worker"}},
			},
			refs: []grovecorev1beta1.PCSResourceSharingSpec{
				{
					ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
					Filter:              &grovecorev1beta1.PCSResourceSharingFilter{ChildScalingGroupNames: []string{"sga"}},
				},
			},
		},
		{
			name:        "invalid clique name in filter",
			cliqueNames: []string{"worker"},
			refs: []grovecorev1beta1.PCSResourceSharingSpec{
				{
					ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
					Filter:              &grovecorev1beta1.PCSResourceSharingFilter{ChildCliqueNames: []string{"nonexistent"}},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeNotFound, Field: "spec.template.resourceSharing[0].filter.childCliqueNames[0]"},
			},
		},
		{
			name:        "invalid group name in filter",
			cliqueNames: []string{"worker"},
			refs: []grovecorev1beta1.PCSResourceSharingSpec{
				{
					ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
					Filter:              &grovecorev1beta1.PCSResourceSharingFilter{ChildScalingGroupNames: []string{"nonexistent"}},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeNotFound, Field: "spec.template.resourceSharing[0].filter.childScalingGroupNames[0]"},
			},
		},
		{
			name:        "empty filter (no names specified)",
			cliqueNames: []string{"worker"},
			refs: []grovecorev1beta1.PCSResourceSharingSpec{
				{
					ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
					Filter:              &grovecorev1beta1.PCSResourceSharingFilter{},
				},
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeRequired, Field: "spec.template.resourceSharing[0].filter"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("my-pcs")
			pcs.Spec.Template.Cliques = nil
			for _, name := range tc.cliqueNames {
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, createPodCliqueTemplate(name))
			}
			pcs.Spec.Template.PodCliqueScalingGroupConfigs = tc.groupConfigs
			pcs.Spec.Template.ResourceSharing = tc.refs

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec", "template", "resourceSharing")
			errs := validator.validatePCSResourceSharing(tc.refs, fldPath)

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidatePCSGResourceSharing(t *testing.T) {
	tests := []struct {
		name          string
		cfg           grovecorev1beta1.PodCliqueScalingGroupConfig
		templates     []grovecorev1beta1.ResourceClaimTemplateConfig
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			name: "valid PCSG sharing with clique filter",
			cfg: grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:        "sga",
				CliqueNames: []string{"worker"},
				ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
					{
						ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
						Filter:              &grovecorev1beta1.PCSGResourceSharingFilter{ChildCliqueNames: []string{"worker"}},
					},
				},
			},
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{{Name: "gpu-mps"}},
		},
		{
			name: "invalid clique name in PCSG filter",
			cfg: grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:        "sga",
				CliqueNames: []string{"worker"},
				ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
					{
						ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
						Filter:              &grovecorev1beta1.PCSGResourceSharingFilter{ChildCliqueNames: []string{"unknown-clique"}},
					},
				},
			},
			templates: []grovecorev1beta1.ResourceClaimTemplateConfig{{Name: "gpu-mps"}},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeNotFound, Field: "spec.template.podCliqueScalingGroups[0].resourceSharing[0].filter.childCliqueNames[0]"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("my-pcs")
			pcs.Spec.Template.ResourceClaimTemplates = tc.templates
			// Add cliques referenced by the PCSG
			for _, cn := range tc.cfg.CliqueNames {
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, createPodCliqueTemplate(cn))
			}

			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(), groveconfigv1beta1.SchedulerConfiguration{Profiles: []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}}, DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube)}, nil, testutils.NewDefaultFakeRegistry())
			fldPath := field.NewPath("spec", "template", "podCliqueScalingGroups").Index(0).Child("resourceSharing")
			errs := validator.validatePCSGResourceSharing(tc.cfg, fldPath)

			if tc.errorMatchers != nil {
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidateTopologyConstraintsPCSTopologyName(t *testing.T) {
	schedulerConfig := groveconfigv1beta1.SchedulerConfiguration{
		Profiles:           []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}},
		DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
	}
	tasConfig := groveconfigv1beta1.TopologyAwareSchedulingConfiguration{Enabled: true}

	tests := []struct {
		name          string
		operation     admissionv1.Operation
		setupOldPCS   func() *grovecorev1beta1.PodCliqueSet
		setupNewPCS   func() *grovecorev1beta1.PodCliqueSet
		clusterObjs   []client.Object
		errorMatchers []testutils.ErrorMatcher
	}{
		{
			name:      "create allows child-only explicit topology constraint",
			operation: admissionv1.Create,
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-topology-create")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack: &grovecorev1beta1.TopologyPackConstraint{
						RequiredDomain: grovecorev1beta1.TopologyDomainHost,
					},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
		},
		{
			name:      "create allows child topologyName when it matches PCS",
			operation: admissionv1.Create,
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-child-topology-match")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack: &grovecorev1beta1.TopologyPackConstraint{
						RequiredDomain: grovecorev1beta1.TopologyDomainZone,
					},
				}
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack: &grovecorev1beta1.TopologyPackConstraint{
						RequiredDomain: grovecorev1beta1.TopologyDomainHost,
					},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
		},
		{
			name:      "create rejects child topologyName that differs from PCS",
			operation: admissionv1.Create,
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-child-topology-mismatch")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack: &grovecorev1beta1.TopologyPackConstraint{
						RequiredDomain: grovecorev1beta1.TopologyDomainZone,
					},
				}
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-b",
					Pack: &grovecorev1beta1.TopologyPackConstraint{
						RequiredDomain: grovecorev1beta1.TopologyDomainHost,
					},
				}
				return pcs
			},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeInvalid, Field: "spec.template.cliques[0].topologyConstraint.topologyName"},
			},
		},
		{
			name:      "update repairs legacy missing child topologyName",
			operation: admissionv1.Update,
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-missing")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-missing")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
		},
		{
			name:      "update repairs legacy child topologyName through PCS inheritance",
			operation: admissionv1.Update,
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-inherited-child")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainZone},
				}
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-inherited-child")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainZone},
				}
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
		},
		{
			name:      "update does not treat topologyName-only PCS constraint as repairable legacy shape",
			operation: admissionv1.Update,
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-child")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-child")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainZone},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeForbidden, Field: "spec.template.topologyConstraint"},
			},
		},
		{
			name:      "update repair does not allow changing child pack.required",
			operation: admissionv1.Update,
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-packdomain")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-packdomain")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeForbidden, Field: "spec.template.cliques[0].topologyConstraint"},
			},
		},
		{
			name:      "update repair does not allow changing existing topologyName while adding missing pack.required",
			operation: admissionv1.Update,
			setupOldPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-pcs-packdomain")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-a",
				}
				return pcs
			},
			setupNewPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createTestPodCliqueSet("pcs-repair-pcs-packdomain")
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "topo-b",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost},
				}
				return pcs
			},
			clusterObjs: []client.Object{createTestClusterTopology()},
			errorMatchers: []testutils.ErrorMatcher{
				{ErrorType: field.ErrorTypeForbidden, Field: "spec.template.cliques[0].topologyConstraint"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := testutils.CreateDefaultFakeClient(tc.clusterObjs)
			newPCS := tc.setupNewPCS()
			localRegistry := &testutils.FakeSchedulerRegistry{
				Backends: map[string]scheduler.Backend{
					"default-scheduler":                         testutils.NewFakeSchedulerBackend("default-scheduler"),
					string(groveconfigv1beta1.SchedulerNameKai): kai.New(fakeClient, fakeClient.Scheme(), nil, groveconfigv1beta1.SchedulerProfile{Name: groveconfigv1beta1.SchedulerNameKai}),
				},
				DefaultBackend: "default-scheduler",
			}
			validator := newPCSValidator(newPCS, tc.operation, tasConfig, schedulerConfig, fakeClient, localRegistry)

			var (
				err  error
				errs field.ErrorList
			)
			switch tc.operation {
			case admissionv1.Create:
				_, errs = validator.validate()
				_, topologyErrs := validator.validateTopologyConstraintsOnCreate(context.Background())
				errs = append(errs, topologyErrs...)
				err = errs.ToAggregate()
			case admissionv1.Update:
				errs = validator.validatePodCliqueSetTemplateSpecUpdate(tc.setupOldPCS(), field.NewPath("spec").Child("template"))
				err = validator.validateUpdate(tc.setupOldPCS())
			default:
				t.Fatalf("unsupported operation %s", tc.operation)
			}

			if tc.errorMatchers != nil {
				require.Error(t, err)
				testutils.AssertErrorMatches(t, errs, tc.errorMatchers)
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestPodTemplateUpdatesDuringReplicaRecreation verifies admission permits supported template changes during
// recreation.
func TestPodTemplateUpdatesDuringReplicaRecreation(t *testing.T) {
	activeRecreation := &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true)}
	completedRecreation := activeRecreation.DeepCopy()
	completedRecreation.UpdateEndedAt = ptr.To(metav1.Now())
	tests := []struct {
		name       string
		progress   *grovecorev1beta1.PodCliqueSetUpdateProgress
		mutate     func(*grovecorev1beta1.PodCliqueSet)
		wantFields []string
	}{
		{name: "standalone image change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "s2"
			},
			wantFields: []string{"spec.template.cliques[0].spec.podSpec"}},
		{name: "PCSG member image change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[1].Spec.PodSpec.Containers[0].Image = "s2"
			},
			wantFields: []string{"spec.template.cliques[1].spec.podSpec"}},
		{name: "init container change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[1].Spec.PodSpec.InitContainers = []corev1.Container{{Name: "init", Image: "s2"}}
			},
			wantFields: []string{"spec.template.cliques[1].spec.podSpec"}},
		{name: "pod volume change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			},
			wantFields: []string{"spec.template.cliques[0].spec.podSpec"}},
		{name: "pod template labels change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Labels = map[string]string{"version": "s2"}
			},
			wantFields: []string{"spec.template.cliques[0].labels"}},
		{name: "pod template annotations change rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[1].Annotations = map[string]string{"version": "s2"}
			},
			wantFields: []string{"spec.template.cliques[1].annotations"}},
		{name: "PCS priority change rejected", progress: activeRecreation,
			mutate:     func(pcs *grovecorev1beta1.PodCliqueSet) { pcs.Spec.Template.PriorityClassName = "s2" },
			wantFields: []string{"spec.template.priorityClassName"}},
		{name: "template change combined with MinAvailable rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[1].Spec.PodSpec.Containers[0].Image = "s2"
				pcs.Spec.Template.PodCliqueScalingGroupConfigs[0].MinAvailable = ptr.To[int32](2)
			}, wantFields: []string{"spec.template.cliques[1].spec.podSpec"}},
		{name: "submitted status cannot bypass rejection", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "s2"
				pcs.Status.UpdateProgress = nil
			}, wantFields: []string{"spec.template.cliques[0].spec.podSpec"}},
		{name: "all changed clique templates rejected", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				for _, clique := range pcs.Spec.Template.Cliques {
					clique.Spec.PodSpec.Containers[0].Image = "s2"
				}
			}, wantFields: []string{"spec.template.cliques[0].spec.podSpec", "spec.template.cliques[1].spec.podSpec"}},
		{name: "unchanged templates accepted", progress: activeRecreation, mutate: func(*grovecorev1beta1.PodCliqueSet) {}},
		{name: "PCS scaling accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) { pcs.Spec.Replicas++ }},
		{name: "standalone scaling accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) { pcs.Spec.Template.Cliques[0].Spec.Replicas++ }},
		{name: "PCSG scaling accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.PodCliqueScalingGroupConfigs[0].Replicas = ptr.To[int32](3)
			}},
		{name: "standalone MinAvailable change accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.MinAvailable = ptr.To[int32](2)
			}},
		{name: "PCSG MinAvailable change accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.PodCliqueScalingGroupConfigs[0].MinAvailable = ptr.To[int32](2)
			}},
		{name: "clique reorder accepted by name", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0], pcs.Spec.Template.Cliques[1] = pcs.Spec.Template.Cliques[1], pcs.Spec.Template.Cliques[0]
			}},
		{name: "empty and nil metadata accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Labels = map[string]string{}
				pcs.Spec.Template.Cliques[1].Annotations = map[string]string{}
			}},
		{name: "overridden clique priority accepted", progress: activeRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.PriorityClassName = "ignored"
			}},
		{name: "template change accepted before any update",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "s2"
			}},
		{name: "template supersession accepted during ordinary update", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{},
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "s2"
			}},
		{name: "template change accepted after recreation completes", progress: completedRecreation,
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[1].Spec.PodSpec.Containers[0].Image = "s2"
			}},
	}
	for _, strategy := range []grovecorev1beta1.UpdateStrategyType{grovecorev1beta1.CoherentStrategy, grovecorev1beta1.RollingRecreateStrategy, grovecorev1beta1.OnDeleteStrategy} {
		t.Run(string(strategy), func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					oldPCS := testutils.NewPodCliqueSetBuilder("workload", "default", uuid.NewUUID()).
						WithPodCliqueTemplateSpec(&grovecorev1beta1.PodCliqueTemplateSpec{Name: "standalone", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2, MinAvailable: ptr.To[int32](1), PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "workload", Image: "s1"}}}}}).
						WithPodCliqueTemplateSpec(&grovecorev1beta1.PodCliqueTemplateSpec{Name: "member", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2, MinAvailable: ptr.To[int32](1), PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "workload", Image: "s1-member"}}}}}).
						WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{Name: "group", CliqueNames: []string{"member"}, Replicas: ptr.To[int32](2), MinAvailable: ptr.To[int32](1)}).
						WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: strategy}).
						WithAppliedSchedulingConfigurationHash(new("initialized")).
						WithUpdateProgress(tc.progress.DeepCopy()).Build()
					newPCS := oldPCS.DeepCopy()
					tc.mutate(newPCS)
					validator := &pcsValidator{pcs: newPCS}
					errs := validator.validatePodCliqueSetTemplateSpecUpdate(oldPCS, field.NewPath("spec", "template"))
					gotFields := make([]string, 0, len(errs))
					for _, err := range errs {
						assert.Equal(t, field.ErrorTypeForbidden, err.Type)
						assert.Contains(t, err.Detail, "Retry after recreation completes")
						gotFields = append(gotFields, err.Field)
					}
					assert.ElementsMatch(t, tc.wantFields, gotFields)
				})
			}
		})
	}
}

func TestValidateRollingUpdateConfiguration(t *testing.T) {
	testCases := []struct {
		description    string
		updateStrategy grovecorev1beta1.UpdateStrategyType
		rollingUpdate  *grovecorev1beta1.RollingUpdateConfiguration
		minAvailable   int32
		wantErrType    *field.ErrorType
	}{
		{
			description:    "OnDelete rejects RollingUpdate when set",
			updateStrategy: grovecorev1beta1.OnDeleteStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](1)},
			wantErrType:    ptr.To(field.ErrorTypeForbidden),
		},
		{
			description:    "OnDelete accepts nil RollingUpdate",
			updateStrategy: grovecorev1beta1.OnDeleteStrategy,
			rollingUpdate:  nil,
		},
		{
			description:    "nil RollingUpdate accepted under RollingRecreate",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  nil,
		},
		{
			description:    "MaxUnavailable zero rejected",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](0)},
			wantErrType:    ptr.To(field.ErrorTypeInvalid),
		},
		{
			description:    "MaxUnavailable negative rejected",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](-1)},
			wantErrType:    ptr.To(field.ErrorTypeInvalid),
		},
		{
			description:    "ProgressDeadline zero rejected",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{ProgressDeadline: &metav1.Duration{Duration: 0}},
			wantErrType:    ptr.To(field.ErrorTypeInvalid),
		},
		{
			description:    "ProgressDeadline negative rejected",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{ProgressDeadline: &metav1.Duration{Duration: -time.Minute}},
			wantErrType:    ptr.To(field.ErrorTypeInvalid),
		},
		{
			description:    "valid MaxUnavailable and ProgressDeadline accepted",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](2), ProgressDeadline: &metav1.Duration{Duration: 5 * time.Minute}},
		},
		{
			// Regression for #876: MaxUnavailable is a ceiling, not bounded above by the template
			// replica seed. A larger budget must be accepted so it stays valid after the live
			// component is scaled out independently of the template.
			description:    "RollingRecreate MaxUnavailable above template replicas accepted",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](5)},
		},
		{
			description:    "coherent MaxUnavailable less than minAvailable rejected",
			updateStrategy: grovecorev1beta1.CoherentStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](1)},
			minAvailable:   2,
			wantErrType:    ptr.To(field.ErrorTypeInvalid),
		},
		{
			description:    "coherent MaxUnavailable equal to minAvailable accepted",
			updateStrategy: grovecorev1beta1.CoherentStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](2)},
			minAvailable:   2,
		},
		{
			// Regression for #876: Coherent MaxUnavailable above the template replica seed accepted,
			// only the minAvailable floor applies.
			description:    "coherent MaxUnavailable above template replicas accepted",
			updateStrategy: grovecorev1beta1.CoherentStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](5)},
			minAvailable:   2,
		},
		{
			description:    "unset strategy resolves to RollingRecreate, MaxUnavailable below minAvailable accepted",
			updateStrategy: "",
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](1)},
			minAvailable:   2,
		},
		{
			description:    "rollingRecreate MaxUnavailable below minAvailable accepted, the bound is Coherent only",
			updateStrategy: grovecorev1beta1.RollingRecreateStrategy,
			rollingUpdate:  &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](1)},
			minAvailable:   3,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					UpdateStrategy: &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: tc.updateStrategy},
				},
			}
			v := &pcsValidator{pcs: pcs}
			errs := v.validateRollingUpdateConfiguration(tc.rollingUpdate, tc.minAvailable, field.NewPath("spec", "template", "cliques").Index(0).Child("rollingUpdate"))
			if tc.wantErrType == nil {
				assert.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.Equal(t, *tc.wantErrType, errs[0].Type)
		})
	}
}

func TestValidateRollingUpdateOnPCSGMemberRejected(t *testing.T) {
	pcs := createTestPodCliqueSet("inference")
	member := createPodCliqueTemplate("member")
	member.RollingUpdate = &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: ptr.To[int32](1)}
	pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, member)
	pcs.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{
		{Name: "sg", CliqueNames: []string{"member"}, Replicas: ptr.To[int32](1), MinAvailable: ptr.To[int32](1)},
	}

	validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(),
		groveconfigv1beta1.SchedulerConfiguration{
			Profiles:           []groveconfigv1beta1.SchedulerProfile{{Name: groveconfigv1beta1.SchedulerNameKube}},
			DefaultProfileName: string(groveconfigv1beta1.SchedulerNameKube),
		}, nil, testutils.NewDefaultFakeRegistry())
	_, errs := validator.validate()

	found := false
	for _, err := range errs {
		if err.Type == field.ErrorTypeForbidden && strings.Contains(err.Field, "rollingUpdate") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected a Forbidden error on a PCSG-member clique's rollingUpdate, got: %v", errs)
}

func TestValidatePodNameConstraints(t *testing.T) {
	// name returns a valid name of exactly n characters.
	name := func(n int) string { return strings.Repeat("a", n) }
	testCases := []struct {
		description string
		pcsName     string
		pcsgName    string
		pclqName    string
		wantErr     bool
	}{
		{
			description: "standalone PodClique at the 54-character limit",
			pcsName:     name(50),
			pclqName:    name(4),
		},
		{
			description: "standalone PodClique one character over the limit",
			pcsName:     name(50),
			pclqName:    name(5),
			wantErr:     true,
		},
		{
			description: "PodClique in a PodCliqueScalingGroup at the 49-character limit",
			pcsName:     name(45),
			pcsgName:    name(2),
			pclqName:    name(2),
		},
		{
			description: "PodClique in a PodCliqueScalingGroup one character over the limit",
			pcsName:     name(45),
			pcsgName:    name(2),
			pclqName:    name(3),
			wantErr:     true,
		},
		{
			description: "generated 45-character <prefix>-<uuid>-<n> PodCliqueSet name with one-character scaling group and clique names",
			pcsName:     "deploy-836ff669-1616-4f05-ac06-a0b1702a612a-0",
			pcsgName:    "w",
			pclqName:    "w",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			err := validatePodNameConstraints(tc.pcsName, tc.pcsgName, tc.pclqName)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			// The hostname of the pod with the highest index the budget reserves room for must be a valid DNS label.
			maxIndex := strings.Repeat("9", reservedReplicaIndexDigits)
			parts := []string{tc.pcsName, maxIndex}
			if tc.pcsgName != "" {
				parts = append(parts, tc.pcsgName, maxIndex)
			}
			hostname := strings.Join(append(parts, tc.pclqName, maxIndex), "-")
			assert.Empty(t, k8svalidation.IsDNS1123Label(hostname), "hostname %q", hostname)
		})
	}
}

func TestValidateRevisionHistoryLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit *int32
		valid bool
	}{
		{name: "nil uses default", limit: nil, valid: true},
		{name: "zero is valid", limit: new(int32(0)), valid: true},
		{name: "positive is valid", limit: new(int32(10)), valid: true},
		{name: "negative is rejected", limit: new(int32(-1)), valid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs := createTestPodCliqueSet("test")
			pcs.Spec.RevisionHistoryLimit = tc.limit
			validator := newPCSValidator(pcs, admissionv1.Create, defaultTASConfig(),
				groveconfigv1beta1.SchedulerConfiguration{}, nil, testutils.NewDefaultFakeRegistry())
			_, errs := validator.validate()
			if tc.valid {
				require.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.Equal(t, field.ErrorTypeInvalid, errs[0].Type)
			assert.Equal(t, "spec.revisionHistoryLimit", errs[0].Field)
		})
	}
}

// TestRestartPolicyWarning checks that only a restartPolicy other than Always is warned about. The
// defaulting webhook runs first and sets an empty restartPolicy to Always, so Always must not warn.
func TestRestartPolicyWarning(t *testing.T) {
	for _, tc := range []struct {
		restartPolicy corev1.RestartPolicy
		wantWarnings  []string
	}{
		{restartPolicy: corev1.RestartPolicyAlways},
		{
			restartPolicy: corev1.RestartPolicyNever,
			wantWarnings: []string{
				"spec.template.cliques[0].spec.podSpec.restartPolicy: with Never, a Pod whose containers exit can reach phase Succeeded or Failed. Grove deletes and replaces such a Pod",
			},
		},
		{
			restartPolicy: corev1.RestartPolicyOnFailure,
			wantWarnings: []string{
				"spec.template.cliques[0].spec.podSpec.restartPolicy: with OnFailure, a Pod whose containers exit can reach phase Succeeded or Failed. Grove deletes and replaces such a Pod",
			},
		},
	} {
		for _, operation := range []admissionv1.Operation{admissionv1.Create, admissionv1.Update} {
			t.Run(fmt.Sprintf("%s on %s", tc.restartPolicy, operation), func(t *testing.T) {
				pcs := createTestPodCliqueSet("test")
				pcs.Spec.Template.Cliques[0].Spec.PodSpec.RestartPolicy = tc.restartPolicy
				validator := newPCSValidator(pcs, operation, defaultTASConfig(),
					groveconfigv1beta1.SchedulerConfiguration{}, nil, testutils.NewDefaultFakeRegistry())
				warnings, errs := validator.validate()
				require.Empty(t, errs)
				assert.Equal(t, tc.wantWarnings, warnings)
			})
		}
	}
}

// ---------------------------- Helper Functions ----------------------------

// defaultTASConfig returns a default TAS configuration with TAS disabled.
// This is used for all podcliqueset validation tests since topology constraint
// validation is tested separately in topologyconstraints_v1_test.go.
func defaultTASConfig() groveconfigv1beta1.TopologyAwareSchedulingConfiguration {
	return groveconfigv1beta1.TopologyAwareSchedulingConfiguration{
		Enabled: false,
	}
}

// createTestPodCliqueSet creates a basic PodCliqueSet for testing.
func createTestPodCliqueSet(name string) *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(name, "default", uuid.NewUUID()).
		WithReplicas(1).
		WithTerminationDelay(4 * time.Hour).
		WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("test").
				WithReplicas(1).
				WithRoleName("dummy-role").
				WithMinAvailable(1).
				Build()).
		Build()
}

// createPodCliqueTemplate creates a basic PodCliqueTemplateSpec for testing.
func createPodCliqueTemplate(name string) *grovecorev1beta1.PodCliqueTemplateSpec {
	return testutils.NewPodCliqueTemplateSpecBuilder(name).
		WithReplicas(1).
		WithRoleName(fmt.Sprintf("dummy-%s-role", name)).
		WithMinAvailable(1).
		Build()
}

// createScalingGroupConfig creates a basic PodCliqueScalingGroupConfig for testing.
func createScalingGroupConfig(name string, cliqueNames []string) grovecorev1beta1.PodCliqueScalingGroupConfig {
	return grovecorev1beta1.PodCliqueScalingGroupConfig{
		Name:        name,
		CliqueNames: cliqueNames,
	}
}

func createTestClusterTopology() *grovecorev1beta1.ClusterTopologyBinding {
	return &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "topo-a"},
		Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
			Levels: []grovecorev1beta1.TopologyLevel{
				{Domain: grovecorev1beta1.TopologyDomainZone, Key: "topology.kubernetes.io/zone"},
				{Domain: grovecorev1beta1.TopologyDomainRack, Key: "topology.grove.io/rack"},
				{Domain: grovecorev1beta1.TopologyDomainHost, Key: "kubernetes.io/hostname"},
			},
		},
	}
}
