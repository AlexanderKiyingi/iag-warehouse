package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/models"
)

func itemDeleteStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := testDSN()
	if dsn == "" {
		t.Skip("set WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL) to run database tests")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(pool), ctx
}

func newTestItem(t *testing.T, s *Store, ctx context.Context) models.Item {
	t.Helper()
	sku := "SP-DEL-" + uuid.NewString()[:8]
	it, err := s.CreateItem(ctx, sku, "Part "+sku, "spare_part", "bulk", "pcs", 0, nil, nil)
	if err != nil {
		t.Fatalf("item: %v", err)
	}
	return it
}

// A part typed by mistake goes, and its machine compatibility goes with it.
func TestDeleteItemRemovesAnUnusedItemAndItsConfig(t *testing.T) {
	s, ctx := itemDeleteStore(t)
	it := newTestItem(t, s, ctx)
	if _, err := s.pool.Exec(ctx, `INSERT INTO wh_spare_compat (item_id, asset_type) VALUES ($1, 'roaster')`, it.ID); err != nil {
		t.Fatalf("compat: %v", err)
	}
	if err := s.DeleteItem(ctx, it.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetItem(ctx, it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("item still readable: %v", err)
	}
	var left int
	_ = s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM wh_spare_compat WHERE item_id = $1`, it.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("%d compatibility rows left behind", left)
	}
	if err := s.DeleteItem(ctx, it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: want not found, got %v", err)
	}
}

func TestDeleteItemRefusesOnceItHasStockHistory(t *testing.T) {
	s, ctx := itemDeleteStore(t)
	it := newTestItem(t, s, ctx)
	if _, err := s.pool.Exec(ctx, `INSERT INTO wh_movements (movement_type, item_id, qty) VALUES ('adjustment', $1, 1)`, it.ID); err != nil {
		t.Fatalf("movement: %v", err)
	}
	err := s.DeleteItem(ctx, it.ID)
	var inUse *ItemInUseError
	if !errors.Is(err, ErrConflict) || !errors.As(err, &inUse) {
		t.Fatalf("want an in-use conflict, got %v", err)
	}
	for _, want := range []string{it.SKU, "stock movements", "obsolete"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not mention %q", err.Error(), want)
		}
	}
	if strings.Contains(err.Error(), "conflict") {
		t.Fatalf("refusal carries the sentinel's text: %q", err.Error())
	}
	if _, err := s.GetItem(ctx, it.ID); err != nil {
		t.Fatalf("item gone after a refused delete: %v", err)
	}
}

// Free-text tables name an item by SKU or by name and declare nothing.
func TestDeleteItemCountsFreeTextReferences(t *testing.T) {
	s, ctx := itemDeleteStore(t)
	it := newTestItem(t, s, ctx)
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{Item: it.Name, Dept: "Stores", MinQty: 1}); err != nil {
		t.Fatalf("threshold: %v", err)
	}
	err := s.DeleteItem(ctx, it.ID)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "stock thresholds") {
		t.Fatalf("want a conflict naming stock thresholds, got %v", err)
	}
}
