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

	"github.com/robfig/cron/v3"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

const (
	stateUp   = string(lightsoutv1alpha1.ScheduleStateUp)
	stateDown = string(lightsoutv1alpha1.ScheduleStateDown)

	// maxDateRangeSteps bounds the walk to the next transitions. A minute cron needs one
	// step per fire, so this covers about a week of it.
	maxDateRangeSteps = 10000
)

// timeRange is a parsed DateRange. It contains from and ends just before to.
type timeRange struct {
	name     string
	from, to time.Time
}

// schedulePeriod returns the period of core at now. It takes the cron period from
// CalculatePeriod and puts spec.lightsOn and spec.lightsOff on top of it.
func schedulePeriod(core *lightsoutv1alpha1.LightsOutScheduleCore, timezone string, now time.Time) (*PeriodResult, error) {
	base, err := CalculatePeriod(core.Upscale, core.Downscale, timezone, now)
	if err != nil {
		return nil, err
	}
	if len(core.LightsOff) == 0 && len(core.LightsOn) == 0 {
		return base, nil
	}

	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", timezone, err)
	}
	on, err := parseDateRanges("lightsOn", core.LightsOn, loc)
	if err != nil {
		return nil, err
	}
	off, err := parseDateRanges("lightsOff", core.LightsOff, loc)
	if err != nil {
		return nil, err
	}
	// CalculatePeriod parsed both crons already, so these cannot fail.
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	upSched, _ := parser.Parse(core.Upscale)
	downSched, _ := parser.Parse(core.Downscale)

	return overlayDateRanges(base, upSched, downSched, on, off, now.In(loc)), nil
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

// overlayDateRanges returns a copy of base with the ranges applied. base comes from the
// period cache, so it must not change.
//
// The next transitions come from a forward walk over cron fires and range edges. The
// state can change only at those points. Never call CalculatePeriod at a future time
// for this: its cache key has no time, so the future result would replace the current one.
func overlayDateRanges(base *PeriodResult, upSched, downSched cron.Schedule, on, off []timeRange, now time.Time) *PeriodResult {
	result := *base
	result.State, result.DateRange = rangeState(on, off, base.State, now)
	result.NextUpscale, result.NextDownscale = time.Time{}, time.Time{}

	cronState, state, t := base.State, result.State, now
	nextUp, nextDown := upSched.Next(now), downSched.Next(now)
	for range maxDateRangeSteps {
		next := earliest(nextUp, nextDown, nextRangeEdge(on, off, t))
		if next.IsZero() {
			break
		}
		t = next
		// Same tie rule as CalculatePeriod: both crons at one time means Down.
		switch {
		case t.Equal(nextDown):
			cronState = stateDown
		case t.Equal(nextUp):
			cronState = stateUp
		}
		if t.Equal(nextUp) {
			nextUp = upSched.Next(t)
		}
		if t.Equal(nextDown) {
			nextDown = downSched.Next(t)
		}

		s, _ := rangeState(on, off, cronState, t)
		if s == state {
			continue
		}
		state = s
		if s == stateUp && result.NextUpscale.IsZero() {
			result.NextUpscale = t
		}
		if s == stateDown && result.NextDownscale.IsZero() {
			result.NextDownscale = t
		}
		if !result.NextUpscale.IsZero() && !result.NextDownscale.IsZero() {
			return &result
		}
	}

	// Step cap hit: use last walked point. It is before the real transition, so the
	// schedule reconciles early, never late.
	if result.NextUpscale.IsZero() {
		result.NextUpscale = t
	}
	if result.NextDownscale.IsZero() {
		result.NextDownscale = t
	}
	return &result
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
