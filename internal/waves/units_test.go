package waves

import (
	"context"
	"errors"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

type errReader struct{ client.Reader }

func (errReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("api down")
}

func TestUnits(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	app := map[string]string{"app": "web"}
	meta := func(name, ns string, labels map[string]string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.StatefulSet{ObjectMeta: meta("db-b", "ns", app)},
		&appsv1.StatefulSet{ObjectMeta: meta("db-a", "ns", app)},
		&appsv1.Deployment{ObjectMeta: meta("web-b", "ns", app)},
		&appsv1.Deployment{ObjectMeta: meta("web-a", "ns", app)},
		&appsv1.Deployment{ObjectMeta: meta("other", "ns", map[string]string{"app": "other"})},
		&appsv1.Deployment{ObjectMeta: meta("web-c", "elsewhere", app)},
	).Build()
	fu := &upgradesv1alpha1.FleetUpgrade{
		ObjectMeta: metav1.ObjectMeta{Name: "fu", Namespace: "ns"},
		Spec:       upgradesv1alpha1.FleetUpgradeSpec{Selector: metav1.LabelSelector{MatchLabels: app}},
	}

	units, err := Units(context.Background(), c, fu)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := make([]string, 0, len(units))
	for _, u := range units {
		got = append(got, u.GetName())
	}
	want := []string{"web-a", "web-b", "db-a", "db-b"} // Deployments first, then StatefulSets, each by name
	if !slices.Equal(got, want) {
		t.Errorf("units = %v, want %v", got, want)
	}
}

func TestUnitsErrors(t *testing.T) {
	bad := &upgradesv1alpha1.FleetUpgrade{Spec: upgradesv1alpha1.FleetUpgradeSpec{Selector: metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "app", Operator: "Bogus"}}}}}
	if _, err := Units(context.Background(), errReader{}, bad); err == nil {
		t.Error("invalid selector: want an error")
	}
	ok := &upgradesv1alpha1.FleetUpgrade{Spec: upgradesv1alpha1.FleetUpgradeSpec{Selector: metav1.LabelSelector{
		MatchLabels: map[string]string{"app": "web"}}}}
	if _, err := Units(context.Background(), errReader{}, ok); err == nil {
		t.Error("list failure: want an error")
	}
}
