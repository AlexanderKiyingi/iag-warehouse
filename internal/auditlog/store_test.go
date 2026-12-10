package auditlog

import (
	"context"
	"os"
	"testing"
	"time"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
)

// Rows queued by LogAPIRequest reach wh_api_audit by Close at the latest,
// stamped with the request time rather than the flush time.
//
// Runs only with WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL) set; it
// migrates the database first:
//
//	WAREHOUSE_TEST_DB=... go test ./internal/auditlog
func TestLogAPIRequestIsBatchedAndFlushedOnClose(t *testing.T) {
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		url = os.Getenv("WAREHOUSE_TEST_DATABASE_URL")
	}
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB / WAREHOUSE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}

	marker := "/__audit_batch_probe/" + time.Now().Format("150405.000000")
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM wh_api_audit WHERE path = $1`, marker) })

	s := NewStore(pool)
	before := time.Now().Add(-time.Second)
	for i := 0; i < 250; i++ {
		if err := s.LogAPIRequest(ctx, "GET", marker, 200, "probe", i, "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}

	var n int
	var oldest time.Time
	if err := pool.QueryRow(ctx,
		`SELECT count(*), min(logged_at) FROM wh_api_audit WHERE path = $1`, marker,
	).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != 250 {
		t.Fatalf("rows after Close = %d, want 250", n)
	}
	if oldest.Before(before) {
		t.Fatalf("logged_at %v predates the requests (%v)", oldest, before)
	}
}

func TestNilStoreIsInert(t *testing.T) {
	var s *Store
	if err := s.LogAPIRequest(context.Background(), "GET", "/", 200, "", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := NewStore(nil).Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
