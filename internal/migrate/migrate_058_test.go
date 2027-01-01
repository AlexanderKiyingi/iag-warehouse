package migrate

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/migrations"
)

// TestMigration058RemovesOnlyTestItems runs the cleanup over a test item with
// stock and a receipt beside a real one, then again with something in the way.
func TestMigration058RemovesOnlyTestItems(t *testing.T) {
	dsn := testDSN()
	if dsn == "" {
		t.Skip("WAREHOUSE_TEST_DB not set")
	}
	body, err := migrations.FS.ReadFile("058_remove_test_items.sql")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		extra string
		gone  bool
	}{
		{"test records alone", "", true},
		{"item in use again", `UPDATE wh_items SET status = 'active' WHERE sku = 'QAED28S-GRN'`, false},
		{"receipt shared with a real item", `INSERT INTO wh_receipt_lines (receipt_id, item_id, bin_id, qty, uom, entered_qty, entered_uom)
			SELECT r.id, i.id, b.id, 1, 'kg', 1, 'kg' FROM wh_receipts r, wh_items i, wh_bins b
			WHERE r.notes = 'mig058' AND i.sku = 'MIG058-REAL' AND b.code = 'MIG058-B'`, false},
		{"named in a table the tests never used", `INSERT INTO wh_item_uoms (item_id, uom, factor)
			SELECT id, 'bag', 60 FROM wh_items WHERE sku = 'QAED28S-GRN'`, false},
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			must := func(sql string) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Fatalf("%v\n%s", err, sql)
				}
			}
			must(`
				WITH f AS (INSERT INTO wh_facilities (code, name, site_type) VALUES ('MIG058', 'x', 'fg_warehouse') RETURNING id),
				     z AS (INSERT INTO wh_zones (facility_id, code, name, zone_type) SELECT id, 'Z', 'x', 'bulk' FROM f RETURNING id)
				INSERT INTO wh_bins (zone_id, code) SELECT id, 'MIG058-B' FROM z;
				INSERT INTO wh_items (sku, name, material_class, tracking_mode, status) VALUES
					('QAED28S-GRN', 'test', 'raw_material', 'sku', 'obsolete'),
					('MIG058-REAL', 'real', 'raw_material', 'sku', 'obsolete');
				INSERT INTO wh_receipts (receipt_no, notes) VALUES ('MIG058-1', 'mig058'), ('MIG058-2', 'mig058 real');
				INSERT INTO wh_receipt_lines (receipt_id, item_id, bin_id, qty, uom, entered_qty, entered_uom)
					SELECT r.id, i.id, b.id, 5, 'kg', 5, 'kg' FROM wh_receipts r, wh_items i, wh_bins b WHERE b.code = 'MIG058-B'
					AND (r.receipt_no, i.sku) IN (('MIG058-1', 'QAED28S-GRN'), ('MIG058-2', 'MIG058-REAL'));
				INSERT INTO wh_stock_balances (item_id, bin_id, qty)
					SELECT i.id, b.id, 5 FROM wh_items i, wh_bins b WHERE b.code = 'MIG058-B' AND i.sku IN ('QAED28S-GRN', 'MIG058-REAL');
				INSERT INTO wh_movements (movement_type, item_id, qty)
					SELECT 'receipt', id, 5 FROM wh_items WHERE sku IN ('QAED28S-GRN', 'MIG058-REAL');`)
			if tc.extra != "" {
				must(tc.extra)
			}
			if err := execSQL(ctx, tx, string(body)); err != nil {
				t.Fatalf("the cleanup must never stop the service starting: %v", err)
			}
			count := func(sql string) (n int) {
				t.Helper()
				if err := tx.QueryRow(ctx, sql).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			testLeft := count(`SELECT count(*) FROM wh_items WHERE sku = 'QAED28S-GRN'`) +
				count(`SELECT count(*) FROM wh_receipts WHERE receipt_no = 'MIG058-1'`) +
				count(`SELECT count(*) FROM wh_movements m JOIN wh_items i ON i.id = m.item_id WHERE i.sku = 'QAED28S-GRN'`)
			kept := count(`SELECT count(*) FROM wh_removed_records WHERE record::text LIKE '%QAED28S-GRN%'`)
			if tc.gone && (testLeft != 0 || kept != 1) {
				t.Errorf("test rows left %d (want 0), copies kept %d (want 1)", testLeft, kept)
			}
			if !tc.gone && (testLeft != 3 || kept != 0) {
				t.Errorf("test rows left %d (want 3), copies kept %d (want 0)", testLeft, kept)
			}
			real := count(`SELECT count(*) FROM wh_receipt_lines l JOIN wh_items i ON i.id = l.item_id
				JOIN wh_receipts r ON r.id = l.receipt_id WHERE i.sku = 'MIG058-REAL' AND r.receipt_no = 'MIG058-2'`) +
				count(`SELECT count(*) FROM wh_stock_balances b JOIN wh_items i ON i.id = b.item_id WHERE i.sku = 'MIG058-REAL'`) +
				count(`SELECT count(*) FROM wh_movements m JOIN wh_items i ON i.id = m.item_id WHERE i.sku = 'MIG058-REAL'`)
			if real != 3 {
				t.Errorf("real item's records: %d, want 3", real)
			}
		})
	}
}
