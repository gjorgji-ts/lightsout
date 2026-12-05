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
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
	"github.com/gjorgji-ts/lightsout/internal/jsonpointer"
)

// capturedField records what a field looked like before downscale overwrote it.
// Present distinguishes a field that held a value from one that did not exist,
// so restore knows whether to write the old value back or remove the field.
type capturedField struct {
	Present bool `json:"present"`
	Value   any  `json:"value,omitempty"`
}

// customResourceGVK returns the GroupVersionKind a config targets.
func customResourceGVK(cfg *lightsoutv1alpha1.CustomResourceConfig) schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: cfg.Group, Version: cfg.Version, Kind: cfg.Kind}
}

// DiscoverCustomResources lists every resource of the configured kind in the given
// namespaces that matches the config's name and label filters.
//
// A missing CRD is not an error: like the ArgoCD and FluxCD integrations, lightsout
// runs on clusters where the operator simply is not installed, so discovery returns
// empty and scaling proceeds.
func DiscoverCustomResources(
	ctx context.Context,
	c client.Client,
	cfg *lightsoutv1alpha1.CustomResourceConfig,
	namespaces []string,
) ([]unstructured.Unstructured, error) {
	logger := log.FromContext(ctx)
	gvk := customResourceGVK(cfg)
	listGVK := gvk
	listGVK.Kind += "List"

	var matched []unstructured.Unstructured

	for _, ns := range namespaces {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(listGVK)

		opts := []client.ListOption{client.InNamespace(ns)}
		if len(cfg.MatchLabels) > 0 {
			opts = append(opts, client.MatchingLabels(cfg.MatchLabels))
		}

		if err := c.List(ctx, list, opts...); err != nil {
			if meta.IsNoMatchError(err) {
				logger.Info("Skipped custom resource kind", "reason", "CRD not found on cluster",
					"group", cfg.Group, "version", cfg.Version, "kind", cfg.Kind)
				return nil, nil
			}
			return nil, err
		}

		for i := range list.Items {
			if cfg.Name != "" && list.Items[i].GetName() != cfg.Name {
				continue
			}
			matched = append(matched, list.Items[i])
		}
	}

	return matched, nil
}

// TurnCustomResourceDown captures the current value of every configured field and
// overwrites it with the downscale value. Returns true if the resource was skipped.
func TurnCustomResourceDown(
	ctx context.Context,
	c client.Client,
	obj *unstructured.Unstructured,
	cfg *lightsoutv1alpha1.CustomResourceConfig,
	scheduleName string,
) (bool, error) {
	logger := log.FromContext(ctx).WithValues(
		"customResource", obj.GetName(), "namespace", obj.GetNamespace(), "kind", cfg.Kind)

	labels := obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}

	if managedBy, exists := labels[constants.ManagedByLabel]; exists && managedBy != scheduleName {
		logger.Info("Skipped custom resource", "reason", "managed by another schedule", "managedBy", managedBy)
		return true, nil
	}

	// Already down under this schedule: the captured originals must not be
	// overwritten with the values we ourselves wrote.
	if labels[constants.StateLabel] == constants.StateDown && labels[constants.ManagedByLabel] == scheduleName {
		logger.V(1).Info("Skipped custom resource", "reason", "already turned down by this schedule")
		return true, nil
	}

	captured := make(map[string]capturedField)

	for _, field := range cfg.SetFields {
		tokens, err := jsonpointer.Parse(field.Path)
		if err != nil {
			return false, fmt.Errorf("field %q: %w", field.Path, err)
		}

		var value any
		if err := json.Unmarshal(field.Value.Raw, &value); err != nil {
			return false, fmt.Errorf("field %q: decoding value: %w", field.Path, err)
		}
		value = jsonpointer.NormalizeValue(value)

		paths := jsonpointer.Expand(obj.Object, tokens)
		if len(paths) == 0 {
			logger.Info("Skipped custom resource field", "reason", "path matched nothing", "path", field.Path)
			continue
		}

		for _, path := range paths {
			previous, present := jsonpointer.GetValue(obj.Object, path)
			captured[jsonpointer.Format(path)] = capturedField{Present: present, Value: previous}

			if err := jsonpointer.SetValue(obj.Object, path, value); err != nil {
				return false, fmt.Errorf("field %q: %w", jsonpointer.Format(path), err)
			}
		}
	}

	if len(captured) == 0 {
		logger.Info("Skipped custom resource", "reason", "no fields matched")
		return true, nil
	}

	encoded, err := json.Marshal(captured)
	if err != nil {
		return false, fmt.Errorf("encoding captured fields: %w", err)
	}

	// Read metadata after the field loop: a configured field may target a label or
	// annotation, and GetAnnotations/GetLabels return copies, so a snapshot taken
	// earlier would overwrite what was just set.
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[constants.OriginalFieldsAnnotation] = string(encoded)
	delete(annotations, constants.WarmingUpSinceAnnotation)
	obj.SetAnnotations(annotations)

	labels = obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	labels[constants.StateLabel] = constants.StateDown
	labels[constants.ManagedByLabel] = scheduleName
	obj.SetLabels(labels)

	// This stays an Update, unlike the metadata-only writes elsewhere. A configured
	// path can contain a `*` segment that matches an array element, and a JSON merge
	// patch replaces a full array instead of merging it. That would discard an
	// operator's concurrent edit to a sibling element. A conflict is the safer
	// failure, because the next reconcile retries it.
	if err := c.Update(ctx, obj); err != nil {
		return false, err
	}

	logger.Info("Turned down custom resource", "fields", len(captured))
	return false, nil
}

// RestoreCustomResourceFields writes the captured original values back and moves the
// resource into the warming-up state, where it stays until the workloads it manages
// report ready. Returns true if the resource was skipped.
func RestoreCustomResourceFields(
	ctx context.Context,
	c client.Client,
	obj *unstructured.Unstructured,
	scheduleName string,
	now time.Time,
) (bool, error) {
	logger := log.FromContext(ctx).WithValues(
		"customResource", obj.GetName(), "namespace", obj.GetNamespace(), "kind", obj.GetKind())

	labels := obj.GetLabels()
	if labels[constants.ManagedByLabel] != scheduleName {
		logger.V(1).Info("Skipped custom resource", "reason", "not managed by this schedule")
		return true, nil
	}
	if labels[constants.StateLabel] != constants.StateDown {
		// Already warming up, or in an unexpected state the warmup handler owns.
		return true, nil
	}

	annotations := obj.GetAnnotations()
	encoded := annotations[constants.OriginalFieldsAnnotation]
	if encoded == "" {
		if err := clearCustomResourceState(ctx, c, obj); err != nil {
			return true, err
		}
		logger.Info("Cleared lightsout state from custom resource", "reason", "no captured fields")
		return true, nil
	}

	var captured map[string]capturedField
	if err := json.Unmarshal([]byte(encoded), &captured); err != nil {
		return false, fmt.Errorf("decoding captured fields: %w", err)
	}

	for pointer, field := range captured {
		tokens, err := jsonpointer.Parse(pointer)
		if err != nil {
			return false, fmt.Errorf("captured field %q: %w", pointer, err)
		}
		if field.Present {
			if err := jsonpointer.SetValue(obj.Object, tokens, jsonpointer.NormalizeValue(field.Value)); err != nil {
				return false, fmt.Errorf("restoring %q: %w", pointer, err)
			}
			continue
		}
		if err := jsonpointer.DeleteValue(obj.Object, tokens); err != nil {
			return false, fmt.Errorf("removing %q: %w", pointer, err)
		}
	}

	// Re-read after restoring: a captured field may itself live under metadata, and
	// GetAnnotations/GetLabels return copies, so writing back a snapshot taken before
	// the loop would silently undo what the restore just did.
	annotations = obj.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	delete(annotations, constants.OriginalFieldsAnnotation)
	annotations[constants.WarmingUpSinceAnnotation] = now.UTC().Format(time.RFC3339)
	obj.SetAnnotations(annotations)

	labels = obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	labels[constants.StateLabel] = constants.StateWarmingUp
	obj.SetLabels(labels)

	// Update and not patch, for the array reason given in the downscale path above.
	if err := c.Update(ctx, obj); err != nil {
		return false, err
	}

	logger.Info("Restored custom resource, started warm-up", "fields", len(captured))
	return false, nil
}

// clearCustomResourceState removes the labels and annotations this schedule added,
// releasing the resource back to its owner.
//
// This patches rather than updates. The object comes from a List and an active
// operator rewrites its own status constantly, so by the time warmup finishes the
// copy in hand is often a version behind and Update is rejected with "the object
// has been modified". A merge patch carries no resourceVersion, so it cannot
// conflict, and a null value removes a key. Only metadata is touched here, which
// makes a patch sufficient: nothing needs the read-modify-write an Update implies.
func clearCustomResourceState(ctx context.Context, c client.Client, obj *unstructured.Unstructured) error {
	return applyMergePatch(ctx, c, obj, objectPatch{
		RemoveAnnotations: []string{
			constants.OriginalFieldsAnnotation,
			constants.WarmingUpSinceAnnotation,
		},
		RemoveLabels: []string{constants.StateLabel, constants.ManagedByLabel},
	})
}

// DeleteCustomResources removes matching resources, for operators whose only
// documented way to stop a workload is to delete what they manage and let them
// rebuild it when reconciliation resumes.
func DeleteCustomResources(
	ctx context.Context,
	c client.Client,
	cfg *lightsoutv1alpha1.CustomResourceConfig,
	namespaces []string,
) (int, error) {
	logger := log.FromContext(ctx)

	resources, err := DiscoverCustomResources(ctx, c, cfg, namespaces)
	if err != nil {
		return 0, err
	}

	deleted := 0
	for i := range resources {
		obj := &resources[i]
		if err := c.Delete(ctx, obj); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return deleted, fmt.Errorf("deleting %s %s/%s: %w", cfg.Kind, obj.GetNamespace(), obj.GetName(), err)
		}
		logger.Info("Deleted custom resource", "kind", cfg.Kind, "name", obj.GetName(), "namespace", obj.GetNamespace())
		deleted++
	}

	return deleted, nil
}

// customResourcesDown turns every configured custom resource off, in declaration
// order so that an entry pausing an operator runs before an entry deleting what it
// manages. Errors are logged and reported as events but never block workload scaling.
func customResourcesDown(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	scheduleName string,
	scheduleLabel string,
	namespaces []string,
) {
	logger := log.FromContext(ctx)

	for i := range core.CustomResources {
		cfg := &core.CustomResources[i]

		if cfg.Delete {
			deleted, err := DeleteCustomResources(ctx, c, cfg, namespaces)
			if err != nil {
				logger.Error(err, "Could not delete custom resources", "kind", cfg.Kind)
				emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceDeleteFailed,
					"Failed to delete %s resources: %v", cfg.Kind, err)
				continue
			}
			if deleted > 0 {
				ScalingOperationsTotal.WithLabelValues(scheduleLabel, "", cfg.Kind, constants.OperationDownscale).Add(float64(deleted))
			}
			// Nothing of this kind is left for the schedule to manage until the
			// operator rebuilds it on upscale.
			ManagedCustomResources.WithLabelValues(scheduleLabel, cfg.Kind).Set(0)
			continue
		}

		resources, err := DiscoverCustomResources(ctx, c, cfg, namespaces)
		if err != nil {
			logger.Error(err, "Could not discover custom resources", "kind", cfg.Kind)
			emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceDiscoveryFailed,
				"Failed to discover %s resources: %v", cfg.Kind, err)
			continue
		}
		ManagedCustomResources.WithLabelValues(scheduleLabel, cfg.Kind).Set(float64(len(resources)))

		for j := range resources {
			obj := &resources[j]
			skipped, err := TurnCustomResourceDown(ctx, c, obj, cfg, scheduleName)
			if err != nil {
				logger.Error(err, "Could not turn down custom resource", "kind", cfg.Kind, "name", obj.GetName())
				ScalingErrorsTotal.WithLabelValues(scheduleLabel, obj.GetNamespace(), cfg.Kind).Inc()
				emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceDownFailed,
					"Failed to turn down %s %s/%s: %v", cfg.Kind, obj.GetNamespace(), obj.GetName(), err)
				continue
			}
			if !skipped {
				ScalingOperationsTotal.WithLabelValues(scheduleLabel, obj.GetNamespace(), cfg.Kind, constants.OperationDownscale).Inc()
			}
		}
	}
}

// customResourcesUp restores every custom resource this schedule turned off and
// moves it into the warming-up state. Deleted resources are left to their operator
// to rebuild once the paused entry is restored.
//
// Returns true if any resource was transitioned on this pass. The caller uses that to
// hold off the warmup check for a cycle: the cached client has not yet caught up with
// the write, so re-reading would hand back a stale object and the completion update
// would lose a conflict against it. A resource restored moments ago cannot be ready
// anyway, so waiting one cycle costs nothing.
func customResourcesUp(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	scheduleName string,
	scheduleLabel string,
	namespaces []string,
	now time.Time,
) bool {
	logger := log.FromContext(ctx)
	transitioned := false

	for i := range core.CustomResources {
		cfg := &core.CustomResources[i]

		resources, err := DiscoverCustomResources(ctx, c, cfg, namespaces)
		if err != nil {
			logger.Error(err, "Could not discover custom resources", "kind", cfg.Kind)
			emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceDiscoveryFailed,
				"Failed to discover %s resources: %v", cfg.Kind, err)
			continue
		}
		ManagedCustomResources.WithLabelValues(scheduleLabel, cfg.Kind).Set(float64(len(resources)))

		// A deleted entry is rebuilt by its own operator once the entry that paused
		// it is restored. There is nothing here to write back, but the count above
		// still reports what came back.
		if cfg.Delete {
			continue
		}

		for j := range resources {
			obj := &resources[j]
			skipped, err := RestoreCustomResourceFields(ctx, c, obj, scheduleName, now)
			if err != nil {
				logger.Error(err, "Could not restore custom resource", "kind", cfg.Kind, "name", obj.GetName())
				ScalingErrorsTotal.WithLabelValues(scheduleLabel, obj.GetNamespace(), cfg.Kind).Inc()
				emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceUpFailed,
					"Failed to restore %s %s/%s: %v", cfg.Kind, obj.GetNamespace(), obj.GetName(), err)
				continue
			}
			if !skipped {
				transitioned = true
				ScalingOperationsTotal.WithLabelValues(scheduleLabel, obj.GetNamespace(), cfg.Kind, constants.OperationUpscale).Inc()
			}
		}
	}

	return transitioned
}

// handleCustomResourceWarmup holds restored custom resources in the warming-up state
// until the workloads they manage report ready, or the warmup timeout elapses.
//
// Returns true while any resource is still warming up, which keeps application
// workloads scaled down for another cycle so they do not crash-loop against a
// database that has not finished starting.
func handleCustomResourceWarmup(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	scheduleName string,
	namespaces []string,
	now time.Time,
) bool {
	logger := log.FromContext(ctx)

	warmupTimeout := constants.DefaultWarmupTimeout
	if core.CustomResourceWarmupTimeout != nil {
		warmupTimeout = core.CustomResourceWarmupTimeout.Duration
	}

	// Readiness is evaluated per namespace rather than per resource: the scaler has
	// not restored application workloads yet, so every workload still carrying a
	// non-zero replica count in these namespaces belongs to an operator.
	readiness := make(map[string]bool, len(namespaces))

	stillWarmingUp := false

	for i := range core.CustomResources {
		cfg := &core.CustomResources[i]
		if cfg.Delete {
			continue
		}

		resources, err := DiscoverCustomResources(ctx, c, cfg, namespaces)
		if err != nil {
			logger.Error(err, "Could not discover custom resources for warm-up", "kind", cfg.Kind)
			emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceDiscoveryFailed,
				"Failed to discover %s resources: %v", cfg.Kind, err)
			continue
		}

		for j := range resources {
			obj := &resources[j]

			labels := obj.GetLabels()
			if labels[constants.ManagedByLabel] != scheduleName {
				continue
			}
			if labels[constants.StateLabel] != constants.StateWarmingUp {
				continue
			}

			warmingUpSince := now
			if ts, ok := obj.GetAnnotations()[constants.WarmingUpSinceAnnotation]; ok {
				if parsed, parseErr := time.Parse(time.RFC3339, ts); parseErr == nil {
					warmingUpSince = parsed
				} else {
					logger.Info("Found malformed warming-up-since annotation, used current time",
						"customResource", obj.GetName(), "value", ts)
				}
			}
			timedOut := now.Sub(warmingUpSince) >= warmupTimeout

			ns := obj.GetNamespace()
			nsReady, checked := readiness[ns]
			if !checked {
				observed := false
				var readErr error
				nsReady, observed, readErr = CheckWorkloadReadiness(ctx, c, ns)
				if readErr != nil {
					logger.Error(readErr, "Could not check workload readiness, retrying", "namespace", ns)
					stillWarmingUp = true
					continue
				}
				// A namespace holding nothing yet is not a namespace that is up. The
				// operator has not built its workloads, or the nodes to run them are
				// still scaling up. Either way the pods this gate waits for are not
				// scheduled.
				nsReady = nsReady && observed
				readiness[ns] = nsReady
			}

			// The operator's own verdict on the resource outranks the namespace scan.
			// That scan cannot tell a workload that has not appeared yet from one that
			// is not coming. Both must agree before the applications are let through.
			ready := nsReady
			if crReady, reported := customResourceReady(ctx, obj, cfg); reported {
				ready = ready && crReady
			}

			if !ready && !timedOut {
				stillWarmingUp = true
				continue
			}

			if err := clearCustomResourceState(ctx, c, obj); err != nil {
				logger.Error(err, "Could not complete custom resource warm-up", "customResource", obj.GetName())
				stillWarmingUp = true
				continue
			}
			if timedOut && !ready {
				logger.Info("Released custom resource after warm-up timeout",
					"customResource", obj.GetName(), "timeout", warmupTimeout)
				emitCustomResourceWarning(recorder, scheduleObj, constants.EventReasonCustomResourceWarmupTimeout,
					"%s %s/%s did not become ready within %s, scaling workloads up anyway",
					obj.GetKind(), obj.GetNamespace(), obj.GetName(), warmupTimeout)
			}
		}
	}

	return stillWarmingUp
}

// customResourceReady reports the owning operator's verdict on a restored resource,
// and whether it gave one at all.
//
// A ReadyWhen config answers it outright: it is declared precisely because the
// conventions below do not fit this kind.
//
// Otherwise two API conventions cover it. An operator that has not written
// status.observedGeneration back up to the restored spec's generation has not acted
// on the restore yet. Its conditions still say what they said before the downscale.
// Once it has caught up, a condition of type Ready is its own answer on whether the
// database or broker is serving.
//
// Resources carrying neither leave the caller to judge by the workloads instead.
func customResourceReady(
	ctx context.Context,
	obj *unstructured.Unstructured,
	cfg *lightsoutv1alpha1.CustomResourceConfig,
) (ready bool, reported bool) {
	if len(cfg.ReadyWhen) > 0 {
		return matchesReadyWhen(ctx, obj, cfg.ReadyWhen), true
	}

	observedGen, found, err := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	if err == nil && found && observedGen < obj.GetGeneration() {
		return false, true
	}

	conditions, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !found {
		return false, false
	}
	for _, entry := range conditions {
		condition, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if condition["type"] != "Ready" {
			continue
		}
		status, _ := condition["status"].(string)
		return status == "True", true
	}

	return false, false
}

// matchesReadyWhen reports whether every declared match holds on the resource.
//
// A path that resolves to nothing, or a field that is absent, does not hold. The
// operator has not written that part of the status yet, which is the state the gate
// exists to wait out. A malformed pointer is the same answer, logged so the schedule
// author sees why the resource never reports ready.
func matchesReadyWhen(ctx context.Context, obj *unstructured.Unstructured, matches []lightsoutv1alpha1.FieldMatch) bool {
	logger := log.FromContext(ctx)

	for _, match := range matches {
		tokens, err := jsonpointer.Parse(match.Path)
		if err != nil {
			logger.Error(err, "Found invalid readyWhen path, treated custom resource as not ready",
				"customResource", obj.GetName(), "path", match.Path)
			return false
		}

		var want any
		if err := json.Unmarshal(match.Value.Raw, &want); err != nil {
			logger.Error(err, "Found invalid readyWhen value, treated custom resource as not ready",
				"customResource", obj.GetName(), "path", match.Path)
			return false
		}
		want = jsonpointer.NormalizeValue(want)

		paths := jsonpointer.Expand(obj.Object, tokens)
		if len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			got, present := jsonpointer.GetValue(obj.Object, path)
			if !present || !reflect.DeepEqual(got, want) {
				return false
			}
		}
	}

	return true
}

// restoreAllCustomResources returns every custom resource this schedule owns to its
// original state, ignoring readiness. Used by finalizer cleanup and orphan release,
// where the goal is to leave nothing behind rather than to sequence a startup.
func restoreAllCustomResources(
	ctx context.Context,
	c client.Client,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	scheduleName string,
	namespaces []string,
	now time.Time,
) []string {
	logger := log.FromContext(ctx)
	var restoreErrors []string

	for i := range core.CustomResources {
		cfg := &core.CustomResources[i]
		if cfg.Delete {
			continue
		}

		resources, err := DiscoverCustomResources(ctx, c, cfg, namespaces)
		if err != nil {
			restoreErrors = append(restoreErrors, fmt.Sprintf("list %s: %v", cfg.Kind, err))
			continue
		}

		for j := range resources {
			obj := &resources[j]
			if obj.GetLabels()[constants.ManagedByLabel] != scheduleName {
				continue
			}

			// Put the fields back first, then drop the warming-up state entirely:
			// cleanup has no workloads left to wait for.
			if _, err := RestoreCustomResourceFields(ctx, c, obj, scheduleName, now); err != nil {
				restoreErrors = append(restoreErrors,
					fmt.Sprintf("%s %s/%s: %v", cfg.Kind, obj.GetNamespace(), obj.GetName(), err))
				continue
			}
			if err := clearCustomResourceState(ctx, c, obj); err != nil {
				restoreErrors = append(restoreErrors,
					fmt.Sprintf("%s %s/%s: %v", cfg.Kind, obj.GetNamespace(), obj.GetName(), err))
				continue
			}
			logger.V(1).Info("Restored custom resource during cleanup", "kind", cfg.Kind, "name", obj.GetName())
		}
	}

	return restoreErrors
}

func emitCustomResourceWarning(recorder events.EventRecorder, scheduleObj runtime.Object, reason, format string, args ...any) {
	if recorder == nil {
		return
	}
	recorder.Eventf(scheduleObj, nil, corev1.EventTypeWarning, reason, constants.EventActionCustomResource, format, args...)
}
