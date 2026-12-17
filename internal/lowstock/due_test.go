package lowstock

import (
	"testing"
	"time"
)

func TestIntervalSettingsBeatsDefault(t *testing.T) {
	h := func(n int) *int { return &n }
	if got := Interval(nil, 24*time.Hour); got != 24*time.Hour {
		t.Errorf("unset → default: got %s", got)
	}
	if got := Interval(h(6), 24*time.Hour); got != 6*time.Hour {
		t.Errorf("settings 6h: got %s", got)
	}
	if got := Interval(h(0), 24*time.Hour); got != 0 {
		t.Errorf("settings off must beat a default that is on: got %s", got)
	}
	if got := Interval(h(24), 0); got != 24*time.Hour {
		t.Errorf("settings on with default off: got %s", got)
	}
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	for _, tc := range []struct {
		name     string
		interval time.Duration
		last     *time.Time
		want     bool
	}{
		{"off", 0, nil, false},
		{"never run", 24 * time.Hour, nil, true},
		{"ran an hour ago", 24 * time.Hour, ago(time.Hour), false},
		{"exactly due", 24 * time.Hour, ago(24 * time.Hour), true},
		{"overdue", 24 * time.Hour, ago(30 * time.Hour), true},
	} {
		if got := Due(tc.interval, tc.last, now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
