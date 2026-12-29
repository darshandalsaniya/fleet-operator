package waves

import (
	"slices"
	"strings"
	"testing"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

func waveList(percents ...int32) []upgradesv1alpha1.Wave {
	ws := make([]upgradesv1alpha1.Wave, 0, len(percents))
	for _, p := range percents {
		ws = append(ws, upgradesv1alpha1.Wave{Name: "w", Percent: p})
	}
	return ws
}

func TestPlan(t *testing.T) {
	tests := []struct {
		name     string
		total    int
		percents []int32
		want     []int
	}{
		{"ten units", 10, []int32{10, 50, 100}, []int{1, 5, 10}},
		{"two hundred units", 200, []int32{10, 50, 100}, []int{20, 100, 200}},
		{"rounds up", 7, []int32{10, 50, 100}, []int{1, 4, 7}},
		{"small fleet", 3, []int32{10, 50, 100}, []int{1, 2, 3}},
		{"one unit, empty later waves", 1, []int32{10, 50, 100}, []int{1, 1, 1}},
		{"single wave", 7, []int32{100}, []int{7}},
		{"no units", 0, []int32{10, 50, 100}, []int{0, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Plan(tt.total, waveList(tt.percents...))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanInvalid(t *testing.T) {
	tests := []struct {
		name     string
		percents []int32
		wantErr  string
	}{
		{"decreasing", []int32{50, 10, 100}, "must be greater"},
		{"equal", []int32{50, 50, 100}, "must be greater"},
		{"does not end at 100", []int32{10, 50}, "must be 100"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Plan(10, waveList(tt.percents...))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got error %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}
