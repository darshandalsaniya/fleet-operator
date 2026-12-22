package precheck

import (
	"context"
	"fmt"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// Severity says how much a failed check matters.
type Severity string

const (
	// SeverityWarn: surface the problem, but the upgrade may start.
	SeverityWarn Severity = "Warn"
	// SeverityBlock: the upgrade must not start.
	SeverityBlock Severity = "Block"
)

// Result is the outcome of one check.
type Result struct {
	// Name is set by Run from Check.Name().
	Name   string
	Passed bool
	// Severity is meaningful only when Passed is false.
	Severity Severity
	Message  string
}

// Check is one safety check run before an upgrade starts.
// Return an error only if the check could not run; a failed check is a Result.
type Check interface {
	Name() string
	Run(ctx context.Context, fu *upgradesv1alpha1.FleetUpgrade) (Result, error)
}

// Run runs every check in order and returns their results in the same
// order. A failed check is a normal result, so later checks still run. If a
// check cannot run at all (it returns an error), Run stops and returns
// that error so the reconcile retries instead of guessing.
func Run(ctx context.Context, checks []Check, fu *upgradesv1alpha1.FleetUpgrade) ([]Result, error) {
	var results []Result
	for _, check := range checks {
		result, err := check.Run(ctx, fu)
		if err != nil {
			return nil, fmt.Errorf("precheck %s: %w", check.Name(), err)
		}
		result.Name = check.Name()
		results = append(results, result)
	}
	return results, nil
}

func HasBlocking(results []Result) bool {
	for _, result := range results {
		if !result.Passed && result.Severity == SeverityBlock {
			return true
		}
	}
	return false
}
