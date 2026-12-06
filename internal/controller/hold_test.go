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
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state. The down
// and up tests use separate pairs for the same reason.
const (
	holdDownUpscale   = "25 6 * * *"
	holdDownDownscale = "25 18 * * *"
	holdUpUpscale     = "35 6 * * *"
	holdUpDownscale   = "35 18 * * *"
)

var (
	holdDownTime = time.Date(2026, 3, 10, 20, 0, 0, 0, time.UTC)
	holdUpTime   = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
)

func lightsOn(until time.Time) map[string]string {
	return map[string]string{constants.LightsOnUntilAnnotation: until.Format(time.RFC3339)}
}

func lightsOff(until time.Time) map[string]string {
	return map[string]string{constants.LightsOffUntilAnnotation: until.Format(time.RFC3339)}
}

func countEvents(rec *events.FakeRecorder, reason string) int {
	close(rec.Events)
	n := 0
	for e := range rec.Events {
		if strings.Contains(e, reason) {
			n++
		}
	}
	return n
}

func TestParseHold(t *testing.T) {
	now := holdDownTime
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)

	tests := []struct {
		name        string
		annotations map[string]string
		wantOK      bool
		wantUp      bool
		wantErr     bool
	}{
		{name: "no annotation", annotations: nil},
		{name: "lights on", annotations: map[string]string{constants.LightsOnUntilAnnotation: future}, wantOK: true, wantUp: true},
		{name: "lights off", annotations: map[string]string{constants.LightsOffUntilAnnotation: future}, wantOK: true},
		{name: "passed", annotations: map[string]string{constants.LightsOnUntilAnnotation: past}, wantErr: true},
		{name: "not RFC3339", annotations: map[string]string{constants.LightsOnUntilAnnotation: "tonight"}, wantErr: true},
		{name: "both set", annotations: map[string]string{
			constants.LightsOnUntilAnnotation:  future,
			constants.LightsOffUntilAnnotation: future,
		}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, ok, err := parseHold(tt.annotations, now)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseHold() error = %v, want error %v", err, tt.wantErr)
			}
			if ok != tt.wantOK {
				t.Fatalf("parseHold() ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && h.up != tt.wantUp {
				t.Errorf("parseHold() up = %v, want %v", h.up, tt.wantUp)
			}
		})
	}
}

func TestOverrideAnnotationsChanged(t *testing.T) {
	p := overrideAnnotationsChanged()
	plain := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "dev"}}
	held := plain.DeepCopy()
	held.Annotations = lightsOn(holdDownTime)
	rolled := plain.DeepCopy()
	rolled.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}

	if !p.Create(event.CreateEvent{Object: held}) {
		t.Error("Create() with a hold = false, want true")
	}
	if p.Create(event.CreateEvent{Object: plain}) {
		t.Error("Create() without an override = true, want false")
	}
	if !p.Update(event.UpdateEvent{ObjectOld: plain, ObjectNew: held}) {
		t.Error("Update() that adds a hold = false, want true")
	}
	if !p.Update(event.UpdateEvent{ObjectOld: held, ObjectNew: plain}) {
		t.Error("Update() that removes a hold = false, want true")
	}
	if p.Update(event.UpdateEvent{ObjectOld: plain, ObjectNew: rolled}) {
		t.Error("Update() for a rollout = true, want false")
	}
	if p.Delete(event.DeleteEvent{Object: held}) {
		t.Error("Delete() = true, want false")
	}
}

func TestScaleWorkloads_WorkloadHolds(t *testing.T) {
	const sched = "hold-sched"
	until := holdDownTime.Add(2 * time.Hour)
	alwaysOnAndOff := lightsOff(until)
	alwaysOnAndOff[constants.AlwaysOnAnnotation] = "true"

	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		// Scaled down earlier, then someone asked to keep it on: woken.
		&appsv1.Deployment{
			ObjectMeta: downUnder("late-worker", "ns1", sched, 3, lightsOn(until)),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		// Held off during a downscale: scaled down like the rest.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "ns1", Annotations: lightsOff(until)},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
		// Hold has passed: follows the schedule, with a warning.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stale", Namespace: "ns1", Annotations: lightsOn(holdDownTime.Add(-time.Hour))},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
		// Always-on wins over a hold.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "ns1", Annotations: alwaysOnAndOff},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
	).Build()

	rec := events.NewFakeRecorder(20)
	r := &LightsOutScheduleReconciler{Client: c, Recorder: rec}
	schedule := &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: sched}}

	result, err := r.scaleWorkloads(context.Background(), schedule, []string{"ns1"}, false, nil, nil, holdDownTime)
	if err != nil {
		t.Fatalf("scaleWorkloads() error: %v", err)
	}

	for name, want := range map[string]int32{"late-worker": 3, "batch": 0, "stale": 0, "pinned": 2} {
		if got := replicasOf(t, c, "ns1", name); got != want {
			t.Errorf("%s replicas = %d, want %d", name, got, want)
		}
	}
	if len(result.overrides) != 2 {
		t.Fatalf("overrides = %+v, want late-worker and batch", result.overrides)
	}
	for _, o := range result.overrides {
		wantMode := lightsoutv1alpha1.OverrideModeLightsOff
		if o.Name == "late-worker" {
			wantMode = lightsoutv1alpha1.OverrideModeLightsOn
		}
		if o.Mode != wantMode || !o.Until.Time.Equal(until) {
			t.Errorf("override %+v, want mode %s until %s", o, wantMode, until)
		}
	}
	if result.stats.DeploymentsManaged != 1 {
		t.Errorf("DeploymentsManaged = %d, want 1: held workloads are not managed", result.stats.DeploymentsManaged)
	}
	if got := countEvents(rec, constants.EventReasonOverrideIgnored); got != 1 {
		t.Errorf("OverrideIgnored events = %d, want 1 (stale)", got)
	}
}

func TestScaleWorkloads_LightsOffDuringUpscale(t *testing.T) {
	const sched = "hold-up-sched"
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "ns1", Annotations: lightsOff(holdUpTime.Add(time.Hour))},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
	).Build()
	r := &LightsOutScheduleReconciler{Client: c}
	schedule := &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: sched}}

	if _, err := r.scaleWorkloads(context.Background(), schedule, []string{"ns1"}, true, nil, nil, holdUpTime); err != nil {
		t.Fatalf("scaleWorkloads() error: %v", err)
	}
	if got := replicasOf(t, c, "ns1", "batch"); got != 0 {
		t.Errorf("batch replicas = %d, want 0 (held off during an upscale)", got)
	}
}

func TestReconcile_NamespaceLightsOn(t *testing.T) {
	const sched = "hold-cluster"
	until := holdDownTime.Add(2 * time.Hour)
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{Upscale: holdDownUpscale, Downscale: holdDownDownscale},
			Namespaces:            []string{"dev", "qa"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev", Annotations: lightsOn(until)}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "qa"}},
		&appsv1.Deployment{
			ObjectMeta: downUnder("api", "dev", sched, 3, nil),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "qa"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return holdDownTime }}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}})
	if err != nil {
		t.Fatalf("Reconcile() error: %v", err)
	}

	if got := replicasOf(t, c, "dev", "api"); got != 3 {
		t.Errorf("dev/api replicas = %d, want 3 (woken by the hold)", got)
	}
	if got := replicasOf(t, c, "qa", "api"); got != 0 {
		t.Errorf("qa/api replicas = %d, want 0", got)
	}
	// qa just went down, so the termination check requeues sooner than the hold end.
	if limit := until.Sub(holdDownTime); res.RequeueAfter > limit {
		t.Errorf("Reconcile() RequeueAfter = %s, want at most %s (the hold end)", res.RequeueAfter, limit)
	}

	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if fmt.Sprint(got.Status.Namespaces) != "[dev qa]" {
		t.Errorf("status.namespaces = %v, want [dev qa]: the watch map needs held namespaces", got.Status.Namespaces)
	}
	want := lightsoutv1alpha1.Override{Kind: "Namespace", Name: "dev", Mode: lightsoutv1alpha1.OverrideModeLightsOn}
	if len(got.Status.Overrides) != 1 || got.Status.Overrides[0].Name != want.Name ||
		got.Status.Overrides[0].Mode != want.Mode || !got.Status.Overrides[0].Until.Time.Equal(until) {
		t.Errorf("status.overrides = %+v, want [%+v until %s]", got.Status.Overrides, want, until)
	}
}

func TestReconcile_NamespaceLightsOff(t *testing.T) {
	const sched = "hold-cluster-off"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{Upscale: holdUpUpscale, Downscale: holdUpDownscale},
			Namespaces:            []string{"dev"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev", Annotations: lightsOff(holdUpTime.Add(time.Hour))}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "dev"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return holdUpTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("Reconcile() error: %v", err)
	}
	if got := replicasOf(t, c, "dev", "api"); got != 0 {
		t.Errorf("dev/api replicas = %d, want 0 (held off during the up period)", got)
	}
}

func TestNamespaceScheduleReconcile_LightsOn(t *testing.T) {
	const sched = "hold-ns"
	until := holdDownTime.Add(90 * time.Minute)
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Namespace: "dev", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{Upscale: holdDownUpscale, Downscale: holdDownDownscale},
		},
		// A record from the down direction must not leak into the held pass.
		Status: lightsoutv1alpha1.LightsOutNamespaceScheduleStatus{
			State:        lightsoutv1alpha1.ScheduleStateDown,
			WaveProgress: &lightsoutv1alpha1.WaveProgress{Wave: 3},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev", Annotations: lightsOn(until)}},
		&appsv1.Deployment{
			ObjectMeta: downUnder("api", "dev", sched, 3, nil),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return holdDownTime }}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "dev", Name: sched}})
	if err != nil {
		t.Fatalf("Reconcile() error: %v", err)
	}

	if got := replicasOf(t, c, "dev", "api"); got != 3 {
		t.Errorf("api replicas = %d, want 3 (woken by the hold)", got)
	}
	if want := until.Sub(holdDownTime); res.RequeueAfter != want {
		t.Errorf("Reconcile() RequeueAfter = %s, want %s (the hold end)", res.RequeueAfter, want)
	}

	var got lightsoutv1alpha1.LightsOutNamespaceSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "dev", Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.State != lightsoutv1alpha1.ScheduleStateDown {
		t.Errorf("status.state = %q, want Down: the hold does not change the schedule state", got.Status.State)
	}
	if got.Status.WaveProgress != nil {
		t.Errorf("status.waveProgress = %+v, want nil during a held pass", got.Status.WaveProgress)
	}
	if len(got.Status.Overrides) != 1 || got.Status.Overrides[0].Mode != lightsoutv1alpha1.OverrideModeLightsOn {
		t.Errorf("status.overrides = %+v, want one LightsOn entry", got.Status.Overrides)
	}
}

func TestSchedulesForTarget(t *testing.T) {
	scheduleFor := func(name string, status lightsoutv1alpha1.LightsOutScheduleStatus) *lightsoutv1alpha1.LightsOutSchedule {
		return &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: status}
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		scheduleFor("manages-dev", lightsoutv1alpha1.LightsOutScheduleStatus{Namespaces: []string{"dev"}}),
		scheduleFor("skips-dev", lightsoutv1alpha1.LightsOutScheduleStatus{
			SkippedWorkloads: []lightsoutv1alpha1.SkippedWorkload{{Kind: "Namespace", Name: "dev", Reason: skipReasonAlwaysOn}},
		}),
		scheduleFor("manages-qa", lightsoutv1alpha1.LightsOutScheduleStatus{Namespaces: []string{"qa"}}),
	).Build()
	r := &LightsOutScheduleReconciler{Client: c}

	for _, obj := range []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "dev"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev"}},
	} {
		var names []string
		for _, req := range r.schedulesForTarget(context.Background(), obj) {
			names = append(names, req.Name)
		}
		if fmt.Sprint(names) != "[manages-dev skips-dev]" {
			t.Errorf("schedulesForTarget(%T) = %v, want [manages-dev skips-dev]", obj, names)
		}
	}
}

func TestOverrideStatus(t *testing.T) {
	if got := overrideStatus(nil); got != nil {
		t.Errorf("overrideStatus(nil) = %v, want nil", got)
	}
	if got := overrideStatus(make([]lightsoutv1alpha1.Override, maxOverrides+5)); len(got) != maxOverrides {
		t.Errorf("overrideStatus() len = %d, want cap %d", len(got), maxOverrides)
	}
}
