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

package controller

import (
	"fmt"
	"time"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

const (
	stateUp   = string(lightsoutv1alpha1.ScheduleStateUp)
	stateDown = string(lightsoutv1alpha1.ScheduleStateDown)

	// maxPeriodSteps bounds the walk to the next transitions. A minute cron needs one
	// step per fire, so this covers about a week of it.
	maxPeriodSteps = 10000
)

// timeRange is a parsed DateRange. It contains from and ends just before to.
type timeRange struct {
	name     string
	from, to time.Time
}

// parseDateRanges reads each range in loc. field names the spec list in errors.
func parseDateRanges(field string, ranges []lightsoutv1alpha1.DateRange, loc *time.Location) ([]timeRange, error) {
	parsed := make([]timeRange, 0, len(ranges))
	for _, r := range ranges {
		from, err := time.ParseInLocation(constants.DateRangeLayout, r.From, loc)
		if err != nil {
			return nil, fmt.Errorf("invalid %s range %q: parsing from: %w", field, r.Name, err)
		}
		to, err := time.ParseInLocation(constants.DateRangeLayout, r.To, loc)
		if err != nil {
			return nil, fmt.Errorf("invalid %s range %q: parsing to: %w", field, r.Name, err)
		}
		if !to.After(from) {
			return nil, fmt.Errorf("invalid %s range %q: to %q is not after from %q", field, r.Name, r.To, r.From)
		}
		parsed = append(parsed, timeRange{name: r.Name, from: from, to: to})
	}
	return parsed, nil
}

// rangeState returns the state at t and the range that sets it, such as
// "lightsOff/new-year". Outside every range it returns cronState and "".
func rangeState(on, off []timeRange, cronState string, t time.Time) (string, string) {
	if name, ok := rangeAt(on, t); ok {
		return stateUp, "lightsOn/" + name
	}
	if name, ok := rangeAt(off, t); ok {
		return stateDown, "lightsOff/" + name
	}
	return cronState, ""
}

func rangeAt(ranges []timeRange, t time.Time) (string, bool) {
	for _, r := range ranges {
		if !t.Before(r.from) && t.Before(r.to) {
			return r.name, true
		}
	}
	return "", false
}

// nextRangeEdge returns the first range start or end after t, or the zero time.
func nextRangeEdge(on, off []timeRange, t time.Time) time.Time {
	var edge time.Time
	for _, ranges := range [][]timeRange{on, off} {
		for _, r := range ranges {
			for _, e := range []time.Time{r.from, r.to} {
				if e.After(t) {
					edge = earliest(edge, e)
				}
			}
		}
	}
	return edge
}

// earliest returns the earliest non-zero time, or the zero time. robfig/cron returns
// the zero time for a cron with no fire in the next five years.
func earliest(times ...time.Time) time.Time {
	var first time.Time
	for _, t := range times {
		if !t.IsZero() && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	return first
}
