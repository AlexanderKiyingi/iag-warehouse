package lowstock

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/migrations"
)

// Needs a Postgres (LOWSTOCK_TEST_DATABASE_URL); skipped otherwise.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("LOWSTOCK_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LOWSTOCK_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sql, err := migrations.FS.ReadFile("041_low_stock_scan_setting.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE wh_low_stock_scan SET every_hours = NULL, last_run_at = NULL, last_items = NULL`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestRunIfDue(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var scans atomic.Int32
	scan := func(context.Context) (int, error) { scans.Add(1); return 3, nil }

	// Default off and nothing in Settings: no scan.
	if runIfDue(ctx, pool, 0, now, scan) {
		t.Fatal("scanned with the scan off")
	}
	// Settings switches it on: first round scans and records the run.
	if _, err := pool.Exec(ctx, `UPDATE wh_low_stock_scan SET every_hours = 24`); err != nil {
		t.Fatal(err)
	}
	if !runIfDue(ctx, pool, 0, now, scan) {
		t.Fatal("did not scan when due")
	}
	var last time.Time
	var items int
	if err := pool.QueryRow(ctx, `SELECT last_run_at, last_items FROM wh_low_stock_scan`).Scan(&last, &items); err != nil {
		t.Fatal(err)
	}
	if !last.Equal(now) || items != 3 {
		t.Fatalf("recorded run = %s, %d items", last, items)
	}
	// An hour later (a restart, another replica): not due.
	if runIfDue(ctx, pool, 0, now.Add(time.Hour), scan) {
		t.Fatal("scanned again an hour later")
	}
	// A day later: due.
	if !runIfDue(ctx, pool, 0, now.Add(24*time.Hour), scan) {
		t.Fatal("did not scan a day later")
	}
	if n := scans.Load(); n != 2 {
		t.Fatalf("scans = %d, want 2", n)
	}
}

// Two replicas in the same round: only one scans.
func TestRunIfDueOneReplicaAtATime(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var scans atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	slow := func(context.Context) (int, error) {
		scans.Add(1)
		close(started)
		<-release
		return 0, nil
	}
	done := make(chan struct{})
	go func() { runIfDue(ctx, pool, 24*time.Hour, now, slow); close(done) }()
	<-started
	if runIfDue(ctx, pool, 24*time.Hour, now, func(context.Context) (int, error) { scans.Add(1); return 0, nil }) {
		t.Fatal("second replica scanned while the first held the lock")
	}
	close(release)
	<-done
	if n := scans.Load(); n != 1 {
		t.Fatalf("scans = %d, want 1", n)
	}
}
