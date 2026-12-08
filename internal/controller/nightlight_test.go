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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// The crons below are unique to this file. CalculatePeriod caches by cron expression
// and not by time, so a shared pair could return another test's cached state.
const (
	nightLightUpscale   = "20 6 * * *"
	nightLightDownscale = "20 18 * * *"
)

var (
	nightLightDownTime = time.Date(2026, 3, 10, 20, 0, 0, 0, time.UTC)
	nightLightUpTime   = time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
)

func nightLightAnnotations(value string) map[string]string {
	return map[string]string{constants.NightLightAnnotation: value}
}

func TestNightLightTarget(t *testing.T) {
	hpaFor := func(name string, minReplicas *int64) *unstructured.UnstructuredList {
		return &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*makeHPA("Deployment", name, minReplicas, nil)}}
	}

	tests := []struct {
		name        string
		annotations map[string]string
		nightLight  int32
		hpaList     *unstructured.UnstructuredList
		want        int32
	}{
		{"default is zero", nil, 0, nil, 0},
		{"spec value", nil, 1, nil, 1},
		{"annotation overrides spec", nightLightAnnotations("2"), 1, nil, 2},
		{"annotation zero overrides spec", nightLightAnnotations("0"), 1, nil, 0},
		{"invalid annotation falls back to spec", nightLightAnnotations("two"), 1, nil, 1},
		{"negative annotation falls back to spec", nightLightAnnotations("-1"), 1, nil, 1},
		{"HPA minReplicas raises target", nil, 1, hpaFor("app", minReplicasPtr(3)), 3},
		{"HPA minReplicas below target keeps target", nil, 4, hpaFor("app", minReplicasPtr(2)), 4},
		{"HPA without minReplicas uses floor 1", nightLightAnnotations("1"), 0, hpaFor("app", nil), 1},
		{"zero stays zero with HPA", nil, 0, hpaFor("app", minReplicasPtr(3)), 0},
		{"HPA on another workload is ignored", nil, 1, hpaFor("other", minReplicasPtr(3)), 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns", Annotations: tt.annotations}}
			got := nightLightTarget(deploy, "Deployment", tt.nightLight, tt.hpaList, log.Log)
			if got != tt.want {
				t.Errorf("nightLightTarget() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestScaleDeployment_NightLight(t *testing.T) {
	const sched = "night-light-sched"

	tests := []struct {
		name        string
		replicas    int32
		nightLight  int32
		wantSkip    string
		wantDown    int32
		wantClaimed bool
	}{
		{"scales to night light", 3, 1, "", 1, true},
		{"at night light stays", 1, 1, skipReasonAtNightLight, 1, false},
		{"below night light stays", 2, 3, skipReasonAtNightLight, 2, false},
		{"parked at zero stays", 0, 1, skipReasonUserParked, 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deploy := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns"},
				Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(tt.replicas)},
			}
			c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(deploy).Build()

			result, err := ScaleDeployment(context.Background(), c, deploy, sched, false, tt.nightLight, nil)
			if err != nil {
				t.Fatalf("ScaleDeployment() down: %v", err)
			}
			if result.SkipReason != tt.wantSkip {
				t.Errorf("ScaleDeployment() down skip reason = %q, want %q", result.SkipReason, tt.wantSkip)
			}
			if got := replicasOf(t, c, "ns", "app"); got != tt.wantDown {
				t.Errorf("replicas after downscale = %d, want %d", got, tt.wantDown)
			}
			var down appsv1.Deployment
			if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "app"}, &down); err != nil {
				t.Fatalf("get deployment: %v", err)
			}
			_, claimed := down.Annotations[constants.OriginalReplicasAnnotation]
			if claimed != tt.wantClaimed {
				t.Errorf("original-replicas set = %v, want %v", claimed, tt.wantClaimed)
			}
			if !tt.wantClaimed {
				return
			}

			up, err := ScaleDeployment(context.Background(), c, &down, sched, true, tt.nightLight, nil)
			if err != nil {
				t.Fatalf("ScaleDeployment() up: %v", err)
			}
			if got := replicasOf(t, c, "ns", "app"); got != tt.replicas {
				t.Errorf("replicas after upscale = %d, want %d (restored exactly)", got, tt.replicas)
			}
			if up.PreviousValue != "1" {
				t.Errorf("upscale PreviousValue = %q, want %q", up.PreviousValue, "1")
			}
		})
	}
}

func TestScaleStatefulSet_NightLight(t *testing.T) {
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "ns", Annotations: nightLightAnnotations("2")},
		Spec:       appsv1.StatefulSetSpec{Replicas: ptr.To(int32(5))},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(sts).Build()

	result, err := ScaleStatefulSet(context.Background(), c, sts, "night-light-sched", false, 0, nil)
	if err != nil {
		t.Fatalf("ScaleStatefulSet() down: %v", err)
	}
	if result.PreviousValue != "5" || result.NewValue != "2" {
		t.Errorf("ScaleStatefulSet() result = %s → %s, want 5 → 2", result.PreviousValue, result.NewValue)
	}
	var got appsv1.StatefulSet
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "db"}, &got); err != nil {
		t.Fatalf("get statefulset: %v", err)
	}
	if ptr.Deref(got.Spec.Replicas, 1) != 2 {
		t.Errorf("replicas = %d, want 2", ptr.Deref(got.Spec.Replicas, 1))
	}
	if got.Annotations[constants.OriginalReplicasAnnotation] != "5" {
		t.Errorf("original-replicas = %q, want %q", got.Annotations[constants.OriginalReplicasAnnotation], "5")
	}
}

func TestWaveGates_NightLight(t *testing.T) {
	w := WorkloadFromDeployment(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns"}})
	if waveGates(w, &ScaleResult{Skipped: true, SkipReason: skipReasonAtNightLight}) {
		t.Error("waveGates() = true for a workload at night light, want false")
	}
}

// nightLightObjects returns the workloads both reconciler tests start from.
func nightLightObjects(ns string) []client.Object {
	return []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: ns, Annotations: nightLightAnnotations("0")},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "small", Namespace: ns},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(1))},
		},
	}
}

func checkNightLightReplicas(t *testing.T, c client.Client, ns string) {
	t.Helper()
	want := map[string]int32{"app": 1, "batch": 0, "small": 1}
	for name, replicas := range want {
		if got := replicasOf(t, c, ns, name); got != replicas {
			t.Errorf("%s/%s replicas = %d, want %d", ns, name, got, replicas)
		}
	}
}

func TestReconcile_NightLight(t *testing.T) {
	const sched = "night-light-cluster"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:    nightLightUpscale,
				Downscale:  nightLightDownscale,
				NightLight: 1,
			},
			Namespaces: []string{"dev"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(nightLightObjects("dev"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return nightLightDownTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("Reconcile() down: %v", err)
	}
	checkNightLightReplicas(t, c, "dev")
}

func TestNamespaceScheduleReconcile_NightLight(t *testing.T) {
	const sched = "night-light-ns"
	schedule := &lightsoutv1alpha1.LightsOutNamespaceSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Namespace: "team", Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutNamespaceScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:    nightLightUpscale,
				Downscale:  nightLightDownscale,
				NightLight: 1,
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).
		WithObjects(append(nightLightObjects("team"), schedule)...).
		WithStatusSubresource(schedule).Build()

	r := &LightsOutNamespaceScheduleReconciler{Client: c, TimeFunc: func() time.Time { return nightLightDownTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "team", Name: sched}}); err != nil {
		t.Fatalf("Reconcile() down: %v", err)
	}
	checkNightLightReplicas(t, c, "team")
}

func TestReconcile_NightLightAppliesToLightsOffHold(t *testing.T) {
	const sched = "night-light-hold"
	schedule := &lightsoutv1alpha1.LightsOutSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: sched, Finalizers: []string{constants.FinalizerName}},
		Spec: lightsoutv1alpha1.LightsOutScheduleSpec{
			LightsOutScheduleCore: lightsoutv1alpha1.LightsOutScheduleCore{
				Upscale:    nightLightUpscale,
				Downscale:  nightLightDownscale,
				NightLight: 1,
			},
			Namespaces: []string{"dev"},
		},
	}
	until := nightLightUpTime.Add(time.Hour).Format(time.RFC3339)
	c := fake.NewClientBuilder().WithScheme(alwaysOnScheme()).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dev"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "dev", Annotations: map[string]string{constants.LightsOffUntilAnnotation: until}},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(4))},
		},
		schedule,
	).WithStatusSubresource(schedule).Build()

	r := &LightsOutScheduleReconciler{Client: c, TimeFunc: func() time.Time { return nightLightUpTime }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: sched}}); err != nil {
		t.Fatalf("Reconcile(): %v", err)
	}
	if got := replicasOf(t, c, "dev", "app"); got != 1 {
		t.Errorf("held dev/app replicas = %d, want 1 (night light)", got)
	}
}
