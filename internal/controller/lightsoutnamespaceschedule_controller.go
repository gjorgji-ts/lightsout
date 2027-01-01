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
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// LightsOutNamespaceScheduleReconciler reconciles a LightsOutNamespaceSchedule object.
type LightsOutNamespaceScheduleReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
	// TimeFunc returns the current time. If nil, time.Now() is used.
	// This is primarily used for testing to inject a fixed time.
	TimeFunc func() time.Time
}

// +kubebuilder:rbac:groups=lightsout.techsupport.mk,resources=lightsoutnamespaceschedules,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=lightsout.techsupport.mk,resources=lightsoutnamespaceschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=lightsout.techsupport.mk,resources=lightsoutnamespaceschedules/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=autoscaling,resources=horizontalpodautoscalers,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=argoproj.io,resources=applications,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=kustomize.toolkit.fluxcd.io,resources=kustomizations,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=helm.toolkit.fluxcd.io,resources=helmreleases,verbs=get;list;watch;update;patch

func (r *LightsOutNamespaceScheduleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var schedule lightsoutv1alpha1.LightsOutNamespaceSchedule
	if err := r.Get(ctx, req.NamespacedName, &schedule); err != nil {
		if apierrors.IsNotFound(err) {
			logger.Info("Did not find namespace schedule, probably deleted")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Enrich logger with schedule context for all subsequent log calls
	logger = logger.WithValues("schedule", schedule.Name, "namespace", schedule.Namespace, "generation", schedule.Generation)
	ctx = log.IntoContext(ctx, logger)

	if !controllerutil.ContainsFinalizer(&schedule, constants.FinalizerName) {
		controllerutil.AddFinalizer(&schedule, constants.FinalizerName)
		if err := r.Update(ctx, &schedule); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: constants.FinalizerRequeueInterval}, nil
	}

	if !schedule.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, &schedule)
	}

	if schedule.Spec.Suspend {
		logger.Info("Skipped reconcile", "reason", "namespace schedule suspended")
		return ctrl.Result{}, nil
	}

	now := time.Now()
	if r.TimeFunc != nil {
		now = r.TimeFunc()
	}
	timezone := schedule.Spec.Timezone
	if timezone == "" {
		timezone = constants.DefaultTimezone
	}

	period, err := schedulePeriod(&schedule.Spec.LightsOutScheduleCore, timezone, now)
	if err != nil {
		r.setErrorCondition(ctx, &schedule, err)
		return ctrl.Result{}, fmt.Errorf("calculating period: %w", err)
	}

	// Add state to logger context now that we know the period
	logger = logger.WithValues("state", period.State)
	ctx = log.IntoContext(ctx, logger)

	// Skip an always-on namespace whole, the same as a cluster schedule does.
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: schedule.Namespace}, &ns); client.IgnoreNotFound(err) != nil {
		r.setErrorCondition(ctx, &schedule, err)
		return ctrl.Result{}, fmt.Errorf("getting namespace %q: %w", schedule.Namespace, err)
	}
	// Before keepNamespaceOn: its restore is a write.
	if schedule.Spec.Rehearsal {
		return r.rehearse(ctx, &schedule, period, &ns, now)
	}
	if isAlwaysOn(ns.Annotations) {
		return r.keepNamespaceOn(ctx, &schedule, period, now)
	}

	namespaces := []string{schedule.Namespace}

	logger.Info("Started reconcile",
		"namespaces", len(namespaces),
		"nextUpscale", period.NextUpscale,
		"nextDownscale", period.NextDownscale,
		"dateRange", period.DateRange,
		"shift", period.Shift)

	periodUp := period.State == "Up"
	scaleUp, flipped, overrides := namespaceHoldDirection(r.Recorder, &schedule, &ns, periodUp, now)

	// A hold against the schedule scales with no rate limit and no carried wave
	// progress, the same as a held namespace under a cluster schedule.
	var rateLimit *lightsoutv1alpha1.RateLimitConfig
	waveProgress := r.carriedWaveProgress(&schedule, period)
	switch {
	case flipped:
		waveProgress = nil
	case scaleUp:
		rateLimit = schedule.Spec.UpscaleRateLimit
	default:
		rateLimit = schedule.Spec.DownscaleRateLimit
	}

	// Integrations are ordered around workload scaling to prevent false alerts and
	// reconciliation conflicts:
	// - Downscale: suspend GitOps controllers and turn custom resources off, then scale
	// - Upscale: restore custom resources and wait for them, then scale, then resume GitOps
	scheduleLabel := schedule.Namespace + "/" + schedule.Name
	integrations := integrationConfig{
		ScheduleObj:   &schedule,
		Core:          &schedule.Spec.LightsOutScheduleCore,
		ScheduleName:  schedule.Name,
		ScheduleLabel: scheduleLabel,
		Namespaces:    namespaces,
	}

	deferWorkloadScaleUp := false
	if scaleUp {
		deferWorkloadScaleUp = integrationsUp(ctx, r.Client, r.Recorder, integrations, now)
	} else {
		integrationsDown(ctx, r.Client, r.Recorder, integrations)
	}

	scaleResult := &scaleWorkloadsResult{}
	if deferWorkloadScaleUp {
		logger.Info("Deferred workload scale-up", "reason", "custom resources still warming up")
	} else {
		scaleResult, err = r.scaleWorkloads(ctx, &schedule, namespaces, scaleUp, rateLimit, waveProgress, now)
		if err != nil {
			r.setErrorCondition(ctx, &schedule, err)
			return ctrl.Result{}, fmt.Errorf("scaling workloads: %w", err)
		}
	}

	// A wave boundary is a warming-up state of its own on the way up. The workloads
	// behind it are still at zero, so the schedule is not yet serving.
	stillWarmingUp := deferWorkloadScaleUp || scaleUp && scaleResult.waveGateReached
	if warmupMayStart(scaleUp, deferWorkloadScaleUp, scaleResult) {
		stillWarmingUp = integrationsWarmup(ctx, r.Client, r.Recorder, integrations, now) || stillWarmingUp
	}

	stats := scaleResult.stats

	// Count what is still running while the schedule is down. Scaling only writes
	// the spec, so this is the one place that notices pods which never go away.
	termination := r.checkTermination(ctx, &schedule, scheduleLabel, namespaces, scaleUp, now)

	// LightsOutNamespaceScheduleStatus has no Namespaces field.
	schedule.Status.State = lightsoutv1alpha1.ScheduleState(period.State)
	if !deferWorkloadScaleUp {
		// While scale-up is deferred no workloads were visited, so the stats from the
		// downscale still describe reality: everything is down and waiting.
		schedule.Status.WorkloadStats = stats
		schedule.Status.SkippedWorkloads = skippedStatus(nil, scaleResult.skipped)
	}
	overrides = append(overrides, scaleResult.overrides...)
	schedule.Status.Overrides = overrideStatus(overrides)
	schedule.Status.Rehearsal = nil
	schedule.Status.ObservedGeneration = schedule.Generation
	schedule.Status.NextUpscaleTime = &metav1.Time{Time: period.NextUpscale}
	schedule.Status.NextDownscaleTime = &metav1.Time{Time: period.NextDownscale}
	schedule.Status.StuckTerminatingPods = termination.Stuck
	schedule.Status.ScalingProgress = nil
	if scaleResult.stoppedEarly() {
		schedule.Status.ScalingProgress = &lightsoutv1alpha1.ScalingProgress{
			Total:      scaleResult.totalWorkloads,
			Completed:  scaleResult.totalProcessed + scaleResult.totalSkipped,
			Failed:     scaleResult.totalFailed,
			InProgress: true,
		}
	}
	// Progress from a held pass runs in the other direction. Saved, it would mark waves
	// as passed when the hold ends.
	schedule.Status.WaveProgress = nil
	if !flipped {
		schedule.Status.WaveProgress = scaleResult.waveProgress
	}
	var lastCallOpens time.Time
	schedule.Status.LastCall, lastCallOpens = r.lastCall(ctx, &schedule, &ns, period, now)

	meta.SetStatusCondition(&schedule.Status.Conditions, metav1.Condition{
		Type:               constants.ConditionTypeReady,
		Status:             metav1.ConditionTrue,
		Reason:             constants.ConditionReasonReconcileSucceeded,
		Message:            "Successfully reconciled namespace schedule",
		ObservedGeneration: schedule.Generation,
	})

	if err := r.Status().Update(ctx, &schedule); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating status: %w", err)
	}

	// Record events for scaling operations. Skipped while scale-up is deferred:
	// no workload was touched, so there is nothing to report.
	if !deferWorkloadScaleUp {
		recordScalingEvents(r.Recorder, &schedule, scaleUp, stats, namespaces)
	}

	// Label is "namespace/name", so it cannot collide with a cluster schedule name.
	stateValue := float64(0)
	if stillWarmingUp {
		stateValue = 2
	} else if schedule.Status.State == lightsoutv1alpha1.ScheduleStateUp {
		stateValue = 1
	}
	ScheduleState.WithLabelValues(scheduleLabel).Set(stateValue)

	NextTransitionSeconds.WithLabelValues(scheduleLabel, "upscale").Set(time.Until(period.NextUpscale).Seconds())
	NextTransitionSeconds.WithLabelValues(scheduleLabel, "downscale").Set(time.Until(period.NextDownscale).Seconds())

	// Report the persisted stats: while scale-up is deferred the local stats are empty
	// because no workload was visited, but the workloads themselves are still managed.
	reported := schedule.Status.WorkloadStats
	ManagedWorkloads.WithLabelValues(scheduleLabel, "deployment").Set(float64(reported.DeploymentsManaged))
	ManagedWorkloads.WithLabelValues(scheduleLabel, "statefulset").Set(float64(reported.StatefulSetsManaged))
	ManagedWorkloads.WithLabelValues(scheduleLabel, "cronjob").Set(float64(reported.CronJobsManaged))
	ScaledWorkloads.WithLabelValues(scheduleLabel, "deployment").Set(float64(reported.DeploymentsScaled))
	ScaledWorkloads.WithLabelValues(scheduleLabel, "statefulset").Set(float64(reported.StatefulSetsScaled))
	ScaledWorkloads.WithLabelValues(scheduleLabel, "cronjob").Set(float64(reported.CronJobsSuspended))
	RehearsalWorkloads.DeleteLabelValues(scheduleLabel)

	LastReconcileTime.WithLabelValues(scheduleLabel).SetToCurrentTime()

	requeueAfter := calculateRequeueAfter(period, periodUp, scaleResult, rateLimit, stillWarmingUp, now)
	requeueAfter = applyTerminationRequeue(requeueAfter, termination, !scaleUp && scaleResult.totalProcessed > 0)
	requeueAfter = requeueAtHoldEnd(requeueAfter, overrides, now)
	requeueAfter = lastCallRequeue(requeueAfter, lastCallOpens, now)

	logger.Info("Completed reconcile", "requeueAfter", requeueAfter, "batchLimitReached", scaleResult.batchLimitReached)
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// lastCall sends the last call of the next downscale when it is due. The Secret lives
// in the schedule's namespace or in the operator namespace. See lastCall in lastcall.go.
func (r *LightsOutNamespaceScheduleReconciler) lastCall(
	ctx context.Context,
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	ns *corev1.Namespace,
	period *PeriodResult,
	now time.Time,
) (*lightsoutv1alpha1.LastCallStatus, time.Time) {
	holds := map[string]hold{}
	if h, held, _ := parseHold(ns.Annotations, now); held {
		holds[schedule.Namespace] = h
	}
	return lastCall(ctx, r.Client, r.Recorder, lastCallInput{
		ScheduleObj:       schedule,
		Kind:              "LightsOutNamespaceSchedule",
		ScheduleName:      schedule.Name,
		ScheduleNamespace: schedule.Namespace,
		MetricLabel:       schedule.Namespace + "/" + schedule.Name,
		Config:            schedule.Spec.LastCall,
		Status:            schedule.Status.LastCall,
		Timezone:          schedule.Spec.Timezone,
		SecretNamespace:   namespaceScheduleSecretNamespace(schedule),
		Namespaces:        downscaleNamespaces([]string{schedule.Namespace}, holds, period.NextDownscale),
		ScaleUp:           period.State == "Up",
		NextDownscale:     period.NextDownscale,
		Now:               now,
	})
}

// namespaceScheduleSecretNamespace returns the namespace of the last call Secret: the
// operator namespace when secretRef names it, else the schedule's own namespace. The
// webhook rejects any other value. The fallback keeps a schedule that bypassed the
// webhook away from the Secrets of other teams.
func namespaceScheduleSecretNamespace(schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule) string {
	if cfg := schedule.Spec.LastCall; cfg != nil {
		if ns := cfg.Webhook.SecretRef.Namespace; ns != "" && ns == os.Getenv(constants.PodNamespaceEnv) {
			return ns
		}
	}
	return schedule.Namespace
}

// keepNamespaceOn handles a schedule whose namespace carries the always-on annotation.
// It restores everything the schedule scaled down before someone added the annotation.
// It scales nothing until someone removes the annotation. The schedule still reports its period
// and next transitions, so it can pick up again at once.
func (r *LightsOutNamespaceScheduleReconciler) keepNamespaceOn(
	ctx context.Context,
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	period *PeriodResult,
	now time.Time,
) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	scaleUp := period.State == "Up"

	if errs := restoreManagedWorkloads(ctx, r.Client, r.Recorder, &schedule.Spec.LightsOutScheduleCore, schedule.Name, "namespace schedule", []string{schedule.Namespace}, now); len(errs) > 0 {
		logger.Error(nil, "Could not restore some workloads in always-on namespace, retrying", "errors", errs)
		return ctrl.Result{RequeueAfter: constants.RestoreRetryInterval}, nil
	}

	schedule.Status.State = lightsoutv1alpha1.ScheduleState(period.State)
	schedule.Status.WorkloadStats = lightsoutv1alpha1.WorkloadStats{}
	schedule.Status.ObservedGeneration = schedule.Generation
	schedule.Status.NextUpscaleTime = &metav1.Time{Time: period.NextUpscale}
	schedule.Status.NextDownscaleTime = &metav1.Time{Time: period.NextDownscale}
	schedule.Status.StuckTerminatingPods = 0
	schedule.Status.ScalingProgress = nil
	schedule.Status.WaveProgress = nil
	schedule.Status.SkippedWorkloads = skippedStatus([]string{schedule.Namespace}, nil)
	schedule.Status.Rehearsal = nil
	meta.SetStatusCondition(&schedule.Status.Conditions, metav1.Condition{
		Type:               constants.ConditionTypeReady,
		Status:             metav1.ConditionTrue,
		Reason:             constants.ConditionReasonReconcileSucceeded,
		Message:            "Namespace is always-on, nothing is scaled",
		ObservedGeneration: schedule.Generation,
	})
	if err := r.Status().Update(ctx, schedule); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating status: %w", err)
	}

	if !scaleUp {
		recordAlwaysOnNamespaceEvents(r.Recorder, schedule, []string{schedule.Namespace})
	}

	requeueAfter := calculateRequeueAfter(period, scaleUp, &scaleWorkloadsResult{}, nil, false, now)
	logger.Info("Skipped scaling", "reason", "namespace is always-on", "requeueAfter", requeueAfter)
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// rehearse writes the plan of the next downscale to status.rehearsal and changes
// nothing else. An always-on namespace or a lights-on hold on the namespace gives an
// empty plan with the namespace as the only skipped entry.
func (r *LightsOutNamespaceScheduleReconciler) rehearse(
	ctx context.Context,
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	period *PeriodResult,
	ns *corev1.Namespace,
	now time.Time,
) (ctrl.Result, error) {
	cfg := rehearsalConfig{ScheduleName: schedule.Name, TakeOver: true, Now: now}
	h, held, _ := parseHold(ns.Annotations, now)
	switch {
	case isAlwaysOn(ns.Annotations):
		cfg.Skipped = []lightsoutv1alpha1.SkippedWorkload{namespaceSkipped(schedule.Namespace, skipReasonAlwaysOn)}
	case held && h.up:
		cfg.Skipped = []lightsoutv1alpha1.SkippedWorkload{namespaceSkipped(schedule.Namespace, skipReasonLightsOnHold)}
	default:
		cfg.Namespaces = []string{schedule.Namespace}
	}

	plan, err := planRehearsal(ctx, r.Client, &schedule.Spec.LightsOutScheduleCore, cfg)
	if err != nil {
		r.setErrorCondition(ctx, schedule, err)
		return ctrl.Result{}, fmt.Errorf("planning rehearsal: %w", err)
	}
	changed := rehearsalChanged(schedule.Status.Rehearsal, plan)

	schedule.Status.State = lightsoutv1alpha1.ScheduleState(period.State)
	schedule.Status.Rehearsal = plan
	schedule.Status.ObservedGeneration = schedule.Generation
	schedule.Status.NextUpscaleTime = &metav1.Time{Time: period.NextUpscale}
	schedule.Status.NextDownscaleTime = &metav1.Time{Time: period.NextDownscale}
	meta.SetStatusCondition(&schedule.Status.Conditions, rehearsalCondition(schedule.Generation))
	if err := r.Status().Update(ctx, schedule); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating status: %w", err)
	}

	if changed {
		recordRehearsalEvent(r.Recorder, schedule, plan)
	}
	scheduleLabel := schedule.Namespace + "/" + schedule.Name
	RehearsalWorkloads.WithLabelValues(scheduleLabel).Set(float64(plan.TotalWorkloads))
	LastReconcileTime.WithLabelValues(scheduleLabel).SetToCurrentTime()

	log.FromContext(ctx).Info("Completed rehearsal", "totalWorkloads", plan.TotalWorkloads, "requeueAfter", constants.RehearsalRefreshInterval)
	return ctrl.Result{RequeueAfter: constants.RehearsalRefreshInterval}, nil
}

// scaleWorkloads delegates to the shared package-level scaleWorkloads function with
// namespace-schedule-specific configuration (ownership transfer enabled, ns/name as metric label).
func (r *LightsOutNamespaceScheduleReconciler) scaleWorkloads(
	ctx context.Context,
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	namespaces []string,
	scaleUp bool,
	rateLimit *lightsoutv1alpha1.RateLimitConfig,
	waveProgress *lightsoutv1alpha1.WaveProgress,
	now time.Time,
) (*scaleWorkloadsResult, error) {
	cfg := scaleWorkloadsConfig{
		ScheduleName:      schedule.Name,
		ScheduleLabel:     schedule.Namespace + "/" + schedule.Name,
		ScheduleKind:      "namespace schedule",
		Namespaces:        namespaces,
		ScaleUp:           scaleUp,
		RateLimit:         rateLimit,
		TransferOwnership: true,
		ScheduleObj:       schedule,
		WaveProgress:      waveProgress,
		Now:               now,
	}
	return scaleWorkloads(ctx, r.Client, &schedule.Spec.LightsOutScheduleCore, cfg, r.Recorder)
}

// carriedWaveProgress returns the sync wave progress from the previous reconcile, but
// only when that reconcile scaled in the same direction. See the cluster-scoped
// reconciler's method of the same name for why the direction matters.
func (r *LightsOutNamespaceScheduleReconciler) carriedWaveProgress(
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	period *PeriodResult,
) *lightsoutv1alpha1.WaveProgress {
	if schedule.Status.State != lightsoutv1alpha1.ScheduleState(period.State) {
		return nil
	}
	return schedule.Status.WaveProgress
}

// checkTermination counts terminating pods in the managed namespaces and reports
// the ones that have outlived their grace period. See the cluster-scoped
// reconciler's method of the same name for why it only runs while down.
func (r *LightsOutNamespaceScheduleReconciler) checkTermination(
	ctx context.Context,
	schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule,
	scheduleLabel string,
	namespaces []string,
	scaleUp bool,
	now time.Time,
) terminationReport {
	if scaleUp {
		clearStuckTerminatingPods(scheduleLabel, namespaces)
		return terminationReport{}
	}

	report, err := countTerminatingPods(ctx, r.Client, namespaces, now)
	if err != nil {
		log.FromContext(ctx).Error(err, "Could not count terminating pods")
		return terminationReport{}
	}
	reportStuckTerminatingPods(ctx, r.Recorder, schedule, scheduleLabel, report)
	return report
}

func (r *LightsOutNamespaceScheduleReconciler) setErrorCondition(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule, err error) {
	meta.SetStatusCondition(&schedule.Status.Conditions, metav1.Condition{
		Type:               constants.ConditionTypeReady,
		Status:             metav1.ConditionFalse,
		Reason:             constants.ConditionReasonReconcileFailed,
		Message:            err.Error(),
		ObservedGeneration: schedule.Generation,
	})
	if updateErr := r.Status().Update(ctx, schedule); updateErr != nil {
		log.FromContext(ctx).Error(updateErr, "Could not update error status")
	}
}

// handleDeletion restores all managed workloads to their original state before allowing deletion.
func (r *LightsOutNamespaceScheduleReconciler) handleDeletion(ctx context.Context, schedule *lightsoutv1alpha1.LightsOutNamespaceSchedule) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Started deletion cleanup")

	now := time.Now()
	if r.TimeFunc != nil {
		now = r.TimeFunc()
	}

	// Restore every workload and integration resource this schedule owns.
	restoreErrors := restoreManagedWorkloads(ctx, r.Client, r.Recorder, &schedule.Spec.LightsOutScheduleCore, schedule.Name, "namespace schedule", []string{schedule.Namespace}, now)

	if len(restoreErrors) > 0 {
		logger.Error(nil, "Could not restore some workloads during cleanup",
			"schedule", schedule.Name,
			"errors", restoreErrors)

		if r.Recorder != nil {
			r.Recorder.Eventf(schedule, nil, corev1.EventTypeWarning, constants.EventReasonCleanupPartialFailure, constants.EventActionCleanup,
				"Failed to restore %d workload(s) during deletion: %s",
				len(restoreErrors), strings.Join(restoreErrors, "; "))
		}

		// Don't remove finalizer if there were errors - this will trigger a retry
		return ctrl.Result{RequeueAfter: constants.RestoreRetryInterval}, nil
	}

	logger.Info("Completed deletion cleanup")
	if r.Recorder != nil {
		r.Recorder.Eventf(schedule, nil, corev1.EventTypeNormal, constants.EventReasonCleanupComplete, constants.EventActionCleanup,
			"All managed workloads restored to original state")
	}

	// The schedule is going away, so its series must go with it.
	clearScheduleMetrics(schedule.Namespace + "/" + schedule.Name)

	controllerutil.RemoveFinalizer(schedule, constants.FinalizerName)
	return ctrl.Result{}, r.Update(ctx, schedule)
}

// schedulesForTarget maps a workload or Namespace whose override annotation changed to
// the namespace schedules in its namespace. The schedule list comes from the informer cache.
func (r *LightsOutNamespaceScheduleReconciler) schedulesForTarget(ctx context.Context, obj client.Object) []reconcile.Request {
	ns := targetNamespace(obj)
	var list lightsoutv1alpha1.LightsOutNamespaceScheduleList
	if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
		log.FromContext(ctx).Error(err, "Could not list namespace schedules for override change", "namespace", ns)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return requests
}

// SetupWithManager sets up the controller with the Manager.
func (r *LightsOutNamespaceScheduleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorder("lightsout-namespace-controller")
	b := ctrl.NewControllerManagedBy(mgr).
		For(&lightsoutv1alpha1.LightsOutNamespaceSchedule{},
			builder.WithPredicates(predicate.GenerationChangedPredicate{}))
	return watchOverrideTargets(b, r.schedulesForTarget).
		// Watch HPAs to populate the informer cache so c.List works during reconciliation.
		// HPA changes do not trigger schedule reconciles (no-op handler).
		Watches(hpaWatchObject(), handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, _ client.Object) []reconcile.Request { return nil },
		)).
		Named("lightsoutnamespaceschedule").
		Complete(r)
}
