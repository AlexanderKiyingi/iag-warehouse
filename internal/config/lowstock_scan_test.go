package config

import (
	"testing"
	"time"
)

func TestLowStockScanEvery(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	for _, tc := range []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"24h", 24 * time.Hour, false},
		{"1h", time.Hour, false},
		{"30m", 0, true}, // under an hour would spam the stores desk
		{"daily", 0, true},
	} {
		t.Setenv("LOW_STOCK_SCAN_EVERY", tc.in)
		c, err := Load()
		if tc.wantErr {
			if err == nil {
				t.Errorf("%q: want error", tc.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if c.LowStockScanEvery != tc.want {
			t.Errorf("%q: got %s, want %s", tc.in, c.LowStockScanEvery, tc.want)
		}
	}
}
