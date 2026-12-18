package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/hrdept"
)

// HR departments (migration 044). These need a scratch database
// (WAREHOUSE_TEST_DB or WAREHOUSE_TEST_DATABASE_URL) and skip without one.

// addTestDepartment puts one department in the copy and removes it after.
func addTestDepartment(t *testing.T, s *Store, ctx context.Context, code, name string) {
	t.Helper()
	if err := s.UpsertDepartment(ctx, hrdept.Department{Code: code, Name: name, Active: true}); err != nil {
		t.Fatalf("add department %s: %v", code, err)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM wh_departments WHERE code = $1`, strings.ToUpper(code))
	})
}

func readDepartment(t *testing.T, s *Store, ctx context.Context, code string) (name string, active bool) {
	t.Helper()
	if err := s.pool.QueryRow(ctx, `SELECT name, active FROM wh_departments WHERE code = $1`, code).Scan(&name, &active); err != nil {
		t.Fatalf("read %s: %v", code, err)
	}
	return name, active
}

func TestDepartmentProjectionUpsert(t *testing.T) {
	s, ctx := testPool(t)
	code := "T" + strings.ToUpper(uuid.NewString()[:8])
	t.Cleanup(func() { _, _ = s.pool.Exec(context.Background(), `DELETE FROM wh_departments WHERE code = $1`, code) })
	t1 := time.Now().UTC().Truncate(time.Second)
	t0 := t1.Add(-time.Hour)

	d, _ := hrdept.FromEvent(hrdept.EventCreated, map[string]any{"code": strings.ToLower(code), "name": "Stores", "updated_at": t1.Format(time.RFC3339)})
	if err := s.UpsertDepartment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if n, a := readDepartment(t, s, ctx, code); n != "Stores" || !a {
		t.Fatalf("created: %s %v", n, a)
	}
	// An older event (a late redelivery) does not undo the newer row.
	old, _ := hrdept.FromEvent(hrdept.EventUpdated, map[string]any{"code": code, "name": "Old name", "updated_at": t0.Format(time.RFC3339)})
	if err := s.UpsertDepartment(ctx, old); err != nil {
		t.Fatal(err)
	}
	if n, _ := readDepartment(t, s, ctx, code); n != "Stores" {
		t.Fatalf("an older event overwrote the row: %s", n)
	}
	// Replaying the same event is harmless.
	if err := s.UpsertDepartment(ctx, d); err != nil {
		t.Fatal(err)
	}
	off, _ := hrdept.FromEvent(hrdept.EventDeactivated, map[string]any{"code": code, "name": "Stores", "updated_at": t1.Add(time.Minute).Format(time.RFC3339)})
	if err := s.UpsertDepartment(ctx, off); err != nil {
		t.Fatal(err)
	}
	if _, a := readDepartment(t, s, ctx, code); a {
		t.Fatal("deactivated event left the department active")
	}
	// Inactive: after the switch to HR codes, naming it to add stock is
	// refused.
	setHRCodesEnforced(t, s, ctx, true)
	if _, err := s.ResolveDepartment(ctx, code); !IsUnknownDepartment(err) {
		t.Fatalf("inactive department accepted: %v", err)
	}
}

func TestSyncDepartmentsMarksMissingInactive(t *testing.T) {
	s, ctx := testPool(t)
	keep := "K" + strings.ToUpper(uuid.NewString()[:8])
	gone := "G" + strings.ToUpper(uuid.NewString()[:8])
	addTestDepartment(t, s, ctx, gone, "Gone "+gone)

	// Keep every department other tests may have in the copy, so only ours goes.
	existing, err := s.ListDepartmentCopy(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var list []hrdept.Department
	for _, d := range existing {
		if d.Code != gone {
			list = append(list, hrdept.Department{Code: d.Code, Name: d.Name, Active: d.Active})
		}
	}
	list = append(list, hrdept.Department{Code: keep, Name: "Keep " + keep, Active: true})
	t.Cleanup(func() { _, _ = s.pool.Exec(context.Background(), `DELETE FROM wh_departments WHERE code = $1`, keep) })

	res, err := s.SyncDepartments(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deactivated != 1 {
		t.Fatalf("deactivated %d, want 1", res.Deactivated)
	}
	if _, a := readDepartment(t, s, ctx, gone); a {
		t.Fatal("a department HR no longer lists must be inactive")
	}
	if _, a := readDepartment(t, s, ctx, keep); !a {
		t.Fatal("listed department must be active")
	}
	if _, err := s.SyncDepartments(ctx, nil); err == nil {
		t.Fatal("an empty list from HR must change nothing and say so")
	}
	if _, a := readDepartment(t, s, ctx, keep); !a {
		t.Fatal("an empty list deactivated departments")
	}
}

func TestResolveDepartmentAgainstCopy(t *testing.T) {
	s, ctx := testPool(t)
	setHRCodesEnforced(t, s, ctx, true)
	code := "R" + strings.ToUpper(uuid.NewString()[:8])
	addTestDepartment(t, s, ctx, code, "Dept "+code)
	for _, in := range []string{code, strings.ToLower(code), "dept " + strings.ToLower(code)} {
		got, err := s.ResolveDepartment(ctx, in)
		if err != nil || got != code {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := s.ResolveDepartment(ctx, "no such dept "+code); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("unknown must be a 400: %v", err)
	}
	// A receipt line naming the department by name stores the code.
	f := newFixture(t, s, ctx)
	r, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines:       []ReceiptLineInput{{ItemID: f.item.ID, Qty: 1, UOM: "kg", BinCode: f.bulkBin.Code, Department: deptPtr("Dept " + code)}},
	})
	if err != nil || r.Lines[0].Department != code {
		t.Fatalf("receipt line: %+v %v", r.Lines, err)
	}
	if _, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines:       []ReceiptLineInput{{ItemID: f.item.ID, Qty: 1, UOM: "kg", BinCode: f.bulkBin.Code, Department: deptPtr("nope-" + code)}},
	}); !IsUnknownDepartment(err) {
		t.Fatalf("unknown department on a line: %v", err)
	}
}

func TestDepartmentRemapApply(t *testing.T) {
	s, ctx := testPool(t)
	setHRCodesEnforced(t, s, ctx, false)
	f := newFixture(t, s, ctx)
	code := "M" + strings.ToUpper(uuid.NewString()[:8])
	name := "Motor Pool " + f.suffix
	addTestDepartment(t, s, ctx, code, name)
	unmatched := "Nobody " + f.suffix

	// Legacy text, as 043's backfill left it: three spellings of one
	// department at one position, which must collapse into one summed row.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	ins := `INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, reserved, status, department)
	        VALUES ($1, $2, '', '', $3, $4, 'available', $5)`
	exec(ins, f.item.ID, f.bulkBin.ID, 4, 1, name)                  // by name
	exec(ins, f.item.ID, f.bulkBin.ID, 3, 0, strings.ToLower(code)) // code, wrong case
	exec(ins, f.item.ID, f.bulkBin.ID, 2, 1, code)                  // already the code
	exec(ins, f.item.ID, f.pickBin.ID, 6, 0, unmatched)             // nothing to map to
	exec(`UPDATE wh_items SET department = $2 WHERE id = $1`, f.item.ID, name)
	exec(`INSERT INTO wh_stock_thresholds (item, dept, min_qty) VALUES ($1, $2, 1)`, f.item.SKU, strings.ToLower(code))

	plan, err := s.PlanDepartmentRemap(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]RemapValue{}
	for _, v := range plan.Values {
		found[v.Value] = v
	}
	if v := found[name]; v.MapsTo != code || v.Match != RemapMatchName || !v.Change {
		t.Fatalf("dry run, name: %+v", v)
	}
	if v := found[unmatched]; v.Match != RemapMatchUnmatched || v.Change {
		t.Fatalf("dry run, unmatched: %+v", v)
	}
	if bal := deptRows(t, s, ctx, f.item.ID); len(bal) != 4 {
		t.Fatalf("the dry run changed something: %v", bal)
	}

	applied, err := s.ApplyDepartmentRemap(ctx, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !applied.Applied {
		t.Fatal("not applied")
	}
	// The unmatched value is left, so the switch stays off.
	if applied.HRCodesEnforced || applied.Left == "" {
		t.Fatalf("switch turned on with %q unmatched: %+v", unmatched, applied)
	}
	bal := deptRows(t, s, ctx, f.item.ID)
	if len(bal) != 2 || bal[code] != [2]float64{9, 2} || bal[unmatched] != [2]float64{6, 0} {
		t.Fatalf("after remap: %v (want %s 9/2 summed, %q left alone)", bal, code, unmatched)
	}
	var itemDept, thrDept string
	_ = s.pool.QueryRow(ctx, `SELECT department FROM wh_items WHERE id = $1`, f.item.ID).Scan(&itemDept)
	_ = s.pool.QueryRow(ctx, `SELECT dept FROM wh_stock_thresholds WHERE item = $1`, f.item.SKU).Scan(&thrDept)
	if itemDept != code || thrDept != code {
		t.Fatalf("item %q threshold %q, want %s", itemDept, thrDept, code)
	}

	// Idempotent: a second run finds nothing of ours to change.
	again, err := s.ApplyDepartmentRemap(ctx, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range again.Values {
		if (v.Value == name || v.Value == strings.ToLower(code)) && v.Change {
			t.Fatalf("second run would change %+v", v)
		}
	}
	if bal2 := deptRows(t, s, ctx, f.item.ID); len(bal2) != 2 || bal2[code] != [2]float64{9, 2} {
		t.Fatalf("second run changed balances: %v", bal2)
	}
}

func TestDepartmentRemapHoldsBackAConflict(t *testing.T) {
	s, ctx := testPool(t)
	setHRCodesEnforced(t, s, ctx, false)
	f := newFixture(t, s, ctx)
	code := "H" + strings.ToUpper(uuid.NewString()[:8])
	name := "Held " + f.suffix
	addTestDepartment(t, s, ctx, code, name)
	ins := `INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status, department)
	        VALUES ($1, $2, '', '', $3, $4, $5)`
	for _, a := range [][]any{
		{f.item.ID, f.bulkBin.ID, 2, "hold", name},
		{f.item.ID, f.bulkBin.ID, 5, "available", code},
	} {
		if _, err := s.pool.Exec(ctx, ins, a...); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := s.ApplyDepartmentRemap(ctx, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	held := false
	for _, v := range plan.HeldBack {
		held = held || v == name
	}
	if !held {
		t.Fatalf("%q should be held back: %+v", name, plan.HeldBack)
	}
	if bal := deptRows(t, s, ctx, f.item.ID); len(bal) != 2 || bal[name][0] != 2 || bal[code][0] != 5 {
		t.Fatalf("a held-back value must be left alone: %v", bal)
	}
}

// deptRows is an item's balances by department: [qty, reserved].
func deptRows(t *testing.T, s *Store, ctx context.Context, itemID uuid.UUID) map[string][2]float64 {
	t.Helper()
	rows, err := s.pool.Query(ctx, `
		SELECT department, SUM(qty)::float8, SUM(reserved)::float8 FROM wh_stock_balances
		WHERE item_id = $1 GROUP BY department`, itemID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][2]float64{}
	for rows.Next() {
		var d string
		var q, r float64
		if err := rows.Scan(&d, &q, &r); err != nil {
			t.Fatal(err)
		}
		out[d] = [2]float64{q, r}
	}
	return out
}
