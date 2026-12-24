# fleet-operator

A Kubernetes operator (Kubebuilder, Go) for staged rollouts. You describe an upgrade as a `FleetUpgrade` resource, and the controller will roll the new version out in waves, wait between waves, check health, and roll back on failure.

**Status:** the API (CRD types, validation and sample) is done. The controller accepts an upgrade, runs prechecks, then rolls the waves out in order (`internal/waves`), waiting the bake time between them, until it succeeds. The health gate, pause and rollback are not implemented yet.

## The FleetUpgrade API

`apiVersion: upgrades.example.com/v1alpha1`, `kind: FleetUpgrade`

| Spec field | Meaning |
|---|---|
| `targetVersion` | Version to roll out (required) |
| `selector` | Label selector for the workloads to upgrade (required) |
| `waves` | Ordered list of `{name, percent}`. Each wave covers that percent of the selected targets (1–100). At least one is required |
| `bakeTime` | How long to wait after each wave before the next one (optional) |
| `healthGate.maxErrorPercent` | The wave fails if the error rate goes above this percent (0–100) |
| `rollbackPolicy` | `Auto` (default) rolls back when the health gate fails; `Manual` waits for a person |

Status (written by the controller): `phase` (`Pending`, `Progressing`, `Paused`, `Succeeded`, `RollingBack`, `Failed`), `currentWave`, `observedGeneration` and `conditions`.

Example: [config/samples/upgrades_v1alpha1_fleetupgrade.yaml](config/samples/upgrades_v1alpha1_fleetupgrade.yaml)

## Try it

Needs Go, Kubebuilder and a cluster (developed against kind).

```sh
make generate manifests   # regenerate deepcopy code and the CRD after editing api/v1alpha1
make install              # install the CRD into the current cluster
kubectl apply -f config/samples/upgrades_v1alpha1_fleetupgrade.yaml
kubectl get fleetupgrades
```

Invalid values are rejected by the API server, with no controller needed. For example `percent: 0` or `rollbackPolicy: Bogus` fail on `kubectl apply`.

## Prechecks

While an upgrade is `Pending`, the controller runs safety checks (package `internal/precheck`) and records the result in the `PrechecksPassed` condition. A failed `Block` check keeps the upgrade `Pending` and the controller looks again every 30s. A `Warn` is shown in the condition message but does not stop the upgrade.

| Check | Blocks when |
|---|---|
| `ReplicaHealth` | a selected Deployment or StatefulSet is not fully ready and updated (a half-finished rollout counts), or nothing matches the selector |
| `Version` | `targetVersion` is not semver, is older than the running image tag, or skips a major or minor (warns if the current tag is not semver) |
| `NoConcurrentUpgrade` | another `FleetUpgrade` in the namespace is `Progressing`, `Paused` or `RollingBack` |

A check is a small `Check` interface, so adding one is a new file. Natural next checks: certificate expiry and resource headroom.

Known gap: two upgrades created at the same moment can both pass `NoConcurrentUpgrade`.

## Roadmap
- Controller: reconcile waves, bake time and the health gate against a demo workload.
- Rollback on a failed gate.
- Metrics (Prometheus) as the health signal.
