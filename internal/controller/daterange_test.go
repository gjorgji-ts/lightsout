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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state. The
// cron alone is up from 07:17 to 19:17.
const (
	dateRangeUpscale   = "17 7 * * *"
	dateRangeDownscale = "17 19 * * *"
)

// dateRangeNow is inside the cron up window.
var dateRangeNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func ranges(r ...lightsoutv1alpha1.DateRange) []lightsoutv1alpha1.DateRange { return r }

func dr(name, from, to string) lightsoutv1alpha1.DateRange {
	return lightsoutv1alpha1.DateRange{Name: name, From: from, To: to}
}

func utc(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC)
}

func TestSchedulePeriod_DateRanges(t *testing.T) {
	tests := []struct {
		name          string
		timezone      string
		lightsOff     []lightsoutv1alpha1.DateRange
		lightsOn      []lightsoutv1alpha1.DateRange
		wantState     string
		wantRange     string
		wantUpscale   time.Time
		wantDownscale time.Time
	}{
		{
			name:          "no ranges keeps cron period",
			wantState:     stateUp,
			wantUpscale:   utc(14, 7, 17),
			wantDownscale: utc(13, 19, 17),
		},
		{
			name:          "inside lightsOff",
			lightsOff:     ranges(dr("holiday", "2026-12-13T00:00:00", "2026-12-15T00:00:00")),
			wantState:     stateDown,
			wantRange:     "lightsOff/holiday",
			wantUpscale:   utc(15, 7, 17),
			wantDownscale: utc(15, 19, 17),
		},
		{
			name:          "lightsOn wins over lightsOff",
			lightsOff:     ranges(dr("holiday", "2026-12-13T00:00:00", "2026-12-15T00:00:00")),
			lightsOn:      ranges(dr("hotfix", "2026-12-13T10:00:00", "2026-12-13T14:00:00")),
			wantState:     stateUp,
			wantRange:     "lightsOn/hotfix",
			wantUpscale:   utc(15, 7, 17),
			wantDownscale: utc(13, 14, 0),
		},
		{
			name:          "lightsOff later today brings downscale forward",
			lightsOff:     ranges(dr("early", "2026-12-13T15:00:00", "2026-12-14T00:00:00")),
			wantState:     stateUp,
			wantUpscale:   utc(14, 7, 17),
			wantDownscale: utc(13, 15, 0),
		},
		{
			name: "back-to-back ranges have no transition between them",
			lightsOff: ranges(
				dr("first", "2026-12-13T11:00:00", "2026-12-13T13:00:00"),
				dr("second", "2026-12-13T13:00:00", "2026-12-13T15:00:00"),
			),
			wantState:     stateDown,
			wantRange:     "lightsOff/first",
			wantUpscale:   utc(13, 15, 0),
			wantDownscale: utc(13, 19, 17),
		},
		{
			name:          "range end is not part of the range",
			lightsOff:     ranges(dr("morning", "2026-12-13T10:00:00", "2026-12-13T12:00:00")),
			wantState:     stateUp,
			wantUpscale:   utc(14, 7, 17),
			wantDownscale: utc(13, 19, 17),
		},
		{
			// 12:30 to 14:00 in Skopje is 11:30 to 13:00 UTC. Read as UTC, it would not cover now.
			name:          "range times are in spec.timezone",
			timezone:      "Europe/Skopje",
			lightsOff:     ranges(dr("lunch", "2026-12-13T12:30:00", "2026-12-13T14:00:00")),
			wantState:     stateDown,
			wantRange:     "lightsOff/lunch",
			wantUpscale:   utc(13, 13, 0),
			wantDownscale: utc(13, 18, 17),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Same crons in every case, with a timezone in some: clear cache so no case reads another's result.
			ClearPeriodCache()
			tz := tt.timezone
			if tz == "" {
				tz = constants.DefaultTimezone
			}
			core := &lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale: dateRangeUpscale, Downscale: dateRangeDownscale, Timezone: tz,
				LightsOff: tt.lightsOff, LightsOn: tt.lightsOn,
			}
			got, err := schedulePeriod(core, tz, dateRangeNow)
			if err != nil {
				t.Fatalf("schedulePeriod() returned error: %v", err)
			}
			if got.State != tt.wantState || got.DateRange != tt.wantRange {
				t.Errorf("schedulePeriod() state = %s %q, want %s %q", got.State, got.DateRange, tt.wantState, tt.wantRange)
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

func TestSchedulePeriod_KeepsCacheClean(t *testing.T) {
	ClearPeriodCache()
	core := &lightsoutv1alpha1.LightsOutScheduleCore{
		Upscale: dateRangeUpscale, Downscale: dateRangeDownscale, Timezone: "UTC",
		LightsOff: ranges(dr("holiday", "2026-12-13T00:00:00", "2026-12-15T00:00:00")),
	}
	if _, err := schedulePeriod(core, "UTC", dateRangeNow); err != nil {
		t.Fatalf("schedulePeriod() returned error: %v", err)
	}
	base, err := CalculatePeriod(dateRangeUpscale, dateRangeDownscale, "UTC", dateRangeNow)
	if err != nil {
		t.Fatalf("CalculatePeriod() returned error: %v", err)
	}
	if base.State != stateUp || base.DateRange != "" {
		t.Errorf("CalculatePeriod() after schedulePeriod() = %s %q, want cron state Up", base.State, base.DateRange)
	}
}

func TestSchedulePeriod_InvalidRange(t *testing.T) {
	ClearPeriodCache()
	core := &lightsoutv1alpha1.LightsOutScheduleCore{
		Upscale: dateRangeUpscale, Downscale: dateRangeDownscale,
		LightsOn: ranges(dr("back", "2026-12-14T00:00:00", "2026-12-13T00:00:00")),
	}
	if _, err := schedulePeriod(core, "UTC", dateRangeNow); err == nil {
		t.Error("schedulePeriod() with to before from returned nil error, want error")
	}
}

func dateRangeObjects(ns string) []client.Object {
	return []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
	}
}

var dateRangeCore = lightsoutv1alpha1.LightsOutScheduleCore{
	Upscale:   dateRangeUpscale,
	Downscale: dateRangeDownscale,
	LightsOff: ranges(dr("holiday", "2026-12-13T00:00:00", "2026-12-15T00:00:00")),
}

func TestReconcile_LightsOff(t *testing.T) {
	ClearPeriodCache()
	const sched = "date-range-cluster"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: dateRangeCore,
			Namespaces:            []string{"dev"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(dateRangeObjects("dev"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return dateRangeNow }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("Reconcile() returned error: %v", err)
	}
	if got := replicasOf(t, c, "dev", "app"); got != 0 {
		t.Errorf("replicas = %d, want 0 inside lightsOff", got)
	}
	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.State != lightsoutv1alpha1.ScheduleStateDown {
		t.Errorf("status.state = %s, want Down", got.Status.State)
	}
	if got.Status.NextUpscaleTime == nil || !got.Status.NextUpscaleTime.Time.Equal(utc(15, 7, 17)) {
		t.Errorf("status.nextUpscaleTime = %v, want %v", got.Status.NextUpscaleTime, utc(15, 7, 17))
	}
}

func TestNamespaceScheduleReconcile_LightsOff(t *testing.T) {
	ClearPeriodCache()
	const sched = "date-range-ns"
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Namespace: "team", Finalizers: []string{constants.FinalizerName}},
		Spec:       lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{LightsOutScheduleCore: dateRangeCore},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(dateRangeObjects("team"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return dateRangeNow }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "team", Name: sched}}); err != nil {
		t.Fatalf("Reconcile() returned error: %v", err)
	}
	if got := replicasOf(t, c, "team", "app"); got != 0 {
		t.Errorf("replicas = %d, want 0 inside lightsOff", got)
	}
}
