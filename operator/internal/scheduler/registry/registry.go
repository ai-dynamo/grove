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

package registry

import (
	"fmt"
	"maps"
	"slices"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/kai"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/kube"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/kueue"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/lpx"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/volcano"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ensures at compile time that registry type implements scheduler.Registry interface.
var _ scheduler.Registry = (*registry)(nil)

// registry is the concrete implementation of scheduler.Registry.
type registry struct {
	backends       map[string]scheduler.Backend
	defaultBackend scheduler.Backend
}

// New creates a scheduler.Registry by initializing backend instances for each
// profile in cfg.Profiles.
// NOTE: This function should be called once during the lifecycle of the Grove operator.
func New(cl, directClient client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder, cfg configv1beta1.SchedulerConfiguration) (scheduler.Registry, error) {
	reg := &registry{backends: make(map[string]scheduler.Backend)}
	for _, p := range cfg.Profiles {
		backend, err := newSchedulerBackend(cfg, cl, directClient, scheme, eventRecorder, p)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize %s backend: %w", p.Name, err)
		}
		// A backend's name keys the registry (kai-scheduler's can be configured), so two backends must not share one.
		if _, exists := reg.backends[backend.Name()]; exists {
			return nil, fmt.Errorf("scheduler profile %q: backend name %q is already used by another scheduler profile", p.Name, backend.Name())
		}
		reg.backends[backend.Name()] = backend
		// It is assumed that scheduler configuration will be validated as part of OperatorConfiguration
		// validation to ensure that there is at most one default scheduler backend.
		if string(p.Name) == cfg.DefaultProfileName {
			reg.defaultBackend = backend
		}
	}
	return reg, nil
}

func (r *registry) Get(name string) scheduler.Backend {
	return r.backends[name]
}

func (r *registry) GetDefault() scheduler.Backend {
	return r.defaultBackend
}

func (r *registry) GetOrDefault(name string) scheduler.Backend {
	if name == "" {
		return r.defaultBackend
	}
	return r.backends[name]
}

// All returns all registered scheduler backends keyed by name.
func (r *registry) All() map[string]scheduler.Backend {
	result := make(map[string]scheduler.Backend, len(r.backends))
	maps.Copy(result, r.backends)
	return result
}

// AllTopologyAware returns the subset of registered backends that implement TopologyAwareBackend, keyed by name.
func (r *registry) AllTopologyAware() map[string]scheduler.TopologyAwareBackend {
	result := make(map[string]scheduler.TopologyAwareBackend)
	for name, b := range r.backends {
		if tas, ok := b.(scheduler.TopologyAwareBackend); ok {
			result[name] = tas
		}
	}
	return result
}

// backendArgs carries what a backend constructor may need.
type backendArgs struct {
	client        client.Client
	scheme        *runtime.Scheme
	eventRecorder record.EventRecorder
	// config is the whole scheduler configuration, for backends that depend on another profile.
	config  configv1beta1.SchedulerConfiguration
	profile configv1beta1.SchedulerProfile
}

type backendConstructor func(args backendArgs) scheduler.Backend

// backendConstructors maps each supported scheduler profile name to its constructor. Every name in
// configv1beta1.SupportedSchedulerNames must have an entry here; a test enforces it.
var backendConstructors = map[configv1beta1.SchedulerName]backendConstructor{
	configv1beta1.SchedulerNameKube: func(a backendArgs) scheduler.Backend {
		return kube.New(a.client, a.scheme, a.eventRecorder, a.profile)
	},
	configv1beta1.SchedulerNameKai: func(a backendArgs) scheduler.Backend {
		return kai.New(a.client, a.scheme, a.eventRecorder, a.profile)
	},
	configv1beta1.SchedulerNameKueue: func(a backendArgs) scheduler.Backend {
		return kueue.New(a.client, a.scheme, a.eventRecorder, a.profile)
	},
	configv1beta1.SchedulerNameVolcano: func(a backendArgs) scheduler.Backend {
		return volcano.New(a.client, a.scheme, a.eventRecorder, a.profile)
	},
	configv1beta1.SchedulerNameLPX: newLPXBackend,
}

// newLPXBackend builds the LPX backend, with a KAI backend to fall back on when a KAI profile is configured.
func newLPXBackend(a backendArgs) scheduler.Backend {
	var kaiBackend scheduler.Backend
	kaiProfileIndex := slices.IndexFunc(a.config.Profiles, func(p configv1beta1.SchedulerProfile) bool { return p.Name == configv1beta1.SchedulerNameKai })
	if kaiProfileIndex != -1 {
		kaiBackend = kai.New(a.client, a.scheme, a.eventRecorder, a.config.Profiles[kaiProfileIndex])
	}
	return lpx.New(a.client, a.profile, kaiBackend)
}

// newSchedulerBackend creates and initializes a Backend for the given profile.
// NOTE: For any newly supported backend, add its constructor to backendConstructors.
func newSchedulerBackend(cfg configv1beta1.SchedulerConfiguration, cl, directClient client.Client, scheme *runtime.Scheme, rec record.EventRecorder, p configv1beta1.SchedulerProfile) (scheduler.Backend, error) {
	newBackend, ok := backendConstructors[p.Name]
	if !ok {
		return nil, fmt.Errorf("scheduler profile %q is not supported", p.Name)
	}
	b := newBackend(backendArgs{client: cl, scheme: scheme, eventRecorder: rec, config: cfg, profile: p})
	if err := b.Init(directClient); err != nil {
		return nil, err
	}
	return b, nil
}
