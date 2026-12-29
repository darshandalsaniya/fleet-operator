package precheck

import (
	"context"
	"fmt"
	"path"
	"strings"

	"golang.org/x/mod/semver"
	"sigs.k8s.io/controller-runtime/pkg/client"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// Version compares spec.targetVersion with the image tag each selected workload
// runs today (its first container). It blocks downgrades and skipped major or
// minor versions, and warns when the current tag is not a semantic version.
type Version struct {
	Reader client.Reader
}

func (c *Version) Name() string { return "Version" }

func (c *Version) Run(ctx context.Context, fu *upgradesv1alpha1.FleetUpgrade) (Result, error) {
	target, ok := normalizeSemver(fu.Spec.TargetVersion)
	if !ok {
		return Result{Severity: SeverityBlock, Message: fmt.Sprintf("targetVersion %q is not a valid semantic version", fu.Spec.TargetVersion)}, nil
	}
	workloads, err := selectedWorkloads(ctx, c.Reader, fu)
	if err != nil {
		return Result{}, err
	}

	severity := SeverityWarn
	var problems []string
	for _, w := range workloads {
		var image string
		if len(w.Containers) > 0 {
			image = w.Containers[0].Image
		}
		s, msg := compareVersions(imageTag(image), target)
		if msg == "" {
			continue
		}
		problems = append(problems, w.Label+": "+msg)
		if s == SeverityBlock {
			severity = SeverityBlock
		}
	}
	if len(problems) > 0 {
		return Result{Severity: severity, Message: strings.Join(problems, "; ")}, nil
	}
	return Result{Passed: true, Message: fmt.Sprintf("%d workloads can move to %s", len(workloads), target)}, nil
}

// imageTag returns the tag of an image reference, or "" if it has none:
// "reg:5000/app:1.2.3" gives "1.2.3", while "app" and "app@sha256:..." give "".
func imageTag(image string) string {
	if strings.Contains(image, "@") {
		return ""
	}
	_, tag, _ := strings.Cut(path.Base(image), ":") // path.Base drops the registry, so a port is not read as a tag
	return tag
}

// normalizeSemver accepts "1.2.3" or "v1.2.3" and returns the "v"-prefixed form
// that x/mod/semver expects.
func normalizeSemver(v string) (string, bool) {
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v, semver.IsValid(v)
}

// compareVersions says whether moving from currentTag to target (already
// normalized) is a problem. An empty message means it is fine.
func compareVersions(currentTag, target string) (Severity, string) {
	current, ok := normalizeSemver(currentTag)
	if !ok {
		return SeverityWarn, fmt.Sprintf("current tag %q is not a semantic version, cannot verify", currentTag)
	}
	cmp := semver.Compare(target, current)
	if cmp == 0 {
		return SeverityWarn, "already at " + current
	}
	if cmp < 0 {
		return SeverityBlock, fmt.Sprintf("downgrade from %s to %s", current, target)
	}

	var curMajor, curMinor, tgtMajor, tgtMinor int
	if _, err := fmt.Sscanf(semver.MajorMinor(current), "v%d.%d", &curMajor, &curMinor); err != nil {
		return SeverityWarn, fmt.Sprintf("cannot parse version %q", current)
	}
	if _, err := fmt.Sscanf(semver.MajorMinor(target), "v%d.%d", &tgtMajor, &tgtMinor); err != nil {
		return SeverityWarn, fmt.Sprintf("cannot parse version %q", target)
	}
	if tgtMajor-curMajor > 1 {
		return SeverityBlock, fmt.Sprintf("skips a major version (%s to %s)", current, target)
	}
	if tgtMajor == curMajor && tgtMinor-curMinor > 1 {
		return SeverityBlock, fmt.Sprintf("skips a minor version (%s to %s)", current, target)
	}
	return SeverityWarn, ""
}
