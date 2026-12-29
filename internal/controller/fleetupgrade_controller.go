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
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
	"fleet-operator/internal/healthgate"
	"fleet-operator/internal/precheck"
	"fleet-operator/internal/waves"

	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	condReady            = "Ready"
	condProgressing      = "Progressing"
	condPrechecksPassed  = "PrechecksPassed"
	condHealthGatePassed = "HealthGatePassed"

	reasonHealthGateFailed = "HealthGateFailed"
	reasonSucceeded        = "Succeeded"
	reasonRolledBack       = "RolledBack"

	actionReconcile  = "Reconcile"
	actionWaves      = "Waves"
	actionHealthGate = "HealthGate"

	eventNormal  = "Normal"
	eventWarning = "Warning"
)

// FleetUpgradeReconciler reconciles a FleetUpgrade object
type FleetUpgradeReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	Recorder   events.EventRecorder
	Clock      clock.Clock
	Prechecks  []precheck.Check
	HealthGate healthgate.Checker
}

// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/finalizers,verbs=update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=apps,resources=deployments;statefulsets,verbs=get;list;watch;patch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/reconcile
func (r *FleetUpgradeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Step 1: fetch the object. If it is gone, there is nothing to do.
	var fu upgradesv1alpha1.FleetUpgrade
	if err := r.Get(ctx, req.NamespacedName, &fu); err != nil {
		// NotFound means the object was deleted after the event was queued.
		// Any other error is returned so controller-runtime retries with backoff.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	log.Info("reconciling", "name", fu.Name, "generation", fu.Generation)

	// Compute the desired status first, then write only if something changed.
	// That keeps every reconcile idempotent: a second run changes nothing.
	st := &reconcileState{r: r, fu: &fu, before: fu.Status.DeepCopy()}
	st.accept()
	st.handlePauseResume()

	if err := st.runPrechecks(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if err := st.reconcileWaves(ctx); err != nil {
		return ctrl.Result{}, err
	}
	// If this reconcile persisted PhaseRollingBack, yield so the watch event
	// drives the restore in a fresh reconcile (avoids 409 Conflict races).
	if st.yield {
		return ctrl.Result{}, nil
	}
	if err := st.reconcileRollback(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if err := st.saveStatus(ctx); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: st.requeue}, nil
}

type reconcileState struct {
	r      *FleetUpgradeReconciler
	fu     *upgradesv1alpha1.FleetUpgrade
	before *upgradesv1alpha1.FleetUpgradeStatus

	requeue time.Duration
	yield   bool

	accepted                    bool
	pausedByUser, resumed       bool
	prechecked, blocked         bool
	summary                     string
	started, invalid, succeeded bool
	gateChecked                 bool
	gateRes                     healthgate.Result
	rollbackStarted, rolledBack bool
	restored                    int
}

func (s *reconcileState) accept() {
	if s.fu.Status.Phase != "" {
		return
	}
	s.accepted = true
	s.fu.Status.Phase = upgradesv1alpha1.PhasePending
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type:               condReady,
		Status:             metav1.ConditionFalse,
		Reason:             "Pending",
		Message:            "Waiting to start",
		ObservedGeneration: s.fu.Generation,
	})
	s.fu.Status.ObservedGeneration = s.fu.Generation
}

// handlePauseResume applies user pause/resume without interrupting a rollback
// or terminal state, and never overrides a health-gate failure pause (Manual).
func (s *reconcileState) handlePauseResume() {
	prog := meta.FindStatusCondition(s.fu.Status.Conditions, condProgressing)
	switch {
	case s.fu.Spec.Paused && (s.fu.Status.Phase == upgradesv1alpha1.PhasePending || s.fu.Status.Phase == upgradesv1alpha1.PhaseProgressing):
		s.pausedByUser = true
		s.fu.Status.Phase = upgradesv1alpha1.PhasePaused
		meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
			Type:               condProgressing,
			Status:             metav1.ConditionFalse,
			Reason:             "PausedByUser",
			Message:            "paused by user",
			ObservedGeneration: s.fu.Generation,
		})
	case !s.fu.Spec.Paused && s.fu.Status.Phase == upgradesv1alpha1.PhasePaused && prog != nil && prog.Reason == "PausedByUser":
		s.resumed = true
		if s.fu.Status.WaveAppliedAt != nil || s.fu.Status.CurrentWave > 0 || len(s.fu.Status.PreviousImages) > 0 {
			s.fu.Status.Phase = upgradesv1alpha1.PhaseProgressing
		} else {
			s.fu.Status.Phase = upgradesv1alpha1.PhasePending
		}
		meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
			Type:               condProgressing,
			Status:             metav1.ConditionTrue,
			Reason:             "Resumed",
			Message:            "resumed by user",
			ObservedGeneration: s.fu.Generation,
		})
	}
}

// runPrechecks runs prechecks while Pending until they pass for this generation.
func (s *reconcileState) runPrechecks(ctx context.Context) error {
	passed := meta.FindStatusCondition(s.fu.Status.Conditions, condPrechecksPassed)
	alreadyPassed := passed != nil && passed.Status == metav1.ConditionTrue && passed.ObservedGeneration == s.fu.Generation
	if s.fu.Status.Phase != upgradesv1alpha1.PhasePending || alreadyPassed {
		return nil
	}
	results, err := precheck.Run(ctx, s.r.Prechecks, s.fu)
	if err != nil {
		return err // could not run: retry with backoff
	}
	s.prechecked = true
	s.blocked = precheck.HasBlocking(results)
	s.summary = summarize(results)

	cond := metav1.Condition{
		Type:               condPrechecksPassed,
		Status:             metav1.ConditionTrue,
		Reason:             condPrechecksPassed,
		Message:            s.summary,
		ObservedGeneration: s.fu.Generation,
	}
	if s.blocked {
		cond.Status = metav1.ConditionFalse
		cond.Reason = "PrechecksFailed"
		// Nothing wakes us when the cluster heals, so look again later.
		s.requeue = 30 * time.Second
	}
	meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
	return nil
}

func (s *reconcileState) saveStatus(ctx context.Context) error {
	if equality.Semantic.DeepEqual(s.before, &s.fu.Status) {
		return nil
	}
	if err := s.r.Status().Update(ctx, s.fu); err != nil {
		return err
	}
	s.before = s.fu.Status.DeepCopy()
	s.flushEvents()
	return nil
}

// flushEvents emits queued events after a status write succeeds and clears each
// flag so multiple status writes in one reconcile never duplicate an event.
func (s *reconcileState) flushEvents() {
	rec := s.r.Recorder
	if s.accepted {
		rec.Eventf(s.fu, nil, eventNormal, "Accepted", actionReconcile, "FleetUpgrade %s accepted", s.fu.Name)
		s.accepted = false
	}
	if s.pausedByUser {
		rec.Eventf(s.fu, nil, eventNormal, "Paused", actionReconcile, "paused by user")
		s.pausedByUser = false
	}
	if s.resumed {
		rec.Eventf(s.fu, nil, eventNormal, "Resumed", actionReconcile, "resumed by user")
		s.resumed = false
	}
	if s.prechecked {
		if s.blocked {
			rec.Eventf(s.fu, nil, eventWarning, "PrechecksFailed", "Prechecks", "%s", s.summary)
		} else {
			rec.Eventf(s.fu, nil, eventNormal, condPrechecksPassed, "Prechecks", "%s", s.summary)
		}
		s.prechecked = false
	}
	if s.started {
		rec.Eventf(s.fu, nil, eventNormal, "Started", actionWaves, "%s", meta.FindStatusCondition(s.fu.Status.Conditions, condProgressing).Message)
		s.started = false
	}
	if s.succeeded {
		rec.Eventf(s.fu, nil, eventNormal, reasonSucceeded, actionWaves, "upgrade to %s complete", s.fu.Spec.TargetVersion)
		s.succeeded = false
	}
	if s.invalid {
		rec.Eventf(s.fu, nil, eventWarning, "InvalidWaves", actionWaves, "%s", meta.FindStatusCondition(s.fu.Status.Conditions, condProgressing).Message)
		s.invalid = false
	}
	if s.gateChecked {
		switch {
		case !s.gateRes.HasData:
			rec.Eventf(s.fu, nil, eventNormal, "HealthGateWaiting", actionHealthGate, "%s", s.gateRes.Message)
		case !s.gateRes.Passed:
			rec.Eventf(s.fu, nil, eventWarning, reasonHealthGateFailed, actionHealthGate, "%s", s.gateRes.Message)
		default:
			rec.Eventf(s.fu, nil, eventNormal, condHealthGatePassed, actionHealthGate, "%s", s.gateRes.Message)
		}
		s.gateChecked = false
	}
	if s.rollbackStarted {
		rec.Eventf(s.fu, nil, eventWarning, "RollbackStarted", "Rollback", "%s", s.gateRes.Message)
		s.rollbackStarted = false
	}
	if s.rolledBack {
		rec.Eventf(s.fu, nil, eventNormal, reasonRolledBack, "Rollback", "rolled back %d workloads to previous images", s.restored)
		s.rolledBack = false
	}
}

func (s *reconcileState) reconcileWaves(ctx context.Context) error {
	if (s.fu.Status.Phase != upgradesv1alpha1.PhasePending || s.blocked) && s.fu.Status.Phase != upgradesv1alpha1.PhaseProgressing {
		return nil
	}
	units, err := waves.Units(ctx, s.r.Client, s.fu)
	if err != nil {
		return err
	}
	counts, planErr := waves.Plan(len(units), s.fu.Spec.Waves)
	cond := metav1.Condition{Type: condProgressing, ObservedGeneration: s.fu.Generation}
	switch {
	case planErr != nil:
		s.invalid = true
		s.fu.Status.Phase = upgradesv1alpha1.PhaseFailed
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "InvalidWaves", planErr.Error()
		meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
	case s.fu.Status.Phase == upgradesv1alpha1.PhasePending:
		s.started = true
		s.fu.Status.Phase = upgradesv1alpha1.PhaseProgressing
		s.fu.Status.CurrentWave = 0
		cond.Status, cond.Reason = metav1.ConditionTrue, "Started"
		cond.Message = fmt.Sprintf("%d workloads in %d waves", len(units), len(s.fu.Spec.Waves))
		meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
	}

	if s.fu.Status.Phase != upgradesv1alpha1.PhaseProgressing || int(s.fu.Status.CurrentWave) >= len(counts) {
		return nil
	}
	waveUnits := units[:counts[s.fu.Status.CurrentWave]]
	if err := s.snapshotPreviousImages(ctx, waveUnits); err != nil {
		return err
	}

	moved, err := waves.Apply(ctx, s.r.Client, waveUnits, s.fu.Spec.TargetVersion)
	if err != nil {
		return err
	}
	if moved > 0 {
		waveName := s.fu.Spec.Waves[s.fu.Status.CurrentWave].Name
		s.r.Recorder.Eventf(s.fu, nil, eventNormal, "WaveApplied", actionWaves, "wave %q: %d workloads moved to %s", waveName, moved, s.fu.Spec.TargetVersion)
	}

	// The bake time counts from the first reconcile that sees the wave in place.
	now := s.r.Clock.Now()
	if s.fu.Status.WaveAppliedAt == nil {
		applied := metav1.NewTime(now)
		s.fu.Status.WaveAppliedAt = &applied
	}
	if s.fu.Spec.BakeTime != nil {
		if left := s.fu.Status.WaveAppliedAt.Add(s.fu.Spec.BakeTime.Duration).Sub(now); left > 0 {
			s.requeue = left
			return nil
		}
	}

	if err := s.checkHealthGate(ctx); err != nil {
		return err
	}
	s.advanceWave(len(counts))
	return nil
}

// snapshotPreviousImages performs a write-ahead snapshot of each unit's original
// image before patching it, so a crash mid-wave cannot lose rollback targets.
func (s *reconcileState) snapshotPreviousImages(ctx context.Context, waveUnits []client.Object) error {
	changed := false
	for _, u := range waveUnits {
		key, err := waves.UnitKey(u)
		if err != nil {
			return err
		}
		if _, exists := s.fu.Status.PreviousImages[key]; exists {
			continue
		}
		img, err := waves.ImageOf(u)
		if err != nil {
			return err
		}
		if img == "" {
			continue
		}
		if s.fu.Status.PreviousImages == nil {
			s.fu.Status.PreviousImages = make(map[string]string)
		}
		s.fu.Status.PreviousImages[key] = img
		changed = true
	}
	if changed {
		return s.saveStatus(ctx)
	}
	return nil
}

func (s *reconcileState) checkHealthGate(ctx context.Context) error {
	if s.r.HealthGate == nil {
		return nil
	}
	res, err := s.r.HealthGate.Check(ctx, s.fu.Spec.TargetVersion, s.fu.Spec.HealthGate.MaxErrorPercent)
	if err != nil {
		return err
	}
	s.gateChecked = true
	s.gateRes = res
	cond := metav1.Condition{Type: condHealthGatePassed, ObservedGeneration: s.fu.Generation}
	switch {
	case !res.HasData:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionUnknown, "NoData", res.Message
		meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
		s.requeue = 30 * time.Second
	case !res.Passed:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, reasonHealthGateFailed, res.Message
		meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
		return s.handleGateFailure(ctx, res.Message)
	default:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, condHealthGatePassed, res.Message
		meta.SetStatusCondition(&s.fu.Status.Conditions, cond)
	}
	return nil
}

func (s *reconcileState) handleGateFailure(ctx context.Context, msg string) error {
	if s.fu.Spec.RollbackPolicy == upgradesv1alpha1.RollbackPolicyManual {
		s.fu.Status.Phase = upgradesv1alpha1.PhasePaused
		meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
			Type: condProgressing, Status: metav1.ConditionFalse, Reason: reasonHealthGateFailed,
			Message: msg, ObservedGeneration: s.fu.Generation,
		})
		return nil
	}
	s.rollbackStarted = true
	s.fu.Status.Phase = upgradesv1alpha1.PhaseRollingBack
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type: condProgressing, Status: metav1.ConditionFalse, Reason: "RollingBack",
		Message: msg, ObservedGeneration: s.fu.Generation,
	})
	// Persist RollingBack before restoring so a transient patch error resumes
	// rollback without re-querying the gate, then yield to the watch event.
	if err := s.saveStatus(ctx); err != nil {
		return err
	}
	s.yield = true
	return nil
}

func (s *reconcileState) advanceWave(totalWaves int) {
	if s.fu.Status.Phase != upgradesv1alpha1.PhaseProgressing || s.requeue != 0 {
		return
	}
	if int(s.fu.Status.CurrentWave)+1 < totalWaves {
		s.fu.Status.CurrentWave++
		s.fu.Status.WaveAppliedAt = nil
		return
	}
	s.succeeded = true
	s.fu.Status.Phase = upgradesv1alpha1.PhaseSucceeded
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type: condProgressing, Status: metav1.ConditionFalse, Reason: reasonSucceeded,
		Message: fmt.Sprintf("all %d waves done", totalWaves), ObservedGeneration: s.fu.Generation,
	})
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type: condReady, Status: metav1.ConditionTrue, Reason: reasonSucceeded,
		Message: "upgrade complete", ObservedGeneration: s.fu.Generation,
	})
}

func (s *reconcileState) reconcileRollback(ctx context.Context) error {
	if s.fu.Status.Phase != upgradesv1alpha1.PhaseRollingBack {
		return nil
	}
	units, err := waves.Units(ctx, s.r.Client, s.fu)
	if err != nil {
		return err
	}
	restored, err := waves.Restore(ctx, s.r.Client, units, s.fu.Status.PreviousImages)
	if err != nil {
		return err
	}
	s.restored = restored
	s.rolledBack = true
	s.fu.Status.Phase = upgradesv1alpha1.PhaseFailed
	s.fu.Status.WaveAppliedAt = nil
	msg := fmt.Sprintf("rolled back %d workloads to previous images", restored)
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type: condProgressing, Status: metav1.ConditionFalse, Reason: reasonRolledBack,
		Message: msg, ObservedGeneration: s.fu.Generation,
	})
	meta.SetStatusCondition(&s.fu.Status.Conditions, metav1.Condition{
		Type: condReady, Status: metav1.ConditionFalse, Reason: reasonRolledBack,
		Message: msg, ObservedGeneration: s.fu.Generation,
	})
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *FleetUpgradeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&upgradesv1alpha1.FleetUpgrade{}).
		Named("fleetupgrade").
		Complete(r)
}

// summarize lists every check that did not pass, with its severity, so a
// warning is visible even when nothing blocks.
func summarize(results []precheck.Result) string {
	var problems []string
	for _, r := range results {
		if !r.Passed {
			problems = append(problems, fmt.Sprintf("%s (%s): %s", r.Name, r.Severity, r.Message))
		}
	}
	if len(problems) == 0 {
		return "all checks passed"
	}
	return strings.Join(problems, "; ")
}
