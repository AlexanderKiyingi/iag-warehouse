package lowstock

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Two replicas firing together: only one scans. Needs a Postgres
// (LOWSTOCK_TEST_DATABASE_URL); skipped otherwise.
func TestRunLockedOneReplicaAtATime(t *testing.T) {
	url := os.Getenv("LOWSTOCK_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LOWSTOCK_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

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
	go func() { runLocked(ctx, pool, slow); close(done) }()
	<-started

	// The second replica finds the lock held and skips.
	runLocked(ctx, pool, func(context.Context) (int, error) { scans.Add(1); return 0, nil })
	if n := scans.Load(); n != 1 {
		t.Fatalf("scans while locked = %d, want 1", n)
	}
	close(release)
	<-done

	// Lock released with the first scan's transaction: the next round runs.
	runLocked(ctx, pool, func(context.Context) (int, error) { scans.Add(1); return 0, nil })
	if n := scans.Load(); n != 2 {
		t.Fatalf("scans after release = %d, want 2", n)
	}
}
