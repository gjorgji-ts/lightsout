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
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state.
var (
	weekdayShift  = lightsoutv1alpha1.Shift{Name: "weekdays", Upscale: "3 8 * * 1-5", Downscale: "3 20 * * 1-5"}
	saturdayShift = lightsoutv1alpha1.Shift{Name: "saturday", Upscale: "3 10 * * 6", Downscale: "3 14 * * 6"}
	fridayLate    = lightsoutv1alpha1.Shift{Name: "friday-late", Upscale: "3 18 * * 5", Downscale: "3 23 * * 5"}
)

func shifts(s ...lightsoutv1alpha1.Shift) []lightsoutv1alpha1.Shift { return s }

func TestSchedulePeriod_Shifts(t *testing.T) {
	// 2026-12-11 is a Friday and 2026-12-12 is a Saturday.
	tests := []struct {
		name          string
		shifts        []lightsoutv1alpha1.Shift
		lightsOff     []lightsoutv1alpha1.DateRange
		now           time.Time
		wantState     string
		wantShift     string
		wantRange     string
		wantUpscale   time.Time
		wantDownscale time.Time
	}{
		{
			name:          "inside weekday shift",
			shifts:        shifts(weekdayShift, saturdayShift),
			now:           utc(11, 12, 0),
			wantState:     stateUp,
			wantShift:     "weekdays",
			wantUpscale:   utc(12, 10, 3),
			wantDownscale: utc(11, 20, 3),
		},
		{
			name:          "inside saturday shift",
			shifts:        shifts(weekdayShift, saturdayShift),
			now:           utc(12, 12, 0),
			wantState:     stateUp,
			wantShift:     "saturday",
			wantUpscale:   utc(14, 8, 3),
			wantDownscale: utc(12, 14, 3),
		},
		{
			name:          "between shifts",
			shifts:        shifts(weekdayShift, saturdayShift),
			now:           utc(12, 15, 0),
			wantState:     stateDown,
			wantUpscale:   utc(14, 8, 3),
			wantDownscale: utc(14, 20, 3),
		},
		{
			name:          "overlapping shifts stay up until the last one ends",
			shifts:        shifts(weekdayShift, fridayLate),
			now:           utc(11, 12, 0),
			wantState:     stateUp,
			wantShift:     "weekdays",
			wantUpscale:   utc(14, 8, 3),
			wantDownscale: utc(11, 23, 3),
		},
		{
			name:          "lightsOff wins over a shift",
			shifts:        shifts(weekdayShift, saturdayShift),
			lightsOff:     ranges(dr("holiday", "2026-12-12T00:00:00", "2026-12-13T00:00:00")),
			now:           utc(12, 12, 0),
			wantState:     stateDown,
			wantRange:     "lightsOff/holiday",
			wantUpscale:   utc(14, 8, 3),
			wantDownscale: utc(14, 20, 3),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Same crons in several cases at different times: clear cache so no case reads another's result.
			ClearPeriodCache()
			core := &lightsoutv1alpha1.LightsOutScheduleCore{Shifts: tt.shifts, LightsOff: tt.lightsOff}
			got, err := schedulePeriod(core, "UTC", tt.now)
			if err != nil {
				t.Fatalf("schedulePeriod() returned error: %v", err)
			}
			if got.State != tt.wantState || got.Shift != tt.wantShift || got.DateRange != tt.wantRange {
				t.Errorf("schedulePeriod() = %s shift %q range %q, want %s shift %q range %q",
					got.State, got.Shift, got.DateRange, tt.wantState, tt.wantShift, tt.wantRange)
			}
			if !got.NextUpscale.Equal(tt.wantUpscale) {
				t.Errorf("schedulePeriod() NextUpscale = %v, want %v", got.NextUpscale.UTC(), tt.wantUpscale)
			}
			if !got.NextDownscale.Equal(tt.wantDownscale) {
				t.Errorf("schedulePeriod() NextDownscale = %v, want %v", got.NextDownscale.UTC(), tt.wantDownscale)
			}
		})
	}
}

func TestSchedulePeriod_CronPairRules(t *testing.T) {
	tests := []struct {
		name string
		core lightsoutv1alpha1.LightsOutScheduleCore
	}{
		{name: "top-level pair and shifts", core: lightsoutv1alpha1.LightsOutScheduleCore{
			Upscale: weekdayShift.Upscale, Downscale: weekdayShift.Downscale, Shifts: shifts(saturdayShift),
		}},
		{name: "neither", core: lightsoutv1alpha1.LightsOutScheduleCore{}},
		{name: "upscale only", core: lightsoutv1alpha1.LightsOutScheduleCore{Upscale: weekdayShift.Upscale}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := schedulePeriod(&tt.core, "UTC", utc(11, 12, 0)); err == nil {
				t.Error("schedulePeriod() returned nil error, want error")
			}
		})
	}
}

func berlin(t *testing.T, month time.Month, day, hour, minute int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load Europe/Berlin: %v", err)
	}
	return time.Date(2027, month, day, hour, minute, 0, 0, loc)
}

// In Europe/Berlin, 2027-03-28 skips 02:00 to 03:00 and 2027-10-31 repeats 02:00 to 03:00.
func TestWallSchedule_DST(t *testing.T) {
	springEnd := berlin(t, time.March, 28, 3, 0)
	// 02:30 on the repeated day is ambiguous. Go picks the second pass, 01:30 UTC.
	fallSecond := time.Date(2027, 10, 31, 1, 30, 0, 0, time.UTC)
	tests := []struct {
		name  string
		cron  string
		from  time.Time
		wants []time.Time
	}{
		{
			name:  "fire in skipped hour moves to its end",
			cron:  "30 2 * * *",
			from:  berlin(t, time.March, 27, 12, 0),
			wants: []time.Time{springEnd, berlin(t, time.March, 29, 2, 30)},
		},
		{
			name:  "fire after skipped hour keeps its time and order",
			cron:  "15 3 * * *",
			from:  berlin(t, time.March, 27, 12, 0),
			wants: []time.Time{berlin(t, time.March, 28, 3, 15)},
		},
		{
			name:  "fire in repeated hour fires once",
			cron:  "30 2 * * *",
			from:  berlin(t, time.October, 30, 12, 0),
			wants: []time.Time{fallSecond, berlin(t, time.November, 1, 2, 30)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := parseSchedule(tt.cron, tt.from.Location())
			if err != nil {
				t.Fatalf("parseSchedule(%q) returned error: %v", tt.cron, err)
			}
			at := tt.from
			for i, want := range tt.wants {
				at = sched.Next(at)
				if !at.Equal(want) {
					t.Errorf("fire %d of %q = %v, want %v", i+1, tt.cron, at, want)
				}
			}
		})
	}
}

func TestCalculatePeriod_DST(t *testing.T) {
	tests := []struct {
		name      string
		upscale   string
		downscale string
		now       time.Time
		want      string
	}{
		{
			// robfig/cron alone skips the downscale that day and stays up.
			name:      "downscale in skipped hour still fires",
			upscale:   "41 7 * * *",
			downscale: "30 2 * * *",
			now:       berlin(t, time.March, 28, 4, 0),
			want:      stateDown,
		},
		{
			// 02:45 in the first pass is 00:45 UTC. The upscale fires only in the second pass.
			name:      "first pass of repeated hour is before the fire",
			upscale:   "30 2 * * *",
			downscale: "41 22 * * *",
			now:       time.Date(2027, 10, 31, 0, 45, 0, 0, time.UTC),
			want:      stateDown,
		},
		{
			name:      "second pass of repeated hour is after the fire",
			upscale:   "30 2 * * *",
			downscale: "41 22 * * *",
			now:       time.Date(2027, 10, 31, 1, 45, 0, 0, time.UTC),
			want:      stateUp,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ClearPeriodCache()
			got, err := CalculatePeriod(tt.upscale, tt.downscale, "Europe/Berlin", tt.now)
			if err != nil {
				t.Fatalf("CalculatePeriod() returned error: %v", err)
			}
			if got.State != tt.want {
				t.Errorf("CalculatePeriod() state = %s, want %s", got.State, tt.want)
			}
		})
	}
}

func TestParseSchedule_CronTZKeepsOwnLocation(t *testing.T) {
	sched, err := parseSchedule("CRON_TZ=UTC 0 3 * * *", time.UTC)
	if err != nil {
		t.Fatalf("parseSchedule() returned error: %v", err)
	}
	if _, ok := sched.(wallSchedule); ok {
		t.Error("parseSchedule() with CRON_TZ returned wallSchedule, want robfig schedule")
	}
}

// shiftNow is 15:00 on a Saturday, after the saturday shift ends.
var shiftNow = utc(12, 15, 0)

func TestReconcile_Shifts(t *testing.T) {
	ClearPeriodCache()
	const sched = "shift-cluster"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{Shifts: shifts(weekdayShift, saturdayShift)},
			Namespaces:            []string{"dev"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(dateRangeObjects("dev"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return shiftNow }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("Reconcile() returned error: %v", err)
	}
	if got := replicasOf(t, c, "dev", "app"); got != 0 {
		t.Errorf("replicas = %d, want 0 between shifts", got)
	}
	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.NextUpscaleTime == nil || !got.Status.NextUpscaleTime.Time.Equal(utc(14, 8, 3)) {
		t.Errorf("status.nextUpscaleTime = %v, want %v", got.Status.NextUpscaleTime, utc(14, 8, 3))
	}
}

func TestNamespaceScheduleReconcile_Shifts(t *testing.T) {
	ClearPeriodCache()
	const sched = "shift-ns"
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Namespace: "team", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{Shifts: shifts(weekdayShift, saturdayShift)},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(dateRangeObjects("team"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return shiftNow }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "team", Name: sched}}); err != nil {
		t.Fatalf("Reconcile() returned error: %v", err)
	}
	if got := replicasOf(t, c, "team", "app"); got != 0 {
		t.Errorf("replicas = %d, want 0 between shifts", got)
	}
}
