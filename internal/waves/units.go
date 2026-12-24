package waves

import (
	"context"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// Units lists the workloads an upgrade moves: the Deployments and StatefulSets
// that the selector matches in the upgrade's namespace. The order is fixed
// (Deployments, then StatefulSets, each by name), so wave N always means the
// same workloads on every reconcile.
func Units(ctx context.Context, r client.Reader, fu *upgradesv1alpha1.FleetUpgrade) ([]client.Object, error) {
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

	slices.SortFunc(deployments.Items, func(a, b appsv1.Deployment) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(statefulSets.Items, func(a, b appsv1.StatefulSet) int { return strings.Compare(a.Name, b.Name) })

	units := make([]client.Object, 0, len(deployments.Items)+len(statefulSets.Items))
	for i := range deployments.Items {
		units = append(units, &deployments.Items[i])
	}
	for i := range statefulSets.Items {
		units = append(units, &statefulSets.Items[i])
	}
	return units, nil
}
