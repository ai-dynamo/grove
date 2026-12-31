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

package components

import (
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	"github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/computedomain"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/controllerrevision"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/hpa"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podclique"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podcliquescalinggroup"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podcliquesetreplica"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podgang"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podgangmap"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podgangmigrator"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/role"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/rolebinding"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/satokensecret"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/service"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/serviceaccount"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"

	"k8s.io/client-go/tools/record"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// CreateOperatorRegistry initializes the operator registry for the PodCliqueSet reconciler
func CreateOperatorRegistry(mgr manager.Manager,
	eventRecorder record.EventRecorder,
	topologyAwareSchedulingConfig configv1beta1.TopologyAwareSchedulingConfiguration,
	networkConfig configv1beta1.NetworkAcceleration,
	schedRegistry scheduler.Registry,
	scalingProgressExpectations *pcsexpectations.ScalingProgress,
	currentlyUpdatingExpectations *pcsexpectations.CurrentlyUpdating,
	generationHashExpectations *pcsexpectations.GenerationHashes,
	controllerRevisionExpectations *pcsexpectations.ControllerRevisions) component.OperatorRegistry[v1beta1.PodCliqueSet, pcssync.State, pcssync.Result] {
	cl := mgr.GetClient()
	reg := component.NewOperatorRegistry[v1beta1.PodCliqueSet, pcssync.State, pcssync.Result]()
	reg.Register(component.KindControllerRevision, controllerrevision.New(cl, mgr.GetAPIReader(), controllerRevisionExpectations))
	reg.Register(component.KindPodClique, podclique.New(cl, mgr.GetScheme(), eventRecorder), component.AsReplicaScoped())
	reg.Register(component.KindHeadlessService, service.New(cl, mgr.GetScheme()), component.AsReplicaScoped())
	reg.Register(component.KindRole, role.New(cl, mgr.GetScheme()))
	reg.Register(component.KindRoleBinding, rolebinding.New(cl, mgr.GetScheme()))
	reg.Register(component.KindServiceAccount, serviceaccount.New(cl, mgr.GetScheme()))
	reg.Register(component.KindServiceAccountTokenSecret, satokensecret.New(cl, mgr.GetScheme()))
	reg.Register(component.KindResourceClaim, resourceclaim.New(cl, mgr.GetScheme()), component.AsReplicaScoped())
	reg.Register(component.KindPodCliqueScalingGroup, podcliquescalinggroup.New(cl, mgr.GetScheme(), eventRecorder), component.AsReplicaScoped())
	reg.Register(component.KindHorizontalPodAutoscaler, hpa.New(cl, mgr.GetScheme()), component.AsReplicaScoped())
	reg.Register(component.KindPodGang, podgang.New(cl, mgr.GetScheme(), eventRecorder, topologyAwareSchedulingConfig, schedRegistry), component.AsReplicaScoped())
	reg.Register(component.KindPodGangMap, podgangmap.New(cl, mgr.GetScheme(), eventRecorder, clock.RealClock{}), component.AsReplicaScoped())
	reg.Register(component.KindPodGangMigrator, podgangmigrator.New(cl, mgr.GetScheme(), schedRegistry))
	reg.Register(component.KindPodCliqueSetReplica, podcliquesetreplica.New(cl, eventRecorder, scalingProgressExpectations, currentlyUpdatingExpectations, generationHashExpectations, clock.RealClock{}))
	if computedomain.ShouldRegister(mgr.GetRESTMapper(), networkConfig.AutoMNNVLEnabled, ctrl.Log.WithName("computedomain")) {
		reg.Register(component.KindComputeDomain, computedomain.New(cl, mgr.GetScheme(), eventRecorder, !networkConfig.AutoMNNVLEnabled), component.AsReplicaScoped())
	}

	return reg
}
