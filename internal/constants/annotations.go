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

package constants

const (
	// AnnotationPrefix is the prefix for all LightsOut annotations.
	AnnotationPrefix = "lightsout.techsupport.mk/"

	// LabelPrefix is the prefix for all LightsOut labels.
	LabelPrefix = "lightsout.techsupport.mk/"

	// OriginalReplicasAnnotation stores the original replica count before scaling down.
	OriginalReplicasAnnotation = AnnotationPrefix + "original-replicas"

	// OriginalSuspendAnnotation stores who suspended the CronJob ("lightsout" or "user")
	OriginalSuspendAnnotation = AnnotationPrefix + "original-suspend"

	// OriginalHPAScaleUpPolicyAnnotation stores the HPA's original
	// spec.behavior.scaleUp.selectPolicy value before LightsOut sets it to "Disabled"
	// during downscale. Empty string means the field was absent (default behaviour).
	OriginalHPAScaleUpPolicyAnnotation = AnnotationPrefix + "original-hpa-scale-up-policy"

	// OriginalFieldsAnnotation stores the JSON-encoded original values of the fields
	// LightsOut overwrote on a custom resource during downscale. Each is keyed by the
	// concrete JSON Pointer of the field, so upscale restores them exactly.
	OriginalFieldsAnnotation = AnnotationPrefix + "original-fields"

	// ManagedByAnnotation stores the name of the Schedule managing this workload.
	ManagedByAnnotation = AnnotationPrefix + "managed-by"

	// ManagedByLabel enables server-side filtering for managed workloads (indexed by k8s)
	ManagedByLabel = LabelPrefix + "managed-by"

	// AlwaysOnAnnotation, set to "true" on a Deployment, StatefulSet, CronJob or
	// Namespace, keeps it out of every schedule. Teams set it themselves, without
	// editing the schedule.
	AlwaysOnAnnotation = AnnotationPrefix + "always-on"

	// LightsOnUntilAnnotation, set to an RFC3339 time on a Deployment, StatefulSet,
	// CronJob or Namespace, keeps it up until that time. If the target is down, the
	// schedule wakes it at once.
	LightsOnUntilAnnotation = AnnotationPrefix + "lights-on-until"

	// LightsOffUntilAnnotation, set to an RFC3339 time on a Deployment, StatefulSet,
	// CronJob or Namespace, keeps it down until that time. If the target is up, the
	// schedule scales it down at once.
	LightsOffUntilAnnotation = AnnotationPrefix + "lights-off-until"

	// NightLightAnnotation, set to a replica count on a Deployment or StatefulSet,
	// overrides spec.nightLight for that workload.
	NightLightAnnotation = AnnotationPrefix + "night-light"

	// SuspendedByLightsOut indicates LightsOut suspended the CronJob.
	SuspendedByLightsOut = "lightsout"

	// SuspendedByUser indicates the user suspended the CronJob.
	SuspendedByUser = "user"

	// OperationDownscale represents a downscale operation.
	OperationDownscale = "downscale"

	// OperationUpscale represents an upscale operation.
	OperationUpscale = "upscale"

	// FinalizerName is the finalizer used to ensure cleanup on schedule deletion.
	FinalizerName = AnnotationPrefix + "cleanup"

	// StateLabel signals the downscale state on managed integration resources
	// (ArgoCD Application CRDs, FluxCD Kustomization and HelmRelease resources)
	StateLabel = LabelPrefix + "state"

	// StateDown is the value for StateLabel when the app is downscaled.
	StateDown = "down"

	// StateWarmingUp is the value for StateLabel while upscaled workloads are becoming ready.
	StateWarmingUp = "warming-up"

	// WarmingUpSinceAnnotation stores the RFC3339 timestamp when warming-up began,
	// used to enforce the configurable warmup timeout.
	WarmingUpSinceAnnotation = AnnotationPrefix + "warming-up-since"

	// ArgoCDSyncWaveAnnotation is the ArgoCD annotation that orders resources within a
	// sync. LightsOut reads it off the workloads themselves to order scaling when
	// spec.argoCD.syncWaves is set. It is ArgoCD's own key, not a LightsOut one.
	ArgoCDSyncWaveAnnotation = "argocd.argoproj.io/sync-wave"

	// DefaultArgoCDNamespace is the default namespace where ArgoCD Application CRDs live.
	DefaultArgoCDNamespace = "argocd"

	// DefaultFluxCDNamespace is the default namespace where FluxCD Kustomization
	// and HelmRelease resources live.
	DefaultFluxCDNamespace = "flux-system"

	// DefaultTimezone is the default IANA timezone used when none is specified on a schedule.
	DefaultTimezone = "UTC"

	// DateRangeLayout is the time layout of spec.lightsOff and spec.lightsOn. It has no
	// offset, because the schedule reads each time in spec.timezone.
	DateRangeLayout = "2006-01-02T15:04:05"

	// EventActionScaleUp is the Kubernetes event action string for a scale-up operation.
	EventActionScaleUp = "ScaleUp"

	// EventActionScaleDown is the Kubernetes event action string for a scale-down operation.
	EventActionScaleDown = "ScaleDown"

	// EventReasonScaledUp is the Kubernetes event reason string when workloads are scaled up.
	EventReasonScaledUp = "ScaledUp"

	// EventReasonScaledDown is the Kubernetes event reason string when workloads are scaled down.
	EventReasonScaledDown = "ScaledDown"

	// EventReasonPodsStuckTerminating is the Kubernetes event reason string when
	// pods outlive their termination grace period after a downscale.
	EventReasonPodsStuckTerminating = "PodsStuckTerminating"

	// EventReasonSyncWaveTimeout is the Kubernetes event reason string when a sync
	// wave does not settle within the wave timeout and scaling continues anyway.
	EventReasonSyncWaveTimeout = "SyncWaveTimeout"

	// EventReasonAlwaysOn is the Kubernetes event reason string when a downscale leaves a
	// workload or namespace running because it carries the always-on annotation.
	EventReasonAlwaysOn = "AlwaysOn"

	// EventReasonOverrideIgnored is the Kubernetes event reason string when the schedule
	// ignores a lights-on-until or lights-off-until annotation. The value has expired,
	// does not parse, or both annotations are set.
	EventReasonOverrideIgnored = "OverrideIgnored"

	// ConditionTypeReady is the status condition type reported on schedules after reconcile.
	ConditionTypeReady = "Ready"

	// ConditionReasonReconcileSucceeded is the Ready condition reason after a successful reconcile.
	ConditionReasonReconcileSucceeded = "ReconcileSucceeded"

	// ConditionReasonReconcileFailed is the Ready condition reason after a failed reconcile.
	ConditionReasonReconcileFailed = "ReconcileFailed"

	// ConditionReasonRehearsal is the Ready condition reason while spec.rehearsal is true.
	// The schedule wrote its plan to status.rehearsal and changed nothing.
	ConditionReasonRehearsal = "Rehearsal"

	// EventReasonRehearsed is the Kubernetes event reason string when the rehearsal plan
	// of a schedule changes.
	EventReasonRehearsed = "Rehearsed"

	// EventActionRehearse is the Kubernetes event action string for a rehearsal.
	EventActionRehearse = "Rehearse"

	// EventReasonLastCallSent is the Kubernetes event reason string when the schedule
	// sent its last call before a downscale.
	EventReasonLastCallSent = "LastCallSent"

	// EventReasonLastCallFailed is the Kubernetes event reason string when the schedule
	// could not send its last call. The downscale still runs on time.
	EventReasonLastCallFailed = "LastCallFailed"

	// EventActionLastCall is the Kubernetes event action string for the last call.
	EventActionLastCall = "LastCall"

	// LastCallAddressKey is the key of the webhook URL in the Secret that
	// spec.lastCall.webhook.secretRef names.
	LastCallAddressKey = "address"

	// LastCallTokenKey is the key of the Slack bot token in the Secret that
	// spec.lastCall.webhook.secretRef names, for the slack-bot format.
	LastCallTokenKey = "token"

	// PodNamespaceEnv is the environment variable that holds the namespace the operator
	// runs in. The manifests set it from the downward API.
	PodNamespaceEnv = "POD_NAMESPACE"

	// EventActionCleanup is the Kubernetes event action string for the deletion cleanup.
	EventActionCleanup = "Cleanup"

	// EventActionSkip is the Kubernetes event action string when a downscale leaves something running.
	EventActionSkip = "Skip"

	// EventActionOverride is the Kubernetes event action string for lights-on-until and
	// lights-off-until holds.
	EventActionOverride = "Override"

	// EventReasonCleanupComplete is the Kubernetes event reason string when the deletion
	// cleanup restored every managed workload.
	EventReasonCleanupComplete = "CleanupComplete"

	// EventReasonCleanupPartialFailure is the Kubernetes event reason string when the
	// deletion cleanup could not restore some workloads.
	EventReasonCleanupPartialFailure = "CleanupPartialFailure"

	// EventActionArgoCD is the Kubernetes event action string for ArgoCD integration steps.
	EventActionArgoCD = "ArgoCD"

	// EventActionFluxCD is the Kubernetes event action string for Flux integration steps.
	EventActionFluxCD = "FluxCD"

	// EventActionCustomResource is the Kubernetes event action string for custom resource integration steps.
	EventActionCustomResource = "CustomResource"

	// EventActionSyncWave is the Kubernetes event action string for sync wave steps.
	EventActionSyncWave = "SyncWave"

	// EventReasonArgoCDDiscoveryFailed is the Kubernetes event reason string when the controller could not list ArgoCD Applications.
	EventReasonArgoCDDiscoveryFailed = "ArgoCDDiscoveryFailed"

	// EventReasonFluxCDDiscoveryFailed is the Kubernetes event reason string when the controller could not list Flux resources.
	EventReasonFluxCDDiscoveryFailed = "FluxCDDiscoveryFailed"

	// EventReasonCustomResourceDeleteFailed is the Kubernetes event reason string when the controller could not delete a custom resource.
	EventReasonCustomResourceDeleteFailed = "CustomResourceDeleteFailed"

	// EventReasonCustomResourceDiscoveryFailed is the Kubernetes event reason string when the controller could not list custom resources.
	EventReasonCustomResourceDiscoveryFailed = "CustomResourceDiscoveryFailed"

	// EventReasonCustomResourceDownFailed is the Kubernetes event reason string when the controller could not turn down a custom resource.
	EventReasonCustomResourceDownFailed = "CustomResourceDownFailed"

	// EventReasonCustomResourceUpFailed is the Kubernetes event reason string when the controller could not restore a custom resource.
	EventReasonCustomResourceUpFailed = "CustomResourceUpFailed"

	// EventReasonCustomResourceWarmupTimeout is the Kubernetes event reason string when a custom resource did not become ready before the warm-up timeout.
	EventReasonCustomResourceWarmupTimeout = "CustomResourceWarmupTimeout"
)
