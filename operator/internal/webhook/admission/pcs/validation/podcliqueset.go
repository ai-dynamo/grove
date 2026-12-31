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
	"fmt"
	"slices"
	"strings"

	groveconfigv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/clustertopology"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	"github.com/samber/lo"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/util/sets"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// reservedReplicaIndexDigits is how many decimal digits the pod hostname budget reserves for each replica index
	// (PodCliqueSet, PodCliqueScalingGroup and pod index), i.e. room for up to 1000 replicas of each. Replica counts
	// are not bounded at admission (scale subresources and external autoscalers change them), so a fixed reservation
	// keeps the check independent of them.
	reservedReplicaIndexDigits = 3
)

var allowedStartupTypes = sets.New(grovecorev1beta1.CliqueStartupTypeInOrder, grovecorev1beta1.CliqueStartupTypeAnyOrder, grovecorev1beta1.CliqueStartupTypeExplicit)

// pcsValidator validates PodCliqueSet resources for create and update operations.
type pcsValidator struct {
	operation       admissionv1.Operation
	pcs             *grovecorev1beta1.PodCliqueSet
	tasEnabled      bool
	schedulerConfig groveconfigv1beta1.SchedulerConfiguration
	client          client.Client
	schedRegistry   scheduler.Registry
}

// newPCSValidator creates a new PodCliqueSet validator for the given operation.
// schedulerConfig is the full scheduler configuration; the validator uses it for
// scheduler-name matching and may use per-scheduler config for future validations.
func newPCSValidator(pcs *grovecorev1beta1.PodCliqueSet, operation admissionv1.Operation, tasConfig groveconfigv1beta1.TopologyAwareSchedulingConfiguration, schedulerConfig groveconfigv1beta1.SchedulerConfiguration, cl client.Client, schedRegistry scheduler.Registry) *pcsValidator {
	return &pcsValidator{
		operation:       operation,
		pcs:             pcs,
		tasEnabled:      tasConfig.Enabled,
		schedulerConfig: schedulerConfig,
		client:          cl,
		schedRegistry:   schedRegistry,
	}
}

// ---------------------------- validate create of PodCliqueSet -----------------------------------------------

// validate validates the PodCliqueSet object.
func (v *pcsValidator) validate() ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	allErrs = append(allErrs, apivalidation.ValidateObjectMeta(&v.pcs.ObjectMeta, true,
		v.hostnamePartName(), field.NewPath("metadata"))...)
	fldPath := field.NewPath("spec")
	warnings, errs := v.validatePodCliqueSetSpec(fldPath)
	if len(errs) != 0 {
		allErrs = append(allErrs, errs...)
	}

	return warnings, allErrs
}

// hostnamePartName returns the check for the PodCliqueSet, PodClique and
// PodCliqueScalingGroup names, which become part of Pod hostnames. A new object
// needs DNS labels (no dots). An update keeps the DNS subdomain check: these
// names are immutable, so an object created with a dot can still be updated
// and its finalizer removed.
func (v *pcsValidator) hostnamePartName() apivalidation.ValidateNameFunc {
	if v.operation == admissionv1.Create {
		return apivalidation.NameIsDNSLabel
	}
	return apivalidation.NameIsDNSSubdomain
}

// validatePodCliqueSetSpec validates the specification of a PodCliqueSet object.
func (v *pcsValidator) validatePodCliqueSetSpec(fldPath *field.Path) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	allErrs = append(allErrs, apivalidation.ValidateNonnegativeField(int64(v.pcs.Spec.Replicas), fldPath.Child("replicas"))...)
	if v.pcs.Spec.RevisionHistoryLimit != nil {
		allErrs = append(allErrs, apivalidation.ValidateNonnegativeField(int64(*v.pcs.Spec.RevisionHistoryLimit), fldPath.Child("revisionHistoryLimit"))...)
	}
	warnings, errs := v.validatePodCliqueSetTemplateSpec(fldPath.Child("template"))
	if len(errs) != 0 {
		allErrs = append(allErrs, errs...)
	}

	return warnings, allErrs
}

// validatePodCliqueSetTemplateSpec validates the template specification including startup type, cliques, scheduling policy, and scaling groups.
func (v *pcsValidator) validatePodCliqueSetTemplateSpec(fldPath *field.Path) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	// Kubernetes validates PriorityClass names as DNS subdomains.
	if name := v.pcs.Spec.Template.PriorityClassName; name != "" {
		if msgs := k8svalidation.IsDNS1123Subdomain(name); len(msgs) > 0 {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("priorityClassName"), name, strings.Join(msgs, ", ")))
		}
	}

	allErrs = append(allErrs, validateEnumType(v.pcs.Spec.Template.StartupType, allowedStartupTypes, fldPath.Child("cliqueStartupType"))...)
	allErrs = append(allErrs, v.validateResourceClaimTemplates(fldPath.Child("resourceClaimTemplates"))...)
	allErrs = append(allErrs, v.validatePCSResourceSharing(v.pcs.Spec.Template.ResourceSharing, fldPath.Child("resourceSharing"))...)
	warnings, errs := v.validatePodCliqueTemplates(fldPath.Child("cliques"))
	if len(errs) != 0 {
		allErrs = append(allErrs, errs...)
	}
	allErrs = append(allErrs, v.validatePodCliqueScalingGroupConfigs(fldPath.Child("podCliqueScalingGroups"))...)
	allErrs = append(allErrs, v.validateTerminationDelay(fldPath.Child("terminationDelay"))...)

	return warnings, allErrs
}

// validateResourceClaimTemplates validates PCS-level ResourceClaimTemplateConfig entries.
func (v *pcsValidator) validateResourceClaimTemplates(fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	names := make([]string, 0, len(v.pcs.Spec.Template.ResourceClaimTemplates))
	for i, rct := range v.pcs.Spec.Template.ResourceClaimTemplates {
		rctPath := fldPath.Index(i)
		if rct.Name == "" {
			allErrs = append(allErrs, field.Required(rctPath.Child("name"), "template name is required"))
		}
		if len(rct.TemplateSpec.Spec.Devices.Requests) == 0 {
			allErrs = append(allErrs, field.Required(rctPath.Child("templateSpec", "spec", "devices", "requests"), "at least one device request is required"))
		}
		names = append(names, rct.Name)
	}
	allErrs = append(allErrs, sliceMustHaveUniqueElements(names, fldPath.Child("name"))...)
	return allErrs
}

// validatePCSResourceSharing validates PCS-level ResourceSharing entries and their filters.
func (v *pcsValidator) validatePCSResourceSharing(refs []grovecorev1beta1.PCSResourceSharingSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	bases := make([]grovecorev1beta1.ResourceSharingSpec, len(refs))
	for i := range refs {
		bases[i] = refs[i].ResourceSharingSpec
	}
	allErrs = append(allErrs, v.validateResourceSharingSpecs(bases, fldPath)...)

	cliqueNames := sets.New[string]()
	for _, c := range v.pcs.Spec.Template.Cliques {
		cliqueNames.Insert(c.Name)
	}
	groupNames := sets.New[string]()
	for _, g := range v.pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		groupNames.Insert(g.Name)
	}
	for i, ref := range refs {
		if ref.Filter == nil {
			continue
		}
		filterPath := fldPath.Index(i).Child("filter")
		if len(ref.Filter.ChildCliqueNames) == 0 && len(ref.Filter.ChildScalingGroupNames) == 0 {
			allErrs = append(allErrs, field.Required(filterPath, "filter must specify at least one childCliqueNames or childScalingGroupNames entry"))
		}
		for j, cn := range ref.Filter.ChildCliqueNames {
			if !cliqueNames.Has(cn) {
				allErrs = append(allErrs, field.NotFound(filterPath.Child("childCliqueNames").Index(j), cn))
			}
		}
		for j, gn := range ref.Filter.ChildScalingGroupNames {
			if !groupNames.Has(gn) {
				allErrs = append(allErrs, field.NotFound(filterPath.Child("childScalingGroupNames").Index(j), gn))
			}
		}
	}
	return allErrs
}

// validatePCSGResourceSharing validates PCSG-level ResourceSharing entries and their filters.
func (v *pcsValidator) validatePCSGResourceSharing(cfg grovecorev1beta1.PodCliqueScalingGroupConfig, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	cliqueNameSet := sets.New(cfg.CliqueNames...)
	bases := make([]grovecorev1beta1.ResourceSharingSpec, len(cfg.ResourceSharing))
	for i := range cfg.ResourceSharing {
		bases[i] = cfg.ResourceSharing[i].ResourceSharingSpec
	}
	allErrs = append(allErrs, v.validateResourceSharingSpecs(bases, fldPath)...)
	for i, ref := range cfg.ResourceSharing {
		if ref.Filter == nil {
			continue
		}
		filterPath := fldPath.Index(i).Child("filter")
		if len(ref.Filter.ChildCliqueNames) == 0 {
			allErrs = append(allErrs, field.Required(filterPath, "filter must specify at least one childCliqueNames entry"))
		}
		for j, cn := range ref.Filter.ChildCliqueNames {
			if !cliqueNameSet.Has(cn) {
				allErrs = append(allErrs, field.NotFound(filterPath.Child("childCliqueNames").Index(j), cn))
			}
		}
	}
	return allErrs
}

// validateResourceSharingSpecs validates the common fields (Name, Namespace, Scope) across all levels.
func (v *pcsValidator) validateResourceSharingSpecs(refs []grovecorev1beta1.ResourceSharingSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	templateNames := sets.New[string]()
	for _, rct := range v.pcs.Spec.Template.ResourceClaimTemplates {
		templateNames.Insert(rct.Name)
	}
	validScopes := sets.New(
		grovecorev1beta1.ResourceSharingScopeAllReplicas,
		grovecorev1beta1.ResourceSharingScopePerReplica,
	)
	seenNames := sets.New[string]()
	for i, ref := range refs {
		refPath := fldPath.Index(i)
		if ref.Name == "" {
			allErrs = append(allErrs, field.Required(refPath.Child("name"), "reference name is required"))
		}
		if ref.Name != "" && seenNames.Has(ref.Name) {
			allErrs = append(allErrs, field.Duplicate(refPath.Child("name"), ref.Name))
		}
		seenNames.Insert(ref.Name)
		if ref.Namespace != "" && ref.Name != "" && templateNames.Has(ref.Name) {
			allErrs = append(allErrs, field.Invalid(refPath.Child("namespace"), ref.Namespace, "namespace must be empty when name matches an internal resourceClaimTemplate"))
		}
		if !validScopes.Has(ref.Scope) {
			allErrs = append(allErrs, field.NotSupported(refPath.Child("scope"), ref.Scope, validScopes.UnsortedList()))
		}
	}
	return allErrs
}

// validatePodCliqueTemplates validates all PodClique templates ensuring unique names, roles, scheduler names, and proper dependencies.
func (v *pcsValidator) validatePodCliqueTemplates(fldPath *field.Path) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	var warnings []string
	cliqueTemplateSpecs := v.pcs.Spec.Template.Cliques
	if len(cliqueTemplateSpecs) == 0 {
		// Nothing to validate if cliqueTemplateSpecs is empty
		allErrs = append(allErrs, field.Required(fldPath, "at least one PodClique must be defined"))
		return warnings, allErrs
	}

	// Get all clique names that belong to scaling groups.
	_, scalingGroupCliqueNames := componentutils.GetExpectedPCLQNamesGroupByOwner(v.pcs)

	cliqueNames := make([]string, 0, len(cliqueTemplateSpecs))
	cliqueRoles := make([]string, 0, len(cliqueTemplateSpecs))
	schedulerNames := make([]string, 0, len(cliqueTemplateSpecs))
	for i, cliqueTemplateSpec := range cliqueTemplateSpecs {
		warns, errs := v.validatePodCliqueTemplateSpec(cliqueTemplateSpec, fldPath.Index(i), scalingGroupCliqueNames)
		if len(errs) != 0 {
			allErrs = append(allErrs, errs...)
		}
		if len(warns) != 0 {
			warnings = append(warnings, warns...)
		}
		cliqueNames = append(cliqueNames, cliqueTemplateSpec.Name)
		cliqueRoles = append(cliqueRoles, cliqueTemplateSpec.Spec.RoleName)
		schedulerNames = append(schedulerNames, cliqueTemplateSpec.Spec.PodSpec.SchedulerName)
	}

	allErrs = append(allErrs, sliceMustHaveUniqueElements(cliqueNames, fldPath.Child("name"))...)
	allErrs = append(allErrs, sliceMustHaveUniqueElements(cliqueRoles, fldPath.Child("roleName"))...)

	schedulerErrs := v.validateSchedulerNames(schedulerNames, fldPath)
	allErrs = append(allErrs, schedulerErrs...)

	if v.startupOrdering().ReadsStartsAfter() {
		allErrs = append(allErrs, validateCliqueDependencies(cliqueTemplateSpecs, fldPath)...)
	}

	return warnings, allErrs
}

// validateSchedulerNames ensures all pod scheduler names resolve to the same scheduler and that scheduler is enabled.
// Empty schedulerName is resolved to the default backend name from the injected registry.
func (v *pcsValidator) validateSchedulerNames(schedulerNames []string, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	specPath := fldPath.Child("spec").Child("podSpec").Child("schedulerName")

	defaultSchedulerName := v.schedRegistry.GetDefault().Name()

	// Check-1: Check if the scheduler names are unique
	// Resolve empty to default backend name; then require all resolved names to be the same.
	uniqueSchedulerNames := lo.Uniq(lo.Map(schedulerNames, func(item string, _ int) string {
		if item == "" {
			return defaultSchedulerName
		}
		return item
	}))
	if len(uniqueSchedulerNames) > 1 {
		allErrs = append(allErrs, field.Invalid(specPath, strings.Join(uniqueSchedulerNames, ", "), "the schedulerName for all pods have to be the same"))
	}

	if len(uniqueSchedulerNames) == 0 {
		// An empty uniqueSchedulerNames implies an empty pcs.Spec.Template.Cliques
		return allErrs
	}

	// Check-2: Validate that the resolved scheduler is enabled.
	pcsSchedulerName := uniqueSchedulerNames[0]
	// default-scheduler is always valid; any other name must appear in the registry of enabled OperatorConfiguration backends.
	if v.schedRegistry.Get(pcsSchedulerName) == nil {
		allErrs = append(allErrs, field.Invalid(
			specPath,
			pcsSchedulerName,
			"schedulerName must be an enabled scheduler backend; this scheduler is not enabled in OperatorConfiguration",
		))
	}
	return allErrs
}

// validatePodCliqueNameConstraints validates that PodClique names are DNS labels and meet pod naming constraints.
func (v *pcsValidator) validatePodCliqueNameConstraints(fldPath *field.Path, cliqueTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec, scalingGroupCliqueNames sets.Set[string]) field.ErrorList {
	allErrs := field.ErrorList{}
	if msgs := v.hostnamePartName()(cliqueTemplateSpec.Name, false); len(msgs) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("name"), cliqueTemplateSpec.Name,
			"invalid PodCliqueTemplateSpec name: "+strings.Join(msgs, ", ")))
	}

	// Only validate pod name constraints for PodCliques that are NOT part of any scaling group
	// any pod clique that is part of scaling groups will be checked as part of scaling group pod name constraints.
	if !scalingGroupCliqueNames.Has(cliqueTemplateSpec.Name) {
		allErrs = append(allErrs, validateStandalonePodClique(fldPath, v, cliqueTemplateSpec)...)
	}
	return allErrs
}

// validateStandalonePodClique validates pod naming constraints for PodCliques that are not part of any scaling group.
func validateStandalonePodClique(fldPath *field.Path, v *pcsValidator, cliqueTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec) field.ErrorList {
	allErrs := field.ErrorList{}
	if err := validatePodNameConstraints(v.pcs.Name, "", cliqueTemplateSpec.Name); err != nil {
		// add error to each of filed paths that compose the podName in case of a PodCliqueTemplateSpec
		allErrs = append(allErrs, field.Invalid(fldPath.Child("name"), cliqueTemplateSpec.Name, err.Error()))
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadata").Child("name"), v.pcs.Name, err.Error()))
	}
	return allErrs
}

// validatePodCliqueScalingGroupConfigs validates scaling group configurations including name uniqueness, clique references, and replica settings.
func (v *pcsValidator) validatePodCliqueScalingGroupConfigs(fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	allPodCliqueSetCliqueNames := lo.Map(v.pcs.Spec.Template.Cliques, func(cliqueTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec, _ int) string {
		return cliqueTemplateSpec.Name
	})
	pclqScalingGroupNames := make([]string, 0, len(v.pcs.Spec.Template.PodCliqueScalingGroupConfigs))
	var cliqueNamesAcrossAllScalingGroups []string

	for i, scalingGroupConfig := range v.pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if msgs := v.hostnamePartName()(scalingGroupConfig.Name, false); len(msgs) > 0 {
			allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("name"), scalingGroupConfig.Name,
				"invalid PodCliqueScalingGroupConfig name: "+strings.Join(msgs, ", ")))
		}
		pclqScalingGroupNames = append(pclqScalingGroupNames, scalingGroupConfig.Name)
		cliqueNamesAcrossAllScalingGroups = append(cliqueNamesAcrossAllScalingGroups, scalingGroupConfig.CliqueNames...)
		// validate that scaling groups only contains clique names that are defined in the PodCliqueSet.
		allErrs = append(allErrs, v.validateScalingGroupPodCliqueNames(scalingGroupConfig.Name, allPodCliqueSetCliqueNames,
			scalingGroupConfig.CliqueNames, fldPath.Index(i).Child("cliqueNames"), fldPath.Index(i).Child("name"))...)

		// validate Replicas field
		if scalingGroupConfig.Replicas != nil {
			if *scalingGroupConfig.Replicas <= 0 {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("replicas"), *scalingGroupConfig.Replicas, "must be greater than 0"))
			}
		}

		// validate MinAvailable field
		if scalingGroupConfig.MinAvailable != nil {
			if *scalingGroupConfig.MinAvailable <= 0 {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("minAvailable"), *scalingGroupConfig.MinAvailable, "must be greater than 0"))
			}
		}

		// validate MinAvailable <= Replicas
		if scalingGroupConfig.Replicas != nil && scalingGroupConfig.MinAvailable != nil {
			if *scalingGroupConfig.MinAvailable > *scalingGroupConfig.Replicas {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("minAvailable"), *scalingGroupConfig.MinAvailable, "minAvailable must not be greater than replicas"))
			}
		}

		// validate ScaleConfig.MinReplicas >= MinAvailable
		if scalingGroupConfig.ScaleConfig != nil && scalingGroupConfig.MinAvailable != nil {
			if scalingGroupConfig.ScaleConfig.MinReplicas != nil && *scalingGroupConfig.ScaleConfig.MinReplicas < *scalingGroupConfig.MinAvailable {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("scaleConfig", "minReplicas"), *scalingGroupConfig.ScaleConfig.MinReplicas, "scaleConfig.minReplicas must be greater than or equal to minAvailable"))
			}
		}

		// validate ScaleConfig.MaxReplicas >= ScaleConfig.MinReplicas
		if scalingGroupConfig.ScaleConfig != nil && scalingGroupConfig.ScaleConfig.MinReplicas != nil {
			if scalingGroupConfig.ScaleConfig.MaxReplicas < *scalingGroupConfig.ScaleConfig.MinReplicas {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("scaleConfig", "maxReplicas"), scalingGroupConfig.ScaleConfig.MaxReplicas, "scaleConfig.maxReplicas must be greater than or equal to scaleConfig.minReplicas"))
			}
		}

		// validate ScaleConfig.MaxReplicas >= Replicas
		if scalingGroupConfig.ScaleConfig != nil && scalingGroupConfig.Replicas != nil {
			if scalingGroupConfig.ScaleConfig.MaxReplicas < *scalingGroupConfig.Replicas {
				allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("scaleConfig", "maxReplicas"), scalingGroupConfig.ScaleConfig.MaxReplicas, "scaleConfig.maxReplicas must be greater than or equal to replicas"))
			}
		}

		// validate RollingUpdate against the active update strategy.
		allErrs = append(allErrs, v.validateRollingUpdateConfiguration(scalingGroupConfig.RollingUpdate, ptr.Deref(scalingGroupConfig.MinAvailable, 1), fldPath.Index(i).Child("rollingUpdate"))...)

		// validate PCSG-level ResourceSharing
		allErrs = append(allErrs, v.validatePCSGResourceSharing(scalingGroupConfig, fldPath.Index(i).Child("resourceSharing"))...)
	}

	// validate that the scaling group names are unique
	allErrs = append(allErrs, sliceMustHaveUniqueElements(pclqScalingGroupNames, fldPath.Child("name"))...)
	// validate that there should not be any overlapping clique names across scaling groups.
	allErrs = append(allErrs, sliceMustHaveUniqueElements(cliqueNamesAcrossAllScalingGroups, fldPath.Child("cliqueNames"))...)

	// validate that for all pod cliques that are part of defined scaling groups, separate AutoScalingConfig is not defined for them.
	scalingGroupCliqueNames := lo.Uniq(cliqueNamesAcrossAllScalingGroups)
	for _, cliqueTemplateSpec := range v.pcs.Spec.Template.Cliques {
		if slices.Contains(scalingGroupCliqueNames, cliqueTemplateSpec.Name) && cliqueTemplateSpec.Spec.ScaleConfig != nil {
			allErrs = append(allErrs, field.Invalid(fldPath, cliqueTemplateSpec.Name, "AutoScalingConfig is not allowed to be defined for PodClique that is part of scaling group"))
		}
	}

	// On update, validatePodCliqueSetTemplateSpecUpdate checks this against the old PodCliqueSet instead.
	if v.operation == admissionv1.Create {
		allErrs = append(allErrs, validateHPANameCollisions(v.pcs, nil, fldPath)...)
	}

	return allErrs
}

// validateHPANameCollisions rejects a PodCliqueScalingGroup that sets scaleConfig and has the same name as a PodClique
// that also sets scaleConfig. The operator names the HorizontalPodAutoscaler of both <pcs>-<replica>-<name>, so the two
// would overwrite each other's scale target on every sync, and only the one written last would be autoscaled.
// If oldPCS is set, a collision that oldPCS already had is not reported, so that a PodCliqueSet admitted before this
// check can still be updated, for example to remove one of the two scaleConfigs.
func validateHPANameCollisions(pcs, oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	collisions := hpaNameCollisions(pcs)
	if collisions.Len() == 0 {
		return allErrs
	}
	alreadyColliding := sets.New[string]()
	if oldPCS != nil {
		alreadyColliding = hpaNameCollisions(oldPCS)
	}
	for i, scalingGroupConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if !collisions.Has(scalingGroupConfig.Name) || alreadyColliding.Has(scalingGroupConfig.Name) {
			continue
		}
		allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("name"), scalingGroupConfig.Name,
			fmt.Sprintf("a PodClique with the same name also sets scaleConfig, and both would use the HorizontalPodAutoscaler %s-<replica>-%s; rename one of them or remove one of the scaleConfigs",
				pcs.Name, scalingGroupConfig.Name)))
	}
	return allErrs
}

// hpaNameCollisions returns the names that both an autoscaled PodClique and an autoscaled PodCliqueScalingGroup of pcs use.
func hpaNameCollisions(pcs *grovecorev1beta1.PodCliqueSet) sets.Set[string] {
	autoscaledCliqueNames := sets.New[string]()
	for _, cliqueTemplateSpec := range pcs.Spec.Template.Cliques {
		if cliqueTemplateSpec != nil && cliqueTemplateSpec.Spec.ScaleConfig != nil {
			autoscaledCliqueNames.Insert(cliqueTemplateSpec.Name)
		}
	}
	collisions := sets.New[string]()
	for _, scalingGroupConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if scalingGroupConfig.ScaleConfig != nil && autoscaledCliqueNames.Has(scalingGroupConfig.Name) {
			collisions.Insert(scalingGroupConfig.Name)
		}
	}
	return collisions
}

// validateTerminationDelay validates that terminationDelay is set and greater than zero.
func (v *pcsValidator) validateTerminationDelay(fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	// This should ideally not happen, the defaulting webhook will always set the default value for terminationDelay.
	if v.pcs.Spec.Template.TerminationDelay == nil {
		return append(allErrs, field.Required(fldPath, "terminationDelay is required"))
	}
	if v.pcs.Spec.Template.TerminationDelay.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, v.pcs.Spec.Template.TerminationDelay, "terminationDelay must be greater than 0"))
	}

	return allErrs
}

func (v *pcsValidator) validateTopologyConstraintsOnCreate(ctx context.Context) ([]string, field.ErrorList) {
	if !v.tasEnabled {
		return nil, newTopologyConstraintsValidator(v.pcs, v.tasEnabled, nil).validate()
	}
	domains, errs := v.resolveTopologyDomains(ctx)
	if len(errs) > 0 {
		return nil, errs
	}
	topologyValidator := newTopologyConstraintsValidator(v.pcs, v.tasEnabled, domains)
	return topologyValidator.warnings(), topologyValidator.validate()
}

// validatePodCliqueTemplateName skips constraint checks when the name is empty.
func (v *pcsValidator) validatePodCliqueTemplateName(
	cliqueTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec,
	fldPath *field.Path,
	scalingGroupCliqueNames sets.Set[string],
) field.ErrorList {
	allErrs := validateNonEmptyStringField(cliqueTemplateSpec.Name, fldPath.Child("name"))
	if len(allErrs) > 0 {
		return allErrs
	}
	return append(allErrs, v.validatePodCliqueNameConstraints(fldPath, cliqueTemplateSpec, scalingGroupCliqueNames)...)
}

// validatePodCliqueTemplateSpec validates a single PodClique template specification including metadata and spec.
func (v *pcsValidator) validatePodCliqueTemplateSpec(cliqueTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec,
	fldPath *field.Path, scalingGroupCliqueNames sets.Set[string]) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	allErrs = append(allErrs, v.validatePodCliqueTemplateName(cliqueTemplateSpec, fldPath, scalingGroupCliqueNames)...)
	allErrs = append(allErrs, metav1validation.ValidateLabels(cliqueTemplateSpec.Labels, fldPath.Child("labels"))...)
	allErrs = append(allErrs, apivalidation.ValidateAnnotations(cliqueTemplateSpec.Annotations, fldPath.Child("annotations"))...)

	allErrs = append(allErrs, v.validateResourceSharingSpecs(cliqueTemplateSpec.ResourceSharing, fldPath.Child("resourceSharing"))...)
	warnings, errs := v.validatePodCliqueSpec(cliqueTemplateSpec.Name, cliqueTemplateSpec.Spec, fldPath.Child("spec"))
	if len(errs) != 0 {
		allErrs = append(allErrs, errs...)
	}

	if scalingGroupCliqueNames.Has(cliqueTemplateSpec.Name) {
		// A PCSG-owned PodClique is governed by the owning PodCliqueScalingGroup.
		if cliqueTemplateSpec.RollingUpdate != nil {
			allErrs = append(allErrs, field.Forbidden(fldPath.Child("rollingUpdate"),
				"rollingUpdate must not be set on a PodClique that is a member of a PodCliqueScalingGroup. Set it on the PodCliqueScalingGroup instead"))
		}
	} else {
		allErrs = append(allErrs, v.validateRollingUpdateConfiguration(cliqueTemplateSpec.RollingUpdate, ptr.Deref(cliqueTemplateSpec.Spec.MinAvailable, cliqueTemplateSpec.Spec.Replicas), fldPath.Child("rollingUpdate"))...)
	}

	return warnings, allErrs
}

// validateCliqueDependencies validates that all clique dependencies refer to existing cliques and contain no circular dependencies.
func validateCliqueDependencies(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	depG := NewPodCliqueDependencyGraph()
	var discoveredCliqueNames []string
	for _, clique := range cliques {
		discoveredCliqueNames = append(discoveredCliqueNames, clique.Name)
		depG.AddDependencies(clique.Name, clique.Spec.StartsAfter)
	}

	unknownCliquesDeps := depG.GetUnknownCliques(discoveredCliqueNames)
	if len(unknownCliquesDeps) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("startsAfter"),
			strings.Join(unknownCliquesDeps, ","), "unknown clique names found, all clique dependencies must be defined as cliques"))
	}

	// check for strongly connected components a.k.a cycles in the directed graph of clique dependencies
	cycles := depG.GetStronglyConnectedCliques()
	if len(cycles) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, cycles, "clique must not have circular dependencies"))
	}

	return allErrs
}

// updateStrategyType returns the active update strategy, resolving a nil or unset strategy to the
// RollingRecreate default so the validator agrees with the defaulting webhook and the operator.
func (v *pcsValidator) updateStrategyType() grovecorev1beta1.UpdateStrategyType {
	return componentutils.ResolveUpdateStrategyType(v.pcs)
}

// validateRollingUpdateConfiguration checks a component's RollingUpdate against the active update
// strategy. OnDelete forbids it entirely. Otherwise MaxUnavailable and ProgressDeadline, when set,
// must be greater than 0. Under the Coherent strategy MaxUnavailable must also not be less than the
// component's minAvailable, since the MVU sub-step takes down minAvailable of the component at once.
// A nil MaxUnavailable is allowed since the field is optional and the consumer supplies an effective
// value.
//
// MaxUnavailable is deliberately not bounded above by replicas. The replicas supplied by the PCS
// template is a creation-time seed. The live PodClique / PodCliqueScalingGroup is scaled independently
// through its /scale subresource, so the template count goes stale after any scale. MaxUnavailable is a
// ceiling on rollout disruption, not a demand to disrupt that many. Runtime rollout planning already
// caps disruption to the replicas that actually remain.
func (v *pcsValidator) validateRollingUpdateConfiguration(rollingUpdate *grovecorev1beta1.RollingUpdateConfiguration, minAvailable int32, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if v.updateStrategyType() == grovecorev1beta1.OnDeleteStrategy {
		if rollingUpdate != nil {
			allErrs = append(allErrs, field.Forbidden(fldPath, "rollingUpdate must not be set when the update strategy is OnDelete"))
		}
		return allErrs
	}
	if rollingUpdate == nil {
		return allErrs
	}
	if rollingUpdate.MaxUnavailable != nil {
		switch {
		case *rollingUpdate.MaxUnavailable <= 0:
			allErrs = append(allErrs, field.Invalid(fldPath.Child("maxUnavailable"), *rollingUpdate.MaxUnavailable, "must be greater than 0"))
		case v.updateStrategyType() == grovecorev1beta1.CoherentStrategy && *rollingUpdate.MaxUnavailable < minAvailable:
			allErrs = append(allErrs, field.Invalid(fldPath.Child("maxUnavailable"), *rollingUpdate.MaxUnavailable, fmt.Sprintf("must not be less than minAvailable (%d) under the Coherent update strategy", minAvailable)))
		}
	}
	if rollingUpdate.ProgressDeadline != nil && rollingUpdate.ProgressDeadline.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("progressDeadline"), rollingUpdate.ProgressDeadline.Duration.String(), "must be greater than 0"))
	}
	return allErrs
}

// validateScalingGroupPodCliqueNames validates that scaling group clique references exist and meet naming constraints.
func (v *pcsValidator) validateScalingGroupPodCliqueNames(pcsgName string, allPclqNames, pclqNameInScalingGrp []string, fldPath, pcsgNameFieldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	_, unidentifiedPclqNames := lo.Difference(allPclqNames, lo.Uniq(pclqNameInScalingGrp))
	if len(unidentifiedPclqNames) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, strings.Join(unidentifiedPclqNames, ","), "unidentified PodClique names found"))
	}

	// validate scaling group  PodClique pods names are valid.
	for i, pclqName := range pclqNameInScalingGrp {
		if err := validatePodNameConstraints(v.pcs.Name, pcsgName, pclqName); err != nil {
			// add error to each of filed paths that compose the podName
			allErrs = append(allErrs, field.Invalid(fldPath.Index(i).Child("name"), pclqName, err.Error()))
			allErrs = append(allErrs, field.Invalid(pcsgNameFieldPath, pclqName, err.Error()))
			allErrs = append(allErrs, field.Invalid(field.NewPath("metadata").Child("name"), v.pcs.Name, err.Error()))
		}
	}
	return allErrs
}

// validatePodCliqueSpec validates the specification of a PodClique including replicas, minAvailable, dependencies, and autoscaling configuration.
func (v *pcsValidator) validatePodCliqueSpec(name string, cliqueSpec grovecorev1beta1.PodCliqueSpec, fldPath *field.Path) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}

	if cliqueSpec.Replicas <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("replicas"), cliqueSpec.Replicas, "must be greater than 0"))
	}

	// Ideally this should never happen, the defaulting webhook will always set the default value for minAvailable.
	if cliqueSpec.MinAvailable == nil {
		allErrs = append(allErrs, field.Required(fldPath.Child("minAvailable"), "field is required"))
	} else {
		// prevent nil pointer dereference, no point checking the value if it is nil
		if *cliqueSpec.MinAvailable <= 0 {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("minAvailable"), *cliqueSpec.MinAvailable, "must be greater than 0"))
		}
		if *cliqueSpec.MinAvailable > cliqueSpec.Replicas {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("minAvailable"), *cliqueSpec.MinAvailable, "minAvailable must not be greater than replicas"))
		}
	}

	if v.startupOrdering().ReadsStartsAfter() && len(cliqueSpec.StartsAfter) > 0 {
		for _, dep := range cliqueSpec.StartsAfter {
			if utils.IsEmptyStringType(dep) {
				allErrs = append(allErrs, field.Required(fldPath.Child("startsAfter"), "clique dependency must not be empty"))
			}
			if dep == name {
				allErrs = append(allErrs, field.Invalid(fldPath.Child("startsAfter"), dep, "clique dependency cannot refer to itself"))
			}
		}
		allErrs = append(allErrs, sliceMustHaveUniqueElements(cliqueSpec.StartsAfter, fldPath.Child("startsAfter"))...)
	}

	if cliqueSpec.ScaleConfig != nil {
		allErrs = append(allErrs, validateScaleConfig(cliqueSpec.ScaleConfig, *cliqueSpec.MinAvailable, fldPath.Child("autoScalingConfig"))...)
		if cliqueSpec.ScaleConfig.MaxReplicas < cliqueSpec.Replicas {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("autoScalingConfig", "maxReplicas"), cliqueSpec.ScaleConfig.MaxReplicas, "must be greater than or equal to replicas"))
		}
	}

	warnings, cliquePodSpecErrs := v.validatePodSpec(cliqueSpec.PodSpec, fldPath.Child("podSpec"))
	if len(cliquePodSpecErrs) != 0 {
		allErrs = append(allErrs, cliquePodSpecErrs...)
	}

	return warnings, allErrs
}

func (v *pcsValidator) startupOrdering() componentutils.StartupOrdering {
	return componentutils.StartupOrderingFor(v.pcs.Spec.Template.StartupType)
}

// validateScaleConfig validates autoscaling configuration ensuring minReplicas and maxReplicas are properly set relative to minAvailable.
func validateScaleConfig(scaleConfig *grovecorev1beta1.AutoScalingConfig, minAvailable int32, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	// This should ideally not happen, the defaulting webhook will always set the default value for minReplicas.
	if scaleConfig.MinReplicas == nil {
		allErrs = append(allErrs, field.Required(fldPath.Child("minReplicas"), "field is required"))
	} else {
		// scaleConfig.MinReplicas should be greater than or equal to minAvailable else it will trigger a PodGang termination.
		if *scaleConfig.MinReplicas < minAvailable {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("minReplicas"), *scaleConfig.MinReplicas, "must be greater than or equal to podCliqueSpec.minAvailable"))
		}
		if scaleConfig.MaxReplicas < *scaleConfig.MinReplicas {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("maxReplicas"), scaleConfig.MaxReplicas, "must be greater than or equal to podCliqueSpec.minReplicas"))
		}
	}
	return allErrs
}

// validatePodSpec validates the PodSpec ensuring certain fields are not set that would conflict with operator management.
func (v *pcsValidator) validatePodSpec(spec corev1.PodSpec, fldPath *field.Path) ([]string, field.ErrorList) {
	allErrs := field.ErrorList{}
	var warnings []string

	// The defaulting webhook sets an empty restartPolicy to Always and keeps any other value.
	if !utils.IsEmptyStringType(spec.RestartPolicy) && spec.RestartPolicy != corev1.RestartPolicyAlways {
		warnings = append(warnings, fmt.Sprintf("%s: with %s, a Pod whose containers exit can reach phase Succeeded or Failed. Grove deletes and replaces such a Pod",
			fldPath.Child("restartPolicy"), spec.RestartPolicy))
	}

	specFldPath := fldPath.Child("spec")
	if v.operation == admissionv1.Create {
		if spec.TopologySpreadConstraints != nil {
			allErrs = append(allErrs, field.Invalid(specFldPath.Child("topologySpreadConstraints"), spec.TopologySpreadConstraints, "must not be set"))
		}
		if !utils.IsEmptyStringType(spec.NodeName) {
			allErrs = append(allErrs, field.Invalid(specFldPath.Child("nodeName"), spec.NodeName, "must not be set"))
		}
	}

	containerNames := make([]string, 0, len(spec.Containers)+len(spec.InitContainers))
	for i, container := range spec.Containers {
		containerNames = append(containerNames, container.Name)
		allErrs = append(allErrs, validateContainer(container, fldPath.Child("containers").Index(i))...)
	}
	allErrs = append(allErrs, sliceMustHaveUniqueElements(containerNames, fldPath.Child("containers"))...)

	// Remove duplicates so we can now check for duplicate initContainer names
	containerNames = lo.Uniq(containerNames)
	for i, container := range spec.InitContainers {
		containerNames = append(containerNames, container.Name)
		allErrs = append(allErrs, validateContainer(container, fldPath.Child("initContainers").Index(i))...)
	}
	allErrs = append(allErrs, sliceMustHaveUniqueElements(containerNames, fldPath.Child("initContainers"))...)

	return warnings, allErrs
}

// validateContainer validates a single container's fields.
func validateContainer(container corev1.Container, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateContainerEnvVars(container.Env, fldPath.Child("env"))...)
	return allErrs
}

// validateContainerEnvVars validates environment variable names, checking for invalid names and duplicates.
func validateContainerEnvVars(envVars []corev1.EnvVar, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	envNames := make([]string, 0, len(envVars))
	for j, envVar := range envVars {
		if errs := k8svalidation.IsEnvVarName(envVar.Name); len(errs) > 0 {
			allErrs = append(allErrs, field.Invalid(fldPath.Index(j).Child("name"), envVar.Name, strings.Join(errs, "; ")))
		}
		envNames = append(envNames, envVar.Name)
	}
	allErrs = append(allErrs, sliceMustHaveUniqueElements(envNames, fldPath)...)
	return allErrs
}

// ---------------------------- validate update of PodCliqueSet -----------------------------------------------

// validateUpdate validates the update to a PodCliqueSet object. It compares the old and new PodCliqueSet objects and validates that the changes done are allowed/valid.
func (v *pcsValidator) validateUpdate(oldPCS *grovecorev1beta1.PodCliqueSet) error {
	allErrs := field.ErrorList{}
	fldPath := field.NewPath("spec")
	allErrs = append(allErrs, v.validatePodCliqueSetSpecUpdate(oldPCS, fldPath)...)
	return allErrs.ToAggregate()
}

// validatePodCliqueSetSpecUpdate validates updates to the PodCliqueSet specification.
func (v *pcsValidator) validatePodCliqueSetSpecUpdate(oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, v.validatePodCliqueSetTemplateSpecUpdate(oldPCS, fldPath.Child("template"))...)
	return allErrs
}

// validatePodCliqueSetTemplateSpecUpdate validates updates to the template specification ensuring immutability of critical fields.
func (v *pcsValidator) validatePodCliqueSetTemplateSpecUpdate(oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	allErrs = append(allErrs, v.validatePodTemplateUpdatesDuringReplicaRecreation(oldPCS, fldPath)...)
	allErrs = append(allErrs, v.validatePodCliqueUpdate(oldPCS, fldPath.Child("cliques"))...)
	allErrs = append(allErrs, apivalidation.ValidateImmutableField(v.pcs.Spec.Template.StartupType, oldPCS.Spec.Template.StartupType, fldPath.Child("cliqueStartupType"))...)
	allErrs = append(allErrs, v.validatePodCliqueScalingGroupConfigsUpdate(oldPCS, fldPath.Child("podCliqueScalingGroups"))...)
	allErrs = append(allErrs, validateHPANameCollisions(v.pcs, oldPCS, fldPath.Child("podCliqueScalingGroups"))...)
	allErrs = append(allErrs, v.validateTopologyConstraintsUpdate(oldPCS)...)
	allErrs = append(allErrs, apivalidation.ValidateImmutableField(v.pcs.Spec.Template.ResourceClaimTemplates, oldPCS.Spec.Template.ResourceClaimTemplates, fldPath.Child("resourceClaimTemplates"))...)
	allErrs = append(allErrs, apivalidation.ValidateImmutableField(v.pcs.Spec.Template.ResourceSharing, oldPCS.Spec.Template.ResourceSharing, fldPath.Child("resourceSharing"))...)

	return allErrs
}

// validatePodTemplateUpdatesDuringReplicaRecreation keeps the pod templates fixed until recreation finishes.
func (v *pcsValidator) validatePodTemplateUpdatesDuringReplicaRecreation(oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	if !componentutils.IsPCSReplicaRecreationInProgress(oldPCS) {
		return nil
	}

	const message = "pod templates cannot be changed while PCS replica recreation is in progress. Retry after recreation completes"
	allErrs := field.ErrorList{}
	if v.pcs.Spec.Template.PriorityClassName != oldPCS.Spec.Template.PriorityClassName {
		allErrs = append(allErrs, field.Forbidden(fldPath.Child("priorityClassName"), message))
	}
	for i, clique := range v.pcs.Spec.Template.Cliques {
		oldClique := componentutils.FindPodCliqueTemplateSpecByName(oldPCS, clique.Name)
		if oldClique == nil {
			// Clique composition changes are rejected by validatePodCliqueUpdate.
			continue
		}
		cliqueFldPath := fldPath.Child("cliques").Index(i)
		newPodSpec, oldPodSpec := clique.Spec.PodSpec, oldClique.Spec.PodSpec
		// The PCS priority class overrides the value in each clique's PodSpec.
		newPodSpec.PriorityClassName, oldPodSpec.PriorityClassName = "", ""
		if !apiequality.Semantic.DeepEqual(newPodSpec, oldPodSpec) {
			allErrs = append(allErrs, field.Forbidden(cliqueFldPath.Child("spec", "podSpec"), message))
		}
		if !apiequality.Semantic.DeepEqual(clique.Labels, oldClique.Labels) {
			allErrs = append(allErrs, field.Forbidden(cliqueFldPath.Child("labels"), message))
		}
		if !apiequality.Semantic.DeepEqual(clique.Annotations, oldClique.Annotations) {
			allErrs = append(allErrs, field.Forbidden(cliqueFldPath.Child("annotations"), message))
		}
	}
	return allErrs
}

// validatePodCliqueScalingGroupConfigsUpdate validates immutable fields in PodCliqueScalingGroupConfigs.
func (v *pcsValidator) validatePodCliqueScalingGroupConfigsUpdate(oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	oldConfigs := oldPCS.Spec.Template.PodCliqueScalingGroupConfigs
	newConfigs := v.pcs.Spec.Template.PodCliqueScalingGroupConfigs
	// Validate that scaling group composition hasn't changed
	if len(newConfigs) != len(oldConfigs) {
		allErrs = append(allErrs, field.Forbidden(fldPath, "not allowed to add or remove PodCliqueScalingGroupConfigs"))
		return allErrs
	}

	// Create a map of old configs by name for efficient lookup
	oldConfigMap := lo.SliceToMap(oldConfigs, func(config grovecorev1beta1.PodCliqueScalingGroupConfig) (string, grovecorev1beta1.PodCliqueScalingGroupConfig) {
		return config.Name, config
	})

	// Validate each new config against its corresponding old config by name
	for newConfigIndex, newConfig := range newConfigs {
		oldConfig, exists := oldConfigMap[newConfig.Name]
		if !exists {
			allErrs = append(allErrs, field.Forbidden(fldPath.Child("name"), fmt.Sprintf("not allowed to change scaling group composition, new scaling group name '%s' is not allowed", newConfig.Name)))
			continue
		}

		oldMinAvailable := ptr.Deref(oldConfig.MinAvailable, int32(1))
		newMinAvailable := ptr.Deref(newConfig.MinAvailable, int32(1))
		allErrs = append(allErrs, validateMinAvailableUpdate(
			oldPCS, oldMinAvailable, newMinAvailable,
			fldPath.Index(newConfigIndex).Child("minAvailable"),
		)...)

		// Validate immutable fields
		configFldPath := fldPath
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newConfig.CliqueNames, oldConfig.CliqueNames, configFldPath.Child("cliqueNames"))...)
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newConfig.ResourceSharing, oldConfig.ResourceSharing, configFldPath.Child("resourceSharing"))...)
	}

	return allErrs
}

// templateReplicasChangeWarnings returns one warning per clique or scaling group, matched by name, whose replicas
// under spec.template changed. Controllers preserve the replicas of existing PodCliques and PodCliqueScalingGroups,
// so such a change only affects children created afterward.
// TODO(omerap12): consolidate all warning and error functions under validate()
func (v *pcsValidator) templateReplicasChangeWarnings(oldPCS *grovecorev1beta1.PodCliqueSet) []string {
	var warnings []string
	fldPath := field.NewPath("spec", "template")

	oldCliqueReplicas := make(map[string]int32, len(oldPCS.Spec.Template.Cliques))
	for _, clique := range oldPCS.Spec.Template.Cliques {
		if clique != nil {
			oldCliqueReplicas[clique.Name] = clique.Spec.Replicas
		}
	}
	for _, clique := range v.pcs.Spec.Template.Cliques {
		if clique == nil {
			continue
		}
		if oldReplicas, ok := oldCliqueReplicas[clique.Name]; ok && oldReplicas != clique.Spec.Replicas {
			warnings = append(warnings, fmt.Sprintf("%s changed from %d to %d: the new value applies only to PodCliques created from now on; existing ones must be scaled directly with kubectl scale pclq",
				fldPath.Child("cliques").Key(clique.Name).Child("spec", "replicas"), oldReplicas, clique.Spec.Replicas))
		}
	}

	// Replicas defaults to 1 for a PodCliqueScalingGroupConfig.
	oldPCSGReplicas := lo.SliceToMap(oldPCS.Spec.Template.PodCliqueScalingGroupConfigs, func(config grovecorev1beta1.PodCliqueScalingGroupConfig) (string, int32) {
		return config.Name, ptr.Deref(config.Replicas, 1)
	})
	for _, config := range v.pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		newReplicas := ptr.Deref(config.Replicas, 1)
		if oldReplicas, ok := oldPCSGReplicas[config.Name]; ok && oldReplicas != newReplicas {
			warnings = append(warnings, fmt.Sprintf("%s changed from %d to %d: the new value applies only to PodCliqueScalingGroups created from now on; existing ones must be scaled directly with kubectl scale pcsg",
				fldPath.Child("podCliqueScalingGroups").Key(config.Name).Child("replicas"), oldReplicas, newReplicas))
		}
	}

	return warnings
}

func (v *pcsValidator) validateTopologyConstraintsUpdate(oldPCS *grovecorev1beta1.PodCliqueSet) field.ErrorList {
	immutabilityValidator := newTopologyConstraintsValidator(v.pcs, v.tasEnabled, nil)

	// Allow only the legacy upgrade case to be repaired under the current rules: older objects could carry
	// packDomain, which converts into pack.required, without topologyName, because topologyName did not exist in
	// the API yet. Other invalid shapes are not treated as repairable legacy state here.
	if componentutils.HasAnyTopologyConstraint(oldPCS) && hasRepairableLegacyTopologyConstraint(oldPCS) {
		if _, err := componentutils.ResolveEffectiveTopologyNameForPodCliqueSet(oldPCS); err != nil {
			if errors.Is(err, componentutils.ErrTopologyNameMissing) {
				if allErrs := immutabilityValidator.validateTopologyConstraintImmutability(oldPCS, field.NewPath("spec").Child("template"), true); len(allErrs) > 0 {
					return allErrs
				}
				return v.validateTopologyConstraintsForLegacyRepair(context.Background())
			}
			// Surface any other resolution failure as an internal error rather than
			// assuming it is a repairable legacy state.
			return field.ErrorList{field.InternalError(field.NewPath("spec", "template", "topologyConstraint", "topologyName"), err)}
		}
	}

	// Domain/hierarchy validation is not needed on update because topology constraints are immutable.
	// Only topologyName and pack immutability are checked here for already valid objects.
	return immutabilityValidator.validateUpdate(oldPCS)
}

func (v *pcsValidator) validateTopologyConstraintsForLegacyRepair(ctx context.Context) field.ErrorList {
	if !v.tasEnabled {
		return newTopologyConstraintsValidator(v.pcs, v.tasEnabled, nil).validateForLegacyRepair()
	}
	domains, errs := v.resolveTopologyDomains(ctx)
	if len(errs) > 0 {
		return errs
	}
	return newTopologyConstraintsValidator(v.pcs, v.tasEnabled, domains).validateForLegacyRepair()
}

// resolveTopologyDomains resolves the ordered list of topology domains from the ClusterTopologyBinding
// referenced by the PCS's effective topologyName. Returns nil domains (no validation) if no topology constraints exist.
func (v *pcsValidator) resolveTopologyDomains(ctx context.Context) (domains []string, allErrs field.ErrorList) {
	// No constraints at all — nothing to validate.
	if !componentutils.HasAnyTopologyConstraint(v.pcs) {
		return nil, nil
	}

	var topologyName string
	topologyName, allErrs = resolveEffectiveTopologyNameFieldErrors(v.pcs)
	if len(allErrs) > 0 {
		return nil, allErrs
	}

	fldPath := field.NewPath("spec", "template", "topologyConstraint", "topologyName")

	// Fetch the referenced ClusterTopologyBinding.
	levels, err := clustertopology.GetClusterTopologyLevels(ctx, v.client, topologyName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, field.ErrorList{field.Invalid(fldPath, topologyName,
				fmt.Sprintf("ClusterTopologyBinding %q not found", topologyName))}
		}
		return nil, field.ErrorList{field.InternalError(fldPath,
			fmt.Errorf("failed to fetch ClusterTopologyBinding %q: %w", topologyName, err))}
	}

	domains = make([]string, len(levels))
	for i, level := range levels {
		domains[i] = string(level.Domain)
	}
	return domains, nil
}

func validateResolvableTopologyConstraint(
	tc *grovecorev1beta1.TopologyConstraint,
	tcPath *field.Path,
	inheritedTopologyName string,
	canInherit bool,
) (effectiveTopologyName string, resolved bool, allErrs field.ErrorList) {
	if tc == nil {
		return "", false, nil
	}
	if tc.TopologyName == "" && (!canInherit || inheritedTopologyName == "") {
		return "", false, field.ErrorList{field.Required(
			tcPath.Child("topologyName"),
			"topologyName is required when topologyConstraint is set and cannot be inherited",
		)}
	}
	var err error
	effectiveTopologyName, err = componentutils.ResolveEffectiveTopologyNameForConstraint(tc.TopologyName, inheritedTopologyName)
	if err == nil {
		return effectiveTopologyName, true, nil
	}
	if errors.Is(err, componentutils.ErrMultipleTopologyNamesUnsupported) {
		return "", false, field.ErrorList{field.Invalid(
			tcPath.Child("topologyName"),
			tc.TopologyName,
			"all topologyConstraint.topologyName values within a PodCliqueSet must match in the current implementation",
		)}
	}
	return "", false, field.ErrorList{field.InternalError(tcPath.Child("topologyName"), err)}
}

type topologyNameObserver struct {
	resolvedTopologyName   string
	hasConflictingTopology bool
}

func (o *topologyNameObserver) Observe(effectiveTopologyName string) {
	if o.resolvedTopologyName == "" {
		o.resolvedTopologyName = effectiveTopologyName
		return
	}
	if o.resolvedTopologyName != effectiveTopologyName {
		o.hasConflictingTopology = true
	}
}

func resolvePCSAndPCSGTopologyNames(
	pcs *grovecorev1beta1.PodCliqueSet,
	topologyObserver *topologyNameObserver,
) (
	pcsEffectiveTopologyName string,
	pcsResolvable bool,
	pcsgEffectiveTopologyNameByCliqueName map[string]string,
	allErrs field.ErrorList,
) {
	if pcs.Spec.Template.TopologyConstraint != nil {
		effectiveTopologyName, resolved, errs := validateResolvableTopologyConstraint(
			pcs.Spec.Template.TopologyConstraint,
			field.NewPath("spec", "template", "topologyConstraint"),
			"",
			false,
		)
		allErrs = append(allErrs, errs...)
		if resolved {
			pcsEffectiveTopologyName = effectiveTopologyName
			pcsResolvable = true
			topologyObserver.Observe(effectiveTopologyName)
		}
	}

	pcsgEffectiveTopologyNameByCliqueName = make(map[string]string)
	for i, pcsg := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if pcsg.TopologyConstraint == nil {
			continue
		}
		effectiveTopologyName, resolved, errs := validateResolvableTopologyConstraint(
			pcsg.TopologyConstraint,
			field.NewPath("spec", "template", "podCliqueScalingGroups").Index(i).Child("topologyConstraint"),
			pcsEffectiveTopologyName,
			pcsResolvable,
		)
		allErrs = append(allErrs, errs...)
		if resolved {
			topologyObserver.Observe(effectiveTopologyName)
			for _, cliqueName := range pcsg.CliqueNames {
				if _, exists := pcsgEffectiveTopologyNameByCliqueName[cliqueName]; !exists {
					pcsgEffectiveTopologyNameByCliqueName[cliqueName] = effectiveTopologyName
				}
			}
		}
	}

	return pcsEffectiveTopologyName, pcsResolvable, pcsgEffectiveTopologyNameByCliqueName, allErrs
}

func resolvePCLQTopologyNames(
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsEffectiveTopologyName string,
	pcsResolvable bool,
	pcsgEffectiveTopologyNameByCliqueName map[string]string,
	topologyObserver *topologyNameObserver,
) field.ErrorList {
	var allErrs field.ErrorList

	for i, clique := range pcs.Spec.Template.Cliques {
		if clique.TopologyConstraint == nil {
			continue
		}

		inheritedTopologyName := pcsEffectiveTopologyName
		canInherit := pcsResolvable
		if pcsgTopologyName, exists := pcsgEffectiveTopologyNameByCliqueName[clique.Name]; exists {
			inheritedTopologyName = pcsgTopologyName
			canInherit = true
		}

		effectiveTopologyName, resolved, errs := validateResolvableTopologyConstraint(
			clique.TopologyConstraint,
			field.NewPath("spec", "template", "cliques").Index(i).Child("topologyConstraint"),
			inheritedTopologyName,
			canInherit,
		)
		allErrs = append(allErrs, errs...)
		if resolved {
			topologyObserver.Observe(effectiveTopologyName)
		}
	}

	return allErrs
}

func topologyNameConflictFieldErrors(pcs *grovecorev1beta1.PodCliqueSet) field.ErrorList {
	var allErrs field.ErrorList

	if tc := pcs.Spec.Template.TopologyConstraint; tc != nil && tc.TopologyName != "" {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", "template", "topologyConstraint", "topologyName"),
			tc.TopologyName,
			"all topologyConstraint.topologyName values within a PodCliqueSet must match in the current implementation",
		))
	}

	for i, pcsg := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if tc := pcsg.TopologyConstraint; tc != nil && tc.TopologyName != "" {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "template", "podCliqueScalingGroups").Index(i).Child("topologyConstraint", "topologyName"),
				tc.TopologyName,
				"all topologyConstraint.topologyName values within a PodCliqueSet must match in the current implementation",
			))
		}
	}

	for i, clique := range pcs.Spec.Template.Cliques {
		if tc := clique.TopologyConstraint; tc != nil && tc.TopologyName != "" {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "template", "cliques").Index(i).Child("topologyConstraint", "topologyName"),
				tc.TopologyName,
				"all topologyConstraint.topologyName values within a PodCliqueSet must match in the current implementation",
			))
		}
	}

	return allErrs
}

func resolveEffectiveTopologyNameFieldErrors(pcs *grovecorev1beta1.PodCliqueSet) (resolvedTopologyName string, allErrs field.ErrorList) {
	topologyObserver := &topologyNameObserver{}

	pcsEffectiveTopologyName, pcsResolvable, pcsgEffectiveTopologyNames, allErrs := resolvePCSAndPCSGTopologyNames(pcs, topologyObserver)
	allErrs = append(allErrs, resolvePCLQTopologyNames(
		pcs,
		pcsEffectiveTopologyName,
		pcsResolvable,
		pcsgEffectiveTopologyNames,
		topologyObserver,
	)...)
	if topologyObserver.hasConflictingTopology {
		allErrs = append(allErrs, topologyNameConflictFieldErrors(pcs)...)
	}
	if len(allErrs) > 0 {
		return "", allErrs
	}
	if topologyObserver.resolvedTopologyName == "" {
		return "", nil
	}
	return topologyObserver.resolvedTopologyName, nil
}

// validatePodCliqueUpdate validates that PodClique updates maintain composition, order (when required), and immutable fields.
func (v *pcsValidator) validatePodCliqueUpdate(oldPCS *grovecorev1beta1.PodCliqueSet, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	oldCliques := oldPCS.Spec.Template.Cliques
	newCliques := v.pcs.Spec.Template.Cliques
	if len(newCliques) != len(oldCliques) {
		allErrs = append(allErrs, field.Forbidden(fldPath, "not allowed to change clique composition"))
	}

	// Create a map of old cliques by name for efficient lookup
	// this allows checking the type and order without dealing with non-existent indexes in a slice of the old cliques
	// if the length the old cliques and new cliques is different, this is an error but we don't return it immediately so that further validation can be done
	// therefore we should not assume the length of the oldCliques slice is the same as the newCliques slice
	oldCliqueIndexMap := make(map[string]lo.Tuple2[int, *grovecorev1beta1.PodCliqueTemplateSpec], len(oldCliques))
	lo.ForEach(oldCliques, func(clique *grovecorev1beta1.PodCliqueTemplateSpec, i int) {
		oldCliqueIndexMap[clique.Name] = lo.Tuple2[int, *grovecorev1beta1.PodCliqueTemplateSpec]{A: i, B: clique}
	})
	orderIsEnforced := v.startupOrdering().FixesCliqueOrder()
	// Validate each new clique against its corresponding old clique
	for newCliqueIndex, newClique := range newCliques {
		oldIndexCliqueTuple, exists := oldCliqueIndexMap[newClique.Name]
		if !exists {
			allErrs = append(allErrs, field.Forbidden(fldPath.Child("name"), fmt.Sprintf("not allowed to change clique composition, new clique name '%s' is not allowed", newClique.Name)))
			continue
		}

		if orderIsEnforced && newCliqueIndex != oldIndexCliqueTuple.A {
			allErrs = append(allErrs, field.Invalid(fldPath, newClique.Name,
				fmt.Sprintf("clique order cannot be changed when StartupType is InOrder or Explicit. Expected '%s' at position %d, got '%s'",
					oldIndexCliqueTuple.B.Name, newCliqueIndex, newClique.Name)))
		}

		oldClique := oldIndexCliqueTuple.B
		oldMinAvailable := ptr.Deref(oldClique.Spec.MinAvailable, oldClique.Spec.Replicas)
		newMinAvailable := ptr.Deref(newClique.Spec.MinAvailable, newClique.Spec.Replicas)
		allErrs = append(allErrs, validateMinAvailableUpdate(
			oldPCS, oldMinAvailable, newMinAvailable,
			fldPath.Index(newCliqueIndex).Child("spec", "minAvailable"),
		)...)

		// Validate immutable PodClique fields
		cliqueFldPath := fldPath.Child("spec")
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newClique.Spec.RoleName, oldIndexCliqueTuple.B.Spec.RoleName, cliqueFldPath.Child("roleName"))...)
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newClique.Spec.StartsAfter, oldIndexCliqueTuple.B.Spec.StartsAfter, cliqueFldPath.Child("startsAfter"))...)
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newClique.Spec.PodSpec.SchedulerName, oldIndexCliqueTuple.B.Spec.PodSpec.SchedulerName, cliqueFldPath.Child("podSpec", "schedulerName"))...)
		allErrs = append(allErrs, apivalidation.ValidateImmutableField(newClique.ResourceSharing, oldIndexCliqueTuple.B.ResourceSharing, fldPath.Index(newCliqueIndex).Child("resourceSharing"))...)
	}

	return allErrs
}

// validateMinAvailableUpdate rejects a scheduling change until the old PCS has an
// initialized applied scheduling baseline.
func validateMinAvailableUpdate(
	oldPCS *grovecorev1beta1.PodCliqueSet,
	oldMinAvailable, newMinAvailable int32,
	fldPath *field.Path) field.ErrorList {
	if oldPCS.Status.AppliedSchedulingConfigurationHash != nil || oldMinAvailable == newMinAvailable {
		return nil
	}
	return field.ErrorList{field.Forbidden(
		fldPath, "scheduling configuration is not initialized yet. Retry after Grove initializes it"),
	}
}

// validatePodNameConstraints validates that the names a user picks for a PodCliqueSet, PodCliqueScalingGroup and
// PodClique leave room for the hostname Grove gives every pod of that PodClique.
//
// The pod hostname is a DNS label (at most 63 characters) and has the format:
//
//	<pcs-name>-<pcs-index>-<pcsg-name>-<pcsg-index>-<pclq-name>-<pod-index>  (PodClique in a PodCliqueScalingGroup)
//	<pcs-name>-<pcs-index>-<pclq-name>-<pod-index>                           (standalone PodClique)
//
// After the separators and reservedReplicaIndexDigits for each index, the names may use 49 characters together
// in a PodCliqueScalingGroup and 54 for a standalone PodClique. The PodClique name (the hostname without the pod
// index) is then also a valid label value. Pod names do not need to fit this budget because Grove sets the hostname
// explicitly. Pods are created with the GenerateName "<podclique-name>-", and the API server keeps at most 58
// characters of that prefix, so the name of a Pod does not always start with the full PodClique name.
func validatePodNameConstraints(pcsName, pcsgName, pclqName string) error {
	resourceNameLength := len(pcsName) + len(pclqName)
	replicaIndices := 2
	if pcsgName != "" {
		resourceNameLength += len(pcsgName)
		replicaIndices = 3
	}
	limit := maxPodNameComponentsLength(replicaIndices)
	if resourceNameLength > limit {
		if pcsgName != "" {
			return fmt.Errorf("combined resource name length %d exceeds the %d-character limit that keeps pod hostnames within %d characters. Consider shortening: PodCliqueSet '%s', PodCliqueScalingGroup '%s', or PodClique '%s'",
				resourceNameLength, limit, k8svalidation.DNS1123LabelMaxLength, pcsName, pcsgName, pclqName)
		}
		return fmt.Errorf("combined resource name length %d exceeds the %d-character limit that keeps pod hostnames within %d characters. Consider shortening: PodCliqueSet '%s' or PodClique '%s'",
			resourceNameLength, limit, k8svalidation.DNS1123LabelMaxLength, pcsName, pclqName)
	}
	return nil
}

// maxPodNameComponentsLength returns how many characters the user-chosen names in a pod hostname may use together,
// for a hostname with the given number of replica indices: each index takes reservedReplicaIndexDigits, and the
// names and indices alternate with one '-' between each.
func maxPodNameComponentsLength(replicaIndices int) int {
	separators := 2*replicaIndices - 1
	return k8svalidation.DNS1123LabelMaxLength - separators - replicaIndices*reservedReplicaIndexDigits
}
