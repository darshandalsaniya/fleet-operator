package waves

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func containersOf(u client.Object) ([]corev1.Container, error) {
	switch o := u.(type) {
	case *appsv1.Deployment:
		return o.Spec.Template.Spec.Containers, nil
	case *appsv1.StatefulSet:
		return o.Spec.Template.Spec.Containers, nil
	default:
		return nil, fmt.Errorf("unsupported unit type %T", u)
	}
}

// UnitKey returns a stable key ("<Kind>/<name>") so a Deployment and a
// StatefulSet with the same name never collide in status.previousImages.
func UnitKey(u client.Object) (string, error) {
	switch u.(type) {
	case *appsv1.Deployment:
		return "Deployment/" + u.GetName(), nil
	case *appsv1.StatefulSet:
		return "StatefulSet/" + u.GetName(), nil
	default:
		return "", fmt.Errorf("unsupported unit type %T", u)
	}
}

// ImageOf returns the unit's first container image, or "" if it has none.
func ImageOf(u client.Object) (string, error) {
	containers, err := containersOf(u)
	if err != nil {
		return "", err
	}
	if len(containers) == 0 {
		return "", nil
	}
	return containers[0].Image, nil
}

// Apply moves each unit's first container to the image tag version and returns
// how many units it changed. A unit already at that tag is left alone, so
// running it again changes nothing. Kubernetes does the actual rollout.
func Apply(ctx context.Context, c client.Client, units []client.Object, version string) (int, error) {
	changed := 0
	for _, u := range units {
		containers, err := containersOf(u)
		if err != nil {
			return changed, err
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

// Restore patches each unit whose key is in prev back to its recorded image
// string and returns how many units it changed. Idempotent: units already at
// the recorded image (or absent from prev) are left alone.
func Restore(ctx context.Context, c client.Client, units []client.Object, prev map[string]string) (int, error) {
	changed := 0
	for _, u := range units {
		key, err := UnitKey(u)
		if err != nil {
			return changed, err
		}
		want, ok := prev[key]
		if !ok || want == "" {
			continue
		}
		containers, err := containersOf(u)
		if err != nil {
			return changed, err
		}
		if len(containers) == 0 || containers[0].Image == want {
			continue
		}
		patch := client.StrategicMergeFrom(u.DeepCopyObject().(client.Object))
		containers[0].Image = want
		if err := c.Patch(ctx, u, patch); err != nil {
			return changed, fmt.Errorf("restore %s: %w", key, err)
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
