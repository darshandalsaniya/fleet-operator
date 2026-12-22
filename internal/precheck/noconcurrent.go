package precheck

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// NoConcurrentUpgrade blocks the upgrade if another FleetUpgrade in the same
// namespace is already running. Deliberately conservative: it does not compare
// selectors, so the rule is one active upgrade per namespace.
type NoConcurrentUpgrade struct {
	Reader client.Reader
}

func (c *NoConcurrentUpgrade) Name() string { return "NoConcurrentUpgrade" }

func (c *NoConcurrentUpgrade) Run(ctx context.Context, fu *upgradesv1alpha1.FleetUpgrade) (Result, error) {
	var all upgradesv1alpha1.FleetUpgradeList
	if err := c.Reader.List(ctx, &all, client.InNamespace(fu.Namespace)); err != nil {
		return Result{}, fmt.Errorf("list fleetupgrades: %w", err)
	}

	var active []string
	for _, other := range all.Items {
		switch other.Status.Phase {
		case upgradesv1alpha1.PhaseProgressing, upgradesv1alpha1.PhasePaused, upgradesv1alpha1.PhaseRollingBack:
			if other.Name != fu.Name {
				active = append(active, other.Name)
			}
		}
	}
	if len(active) > 0 {
		return Result{Severity: SeverityBlock, Message: fmt.Sprintf("another upgrade is active in this namespace: %v", active)}, nil
	}
	return Result{Passed: true, Message: "no other upgrade is active"}, nil
}
