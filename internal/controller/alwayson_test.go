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
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
	alwaysOnUpscale   = "15 6 * * *"
	alwaysOnDownscale = "15 18 * * *"
)

var alwaysOnDownTime = time.Date(2026, 3, 10, 20, 0, 0, 0, time.UTC)

func alwaysOnScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = appsv1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	_ = lightsoutv1alpha1.AddToScheme(scheme)
	return scheme
}

func alwaysOnAnnotations() map[string]string {
	return map[string]string{constants.AlwaysOnAnnotation: "true"}
}

// downUnder returns the metadata a deployment carries after scheduleName scaled it
// down from the given replica count.
func downUnder(name, ns, scheduleName string, replicas int, extra map[string]string) metav1.ObjectMeta {
	ann := map[string]string{
		constants.ManagedByAnnotation:        scheduleName,
		constants.OriginalReplicasAnnotation: fmt.Sprint(replicas),
	}
	for k, v := range extra {
		ann[k] = v
	}
	return metav1.ObjectMeta{
		Name:        name,
		Namespace:   ns,
		Labels:      map[string]string{constants.ManagedByLabel: scheduleName},
		Annotations: ann,
	}
}

func replicasOf(t *testing.T, c client.Client, ns, name string) int32 {
	t.Helper()
	var d appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &d); err != nil {
		t.Fatalf("get deployment %s/%s: %v", ns, name, err)
	}
	return ptr.Deref(d.Spec.Replicas, 1)
}

func TestIsAlwaysOn(t *testing.T) {
	tests := map[string]bool{"true": true, "True": true, "1": true, "false": false, "": false, "yes": false}
	for value, want := range tests {
		if got := isAlwaysOn(map[string]string{constants.AlwaysOnAnnotation: value}); got != want {
			t.Errorf("isAlwaysOn(%q) = %v, want %v", value, got, want)
		}
	}
	if isAlwaysOn(nil) {
		t.Error("isAlwaysOn(nil) = true, want false")
	}
}

func TestFilterAlwaysOnNamespaces(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: alwaysOnAnnotations()}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "qa", Annotations: map[string]string{constants.AlwaysOnAnnotation: "false"}}},
	).Build()

	kept, alwaysOn, err := FilterAlwaysOnNamespaces(context.Background(), c, []string{"dev", "qa", "shared", "missing"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fmt.Sprint(kept) != "[dev qa missing]" {
		t.Errorf("kept = %v, want [dev qa missing]", kept)
	}
	if fmt.Sprint(alwaysOn) != "[shared]" {
		t.Errorf("alwaysOn = %v, want [shared]", alwaysOn)
	}
}

func TestSkippedStatus(t *testing.T) {
	if got := skippedStatus(nil, nil); got != nil {
		t.Errorf("empty input: got %v, want nil", got)
	}

	workloads := make([]lightsoutv1alpha1.SkippedWorkload, maxSkippedWorkloads+5)
	got := skippedStatus([]string{"shared"}, workloads)
	if len(got) != maxSkippedWorkloads {
		t.Fatalf("len = %d, want cap %d", len(got), maxSkippedWorkloads)
	}
	if got[0].Kind != "Namespace" || got[0].Name != "shared" || got[0].Reason != skipReasonAlwaysOn {
		t.Errorf("first entry = %+v, want the always-on namespace", got[0])
	}
}

func TestScaleWorkloads_AlwaysOn(t *testing.T) {
	const sched = "always-on-sched"
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		// Running and always-on: left alone.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "webhook", Namespace: "ns1", Annotations: alwaysOnAnnotations()},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(2))},
		},
		// Scaled down by this schedule before the annotation was added: restored.
		&appsv1.Deployment{
			ObjectMeta: downUnder("late-pin", "ns1", sched, 4, alwaysOnAnnotations()),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		// No annotation: scaled down as usual.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns1"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
	).Build()

	rec := events.NewFakeRecorder(10)
	r := &LightsOutScheduleReconciler{Client: c, Recorder: rec}
	schedule := &lightsoutv1alpha1.LightsOutSchedule{ObjectMeta: metav1.ObjectMeta{Name: sched}}

	result, err := r.scaleWorkloads(context.Background(), schedule, []string{"ns1"}, false, nil, nil, time.Time{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := replicasOf(t, c, "ns1", "webhook"); got != 2 {
		t.Errorf("webhook replicas = %d, want 2 (untouched)", got)
	}
	if got := replicasOf(t, c, "ns1", "late-pin"); got != 4 {
		t.Errorf("late-pin replicas = %d, want 4 (restored)", got)
	}
	if got := replicasOf(t, c, "ns1", "app"); got != 0 {
		t.Errorf("app replicas = %d, want 0", got)
	}

	if result.stats.DeploymentsManaged != 1 {
		t.Errorf("DeploymentsManaged = %d, want 1: always-on workloads are not managed", result.stats.DeploymentsManaged)
	}
	if len(result.skipped) != 2 {
		t.Fatalf("skipped = %+v, want webhook and late-pin", result.skipped)
	}
	for _, s := range result.skipped {
		if s.Kind != "Deployment" || s.Namespace != "ns1" || s.Reason != skipReasonAlwaysOn {
			t.Errorf("unexpected skipped entry %+v", s)
		}
	}

	var alwaysOnEvents int
	close(rec.Events)
	for e := range rec.Events {
		if strings.Contains(e, constants.EventReasonAlwaysOn) {
			alwaysOnEvents++
		}
	}
	if alwaysOnEvents != 1 {
		t.Errorf("AlwaysOn events = %d, want 1 (webhook only; late-pin gets a ScaledUp event)", alwaysOnEvents)
	}
}

func TestReconcile_AlwaysOnNamespace(t *testing.T) {
	const sched = "always-on-cluster"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:   alwaysOnUpscale,
				Downscale: alwaysOnDownscale,
			},
			Namespaces: []string{"dev", "shared"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: alwaysOnAnnotations()}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "dev"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
		// Scaled down before the namespace got the annotation.
		&appsv1.Deployment{
			ObjectMeta: downUnder("queue", "shared", sched, 2, nil),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return alwaysOnDownTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	if got := replicasOf(t, c, "dev", "app"); got != 0 {
		t.Errorf("dev/app replicas = %d, want 0", got)
	}
	if got := replicasOf(t, c, "shared", "queue"); got != 2 {
		t.Errorf("shared/queue replicas = %d, want 2 (restored)", got)
	}

	var got lightsoutv1alpha1.LightsOutSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if fmt.Sprint(got.Status.Namespaces) != "[dev]" {
		t.Errorf("status.namespaces = %v, want [dev]", got.Status.Namespaces)
	}
	want := lightsoutv1alpha1.SkippedWorkload{Kind: "Namespace", Name: "shared", Reason: skipReasonAlwaysOn}
	if len(got.Status.SkippedWorkloads) != 1 || got.Status.SkippedWorkloads[0] != want {
		t.Errorf("status.skippedWorkloads = %+v, want [%+v]", got.Status.SkippedWorkloads, want)
	}
}

func TestNamespaceScheduleReconcile_AlwaysOnNamespace(t *testing.T) {
	const sched = "always-on-ns"
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Namespace: "shared", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:   alwaysOnUpscale,
				Downscale: alwaysOnDownscale,
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: alwaysOnAnnotations()}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "shared"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
		&appsv1.Deployment{
			ObjectMeta: downUnder("queue", "shared", sched, 2, nil),
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return alwaysOnDownTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "shared", Name: sched}}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	if got := replicasOf(t, c, "shared", "app"); got != 3 {
		t.Errorf("app replicas = %d, want 3 (untouched)", got)
	}
	if got := replicasOf(t, c, "shared", "queue"); got != 2 {
		t.Errorf("queue replicas = %d, want 2 (restored)", got)
	}

	var got lightsoutv1alpha1.LightsOutNamespaceSchedule
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "shared", Name: sched}, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.Status.State != lightsoutv1alpha1.ScheduleStateDown {
		t.Errorf("status.state = %q, want Down", got.Status.State)
	}
	want := lightsoutv1alpha1.SkippedWorkload{Kind: "Namespace", Name: "shared", Reason: skipReasonAlwaysOn}
	if len(got.Status.SkippedWorkloads) != 1 || got.Status.SkippedWorkloads[0] != want {
		t.Errorf("status.skippedWorkloads = %+v, want [%+v]", got.Status.SkippedWorkloads, want)
	}
}
