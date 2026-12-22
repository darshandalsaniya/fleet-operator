package precheck

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// ReplicaHealth blocks the upgrade unless every selected workload is fully
// ready. Upgrading something already unhealthy makes a failure impossible to
// attribute: was it the old version or the new one?
type ReplicaHealth struct {
	Reader client.Reader
}

func (c *ReplicaHealth) Name() string { return "ReplicaHealth" }

func (c *ReplicaHealth) Run(ctx context.Context, fu *upgradesv1alpha1.FleetUpgrade) (Result, error) {
	workloads, err := selectedWorkloads(ctx, c.Reader, fu)
	if err != nil {
		return Result{}, err
	}
	if len(workloads) == 0 {
		return Result{Severity: SeverityBlock, Message: "no Deployments or StatefulSets match the selector"}, nil
	}

	var unhealthy []string
	for _, w := range workloads {
		// Updated != Desired catches a rollout that is stuck halfway: the old
		// pods keep Ready == Desired, so readiness alone would pass it.
		if !w.Observed || w.Ready != w.Desired || w.Updated != w.Desired {
			unhealthy = append(unhealthy, fmt.Sprintf("%s (%d/%d ready, %d/%d updated)", w.Label, w.Ready, w.Desired, w.Updated, w.Desired))
		}
	}
	if len(unhealthy) > 0 {
		return Result{Severity: SeverityBlock, Message: fmt.Sprintf("%d of %d workloads not ready: %v", len(unhealthy), len(workloads), unhealthy)}, nil
	}
	return Result{Passed: true, Message: fmt.Sprintf("%d workloads ready", len(workloads))}, nil
}
