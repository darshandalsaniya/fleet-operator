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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
	"fleet-operator/internal/precheck"

	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FleetUpgradeReconciler reconciles a FleetUpgrade object
type FleetUpgradeReconciler struct {
	client.Client
	Scheme    *runtime.Scheme
	Recorder  events.EventRecorder
	Prechecks []precheck.Check
}

// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/finalizers,verbs=update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=apps,resources=deployments;statefulsets,verbs=get;list;watch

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
		if prechecked {
			if blocked {
				r.Recorder.Eventf(&fu, nil, "Warning", "PrechecksFailed", "Prechecks", "%s", summary)
			} else {
				r.Recorder.Eventf(&fu, nil, "Normal", "PrechecksPassed", "Prechecks", "%s", summary)
			}
		}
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
