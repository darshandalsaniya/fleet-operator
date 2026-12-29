package precheck

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

func TestImageTag(t *testing.T) {
	tests := map[string]string{
		"app:1.2.3":               "1.2.3",
		"reg.io/team/app:v1.2.3":  "v1.2.3",
		"reg:5000/app:1.2.3":      "1.2.3",
		"reg:5000/app":            "", // the port is not a tag
		"app":                     "",
		"app@sha256:abcdef":       "",
		"app:1.2.3@sha256:abcdef": "", // pinned by digest
		"":                        "",
		"app:latest":              "latest",
	}
	for image, want := range tests {
		if got := imageTag(image); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		name    string
		current string
		target  string
		wantSev Severity
		wantMsg string // substring; "" means fine
	}{
		{"patch bump", "1.4.2", "v1.4.3", SeverityWarn, ""},
		{"next minor", "1.4.2", "v1.5.0", SeverityWarn, ""},
		{"next major", "1.4.2", "v2.0.0", SeverityWarn, ""},
		{"v prefix on current", "v1.4.2", "v1.4.3", SeverityWarn, ""},
		{"same version", "1.4.2", "v1.4.2", SeverityWarn, "already at"},
		{"downgrade patch", "1.4.2", "v1.4.1", SeverityBlock, "downgrade"},
		{"downgrade major", "2.0.0", "v1.9.9", SeverityBlock, "downgrade"},
		{"skips minor", "1.4.2", "v1.6.0", SeverityBlock, "skips a minor"},
		{"skips major", "1.4.2", "v3.0.0", SeverityBlock, "skips a major"},
		{"latest tag", "latest", "v1.5.0", SeverityWarn, "cannot verify"},
		{"no tag", "", "v1.5.0", SeverityWarn, "cannot verify"},
		{"git sha tag", "9f8e7d6", "v1.5.0", SeverityWarn, "cannot verify"},
		{"prerelease to release", "1.5.0-rc.1", "v1.5.0", SeverityWarn, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sev, msg := compareVersions(tt.current, tt.target)
			if tt.wantMsg == "" {
				if msg != "" {
					t.Fatalf("expected fine, got %q", msg)
				}
				return
			}
			if sev != tt.wantSev || !strings.Contains(msg, tt.wantMsg) {
				t.Errorf("got (%s, %q), want (%s, contains %q)", sev, msg, tt.wantSev, tt.wantMsg)
			}
		})
	}
}

func withImage(d *appsv1.Deployment, images ...string) *appsv1.Deployment {
	for i, img := range images {
		d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers,
			corev1.Container{Name: "c" + string(rune('0'+i)), Image: img})
	}
	return d
}

func TestVersionCheck(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	app := map[string]string{"app": "web"}
	sel := metav1.LabelSelector{MatchLabels: app}
	mk := func(name string, images ...string) *appsv1.Deployment {
		return withImage(deploy(name, "ns", app, new(int32(1)), 1, 1), images...)
	}

	tests := []struct {
		name       string
		objs       []client.Object
		target     string
		wantPassed bool
		wantSev    Severity
		wantMsg    string
	}{
		{"upgrade ok", []client.Object{mk("a", "app:1.4.2")}, "1.5.0", true, "", ""},
		{"v prefix on target", []client.Object{mk("a", "app:1.4.2")}, "v1.4.3", true, "", ""},
		{"invalid target", []client.Object{mk("a", "app:1.4.2")}, "banana", false, SeverityBlock, "not a valid semantic version"},
		{"empty target", []client.Object{mk("a", "app:1.4.2")}, "", false, SeverityBlock, "not a valid semantic version"},
		{"downgrade", []client.Object{mk("a", "app:1.4.2")}, "1.4.1", false, SeverityBlock, "Deployment/a: downgrade"},
		{"skipped minor", []client.Object{mk("a", "app:1.4.2")}, "1.6.0", false, SeverityBlock, "skips a minor"},
		{"unparseable current warns", []client.Object{mk("a", "app:latest")}, "1.5.0", false, SeverityWarn, "cannot verify"},
		{"only the first container counts", []client.Object{mk("a", "app:1.4.2", "sidecar:9.9.9")}, "1.5.0", true, "", ""},
		{"no containers warns", []client.Object{mk("a")}, "1.5.0", false, SeverityWarn, "cannot verify"},
		{"statefulset is checked too", []client.Object{func() client.Object {
			s := sts("s", app, new(int32(1)), 1, 1)
			s.Spec.Template.Spec.Containers = []corev1.Container{{Image: "db:2.0.0"}}
			return s
		}()}, "1.0.0", false, SeverityBlock, "StatefulSet/s: downgrade"},
		{"worst wins: block beats warn", []client.Object{mk("a", "app:latest"), mk("b", "app:1.4.2")}, "1.4.1", false, SeverityBlock, "Deployment/b: downgrade"},
		{"worst wins: warn then block", []client.Object{mk("a", "app:1.4.2"), mk("b", "app:latest"), mk("c", "app:1.9.0")}, "1.5.0", false, SeverityBlock, "Deployment/c: downgrade"},
		{"all workloads fine", []client.Object{mk("good", "app:1.4.2"), mk("also-good", "app:1.4.9")}, "1.5.0", true, "", ""},
		{"no workloads passes (ReplicaHealth blocks)", nil, "1.5.0", true, "", "0 workloads"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.objs...).Build()
			fu := &upgradesv1alpha1.FleetUpgrade{
				ObjectMeta: metav1.ObjectMeta{Name: "fu", Namespace: "ns"},
				Spec:       upgradesv1alpha1.FleetUpgradeSpec{Selector: sel, TargetVersion: tt.target},
			}
			res, err := (&Version{Reader: c}).Run(context.Background(), fu)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Passed != tt.wantPassed {
				t.Fatalf("Passed = %v, want %v (%q)", res.Passed, tt.wantPassed, res.Message)
			}
			if !tt.wantPassed && res.Severity != tt.wantSev {
				t.Errorf("Severity = %q, want %q", res.Severity, tt.wantSev)
			}
			if !strings.Contains(res.Message, tt.wantMsg) {
				t.Errorf("Message = %q, want it to contain %q", res.Message, tt.wantMsg)
			}
		})
	}
}

func TestVersionCheckListErrorIsAnError(t *testing.T) {
	fu := &upgradesv1alpha1.FleetUpgrade{Spec: upgradesv1alpha1.FleetUpgradeSpec{TargetVersion: "1.0.0"}}
	if _, err := (&Version{Reader: errReader{}}).Run(context.Background(), fu); err == nil {
		t.Fatal("a failed API call must return an error, not a Result")
	}
}
