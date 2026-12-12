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
	"math"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// Skip reasons reported on ScaleResult when a workload is not scaled.
const (
	skipReasonDifferentSchedule = "managed by different schedule"
	skipReasonNotManaged        = "not managed by lightsout"
	// skipReasonUserParked marks a workload a user left at zero replicas. LightsOut
	// never claims one, so nothing waits for it either.
	skipReasonUserParked = "already at 0 replicas"
	// skipReasonAlwaysOn marks a workload or namespace that carries the always-on
	// annotation. status.skippedWorkloads shows it.
	skipReasonAlwaysOn = "always-on"
	// skipReasonAtNightLight marks a workload that already runs the night-light replica
	// count or fewer. LightsOut does not claim it.
	skipReasonAtNightLight = "at or below night light"
	// skipReasonAlreadyDown marks a Deployment or StatefulSet that this schedule
	// already scaled down.
	skipReasonAlreadyDown = "already scaled down"
	// skipReasonAlreadyManaged marks a CronJob that this schedule already suspended.
	skipReasonAlreadyManaged = "already managed"
	// skipReasonUserSuspended marks a CronJob a user suspended. LightsOut does not
	// claim it.
	skipReasonUserSuspended = "suspended by user"
	// skipReasonOwned marks a workload that another controller owns. The schedule
	// leaves it to that controller unless spec.includeOwnedWorkloads is set.
	skipReasonOwned = "owned by another controller"
	// skipReasonLightsOnHold marks a workload or namespace that a lights-on-until
	// hold keeps up through the downscale.
	skipReasonLightsOnHold = "lights-on hold"
)

// ScaleResult contains the result of a scaling operation.
type ScaleResult struct {
	Skipped       bool
	SkipReason    string
	PreviousValue string
	NewValue      string
}

// ScaleDeployment scales a deployment up or down based on the period.
// scaleUp=true means restore to original replicas, scaleUp=false means scale to nightLight.
// Upscale ignores nightLight.
// hpaList is the pre-fetched HPA list for the deployment's namespace. Pass nil to skip HPA handling.
func ScaleDeployment(ctx context.Context, c client.Client, deploy *appsv1.Deployment, scheduleName string, scaleUp bool, nightLight int32, hpaList *unstructured.UnstructuredList) (*ScaleResult, error) {
	return scaleReplicas(ctx, c, deploy, "Deployment", deploy.Spec.Replicas, scheduleName, scaleUp, nightLight, hpaList)
}

// ScaleStatefulSet scales a statefulset up or down based on the period.
// scaleUp=true means restore to original replicas, scaleUp=false means scale to nightLight.
// Upscale ignores nightLight.
// hpaList is the pre-fetched HPA list for the statefulset's namespace. Pass nil to skip HPA handling.
func ScaleStatefulSet(ctx context.Context, c client.Client, sts *appsv1.StatefulSet, scheduleName string, scaleUp bool, nightLight int32, hpaList *unstructured.UnstructuredList) (*ScaleResult, error) {
	return scaleReplicas(ctx, c, sts, "StatefulSet", sts.Spec.Replicas, scheduleName, scaleUp, nightLight, hpaList)
}

// scaleReplicas holds the scaling logic shared by Deployments and StatefulSets. The two
// differ only in their kind, so obj is the typed object and replicas is its Spec.Replicas.
func scaleReplicas(ctx context.Context, c client.Client, obj client.Object, kind string, replicas *int32, scheduleName string, scaleUp bool, nightLight int32, hpaList *unstructured.UnstructuredList) (*ScaleResult, error) {
	logger := log.FromContext(ctx).WithValues(strings.ToLower(kind), obj.GetName(), "namespace", obj.GetNamespace())

	annotations := obj.GetAnnotations()
	managedBy := annotations[constants.ManagedByAnnotation]
	originalReplicas := annotations[constants.OriginalReplicasAnnotation]

	if scaleUp {
		return scaleReplicasUp(ctx, c, obj, kind, replicas, scheduleName, managedBy, originalReplicas, hpaList, logger)
	}
	target := nightLightTarget(obj, kind, nightLight, hpaList, logger)
	return scaleReplicasDown(ctx, c, obj, kind, replicas, target, scheduleName, managedBy, originalReplicas, hpaList, logger)
}

// nightLightTarget returns the replica count that a downscale leaves on obj. The
// night-light annotation wins over the schedule's nightLight. An invalid annotation
// falls back to nightLight. If an HPA targets obj, the count goes up to the HPA's
// minReplicas. The HPA scales a target below that floor back up, even with scale-up
// disabled. A target of 0 stays 0, because the HPA stops at zero replicas.
func nightLightTarget(obj client.Object, kind string, nightLight int32, hpaList *unstructured.UnstructuredList, logger logr.Logger) int32 {
	target := nightLight
	if value, ok := obj.GetAnnotations()[constants.NightLightAnnotation]; ok {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n < 0 {
			logger.Info("Found invalid night-light annotation, used spec.nightLight", "value", value, "nightLight", nightLight)
		} else {
			target = int32(n)
		}
	}
	if target == 0 {
		return 0
	}

	hpa := findHPA(hpaList, kind, obj.GetName())
	if hpa == nil {
		return target
	}
	// Unset minReplicas: HPA controller default is 1.
	minReplicas, found, _ := unstructured.NestedInt64(hpa.Object, "spec", "minReplicas")
	if !found {
		minReplicas = 1
	}
	if minReplicas > int64(target) && minReplicas <= math.MaxInt32 {
		logger.Info("Raised night light to HPA minReplicas", "nightLight", target, "minReplicas", minReplicas)
		target = int32(minReplicas)
	}
	return target
}

// replicasDownSkipReason returns the reason a downscale leaves a Deployment or
// StatefulSet as it is, or an empty string when the downscale changes it. The scaler
// and the rehearsal plan both use it, so the two cannot disagree.
//
// Replicas explicitly at 0 with no original-replicas annotation is user-managed, such
// as a maintenance mode. A workload the user parked at zero is not ours to claim.
func replicasDownSkipReason(managedBy, originalReplicas, scheduleName string, current, target int32) string {
	switch {
	case managedBy != "" && managedBy != scheduleName:
		return skipReasonDifferentSchedule
	case originalReplicas != "":
		return skipReasonAlreadyDown
	case current == 0:
		return skipReasonUserParked
	case current <= target:
		return skipReasonAtNightLight
	}
	return ""
}

func scaleReplicasDown(ctx context.Context, c client.Client, obj client.Object, kind string, replicas *int32, target int32, scheduleName, managedBy, originalReplicas string, hpaList *unstructured.UnstructuredList, logger logr.Logger) (*ScaleResult, error) {
	// Nil Spec.Replicas defaults to 1 in Kubernetes. Mirror that for the effective count.
	currentReplicas := ptr.Deref(replicas, 1)
	if reason := replicasDownSkipReason(managedBy, originalReplicas, scheduleName, currentReplicas, target); reason != "" {
		if reason == skipReasonDifferentSchedule {
			logger.Info("Skipped workload", "reason", reason, "managedBy", managedBy)
		} else {
			logger.V(1).Info("Skipped workload", "reason", reason, "replicas", currentReplicas, "nightLight", target)
		}
		return &ScaleResult{Skipped: true, SkipReason: reason}, nil
	}

	// Disable HPA scale-up before replica write, to prevent HPA fight-back.
	// Non-fatal: log the error and continue so workload scaling is never blocked.
	if hpaErr := PatchHPAForDownscale(ctx, c, hpaList, obj.GetNamespace(), kind, obj.GetName(), scheduleName); hpaErr != nil {
		logger.Error(hpaErr, "Could not patch HPA for downscale, continued")
	}

	// Scale down.
	//
	// This patches rather than updates. The workload comes from a List, and an
	// operator that owns it rewrites its status continuously. The copy in hand is
	// therefore often one version behind, and Update fails with "the object has been
	// modified". A merge patch carries no resourceVersion, so it cannot conflict.
	if err := applyMergePatch(ctx, c, obj, objectPatch{
		SetAnnotations: map[string]string{
			constants.OriginalReplicasAnnotation: strconv.Itoa(int(currentReplicas)),
			constants.ManagedByAnnotation:        scheduleName,
		},
		SetLabels: map[string]string{constants.ManagedByLabel: scheduleName},
		Spec:      map[string]any{fieldReplicas: target},
	}); err != nil {
		return nil, err
	}

	logger.Info("Scaled down workload", "from", currentReplicas, "to", target)
	return &ScaleResult{
		PreviousValue: strconv.Itoa(int(currentReplicas)),
		NewValue:      strconv.Itoa(int(target)),
	}, nil
}

func scaleReplicasUp(ctx context.Context, c client.Client, obj client.Object, kind string, current *int32, scheduleName, managedBy, originalReplicas string, hpaList *unstructured.UnstructuredList, logger logr.Logger) (*ScaleResult, error) {
	// Skip if no original-replicas annotation (not managed by us).
	// Still attempt the HPA restore. A controller that crashed after the workload
	// update but before RestoreHPA ran leaves the HPA with scaleUp disabled and
	// dangling annotations. RestoreHPA is a no-op on an HPA with no managed-by
	// annotation, which is the genuine skip case.
	if originalReplicas == "" {
		if hpaErr := RestoreHPA(ctx, c, hpaList, obj.GetNamespace(), kind, obj.GetName(), scheduleName); hpaErr != nil {
			logger.Error(hpaErr, "Could not restore HPA during skip check, continued")
		}
		logger.V(1).Info("Skipped workload", "reason", "no original-replicas annotation")
		return &ScaleResult{Skipped: true, SkipReason: skipReasonNotManaged}, nil
	}

	if managedBy != "" && managedBy != scheduleName {
		logger.Info("Skipped workload", "reason", "managed by another schedule", "managedBy", managedBy)
		return &ScaleResult{Skipped: true, SkipReason: skipReasonDifferentSchedule}, nil
	}

	replicas, err := strconv.ParseInt(originalReplicas, 10, 32)
	if err != nil {
		logger.Info("Found invalid original-replicas annotation, used 1", "value", originalReplicas)
		replicas = 1
	}

	if replicas < math.MinInt32 || replicas > math.MaxInt32 {
		return nil, fmt.Errorf("original replicas value %d overflows int32", replicas)
	}
	replicasInt32 := int32(replicas)
	// Read before patch: patch writes server response back into obj.
	from := ptr.Deref(current, 1)
	if err := applyMergePatch(ctx, c, obj, objectPatch{
		RemoveAnnotations: []string{constants.OriginalReplicasAnnotation, constants.ManagedByAnnotation},
		RemoveLabels:      []string{constants.ManagedByLabel},
		Spec:              map[string]any{fieldReplicas: replicasInt32},
	}); err != nil {
		return nil, err
	}

	// Restore HPA minReplicas after replica write. Non-fatal.
	if hpaErr := RestoreHPA(ctx, c, hpaList, obj.GetNamespace(), kind, obj.GetName(), scheduleName); hpaErr != nil {
		logger.Error(hpaErr, "Could not restore HPA after upscale, continued")
	}

	logger.Info("Scaled up workload", "from", from, "to", replicas)
	return &ScaleResult{
		PreviousValue: strconv.Itoa(int(from)),
		NewValue:      strconv.FormatInt(replicas, 10),
	}, nil
}

// listManagedDeployments returns all Deployments in namespace carrying the managed-by label for scheduleName.
func listManagedDeployments(ctx context.Context, c client.Client, namespace, scheduleName string) ([]appsv1.Deployment, error) {
	var list appsv1.DeploymentList
	if err := c.List(ctx, &list,
		client.InNamespace(namespace),
		client.MatchingLabels{constants.ManagedByLabel: scheduleName},
	); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// listManagedStatefulSets returns all StatefulSets in namespace carrying the managed-by label for scheduleName.
func listManagedStatefulSets(ctx context.Context, c client.Client, namespace, scheduleName string) ([]appsv1.StatefulSet, error) {
	var list appsv1.StatefulSetList
	if err := c.List(ctx, &list,
		client.InNamespace(namespace),
		client.MatchingLabels{constants.ManagedByLabel: scheduleName},
	); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// listManagedCronJobs returns all CronJobs in namespace carrying the managed-by label for scheduleName.
func listManagedCronJobs(ctx context.Context, c client.Client, namespace, scheduleName string) ([]batchv1.CronJob, error) {
	var list batchv1.CronJobList
	if err := c.List(ctx, &list,
		client.InNamespace(namespace),
		client.MatchingLabels{constants.ManagedByLabel: scheduleName},
	); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// ScaleCronJob suspends or resumes a cronjob based on the period.
func ScaleCronJob(ctx context.Context, c client.Client, cj *batchv1.CronJob, scheduleName string, scaleUp bool) (*ScaleResult, error) {
	logger := log.FromContext(ctx).WithValues("cronjob", cj.Name, "namespace", cj.Namespace)

	if cj.Annotations == nil {
		cj.Annotations = make(map[string]string)
	}

	managedBy := cj.Annotations[constants.ManagedByAnnotation]
	originalSuspend := cj.Annotations[constants.OriginalSuspendAnnotation]

	if scaleUp {
		return scaleCronJobUp(ctx, c, cj, scheduleName, managedBy, originalSuspend, logger)
	}
	return scaleCronJobDown(ctx, c, cj, scheduleName, managedBy, originalSuspend, logger)
}

// cronJobDownSkipReason returns the reason a downscale leaves a CronJob as it is, or an
// empty string when the downscale suspends it. A CronJob suspended with no
// original-suspend annotation is user-managed.
func cronJobDownSkipReason(managedBy, originalSuspend, scheduleName string, suspended bool) string {
	switch {
	case managedBy != "" && managedBy != scheduleName:
		return skipReasonDifferentSchedule
	case originalSuspend != "":
		return skipReasonAlreadyManaged
	case suspended:
		return skipReasonUserSuspended
	}
	return ""
}

func scaleCronJobDown(ctx context.Context, c client.Client, cj *batchv1.CronJob, scheduleName, managedBy, originalSuspend string, logger logr.Logger) (*ScaleResult, error) {
	suspended := ptr.Deref(cj.Spec.Suspend, false)
	if reason := cronJobDownSkipReason(managedBy, originalSuspend, scheduleName, suspended); reason != "" {
		if reason == skipReasonDifferentSchedule {
			logger.Info("Skipped CronJob", "reason", reason, "managedBy", managedBy)
		} else {
			logger.V(1).Info("Skipped CronJob", "reason", reason)
		}
		return &ScaleResult{Skipped: true, SkipReason: reason}, nil
	}

	// Suspend the cronjob. Patched rather than updated, for the reason given in scaleReplicasDown.
	if err := applyMergePatch(ctx, c, cj, objectPatch{
		SetAnnotations: map[string]string{
			constants.OriginalSuspendAnnotation: constants.SuspendedByLightsOut,
			constants.ManagedByAnnotation:       scheduleName,
		},
		SetLabels: map[string]string{constants.ManagedByLabel: scheduleName},
		Spec:      map[string]any{fieldSuspend: true},
	}); err != nil {
		return nil, err
	}

	logger.Info("Suspended CronJob")
	return &ScaleResult{
		PreviousValue: "false",
		NewValue:      "true",
	}, nil
}

func scaleCronJobUp(ctx context.Context, c client.Client, cj *batchv1.CronJob, scheduleName, managedBy, originalSuspend string, logger logr.Logger) (*ScaleResult, error) {
	isSuspended := cj.Spec.Suspend != nil && *cj.Spec.Suspend

	// If suspended without annotation, mark as user-owned and skip
	if isSuspended && originalSuspend == "" {
		if err := applyMergePatch(ctx, c, cj, objectPatch{
			SetAnnotations: map[string]string{constants.OriginalSuspendAnnotation: constants.SuspendedByUser},
		}); err != nil {
			return nil, err
		}
		logger.Info("Marked CronJob as user-suspended")
		return &ScaleResult{Skipped: true, SkipReason: "marked as user-suspended"}, nil
	}

	// If marked as user-suspended, never resume
	if originalSuspend == constants.SuspendedByUser {
		logger.V(1).Info("Skipped CronJob", "reason", "user-suspended")
		return &ScaleResult{Skipped: true, SkipReason: "user-suspended"}, nil
	}

	// If not managed by us, skip
	if originalSuspend != constants.SuspendedByLightsOut {
		logger.V(1).Info("Skipped CronJob", "reason", "not managed by lightsout")
		return &ScaleResult{Skipped: true, SkipReason: skipReasonNotManaged}, nil
	}

	if managedBy != "" && managedBy != scheduleName {
		logger.Info("Skipped CronJob", "reason", "managed by another schedule", "managedBy", managedBy)
		return &ScaleResult{Skipped: true, SkipReason: skipReasonDifferentSchedule}, nil
	}

	// Resume the cronjob
	if err := applyMergePatch(ctx, c, cj, objectPatch{
		RemoveAnnotations: []string{constants.OriginalSuspendAnnotation, constants.ManagedByAnnotation},
		RemoveLabels:      []string{constants.ManagedByLabel},
		Spec:              map[string]any{fieldSuspend: false},
	}); err != nil {
		return nil, err
	}

	logger.Info("Resumed CronJob")
	return &ScaleResult{
		PreviousValue: "true",
		NewValue:      "false",
	}, nil
}
