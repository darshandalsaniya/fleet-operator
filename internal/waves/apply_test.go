package waves

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestWithTag(t *testing.T) {
	tests := map[string]string{
		"app":                  "app:v2",
		"app:1.2.3":            "app:v2",
		"reg:5000/app":         "reg:5000/app:v2",
		"reg:5000/app:1.2.3":   "reg:5000/app:v2",
		"app@sha256:abc":       "app:v2",
		"app:1.2.3@sha256:abc": "app:v2",
	}
	for in, want := range tests {
		if got := withTag(in, "v2"); got != want {
			t.Errorf("withTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func podSpec(images ...string) corev1.PodTemplateSpec {
	cs := make([]corev1.Container, 0, len(images))
	for i, img := range images {
		cs = append(cs, corev1.Container{Name: string(rune('a' + i)), Image: img})
	}
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: cs}}
}

func TestApply(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "ns"} }
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Template: podSpec("app:1.0.0", "sidecar:9")}},
		&appsv1.Deployment{ObjectMeta: meta("done"), Spec: appsv1.DeploymentSpec{Template: podSpec("app:v2")}},
		&appsv1.Deployment{ObjectMeta: meta("empty")},
		&appsv1.StatefulSet{ObjectMeta: meta("db"), Spec: appsv1.StatefulSetSpec{Template: podSpec("db:1.0.0")}},
	).Build()

	get := func() []client.Object {
		var units []client.Object
		for _, n := range []string{"web", "done", "empty"} {
			d := &appsv1.Deployment{}
			if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: n}, d); err != nil {
				t.Fatal(err)
			}
			units = append(units, d)
		}
		s := &appsv1.StatefulSet{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "db"}, s); err != nil {
			t.Fatal(err)
		}
		return append(units, s)
	}

	n, err := Apply(context.Background(), c, get(), "v2")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 2 { // web and db; done is already at v2 and empty has no container
		t.Errorf("changed = %d, want 2", n)
	}
	units := get()
	if img := units[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[0].Image; img != "app:v2" {
		t.Errorf("web image = %q, want app:v2", img)
	}
	if img := units[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[1].Image; img != "sidecar:9" {
		t.Errorf("web sidecar = %q, want it untouched", img)
	}
	if img := units[3].(*appsv1.StatefulSet).Spec.Template.Spec.Containers[0].Image; img != "db:v2" {
		t.Errorf("db image = %q, want db:v2", img)
	}

	if n, err := Apply(context.Background(), c, get(), "v2"); err != nil || n != 0 {
		t.Errorf("second run = (%d, %v), want (0, nil)", n, err)
	}
	if _, err := Apply(context.Background(), c, []client.Object{&corev1.Pod{}}, "v2"); err == nil {
		t.Error("unsupported unit type: want an error")
	}
}

func TestUnitKeyAndImageOf(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web"}, Spec: appsv1.DeploymentSpec{Template: podSpec("app:1.0.0")}}
	s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "web"}, Spec: appsv1.StatefulSetSpec{Template: podSpec("db:2.0.0")}}
	empty := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "empty"}}

	if k, err := UnitKey(d); err != nil || k != "Deployment/web" {
		t.Errorf("UnitKey(Deployment) = (%q, %v), want (Deployment/web, nil)", k, err)
	}
	if k, err := UnitKey(s); err != nil || k != "StatefulSet/web" {
		t.Errorf("UnitKey(StatefulSet) = (%q, %v), want (StatefulSet/web, nil)", k, err)
	}
	if _, err := UnitKey(&corev1.Pod{}); err == nil {
		t.Error("UnitKey(Pod): want an error")
	}
	if img, err := ImageOf(d); err != nil || img != "app:1.0.0" {
		t.Errorf("ImageOf(d) = (%q, %v), want (app:1.0.0, nil)", img, err)
	}
	if img, err := ImageOf(empty); err != nil || img != "" {
		t.Errorf("ImageOf(empty) = (%q, %v), want (\"\", nil)", img, err)
	}
	if _, err := ImageOf(&corev1.Pod{}); err == nil {
		t.Error("ImageOf(Pod): want an error")
	}
}

func TestRestore(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "ns"} }
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: meta("web"), Spec: appsv1.DeploymentSpec{Template: podSpec("app:v3", "sidecar:9")}},
		&appsv1.Deployment{ObjectMeta: meta("untouched"), Spec: appsv1.DeploymentSpec{Template: podSpec("app:v3")}},
		&appsv1.StatefulSet{ObjectMeta: meta("web"), Spec: appsv1.StatefulSetSpec{Template: podSpec("db:v3")}},
	).Build()

	get := func() []client.Object {
		d1, d2, s := &appsv1.Deployment{}, &appsv1.Deployment{}, &appsv1.StatefulSet{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "web"}, d1); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "untouched"}, d2); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "web"}, s); err != nil {
			t.Fatal(err)
		}
		return []client.Object{d1, d2, s}
	}

	prev := map[string]string{
		"Deployment/web":  "app:v2",
		"StatefulSet/web": "db:v1@sha256:abc",
	}
	n, err := Restore(context.Background(), c, get(), prev)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 2 {
		t.Errorf("restored = %d, want 2", n)
	}
	units := get()
	if img := units[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[0].Image; img != "app:v2" {
		t.Errorf("Deployment/web image = %q, want app:v2", img)
	}
	if img := units[0].(*appsv1.Deployment).Spec.Template.Spec.Containers[1].Image; img != "sidecar:9" {
		t.Errorf("Deployment/web sidecar = %q, want it untouched", img)
	}
	if img := units[1].(*appsv1.Deployment).Spec.Template.Spec.Containers[0].Image; img != "app:v3" {
		t.Errorf("Deployment/untouched image = %q, want app:v3", img)
	}
	if img := units[2].(*appsv1.StatefulSet).Spec.Template.Spec.Containers[0].Image; img != "db:v1@sha256:abc" {
		t.Errorf("StatefulSet/web image = %q, want db:v1@sha256:abc", img)
	}

	if n, err := Restore(context.Background(), c, get(), prev); err != nil || n != 0 {
		t.Errorf("second run = (%d, %v), want (0, nil)", n, err)
	}
	if _, err := Restore(context.Background(), c, []client.Object{&corev1.Pod{}}, prev); err == nil {
		t.Error("unsupported unit type: want an error")
	}
}
