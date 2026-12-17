package migrate

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/migrations"
)

const mig043 = "043_stock_per_department.sql"

// Every DO block in 043 must reach Postgres whole. The splitter cuts on ";"
// plus a blank line outside dollar quotes; a block cut in half would fail on
// the live database at boot, so this is checked without one.
func TestMigration043SplitsIntoWholeStatements(t *testing.T) {
	body, err := migrations.FS.ReadFile(mig043)
	if err != nil {
		t.Fatal(err)
	}
	chunks := splitStatements(strings.ReplaceAll(string(body), "\r\n", "\n"))
	blocks := 0
	for _, c := range chunks {
		c = strings.TrimSpace(c)
		if !strings.Contains(c, "DO $$") {
			continue
		}
		blocks++
		if strings.Count(c, "$$") != 2 || !strings.HasSuffix(c, "$$;") {
			t.Fatalf("DO block split badly:\n%s", c)
		}
	}
	if blocks != 6 {
		t.Fatalf("found %d DO blocks, want 6", blocks)
	}
}

func testDSN() string {
	if v := os.Getenv("WAREHOUSE_TEST_DB"); v != "" {
		return v
	}
	return os.Getenv("WAREHOUSE_TEST_DATABASE_URL")
}

// uniqueKeys lists the column sets of every UNIQUE constraint on table.
func uniqueKeys(t *testing.T, ctx context.Context, tx pgx.Tx, table string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `
		SELECT (SELECT string_agg(a.attname::text, ',' ORDER BY a.attname::text)
		        FROM unnest(c.conkey) k
		        JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k)
		FROM pg_constraint c
		WHERE c.conrelid = $1::regclass AND c.contype = 'u'`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cols string
		if err := rows.Scan(&cols); err != nil {
			t.Fatal(err)
		}
		out = append(out, cols)
	}
	sort.Strings(out)
	return out
}

// TestMigration043BackfillAndReRun rebuilds the pre-043 shape of
// wh_stock_balances inside a transaction that is rolled back, runs 043 over it
// twice, and checks the backfill, the new key and that the second run changes
// nothing. Needs WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL).
func TestMigration043BackfillAndReRun(t *testing.T) {
	dsn := testDSN()
	if dsn == "" {
		t.Skip("set WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL) to run database tests")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Up(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	body, err := migrations.FS.ReadFile(mig043)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // the whole test is rolled back

	// Pre-043 shape: no department column, the old four-column key.
	for _, stmt := range []string{
		`ALTER TABLE wh_stock_balances DROP COLUMN department`,
		`ALTER TABLE wh_stock_balances ADD CONSTRAINT wh_stock_balances_item_id_bin_id_lot_key_serial_key_key
			UNIQUE (item_id, bin_id, lot_key, serial_key)`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	var binID, deptItem, plainItem string
	err = tx.QueryRow(ctx, `
		WITH f AS (
			INSERT INTO wh_facilities (code, name, site_type) VALUES ('MIG043-F-' || gen_random_uuid(), 'm', 'mill') RETURNING id
		), z AS (
			INSERT INTO wh_zones (facility_id, code, zone_type) SELECT id, 'MIG043-Z-' || gen_random_uuid(), 'bulk' FROM f RETURNING id
		)
		INSERT INTO wh_bins (zone_id, code) SELECT id, 'MIG043-B-' || gen_random_uuid() FROM z RETURNING id::text`,
	).Scan(&binID)
	if err != nil {
		t.Fatalf("bin: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO wh_items (sku, name, material_class, tracking_mode, department)
		VALUES ('MIG043-D-' || gen_random_uuid(), 'dept item', 'spare_part', 'sku', '  Fleet  ') RETURNING id::text`,
	).Scan(&deptItem); err != nil {
		t.Fatalf("item: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO wh_items (sku, name, material_class, tracking_mode)
		VALUES ('MIG043-P-' || gen_random_uuid(), 'plain item', 'consumable', 'bulk') RETURNING id::text`,
	).Scan(&plainItem); err != nil {
		t.Fatalf("item: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, qty) VALUES ($1, $3, 10), ($2, $3, 5)`,
		deptItem, plainItem, binID); err != nil {
		t.Fatalf("balances: %v", err)
	}

	check := func(run int) {
		t.Helper()
		var d1, d2 string
		var q1, q2 float64
		if err := tx.QueryRow(ctx, `SELECT department, qty FROM wh_stock_balances WHERE item_id = $1`, deptItem).Scan(&d1, &q1); err != nil {
			t.Fatalf("run %d: read dept item: %v", run, err)
		}
		if err := tx.QueryRow(ctx, `SELECT department, qty FROM wh_stock_balances WHERE item_id = $1`, plainItem).Scan(&d2, &q2); err != nil {
			t.Fatalf("run %d: read plain item: %v", run, err)
		}
		if d1 != "Fleet" || q1 != 10 {
			t.Fatalf("run %d: dept item = %q/%v, want trimmed Fleet/10", run, d1, q1)
		}
		if d2 != "" || q2 != 5 {
			t.Fatalf("run %d: plain item = %q/%v, want General/5", run, d2, q2)
		}
		keys := uniqueKeys(t, ctx, tx, "wh_stock_balances")
		if len(keys) != 1 || keys[0] != "bin_id,department,item_id,lot_key,serial_key" {
			t.Fatalf("run %d: unique keys = %v, want only the five-column key", run, keys)
		}
		var def string
		if err := tx.QueryRow(ctx, `
			SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conrelid = 'wh_movements'::regclass AND contype = 'c'
			  AND pg_get_constraintdef(oid) ILIKE '%movement_type%'`).Scan(&def); err != nil {
			t.Fatalf("run %d: movement_type check (exactly one expected): %v", run, err)
		}
		if !strings.Contains(def, "department_transfer") {
			t.Fatalf("run %d: movement_type check lacks department_transfer: %s", run, def)
		}
		for _, table := range []string{"wh_count_lines", "wh_hu_contents"} {
			for _, k := range uniqueKeys(t, ctx, tx, table) {
				if !strings.Contains(k, "department") {
					t.Fatalf("run %d: %s still has a unique key without department: %s", run, table, k)
				}
			}
		}
	}

	if err := execSQL(ctx, tx, string(body)); err != nil {
		t.Fatalf("first run: %v", err)
	}
	check(1)

	// Somebody moves part of the stock to General after the migration; a
	// second run must not pull it back into the item's department.
	if _, err := tx.Exec(ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, qty, department) VALUES ($1, $2, 3, '')`, deptItem, binID); err != nil {
		t.Fatalf("second department row at the same position: %v", err)
	}
	if err := execSQL(ctx, tx, string(body)); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var generalQty float64
	if err := tx.QueryRow(ctx, `
		SELECT qty FROM wh_stock_balances WHERE item_id = $1 AND department = ''`, deptItem).Scan(&generalQty); err != nil || generalQty != 3 {
		t.Fatalf("re-run touched post-migration General stock: qty=%v err=%v", generalQty, err)
	}
	var fleetQty float64
	if err := tx.QueryRow(ctx, `
		SELECT qty FROM wh_stock_balances WHERE item_id = $1 AND department = 'Fleet'`, deptItem).Scan(&fleetQty); err != nil || fleetQty != 10 {
		t.Fatalf("re-run changed Fleet stock: qty=%v err=%v", fleetQty, err)
	}
}
