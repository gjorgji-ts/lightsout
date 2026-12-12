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
	"slices"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// Caps on the lists in status.rehearsal. They match the MaxItems markers on the API type.
const (
	maxPlannedWorkloads = 100
	maxPlannedResources = 50
)

// Actions reported in status.rehearsal.resources.
const (
	rehearsalActionSetFields = "setFields"
	rehearsalActionDelete    = "delete"
	rehearsalActionLabel     = "label"
	rehearsalActionSuspend   = "suspend"
)

// rehearsalConfig carries per-reconciler parameters into planRehearsal.
type rehearsalConfig struct {
	// ScheduleName is the name of the schedule CR.
	ScheduleName string
	// Namespaces is the set of namespaces the downscale would scale.
	Namespaces []string
	// TakeOver is true for a namespace schedule. It claims workloads that another
	// schedule owns, so the plan treats them as its own.
	TakeOver bool
	// Skipped holds the namespaces the caller already left out. They go first in the
	// skipped list.
	Skipped []lightsoutv1alpha1.SkippedWorkload
	// Now is the time the plan checks holds against, and the plan's generatedAt.
	Now time.Time
}

// planRehearsal computes what the next downscale would do in cfg.Namespaces, and
// changes nothing. It only reads from the cluster.
//
// The plan follows the scaling pass: always-on workloads and lights-on holds stay up,
// sync waves set the order, and the downscale rate limit sets the batches. A workload
// that this schedule already scaled down is in the plan, because it stays down.
func planRehearsal(
	ctx context.Context,
	c client.Client,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	cfg rehearsalConfig,
) (*lightsoutv1alpha1.RehearsalStatus, error) {
	// No ownership transfer: that is a write.
	workloads, owned, err := collectWorkloads(ctx, c, cfg.Namespaces, core, cfg.ScheduleName, false)
	if err != nil {
		return nil, fmt.Errorf("collecting workloads: %w", err)
	}

	skipped := slices.Clone(cfg.Skipped)
	for _, w := range owned {
		skipped = append(skipped, skippedWorkload(w, skipReasonOwned))
	}
	workloads, alwaysOn := splitAlwaysOn(workloads)
	for _, w := range alwaysOn {
		skipped = append(skipped, skippedWorkload(w, skipReasonAlwaysOn))
	}

	// A lights-off hold points the same way as the downscale, so only lights-on stays up.
	// Plan ignores invalid hold without event. Scaling pass reports it.
	scheduled := make([]Workload, 0, len(workloads))
	for _, w := range workloads {
		if h, ok, _ := parseHold(workloadAnnotations(w), cfg.Now); ok && h.up {
			skipped = append(skipped, skippedWorkload(w, skipReasonLightsOnHold))
			continue
		}
		scheduled = append(scheduled, w)
	}

	wavesEnabled, _ := syncWaveSettings(core)
	if wavesEnabled {
		sortWorkloadsByWave(scheduled, false)
	}
	batchSize := 0
	if rl := core.DownscaleRateLimit; rl != nil && rl.BatchSize != nil && *rl.BatchSize > 0 {
		batchSize = *rl.BatchSize
	}

	hpaLists := make(map[string]*unstructured.UnstructuredList, len(cfg.Namespaces))
	for _, ns := range cfg.Namespaces {
		list, err := listHPAs(ctx, c, ns)
		if err != nil {
			log.FromContext(ctx).Error(err, "Could not list HPAs, planned without HPA floor", "namespace", ns)
			continue
		}
		hpaLists[ns] = list
	}

	plan := &lightsoutv1alpha1.RehearsalStatus{GeneratedAt: metav1.Time{Time: cfg.Now}}
	pending := 0
	for _, w := range scheduled {
		entry, down, reason := planWorkload(ctx, w, cfg, core.NightLight, hpaLists[w.Namespace])
		if reason != "" {
			skipped = append(skipped, skippedWorkload(w, reason))
			continue
		}
		if wavesEnabled {
			entry.Wave = ptr.To(syncWave(w))
		}
		// Workloads already down take no batch budget in the scaling pass.
		if batchSize > 0 && !down {
			entry.Batch = pending/batchSize + 1
			pending++
		}
		plan.TotalWorkloads++
		if len(plan.Workloads) < maxPlannedWorkloads {
			plan.Workloads = append(plan.Workloads, entry)
		}
	}

	resources, err := planResources(ctx, c, core, cfg.Namespaces)
	if err != nil {
		return nil, err
	}
	if len(resources) > maxPlannedResources {
		resources = resources[:maxPlannedResources]
	}
	plan.Resources = resources
	plan.Skipped = skippedStatus(nil, skipped)
	return plan, nil
}

// planWorkload returns the plan entry of one workload and whether this schedule already
// scaled it down. A non-empty reason means the downscale leaves the workload as it is.
func planWorkload(
	ctx context.Context,
	w Workload,
	cfg rehearsalConfig,
	nightLight int32,
	hpaList *unstructured.UnstructuredList,
) (entry lightsoutv1alpha1.PlannedWorkload, down bool, reason string) {
	obj := workloadObject(w)
	annotations := obj.GetAnnotations()
	managedBy := annotations[constants.ManagedByAnnotation]
	if cfg.TakeOver && managedBy != "" {
		managedBy = cfg.ScheduleName
	}
	entry = lightsoutv1alpha1.PlannedWorkload{Kind: string(w.Type), Namespace: w.Namespace, Name: w.Name}

	var replicas *int32
	switch w.Type {
	case WorkloadTypeDeployment:
		replicas = w.Deployment.Spec.Replicas
	case WorkloadTypeStatefulSet:
		replicas = w.StatefulSet.Spec.Replicas
	case WorkloadTypeCronJob:
		entry.From, entry.To = strconv.FormatBool(false), strconv.FormatBool(true)
		reason = cronJobDownSkipReason(managedBy, annotations[constants.OriginalSuspendAnnotation],
			cfg.ScheduleName, ptr.Deref(w.CronJob.Spec.Suspend, false))
		if reason == skipReasonAlreadyManaged {
			return entry, true, ""
		}
		return entry, false, reason
	}

	current := ptr.Deref(replicas, 1)
	original := annotations[constants.OriginalReplicasAnnotation]
	target := nightLightTarget(obj, string(w.Type), nightLight, hpaList, log.FromContext(ctx))
	reason = replicasDownSkipReason(managedBy, original, cfg.ScheduleName, current, target)
	if reason == skipReasonAlreadyDown {
		entry.From, entry.To = original, strconv.Itoa(int(current))
		return entry, true, ""
	}
	entry.From, entry.To = strconv.Itoa(int(current)), strconv.Itoa(int(target))
	return entry, false, reason
}

// planResources lists the custom resources, ArgoCD Applications and Flux resources that
// the downscale would change in the given namespaces.
func planResources(
	ctx context.Context,
	c client.Client,
	core *lightsoutv1alpha1.LightsOutScheduleCore,
	namespaces []string,
) ([]lightsoutv1alpha1.PlannedResource, error) {
	var out []lightsoutv1alpha1.PlannedResource
	add := func(objs []unstructured.Unstructured, action string) {
		for i := range objs {
			out = append(out, lightsoutv1alpha1.PlannedResource{
				Kind: objs[i].GetKind(), Namespace: objs[i].GetNamespace(), Name: objs[i].GetName(), Action: action,
			})
		}
	}

	for i := range core.CustomResources {
		cr := &core.CustomResources[i]
		objs, err := DiscoverCustomResources(ctx, c, cr, namespaces)
		if err != nil {
			return nil, fmt.Errorf("listing %s custom resources: %w", cr.Kind, err)
		}
		action := rehearsalActionSetFields
		if cr.Delete {
			action = rehearsalActionDelete
		}
		add(objs, action)
	}
	if core.ArgoCD != nil {
		apps, err := DiscoverArgoCDApps(ctx, c, core.ArgoCD, namespaces)
		if err != nil {
			return nil, fmt.Errorf("listing ArgoCD applications: %w", err)
		}
		add(apps, rehearsalActionLabel)
	}
	if core.FluxCD != nil {
		resources, err := DiscoverFluxResources(ctx, c, core.FluxCD, namespaces)
		if err != nil {
			return nil, fmt.Errorf("listing Flux resources: %w", err)
		}
		add(resources, rehearsalActionSuspend)
	}
	return out, nil
}

// splitLightsOnNamespaces drops the namespaces that a lights-on-until hold keeps up,
// and returns them as skipped entries.
func splitLightsOnNamespaces(
	namespaces []string,
	holds map[string]hold,
) (kept []string, skipped []lightsoutv1alpha1.SkippedWorkload) {
	for _, ns := range namespaces {
		if h, ok := holds[ns]; ok && h.up {
			skipped = append(skipped, namespaceSkipped(ns, skipReasonLightsOnHold))
			continue
		}
		kept = append(kept, ns)
	}
	return kept, skipped
}

// skippedWorkload returns the skipped entry of a workload.
func skippedWorkload(w Workload, reason string) lightsoutv1alpha1.SkippedWorkload {
	return lightsoutv1alpha1.SkippedWorkload{Kind: string(w.Type), Namespace: w.Namespace, Name: w.Name, Reason: reason}
}

// namespaceSkipped returns the skipped entry of a namespace.
func namespaceSkipped(ns, reason string) lightsoutv1alpha1.SkippedWorkload {
	return lightsoutv1alpha1.SkippedWorkload{Kind: "Namespace", Name: ns, Reason: reason}
}

// rehearsalChanged reports whether plan differs from prev in anything but the time
// the schedule computed it.
func rehearsalChanged(prev, plan *lightsoutv1alpha1.RehearsalStatus) bool {
	if prev == nil {
		return true
	}
	a, b := *prev, *plan
	a.GeneratedAt, b.GeneratedAt = metav1.Time{}, metav1.Time{}
	return !equality.Semantic.DeepEqual(a, b)
}

// rehearsalCondition returns the Ready condition of a schedule in rehearsal.
func rehearsalCondition(generation int64) metav1.Condition {
	return metav1.Condition{
		Type:               constants.ConditionTypeReady,
		Status:             metav1.ConditionTrue,
		Reason:             constants.ConditionReasonRehearsal,
		Message:            "Rehearsal: the plan of the next downscale is in status.rehearsal, nothing was changed",
		ObservedGeneration: generation,
	}
}
