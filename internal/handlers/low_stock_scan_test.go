package handlers

import (
	"testing"
	"time"
)

// The Inventory app shows 0 as "Off", so a part-hour default must not round
// down to it while scans run.
func TestWholeHoursUp(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want int
	}{
		{0, 0},
		{-time.Hour, 0},
		{30 * time.Minute, 1},
		{time.Hour, 1},
		{90 * time.Minute, 2},
		{24 * time.Hour, 24},
	} {
		if got := wholeHoursUp(tc.in); got != tc.want {
			t.Errorf("wholeHoursUp(%s) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
