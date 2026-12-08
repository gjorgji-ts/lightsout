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
	"errors"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// maxOverrides caps status.overrides. It matches the MaxItems marker on the API type.
const maxOverrides = 50

// hold is an active lights-on-until or lights-off-until annotation.
type hold struct {
	// up is true for lights-on-until and false for lights-off-until.
	up    bool
	until time.Time
}

// override returns the status entry for a target that h holds.
func (h hold) override(kind, namespace, name string) lightsoutv1alpha1.Override {
	mode := lightsoutv1alpha1.OverrideModeLightsOff
	if h.up {
		mode = lightsoutv1alpha1.OverrideModeLightsOn
	}
	return lightsoutv1alpha1.Override{
		Kind: kind, Namespace: namespace, Name: name, Mode: mode, Until: metav1.Time{Time: h.until},
	}
}

// parseHold reads the lights-on-until and lights-off-until annotations. ok is false when
// the object has neither annotation, or when err is not nil. err reports a value that
// does not parse, a time in the past, or both annotations on one object. The schedule
// then ignores the hold.
func parseHold(annotations map[string]string, now time.Time) (h hold, ok bool, err error) {
	on, hasOn := annotations[constants.LightsOnUntilAnnotation]
	off, hasOff := annotations[constants.LightsOffUntilAnnotation]
	if hasOn && hasOff {
		return hold{}, false, errors.New("both lights-on-until and lights-off-until are set")
	}
	if !hasOn && !hasOff {
		return hold{}, false, nil
	}

	key, value := constants.LightsOnUntilAnnotation, on
	if hasOff {
		key, value = constants.LightsOffUntilAnnotation, off
	}
	until, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return hold{}, false, fmt.Errorf("parsing %s %q as RFC3339: %w", key, value, err)
	}
	if !until.After(now) {
		return hold{}, false, fmt.Errorf("%s %q is in the past", key, value)
	}
	return hold{up: hasOn, until: until}, true, nil
}

// heldWorkload is a workload with an active hold.
type heldWorkload struct {
	Workload
	hold hold
}

// splitHeld separates the workloads with an active hold from the ones the schedule
// scales. A workload whose hold the schedule ignores gets an OverrideIgnored warning
// and follows the schedule.
func splitHeld(all []Workload, now time.Time, recorder events.EventRecorder) (scheduled []Workload, held []heldWorkload) {
	for _, w := range all {
		obj := workloadObject(w)
		h, ok, err := parseHold(obj.GetAnnotations(), now)
		if err != nil && recorder != nil {
			recorder.Eventf(obj, nil, corev1.EventTypeWarning, constants.EventReasonOverrideIgnored, constants.EventActionOverride,
				"Ignored hold, the workload follows its schedule: %v", err)
		}
		if ok {
			held = append(held, heldWorkload{Workload: w, hold: h})
		} else {
			scheduled = append(scheduled, w)
		}
	}
	return scheduled, held
}

// applyWorkloadHolds scales each held workload in the direction of its hold, and returns
// the holds for status. Held workloads take no batch budget and no wave slot, because
// each one is a single target that a person asked for. A failed scale goes to the log,
// and the next reconcile tries again.
func applyWorkloadHolds(
	ctx context.Context,
	c client.Client,
	held []heldWorkload,
	cfg scaleWorkloadsConfig,
	nightLight int32,
	hpaLists map[string]*unstructured.UnstructuredList,
	recorder events.EventRecorder,
) []lightsoutv1alpha1.Override {
	logger := log.FromContext(ctx)
	overrides := make([]lightsoutv1alpha1.Override, 0, len(held))

	for _, hw := range held {
		w := hw.Workload
		overrides = append(overrides, hw.hold.override(string(w.Type), w.Namespace, w.Name))

		result, err := scaleWorkload(ctx, c, w, cfg.ScheduleName, hw.hold.up, nightLight, hpaLists[w.Namespace])
		if err != nil {
			logger.Error(err, "Could not scale held workload", "type", w.Type, "name", w.Name, "namespace", w.Namespace)
			continue
		}
		recordWorkloadEvent(recorder, w, cfg.ScheduleName, cfg.ScheduleKind, hw.hold.up, result)
	}
	return overrides
}

// workloadObject returns the typed object behind w.
func workloadObject(w Workload) client.Object {
	switch w.Type {
	case WorkloadTypeStatefulSet:
		return w.StatefulSet
	case WorkloadTypeCronJob:
		return w.CronJob
	default:
		return w.Deployment
	}
}

// recordIgnoredNamespaceHold emits an OverrideIgnored warning on the schedule for a
// namespace whose hold the schedule ignores. It is a no-op when recorder is nil.
func recordIgnoredNamespaceHold(recorder events.EventRecorder, scheduleObj runtime.Object, namespace string, err error) {
	if recorder == nil {
		return
	}
	recorder.Eventf(scheduleObj, nil, corev1.EventTypeWarning, constants.EventReasonOverrideIgnored, constants.EventActionOverride,
		"Ignored hold on namespace %q, the namespace follows its schedule: %v", namespace, err)
}

// namespaceHolds returns the active holds of the given namespaces. A namespace whose
// hold the schedule ignores gets an OverrideIgnored warning on the schedule. The
// Namespace list comes from the informer cache.
func namespaceHolds(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	namespaces []string,
	now time.Time,
) (map[string]hold, error) {
	var list corev1.NamespaceList
	if err := c.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing namespaces: %w", err)
	}
	annotations := make(map[string]map[string]string, len(list.Items))
	for i := range list.Items {
		annotations[list.Items[i].Name] = list.Items[i].Annotations
	}

	holds := make(map[string]hold)
	for _, ns := range namespaces {
		h, ok, err := parseHold(annotations[ns], now)
		if err != nil {
			recordIgnoredNamespaceHold(recorder, scheduleObj, ns, err)
		}
		if ok {
			holds[ns] = h
		}
	}
	return holds, nil
}

// namespaceHoldDirection applies a hold on a namespace schedule's own namespace. It
// returns the direction to scale in, whether the hold flips the schedule's direction,
// and the override for status.
func namespaceHoldDirection(
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	ns *corev1.Namespace,
	periodUp bool,
	now time.Time,
) (scaleUp, flipped bool, overrides []lightsoutv1alpha1.Override) {
	h, ok, err := parseHold(ns.Annotations, now)
	if err != nil {
		recordIgnoredNamespaceHold(recorder, scheduleObj, ns.Name, err)
	}
	if !ok {
		return periodUp, false, nil
	}
	return h.up, h.up != periodUp, []lightsoutv1alpha1.Override{h.override("Namespace", "", ns.Name)}
}

// splitHeldNamespaces separates the namespaces whose hold points against the schedule's
// direction. Those need their own scaling pass. A hold in the schedule's direction
// changes nothing, so its namespace stays in the main pass. Every held namespace
// returns an override for status.
func splitHeldNamespaces(
	namespaces []string,
	holds map[string]hold,
	scaleUp bool,
) (main, flipped []string, overrides []lightsoutv1alpha1.Override) {
	for _, ns := range namespaces {
		h, ok := holds[ns]
		if !ok {
			main = append(main, ns)
			continue
		}
		overrides = append(overrides, h.override("Namespace", "", ns))
		if h.up == scaleUp {
			main = append(main, ns)
		} else {
			flipped = append(flipped, ns)
		}
	}
	return main, flipped, overrides
}

// overrideStatus caps overrides at maxOverrides for status. It returns nil for an empty
// list, so the field drops out of status.
func overrideStatus(overrides []lightsoutv1alpha1.Override) []lightsoutv1alpha1.Override {
	if len(overrides) == 0 {
		return nil
	}
	if len(overrides) > maxOverrides {
		return overrides[:maxOverrides]
	}
	return overrides
}

// requeueAtHoldEnd shortens requeueAfter to the end of the earliest hold, so a target
// follows its schedule again as soon as its hold ends.
func requeueAtHoldEnd(requeueAfter time.Duration, overrides []lightsoutv1alpha1.Override, now time.Time) time.Duration {
	for _, o := range overrides {
		requeueAfter = min(requeueAfter, o.Until.Sub(now))
	}
	return max(requeueAfter, time.Second)
}

// overrideAnnotations are the annotations that change what a schedule does with a
// workload or a namespace.
var overrideAnnotations = []string{
	constants.AlwaysOnAnnotation,
	constants.LightsOnUntilAnnotation,
	constants.LightsOffUntilAnnotation,
}

// overrideAnnotationsChanged passes an event only when an override annotation changed.
//
// AnnotationChangedPredicate is too broad here. A Deployment rollout rewrites the
// deployment.kubernetes.io/revision annotation, and every CI deploy would then start a
// full schedule reconcile. A create event passes when the object carries an override,
// which also covers the initial list after a restart. A delete never passes, because
// nothing remains to scale.
func overrideAnnotationsChanged() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			for _, key := range overrideAnnotations {
				if _, ok := e.Object.GetAnnotations()[key]; ok {
					return true
				}
			}
			return false
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldAnn, newAnn := e.ObjectOld.GetAnnotations(), e.ObjectNew.GetAnnotations()
			for _, key := range overrideAnnotations {
				if oldAnn[key] != newAnn[key] {
					return true
				}
			}
			return false
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// targetNamespace returns the namespace an override annotation affects: the object's own
// namespace for a workload, and the object itself for a Namespace.
func targetNamespace(obj client.Object) string {
	if obj.GetNamespace() != "" {
		return obj.GetNamespace()
	}
	return obj.GetName()
}

// watchOverrideTargets adds watches on Deployments, StatefulSets, CronJobs and
// Namespaces. A change to an override annotation enqueues the schedules that mapFn
// returns, so a hold takes effect at once and not at the next transition.
//
// The watches use the typed objects, so they share the informers the scaler already reads from.
// They add no cache memory. A metadata-only watch would build a second cache next to
// the typed one.
func watchOverrideTargets(b *builder.Builder, mapFn handler.MapFunc) *builder.Builder {
	enqueue := handler.EnqueueRequestsFromMapFunc(mapFn)
	onChange := builder.WithPredicates(overrideAnnotationsChanged())
	for _, obj := range []client.Object{&appsv1.Deployment{}, &appsv1.StatefulSet{}, &batchv1.CronJob{}, &corev1.Namespace{}} {
		b = b.Watches(obj, enqueue, onChange)
	}
	return b
}
