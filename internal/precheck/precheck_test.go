package precheck

import (
	"context"
	"errors"
	"strings"
	"testing"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// fakeCheck returns a fixed result or error and records whether it ran.
type fakeCheck struct {
	name   string
	result Result
	err    error
	ran    *bool
}

func (f fakeCheck) Name() string { return f.name }

func (f fakeCheck) Run(_ context.Context, _ *upgradesv1alpha1.FleetUpgrade) (Result, error) {
	if f.ran != nil {
		*f.ran = true
	}
	return f.result, f.err
}

func pass(name string) fakeCheck {
	return fakeCheck{name: name, result: Result{Name: name, Passed: true}}
}

func fail(name string, sev Severity) fakeCheck {
	return fakeCheck{name: name, result: Result{Name: name, Severity: sev, Message: name + " failed"}}
}

func TestRun(t *testing.T) {
	boom := errors.New("api unavailable")

	tests := []struct {
		name         string
		checks       []Check
		wantErr      bool
		wantNames    []string
		wantBlocking bool
	}{
		{
			name:      "no checks",
			checks:    nil,
			wantNames: nil,
		},
		{
			name:      "all pass",
			checks:    []Check{pass("a"), pass("b")},
			wantNames: []string{"a", "b"},
		},
		{
			name:      "warn only does not block",
			checks:    []Check{pass("a"), fail("b", SeverityWarn)},
			wantNames: []string{"a", "b"},
		},
		{
			name:         "block only",
			checks:       []Check{fail("a", SeverityBlock), pass("b")},
			wantNames:    []string{"a", "b"},
			wantBlocking: true,
		},
		{
			name:         "block and warn together",
			checks:       []Check{fail("a", SeverityWarn), fail("b", SeverityBlock)},
			wantNames:    []string{"a", "b"},
			wantBlocking: true,
		},
		{
			name:      "a failed block does not stop later checks",
			checks:    []Check{fail("a", SeverityBlock), fail("b", SeverityBlock), pass("c")},
			wantNames: []string{"a", "b", "c"}, wantBlocking: true,
		},
		{
			name:      "order follows the input order",
			checks:    []Check{pass("z"), pass("m"), pass("a")},
			wantNames: []string{"z", "m", "a"},
		},
		{
			name: "a check that cannot run returns an error and no results",
			checks: []Check{
				pass("a"),
				fakeCheck{name: "broken", err: boom},
				pass("c"),
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := Run(context.Background(), tt.checks, &upgradesv1alpha1.FleetUpgrade{})

			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got nil")
				}
				if results != nil {
					t.Fatalf("expected no results on error, got %v", results)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(results) != len(tt.wantNames) {
				t.Fatalf("got %d results, want %d", len(results), len(tt.wantNames))
			}
			for i, want := range tt.wantNames {
				if results[i].Name != want {
					t.Errorf("results[%d].Name = %q, want %q", i, results[i].Name, want)
				}
			}
			if got := HasBlocking(results); got != tt.wantBlocking {
				t.Errorf("HasBlocking = %v, want %v", got, tt.wantBlocking)
			}
		})
	}
}

const replicaHealthCheck = "replica-health"

func TestRunErrorWrapsAndNamesCheck(t *testing.T) {
	boom := errors.New("api unavailable")
	_, err := Run(context.Background(),
		[]Check{fakeCheck{name: replicaHealthCheck, err: boom}},
		&upgradesv1alpha1.FleetUpgrade{})

	if !errors.Is(err, boom) {
		t.Errorf("error should wrap the cause, got %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), replicaHealthCheck) {
		t.Errorf("error should name the failing check, got %v", err)
	}
}

func TestRunStopsAtFirstError(t *testing.T) {
	var laterRan bool
	_, err := Run(context.Background(), []Check{
		fakeCheck{name: "broken", err: errors.New("x")},
		fakeCheck{name: "later", result: Result{Passed: true}, ran: &laterRan},
	}, &upgradesv1alpha1.FleetUpgrade{})

	if err == nil {
		t.Fatal("expected an error")
	}
	if laterRan {
		t.Error("checks after an error should not run")
	}
}

func TestRunSetsNameFromCheck(t *testing.T) {
	// The fake returns a Result with no Name; the runner must fill it in.
	check := fakeCheck{name: replicaHealthCheck, result: Result{Passed: true}}
	results, err := Run(context.Background(), []Check{check}, &upgradesv1alpha1.FleetUpgrade{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results[0].Name != replicaHealthCheck {
		t.Errorf("Name = %q, want %q", results[0].Name, replicaHealthCheck)
	}
}

func TestHasBlockingIgnoresPassedResults(t *testing.T) {
	// Severity is meaningful only when a check failed: a passed result must
	// never block, whatever severity it carries.
	results := []Result{
		{Name: "a", Passed: true, Severity: SeverityBlock},
		{Name: "b", Passed: true, Severity: SeverityWarn},
	}
	if HasBlocking(results) {
		t.Error("a passed Block result must not block")
	}
}
