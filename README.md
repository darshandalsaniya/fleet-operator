# fleet-operator

A Kubernetes operator (Kubebuilder, Go) for staged fleet rollouts. Declare an upgrade as a `FleetUpgrade` custom resource, and the controller runs safety prechecks, rolls workloads out in percentage waves, waits a bake period between waves, evaluates a Prometheus error-rate health gate, supports user pause/resume, and rolls back automatically (or pauses for manual action) on failure.

**Status:** MVP complete — prechecks, wave planning, bake timer, Prometheus health gate, pause/resume, write-ahead rollback snapshots, automatic rollback, fast leader-election failover, `envtest` integration tests, and `kind` end-to-end tests in GitHub Actions.

## Architecture

![fleet-operator architecture](docs/architecture.svg)

```mermaid
flowchart LR
    U[Operator / CI] -->|kubectl apply| API[Kubernetes API Server]
    API <-->|watch / Lease| M[fleet-operator Manager<br/>leader-elect + release-on-cancel]
    M --> P[Prechecks<br/>ReplicaHealth · Version · NoConcurrentUpgrade]
    P --> W[Wave Planner<br/>10% → 50% → 100%]
    W -->|write-ahead snapshot| S[(status.previousImages)]
    W -->|strategic merge patch| WL[Deployments & StatefulSets]
    M -->|PromQL 5xx rate| PR[Prometheus]
    PR -->|pass| W
    PR -->|fail: Auto| RB[Yield → Restore previousImages → Failed]
    PR -->|fail: Manual| PA[Paused: HealthGateFailed]
```

## The `FleetUpgrade` API

`apiVersion: upgrades.example.com/v1alpha1`, `kind: FleetUpgrade`

| Spec field | Meaning |
|---|---|
| `targetVersion` | Target semantic version tag to roll out (required) |
| `selector` | Label selector for `Deployment` and `StatefulSet` targets (required) |
| `waves` | Ordered list of `{name, percent}` (1–100, non-decreasing, ending at 100) |
| `bakeTime` | Wait duration after each wave before evaluating the health gate (optional) |
| `healthGate.maxErrorPercent` | Maximum tolerated 5xx percentage from Prometheus (0–100) |
| `rollbackPolicy` | `Auto` (default) rolls back on gate failure; `Manual` pauses for intervention |
| `paused` | User pause/resume flag; never interrupts `RollingBack` or clears a `Manual` gate pause |

Status fields: `phase` (`Pending`, `Progressing`, `Paused`, `Succeeded`, `RollingBack`, `Failed`), `currentWave`, `waveAppliedAt`, `previousImages`, `observedGeneration`, and `conditions` (`Ready`, `Progressing`, `PrechecksPassed`, `HealthGatePassed`).

Example: [config/samples/upgrades_v1alpha1_fleetupgrade.yaml](config/samples/upgrades_v1alpha1_fleetupgrade.yaml)

## Quick start

Needs Go, Kubebuilder tooling (downloaded into `bin/` by Make), Docker, and `kind`.

```sh
make generate manifests   # regenerate deepcopy code and CRD YAML after editing api/v1alpha1
make install              # install the CRD into the current cluster
kubectl apply -f config/samples/upgrades_v1alpha1_fleetupgrade.yaml
kubectl get fleetupgrades -w
```

Run the manager locally against a cluster (pass `--prometheus-url` to enable the health gate):

```sh
go run ./cmd/main.go \
  --leader-elect \
  --leader-elect-namespace=default \
  --prometheus-url=http://localhost:9090
```

## Safety features

### Prechecks (`internal/precheck`)
Run while `Pending` until all blocking checks pass for the current `metadata.generation`. Failed `Block` checks requeue every 30s; `Warn` results are surfaced in `PrechecksPassed` without blocking.

| Check | Blocks when |
|---|---|
| `ReplicaHealth` | any selected `Deployment` or `StatefulSet` is not fully ready/updated, or selector matches nothing |
| `Version` | `targetVersion` is not semver, is a downgrade, or skips a major/minor version (warns if current tag is non-semver) |
| `NoConcurrentUpgrade` | another `FleetUpgrade` in the namespace is `Progressing`, `Paused`, or `RollingBack` |

### Health gate & rollback (`internal/healthgate`, `internal/waves`)
- Queries Prometheus for the `targetVersion` 5xx rate (`demo_requests_total`) once the wave's `bakeTime` elapses.
- Snapshots each unit's original first-container image into `status.previousImages` (keyed by `"<Kind>/<name>"`) **before** patching it, so rollback targets survive operator restarts.
- On gate failure with `rollbackPolicy: Auto`, persists `PhaseRollingBack` and yields to the watch loop so a single fresh reconcile runs idempotent `waves.Restore` (avoiding `409 Conflict` races).
- `spec.paused` preserves `status.waveAppliedAt`, so resuming mid-bake continues the remaining bake window.

## Testing & CI

```sh
go vet ./...
make test          # unit + envtest controller & manager integration tests
make lint          # custom golangci-lint (includes logcheck plugin)
CERT_MANAGER_INSTALL_SKIP=true make test-e2e   # kind e2e: good rollout + auto-rollback
```

GitHub Actions runs three workflows on push and pull requests:
- `.github/workflows/test.yml` — unit and `envtest` integration tests
- `.github/workflows/lint.yml` — `golangci-lint` with custom plugins
- `.github/workflows/test-e2e.yml` — `kind` cluster e2e (healthy rollout completes to `Succeeded`; unhealthy rollout auto-rolls back to `Failed` / `RolledBack`)

## Documentation & Demo

- One-page design doc: [docs/design.md](docs/design.md)
- Architecture diagram: [docs/architecture.svg](docs/architecture.svg)
- Terminal demo tape (`vhs`): [docs/demo.tape](docs/demo.tape) — run `vhs docs/demo.tape` against a `kind` cluster with the operator deployed to generate `docs/demo.gif`.

## Known limitations & next steps
- Two `FleetUpgrade` objects created simultaneously can both pass `NoConcurrentUpgrade` (no admission webhook lock yet).
- Controller watches `FleetUpgrade` only; recovering from a blocked precheck relies on the 30s requeue rather than workload watch events.
- Planned polish (Weeks 5–6): Prometheus operator metrics, Grafana dashboard, and Terraform/deploy refinements.
