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

package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkloadType represents a type of Kubernetes workload.
// +kubebuilder:validation:Enum=Deployment;StatefulSet;CronJob
type WorkloadType string

const (
	WorkloadTypeDeployment  WorkloadType = "Deployment"
	WorkloadTypeStatefulSet WorkloadType = "StatefulSet"
	WorkloadTypeCronJob     WorkloadType = "CronJob"
)

// ScheduleState represents the current scaling state.
// +kubebuilder:validation:Enum=Up;Down;Unknown
type ScheduleState string

const (
	ScheduleStateUp      ScheduleState = "Up"
	ScheduleStateDown    ScheduleState = "Down"
	ScheduleStateUnknown ScheduleState = "Unknown"
)

// RateLimitConfig defines rate limiting for scaling operations.
type RateLimitConfig struct {
	// BatchSize is the number of workloads to process before waiting.
	// If not set, all workloads are processed at once (no rate limiting).
	// +kubebuilder:validation:Minimum=1
	// +optional
	BatchSize *int `json:"batchSize,omitempty"`

	// DelayBetweenBatches is the duration to wait between batches.
	// Only applies when BatchSize is set.
	// +optional
	DelayBetweenBatches *metav1.Duration `json:"delayBetweenBatches,omitempty"`
}

// ScalingProgress tracks progress during batched scaling operations.
type ScalingProgress struct {
	// Total number of workloads to scale.
	Total int `json:"total"`

	// Completed is the number of workloads successfully scaled.
	Completed int `json:"completed"`

	// Failed is the number of workloads that failed to scale.
	Failed int `json:"failed"`

	// InProgress indicates whether scaling is currently in progress.
	InProgress bool `json:"inProgress"`
}

// WaveProgress records which ArgoCD sync wave scaling is waiting on and since when,
// so the wave timeout survives the requeue between reconciles.
//
// It also records how far scaling has advanced. A wave the controller has already moved
// past is never waited on again in the same direction. A wave that timed out therefore
// cannot restart its clock on the next reconcile and stall the schedule for good. The
// record is dropped when the schedule changes direction, because the wave order reverses
// with it.
type WaveProgress struct {
	// Wave is the sync wave whose workloads must settle before the next wave is scaled.
	Wave int `json:"wave"`

	// Since is when the wait for this wave began.
	Since metav1.Time `json:"since"`
}

// WorkloadStats contains statistics about managed workloads.
type WorkloadStats struct {
	// DeploymentsManaged is the total number of deployments being managed.
	DeploymentsManaged int `json:"deploymentsManaged,omitempty"`

	// DeploymentsScaled is the number of deployments currently scaled to 0.
	DeploymentsScaled int `json:"deploymentsScaled,omitempty"`

	// StatefulSetsManaged is the total number of statefulsets being managed.
	StatefulSetsManaged int `json:"statefulsetsManaged,omitempty"`

	// StatefulSetsScaled is the number of statefulsets currently scaled to 0.
	StatefulSetsScaled int `json:"statefulsetsScaled,omitempty"`

	// CronJobsManaged is the total number of cronjobs being managed.
	CronJobsManaged int `json:"cronjobsManaged,omitempty"`

	// CronJobsSuspended is the number of cronjobs currently suspended by us.
	CronJobsSuspended int `json:"cronjobsSuspended,omitempty"`
}

// SkippedWorkload is a workload or namespace the schedule left running on purpose.
type SkippedWorkload struct {
	// Kind is Deployment, StatefulSet, CronJob or Namespace.
	Kind string `json:"kind"`

	// Namespace of the workload. Empty for a Namespace entry.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Name of the workload or namespace.
	Name string `json:"name"`

	// Reason the schedule skipped it, for example always-on.
	Reason string `json:"reason"`
}

// PlannedWorkload is one workload that the next downscale would change.
type PlannedWorkload struct {
	// Kind is Deployment, StatefulSet or CronJob.
	Kind string `json:"kind"`

	// Namespace of the workload.
	Namespace string `json:"namespace"`

	// Name of the workload.
	Name string `json:"name"`

	// Wave is the ArgoCD sync wave of the workload. It is present only when
	// spec.argoCD.syncWaves is on. A pointer keeps wave 0 in the output.
	// +optional
	Wave *int `json:"wave,omitempty"`

	// Batch is the batch that scales the workload, counted from 1. It is set only
	// when spec.downscaleRateLimit.batchSize is set and the workload is not down yet.
	// +optional
	Batch int `json:"batch,omitempty"`

	// From is the current replica count, or "false" for the suspend field of a
	// CronJob. For a workload that this schedule already scaled down, it is the
	// replica count that the next upscale restores.
	From string `json:"from"`

	// To is the replica count after the downscale, or "true" for a CronJob.
	To string `json:"to"`
}

// PlannedResource is one custom resource, ArgoCD Application or Flux resource that
// the next downscale would change.
type PlannedResource struct {
	// Kind of the resource.
	Kind string `json:"kind"`

	// Namespace of the resource.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Name of the resource.
	Name string `json:"name"`

	// Action is what the downscale does to the resource: setFields or delete for a
	// custom resource, label for an ArgoCD Application, suspend for a Flux resource.
	Action string `json:"action"`
}

// RehearsalStatus is the plan of the next downscale, for a schedule in rehearsal.
type RehearsalStatus struct {
	// GeneratedAt is the time the schedule computed the plan.
	GeneratedAt metav1.Time `json:"generatedAt"`

	// TotalWorkloads is the number of workloads that the downscale would change.
	// It is also correct when the workloads list is cut off.
	TotalWorkloads int `json:"totalWorkloads"`

	// Workloads lists the workloads that the downscale would change, in the order
	// it scales them. The list holds at most 100 entries.
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Workloads []PlannedWorkload `json:"workloads,omitempty"`

	// Resources lists the custom resources, ArgoCD Applications and Flux resources
	// that the downscale would change. The list holds at most 50 entries.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Resources []PlannedResource `json:"resources,omitempty"`

	// Skipped lists the workloads and namespaces that the downscale would leave
	// running, with the reason. Namespaces come first. The list holds at most 50
	// entries.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Skipped []SkippedWorkload `json:"skipped,omitempty"`
}

// OverrideMode is the state a hold annotation keeps its target in.
// +kubebuilder:validation:Enum=LightsOn;LightsOff
type OverrideMode string

const (
	// OverrideModeLightsOn keeps the target up. The lights-on-until annotation sets it.
	OverrideModeLightsOn OverrideMode = "LightsOn"
	// OverrideModeLightsOff keeps the target down. The lights-off-until annotation sets it.
	OverrideModeLightsOff OverrideMode = "LightsOff"
)

// Override is a workload or namespace that a lights-on-until or lights-off-until
// annotation holds up or down until a set time.
type Override struct {
	// Kind is Deployment, StatefulSet, CronJob or Namespace.
	Kind string `json:"kind"`

	// Namespace of the workload. Empty for a Namespace entry.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Name of the workload or namespace.
	Name string `json:"name"`

	// Mode is LightsOn or LightsOff.
	Mode OverrideMode `json:"mode"`

	// Until is the time the hold ends. After it, the target follows the schedule again.
	Until metav1.Time `json:"until"`
}

// ArgoCDConfig configures optional ArgoCD Application CRD labeling.
// When present, lightsout labels ArgoCD Application CRDs to signal
// downscale state, preventing false alerts in ArgoCD UIs.
type ArgoCDConfig struct {
	// Namespace where ArgoCD Application CRDs live.
	// +kubebuilder:default=argocd
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// WarmupTimeout is how long to keep the warming-up label on ArgoCD Application
	// CRDs after upscale before removing it regardless of pod readiness.
	// This prevents ArgoCD alerts from firing while pods are starting up.
	// Defaults to 10 minutes.
	//
	// It is also the cap on how long each sync wave is waited for when SyncWaves
	// is set.
	// +kubebuilder:default="10m"
	// +optional
	WarmupTimeout *metav1.Duration `json:"warmupTimeout,omitempty"`

	// SyncWaves orders scaling by the argocd.argoproj.io/sync-wave annotation that
	// ArgoCD applies to the workloads themselves: ascending on upscale, descending
	// on downscale. Workloads without the annotation are wave 0.
	//
	// Each wave must settle before the next one starts. On upscale that means every
	// replica ready. On downscale it means every pod gone. A database therefore
	// comes back before the applications that query it, and goes down after them.
	// A wave that does not settle within WarmupTimeout is given up on, and the next
	// wave starts anyway.
	//
	// This stretches the transition. The schedule reconciles every 30 seconds while
	// a wave is in flight, and the full upscale takes as long as its slowest wave
	// chain. Leave it off unless out-of-order startup actually causes trouble.
	// +kubebuilder:default=false
	// +optional
	SyncWaves bool `json:"syncWaves,omitempty"`
}

// FluxCDConfig configures optional FluxCD Kustomization and HelmRelease suspension.
// When present, lightsout suspends matching Flux resources during downscale to prevent
// reconciliation from restoring scaled-down workloads.
type FluxCDConfig struct {
	// Namespace excluded from the co-located resource search. Resources in this
	// namespace without spec.targetNamespace are skipped because they are system
	// resources, not co-located workload deployments. Defaults to flux-system.
	// +kubebuilder:default=flux-system
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// WarmupTimeout is how long to keep Flux resources suspended after upscale
	// before resuming them regardless of pod readiness.
	// Defaults to 10 minutes.
	// +kubebuilder:default="10m"
	// +optional
	WarmupTimeout *metav1.Duration `json:"warmupTimeout,omitempty"`
}

// FieldPatch sets a single field on a custom resource during downscale.
// The previous value is captured, so upscale restores it exactly. This matters
// for a replica count whose desired value lives in Git, not in the schedule.
type FieldPatch struct {
	// Path is an RFC 6901 JSON Pointer to the field, for example
	// "/spec/replicas" or "/metadata/annotations/cnpg.io~1hibernation".
	// Inside a segment, "~1" escapes a literal "/" and "~0" a literal "~".
	//
	// A "*" segment matches every element of an array, or every key of an
	// object. "/spec/nodeSets/*/count" therefore targets every node set,
	// whatever their order.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:Pattern=`^/.*$`
	Path string `json:"path"`

	// Value is the value written to Path during downscale.
	// +kubebuilder:validation:Required
	Value apiextensionsv1.JSON `json:"value"`
}

// FieldMatch asserts that a field on a custom resource holds a given value.
type FieldMatch struct {
	// Path is an RFC 6901 JSON Pointer to the field, for example "/status/phase"
	// or "/status/conditions/0/status". "~1" escapes a literal "/" inside a
	// segment, and "~0" a literal "~".
	//
	// A "*" segment matches every element of an array or every key of an
	// object, and every match must then hold the value. A path that matches
	// nothing, or a field that is absent, does not hold.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:Pattern=`^/.*$`
	Path string `json:"path"`

	// Value is the value the field must hold.
	// +kubebuilder:validation:Required
	Value apiextensionsv1.JSON `json:"value"`
}

// CustomResourceConfig declares how to turn one kind of operator-managed custom
// resource off during the downscale window.
//
// A workload an operator created carries a controller owner reference, so the
// scaler skips it (see IncludeOwnedWorkloads). The operator would reconcile its
// replica count straight back. Turning the operator's own custom resource off is
// the supported way to stop them.
type CustomResourceConfig struct {
	// Group is the API group of the custom resource, for example
	// "postgresql.cnpg.io". Empty means the core group.
	// +optional
	Group string `json:"group,omitempty"`

	// Version is the API version of the custom resource, for example "v1".
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Version string `json:"version"`

	// Kind is the kind of the custom resource, for example "Cluster".
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`

	// Name targets a single resource by name. When empty, every resource of
	// this kind in the schedule's target namespaces is targeted.
	// +optional
	Name string `json:"name,omitempty"`

	// MatchLabels narrows which resources of this kind are targeted.
	// +optional
	MatchLabels map[string]string `json:"matchLabels,omitempty"`

	// SetFields are applied on downscale and reverted on upscale.
	// +optional
	SetFields []FieldPatch `json:"setFields,omitempty"`

	// ReadyWhen declares how this kind reports that it is serving again. Use it
	// for an operator whose custom resource carries neither a status condition
	// of type Ready nor status.observedGeneration. Every entry must hold before
	// upscale lets the application workloads through.
	//
	// When omitted, those two conventions are used instead, and a resource
	// publishing neither is judged only by the workloads in its namespace.
	//
	// This decides when the warmup gate opens. Point it at a status field the
	// operator writes once the service accepts connections, not at one it sets
	// as soon as it starts working.
	// +optional
	ReadyWhen []FieldMatch `json:"readyWhen,omitempty"`

	// Delete removes matching resources on downscale instead of patching them,
	// relying on the owning operator to recreate them on upscale. This exists
	// for operators that offer no off switch. Strimzi is one: to stop a Kafka
	// cluster, the documented way is to pause reconciliation, then delete the
	// StrimziPodSet resources.
	//
	// Nothing is restored on upscale: recreating the resource is the operator's
	// job once it resumes reconciling. Entries are processed in declaration
	// order, so the entry that pauses the operator must come before the entry
	// that deletes what it manages.
	//
	// Only use this for resources the owning operator rebuilds from a durable
	// spec. Deleting a resource that holds the only copy of its configuration
	// loses it permanently.
	// +optional
	Delete bool `json:"delete,omitempty"`
}

// DateRange is a named range of wall-clock time in spec.timezone. It starts at From
// and ends just before To.
type DateRange struct {
	// Name identifies the range, for example "new-year".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +required
	Name string `json:"name"`

	// From is the start of the range in the form 2006-01-02T15:04:05, with no
	// offset. The schedule reads it in spec.timezone.
	// +kubebuilder:validation:Pattern=`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$`
	// +required
	From string `json:"from"`

	// To is the end of the range in the same form as From. It must be after From.
	// The range does not include To.
	// +kubebuilder:validation:Pattern=`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$`
	// +required
	To string `json:"to"`
}

// Shift is a named window between an upscale and a downscale cron expression.
type Shift struct {
	// Name identifies the shift, for example "weekdays".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +required
	Name string `json:"name"`

	// Upscale is the cron expression for the start of the shift.
	// +kubebuilder:validation:MinLength=1
	// +required
	Upscale string `json:"upscale"`

	// Downscale is the cron expression for the end of the shift.
	// +kubebuilder:validation:MinLength=1
	// +required
	Downscale string `json:"downscale"`
}

// LastCallFormat is the JSON shape of a last call.
// +kubebuilder:validation:Enum=generic;slack;slack-bot;teams
type LastCallFormat string

const (
	// LastCallFormatGeneric sends the schedule, namespaces, downscale time and keep-on
	// command as plain JSON fields, plus a one-line text field.
	LastCallFormatGeneric LastCallFormat = "generic"
	// LastCallFormatSlack sends a Slack incoming webhook message.
	LastCallFormatSlack LastCallFormat = "slack"
	// LastCallFormatSlackBot posts a Slack message with a bot token through the
	// chat.postMessage API. One token can post to every channel that the bot can use.
	LastCallFormatSlackBot LastCallFormat = "slack-bot"
	// LastCallFormatTeams sends an Adaptive Card for a Microsoft Teams Workflows webhook.
	LastCallFormatTeams LastCallFormat = "teams"
)

// LastCallConfig configures the notice a schedule sends before each downscale.
type LastCallConfig struct {
	// Before is how long before the downscale the schedule sends the last call,
	// for example 15m. The webhook accepts at most 24h.
	// +required
	Before metav1.Duration `json:"before"`

	// Webhook is where the schedule sends the last call.
	// +required
	Webhook LastCallWebhook `json:"webhook"`
}

// LastCallWebhook names the receiver of a last call.
type LastCallWebhook struct {
	// Format is the JSON shape of the request body. The default generic shape
	// suits any receiver that reads JSON.
	// +kubebuilder:default=generic
	// +optional
	Format LastCallFormat `json:"format,omitempty"`

	// SecretRef names the Secret of the receiver. For the slack-bot format, its token
	// key holds the Slack bot token. For the other formats, its address key holds the
	// webhook URL.
	// +required
	SecretRef LastCallSecretRef `json:"secretRef"`

	// Channel is the Slack channel ID or name that the slack-bot format posts to, for
	// example C0123456789 or #platform. The slack-bot format requires it. The other
	// formats must leave it empty.
	// +optional
	Channel string `json:"channel,omitempty"`
}

// LastCallSecretRef names a Secret.
type LastCallSecretRef struct {
	// Name is the name of the Secret.
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`

	// Namespace is the namespace of the Secret. A LightsOutSchedule must set it.
	// A LightsOutNamespaceSchedule may leave it empty to read the Secret from its own
	// namespace, or set the operator namespace to use a Secret that the cluster
	// admin shares with every team.
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// LastCallResult is the outcome of a last call.
type LastCallResult string

const (
	// LastCallResultSent means the receiver answered with a 2xx status.
	LastCallResultSent LastCallResult = "Sent"
	// LastCallResultFailed means the schedule could not send the last call.
	LastCallResultFailed LastCallResult = "Failed"
)

// LastCallStatus records the last call for one downscale.
type LastCallStatus struct {
	// DownscaleTime is the downscale that the last call announced. The schedule
	// sends one last call for each downscale time.
	// +required
	DownscaleTime metav1.Time `json:"downscaleTime"`

	// SentTime is when the schedule tried to send the last call.
	// +required
	SentTime metav1.Time `json:"sentTime"`

	// Result is Sent or Failed.
	// +required
	Result LastCallResult `json:"result"`

	// Message tells why the last call failed. It is empty after a sent last call.
	// +optional
	Message string `json:"message,omitempty"`
}

// LightsOutScheduleCore contains the shared scheduling fields used by both
// LightsOutSchedule and LightsOutNamespaceSchedule.
type LightsOutScheduleCore struct {
	// Upscale is the cron expression for when to scale workloads up. Set Upscale
	// and Downscale, or set Shifts, but not both.
	// +optional
	Upscale string `json:"upscale,omitempty"`

	// Downscale is the cron expression for when to scale workloads down. Set it
	// together with Upscale.
	// +optional
	Downscale string `json:"downscale,omitempty"`

	// Shifts lists windows in which the schedule is up. The schedule is up when
	// at least one shift is up. Use Shifts in place of Upscale and Downscale, for
	// example for weekday nights and a different weekend window.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=20
	// +optional
	Shifts []Shift `json:"shifts,omitempty"`

	// Timezone is the IANA timezone for interpreting cron expressions. A cron time
	// that falls in a skipped daylight saving hour fires at the end of that hour.
	// A cron time in a repeated hour fires once, in the second pass.
	// +kubebuilder:default="UTC"
	// +optional
	Timezone string `json:"timezone,omitempty"`

	// LightsOff lists date ranges in which the schedule stays down, whatever the
	// cron expressions say. Use it for public holidays and company shutdowns.
	// LightsOn wins over LightsOff where two ranges overlap.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=50
	// +optional
	LightsOff []DateRange `json:"lightsOff,omitempty"`

	// LightsOn lists date ranges in which the schedule stays up, whatever the cron
	// expressions and LightsOff say. Use it for a release week. The lights-on-until
	// and lights-off-until annotations still win over LightsOn.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=50
	// +optional
	LightsOn []DateRange `json:"lightsOn,omitempty"`

	// Suspend pauses all scaling operations when true.
	// +kubebuilder:default=false
	// +optional
	Suspend bool `json:"suspend,omitempty"`

	// Rehearsal makes the schedule compute the plan of its next downscale without
	// changing anything. The plan goes to status.rehearsal. The schedule does not
	// touch workloads, HPAs, custom resources, ArgoCD Applications or Flux
	// resources. Workloads that the schedule scaled down before stay down. When
	// Rehearsal goes back to false, the next reconcile applies the schedule.
	// +kubebuilder:default=false
	// +optional
	Rehearsal bool `json:"rehearsal,omitempty"`

	// LastCall sends a webhook notice before each downscale. The notice names the
	// namespaces and holds a kubectl command that keeps them on. A failed notice
	// never blocks or delays the downscale.
	// +optional
	LastCall *LastCallConfig `json:"lastCall,omitempty"`

	// WorkloadTypes specifies which workload types to manage
	// If empty, all types are managed (Deployment, StatefulSet, CronJob)
	// +optional
	WorkloadTypes []WorkloadType `json:"workloadTypes,omitempty"`

	// ExcludeLabels skips workloads matching these labels.
	// +optional
	ExcludeLabels *metav1.LabelSelector `json:"excludeLabels,omitempty"`

	// IncludeOwnedWorkloads allows scaling workloads that are controlled by
	// another controller (they carry a controller owner reference, e.g. a
	// StatefulSet created by a database operator from its own CRD).
	//
	// By default these are skipped. The owning controller reconciles the replica
	// count back from its custom resource, so LightsOut would scale the workload
	// to zero only to have it restored. Worse, its own annotations then make the
	// next reconcile treat the workload as already scaled down.
	//
	// Set this to true only when the owning controller is already paused by other
	// means, such as an operator-specific pause or suspend annotation. Nothing
	// then fights the scaling.
	// +kubebuilder:default=false
	// +optional
	IncludeOwnedWorkloads bool `json:"includeOwnedWorkloads,omitempty"`

	// NightLight is the replica count that a downscale leaves on each Deployment
	// and StatefulSet. The default 0 scales them to zero. A workload that already
	// runs NightLight replicas or fewer stays as it is. The annotation
	// lightsout.techsupport.mk/night-light overrides the value on one workload.
	// If an HPA targets the workload, the count does not go below the HPA's
	// minReplicas. The HPA scales a target below that floor back up.
	// +kubebuilder:validation:Minimum=0
	// +optional
	NightLight int32 `json:"nightLight,omitempty"`

	// UpscaleRateLimit configures rate limiting when scaling up.
	// If not set, all workloads are scaled up at once.
	// +optional
	UpscaleRateLimit *RateLimitConfig `json:"upscaleRateLimit,omitempty"`

	// DownscaleRateLimit configures rate limiting when scaling down.
	// If not set, all workloads are scaled down at once.
	// +optional
	DownscaleRateLimit *RateLimitConfig `json:"downscaleRateLimit,omitempty"`

	// ArgoCD enables labeling of ArgoCD Application CRDs during scaling
	// operations to signal downscale state. When nil (omitted), ArgoCD
	// integration is disabled.
	// +optional
	ArgoCD *ArgoCDConfig `json:"argoCD,omitempty"`

	// FluxCD enables suspension of FluxCD Kustomization and HelmRelease resources
	// during scaling operations to prevent reconciliation from fighting scale-down.
	// When nil (omitted), FluxCD integration is disabled.
	// +optional
	FluxCD *FluxCDConfig `json:"fluxCD,omitempty"`

	// CustomResources turns operator-managed custom resources off during the
	// downscale window and restores them on upscale. Each entry names one kind
	// and the fields to set on it.
	//
	// Custom resources are turned off before the workloads are scaled down, and
	// restored before they are scaled up. A database or a message broker is
	// therefore on its way back before the applications that depend on it start.
	// +optional
	CustomResources []CustomResourceConfig `json:"customResources,omitempty"`

	// CustomResourceWarmupTimeout bounds how long upscale waits for restored
	// custom resources to report ready before scaling application workloads up
	// anyway. Only applies when CustomResources is set. Defaults to 10 minutes.
	// +kubebuilder:default="10m"
	// +optional
	CustomResourceWarmupTimeout *metav1.Duration `json:"customResourceWarmupTimeout,omitempty"`
}

// LightsOutScheduleSpec defines the desired state of LightsOutSchedule.
type LightsOutScheduleSpec struct {
	LightsOutScheduleCore `json:",inline"`

	// NamespaceSelector selects namespaces by label.
	// +optional
	NamespaceSelector *metav1.LabelSelector `json:"namespaceSelector,omitempty"`

	// Namespaces is an explicit list of namespace names to manage.
	// +optional
	Namespaces []string `json:"namespaces,omitempty"`

	// ExcludeNamespaces is a list of namespaces to exclude from management.
	// +optional
	ExcludeNamespaces []string `json:"excludeNamespaces,omitempty"`
}

// LightsOutScheduleStatus defines the observed state of LightsOutSchedule.
type LightsOutScheduleStatus struct {
	// State is the current scaling state (Up, Down, or Unknown)
	// +optional
	State ScheduleState `json:"state,omitempty"`

	// LastUpscaleTime is the last time workloads were scaled up.
	// +optional
	LastUpscaleTime *metav1.Time `json:"lastUpscaleTime,omitempty"`

	// LastDownscaleTime is the last time workloads were scaled down.
	// +optional
	LastDownscaleTime *metav1.Time `json:"lastDownscaleTime,omitempty"`

	// NextUpscaleTime is the next scheduled upscale time.
	// +optional
	NextUpscaleTime *metav1.Time `json:"nextUpscaleTime,omitempty"`

	// NextDownscaleTime is the next scheduled downscale time.
	// +optional
	NextDownscaleTime *metav1.Time `json:"nextDownscaleTime,omitempty"`

	// ObservedGeneration is the generation last processed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Namespaces is the list of namespaces currently being managed.
	// +optional
	Namespaces []string `json:"namespaces,omitempty"`

	// WorkloadStats contains statistics about managed workloads.
	// +optional
	WorkloadStats WorkloadStats `json:"workloadStats,omitempty"`

	// ScalingProgress shows progress during batched scaling operations.
	// Only present while scaling is in progress.
	// +optional
	ScalingProgress *ScalingProgress `json:"scalingProgress,omitempty"`

	// WaveProgress shows which ArgoCD sync wave scaling has reached.
	// Only present when spec.argoCD.syncWaves is set.
	// +optional
	WaveProgress *WaveProgress `json:"waveProgress,omitempty"`

	// StuckTerminatingPods counts pods that are still running well past their
	// termination grace period after a downscale. Scaling a workload to zero only
	// writes the spec, so a pod the kubelet cannot kill keeps its node alive while
	// this schedule reports Down. A non-zero value means the namespace did not
	// release the compute it was scaled down to release.
	// +optional
	StuckTerminatingPods int `json:"stuckTerminatingPods,omitempty"`

	// SkippedWorkloads lists the workloads and namespaces the schedule left running
	// on purpose, with the reason. Namespaces come first. The list holds at most
	// 50 entries.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	SkippedWorkloads []SkippedWorkload `json:"skippedWorkloads,omitempty"`

	// Overrides lists the active lights-on-until and lights-off-until holds, with
	// their end time. Namespaces come first. The list holds at most 50 entries.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Overrides []Override `json:"overrides,omitempty"`

	// Rehearsal is the plan of the next downscale. It is present only while
	// spec.rehearsal is true.
	// +optional
	Rehearsal *RehearsalStatus `json:"rehearsal,omitempty"`

	// LastCall records the most recent last call, sent or failed. It is absent
	// until spec.lastCall makes its first attempt.
	// +optional
	LastCall *LastCallStatus `json:"lastCall,omitempty"`

	// Conditions represent the current state of the schedule.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="State",type="string",JSONPath=".status.state"
// +kubebuilder:printcolumn:name="Upscale",type="string",JSONPath=".spec.upscale"
// +kubebuilder:printcolumn:name="Downscale",type="string",JSONPath=".spec.downscale"
// +kubebuilder:printcolumn:name="Suspended",type="boolean",JSONPath=".spec.suspend"
// +kubebuilder:printcolumn:name="Rehearsal",type="boolean",JSONPath=".spec.rehearsal"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// LightsOutSchedule is the Schema for the lightsoutschedules API.
type LightsOutSchedule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LightsOutScheduleSpec   `json:"spec,omitempty"`
	Status LightsOutScheduleStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// LightsOutScheduleList contains a list of LightsOutSchedule.
type LightsOutScheduleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LightsOutSchedule `json:"items"`
}
