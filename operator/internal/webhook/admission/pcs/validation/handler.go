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
	"fmt"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	"github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"

	"github.com/go-logr/logr"
	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	// ErrValidateCreatePodCliqueSet is the error code returned where the request to create a PodCliqueSet is invalid.
	ErrValidateCreatePodCliqueSet v1beta1.ErrorCode = "ERR_VALIDATE_CREATE_PODCLIQUESET"
	// ErrValidateUpdatePodCliqueSet is the error code returned where the request to update a PodCliqueSet is invalid.
	ErrValidateUpdatePodCliqueSet v1beta1.ErrorCode = "ERR_VALIDATE_UPDATE_PODCLIQUESET"
)

// Handler is a handler for validating PodCliqueSet resources.
type Handler struct {
	logger          logr.Logger
	client          client.Client
	tasConfig       configv1beta1.TopologyAwareSchedulingConfiguration
	networkConfig   configv1beta1.NetworkAcceleration
	schedulerConfig configv1beta1.SchedulerConfiguration
	schedRegistry   scheduler.Registry
}

// NewHandler creates a new handler for PodCliqueSet Webhook.
// It reads TopologyAwareScheduling, Network, and Scheduler from the operator configuration.
// operatorCfg must not be nil.
func NewHandler(mgr manager.Manager, operatorCfg *configv1beta1.OperatorConfiguration, schedRegistry scheduler.Registry) *Handler {
	return &Handler{
		logger:          mgr.GetLogger().WithName("webhook").WithName(Name),
		client:          mgr.GetClient(),
		tasConfig:       operatorCfg.TopologyAwareScheduling,
		networkConfig:   operatorCfg.Network,
		schedulerConfig: operatorCfg.Scheduler,
		schedRegistry:   schedRegistry,
	}
}

// ValidateCreate validates a PodCliqueSet create request.
func (h *Handler) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	h.logValidatorFunctionInvocation(ctx)
	pcs, err := castToPodCliqueSet(obj)
	if err != nil {
		return nil, errors.WrapError(err, ErrValidateCreatePodCliqueSet, string(admissionv1.Create), "failed to cast object to PodCliqueSet")
	}

	v := newPCSValidator(pcs, admissionv1.Create, h.tasConfig, h.schedulerConfig, h.client, h.schedRegistry)
	var allErrs field.ErrorList
	topologyWarnings, topologyErrs := v.validateTopologyConstraintsOnCreate(ctx)
	allErrs = append(allErrs, topologyErrs...)
	warnings, errs := v.validate()
	warnings = append(warnings, topologyWarnings...)
	allErrs = append(allErrs, errs...)

	// Validate MNNVL annotations on PCS metadata and spec (clique templates)
	allErrs = append(allErrs, validateMNNVLOnCreate(pcs, h.networkConfig.AutoMNNVLEnabled)...)

	// Scheduler-backend-specific validation
	backendWarnings, err := h.validatePodCliqueSetWithBackend(ctx, pcs)
	warnings = append(warnings, backendWarnings...)
	if err != nil {
		allErrs = append(allErrs, field.Invalid(field.NewPath("spec"), field.OmitValueType{}, err.Error()))
	}

	return warnings, allErrs.ToAggregate()
}

// ValidateUpdate validates a PodCliqueSet update request.
func (h *Handler) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	h.logValidatorFunctionInvocation(ctx)
	newPCS, err := castToPodCliqueSet(newObj)
	if err != nil {
		return nil, errors.WrapError(err, ErrValidateUpdatePodCliqueSet, string(admissionv1.Update), "failed to cast new object to PodCliqueSet")
	}
	oldPCS, err := castToPodCliqueSet(oldObj)
	if err != nil {
		return nil, errors.WrapError(err, ErrValidateUpdatePodCliqueSet, string(admissionv1.Update), "failed to cast old object to PodCliqueSet")
	}

	v := newPCSValidator(newPCS, admissionv1.Update, h.tasConfig, h.schedulerConfig, h.client, h.schedRegistry)
	warnings, errs := v.validate()

	// Validate MNNVL annotation immutability on PCS metadata and spec (clique templates)
	errs = append(errs, validateMNNVLOnUpdate(oldPCS, newPCS)...)

	// Scheduler-backend-specific validation
	backendWarnings, err := h.validatePodCliqueSetWithBackend(ctx, newPCS, scheduler.WithOldPodCliqueSet(oldPCS))
	warnings = append(warnings, backendWarnings...)
	if err != nil {
		errs = append(errs, field.Invalid(field.NewPath("spec"), field.OmitValueType{}, err.Error()))
	}

	// TODO(omerap12): consolidate all warning and error functions under validate()
	warnings = append(warnings, v.templateReplicasChangeWarnings(oldPCS)...)

	if len(errs) > 0 {
		return warnings, errs.ToAggregate()
	}
	return warnings, v.validateUpdate(oldPCS)
}

// ValidateDelete validates a PodCliqueSet delete request.
func (h *Handler) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

// validatePodCliqueSetWithBackend resolves the scheduler backend for the PCS and runs backend-specific validation,
// returning the backend's admission warnings if it implements scheduler.PodCliqueSetWarner.
// All cliques share the same (resolved) schedulerName after validateSchedulerNames, so we use the first clique.
func (h *Handler) validatePodCliqueSetWithBackend(ctx context.Context, pcs *v1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) (admission.Warnings, error) {
	schedulerName := ""
	if len(pcs.Spec.Template.Cliques) > 0 && pcs.Spec.Template.Cliques[0] != nil {
		schedulerName = pcs.Spec.Template.Cliques[0].Spec.PodSpec.SchedulerName
	}

	backend := h.schedRegistry.GetOrDefault(schedulerName)
	if backend == nil {
		if schedulerName == "" {
			return nil, fmt.Errorf("default scheduler backend is not configured")
		}
		return nil, fmt.Errorf("schedulerName %q is not enabled in OperatorConfiguration", schedulerName)
	}
	var warnings admission.Warnings
	if warner, ok := backend.(scheduler.PodCliqueSetWarner); ok {
		warnings = warner.WarnPodCliqueSet(ctx, pcs, opts...)
	}
	return warnings, backend.ValidatePodCliqueSet(ctx, pcs, opts...)
}

// castToPodCliqueSet attempts to cast a runtime.Object to a PodCliqueSet.
func castToPodCliqueSet(obj runtime.Object) (*v1beta1.PodCliqueSet, error) {
	pcs, ok := obj.(*v1beta1.PodCliqueSet)
	if !ok {
		return nil, fmt.Errorf("expected an PodCliqueSet object but got %T", obj)
	}
	return pcs, nil
}

// logValidatorFunctionInvocation logs details about the validation request including user and operation information.
func (h *Handler) logValidatorFunctionInvocation(ctx context.Context) {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		h.logger.Error(err, "failed to get request from context")
		return
	}
	h.logger.Info("PodCliqueSet validation webhook invoked", "name", req.Name, "namespace", req.Namespace, "operation", req.Operation, "user", req.UserInfo.Username)
}
