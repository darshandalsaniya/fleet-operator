# fleet-operator — One-Page Design Doc

## 1. Problem
Rolling a new image across a fleet of Kubernetes `Deployment` and `StatefulSet` workloads manually risks upgrading unhealthy targets, blasting 100% of replicas at once, or losing track of original images during a bad deploy. `fleet-operator` turns that rollout into a declarative, restart-safe state machine driven by a `FleetUpgrade` custom resource.

## 2. Goals & Non-Goals
**Goals**
- Staged percentage wave rollouts (`waves: [{name, percent}, ...]`) with configurable `bakeTime`.
- Pre-flight safety checks before touching any workload.
- Prometheus error-rate health gate evaluated after each wave bakes.
- Crash-safe rollback (`Auto` default or `Manual` pause) plus user pause/resume.
- High-availability deployment via leader election with fast failover.

**Non-Goals (MVP)**
- Canary traffic splitting (Ingress/Service Mesh weights).
- Admission webhooks for cross-CR locking.
- Multi-container image tagging (only container `0` is patched).

## 3. API & State Machine
`upgrades.example.com/v1alpha1` · `FleetUpgrade` (namespaced, status subresource, OpenAPI schema validation):
- Spec: `targetVersion`, `selector`, `waves`, `bakeTime`, `healthGate.maxErrorPercent`, `rollbackPolicy` (`Auto` | `Manual`), `paused`.
- Status: `phase`, `currentWave`, `waveAppliedAt`, `previousImages`, `observedGeneration`, `conditions`.

```
"" ──accept──► Pending ──(prechecks pass)──► Progressing ──(all waves pass)──► Succeeded
  Pending/Progressing ──(spec.paused=true)──► Paused (PausedByUser) ──(false)──► resume
  Progressing ──(gate fail, Manual)─────────► Paused (HealthGateFailed)
  Progressing ──(gate fail, Auto)───────────► RollingBack ──(yield → restore)──► Failed (RolledBack)
  Progressing ──(invalid wave plan)─────────► Failed (InvalidWaves)
```

## 4. Key Design Decisions & Trade-offs
1. **Write-ahead image snapshot (`status.previousImages`)**: before patching any workload in a wave, record `"<Kind>/<name>": "<original-image>"` and persist status. Keying by kind prevents collisions when a `Deployment` and `StatefulSet` share a name, and preserves full image digests. *Trade-off:* extra status write per wave, in exchange for crash-safe rollback.
2. **Persist `RollingBack` and yield**: after setting `PhaseRollingBack`, `Reconcile` returns immediately so the watch event runs `waves.Restore` in one fresh reconcile. *Trade-off:* one extra reconcile hop, eliminating `409 Conflict` races against self-triggered watches.
3. **Idempotent status + event flushing**: `saveStatus` compares `before` vs desired status via `equality.Semantic.DeepEqual` and clears each event flag immediately after a successful update, preventing duplicate Kubernetes events when a reconcile makes multiple status writes.
4. **Pause semantics**: `spec.paused` never interrupts `RollingBack`, `Succeeded`, or `Failed`, and never clears a `HealthGateFailed` pause from `Manual` policy. `waveAppliedAt` is retained across user pause/resume so remaining bake time is preserved.
5. **Fast leader failover**: `LeaderElectionReleaseOnCancel: true` releases the `Lease` on graceful shutdown instead of waiting for `LeaseDuration` (15s). `--leader-elect-namespace` supports out-of-cluster runs without affecting in-cluster auto-detection.
6. **Pluggable interfaces**: `precheck.Check` and `healthgate.Checker` decouple cluster policy and telemetry from reconciliation, keeping unit tests fast and deterministic.

## 5. Failure Modes & Recovery
| Failure | Behavior |
|---|---|
| Unhealthy workload / version downgrade / concurrent upgrade | Blocked in `Pending` (`PrechecksFailed`); requeued every 30s. |
| Prometheus unreachable | Reconcile returns error; controller-runtime retries with backoff. |
| Prometheus returns no sample / `NaN` | `HealthGatePassed=Unknown` (`NoData`); requeued every 30s. |
| Operator crash mid-wave or mid-rollback | `previousImages` and `PhaseRollingBack` are already persisted; next leader resumes cleanly without re-querying Prometheus. |
| Leader pod terminates | `Lease` released immediately; standby acquires leadership within seconds. |

## 6. Verification Strategy
- **Unit tests** (`internal/precheck`, `internal/waves`, `internal/healthgate`): table-driven coverage >90%.
- **`envtest` controller tests** (`internal/controller/fleetupgrade_controller_test.go`): direct `Reconcile` tests with fake clock/gate for wave timing, bake preservation, invalid waves, pause/resume guards, and rollback resume.
- **`envtest` Manager integration tests** (`internal/controller/integration_test.go`): real watch loops covering happy path, auto-rollback, leader election failover, precheck block → heal → succeed, user pause/resume, and `Manual` pause persistence.
- **`kind` e2e tests in CI** (`test/e2e/e2e_test.go`, `.github/workflows/test-e2e.yml`): real cluster + in-cluster Prometheus stub verifying a healthy rollout reaches `Succeeded` and an unhealthy rollout rolls back to `Failed` (`RolledBack`) with original images restored.

## 7. Known Gaps & Next Steps
- **Concurrent CR race**: two `FleetUpgrade` CRs created simultaneously can both pass `NoConcurrentUpgrade`; fix with a validating webhook or namespace lease.
- **Precheck wake-up**: operator watches `FleetUpgrade` only, so recovery waits up to 30s instead of reacting immediately to `Deployment`/`StatefulSet` events.
- **Next (Weeks 5–6)**: export custom Prometheus metrics (rollouts, rollbacks, wave duration), add Grafana dashboard, and polish deployment docs.
