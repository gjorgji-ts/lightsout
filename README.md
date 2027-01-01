# LightsOut

[![Build](https://github.com/gjorgji-ts/lightsout/actions/workflows/main-release.yml/badge.svg)](https://github.com/gjorgji-ts/lightsout/actions/workflows/main-release.yml)
[![Release](https://img.shields.io/github/v/release/gjorgji-ts/lightsout)](https://github.com/gjorgji-ts/lightsout/releases/latest)
[![License](https://img.shields.io/github/license/gjorgji-ts/lightsout)](LICENSE)

**Turn the lights off on your dev clusters at night. Turn them back on before anyone notices.**

LightsOut is a Kubernetes operator that scales workloads down outside business hours and restores them in the morning. You write a cron schedule as a custom resource. LightsOut handles Deployments, StatefulSets, CronJobs, and the databases behind them. Your applications need no changes.

## Why LightsOut

A weekday schedule of 06:00 to 18:00 leaves the cluster idle for about two thirds of the week. Nights and weekends are the largest line on a dev or staging invoice, and nobody is using them.

Cutting that bill takes three steps:

1. **LightsOut scales workloads to zero.** Deployments and StatefulSets go to zero replicas, CronJobs suspend, and operator-managed datastores hibernate.
2. **Your node autoscaler removes the empty nodes.** [Karpenter](https://karpenter.sh/) or Cluster Autoscaler sees nodes that nothing requests, and deprovisions them.
3. **The cloud provider stops charging.** No nodes means no compute bill.

In the morning LightsOut restores the original replica counts, and the autoscaler brings the nodes back.

> [!IMPORTANT]
> The node autoscaler is what saves the money. A workload at zero replicas frees no compute on its own, because the node keeps running and keeps billing. Without an autoscaler that deprovisions, the schedule changes nothing on your invoice.

## Features

- **Cron scheduling** with IANA timezone support, several shifts per schedule, and date ranges for holidays and release weeks
- **Deployments, StatefulSets and CronJobs** scaled to zero or suspended, and restored to the exact values they held
- **Operator-managed datastores** hibernated through their own custom resources, with applications held back until the data layer is ready
- **HPA-aware** disables HPA scale-up during the downscale so the autoscaler cannot undo it
- **Namespace targeting** by label selector, explicit list, or exclusion
- **Namespace-scoped schedules** so a team can set its own hours, which take precedence over a cluster-wide schedule
- **Night light** that keeps a small replica count running overnight, instead of zero
- **Rehearsal** that shows what the next downscale would change, before it changes anything
- **Last call** that sends a webhook notice before each downscale, with a command that keeps the namespaces on
- **Holds** that keep a workload or namespace up or down until a set time, with one annotation
- **Rate-limited scaling** in batches, to avoid an API spike on large clusters
- **Sync wave ordering** so a database comes up before the applications that query it, read from the ArgoCD annotations your manifests already carry
- **Admission webhooks** that reject invalid schedules and warn about overlaps
- **ArgoCD and FluxCD integration** to stop false alerts and drift correction during the downscale
- **Prometheus metrics** for schedule state, operations, errors and durations

## Quick start

Install with Helm. This command disables the webhooks, which keeps the first install simple:

```bash
helm install lightsout oci://ghcr.io/gjorgji-ts/charts/lightsout \
  --set webhook.enabled=false \
  --set certManager.enabled=false
```

Create a schedule:

```yaml
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: dev-weekday-hours
spec:
  upscale: "0 6 * * 1-5"        # 06:00 Monday to Friday
  downscale: "0 18 * * 1-5"     # 18:00 Monday to Friday
  timezone: "America/New_York"
  namespaceSelector:
    matchLabels:
      environment: dev
```

Check the state:

```bash
kubectl get lightsoutschedules
```

```text
NAME               STATE   UPSCALE       DOWNSCALE     SUSPENDED   AGE
dev-weekday-hours  Up      0 6 * * 1-5   0 18 * * 1-5  false       7d
```

For an install with webhook validation, see [Setup guide](docs/setup-guide.md).

## How it works

The controller watches two custom resource types:

- **`LightsOutSchedule`** is cluster-scoped, for a platform team that sets cost policy across many namespaces. It targets namespaces by label selector or by name.
- **`LightsOutNamespaceSchedule`** is namespace-scoped, for a team that wants its own hours. A cluster-wide schedule skips any namespace that holds one.

On each reconcile the controller reads the cron expressions and decides whether the current time falls in the up period or the down period. It then finds the target namespaces and workloads. It records the original replica count in an annotation, so the upscale restores the exact value rather than a guess.

For the internals, see [Architecture](docs/architecture.md).

## Configuration

### `LightsOutSchedule`, cluster-scoped

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `upscale` | string | Yes, without `shifts` | Cron expression for the upscale |
| `downscale` | string | Yes, without `shifts` | Cron expression for the downscale |
| `shifts` | []Shift | No | Named upscale and downscale pairs, in place of `upscale` and `downscale` ([details](#shifts)) |
| `timezone` | string | No | IANA timezone (default: `UTC`) |
| `lightsOff` | []DateRange | No | Date ranges that keep the schedule down ([details](#date-ranges)) |
| `lightsOn` | []DateRange | No | Date ranges that keep the schedule up, over `lightsOff` |
| `namespaceSelector` | LabelSelector | No | Selects namespaces by label |
| `namespaces` | []string | No | Explicit list of namespace names |
| `excludeNamespaces` | []string | No | Namespaces to leave alone |
| `suspend` | bool | No | Pauses every operation (default: `false`) |
| `rehearsal` | bool | No | Writes the plan of the next downscale to `status.rehearsal` and changes nothing (default: `false`) |
| `lastCall` | LastCallConfig | No | Sends a webhook notice before each downscale ([details](#last-call)) |
| `workloadTypes` | []string | No | Limits to `Deployment`, `StatefulSet` or `CronJob` |
| `excludeLabels` | LabelSelector | No | Skips workloads carrying these labels |
| `includeOwnedWorkloads` | bool | No | Scales workloads owned by another controller (default: `false`) |
| `nightLight` | int | No | Replicas a downscale leaves on each Deployment and StatefulSet (default: `0`) |
| `upscaleRateLimit` | RateLimitConfig | No | Batches the upscale |
| `downscaleRateLimit` | RateLimitConfig | No | Batches the downscale |
| `argoCD` | ArgoCDConfig | No | Enables [ArgoCD integration](docs/argocd.md) |
| `fluxCD` | FluxCDConfig | No | Enables [FluxCD integration](docs/fluxcd.md) |
| `customResources` | []CustomResourceConfig | No | Turns operator-managed CRs off ([guide](docs/custom-resources.md)) |
| `customResourceWarmupTimeout` | Duration | No | Caps the upscale readiness wait (default: `10m`) |

Set at least one of `namespaceSelector` or `namespaces`.

Cron times follow `timezone`. A cron time in a skipped daylight saving hour fires at the end of that hour. A cron time in a repeated hour fires once.

### `LightsOutNamespaceSchedule`, namespace-scoped

A developer creates this in their own namespace. It carries the same scheduling fields, minus the namespace selection ones, because it always manages the namespace it lives in:

```yaml
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutNamespaceSchedule
metadata:
  name: team-hours
  namespace: team-a
spec:
  upscale: "0 8 * * 1-5"        # 08:00 Monday to Friday
  downscale: "0 20 * * 1-5"     # 20:00 Monday to Friday
  timezone: "Europe/Berlin"
```

A `LightsOutSchedule` that targets this namespace skips it while this resource exists.

### Excluding workloads

`excludeLabels` protects a workload from the schedule:

```yaml
spec:
  excludeLabels:
    matchLabels:
      critical: "true"
```

To keep a workload running without a change to the schedule, set the `always-on` annotation on it. This works on a Deployment, StatefulSet, CronJob or Namespace:

```yaml
metadata:
  annotations:
    lightsout.techsupport.mk/always-on: "true"
```

* A workload with the annotation stays up. If the schedule scaled it down before, the controller restores it at once.
* The schedule skips a namespace with the annotation completely, the same as `excludeNamespaces`. This includes its custom resources and GitOps resources.
* A workload cannot opt back in to a schedule when its namespace has the annotation.
* `status.skippedWorkloads` lists each skipped workload and namespace. Each downscale also emits an `AlwaysOn` event.

### Holding a target up or down

To keep a workload or namespace up past the downscale, set `lights-on-until` to an RFC3339 time. To keep it down past the upscale, use `lights-off-until`:

```yaml
metadata:
  annotations:
    lightsout.techsupport.mk/lights-on-until: "2026-11-24T23:00:00+01:00"
```

* The controller acts at once. A held namespace goes through the normal order: custom resources and sync waves first, then the ArgoCD and FluxCD warm-up.
* When the time passes, the target follows the schedule again.
* The controller ignores a time in the past, a value that does not parse, and an object with both annotations. Each case emits an `OverrideIgnored` warning event.
* `status.overrides` lists each active hold with its end time.

A workload hold wins over a namespace hold. `always-on` wins over both.

### Shifts

To give a schedule more than one window, use `shifts` in place of `upscale` and `downscale`:

```yaml
spec:
  timezone: "Europe/Berlin"
  shifts:
    - name: weekdays
      upscale: "0 8 * * 1-5"
      downscale: "0 20 * * 1-5"
    - name: saturday-batch
      upscale: "0 10 * * 6"
      downscale: "0 14 * * 6"
```

* The schedule is up when at least one shift is up. Shifts can overlap.
* Set `shifts` or `upscale` and `downscale`. The webhook rejects a schedule with both or with neither.
* Date ranges and holds go on top of the shifts, as they do on top of `upscale` and `downscale`.

### Date ranges

To keep a schedule down for a holiday or up for a release week, add date ranges. Each time is wall-clock time in `spec.timezone`, with no offset:

```yaml
spec:
  lightsOff:
    - name: new-year
      from: "2026-12-31T00:00:00"
      to: "2027-01-02T08:00:00"
  lightsOn:
    - name: release-week
      from: "2026-11-30T00:00:00"
      to: "2026-12-05T00:00:00"
```

* A range starts at `from` and ends just before `to`.
* The order of precedence is `always-on`, then the holds, then `lightsOn`, then `lightsOff`, then the cron expressions.
* `nextUpscaleTime` and `nextDownscaleTime` include the ranges.
* The webhook rejects a range whose `to` is not after `from`. It warns about overlapping ranges and about a range that is over.

### Night light

To keep a few replicas running during the downscale, set `nightLight` to that count. The `night-light` annotation overrides the value for one workload:

```yaml
# On the schedule
spec:
  nightLight: 1
```

```yaml
# On one workload
metadata:
  annotations:
    lightsout.techsupport.mk/night-light: "0"
```

* The upscale restores the original replica count.
* The schedule leaves a workload that already runs `nightLight` replicas or fewer as it is.
* If an HPA targets the workload, the count does not go below the HPA's `minReplicas`. For more information, see [HPA integration](docs/hpa.md#night-light).
* A change to the value or the annotation applies at the next downscale. A workload that is already down keeps its count.

### Rehearsal

Start a new or changed schedule with `rehearsal: true`. The schedule writes the plan of its next downscale to `status.rehearsal` and changes nothing:

```yaml
spec:
  rehearsal: true
```

```sh
kubectl get lightsoutschedule night -o jsonpath='{.status.rehearsal}'
```

* The plan lists the workloads in scaling order, with sync wave, batch and replica counts. It also lists the custom resources, ArgoCD Applications and Flux resources that the downscale changes.
* `skipped` lists what the downscale leaves running, with the reason: owned by another controller, user-parked, always-on or a lights-on hold.
* The schedule computes the plan again every 5 minutes. A `Rehearsed` event shows when the plan changes.
* Workloads that the schedule scaled down before stay down. Set `rehearsal: false` and the next reconcile applies the schedule.

### Last call

Set `lastCall` to warn people before the downscale. The schedule posts one notice to a webhook, `before` the downscale time:

```yaml
spec:
  lastCall:
    before: 15m
    webhook:
      format: slack                 # generic (default), slack, slack-bot or teams
      secretRef:
        name: lightsout-slack
        namespace: lightsout-system
```

```sh
kubectl create secret generic lightsout-slack -n lightsout-system \
  --from-literal=address=https://hooks.slack.com/services/T000/B000/XXXX
```

* The notice names the schedule, the namespaces and the downscale time, in the schedule's `timezone` and in UTC. It holds a `kubectl annotate` command that sets `lights-on-until` to 2 hours past the downscale. It lists at most 50 namespaces, and the command covers those 50.
* `generic` sends JSON fields plus a `text` line. `slack` suits a Slack incoming webhook. `teams` sends an Adaptive Card for a Teams Workflows webhook.
* `slack-bot` posts with one Slack bot token to any channel, so each schedule can pick its own channel. Put the token in the Secret's `token` key, set `webhook.channel`, and give the Slack app the `chat:write` scope. Add `chat:write.public` to post in public channels without inviting the bot.
* A `LightsOutNamespaceSchedule` leaves `namespace` empty to use a Secret in its own namespace. It sets the operator namespace, `lightsout-system`, to use a Secret that the cluster admin shares with every team.
* A failed notice gives a `LastCallFailed` event and `status.lastCall.result: Failed`. The downscale still runs on time, and the schedule does not retry.

### Operator-managed workloads

LightsOut skips workloads that carry a controller owner reference, such as a StatefulSet built by a database operator. The owning controller reconciles the replica count straight back, so scaling one to zero starts a fight LightsOut loses. Worse, its own annotation then makes the next reconcile treat the workload as already scaled down.

Turn the operator's custom resource off instead. `spec.customResources` does that, and [Custom resource integration](docs/custom-resources.md) carries a tested recipe for RabbitMQ, ClickHouse, CloudNativePG, ECK, Keycloak, StarRocks, MariaDB, Redis and Strimzi:

```yaml
spec:
  customResources:
    - group: postgresql.cnpg.io
      version: v1
      kind: Cluster
      setFields:
        - path: /metadata/annotations/cnpg.io~1hibernation
          value: "on"
```

Some operators have no field that reaches zero. Those must be told to stop reconciling, which leaves LightsOut to scale the workloads itself. They need a `customResources` entry for the pause switch, and:

```yaml
spec:
  includeOwnedWorkloads: true
```

This flag on its own does not hold the workloads down. The pause entry is what stops the owning controller from restoring them.

### Rate limiting

Scale in batches, so a large cluster does not produce an API spike:

```yaml
spec:
  downscaleRateLimit:
    batchSize: 10
    delayBetweenBatches: "5s"
```

### ArgoCD integration

ArgoCD reports a workload at zero replicas as `Degraded` and `OutOfSync`, and `selfHeal` reverts the downscale. The `argoCD` field labels the matching Application so your notification triggers can tell an intentional downscale from a real failure:

```yaml
spec:
  argoCD:
    namespace: argocd    # optional, defaults to "argocd"
```

Labels alone do not stop a sync from undoing the work. ArgoCD also needs `ignoreDifferences` entries and `RespectIgnoreDifferences=true`. For those, see [ArgoCD integration](docs/argocd.md).

`syncWaves: true` also scales in the order of the `argocd.argoproj.io/sync-wave` annotations your manifests already carry: ascending on upscale, descending on downscale, and each wave is waited for. A database therefore comes back before the applications that query it:

```yaml
spec:
  argoCD:
    syncWaves: true
    warmupTimeout: 5m    # cap per wave
```

### FluxCD integration

FluxCD has no equivalent of `ignoreDifferences`, so the Flux resource itself has to be suspended for the window. The `fluxCD` field sets `spec.suspend: true` on the matching Kustomization and HelmRelease resources, and resumes them on upscale after a warming-up period:

```yaml
spec:
  fluxCD:
    namespace: flux-system    # optional, defaults to "flux-system"
```

For details, see [FluxCD integration](docs/fluxcd.md).

> [!NOTE]
> The FluxCD integration needs RBAC you opt in to. Set `rbac.fluxcd: true` in your Helm values.

## Observability

LightsOut serves these Prometheus metrics on the metrics endpoint:

| Metric | Type | Description |
|--------|------|-------------|
| `lightsout_schedule_state` | Gauge | State per schedule (0=Down, 1=Up, 2=Warming up) |
| `lightsout_next_transition_seconds` | Gauge | Seconds until the next transition |
| `lightsout_scaling_operations_total` | Counter | Scaling operations by schedule, namespace and type |
| `lightsout_scaling_errors_total` | Counter | Scaling errors |
| `lightsout_managed_workloads` | Gauge | Workloads under management |
| `lightsout_scaled_workloads` | Gauge | Managed workloads currently at zero or suspended |
| `lightsout_managed_custom_resources` | Gauge | Operator-managed custom resources matched, by kind |
| `lightsout_scaling_batches_total` | Counter | Batches processed |
| `lightsout_scaling_workloads_processed_total` | Counter | Workloads processed, by result |
| `lightsout_scaling_duration_seconds` | Histogram | Duration of scaling operations |
| `lightsout_stuck_terminating_pods` | Gauge | Pods past their grace period after a downscale |
| `lightsout_rehearsal_workloads` | Gauge | Workloads the next downscale would change, for a schedule in rehearsal |
| `lightsout_lastcall_total` | Counter | Last call notices, by result (`sent` or `failed`) |
| `lightsout_last_reconcile_timestamp_seconds` | Gauge | Unix timestamp of the last reconcile |

On `lightsout_scaling_operations_total` and `lightsout_scaling_errors_total`, the `workload_type` label carries the kind. For a custom resource that is its own kind, such as `Cluster` or `RabbitmqCluster`, rather than `Deployment`, `StatefulSet` or `CronJob`.

LightsOut also records scaling events as Kubernetes Events on the schedule resource.

Two Grafana dashboards are in [examples/grafana](examples/grafana): a fleet overview and a per-schedule detail view. [examples/localdemo](examples/localdemo) brings up a Kind cluster with schedules, operator-managed workloads, Prometheus and both dashboards loaded, in one command.

## Using a node autoscaler

[Karpenter](https://karpenter.sh/) needs no configuration for this. The two tools split the work: LightsOut reads the schedule and empties the workloads, and Karpenter removes the nodes nothing needs.

Karpenter drains and removes the empty nodes within minutes of a downscale, provided its `NodePool` consolidation policy is on. That is the default.

[Cluster Autoscaler](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler) behaves the same way, as does any autoscaler that deprovisions underused nodes.

## Documentation

- [Architecture](docs/architecture.md) - the reconcile loop and the internals
- [Setup guide](docs/setup-guide.md) - installation with and without webhooks
- [Custom resource integration](docs/custom-resources.md) - hibernate databases and brokers, with a recipe per operator
- [ArgoCD integration](docs/argocd.md) - stop false alerts and prevent selfHeal from reverting a downscale
- [FluxCD integration](docs/fluxcd.md) - suspend Flux resources for the window
- [HPA integration](docs/hpa.md) - how LightsOut stops an HPA from undoing the downscale
- [Security model](docs/security-model.md) - RBAC, risks and mitigations
- [Examples](examples/) - sample schedules

## License

Apache License 2.0. See [LICENSE](LICENSE).
