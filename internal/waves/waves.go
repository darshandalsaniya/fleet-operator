// Package waves turns a FleetUpgrade's wave list into concrete unit counts.
package waves

import (
	"fmt"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

// Plan returns the cumulative number of units upgraded after each wave.
// Percents are cumulative (10, 50, 100 means 10% done after wave 1, 50% after
// wave 2) and must strictly increase and end at 100. Counts round up, so a
// small fleet still moves at least one unit in the first wave. A wave that
// adds no new units is legal; it still gets its bake time.
func Plan(total int, waves []upgradesv1alpha1.Wave) ([]int, error) {
	counts := make([]int, 0, len(waves))
	var prev int32
	for _, w := range waves {
		if w.Percent <= prev {
			return nil, fmt.Errorf("wave %q: percent %d must be greater than the previous wave's %d", w.Name, w.Percent, prev)
		}
		prev = w.Percent
		counts = append(counts, (total*int(w.Percent)+99)/100)
	}
	if prev != 100 {
		return nil, fmt.Errorf("the last wave must be 100 percent, got %d", prev)
	}
	return counts, nil
}
