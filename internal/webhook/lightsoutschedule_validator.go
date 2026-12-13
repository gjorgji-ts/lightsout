/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package webhook

import (
	"context"
	"errors"
	"fmt"
	"time"

	"strings"

	"github.com/robfig/cron/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
	"github.com/gjorgji-ts/lightsout/internal/jsonpointer"
)

var lightsoutschedulelog = logf.Log.WithName("lightsoutschedule-resource")

// LightsOutScheduleValidator handles validation with access to the API server.
type LightsOutScheduleValidator struct {
	Client client.Client
}

// SetupWebhookWithManager sets up the webhook with the manager.
func SetupWebhookWithManager(mgr ctrl.Manager) error {
	// LightsOutSchedule webhook
	if err := ctrl.NewWebhookManagedBy(mgr, &lightsoutv1alpha1.LightsOutSchedule{}).
		WithValidator(&LightsOutScheduleValidator{Client: mgr.GetClient()}).
		WithDefaulter(&LightsOutScheduleDefaulter{}).
		Complete(); err != nil {
		return err
	}
	// LightsOutNamespaceSchedule webhook
	return ctrl.NewWebhookManagedBy(mgr, &lightsoutv1alpha1.LightsOutNamespaceSchedule{}).
		WithValidator(&LightsOutNamespaceScheduleValidator{Client: mgr.GetClient()}).
		WithDefaulter(&LightsOutNamespaceScheduleDefaulter{}).
		Complete()
}

// LightsOutScheduleDefaulter handles defaulting for LightsOutSchedule.
type LightsOutScheduleDefaulter struct{}

// +kubebuilder:webhook:path=/mutate-lightsout-techsupport-mk-v1alpha1-lightsoutschedule,mutating=true,failurePolicy=fail,sideEffects=None,groups=lightsout.techsupport.mk,resources=lightsoutschedules,verbs=create;update,versions=v1alpha1,name=mlightsoutschedule.kb.io,admissionReviewVersions=v1

var _ admission.Defaulter[*lightsoutv1alpha1.LightsOutSchedule] = &LightsOutScheduleDefaulter{}

// Default implements admission.Defaulter.
func (d *LightsOutScheduleDefaulter) Default(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutSchedule) error {
	lightsoutschedulelog.Info("Received default request", "name", schedule.Name)

	if schedule.Spec.Timezone == "" {
		schedule.Spec.Timezone = constants.DefaultTimezone
	}

	return nil
}

// +kubebuilder:webhook:path=/validate-lightsout-techsupport-mk-v1alpha1-lightsoutschedule,mutating=false,failurePolicy=fail,sideEffects=None,groups=lightsout.techsupport.mk,resources=lightsoutschedules,verbs=create;update,versions=v1alpha1,name=vlightsoutschedule.kb.io,admissionReviewVersions=v1

var _ admission.Validator[*lightsoutv1alpha1.LightsOutSchedule] = &LightsOutScheduleValidator{}

// ValidateCreate implements admission.Validator.
func (v *LightsOutScheduleValidator) ValidateCreate(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutSchedule) (admission.Warnings, error) {
	lightsoutschedulelog.Info("Received create validation request", "name", schedule.Name)

	if err := ValidateScheduleSpec(schedule); err != nil {
		return nil, err
	}

	warnings := v.checkOverlappingSchedules(ctx, schedule, "")
	warnings = append(warnings, dateRangeWarnings(&schedule.Spec.LightsOutScheduleCore, time.Now())...)
	return warnings, nil
}

// ValidateUpdate implements admission.Validator.
func (v *LightsOutScheduleValidator) ValidateUpdate(ctx context.Context, oldSchedule, schedule *lightsoutv1alpha1.LightsOutSchedule) (admission.Warnings, error) {
	lightsoutschedulelog.Info("Received update validation request", "name", schedule.Name)

	if err := ValidateScheduleSpec(schedule); err != nil {
		return nil, err
	}

	// Check for overlapping schedules (exclude self)
	warnings := v.checkOverlappingSchedules(ctx, schedule, schedule.Name)
	warnings = append(warnings, dateRangeWarnings(&schedule.Spec.LightsOutScheduleCore, time.Now())...)
	return warnings, nil
}

// ValidateDelete implements admission.Validator.
func (v *LightsOutScheduleValidator) ValidateDelete(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutSchedule) (admission.Warnings, error) {
	return nil, nil
}

// checkOverlappingSchedules checks if the schedule's namespace selection overlaps with other schedules
// and returns warnings if potential conflicts are detected.
// excludeName is used to exclude the current schedule during updates.
func (v *LightsOutScheduleValidator) checkOverlappingSchedules(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutSchedule, excludeName string) admission.Warnings {
	var warnings admission.Warnings

	var scheduleList lightsoutv1alpha1.LightsOutScheduleList
	if err := v.Client.List(ctx, &scheduleList); err != nil {
		lightsoutschedulelog.Error(err, "Could not list schedules for overlap check")
		return admission.Warnings{"overlap check could not be completed: failed to list existing schedules; verify manually that no other LightsOutSchedule targets the same namespaces"}
	}

	for _, existing := range scheduleList.Items {
		// Skip self (for updates)
		if existing.Name == excludeName {
			continue
		}

		if SchedulesOverlap(schedule, &existing) {
			warning := fmt.Sprintf(
				"schedule %q may conflict with existing schedule %q - both target overlapping namespaces; "+
					"the managed-by annotation will prevent runtime conflicts, but workloads may be managed by either schedule",
				schedule.Name, existing.Name,
			)
			warnings = append(warnings, warning)
		}
	}

	return warnings
}

// SchedulesOverlap checks if two schedules have overlapping namespace targets.
func SchedulesOverlap(a, b *lightsoutv1alpha1.LightsOutSchedule) bool {
	aNamespaces := make(map[string]bool)
	for _, ns := range a.Spec.Namespaces {
		aNamespaces[ns] = true
	}
	for _, ns := range b.Spec.Namespaces {
		if aNamespaces[ns] {
			return true
		}
	}

	// Check if both have namespace selectors (potential overlap)
	// This is a conservative check - if both use selectors, they might overlap
	if a.Spec.NamespaceSelector != nil && b.Spec.NamespaceSelector != nil {
		// If selectors are identical, they definitely overlap
		if LabelSelectorsEqual(a.Spec.NamespaceSelector, b.Spec.NamespaceSelector) {
			return true
		}
		// If one selector matches everything (empty), it overlaps with any other selector
		if IsEmptyLabelSelector(a.Spec.NamespaceSelector) || IsEmptyLabelSelector(b.Spec.NamespaceSelector) {
			return true
		}
		// Conservative: if both have non-empty selectors, warn about potential overlap
		// We can't evaluate selectors without listing namespaces, so we warn
		return true
	}

	// Check if one has explicit namespaces and the other has a catch-all selector
	if a.Spec.NamespaceSelector != nil && IsEmptyLabelSelector(a.Spec.NamespaceSelector) && len(b.Spec.Namespaces) > 0 {
		return true
	}
	if b.Spec.NamespaceSelector != nil && IsEmptyLabelSelector(b.Spec.NamespaceSelector) && len(a.Spec.Namespaces) > 0 {
		return true
	}

	return false
}

// LabelSelectorsEqual checks if two metav1.LabelSelector are identical.
func LabelSelectorsEqual(a, b *metav1.LabelSelector) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	// Compare MatchLabels
	if len(a.MatchLabels) != len(b.MatchLabels) {
		return false
	}
	for k, v := range a.MatchLabels {
		if b.MatchLabels[k] != v {
			return false
		}
	}
	// Compare MatchExpressions (order-independent Values comparison)
	if len(a.MatchExpressions) != len(b.MatchExpressions) {
		return false
	}
	for i := range a.MatchExpressions {
		if a.MatchExpressions[i].Key != b.MatchExpressions[i].Key ||
			a.MatchExpressions[i].Operator != b.MatchExpressions[i].Operator {
			return false
		}
		if len(a.MatchExpressions[i].Values) != len(b.MatchExpressions[i].Values) {
			return false
		}
		// Order-independent Values comparison
		aVals := make(map[string]struct{}, len(a.MatchExpressions[i].Values))
		for _, v := range a.MatchExpressions[i].Values {
			aVals[v] = struct{}{}
		}
		for _, v := range b.MatchExpressions[i].Values {
			if _, ok := aVals[v]; !ok {
				return false
			}
		}
	}
	return true
}

// IsEmptyLabelSelector checks if a selector matches everything (empty selector)
func IsEmptyLabelSelector(selector *metav1.LabelSelector) bool {
	if selector == nil {
		return true
	}
	return len(selector.MatchLabels) == 0 && len(selector.MatchExpressions) == 0
}

// ValidateScheduleCore validates the fields shared between LightsOutSchedule and
// LightsOutNamespaceSchedule (cron expressions, timezone, rate limits, ArgoCD and FluxCD config).
// It does NOT check namespace-selection fields, which are global-schedule-only concerns.
func ValidateScheduleCore(core *lightsoutv1alpha1.LightsOutScheduleCore) error {
	var allErrs field.ErrorList

	if err := validateCronExpression(core.Upscale); err != nil {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", "upscale"),
			core.Upscale,
			fmt.Sprintf("invalid cron expression: %v", err),
		))
	}

	if err := validateCronExpression(core.Downscale); err != nil {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", "downscale"),
			core.Downscale,
			fmt.Sprintf("invalid cron expression: %v", err),
		))
	}

	if core.Timezone != "" {
		if _, err := time.LoadLocation(core.Timezone); err != nil {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "timezone"),
				core.Timezone,
				"invalid IANA timezone",
			))
		}
	}

	allErrs = append(allErrs, validateDateRanges(core)...)
	allErrs = append(allErrs, ValidateRateLimit(core.UpscaleRateLimit, "upscaleRateLimit")...)
	allErrs = append(allErrs, ValidateRateLimit(core.DownscaleRateLimit, "downscaleRateLimit")...)

	// Validate ArgoCD and FluxCD config. Both carry the same two fields.
	if core.ArgoCD != nil {
		allErrs = append(allErrs, validateIntegration("argoCD", core.ArgoCD.Namespace, core.ArgoCD.WarmupTimeout)...)
	}
	if core.FluxCD != nil {
		allErrs = append(allErrs, validateIntegration("fluxCD", core.FluxCD.Namespace, core.FluxCD.WarmupTimeout)...)
	}

	allErrs = append(allErrs, ValidateCustomResources(core.CustomResources)...)

	if core.CustomResourceWarmupTimeout != nil && core.CustomResourceWarmupTimeout.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", "customResourceWarmupTimeout"),
			core.CustomResourceWarmupTimeout.Duration,
			"must be positive",
		))
	}

	if len(allErrs) == 0 {
		return nil
	}
	return allErrs.ToAggregate()
}

// ValidateScheduleSpec validates the LightsOutSchedule spec (global, cluster-scoped).
// It calls ValidateScheduleCore for shared fields and additionally enforces that at
// least one namespace-selection field (namespaceSelector or namespaces) is set.
func ValidateScheduleSpec(schedule *lightsoutv1alpha1.LightsOutSchedule) error {
	var allErrs field.ErrorList

	if err := ValidateScheduleCore(&schedule.Spec.LightsOutScheduleCore); err != nil {
		// err is an Aggregate — append each individual error so we can combine
		// with any additional errors below.
		if agg, ok := err.(interface{ Errors() []error }); ok {
			for _, e := range agg.Errors() {
				var fe *field.Error
				if errors.As(e, &fe) {
					allErrs = append(allErrs, fe)
				}
			}
		} else {
			// Fallback: wrap as a generic error on spec
			allErrs = append(allErrs, field.InternalError(field.NewPath("spec"), err))
		}
	}

	// Validate namespace selection - at least one must be specified (global-only requirement)
	if schedule.Spec.NamespaceSelector == nil && len(schedule.Spec.Namespaces) == 0 {
		allErrs = append(allErrs, field.Required(
			field.NewPath("spec"),
			"at least one of namespaceSelector or namespaces must be specified",
		))
	}

	if len(allErrs) == 0 {
		return nil
	}
	return allErrs.ToAggregate()
}

func validateCronExpression(expr string) error {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	_, err := parser.Parse(expr)
	return err
}

// ValidateCustomResources validates the custom resource entries of a schedule.
//
// The JSON Pointers are parsed here because the controller cannot report a bad one.
// It finds the mistake at the first upscale, in a log line, hours after the schedule
// was applied. The same goes for an entry that turns out to do nothing.
func ValidateCustomResources(customResources []lightsoutv1alpha1.CustomResourceConfig) field.ErrorList {
	var errs field.ErrorList

	for i := range customResources {
		cfg := &customResources[i]
		path := field.NewPath("spec", "customResources").Index(i)

		// Delete short-circuits the whole entry. Nothing is patched on the way down
		// and nothing is waited on on the way up, so either field is dead weight that
		// reads as if it still applies.
		if cfg.Delete {
			if len(cfg.SetFields) > 0 {
				errs = append(errs, field.Forbidden(
					path.Child("setFields"),
					"cannot be combined with delete: the resource is removed rather than patched",
				))
			}
			if len(cfg.ReadyWhen) > 0 {
				errs = append(errs, field.Forbidden(
					path.Child("readyWhen"),
					"cannot be combined with delete: a deleted resource is not waited on",
				))
			}
		} else if len(cfg.SetFields) == 0 {
			errs = append(errs, field.Required(
				path.Child("setFields"),
				"an entry must either set fields or set delete, otherwise it does nothing",
			))
		}

		for j := range cfg.SetFields {
			errs = append(errs, validatePointerAndValue(
				path.Child("setFields").Index(j),
				cfg.SetFields[j].Path,
				cfg.SetFields[j].Value.Raw,
			)...)
		}

		for j := range cfg.ReadyWhen {
			errs = append(errs, validatePointerAndValue(
				path.Child("readyWhen").Index(j),
				cfg.ReadyWhen[j].Path,
				cfg.ReadyWhen[j].Value.Raw,
			)...)
		}
	}

	return errs
}

// validatePointerAndValue checks the path and value shared by FieldPatch and FieldMatch.
func validatePointerAndValue(path *field.Path, pointer string, raw []byte) field.ErrorList {
	var errs field.ErrorList

	if _, err := jsonpointer.Parse(pointer); err != nil {
		errs = append(errs, field.Invalid(path.Child("path"), pointer, err.Error()))
	}
	if len(raw) == 0 {
		errs = append(errs, field.Required(path.Child("value"), "must be set"))
	}

	return errs
}

// ValidateRateLimit validates a RateLimitConfig.
func ValidateRateLimit(rateLimit *lightsoutv1alpha1.RateLimitConfig, fieldPath string) field.ErrorList {
	var errs field.ErrorList
	if rateLimit == nil {
		return errs
	}

	if rateLimit.BatchSize != nil && *rateLimit.BatchSize <= 0 {
		errs = append(errs, field.Invalid(
			field.NewPath("spec", fieldPath, "batchSize"),
			*rateLimit.BatchSize,
			"must be greater than 0",
		))
	}

	if rateLimit.DelayBetweenBatches != nil && rateLimit.DelayBetweenBatches.Duration < 0 {
		errs = append(errs, field.Invalid(
			field.NewPath("spec", fieldPath, "delayBetweenBatches"),
			rateLimit.DelayBetweenBatches.Duration,
			"must be non-negative",
		))
	}

	return errs
}

// validateIntegration checks the namespace and warmupTimeout fields that the ArgoCD and
// FluxCD configs share. An empty namespace is valid: the CRD default fills it in.
func validateIntegration(fieldName, namespace string, warmupTimeout *metav1.Duration) field.ErrorList {
	var allErrs field.ErrorList
	if namespace != "" {
		if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", fieldName, "namespace"),
				namespace,
				fmt.Sprintf("invalid namespace name: %s", strings.Join(errs, ", ")),
			))
		}
	}
	if warmupTimeout != nil && warmupTimeout.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", fieldName, "warmupTimeout"),
			warmupTimeout.Duration,
			"must be positive",
		))
	}
	return allErrs
}
