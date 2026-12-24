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
	var cs []corev1.Container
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
