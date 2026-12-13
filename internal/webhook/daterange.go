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
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

type parsedRange struct {
	list, name string
	from, to   time.Time
}

// parseDateRanges reads the ranges of one spec list in the schedule's timezone. It
// returns the valid ranges and an error for each range that does not parse, or
// whose to is not after its from.
func parseDateRanges(list string, ranges []lightsoutv1alpha1.DateRange, loc *time.Location) ([]parsedRange, field.ErrorList) {
	var parsed []parsedRange
	var errs field.ErrorList
	for i, r := range ranges {
		path := field.NewPath("spec", list).Index(i)
		from, err := time.ParseInLocation(constants.DateRangeLayout, r.From, loc)
		if err != nil {
			errs = append(errs, field.Invalid(path.Child("from"), r.From, "must have the form "+constants.DateRangeLayout))
			continue
		}
		to, err := time.ParseInLocation(constants.DateRangeLayout, r.To, loc)
		if err != nil {
			errs = append(errs, field.Invalid(path.Child("to"), r.To, "must have the form "+constants.DateRangeLayout))
			continue
		}
		if !to.After(from) {
			errs = append(errs, field.Invalid(path.Child("to"), r.To, "must be after from"))
			continue
		}
		parsed = append(parsed, parsedRange{list: list, name: r.Name, from: from, to: to})
	}
	return parsed, errs
}

// dateRangeLocation returns the schedule's timezone. It falls back to UTC for an
// invalid timezone, which ValidateScheduleCore reports on its own.
func dateRangeLocation(core *lightsoutv1alpha1.LightsOutScheduleCore) *time.Location {
	loc, err := time.LoadLocation(core.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// validateDateRanges returns an error for each spec.lightsOff and spec.lightsOn range
// that does not parse or that ends before it starts.
func validateDateRanges(core *lightsoutv1alpha1.LightsOutScheduleCore) field.ErrorList {
	loc := dateRangeLocation(core)
	_, offErrs := parseDateRanges("lightsOff", core.LightsOff, loc)
	_, onErrs := parseDateRanges("lightsOn", core.LightsOn, loc)
	return append(offErrs, onErrs...)
}

// dateRangeWarnings warns about date ranges that overlap and about ranges that ended
// before now. An ended range has no effect. It skips ranges that do not parse,
// because validation rejects them.
func dateRangeWarnings(core *lightsoutv1alpha1.LightsOutScheduleCore, now time.Time) admission.Warnings {
	loc := dateRangeLocation(core)
	off, _ := parseDateRanges("lightsOff", core.LightsOff, loc)
	on, _ := parseDateRanges("lightsOn", core.LightsOn, loc)
	all := slices.Concat(off, on)

	var warnings admission.Warnings
	for i, a := range all {
		if !a.to.After(now) {
			warnings = append(warnings, fmt.Sprintf("spec.%s range %q ended at %s and has no effect",
				a.list, a.name, a.to.Format(constants.DateRangeLayout)))
		}
		for _, b := range all[i+1:] {
			if !a.from.Before(b.to) || !b.from.Before(a.to) {
				continue
			}
			if a.list == b.list {
				warnings = append(warnings, fmt.Sprintf("spec.%s ranges %q and %q overlap", a.list, a.name, b.name))
				continue
			}
			// off comes first in all, so a is lightsOff and b is lightsOn.
			warnings = append(warnings, fmt.Sprintf(
				"spec.lightsOn range %q overlaps spec.lightsOff range %q. The schedule stays up in the overlap",
				b.name, a.name))
		}
	}
	return warnings
}
