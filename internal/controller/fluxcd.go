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
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

var fluxKustomizationGVK = schema.GroupVersionKind{
	Group:   "kustomize.toolkit.fluxcd.io",
	Version: "v1",
	Kind:    "Kustomization",
}

var fluxHelmReleaseGVK = schema.GroupVersionKind{
	Group:   "helm.toolkit.fluxcd.io",
	Version: "v2",
	Kind:    "HelmRelease",
}

func DiscoverFluxResources(
	ctx context.Context,
	c client.Client,
	cfg *lightsoutv1alpha1.FluxCDConfig,
	targetNamespaces []string,
) ([]unstructured.Unstructured, error) {
	logger := log.FromContext(ctx)

	fluxNS := cfg.Namespace
	if fluxNS == "" {
		fluxNS = constants.DefaultFluxCDNamespace
	}

	targetSet := make(map[string]struct{}, len(targetNamespaces))
	for _, ns := range targetNamespaces {
		targetSet[ns] = struct{}{}
	}

	seen := make(map[string]struct{})
	var matched []unstructured.Unstructured

	for _, gvk := range []schema.GroupVersionKind{fluxKustomizationGVK, fluxHelmReleaseGVK} {
		listGVK := schema.GroupVersionKind{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind + "List"}

		// Location 1: cluster-wide match by spec.targetNamespace.
		// Searching cluster-wide (not just fluxNS) covers multi-tenant setups where
		// HelmReleases/Kustomizations live in team namespaces rather than flux-system.
		fluxList := &unstructured.UnstructuredList{}
		fluxList.SetGroupVersionKind(listGVK)
		if err := c.List(ctx, fluxList); err != nil {
			if meta.IsNoMatchError(err) {
				logger.Info("Skipped FluxCD integration", "reason", "CRD not found on cluster", "kind", gvk.Kind)
				return nil, nil
			}
			return nil, err
		}
		for _, item := range fluxList.Items {
			targetNS, _, _ := unstructured.NestedString(item.Object, "spec", "targetNamespace")
			if targetNS == "" {
				continue
			}
			if _, ok := targetSet[targetNS]; !ok {
				continue
			}
			key := item.GetNamespace() + "/" + item.GetName()
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				matched = append(matched, item)
			}
		}

		// Location 2: each target namespace resources with no spec.targetNamespace
		// (co-located pattern: HelmRelease lives in the same namespace it deploys to).
		// Skip fluxNS itself: a resource in fluxNS with no spec.targetNamespace is out of scope.
		for _, ns := range targetNamespaces {
			if ns == fluxNS {
				continue
			}
			nsList := &unstructured.UnstructuredList{}
			nsList.SetGroupVersionKind(listGVK)
			if err := c.List(ctx, nsList, client.InNamespace(ns)); err != nil {
				if meta.IsNoMatchError(err) {
					logger.Info("Skipped FluxCD integration", "reason", "CRD not found on cluster", "kind", gvk.Kind)
					return nil, nil
				}
				return nil, err
			}
			for _, item := range nsList.Items {
				targetNS, _, _ := unstructured.NestedString(item.Object, "spec", "targetNamespace")
				if targetNS != "" {
					continue
				}
				key := item.GetNamespace() + "/" + item.GetName()
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					matched = append(matched, item)
				}
			}
		}
	}

	logger.V(1).Info("Discovered Flux resources", "matched", len(matched))
	return matched, nil
}

func SuspendFluxResource(
	ctx context.Context,
	c client.Client,
	obj *unstructured.Unstructured,
	scheduleName string,
) (bool, error) {
	logger := log.FromContext(ctx).WithValues("flux-resource", obj.GetName(), "namespace", obj.GetNamespace())

	labels := obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}

	if managedBy, exists := labels[constants.ManagedByLabel]; exists && managedBy != scheduleName {
		logger.Info("Skipped Flux resource", "reason", "managed by another schedule", "managedBy", managedBy)
		return true, nil
	}

	suspended, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")

	// Skip if already suspended by user (no managed-by label)
	if suspended && labels[constants.ManagedByLabel] == "" {
		logger.V(1).Info("Skipped Flux resource", "reason", "already suspended by user")
		return true, nil
	}

	// Skip if already suspended down by this schedule (idempotent)
	if suspended && labels[constants.StateLabel] == constants.StateDown && labels[constants.ManagedByLabel] == scheduleName {
		logger.V(1).Info("Skipped Flux resource", "reason", "already suspended by this schedule")
		return true, nil
	}

	// This patches rather than updates. The resource comes from a List, and the Flux
	// controllers rewrite its status continuously. The copy in hand is therefore often
	// one version behind, and Update fails with "the object has been modified". A merge
	// patch carries no resourceVersion, so it cannot conflict, and a null value removes
	// a key. Only spec.suspend and our own metadata change here.
	// Clears the warming-up annotation if this transitions back to down mid-warmup.
	if err := applyMergePatch(ctx, c, obj, objectPatch{
		SetLabels: map[string]string{
			constants.StateLabel:     constants.StateDown,
			constants.ManagedByLabel: scheduleName,
		},
		RemoveAnnotations: []string{constants.WarmingUpSinceAnnotation},
		Spec:              map[string]any{fieldSuspend: true},
	}); err != nil {
		return false, err
	}

	logger.Info("Suspended Flux resource")
	return false, nil
}

func TransitionFluxResourceToWarmingUp(
	ctx context.Context,
	c client.Client,
	obj *unstructured.Unstructured,
	scheduleName string,
	now time.Time,
) (bool, error) {
	logger := log.FromContext(ctx).WithValues("flux-resource", obj.GetName(), "namespace", obj.GetNamespace())

	labels := obj.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}

	if managedBy, exists := labels[constants.ManagedByLabel]; exists && managedBy != scheduleName {
		logger.Info("Skipped Flux resource", "reason", "managed by another schedule", "managedBy", managedBy)
		return true, nil
	}

	if labels[constants.StateLabel] == constants.StateWarmingUp && labels[constants.ManagedByLabel] == scheduleName {
		logger.V(1).Info("Skipped Flux resource", "reason", "already warming up")
		return true, nil
	}

	if err := applyMergePatch(ctx, c, obj, objectPatch{
		SetLabels: map[string]string{
			constants.StateLabel:     constants.StateWarmingUp,
			constants.ManagedByLabel: scheduleName,
		},
		SetAnnotations: map[string]string{
			constants.WarmingUpSinceAnnotation: now.UTC().Format(time.RFC3339),
		},
	}); err != nil {
		return false, err
	}

	logger.Info("Moved Flux resource to warming-up")
	return false, nil
}

func CompleteFluxWarmup(ctx context.Context, c client.Client, obj *unstructured.Unstructured) error {
	logger := log.FromContext(ctx).WithValues("flux-resource", obj.GetName(), "namespace", obj.GetNamespace())

	if err := applyMergePatch(ctx, c, obj, objectPatch{
		RemoveAnnotations: []string{constants.WarmingUpSinceAnnotation},
		RemoveLabels:      []string{constants.StateLabel, constants.ManagedByLabel},
		Spec:              map[string]any{fieldSuspend: false},
	}); err != nil {
		return err
	}

	logger.Info("Resumed Flux resource after warm-up")
	return nil
}

// ResumeFluxResource removes lightsout labels/annotations and sets spec.suspend=false.
// Used during finalizer cleanup. Returns true if skipped (not managed by this schedule).
func ResumeFluxResource(
	ctx context.Context,
	c client.Client,
	obj *unstructured.Unstructured,
	scheduleName string,
) (bool, error) {
	logger := log.FromContext(ctx).WithValues("flux-resource", obj.GetName(), "namespace", obj.GetNamespace())

	labels := obj.GetLabels()
	managedBy, exists := labels[constants.ManagedByLabel]
	if !exists {
		logger.V(1).Info("Skipped Flux resource", "reason", "not managed by lightsout")
		return true, nil
	}
	if managedBy != scheduleName {
		logger.Info("Skipped Flux resource", "reason", "managed by another schedule", "managedBy", managedBy)
		return true, nil
	}

	if err := applyMergePatch(ctx, c, obj, objectPatch{
		RemoveAnnotations: []string{constants.WarmingUpSinceAnnotation},
		RemoveLabels:      []string{constants.StateLabel, constants.ManagedByLabel},
		Spec:              map[string]any{fieldSuspend: false},
	}); err != nil {
		return false, err
	}

	logger.Info("Resumed Flux resource during cleanup")
	return false, nil
}

// labelFluxResourcesDown discovers and suspends Flux resources in target namespaces.
// Errors are logged but do not block workload scaling.
func labelFluxResourcesDown(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	fluxCDSpec *lightsoutv1alpha1.FluxCDConfig,
	scheduleName string,
	namespaces []string,
) {
	logger := log.FromContext(ctx)

	resources, err := DiscoverFluxResources(ctx, c, fluxCDSpec, namespaces)
	if err != nil {
		logger.Error(err, "Could not discover Flux resources, skipped Flux suspension")
		if recorder != nil {
			recorder.Eventf(scheduleObj, nil, corev1.EventTypeWarning, constants.EventReasonFluxCDDiscoveryFailed, constants.EventActionFluxCD,
				"Failed to discover Flux resources: %v", err)
		}
		return
	}

	for i := range resources {
		if _, err := SuspendFluxResource(ctx, c, &resources[i], scheduleName); err != nil {
			logger.Error(err, "Could not suspend Flux resource", "resource", resources[i].GetName())
		}
	}
}

// handleFluxCDWarmup drives the warming-up state machine for all Flux resources matched
// by the schedule during the Up period.
// Returns true if any resource is still warming up and the reconciler should requeue.
func handleFluxCDWarmup(
	ctx context.Context,
	c client.Client,
	recorder events.EventRecorder,
	scheduleObj runtime.Object,
	fluxCDSpec *lightsoutv1alpha1.FluxCDConfig,
	scheduleName string,
	namespaces []string,
	now time.Time,
) bool {
	logger := log.FromContext(ctx)

	resources, err := DiscoverFluxResources(ctx, c, fluxCDSpec, namespaces)
	if err != nil {
		logger.Error(err, "Could not discover Flux resources for warm-up")
		if recorder != nil {
			recorder.Eventf(scheduleObj, nil, corev1.EventTypeWarning, constants.EventReasonFluxCDDiscoveryFailed, constants.EventActionFluxCD,
				"Failed to discover Flux resources: %v", err)
		}
		return false
	}

	warmupTimeout := constants.DefaultWarmupTimeout
	if fluxCDSpec.WarmupTimeout != nil {
		warmupTimeout = fluxCDSpec.WarmupTimeout.Duration
	}

	stillWarmingUp := false

	for i := range resources {
		obj := &resources[i]

		// Only process resources owned by this schedule.
		// DiscoverFluxResources returns all matching resources regardless of ownership,
		// so we must guard here to avoid tagging resources managed by another schedule
		// or never managed by LightsOut at all.
		if obj.GetLabels()[constants.ManagedByLabel] != scheduleName {
			continue
		}

		state := obj.GetLabels()[constants.StateLabel]

		switch state {
		case constants.StateDown:
			if _, err := TransitionFluxResourceToWarmingUp(ctx, c, obj, scheduleName, now); err != nil {
				logger.Error(err, "Could not move Flux resource to warming-up", "resource", obj.GetName())
			}
			stillWarmingUp = true

		case constants.StateWarmingUp:
			warmingUpSince := now
			annotations := obj.GetAnnotations()
			if ts, ok := annotations[constants.WarmingUpSinceAnnotation]; ok {
				if parsed, parseErr := time.Parse(time.RFC3339, ts); parseErr == nil {
					warmingUpSince = parsed
				} else {
					logger.Info("Found malformed warming-up-since annotation, used current time",
						"resource", obj.GetName(), "value", ts)
				}
			}

			timedOut := now.Sub(warmingUpSince) >= warmupTimeout

			// Determine namespace to check: spec.targetNamespace if set, else own namespace.
			targetNS, _, _ := unstructured.NestedString(obj.Object, "spec", "targetNamespace")
			if targetNS == "" {
				targetNS = obj.GetNamespace()
			}

			ready := timedOut
			if !ready {
				var readErr error
				// These run after the scaler, so an empty namespace really is nothing
				// to wait for rather than something that has not started yet.
				ready, _, readErr = CheckWorkloadReadiness(ctx, c, targetNS)
				if readErr != nil {
					logger.Error(readErr, "Could not check workload readiness, retrying",
						"resource", obj.GetName(), "namespace", targetNS)
					stillWarmingUp = true
					continue
				}
			}

			if ready {
				if err := CompleteFluxWarmup(ctx, c, obj); err != nil {
					logger.Error(err, "Could not complete Flux warm-up", "resource", obj.GetName())
					stillWarmingUp = true
				} else if timedOut {
					logger.Info("Resumed Flux resource after warm-up timeout",
						"resource", obj.GetName(), "timeout", warmupTimeout)
				}
			} else {
				stillWarmingUp = true
			}

		default:
			// Resource has managed-by label but an unrecognised state transition to
			// warming-up so it is not silently abandoned in a limbo state.
			if _, err := TransitionFluxResourceToWarmingUp(ctx, c, obj, scheduleName, now); err != nil {
				logger.Error(err, "Could not move Flux resource to warming-up from unknown state", "resource", obj.GetName())
			}
			stillWarmingUp = true
		}
	}

	return stillWarmingUp
}
