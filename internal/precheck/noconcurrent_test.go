package precheck

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

func upgrade(name, ns string, phase upgradesv1alpha1.Phase) *upgradesv1alpha1.FleetUpgrade {
	return &upgradesv1alpha1.FleetUpgrade{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Status:     upgradesv1alpha1.FleetUpgradeStatus{Phase: phase},
	}
}

func TestNoConcurrentUpgrade(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := upgradesv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const (
		pending     = upgradesv1alpha1.PhasePending
		progressing = upgradesv1alpha1.PhaseProgressing
		paused      = upgradesv1alpha1.PhasePaused
		rollingBack = upgradesv1alpha1.PhaseRollingBack
		succeeded   = upgradesv1alpha1.PhaseSucceeded
		failed      = upgradesv1alpha1.PhaseFailed
		onlyX       = "[x]"
	)

	tests := []struct {
		name       string
		others     []client.Object
		wantPassed bool
		wantMsg    string
	}{
		{"no other upgrades", nil, true, ""},
		{"only itself exists", []client.Object{upgrade("me", "ns", progressing)}, true, ""},
		{"another is progressing", []client.Object{upgrade("x", "ns", progressing)}, false, onlyX},
		{"another is paused", []client.Object{upgrade("x", "ns", paused)}, false, onlyX},
		{"another is rolling back", []client.Object{upgrade("x", "ns", rollingBack)}, false, onlyX},
		{"others that are not running are ignored", []client.Object{
			upgrade("a", "ns", pending), upgrade("b", "ns", succeeded), upgrade("c", "ns", failed), upgrade("d", "ns", "")}, true, ""},
		{"another namespace is ignored", []client.Object{upgrade("x", "elsewhere", progressing)}, true, ""},
		{"all active ones are named", []client.Object{upgrade("x", "ns", progressing), upgrade("y", "ns", paused)}, false, "x y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.others...).Build()
			res, err := (&NoConcurrentUpgrade{Reader: c}).Run(context.Background(), upgrade("me", "ns", pending))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Passed != tt.wantPassed {
				t.Fatalf("Passed = %v, want %v (%q)", res.Passed, tt.wantPassed, res.Message)
			}
			if !tt.wantPassed && res.Severity != SeverityBlock {
				t.Errorf("Severity = %q, want Block", res.Severity)
			}
			if !strings.Contains(res.Message, tt.wantMsg) {
				t.Errorf("Message = %q, want it to contain %q", res.Message, tt.wantMsg)
			}
		})
	}
}

func TestNoConcurrentUpgradeListErrorIsAnError(t *testing.T) {
	if _, err := (&NoConcurrentUpgrade{Reader: errReader{}}).Run(context.Background(), upgrade("me", "ns", "")); err == nil {
		t.Fatal("a failed API call must return an error, not a Result")
	}
}
