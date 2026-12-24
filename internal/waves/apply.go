package waves

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Apply moves each unit's first container to the image tag version and returns
// how many units it changed. A unit already at that tag is left alone, so
// running it again changes nothing. Kubernetes does the actual rollout.
func Apply(ctx context.Context, c client.Client, units []client.Object, version string) (int, error) {
	changed := 0
	for _, u := range units {
		var containers []corev1.Container
		switch o := u.(type) {
		case *appsv1.Deployment:
			containers = o.Spec.Template.Spec.Containers
		case *appsv1.StatefulSet:
			containers = o.Spec.Template.Spec.Containers
		default:
			return changed, fmt.Errorf("unsupported unit type %T", u)
		}
		if len(containers) == 0 {
			continue
		}
		want := withTag(containers[0].Image, version)
		if containers[0].Image == want {
			continue
		}
		patch := client.StrategicMergeFrom(u.DeepCopyObject().(client.Object))
		containers[0].Image = want // containers shares memory with u
		if err := c.Patch(ctx, u, patch); err != nil {
			return changed, fmt.Errorf("patch %s: %w", u.GetName(), err)
		}
		changed++
	}
	return changed, nil
}

// withTag replaces the tag (and any digest) of an image reference:
// "reg:5000/app:1.2.3" gives "reg:5000/app:v2", and "app" gives "app:v2".
func withTag(image, tag string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		image = image[:colon]
	}
	return image + ":" + tag
}
