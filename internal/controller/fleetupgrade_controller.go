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
	before := fu.Status.DeepCopy()
	accepted := fu.Status.Phase == ""

	if accepted {
		fu.Status.Phase = upgradesv1alpha1.PhasePending
		meta.SetStatusCondition(&fu.Status.Conditions, metav1.Condition{
			Type:               "Ready",
			Status:             metav1.ConditionFalse,
			Reason:             "Pending",
			Message:            "Waiting to start",
			ObservedGeneration: fu.Generation,
		})
		fu.Status.ObservedGeneration = fu.Generation
	}

	// Run the prechecks while Pending, until they have passed for this spec.
	// Comparing ObservedGeneration re-runs them if the spec is edited meanwhile.
	var (
		requeue    time.Duration
		prechecked bool
		blocked    bool
		summary    string
	)
	passed := meta.FindStatusCondition(fu.Status.Conditions, "PrechecksPassed")
	alreadyPassed := passed != nil && passed.Status == metav1.ConditionTrue && passed.ObservedGeneration == fu.Generation
	if fu.Status.Phase == upgradesv1alpha1.PhasePending && !alreadyPassed {
		results, err := precheck.Run(ctx, r.Prechecks, &fu)
		if err != nil {
			return ctrl.Result{}, err // could not run: retry with backoff
		}
		prechecked = true
		blocked = precheck.HasBlocking(results)
		summary = summarize(results)

		cond := metav1.Condition{
			Type:               "PrechecksPassed",
			Status:             metav1.ConditionTrue,
			Reason:             "PrechecksPassed",
			Message:            summary,
			ObservedGeneration: fu.Generation,
		}
		if blocked {
			cond.Status = metav1.ConditionFalse
			cond.Reason = "PrechecksFailed"
			// Nothing wakes us when the cluster heals, so look again later.
			requeue = 30 * time.Second
		}
		meta.SetStatusCondition(&fu.Status.Conditions, cond)
	}

	// Once the prechecks pass, plan the waves against the real number of units.
	// A wave list that cannot be planned is a spec error that waiting will not
	// fix, so it fails instead of retrying.
	var (
		started, invalid, succeeded bool
		gateChecked                 bool
		gateRes                     healthgate.Result
		moved                       int
		movedWave                   string
	)
	if (fu.Status.Phase == upgradesv1alpha1.PhasePending && !blocked) || fu.Status.Phase == upgradesv1alpha1.PhaseProgressing {
		units, err := waves.Units(ctx, r.Client, &fu)
		if err != nil {
			return ctrl.Result{}, err
		}
		counts, planErr := waves.Plan(len(units), fu.Spec.Waves)
		cond := metav1.Condition{Type: "Progressing", ObservedGeneration: fu.Generation}
		switch {
		case planErr != nil:
			invalid = true
			fu.Status.Phase = upgradesv1alpha1.PhaseFailed
			cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "InvalidWaves", planErr.Error()
			meta.SetStatusCondition(&fu.Status.Conditions, cond)
		case fu.Status.Phase == upgradesv1alpha1.PhasePending:
			started = true
			fu.Status.Phase = upgradesv1alpha1.PhaseProgressing
			fu.Status.CurrentWave = 0
			cond.Status, cond.Reason = metav1.ConditionTrue, "Started"
			cond.Message = fmt.Sprintf("%d workloads in %d waves", len(units), len(fu.Spec.Waves))
			meta.SetStatusCondition(&fu.Status.Conditions, cond)
		}

		// Move the workloads up to the end of the current wave. Ones already at
		// the target version are skipped, so repeating this is harmless.
		if fu.Status.Phase == upgradesv1alpha1.PhaseProgressing && int(fu.Status.CurrentWave) < len(counts) {
			moved, err = waves.Apply(ctx, r.Client, units[:counts[fu.Status.CurrentWave]], fu.Spec.TargetVersion)
			if err != nil {
				return ctrl.Result{}, err
			}
			movedWave = fu.Spec.Waves[fu.Status.CurrentWave].Name

			// The wave is in place. The bake time counts from the first reconcile
			// that sees it so; the stored time survives operator restarts. Wait for
			// whatever is left of it (no sleeping: requeue instead).
			now := r.Clock.Now()
			if fu.Status.WaveAppliedAt == nil {
				applied := metav1.NewTime(now)
				fu.Status.WaveAppliedAt = &applied
			}
			var left time.Duration
			if fu.Spec.BakeTime != nil {
				left = fu.Status.WaveAppliedAt.Add(fu.Spec.BakeTime.Duration).Sub(now)
			}

			// Baked: check the health gate, then advance or finish.
			switch {
			case left > 0:
				requeue = left
			default:
				if r.HealthGate != nil {
					res, err := r.HealthGate.Check(ctx, fu.Spec.TargetVersion, fu.Spec.HealthGate.MaxErrorPercent)
					if err != nil {
						return ctrl.Result{}, err
					}
					gateChecked = true
					gateRes = res
					cond := metav1.Condition{Type: "HealthGatePassed", ObservedGeneration: fu.Generation}
					switch {
					case !res.HasData:
						cond.Status, cond.Reason, cond.Message = metav1.ConditionUnknown, "NoData", res.Message
						meta.SetStatusCondition(&fu.Status.Conditions, cond)
						requeue = 30 * time.Second
					case !res.Passed:
						cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "HealthGateFailed", res.Message
						meta.SetStatusCondition(&fu.Status.Conditions, cond)
						fu.Status.Phase = upgradesv1alpha1.PhasePaused
						meta.SetStatusCondition(&fu.Status.Conditions, metav1.Condition{
							Type: "Progressing", Status: metav1.ConditionFalse, Reason: "HealthGateFailed",
							Message: res.Message, ObservedGeneration: fu.Generation,
						})
					default:
						cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "HealthGatePassed", res.Message
						meta.SetStatusCondition(&fu.Status.Conditions, cond)
					}
				}

				if fu.Status.Phase == upgradesv1alpha1.PhaseProgressing && requeue == 0 {
					if int(fu.Status.CurrentWave)+1 < len(counts) {
						fu.Status.CurrentWave++
						fu.Status.WaveAppliedAt = nil
					} else {
						succeeded = true
						fu.Status.Phase = upgradesv1alpha1.PhaseSucceeded
						meta.SetStatusCondition(&fu.Status.Conditions, metav1.Condition{
							Type: "Progressing", Status: metav1.ConditionFalse, Reason: "Succeeded",
							Message: fmt.Sprintf("all %d waves done", len(counts)), ObservedGeneration: fu.Generation,
						})
						meta.SetStatusCondition(&fu.Status.Conditions, metav1.Condition{
							Type: "Ready", Status: metav1.ConditionTrue, Reason: "Succeeded",
							Message: "upgrade complete", ObservedGeneration: fu.Generation,
						})
					}
				}
			}
		}
	}

	if !equality.Semantic.DeepEqual(before, &fu.Status) {
		if err := r.Status().Update(ctx, &fu); err != nil {
			return ctrl.Result{}, err
		}
		// Events are best-effort, so emit after the write succeeds. A blocked
		// upgrade re-checks every 30s, but the status is then unchanged, so no
		// write happens and no event repeats.
		if accepted {
			r.Recorder.Eventf(&fu, nil, "Normal", "Accepted", "Reconcile", "FleetUpgrade %s accepted", fu.Name)
		}
		if started {
			r.Recorder.Eventf(&fu, nil, "Normal", "Started", "Waves", "%s", meta.FindStatusCondition(fu.Status.Conditions, "Progressing").Message)
		}
		if succeeded {
			r.Recorder.Eventf(&fu, nil, "Normal", "Succeeded", "Waves", "upgrade to %s complete", fu.Spec.TargetVersion)
		}
		if invalid {
			r.Recorder.Eventf(&fu, nil, "Warning", "InvalidWaves", "Waves", "%s", meta.FindStatusCondition(fu.Status.Conditions, "Progressing").Message)
		}
		if gateChecked {
			switch {
			case !gateRes.HasData:
				r.Recorder.Eventf(&fu, nil, "Normal", "HealthGateWaiting", "HealthGate", "%s", gateRes.Message)
			case !gateRes.Passed:
				r.Recorder.Eventf(&fu, nil, "Warning", "HealthGateFailed", "HealthGate", "%s", gateRes.Message)
			default:
				r.Recorder.Eventf(&fu, nil, "Normal", "HealthGatePassed", "HealthGate", "%s", gateRes.Message)
			}
		}
		if prechecked {
			if blocked {
				r.Recorder.Eventf(&fu, nil, "Warning", "PrechecksFailed", "Prechecks", "%s", summary)
			} else {
				r.Recorder.Eventf(&fu, nil, "Normal", "PrechecksPassed", "Prechecks", "%s", summary)
			}
		}
	}

	if moved > 0 {
		r.Recorder.Eventf(&fu, nil, "Normal", "WaveApplied", "Waves", "wave %q: %d workloads moved to %s", movedWave, moved, fu.Spec.TargetVersion)
	}

	return ctrl.Result{RequeueAfter: requeue}, nil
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
