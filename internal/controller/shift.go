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
	"errors"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
)

// window is one upscale and downscale pair: a shift, or the top-level pair.
type window struct {
	name             string // shift name, empty for the top-level pair
	up, down         cron.Schedule
	state            string // cron state at the walk point
	nextUp, nextDown time.Time
}

// advance moves w past its fires at t. Same tie rule as CalculatePeriod: both
// crons at one time means Down.
func (w *window) advance(t time.Time) {
	switch {
	case t.Equal(w.nextDown):
		w.state = stateDown
	case t.Equal(w.nextUp):
		w.state = stateUp
	}
	if t.Equal(w.nextUp) {
		w.nextUp = w.up.Next(t)
	}
	if t.Equal(w.nextDown) {
		w.nextDown = w.down.Next(t)
	}
}

// cronPairs returns spec.shifts, or the top-level pair as one unnamed shift. The
// webhook rejects a spec with both or neither. This check covers a cluster without
// the webhook.
func cronPairs(core *lightsoutv1alpha1.LightsOutScheduleCore) ([]lightsoutv1alpha1.Shift, error) {
	hasPair := core.Upscale != "" || core.Downscale != ""
	switch {
	case hasPair && len(core.Shifts) > 0:
		return nil, errors.New("invalid schedule: set upscale and downscale or shifts, not both")
	case len(core.Shifts) > 0:
		return core.Shifts, nil
	case core.Upscale == "" || core.Downscale == "":
		return nil, errors.New("invalid schedule: set both upscale and downscale, or set shifts")
	}
	return []lightsoutv1alpha1.Shift{{Upscale: core.Upscale, Downscale: core.Downscale}}, nil
}

// schedulePeriod returns the period of core at now. The schedule is up when at least
// one shift is up. spec.lightsOn and spec.lightsOff go on top of that state.
func schedulePeriod(core *lightsoutv1alpha1.LightsOutScheduleCore, timezone string, now time.Time) (*PeriodResult, error) {
	pairs, err := cronPairs(core)
	if err != nil {
		return nil, err
	}
	if len(core.Shifts) == 0 && len(core.LightsOff) == 0 && len(core.LightsOn) == 0 {
		return CalculatePeriod(core.Upscale, core.Downscale, timezone, now)
	}

	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", timezone, err)
	}
	windows := make([]window, 0, len(pairs))
	for _, p := range pairs {
		base, err := CalculatePeriod(p.Upscale, p.Downscale, timezone, now)
		if err != nil {
			if p.Name != "" {
				return nil, fmt.Errorf("shift %q: %w", p.Name, err)
			}
			return nil, err
		}
		// CalculatePeriod parsed both crons already, so these cannot fail.
		up, _ := parseSchedule(p.Upscale, loc)
		down, _ := parseSchedule(p.Downscale, loc)
		windows = append(windows, window{name: p.Name, up: up, down: down, state: base.State})
	}
	on, err := parseDateRanges("lightsOn", core.LightsOn, loc)
	if err != nil {
		return nil, err
	}
	off, err := parseDateRanges("lightsOff", core.LightsOff, loc)
	if err != nil {
		return nil, err
	}
	return walkPeriod(windows, on, off, now.In(loc)), nil
}

// walkPeriod returns the period at now and the next transitions.
//
// The next transitions come from a forward walk over cron fires and range edges. The
// state can change only at those points. Never call CalculatePeriod at a future time
// for this: its cache key has no time, so the future result would replace the current one.
func walkPeriod(windows []window, on, off []timeRange, now time.Time) *PeriodResult {
	result := &PeriodResult{}
	cronState, shift := unionState(windows)
	result.State, result.DateRange = rangeState(on, off, cronState, now)
	if result.DateRange == "" {
		result.Shift = shift
	}

	for i := range windows {
		windows[i].nextUp, windows[i].nextDown = windows[i].up.Next(now), windows[i].down.Next(now)
	}
	state, t := result.State, now
	for range maxPeriodSteps {
		next := nextRangeEdge(on, off, t)
		for i := range windows {
			next = earliest(next, windows[i].nextUp, windows[i].nextDown)
		}
		if next.IsZero() {
			break
		}
		t = next
		for i := range windows {
			windows[i].advance(t)
		}

		cs, _ := unionState(windows)
		s, _ := rangeState(on, off, cs, t)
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
			return result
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
	return result
}

// unionState returns Up and the name of the first up window when at least one
// window is up. Otherwise it returns Down and "".
func unionState(windows []window) (string, string) {
	for _, w := range windows {
		if w.state == stateUp {
			return stateUp, w.name
		}
	}
	return stateDown, ""
}
