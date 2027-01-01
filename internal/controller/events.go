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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// recordWorkloadEvent emits a Kubernetes event on the given workload object.
// scheduleKind is the human-readable schedule type used in the message
// ("schedule" for global, "namespace schedule" for NS).
// It is a no-op when recorder is nil, result is nil, result is skipped, or the
// workload's typed pointer field is nil.
func recordWorkloadEvent(recorder events.EventRecorder, w Workload, scheduleName, scheduleKind string, scaleUp bool, result *ScaleResult) {
	if recorder == nil || result == nil || result.Skipped {
		return
	}

	var reason, action, message string
	var obj runtime.Object

	switch w.Type {
	case WorkloadTypeDeployment:
		if w.Deployment == nil {
			return
		}
		obj = w.Deployment
		if scaleUp {
			reason, action = constants.EventReasonScaledUp, constants.EventActionScaleUp
			message = fmt.Sprintf("Scaled up by LightsOut %s %q: replicas %s → %s", scheduleKind, scheduleName, result.PreviousValue, result.NewValue)
		} else {
			reason, action = constants.EventReasonScaledDown, constants.EventActionScaleDown
			message = fmt.Sprintf("Scaled down by LightsOut %s %q: replicas %s → %s", scheduleKind, scheduleName, result.PreviousValue, result.NewValue)
		}
	case WorkloadTypeStatefulSet:
		if w.StatefulSet == nil {
			return
		}
		obj = w.StatefulSet
		if scaleUp {
			reason, action = constants.EventReasonScaledUp, constants.EventActionScaleUp
			message = fmt.Sprintf("Scaled up by LightsOut %s %q: replicas %s → %s", scheduleKind, scheduleName, result.PreviousValue, result.NewValue)
		} else {
			reason, action = constants.EventReasonScaledDown, constants.EventActionScaleDown
			message = fmt.Sprintf("Scaled down by LightsOut %s %q: replicas %s → %s", scheduleKind, scheduleName, result.PreviousValue, result.NewValue)
		}
	case WorkloadTypeCronJob:
		if w.CronJob == nil {
			return
		}
		obj = w.CronJob
		if scaleUp {
			reason, action = "Resumed", "Resume"
			message = fmt.Sprintf("Resumed by LightsOut %s %q", scheduleKind, scheduleName)
		} else {
			reason, action = "Suspended", "Suspend"
			message = fmt.Sprintf("Suspended by LightsOut %s %q", scheduleKind, scheduleName)
		}
	default:
		return
	}

	recorder.Eventf(obj, nil, corev1.EventTypeNormal, reason, action, "%s", message)
}

// recordScalingEvents emits schedule-level Kubernetes events summarising a completed
// scaling pass. It is a no-op when recorder is nil.
func recordScalingEvents(recorder events.EventRecorder, scheduleObj runtime.Object, scaleUp bool, stats lightsoutv1alpha1.WorkloadStats, namespaces []string) {
	if recorder == nil {
		return
	}
	if !scaleUp && stats.DeploymentsScaled+stats.StatefulSetsScaled+stats.CronJobsSuspended > 0 {
		recorder.Eventf(scheduleObj, nil, corev1.EventTypeNormal, constants.EventReasonScaledDown, constants.EventActionScaleDown,
			"Scaled down %d deployments, %d statefulsets, suspended %d cronjobs across %d namespaces",
			stats.DeploymentsScaled, stats.StatefulSetsScaled, stats.CronJobsSuspended, len(namespaces))
	}
	totalManaged := stats.DeploymentsManaged + stats.StatefulSetsManaged + stats.CronJobsManaged
	if scaleUp && totalManaged > 0 {
		recorder.Eventf(scheduleObj, nil, corev1.EventTypeNormal, constants.EventReasonScaledUp, constants.EventActionScaleUp,
			"Scaled up workloads across %d namespaces (managing %d deployments, %d statefulsets, %d cronjobs)",
			len(namespaces), stats.DeploymentsManaged, stats.StatefulSetsManaged, stats.CronJobsManaged)
	}
}

// recordRehearsalEvent emits a Rehearsed event on the schedule with the size of the
// plan. It is a no-op when recorder is nil.
func recordRehearsalEvent(recorder events.EventRecorder, scheduleObj runtime.Object, plan *lightsoutv1alpha1.RehearsalStatus) {
	if recorder == nil {
		return
	}
	recorder.Eventf(scheduleObj, nil, corev1.EventTypeNormal, constants.EventReasonRehearsed, constants.EventActionRehearse,
		"Rehearsal plan changed: the next downscale would change %d workloads and %d other resources, and leave %d running",
		plan.TotalWorkloads, len(plan.Resources), len(plan.Skipped))
}

// recordAlwaysOnNamespaceEvents emits one AlwaysOn event on the schedule for each
// namespace a downscale left running because of the always-on annotation. It is a
// no-op when recorder is nil.
func recordAlwaysOnNamespaceEvents(recorder events.EventRecorder, scheduleObj runtime.Object, namespaces []string) {
	if recorder == nil {
		return
	}
	for _, ns := range namespaces {
		recorder.Eventf(scheduleObj, nil, corev1.EventTypeNormal, constants.EventReasonAlwaysOn, constants.EventActionSkip,
			"Namespace %q left running: the %s annotation is set", ns, constants.AlwaysOnAnnotation)
	}
}

// recordLastCallEvent emits LastCallSent on the schedule, or LastCallFailed when err is
// not nil. It is a no-op when recorder is nil.
func recordLastCallEvent(recorder events.EventRecorder, scheduleObj runtime.Object, notice lastCallNotice, err error) {
	if recorder == nil {
		return
	}
	downscale := notice.DownscaleTime.UTC().Format(time.RFC3339)
	if err != nil {
		recorder.Eventf(scheduleObj, nil, corev1.EventTypeWarning, constants.EventReasonLastCallFailed, constants.EventActionLastCall,
			"Could not send last call for the downscale at %s: %v", downscale, err)
		return
	}
	recorder.Eventf(scheduleObj, nil, corev1.EventTypeNormal, constants.EventReasonLastCallSent, constants.EventActionLastCall,
		"Sent last call for the downscale at %s to %s", downscale, namespaceCount(len(notice.Namespaces)))
}
