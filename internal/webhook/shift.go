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
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation/field"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
)

// validateCrons checks that core sets the top-level upscale and downscale pair or
// spec.shifts, but not both, and that every cron expression parses.
func validateCrons(core *lightsoutv1alpha1.LightsOutScheduleCore) field.ErrorList {
	spec := field.NewPath("spec")
	hasPair := core.Upscale != "" || core.Downscale != ""
	if hasPair && len(core.Shifts) > 0 {
		return field.ErrorList{field.Forbidden(spec.Child("shifts"), "set upscale and downscale or shifts, not both")}
	}
	if len(core.Shifts) > 0 {
		var errs field.ErrorList
		for i, s := range core.Shifts {
			errs = append(errs, validateCronPair(spec.Child("shifts").Index(i), s.Upscale, s.Downscale)...)
		}
		return errs
	}
	if !hasPair {
		return field.ErrorList{field.Required(spec.Child("upscale"), "set upscale and downscale, or set shifts")}
	}
	return validateCronPair(spec, core.Upscale, core.Downscale)
}

// validateCronPair returns an error for each of upscale and downscale that is empty
// or does not parse. path is the parent of the two fields.
func validateCronPair(path *field.Path, upscale, downscale string) field.ErrorList {
	var errs field.ErrorList
	for _, c := range []struct{ name, expr string }{{"upscale", upscale}, {"downscale", downscale}} {
		if c.expr == "" {
			errs = append(errs, field.Required(path.Child(c.name), "set it together with the other cron expression"))
			continue
		}
		if err := validateCronExpression(c.expr); err != nil {
			errs = append(errs, field.Invalid(path.Child(c.name), c.expr, fmt.Sprintf("invalid cron expression: %v", err)))
		}
	}
	return errs
}
