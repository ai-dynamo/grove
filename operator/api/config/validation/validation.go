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
	"fmt"
	"slices"
	"strings"
	"time"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/utils/ptr"
)

// ValidateOperatorConfiguration validates the operator configuration.
func ValidateOperatorConfiguration(config *configv1beta1.OperatorConfiguration) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateLogConfiguration(config)...)
	allErrs = append(allErrs, validateSchedulerConfiguration(&config.Scheduler, field.NewPath("scheduler"))...)
	allErrs = append(allErrs, validateLeaderElectionConfiguration(config.LeaderElection, field.NewPath("leaderElection"))...)
	allErrs = append(allErrs, validateClientConnectionConfiguration(config.ClientConnection, field.NewPath("clientConnection"))...)
	allErrs = append(allErrs, validateServerConfiguration(config.Server, config.Debugging, field.NewPath("server"), field.NewPath("debugging"))...)
	allErrs = append(allErrs, validateControllerConfiguration(config.Controllers, field.NewPath("controllers"))...)
	allErrs = append(allErrs, validateAuthorizerConfiguration(config.Authorizer, field.NewPath("authorizer"))...)
	return allErrs
}

func validateLogConfiguration(config *configv1beta1.OperatorConfiguration) field.ErrorList {
	allErrs := field.ErrorList{}
	if len(strings.TrimSpace(string(config.LogLevel))) > 0 && !sets.New(configv1beta1.AllLogLevels...).Has(config.LogLevel) {
		allErrs = append(allErrs, field.NotSupported(field.NewPath("logLevel"), config.LogLevel, configv1beta1.AllLogLevels))
	}
	if len(strings.TrimSpace(string(config.LogFormat))) > 0 && !sets.New(configv1beta1.AllLogFormats...).Has(config.LogFormat) {
		allErrs = append(allErrs, field.NotSupported(field.NewPath("logFormat"), config.LogFormat, configv1beta1.AllLogFormats))
	}
	return allErrs
}

func validateSchedulerConfiguration(scheduler *configv1beta1.SchedulerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	profilesPath := fldPath.Child("profiles")
	defaultProfileNamePath := fldPath.Child("defaultProfileName")
	if len(scheduler.Profiles) == 0 {
		allErrs = append(allErrs, field.Required(profilesPath, "at least one scheduler profile is required"))
	}
	seenNames := sets.New[configv1beta1.SchedulerName]()
	for i, p := range scheduler.Profiles {
		idxPath := profilesPath.Index(i)
		if len(strings.TrimSpace(string(p.Name))) == 0 {
			allErrs = append(allErrs, field.Required(idxPath.Child("name"), "scheduler profile name is required"))
		} else if !slices.Contains(configv1beta1.SupportedSchedulerNames, p.Name) {
			allErrs = append(allErrs, field.NotSupported(idxPath.Child("name"), p.Name, configv1beta1.SupportedSchedulerNames))
		} else {
			if seenNames.Has(p.Name) {
				allErrs = append(allErrs, field.Duplicate(idxPath.Child("name"), p.Name))
			}
			seenNames.Insert(p.Name)
		}
	}
	if !seenNames.Has(configv1beta1.SchedulerNameKube) {
		allErrs = append(allErrs, field.Required(profilesPath, fmt.Sprintf("the %q scheduler profile is required", configv1beta1.SchedulerNameKube)))
	}
	if strings.TrimSpace(scheduler.DefaultProfileName) == "" {
		allErrs = append(allErrs, field.Required(defaultProfileNamePath, "default scheduler profile name is required"))
	} else if !seenNames.Has(configv1beta1.SchedulerName(scheduler.DefaultProfileName)) {
		allErrs = append(allErrs, field.Invalid(defaultProfileNamePath, scheduler.DefaultProfileName, "default profile must be one of the configured profiles"))
	}
	return allErrs
}

func validateLeaderElectionConfiguration(cfg configv1beta1.LeaderElectionConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if !cfg.Enabled {
		return allErrs
	}
	allErrs = append(allErrs, mustBeGreaterThanZeroDuration(cfg.LeaseDuration, fldPath.Child("leaseDuration"))...)
	allErrs = append(allErrs, mustBeGreaterThanZeroDuration(cfg.RenewDeadline, fldPath.Child("renewDeadline"))...)
	allErrs = append(allErrs, mustBeGreaterThanZeroDuration(cfg.RetryPeriod, fldPath.Child("retryPeriod"))...)

	if cfg.LeaseDuration.Duration <= cfg.RenewDeadline.Duration {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("leaseDuration"), cfg.LeaseDuration, fmt.Sprintf("must be greater than renewDeadline (%s)", cfg.RenewDeadline.Duration)))
	}
	minimumRenewDeadline := time.Duration(leaderelection.JitterFactor * float64(cfg.RetryPeriod.Duration))
	if cfg.RenewDeadline.Duration <= minimumRenewDeadline {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("renewDeadline"), cfg.RenewDeadline, fmt.Sprintf("must be greater than retryPeriod * %g (%s)", leaderelection.JitterFactor, minimumRenewDeadline)))
	}
	if len(cfg.ResourceLock) == 0 {
		allErrs = append(allErrs, field.Required(fldPath.Child("resourceLock"), "resourceLock is required"))
	}
	if len(cfg.ResourceName) == 0 {
		allErrs = append(allErrs, field.Required(fldPath.Child("resourceName"), "resourceName is required"))
	}
	return allErrs
}

func validateClientConnectionConfiguration(cfg configv1beta1.ClientConnectionConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if cfg.Burst < 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("burst"), cfg.Burst, "must be non-negative"))
	}
	return allErrs
}

// validateServerConfiguration validates the ports of all servers run by the operator, and the webhook certificate directory.
// The pprof server is configured in the debugging section, but it is validated here because its port must not collide
// with the ports of the other servers.
func validateServerConfiguration(server configv1beta1.ServerConfiguration, debugging *configv1beta1.DebuggingConfiguration, serverPath, debuggingPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	usedPorts := sets.New[int]()

	webhooksPath := serverPath.Child("webhooks")
	allErrs = append(allErrs, validateUniquePort(server.Webhooks.Port, usedPorts, webhooksPath.Child("port"))...)
	if len(strings.TrimSpace(server.Webhooks.ServerCertDir)) == 0 {
		allErrs = append(allErrs, field.Required(webhooksPath.Child("serverCertDir"), "serverCertDir is required"))
	}
	if server.HealthProbes != nil {
		allErrs = append(allErrs, validateUniquePort(server.HealthProbes.Port, usedPorts, serverPath.Child("healthProbes", "port"))...)
	}
	if server.Metrics != nil {
		allErrs = append(allErrs, validateUniquePort(server.Metrics.Port, usedPorts, serverPath.Child("metrics", "port"))...)
	}
	if debugging != nil && debugging.PprofBindPort != nil {
		pprofPortPath := debuggingPath.Child("pprofBindPort")
		if ptr.Deref(debugging.EnableProfiling, false) {
			allErrs = append(allErrs, validateUniquePort(*debugging.PprofBindPort, usedPorts, pprofPortPath)...)
		} else {
			// The pprof server does not listen when profiling is disabled, so its port cannot collide.
			allErrs = append(allErrs, validatePort(*debugging.PprofBindPort, pprofPortPath)...)
		}
	}
	return allErrs
}

// validateUniquePort validates that port is a valid port number that is not in usedPorts, and adds it to usedPorts.
func validateUniquePort(port int, usedPorts sets.Set[int], fldPath *field.Path) field.ErrorList {
	if errs := validatePort(port, fldPath); len(errs) > 0 {
		return errs
	}
	if usedPorts.Has(port) {
		return field.ErrorList{field.Duplicate(fldPath, port)}
	}
	usedPorts.Insert(port)
	return nil
}

func validatePort(port int, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	for _, msg := range utilvalidation.IsValidPortNum(port) {
		allErrs = append(allErrs, field.Invalid(fldPath, port, msg))
	}
	return allErrs
}

func validateControllerConfiguration(controllerCfg configv1beta1.ControllerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validatePodCliqueSetControllerConfiguration(controllerCfg.PodCliqueSet, fldPath.Child("podCliqueSet"))...)
	allErrs = append(allErrs, validatePodCliqueScalingGroupConfiguration(controllerCfg.PodCliqueScalingGroup, fldPath.Child("podCliqueScalingGroup"))...)
	allErrs = append(allErrs, validatePodCliqueControllerConfiguration(controllerCfg.PodClique, fldPath.Child("podClique"))...)
	allErrs = append(allErrs, validatePodGangControllerConfiguration(controllerCfg.PodGang, fldPath.Child("podGang"))...)
	return allErrs
}

func validatePodCliqueSetControllerConfiguration(pcsControllerCfg configv1beta1.PodCliqueSetControllerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateConcurrentSyncs(pcsControllerCfg.ConcurrentSyncs, fldPath)...)
	return allErrs
}

func validatePodCliqueScalingGroupConfiguration(pcsgControllerCfg configv1beta1.PodCliqueScalingGroupControllerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateConcurrentSyncs(pcsgControllerCfg.ConcurrentSyncs, fldPath)...)
	return allErrs
}

func validatePodCliqueControllerConfiguration(pclqControllerConfig configv1beta1.PodCliqueControllerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateConcurrentSyncs(pclqControllerConfig.ConcurrentSyncs, fldPath)...)
	return allErrs
}

func validatePodGangControllerConfiguration(pgControllerCfg configv1beta1.PodGangControllerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, validateConcurrentSyncs(pgControllerCfg.ConcurrentSyncs, fldPath)...)
	return allErrs
}

func validateConcurrentSyncs(concurrentSyncs *int, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if ptr.Deref(concurrentSyncs, 0) <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("concurrentSyncs"), concurrentSyncs, "must be greater than 0"))
	}
	return allErrs
}

func mustBeGreaterThanZeroDuration(duration metav1.Duration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if duration.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, duration, "must be greater than 0"))
	}
	return allErrs
}

// validateAuthorizerConfiguration checks that every exempt username can actually match a request user.
// The authorizer compares entries exactly against the authenticated username, so an entry that is not a
// well-formed service account username (system:serviceaccount:<namespace>:<name>) or another system user
// (for example the chart default system:kube-controller-manager) silently exempts nobody.
func validateAuthorizerConfiguration(cfg configv1beta1.AuthorizerConfig, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	userNamesPath := fldPath.Child("exemptServiceAccountUserNames")
	for i, userName := range cfg.ExemptServiceAccountUserNames {
		if msg := validateExemptUserName(userName); msg != "" {
			allErrs = append(allErrs, field.Invalid(userNamesPath.Index(i), userName, msg))
		}
	}
	return allErrs
}

func validateExemptUserName(userName string) string {
	const serviceAccountPrefix = "system:serviceaccount:"
	if rest, ok := strings.CutPrefix(userName, serviceAccountPrefix); ok {
		namespace, name, found := strings.Cut(rest, ":")
		if !found {
			return "must be of the form system:serviceaccount:<namespace>:<service-account-name>"
		}
		if msgs := utilvalidation.IsDNS1123Label(namespace); len(msgs) > 0 {
			return fmt.Sprintf("namespace %q is not a valid namespace name: %s", namespace, strings.Join(msgs, ", "))
		}
		if msgs := utilvalidation.IsDNS1123Subdomain(name); len(msgs) > 0 {
			return fmt.Sprintf("service account name %q is not a valid service account name: %s", name, strings.Join(msgs, ", "))
		}
		return ""
	}
	if rest, ok := strings.CutPrefix(userName, "system:"); ok {
		for _, segment := range strings.Split(rest, ":") {
			if len(segment) == 0 || strings.TrimSpace(segment) != segment {
				return "must be of the form system:serviceaccount:<namespace>:<service-account-name> or another system user such as system:kube-controller-manager"
			}
		}
		return ""
	}
	return "must be of the form system:serviceaccount:<namespace>:<service-account-name> or another system user such as system:kube-controller-manager"
}
