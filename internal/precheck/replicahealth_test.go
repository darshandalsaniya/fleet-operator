package precheck

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

func i32(v int32) *int32 { return &v }

// replicas0 is the desired count the test objects report as already updated, so
// only the stuck-rollout cases override it.
func replicas0(r *int32) int32 { return replicas(r) }

func deploy(name, ns string, labels map[string]string, replicas *int32, ready int32, gen, observed int64) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, Generation: gen},
		Spec:       appsv1.DeploymentSpec{Replicas: replicas},
		Status:     appsv1.DeploymentStatus{ReadyReplicas: ready, UpdatedReplicas: replicas0(replicas), ObservedGeneration: observed},
	}
}

func sts(name, ns string, labels map[string]string, replicas *int32, ready int32, gen, observed int64) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, Generation: gen},
		Spec:       appsv1.StatefulSetSpec{Replicas: replicas},
		Status:     appsv1.StatefulSetStatus{ReadyReplicas: ready, UpdatedReplicas: replicas0(replicas), ObservedGeneration: observed},
	}
}

type errReader struct{ client.Reader }

func (errReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("api down")
}

func TestReplicaHealth(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	app := map[string]string{"app": "web"}
	other := map[string]string{"app": "other"}

	tests := []struct {
		name         string
		objs         []client.Object
		selector     metav1.LabelSelector
		wantPassed   bool
		wantContains string
	}{
		{
			name:       "all ready",
			objs:       []client.Object{deploy("a", "ns", app, i32(3), 3, 1, 1), sts("b", "ns", app, i32(2), 2, 1, 1)},
			selector:   metav1.LabelSelector{MatchLabels: app},
			wantPassed: true,
		},
		{
			name:         "deployment missing a replica",
			objs:         []client.Object{deploy("a", "ns", app, i32(3), 2, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "Deployment/a (2/3 ready",
		},
		{
			name:         "statefulset missing a replica",
			objs:         []client.Object{sts("b", "ns", app, i32(3), 1, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "StatefulSet/b (1/3 ready",
		},
		{
			name:         "one bad among good",
			objs:         []client.Object{deploy("good", "ns", app, i32(1), 1, 1, 1), deploy("bad", "ns", app, i32(1), 0, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "1 of 2 workloads not ready",
		},
		{
			name:         "stale status: spec changed, controller has not caught up",
			objs:         []client.Object{deploy("a", "ns", app, i32(3), 3, 2, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "Deployment/a",
		},
		{
			name:       "nil replicas defaults to 1",
			objs:       []client.Object{deploy("a", "ns", app, nil, 1, 1, 1)},
			selector:   metav1.LabelSelector{MatchLabels: app},
			wantPassed: true,
		},
		{
			name:         "nil replicas with none ready",
			objs:         []client.Object{deploy("a", "ns", app, nil, 0, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "0/1 ready",
		},
		{
			name: "stuck rollout: old pods ready, new pod not",
			objs: []client.Object{func() client.Object {
				d := deploy("a", "ns", app, i32(2), 2, 1, 1)
				d.Status.UpdatedReplicas = 1
				return d
			}()},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "Deployment/a (2/2 ready, 1/2 updated)",
		},
		{
			name: "stuck statefulset rollout",
			objs: []client.Object{func() client.Object {
				s := sts("b", "ns", app, i32(3), 3, 1, 1)
				s.Status.UpdatedReplicas = 1
				return s
			}()},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "StatefulSet/b (3/3 ready, 1/3 updated)",
		},
		{
			name:         "no workloads match",
			objs:         []client.Object{deploy("a", "ns", other, i32(1), 1, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "no Deployments or StatefulSets match",
		},
		{
			name:         "other namespace is ignored",
			objs:         []client.Object{deploy("a", "elsewhere", app, i32(1), 1, 1, 1)},
			selector:     metav1.LabelSelector{MatchLabels: app},
			wantContains: "no Deployments or StatefulSets match",
		},
		{
			name:       "unselected unhealthy workload is ignored",
			objs:       []client.Object{deploy("a", "ns", app, i32(1), 1, 1, 1), deploy("x", "ns", other, i32(1), 0, 1, 1)},
			selector:   metav1.LabelSelector{MatchLabels: app},
			wantPassed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.objs...).Build()
			fu := &upgradesv1alpha1.FleetUpgrade{
				ObjectMeta: metav1.ObjectMeta{Name: "fu", Namespace: "ns"},
				Spec:       upgradesv1alpha1.FleetUpgradeSpec{Selector: tt.selector},
			}
			res, err := (&ReplicaHealth{Reader: c}).Run(context.Background(), fu)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Passed != tt.wantPassed {
				t.Fatalf("Passed = %v, want %v (message %q)", res.Passed, tt.wantPassed, res.Message)
			}
			if !tt.wantPassed && res.Severity != SeverityBlock {
				t.Errorf("Severity = %q, want Block", res.Severity)
			}
			if !strings.Contains(res.Message, tt.wantContains) {
				t.Errorf("Message = %q, want it to contain %q", res.Message, tt.wantContains)
			}
		})
	}
}

func TestReplicaHealthListErrorIsAnError(t *testing.T) {
	fu := &upgradesv1alpha1.FleetUpgrade{Spec: upgradesv1alpha1.FleetUpgradeSpec{
		Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	_, err := (&ReplicaHealth{Reader: errReader{}}).Run(context.Background(), fu)
	if err == nil {
		t.Fatal("a failed API call must return an error, not a Result")
	}
}

func TestReplicaHealthInvalidSelectorIsAnError(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	fu := &upgradesv1alpha1.FleetUpgrade{Spec: upgradesv1alpha1.FleetUpgradeSpec{Selector: metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "app", Operator: "Bogus"}}}}}
	if _, err := (&ReplicaHealth{Reader: c}).Run(context.Background(), fu); err == nil {
		t.Fatal("an invalid selector must return an error")
	}
}
