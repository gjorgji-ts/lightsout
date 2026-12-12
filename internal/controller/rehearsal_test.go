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
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state.
const (
	rehearsalUpscale   = "25 6 * * *"
	rehearsalDownscale = "25 18 * * *"
	rehearsalSchedule  = "rehearsal-sched"
)

var (
	rehearsalDownTime = time.Date(2026, 3, 10, 20, 0, 0, 0, time.UTC)
	rehearsalUpTime   = time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
)

func rehearsalDeployment(name, ns string, replicas int32, annotations map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: annotations},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(replicas)},
	}
}

// rehearsalObjects returns one workload for each case the plan tells apart.
func rehearsalObjects(ns string) []client.Object {
	owned := rehearsalDeployment("owned", ns, 2, nil)
	owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "op", UID: "1", Controller: ptr.To(true)}}
	down := &appsv1.Deployment{
		ObjectMeta: downUnder("down", ns, rehearsalSchedule, 5, nil),
		Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(1))},
	}
	until := rehearsalUpTime.Add(48 * time.Hour).Format(time.RFC3339)
	return []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
		rehearsalDeployment("app", ns, 3, nil),
		rehearsalDeployment("parked", ns, 0, nil),
		rehearsalDeployment("pinned", ns, 2, alwaysOnAnnotations()),
		rehearsalDeployment("held", ns, 2, map[string]string{constants.LightsOnUntilAnnotation: until}),
		rehearsalDeployment("other", ns, 2, map[string]string{constants.ManagedByAnnotation: "other-sched"}),
		owned,
		down,
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: ns}},
	}
}

func TestReplicasDownSkipReason(t *testing.T) {
	tests := []struct {
		name      string
		managedBy string
		original  string
		current   int32
		target    int32
		want      string
	}{
		{"scales", "", "", 3, 0, ""},
		{"scales to night light", "", "", 3, 1, ""},
		{"other schedule", "other", "", 3, 0, skipReasonDifferentSchedule},
		{"already down", rehearsalSchedule, "3", 0, 0, skipReasonAlreadyDown},
		{"parked at zero", "", "", 0, 1, skipReasonUserParked},
		{"at night light", "", "", 1, 1, skipReasonAtNightLight},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := replicasDownSkipReason(tt.managedBy, tt.original, rehearsalSchedule, tt.current, tt.target); got != tt.want {
				t.Errorf("replicasDownSkipReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCronJobDownSkipReason(t *testing.T) {
	tests := []struct {
		name      string
		managedBy string
		original  string
		suspended bool
		want      string
	}{
		{"suspends", "", "", false, ""},
		{"other schedule", "other", "", false, skipReasonDifferentSchedule},
		{"already managed", rehearsalSchedule, constants.SuspendedByLightsOut, true, skipReasonAlreadyManaged},
		{"suspended by user", "", "", true, skipReasonUserSuspended},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cronJobDownSkipReason(tt.managedBy, tt.original, rehearsalSchedule, tt.suspended); got != tt.want {
				t.Errorf("cronJobDownSkipReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPlanRehearsal(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(rehearsalObjects("dev")...).Build()
	core := &lightsoutv1alpha1.LightsOutScheduleCore{NightLight: 1}

	plan, err := planRehearsal(context.Background(), c, core, rehearsalConfig{
		ScheduleName: rehearsalSchedule,
		Namespaces:   []string{"dev"},
		Now:          rehearsalUpTime,
	})
	if err != nil {
		t.Fatalf("planRehearsal(): %v", err)
	}

	wantPlanned := map[string]string{"app": "3→1", "down": "5→1", "report": "false→true"}
	if plan.TotalWorkloads != len(wantPlanned) {
		t.Errorf("planRehearsal() TotalWorkloads = %d, want %d", plan.TotalWorkloads, len(wantPlanned))
	}
	for _, w := range plan.Workloads {
		if got := w.From + "→" + w.To; got != wantPlanned[w.Name] {
			t.Errorf("planned %s = %s, want %s", w.Name, got, wantPlanned[w.Name])
		}
	}

	wantSkipped := map[string]string{
		"parked": skipReasonUserParked,
		"pinned": skipReasonAlwaysOn,
		"held":   skipReasonLightsOnHold,
		"other":  skipReasonDifferentSchedule,
		"owned":  skipReasonOwned,
	}
	if len(plan.Skipped) != len(wantSkipped) {
		t.Errorf("planRehearsal() skipped %d workloads, want %d: %+v", len(plan.Skipped), len(wantSkipped), plan.Skipped)
	}
	for _, s := range plan.Skipped {
		if s.Reason != wantSkipped[s.Name] {
			t.Errorf("skipped %s reason = %q, want %q", s.Name, s.Reason, wantSkipped[s.Name])
		}
	}
}

func TestPlanRehearsal_TakeOver(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		rehearsalDeployment("other", "team", 2, map[string]string{constants.ManagedByAnnotation: "global"}),
	).Build()

	plan, err := planRehearsal(context.Background(), c, &lightsoutv1alpha1.LightsOutScheduleCore{}, rehearsalConfig{
		ScheduleName: rehearsalSchedule,
		Namespaces:   []string{"team"},
		TakeOver:     true,
		Now:          rehearsalUpTime,
	})
	if err != nil {
		t.Fatalf("planRehearsal(): %v", err)
	}
	if plan.TotalWorkloads != 1 || len(plan.Skipped) != 0 {
		t.Errorf("planRehearsal() planned %d, skipped %+v, want 1 planned and none skipped", plan.TotalWorkloads, plan.Skipped)
	}
}

func TestPlanRehearsal_WavesAndBatches(t *testing.T) {
	wave := func(n string) map[string]string { return map[string]string{constants.ArgoCDSyncWaveAnnotation: n} }
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		rehearsalDeployment("db", "dev", 1, wave("-1")),
		rehearsalDeployment("api", "dev", 1, wave("1")),
		rehearsalDeployment("web", "dev", 1, wave("2")),
		&appsv1.Deployment{ObjectMeta: downUnder("cache", "dev", rehearsalSchedule, 1, wave("1")), Spec: appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))}},
	).Build()
	core := &lightsoutv1alpha1.LightsOutScheduleCore{
		ArgoCD:             &lightsoutv1alpha1.ArgoCDConfig{SyncWaves: true},
		DownscaleRateLimit: &lightsoutv1alpha1.RateLimitConfig{BatchSize: ptr.To(2)},
	}

	plan, err := planRehearsal(context.Background(), c, core, rehearsalConfig{
		ScheduleName: rehearsalSchedule,
		Namespaces:   []string{"dev"},
		Now:          rehearsalUpTime,
	})
	if err != nil {
		t.Fatalf("planRehearsal(): %v", err)
	}

	// Downscale runs the highest wave first. A workload already down takes no batch slot.
	want := []string{"web wave 2 batch 1", "api wave 1 batch 1", "cache wave 1 batch 0", "db wave -1 batch 2"}
	if len(plan.Workloads) != len(want) {
		t.Fatalf("planRehearsal() planned %d workloads, want %d: %+v", len(plan.Workloads), len(want), plan.Workloads)
	}
	for i, w := range plan.Workloads {
		if got := fmt.Sprintf("%s wave %d batch %d", w.Name, ptr.Deref(w.Wave, 0), w.Batch); got != want[i] {
			t.Errorf("plan.Workloads[%d] = %q, want %q", i, got, want[i])
		}
	}
}

func TestPlanRehearsal_Caps(t *testing.T) {
	objs := make([]client.Object, 0, maxPlannedWorkloads+1)
	for i := range maxPlannedWorkloads + 1 {
		objs = append(objs, rehearsalDeployment(fmt.Sprintf("app-%03d", i), "dev", 1, nil))
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(objs...).Build()

	plan, err := planRehearsal(context.Background(), c, &lightsoutv1alpha1.LightsOutScheduleCore{}, rehearsalConfig{
		ScheduleName: rehearsalSchedule,
		Namespaces:   []string{"dev"},
		Now:          rehearsalUpTime,
	})
	if err != nil {
		t.Fatalf("planRehearsal(): %v", err)
	}
	if plan.TotalWorkloads != maxPlannedWorkloads+1 || len(plan.Workloads) != maxPlannedWorkloads {
		t.Errorf("planRehearsal() = %d total, %d listed, want %d total, %d listed",
			plan.TotalWorkloads, len(plan.Workloads), maxPlannedWorkloads+1, maxPlannedWorkloads)
	}
}

// checkUnchanged fails when a workload in rehearsalObjects moved.
func checkUnchanged(t *testing.T, c client.Client, ns string) {
	t.Helper()
	want := map[string]int32{"app": 3, "parked": 0, "pinned": 2, "held": 2, "other": 2, "owned": 2, "down": 1}
	for name, replicas := range want {
		if got := replicasOf(t, c, ns, name); got != replicas {
			t.Errorf("%s/%s replicas = %d, want %d (rehearsal changes nothing)", ns, name, got, replicas)
		}
	}
	var cj batchv1.CronJob
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "report"}, &cj); err != nil {
		t.Fatalf("get cronjob: %v", err)
	}
	if ptr.Deref(cj.Spec.Suspend, false) {
		t.Errorf("%s/report suspended, want running (rehearsal changes nothing)", ns)
	}
}

func checkRehearsalStatus(t *testing.T, plan *lightsoutv1alpha1.RehearsalStatus, conditions []metav1.Condition, wantWorkloads int) {
	t.Helper()
	if plan == nil || plan.TotalWorkloads != wantWorkloads {
		t.Fatalf("status.rehearsal = %+v, want a plan with %d workloads", plan, wantWorkloads)
	}
	ready := meta.FindStatusCondition(conditions, constants.ConditionTypeReady)
	if ready == nil || ready.Reason != constants.ConditionReasonRehearsal {
		t.Errorf("Ready condition = %+v, want reason %s", ready, constants.ConditionReasonRehearsal)
	}
}

func TestReconcile_Rehearsal(t *testing.T) {
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: rehearsalSchedule, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:    rehearsalUpscale,
				Downscale:  rehearsalDownscale,
				NightLight: 1,
				Rehearsal:  true,
			},
			Namespaces: []string{"dev"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(rehearsalObjects("dev"), schedule)...).
		WithStatusSubresource(schedule).Build()
	rec := events.NewFakeRecorder(20)
	r := &LightsOutScheduleReconciler{Client: c, Recorder: rec, TimeFunc: func() time.Time { return rehearsalDownTime }}
	req := ctrl.Request{NamespacedName: client.ObjectKey{Name: rehearsalSchedule}}

	// Two passes: the plan does not change, so only the first emits Rehearsed.
	for range 2 {
		result, err := r.Reconcile(context.Background(), req)
		if err != nil {
			t.Fatalf("Reconcile() rehearsal: %v", err)
		}
		if result.RequeueAfter != constants.RehearsalRefreshInterval {
			t.Errorf("Reconcile() RequeueAfter = %v, want %v", result.RequeueAfter, constants.RehearsalRefreshInterval)
		}
	}
	checkUnchanged(t, c, "dev")

	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	checkRehearsalStatus(t, got.Status.Rehearsal, got.Status.Conditions, 3)

	// Rehearsal off: the next reconcile applies the schedule and drops the plan.
	got.Spec.Rehearsal = false
	if err := c.Update(context.Background(), &got); err != nil {
		t.Fatalf("update schedule: %v", err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("Reconcile() after rehearsal: %v", err)
	}
	if replicas := replicasOf(t, c, "dev", "app"); replicas != 1 {
		t.Errorf("dev/app replicas = %d, want 1 after rehearsal off", replicas)
	}
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.Rehearsal != nil {
		t.Errorf("status.rehearsal = %+v, want nil after rehearsal off", got.Status.Rehearsal)
	}

	if n := countEvents(rec, constants.EventReasonRehearsed); n != 1 {
		t.Errorf("Rehearsed events = %d, want 1", n)
	}
}

func TestNamespaceScheduleReconcile_Rehearsal(t *testing.T) {
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: rehearsalSchedule, Namespace: "team", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:    rehearsalUpscale,
				Downscale:  rehearsalDownscale,
				NightLight: 1,
				Rehearsal:  true,
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(rehearsalObjects("team"), schedule)...).
		WithStatusSubresource(schedule).Build()
	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return rehearsalDownTime }}
	req := ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "team", Name: rehearsalSchedule}}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("Reconcile() rehearsal: %v", err)
	}
	checkUnchanged(t, c, "team")

	var got lightsoutv1alpha1.LightsOutNamespaceSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	// 4, not 3: a namespace schedule takes over "other" from another schedule.
	checkRehearsalStatus(t, got.Status.Rehearsal, got.Status.Conditions, 4)
	var other appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "team", Name: "other"}, &other); err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	if owner := other.Annotations[constants.ManagedByAnnotation]; owner != "other-sched" {
		t.Errorf("team/other managed-by = %q, want %q (no ownership transfer in rehearsal)", owner, "other-sched")
	}
}

func TestNamespaceScheduleReconcile_RehearsalAlwaysOnNamespace(t *testing.T) {
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: rehearsalSchedule, Namespace: "team", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:   rehearsalUpscale,
				Downscale: rehearsalDownscale,
				Rehearsal: true,
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team", Annotations: alwaysOnAnnotations()}},
		&appsv1.Deployment{ObjectMeta: downUnder("down", "team", rehearsalSchedule, 3, nil), Spec: appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))}},
		schedule,
	).WithStatusSubresource(schedule).Build()
	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return rehearsalDownTime }}
	req := ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "team", Name: rehearsalSchedule}}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("Reconcile() rehearsal: %v", err)
	}
	// keepNamespaceOn would restore it. Rehearsal must not.
	if replicas := replicasOf(t, c, "team", "down"); replicas != 0 {
		t.Errorf("team/down replicas = %d, want 0 (rehearsal changes nothing)", replicas)
	}
	var got lightsoutv1alpha1.LightsOutNamespaceSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	skipped := got.Status.Rehearsal.Skipped
	if len(skipped) != 1 || skipped[0].Kind != "Namespace" || skipped[0].Reason != skipReasonAlwaysOn {
		t.Errorf("status.rehearsal.skipped = %+v, want only the always-on namespace", skipped)
	}
}
