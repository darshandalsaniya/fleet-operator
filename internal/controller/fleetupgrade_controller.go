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

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"

	meta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FleetUpgradeReconciler reconciles a FleetUpgrade object
type FleetUpgradeReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=upgrades.example.com,resources=fleetupgrades/finalizers,verbs=update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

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

	if !equality.Semantic.DeepEqual(before, &fu.Status) {
		if err := r.Status().Update(ctx, &fu); err != nil {
			return ctrl.Result{}, err
		}
		// Events are best-effort, so emit after the write succeeds.
		if accepted {
			r.Recorder.Eventf(&fu, nil, "Normal", "Accepted", "Reconcile", "FleetUpgrade %s accepted", fu.Name)
		}
	}

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *FleetUpgradeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&upgradesv1alpha1.FleetUpgrade{}).
		Named("fleetupgrade").
		Complete(r)
}
