package precheck

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// workload is the part of a Deployment or StatefulSet that the checks need.
type workload struct {
	Label      string // for messages, e.g. "Deployment/web"
	Containers []corev1.Container
	Desired    int32
	Ready      int32
	Updated    int32 // replicas already running the latest pod template
	Observed   bool  // the controller has seen the latest spec
}

// selectedWorkloads lists the Deployments and StatefulSets that the upgrade's
// selector matches, in the upgrade's own namespace.
func selectedWorkloads(ctx context.Context, r client.Reader, fu *upgradesv1alpha1.FleetUpgrade) ([]workload, error) {
	selector, err := metav1.LabelSelectorAsSelector(&fu.Spec.Selector)
	if err != nil {
		return nil, fmt.Errorf("invalid selector: %w", err)
	}
	opts := []client.ListOption{client.InNamespace(fu.Namespace), client.MatchingLabelsSelector{Selector: selector}}

	var deployments appsv1.DeploymentList
	if err := r.List(ctx, &deployments, opts...); err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}
	var statefulSets appsv1.StatefulSetList
	if err := r.List(ctx, &statefulSets, opts...); err != nil {
		return nil, fmt.Errorf("list statefulsets: %w", err)
	}

	var out []workload
	for _, d := range deployments.Items {
		out = append(out, workload{"Deployment/" + d.Name, d.Spec.Template.Spec.Containers,
			replicas(d.Spec.Replicas), d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.ObservedGeneration >= d.Generation})
	}
	for _, s := range statefulSets.Items {
		out = append(out, workload{"StatefulSet/" + s.Name, s.Spec.Template.Spec.Containers,
			replicas(s.Spec.Replicas), s.Status.ReadyReplicas, s.Status.UpdatedReplicas, s.Status.ObservedGeneration >= s.Generation})
	}
	return out, nil
}

// replicas applies the Kubernetes default: a nil replicas field means 1.
func replicas(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}
