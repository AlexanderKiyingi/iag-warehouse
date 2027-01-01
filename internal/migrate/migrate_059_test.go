package migrate

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/migrations"
)

// TestMigration059RemovesOnlyTestStores runs the cleanup over two test stores
// beside a real one, then again with something real in the way.
func TestMigration059RemovesOnlyTestStores(t *testing.T) {
	dsn := testDSN()
	if dsn == "" {
		t.Skip("WAREHOUSE_TEST_DB not set")
	}
	body, err := migrations.FS.ReadFile("059_remove_test_stores.sql")
	if err != nil {
		t.Fatal(err)
	}
	const inTestBin = `FROM wh_items i, wh_bins b WHERE i.sku = 'MIG059-REAL' AND b.code = 'QACHR4A-B'`
	cases := []struct {
		name, extra string
		gone        bool
	}{
		{"test records alone", "", true},
		{"store in use again", `UPDATE wh_facilities SET status = 'active' WHERE code = 'QACHR4A'`, false},
		{"more stock than the test receipt", `UPDATE wh_stock_balances SET qty = 9 WHERE bin_id = (SELECT id FROM wh_bins WHERE code = 'QACHR4A-B')`, false},
		{"another movement in a test store", `INSERT INTO wh_movements (movement_type, item_id, to_bin_id, qty) SELECT 'adjustment', i.id, b.id, 1 ` + inTestBin, false},
		{"draft issue was posted", `UPDATE wh_issues SET status = 'posted' WHERE issue_no = 'IS-2026-000008'`, false},
		{"stock level set for a test bin", `INSERT INTO wh_replen_levels (item_id, bin_id, min_qty, max_qty) SELECT i.id, b.id, 1, 2 ` + inTestBin, false},
		{"another rule points at a test bin", `INSERT INTO wh_putaway_rules (name, target_bin_id) SELECT 'Real rule', id FROM wh_bins WHERE code = 'QACHR4A-B'`, false},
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
				INSERT INTO wh_facilities (code, name, site_type, status) VALUES
					('QACHR4A', 'x', 'fg_warehouse', 'inactive'), ('QAPX7X3L-WH', 'x', 'fg_warehouse', 'inactive'), ('MIG059', 'real', 'fg_warehouse', 'inactive');
				INSERT INTO wh_zones (facility_id, code, name, zone_type) SELECT id, 'Z', 'x', 'bulk' FROM wh_facilities WHERE code IN ('QACHR4A', 'QAPX7X3L-WH', 'MIG059');
				INSERT INTO wh_bins (zone_id, code) SELECT z.id, f.code || '-B' FROM wh_zones z JOIN wh_facilities f ON f.id = z.facility_id WHERE f.code IN ('QACHR4A', 'QAPX7X3L-WH', 'MIG059');
				INSERT INTO wh_items (sku, name, material_class, tracking_mode) VALUES ('MIG059-REAL', 'real', 'raw_material', 'bulk');
				INSERT INTO wh_putaway_rules (name, target_bin_id) SELECT 'QADSCIC Rule', id FROM wh_bins WHERE code = 'QACHR4A-B';
				INSERT INTO wh_receipts (receipt_no, notes, status) VALUES ('GR-2026-000024', 'QAPX7X3L', 'posted'), ('MIG059-1', 'real', 'posted');
				INSERT INTO wh_receipt_lines (receipt_id, item_id, bin_id, qty, uom, entered_qty, entered_uom)
					SELECT r.id, i.id, b.id, 1, 'ea', 1, 'ea' FROM wh_receipts r, wh_items i, wh_bins b WHERE i.sku = 'MIG059-REAL'
					AND (r.receipt_no, b.code) IN (('GR-2026-000024', 'QACHR4A-B'), ('MIG059-1', 'MIG059-B'));
				INSERT INTO wh_movements (movement_type, item_id, to_bin_id, qty, ref_type, ref_id)
					SELECT 'receipt', item_id, bin_id, 1, 'receipt', receipt_id FROM wh_receipt_lines
					WHERE item_id = (SELECT id FROM wh_items WHERE sku = 'MIG059-REAL');
				INSERT INTO wh_stock_balances (item_id, bin_id, qty)
					SELECT i.id, b.id, 1 FROM wh_items i, wh_bins b WHERE i.sku = 'MIG059-REAL' AND b.code IN ('QACHR4A-B', 'MIG059-B');
				INSERT INTO wh_issues (issue_no, cost_center, notes) VALUES ('IS-2026-000008', 'QA', 'QAPX7X3L');
				INSERT INTO wh_issue_lines (issue_id, item_id, bin_id, qty, uom, entered_qty, entered_uom)
					SELECT s.id, i.id, b.id, 1, 'ea', 1, 'ea' FROM wh_issues s, wh_items i, wh_bins b
					WHERE s.issue_no = 'IS-2026-000008' AND i.sku = 'MIG059-REAL' AND b.code = 'QACHR4A-B';
				INSERT INTO wh_transfers (from_facility_id, to_facility_id, notes)
					SELECT a.id, b.id, 'QAPX7X3L' FROM wh_facilities a, wh_facilities b WHERE a.code = 'QACHR4A' AND b.code = 'QAPX7X3L-WH';`)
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
			left := count(`SELECT (SELECT count(*) FROM wh_facilities WHERE code LIKE 'QA%')
				+ (SELECT count(*) FROM wh_receipts WHERE receipt_no = 'GR-2026-000024')
				+ (SELECT count(*) FROM wh_issues WHERE issue_no = 'IS-2026-000008')
				+ (SELECT count(*) FROM wh_transfers WHERE notes = 'QAPX7X3L')
				+ (SELECT count(*) FROM wh_putaway_rules WHERE name = 'QADSCIC Rule')`)
			kept := count(`SELECT count(*) FROM wh_removed_records`)
			if tc.gone && (left != 0 || kept != 14) {
				t.Errorf("test rows left %d (want 0), copies kept %d (want 14)", left, kept)
			}
			if !tc.gone && (left != 6 || kept != 0) {
				t.Errorf("test rows left %d (want 6), copies kept %d (want 0)", left, kept)
			}
			if n := count(`SELECT (SELECT count(*) FROM wh_items WHERE sku = 'MIG059-REAL')
				+ (SELECT count(*) FROM wh_stock_balances s JOIN wh_bins b ON b.id = s.bin_id WHERE b.code = 'MIG059-B')
				+ (SELECT count(*) FROM wh_receipt_lines l JOIN wh_receipts r ON r.id = l.receipt_id WHERE r.receipt_no = 'MIG059-1')
				+ (SELECT count(*) FROM wh_movements m JOIN wh_bins b ON b.id = m.to_bin_id WHERE b.code = 'MIG059-B')`); n != 4 {
				t.Errorf("real records: %d, want 4", n)
			}
		})
	}
}
