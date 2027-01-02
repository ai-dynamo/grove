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
	"testing"
	"time"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
)

func TestValidatePodCliqueControllerConfiguration(t *testing.T) {
	fldPath := field.NewPath("controllers").Child("podClique")
	tests := []struct {
		name           string
		config         configv1beta1.PodCliqueControllerConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		{
			name: "valid: concurrentSyncs set to 1",
			config: configv1beta1.PodCliqueControllerConfiguration{
				ConcurrentSyncs: intPtr(1),
			},
			expectErrors: 0,
		},
		{
			name: "valid: concurrentSyncs set to a large value",
			config: configv1beta1.PodCliqueControllerConfiguration{
				ConcurrentSyncs: intPtr(10),
			},
			expectErrors: 0,
		},
		{
			name: "invalid: concurrentSyncs is nil (defaults to 0, must be > 0)",
			config: configv1beta1.PodCliqueControllerConfiguration{
				ConcurrentSyncs: nil,
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podClique.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: concurrentSyncs set to 0",
			config: configv1beta1.PodCliqueControllerConfiguration{
				ConcurrentSyncs: intPtr(0),
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podClique.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: concurrentSyncs set to negative value",
			config: configv1beta1.PodCliqueControllerConfiguration{
				ConcurrentSyncs: intPtr(-1),
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podClique.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validatePodCliqueControllerConfiguration(test.config, fldPath)

			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func TestValidatePodGangControllerConfiguration(t *testing.T) {
	fldPath := field.NewPath("controllers").Child("podGang")
	tests := []struct {
		name           string
		config         configv1beta1.PodGangControllerConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		{
			name: "valid: concurrentSyncs set to 1",
			config: configv1beta1.PodGangControllerConfiguration{
				ConcurrentSyncs: intPtr(1),
			},
			expectErrors: 0,
		},
		{
			name: "valid: concurrentSyncs set to a large value",
			config: configv1beta1.PodGangControllerConfiguration{
				ConcurrentSyncs: intPtr(10),
			},
			expectErrors: 0,
		},
		{
			name: "invalid: concurrentSyncs is nil (defaults to 0, must be > 0)",
			config: configv1beta1.PodGangControllerConfiguration{
				ConcurrentSyncs: nil,
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podGang.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: concurrentSyncs set to 0",
			config: configv1beta1.PodGangControllerConfiguration{
				ConcurrentSyncs: intPtr(0),
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podGang.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: concurrentSyncs set to negative value",
			config: configv1beta1.PodGangControllerConfiguration{
				ConcurrentSyncs: intPtr(-1),
			},
			expectErrors:   1,
			expectedFields: []string{"controllers.podGang.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validatePodGangControllerConfiguration(test.config, fldPath)

			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func TestValidateSchedulerConfiguration(t *testing.T) {
	fldPath := field.NewPath("scheduler")
	tests := []struct {
		name           string
		scheduler      *configv1beta1.SchedulerConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		// Here we test pre-defaulting: empty profiles + empty defaultProfileName → Required for profiles, kube profile, and defaultProfileName
		{
			name: "invalid: empty profiles and empty defaultProfileName",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{},
				DefaultProfileName: "",
			},
			expectErrors:   3,
			expectedFields: []string{"scheduler.profiles", "scheduler.profiles", "scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired, field.ErrorTypeRequired, field.ErrorTypeRequired},
		},
		// empty profiles with defaultProfileName set
		{
			name: "invalid: empty profiles with defaultProfileName set",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			expectErrors:   3,
			expectedFields: []string{"scheduler.profiles", "scheduler.profiles", "scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired, field.ErrorTypeRequired, field.ErrorTypeInvalid},
		},
		// single kube
		{
			name: "valid: single kube default",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{{Name: configv1beta1.SchedulerNameKube}},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			expectErrors: 0,
		},
		// single kai without kube → invalid because default-scheduler profile is always required
		{
			name: "invalid: single kai without kube profile",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{{Name: configv1beta1.SchedulerNameKai}},
				DefaultProfileName: string(configv1beta1.SchedulerNameKai),
			},
			expectErrors:   1,
			expectedFields: []string{"scheduler.profiles"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
		// kai with kube
		{
			name: "valid: kai and kube profiles with kai default",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKai},
					{Name: configv1beta1.SchedulerNameKube},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameKai),
			},
			expectErrors: 0,
		},
		// multiple schedulers, kube default
		{
			name: "valid: multiple schedulers kube default",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKai},
					{Name: configv1beta1.SchedulerNameLPX},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			expectErrors: 0,
		},
		{
			name: "valid: lpx enabled without kai",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameLPX},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameLPX),
			},
			expectErrors: 0,
		},
		{
			name: "valid: lpx enabled with kai",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKai},
					{Name: configv1beta1.SchedulerNameLPX},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameKai),
			},
			expectErrors: 0,
		},
		// multiple schedulers, kai default
		{
			name: "valid: multiple schedulers kai default",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameKai),
			},
			expectErrors: 0,
		},
		{
			name: "valid: volcano and kube profiles with volcano default",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameVolcano},
					{Name: configv1beta1.SchedulerNameKube},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameVolcano),
			},
			expectErrors: 0,
		},
		// defaultProfileName omitted (pre-defaulting → Required)
		{
			name: "invalid: defaultProfileName omitted",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: "",
			},
			expectErrors:   1,
			expectedFields: []string{"scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
		// invalid defaultProfileName (not in supported list; not in profiles → Invalid)
		{
			name: "invalid: defaultProfileName not in profiles (e.g. invalid-scheduler)",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKai},
				},
				DefaultProfileName: "invalid-scheduler",
			},
			expectErrors:   1,
			expectedFields: []string{"scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		// defaultProfileName is kube but kube not in profiles
		{
			name: "invalid: defaultProfileName not in profiles (default-scheduler but only kai in profiles)",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{{Name: configv1beta1.SchedulerNameKai}},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			expectErrors:   2,
			expectedFields: []string{"scheduler.profiles", "scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired, field.ErrorTypeInvalid},
		},
		// empty name in profile
		{
			name: "invalid: profile with empty name",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: ""},
				},
				DefaultProfileName: "default-scheduler",
			},
			expectErrors:   3,
			expectedFields: []string{"scheduler.profiles[0].name", "scheduler.profiles", "scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired, field.ErrorTypeRequired, field.ErrorTypeInvalid},
		},
		// unsupported profile name
		{
			name: "invalid: unsupported profile name",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerName("unknown-scheduler")},
					{Name: configv1beta1.SchedulerNameKube},
				},
				DefaultProfileName: "unknown-scheduler",
			},
			expectErrors:   2,
			expectedFields: []string{"scheduler.profiles[0].name", "scheduler.defaultProfileName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeNotSupported, field.ErrorTypeInvalid},
		},
		// duplicate profile names
		{
			name: "invalid: duplicate profile names",
			scheduler: &configv1beta1.SchedulerConfiguration{
				Profiles: []configv1beta1.SchedulerProfile{
					{Name: configv1beta1.SchedulerNameKube},
					{Name: configv1beta1.SchedulerNameKube},
				},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			expectErrors:   1,
			expectedFields: []string{"scheduler.profiles[1].name"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeDuplicate},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateSchedulerConfiguration(test.scheduler, fldPath)

			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func TestValidateLeaderElectionConfiguration(t *testing.T) {
	fldPath := field.NewPath("leaderElection")
	validCfg := configv1beta1.LeaderElectionConfiguration{
		Enabled:       true,
		LeaseDuration: metav1.Duration{Duration: 15 * time.Second},
		RenewDeadline: metav1.Duration{Duration: 10 * time.Second},
		RetryPeriod:   metav1.Duration{Duration: 2 * time.Second},
		ResourceLock:  "leases",
		ResourceName:  "grove-operator-leader-election",
	}
	tests := []struct {
		name           string
		config         configv1beta1.LeaderElectionConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
		expectedValues []any
	}{
		{
			name:         "valid: disabled - skips all checks",
			config:       configv1beta1.LeaderElectionConfiguration{Enabled: false},
			expectErrors: 0,
		},
		{
			name:         "valid: all fields properly configured",
			config:       validCfg,
			expectErrors: 0,
		},
		{
			name: "invalid: leaseDuration is zero",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.LeaseDuration = metav1.Duration{}
				return c
			}(),
			expectErrors:   2,
			expectedFields: []string{"leaderElection.leaseDuration", "leaderElection.leaseDuration"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid, field.ErrorTypeInvalid},
		},
		{
			name: "invalid: renewDeadline is zero",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.RenewDeadline = metav1.Duration{}
				return c
			}(),
			expectErrors:   2,
			expectedFields: []string{"leaderElection.renewDeadline", "leaderElection.renewDeadline"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid, field.ErrorTypeInvalid},
		},
		{
			name: "invalid: retryPeriod is zero",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.RetryPeriod = metav1.Duration{}
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.retryPeriod"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: leaseDuration equal to renewDeadline",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.LeaseDuration = metav1.Duration{Duration: 10 * time.Second}
				c.RenewDeadline = metav1.Duration{Duration: 10 * time.Second}
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.leaseDuration"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
			expectedValues: []any{metav1.Duration{Duration: 10 * time.Second}},
		},
		{
			name: "invalid: leaseDuration less than renewDeadline",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.LeaseDuration = metav1.Duration{Duration: 5 * time.Second}
				c.RenewDeadline = metav1.Duration{Duration: 10 * time.Second}
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.leaseDuration"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
			expectedValues: []any{metav1.Duration{Duration: 5 * time.Second}},
		},
		{
			name: "invalid: renewDeadline less than retryPeriod times jitter factor",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.RenewDeadline = metav1.Duration{Duration: 2399 * time.Millisecond}
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.renewDeadline"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
			expectedValues: []any{metav1.Duration{Duration: 2399 * time.Millisecond}},
		},
		{
			name: "invalid: renewDeadline equal to retryPeriod times jitter factor",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.RenewDeadline = metav1.Duration{Duration: 2400 * time.Millisecond}
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.renewDeadline"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
			expectedValues: []any{metav1.Duration{Duration: 2400 * time.Millisecond}},
		},
		{
			name: "valid: renewDeadline greater than retryPeriod times jitter factor",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.RenewDeadline = metav1.Duration{Duration: 2401 * time.Millisecond}
				return c
			}(),
			expectErrors: 0,
		},
		{
			name: "invalid: empty resourceLock",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.ResourceLock = ""
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.resourceLock"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
		{
			name: "invalid: empty resourceName",
			config: func() configv1beta1.LeaderElectionConfiguration {
				c := validCfg
				c.ResourceName = ""
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"leaderElection.resourceName"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
		{
			name: "invalid: all durations zero, missing resourceLock and resourceName",
			config: configv1beta1.LeaderElectionConfiguration{
				Enabled: true,
			},
			expectErrors: 7,
			expectedFields: []string{
				"leaderElection.leaseDuration",
				"leaderElection.renewDeadline",
				"leaderElection.retryPeriod",
				"leaderElection.leaseDuration",
				"leaderElection.renewDeadline",
				"leaderElection.resourceLock",
				"leaderElection.resourceName",
			},
			expectedTypes: []field.ErrorType{
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeRequired,
				field.ErrorTypeRequired,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateLeaderElectionConfiguration(test.config, fldPath)

			if !assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs) {
				return
			}

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedValues) {
						assert.Equal(t, test.expectedValues[i], errs[i].BadValue)
					}
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func TestValidateClientConnectionConfiguration(t *testing.T) {
	fldPath := field.NewPath("clientConnection")
	tests := []struct {
		name           string
		config         configv1beta1.ClientConnectionConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		{
			name:         "valid: zero burst",
			config:       configv1beta1.ClientConnectionConfiguration{Burst: 0},
			expectErrors: 0,
		},
		{
			name:         "valid: positive burst",
			config:       configv1beta1.ClientConnectionConfiguration{Burst: 120},
			expectErrors: 0,
		},
		{
			name:         "valid: positive QPS and burst",
			config:       configv1beta1.ClientConnectionConfiguration{QPS: 100.0, Burst: 120},
			expectErrors: 0,
		},
		{
			name:           "invalid: negative burst",
			config:         configv1beta1.ClientConnectionConfiguration{Burst: -1},
			expectErrors:   1,
			expectedFields: []string{"clientConnection.burst"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateClientConnectionConfiguration(test.config, fldPath)

			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func TestValidateServerConfiguration(t *testing.T) {
	type input struct {
		server    configv1beta1.ServerConfiguration
		debugging *configv1beta1.DebuggingConfiguration
	}
	tests := []struct {
		name string
		// mutate changes a valid configuration in which every server is enabled and has its own port.
		mutate         func(in *input)
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		{
			name:   "valid: all servers enabled with unique ports",
			mutate: func(_ *input) {},
		},
		{
			name: "valid: lowest and highest port",
			mutate: func(in *input) {
				in.server.Webhooks.Port = 1
				in.server.Metrics.Port = 65535
			},
		},
		{
			name: "valid: optional servers and debugging are nil",
			mutate: func(in *input) {
				in.server.HealthProbes = nil
				in.server.Metrics = nil
				in.debugging = nil
			},
		},
		{
			name:   "valid: pprof port is nil",
			mutate: func(in *input) { in.debugging.PprofBindPort = nil },
		},
		{
			name: "valid: pprof port equals another port but profiling is disabled",
			mutate: func(in *input) {
				in.debugging.EnableProfiling = ptr.To(false)
				in.debugging.PprofBindPort = ptr.To(in.server.Webhooks.Port)
			},
		},
		{
			name: "valid: pprof port equals another port but enableProfiling is nil",
			mutate: func(in *input) {
				in.debugging.EnableProfiling = nil
				in.debugging.PprofBindPort = ptr.To(in.server.Webhooks.Port)
			},
		},
		{
			name:           "invalid: webhooks port is zero",
			mutate:         func(in *input) { in.server.Webhooks.Port = 0 },
			expectedFields: []string{"server.webhooks.port"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name:           "invalid: webhooks port is negative",
			mutate:         func(in *input) { in.server.Webhooks.Port = -1 },
			expectedFields: []string{"server.webhooks.port"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name:           "invalid: webhooks port is above the highest port",
			mutate:         func(in *input) { in.server.Webhooks.Port = 65536 },
			expectedFields: []string{"server.webhooks.port"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: every port has the same out-of-range value, reported as invalid and not as duplicate",
			mutate: func(in *input) {
				in.server.Webhooks.Port = 70000
				in.server.HealthProbes.Port = 70000
				in.server.Metrics.Port = 70000
				in.debugging.PprofBindPort = ptr.To(70000)
			},
			expectedFields: []string{"server.webhooks.port", "server.healthProbes.port", "server.metrics.port", "debugging.pprofBindPort"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid, field.ErrorTypeInvalid, field.ErrorTypeInvalid, field.ErrorTypeInvalid},
		},
		{
			name: "invalid: pprof port is out of range while profiling is disabled",
			mutate: func(in *input) {
				in.debugging.EnableProfiling = ptr.To(false)
				in.debugging.PprofBindPort = ptr.To(70000)
			},
			expectedFields: []string{"debugging.pprofBindPort"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: every port has the same value",
			mutate: func(in *input) {
				in.server.HealthProbes.Port = in.server.Webhooks.Port
				in.server.Metrics.Port = in.server.Webhooks.Port
				in.debugging.PprofBindPort = ptr.To(in.server.Webhooks.Port)
			},
			expectedFields: []string{"server.healthProbes.port", "server.metrics.port", "debugging.pprofBindPort"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeDuplicate, field.ErrorTypeDuplicate, field.ErrorTypeDuplicate},
		},
		{
			name:           "invalid: metrics port equals health probes port",
			mutate:         func(in *input) { in.server.Metrics.Port = in.server.HealthProbes.Port },
			expectedFields: []string{"server.metrics.port"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeDuplicate},
		},
		{
			name:           "invalid: serverCertDir is empty",
			mutate:         func(in *input) { in.server.Webhooks.ServerCertDir = "" },
			expectedFields: []string{"server.webhooks.serverCertDir"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
		{
			name:           "invalid: serverCertDir is blank",
			mutate:         func(in *input) { in.server.Webhooks.ServerCertDir = "  " },
			expectedFields: []string{"server.webhooks.serverCertDir"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeRequired},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := input{
				server: configv1beta1.ServerConfiguration{
					Webhooks: configv1beta1.WebhookServer{
						Server:        configv1beta1.Server{Port: 9443},
						ServerCertDir: "/etc/grove-operator/webhook-certs",
					},
					HealthProbes: &configv1beta1.Server{Port: 9444},
					Metrics:      &configv1beta1.Server{Port: 9445},
				},
				debugging: &configv1beta1.DebuggingConfiguration{
					EnableProfiling: ptr.To(true),
					PprofBindPort:   ptr.To(2753),
				},
			}
			test.mutate(&in)

			errs := validateServerConfiguration(in.server, in.debugging, field.NewPath("server"), field.NewPath("debugging"))

			require.Len(t, errs, len(test.expectedFields), "unexpected validation errors: %v", errs)
			for i, err := range errs {
				assert.Equal(t, test.expectedFields[i], err.Field)
				assert.Equal(t, test.expectedTypes[i], err.Type)
			}
		})
	}
}

func TestValidateControllerConfiguration(t *testing.T) {
	fldPath := field.NewPath("controllers")
	validCfg := configv1beta1.ControllerConfiguration{
		PodCliqueSet:          configv1beta1.PodCliqueSetControllerConfiguration{ConcurrentSyncs: intPtr(10)},
		PodClique:             configv1beta1.PodCliqueControllerConfiguration{ConcurrentSyncs: intPtr(10)},
		PodCliqueScalingGroup: configv1beta1.PodCliqueScalingGroupControllerConfiguration{ConcurrentSyncs: intPtr(5)},
		PodGang:               configv1beta1.PodGangControllerConfiguration{ConcurrentSyncs: intPtr(5)},
	}
	tests := []struct {
		name           string
		config         configv1beta1.ControllerConfiguration
		expectErrors   int
		expectedFields []string
		expectedTypes  []field.ErrorType
	}{
		{
			name:         "valid: all controllers properly configured",
			config:       validCfg,
			expectErrors: 0,
		},
		{
			name: "invalid: all concurrentSyncs nil",
			config: configv1beta1.ControllerConfiguration{
				PodCliqueSet:          configv1beta1.PodCliqueSetControllerConfiguration{},
				PodClique:             configv1beta1.PodCliqueControllerConfiguration{},
				PodCliqueScalingGroup: configv1beta1.PodCliqueScalingGroupControllerConfiguration{},
				PodGang:               configv1beta1.PodGangControllerConfiguration{},
			},
			expectErrors: 4,
			expectedFields: []string{
				"controllers.podCliqueSet.concurrentSyncs",
				"controllers.podCliqueScalingGroup.concurrentSyncs",
				"controllers.podClique.concurrentSyncs",
				"controllers.podGang.concurrentSyncs",
			},
			expectedTypes: []field.ErrorType{
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
				field.ErrorTypeInvalid,
			},
		},
		{
			name: "invalid: only podCliqueSet has invalid concurrentSyncs",
			config: func() configv1beta1.ControllerConfiguration {
				c := validCfg
				c.PodCliqueSet.ConcurrentSyncs = intPtr(0)
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"controllers.podCliqueSet.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
		{
			name: "invalid: only podGang has invalid concurrentSyncs",
			config: func() configv1beta1.ControllerConfiguration {
				c := validCfg
				c.PodGang.ConcurrentSyncs = intPtr(-1)
				return c
			}(),
			expectErrors:   1,
			expectedFields: []string{"controllers.podGang.concurrentSyncs"},
			expectedTypes:  []field.ErrorType{field.ErrorTypeInvalid},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateControllerConfiguration(test.config, fldPath)

			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)

			if test.expectErrors > 0 {
				for i, expectedField := range test.expectedFields {
					assert.Equal(t, expectedField, errs[i].Field, "error %d: expected field %s but got %s", i, expectedField, errs[i].Field)
					if i < len(test.expectedTypes) {
						assert.Equal(t, test.expectedTypes[i], errs[i].Type, "error %d: expected type %s but got %s", i, test.expectedTypes[i], errs[i].Type)
					}
				}
			}
		})
	}
}

func TestValidateAuthorizerConfiguration(t *testing.T) {
	fldPath := field.NewPath("authorizer")
	tests := []struct {
		name           string
		userNames      []string
		expectedFields []string
	}{
		{name: "valid: no exempt usernames"},
		{
			name: "valid: chart defaults",
			userNames: []string{
				"system:serviceaccount:kube-system:generic-garbage-collector",
				"system:serviceaccount:kube-system:horizontal-pod-autoscaler",
				"system:kube-controller-manager",
				"system:serviceaccount:kai-scheduler:pod-grouper",
			},
		},
		{
			name:           "invalid: missing system prefix",
			userNames:      []string{"kueue-system:kueue-controller-manager"},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[0]"},
		},
		{
			name:           "invalid: empty entry",
			userNames:      []string{""},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[0]"},
		},
		{
			name:           "invalid: service account without a name",
			userNames:      []string{"system:serviceaccount:kueue-system"},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[0]"},
		},
		{
			name:           "invalid: namespace is not a DNS label",
			userNames:      []string{"system:serviceaccount:Kueue_System:kueue-controller-manager"},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[0]"},
		},
		{
			name:           "invalid: service account name is not a DNS subdomain",
			userNames:      []string{"system:serviceaccount:kueue-system:Kueue_Controller"},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[0]"},
		},
		{
			name: "invalid: second entry is malformed",
			userNames: []string{
				"system:serviceaccount:kueue-system:kueue-controller-manager",
				"system:serviceaccount::kueue-controller-manager",
			},
			expectedFields: []string{"authorizer.exemptServiceAccountUserNames[1]"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := validateAuthorizerConfiguration(configv1beta1.AuthorizerConfig{Enabled: true, ExemptServiceAccountUserNames: test.userNames}, fldPath)
			require.Len(t, errs, len(test.expectedFields), "unexpected validation errors: %v", errs)
			for i, expectedField := range test.expectedFields {
				assert.Equal(t, expectedField, errs[i].Field)
				assert.Equal(t, field.ErrorTypeInvalid, errs[i].Type)
			}
		})
	}
}

func TestValidateOperatorConfiguration(t *testing.T) {
	validConfig := func() *configv1beta1.OperatorConfiguration {
		return &configv1beta1.OperatorConfiguration{
			LogLevel:  configv1beta1.InfoLevel,
			LogFormat: configv1beta1.LogFormatJSON,
			Scheduler: configv1beta1.SchedulerConfiguration{
				Profiles:           []configv1beta1.SchedulerProfile{{Name: configv1beta1.SchedulerNameKube}},
				DefaultProfileName: string(configv1beta1.SchedulerNameKube),
			},
			LeaderElection: configv1beta1.LeaderElectionConfiguration{
				Enabled:       true,
				LeaseDuration: metav1.Duration{Duration: 15 * time.Second},
				RenewDeadline: metav1.Duration{Duration: 10 * time.Second},
				RetryPeriod:   metav1.Duration{Duration: 2 * time.Second},
				ResourceLock:  "leases",
				ResourceName:  "grove-operator-leader-election",
			},
			ClientConnection: configv1beta1.ClientConnectionConfiguration{
				QPS:   100.0,
				Burst: 120,
			},
			Server: configv1beta1.ServerConfiguration{
				Webhooks: configv1beta1.WebhookServer{
					Server:        configv1beta1.Server{Port: 9443},
					ServerCertDir: "/etc/grove-operator/webhook-certs",
				},
			},
			Controllers: configv1beta1.ControllerConfiguration{
				PodCliqueSet:          configv1beta1.PodCliqueSetControllerConfiguration{ConcurrentSyncs: intPtr(10)},
				PodClique:             configv1beta1.PodCliqueControllerConfiguration{ConcurrentSyncs: intPtr(10)},
				PodCliqueScalingGroup: configv1beta1.PodCliqueScalingGroupControllerConfiguration{ConcurrentSyncs: intPtr(5)},
				PodGang:               configv1beta1.PodGangControllerConfiguration{ConcurrentSyncs: intPtr(5)},
			},
			TopologyAwareScheduling: configv1beta1.TopologyAwareSchedulingConfiguration{Enabled: false},
		}
	}

	tests := []struct {
		name         string
		config       *configv1beta1.OperatorConfiguration
		expectErrors int
	}{
		{
			name:         "valid: fully configured",
			config:       validConfig(),
			expectErrors: 0,
		},
		{
			name: "valid: leader election disabled",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.LeaderElection = configv1beta1.LeaderElectionConfiguration{Enabled: false}
				return c
			}(),
			expectErrors: 0,
		},
		{
			name: "valid: empty log level and format (skipped)",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.LogLevel = ""
				c.LogFormat = ""
				return c
			}(),
			expectErrors: 0,
		},
		{
			name: "invalid: unsupported log level",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.LogLevel = "verbose"
				return c
			}(),
			expectErrors: 1,
		},
		{
			name: "invalid: unsupported log format",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.LogFormat = "yaml"
				return c
			}(),
			expectErrors: 1,
		},
		{
			name: "valid: default configuration",
			config: func() *configv1beta1.OperatorConfiguration {
				c := &configv1beta1.OperatorConfiguration{}
				configv1beta1.SetObjectDefaults_OperatorConfiguration(c)
				return c
			}(),
			expectErrors: 0,
		},
		{
			name: "invalid: webhooks port out of range",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.Server.Webhooks.Port = 70000
				return c
			}(),
			expectErrors: 1,
		},
		{
			name: "invalid: errors from multiple sections",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.LogLevel = "verbose"
				c.ClientConnection.Burst = -1
				c.Controllers.PodCliqueSet.ConcurrentSyncs = intPtr(0)
				return c
			}(),
			expectErrors: 3,
		},
		{
			name: "invalid: scheduler missing kube profile and controller nil syncs",
			config: func() *configv1beta1.OperatorConfiguration {
				c := validConfig()
				c.Scheduler = configv1beta1.SchedulerConfiguration{
					Profiles:           []configv1beta1.SchedulerProfile{{Name: configv1beta1.SchedulerNameKai}},
					DefaultProfileName: string(configv1beta1.SchedulerNameKai),
				}
				c.Controllers.PodGang.ConcurrentSyncs = nil
				return c
			}(),
			expectErrors: 2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errs := ValidateOperatorConfiguration(test.config)
			assert.Len(t, errs, test.expectErrors, "expected %d validation errors but got %d: %v", test.expectErrors, len(errs), errs)
		})
	}
}
