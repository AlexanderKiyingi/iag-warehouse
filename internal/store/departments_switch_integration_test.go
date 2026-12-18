package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/hrdept"
	"iag-warehouse/backend/internal/models"
)

// The switch to HR codes (wh_department_settings, review of PR #12). These
// need a scratch database (WAREHOUSE_TEST_DB or WAREHOUSE_TEST_DATABASE_URL)
// and skip without one. The switch is global, so each test that sets it puts
// it back.

func setHRCodesEnforced(t *testing.T, s *Store, ctx context.Context, on bool) {
	t.Helper()
	before, err := s.GetDepartmentMode(ctx)
	if err != nil {
		t.Fatalf("read switch: %v", err)
	}
	if _, err := s.SetDepartmentMode(ctx, on, true, "test", ""); err != nil {
		t.Fatalf("set switch: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.SetDepartmentMode(context.Background(), before.HRCodesEnforced, true, "test", "")
	})
}

func mustExec(t *testing.T, s *Store, ctx context.Context, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// legacyFixture is an item whose department is still typed text, as 043's
// backfill left it, with an HR department of that name in the copy (so a
// "copy non-empty" rule would have mapped it onto the code).
func legacyFixture(t *testing.T, s *Store, ctx context.Context) (fixture, string, string) {
	t.Helper()
	f := newFixture(t, s, ctx)
	code := "L" + strings.ToUpper(uuid.NewString()[:8])
	name := "Maintenance " + f.suffix
	addTestDepartment(t, s, ctx, code, name)
	mustExec(t, s, ctx, `UPDATE wh_items SET department = $2 WHERE id = $1`, f.item.ID, name)
	mustExec(t, s, ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status, department)
		VALUES ($1, $2, '', '', 10, 'available', $3)`, f.item.ID, f.bulkBin.ID, name)
	return f, code, name
}

// Before the switch the item's typed department finds the typed stock even
// though the HR copy is filled: issues draw it, receipts add to the same row,
// and low stock measures the same pool.
func TestBeforeSwitchLegacyTextStillWorks(t *testing.T) {
	s, ctx := testPool(t)
	setHRCodesEnforced(t, s, ctx, false)
	f, _, name := legacyFixture(t, s, ctx)

	cc := "CC-" + f.suffix
	iss, err := s.CreateIssue(ctx, CreateIssueInput{
		CostCenter: &cc,
		Lines:      []IssueLineInput{{ItemID: f.item.ID, Qty: 4, UOM: "kg"}},
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if iss.Lines[0].Department != name {
		t.Fatalf("line department %q, want the stored %q", iss.Lines[0].Department, name)
	}
	if _, err := s.PostIssue(ctx, iss.ID, nil); err != nil {
		t.Fatalf("post issue: %v", err)
	}

	r, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines:       []ReceiptLineInput{{ItemID: f.item.ID, Qty: 3, UOM: "kg", BinCode: f.bulkBin.Code, UnitCost: 1}},
	})
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if _, err := s.PostReceipt(ctx, r.ID, nil); err != nil {
		t.Fatalf("post receipt: %v", err)
	}
	if bal := deptRows(t, s, ctx, f.item.ID); len(bal) != 1 || bal[name][0] != 9 {
		t.Fatalf("balances %v, want one %q row of 9 (no second row)", bal, name)
	}

	minQ := 20.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatal(err)
	}
	low, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range low {
		if l.ItemID == f.item.ID {
			found = true
			if l.StockDepartment != name || l.Qty != 9 {
				t.Fatalf("low stock %+v, want pool %q at 9", l, name)
			}
		}
	}
	if !found {
		t.Fatal("item not reported low")
	}

	// A department typed on a line is taken as typed, not refused.
	if _, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines:       []ReceiptLineInput{{ItemID: f.item.ID, Qty: 1, UOM: "kg", BinCode: f.bulkBin.Code, Department: deptPtr("Nobody " + f.suffix)}},
	}); err != nil {
		t.Fatalf("before the switch nothing is refused: %v", err)
	}
}

// After the switch: things added need an active department, things taken may
// come from an inactive one or a leftover value that still holds stock, and
// an item whose department HR closed still receives and issues.
func TestAfterSwitchSourcesAndTargets(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	leftover := "Leftover " + d.suffix
	mustExec(t, s, ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status, department)
		VALUES ($1, $2, '', '', 6, 'available', $3)`, d.item.ID, d.bulkBin.ID, leftover)
	setHRCodesEnforced(t, s, ctx, true)

	// HR closes the item's own department.
	if err := s.UpsertDepartment(ctx, hrdept.Department{Code: d.own, Name: "Fleet " + d.suffix, Active: false}); err != nil {
		t.Fatal(err)
	}

	// Naming it to add stock is refused...
	if _, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines:       []ReceiptLineInput{{ItemID: d.item.ID, Qty: 1, UOM: "kg", BinCode: bin, Department: deptPtr(d.own)}},
	}); !IsUnknownDepartment(err) {
		t.Fatalf("receipt naming an inactive department: %v", err)
	}
	// ...but a line naming none still receives into the item's department.
	d.receiveInto(t, s, ctx, bin, 2, nil)
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.own); q != 12 {
		t.Fatalf("own after default receipt = %v, want 12", q)
	}

	// Stock is moved out of the closed department, and out of the leftover
	// value, into an active one; never into the closed one.
	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, FromDepartment: deptPtr(d.own), ToDepartment: deptPtr(d.other), Qty: 5,
	}); err != nil {
		t.Fatalf("transfer out of an inactive department: %v", err)
	}
	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, FromDepartment: deptPtr(leftover), ToDepartment: deptPtr(""), Qty: 6,
	}); err != nil {
		t.Fatalf("transfer out of a leftover value: %v", err)
	}
	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, FromDepartment: deptPtr(d.other), ToDepartment: deptPtr(d.own), Qty: 1,
	}); !IsUnknownDepartment(err) {
		t.Fatalf("transfer into an inactive department: %v", err)
	}

	// An issue line naming a value that is neither a department nor holds
	// stock is a typo, not a draw on General.
	cc := "CC-" + d.suffix
	if _, err := s.CreateIssue(ctx, CreateIssueInput{
		CostCenter: &cc,
		Lines:      []IssueLineInput{{ItemID: d.item.ID, Qty: 1, UOM: "kg", BinCode: bin, Department: deptPtr("Flet " + d.suffix)}},
	}); !IsUnknownDepartment(err) {
		t.Fatalf("issue naming an unknown department: %v", err)
	}
	// Issuing from the closed department (by default) still works.
	iss, err := s.CreateIssue(ctx, CreateIssueInput{
		CostCenter: &cc,
		Lines:      []IssueLineInput{{ItemID: d.item.ID, Qty: 2, UOM: "kg", BinCode: bin}},
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := s.PostIssue(ctx, iss.ID, nil); err != nil {
		t.Fatalf("post issue from an inactive department: %v", err)
	}
}

// A line with no department draws from the issue's department when that is
// a department, else from the item's.
func TestIssueLineDefaultsToHeaderDepartment(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	d.receiveInto(t, s, ctx, bin, 7, deptPtr(d.other))
	cc := "CC-" + d.suffix
	for _, on := range []bool{false, true} {
		setHRCodesEnforced(t, s, ctx, on)
		iss, err := s.CreateIssue(ctx, CreateIssueInput{
			Department: deptPtr(d.other),
			CostCenter: &cc,
			Lines:      []IssueLineInput{{ItemID: d.item.ID, Qty: 1, UOM: "kg", BinCode: bin}},
		})
		if err != nil {
			t.Fatalf("switch %v: issue: %v", on, err)
		}
		if iss.Lines[0].Department != d.other {
			t.Fatalf("switch %v: line department %q, want the issue's %q", on, iss.Lines[0].Department, d.other)
		}
		// A header that names no department (a person) leaves the item's.
		iss, err = s.CreateIssue(ctx, CreateIssueInput{
			Department: deptPtr("John's crew " + d.suffix),
			CostCenter: &cc,
			Lines:      []IssueLineInput{{ItemID: d.item.ID, Qty: 1, UOM: "kg", BinCode: bin}},
		})
		if err != nil {
			t.Fatalf("switch %v: issue: %v", on, err)
		}
		if iss.Lines[0].Department != d.own {
			t.Fatalf("switch %v: line department %q, want the item's %q", on, iss.Lines[0].Department, d.own)
		}
	}
}

// Pick lines split across own and General stock carry their request line.
func TestPickLinesCarryRequestLine(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	d.receiveInto(t, s, ctx, bin, 5, deptPtr(""))
	pl, err := s.CreatePickList(ctx, CreatePickListInput{
		OrderRef: deptPtr("SO-" + d.suffix),
		Lines: []PickLineInput{
			{ItemID: d.item.ID, Qty: 1, BinCode: bin},
			{ItemID: d.item.ID, Qty: 11, BinCode: bin},
		},
	})
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	counts := map[int]int{}
	for _, l := range pl.Lines {
		if l.RequestLine == nil {
			t.Fatalf("pick line without request_line: %+v", l)
		}
		counts[*l.RequestLine]++
	}
	if counts[1] != 1 || counts[2] != 2 {
		t.Fatalf("request lines %v, want line 1 once and line 2 split in two", counts)
	}
	got, err := s.getPickList(ctx, pl.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range got.Lines {
		if l.RequestLine == nil {
			t.Fatalf("read back without request_line: %+v", l)
		}
	}
	_, _ = s.CancelPickList(ctx, pl.ID, nil)
}

// A new department row at a position whose other rows are on QC hold is on
// hold too.
func TestNewDepartmentRowInheritsHold(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	lot := "LOT-" + d.suffix
	mustExec(t, s, ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status, department)
		VALUES ($1, $2, $3, '', 5, 'hold', $4)`, d.item.ID, d.bulkBin.ID, lot, d.own)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	key := balanceKey{d.item.ID, d.bulkBin.ID, lot, "", d.other}
	if err := s.adjustBalanceTx(ctx, tx, key, 3, models.StatusAvailable); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND department = $4`,
		d.item.ID, d.bulkBin.ID, lot, d.other).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != models.StatusHold {
		t.Fatalf("new row status %q, want hold", status)
	}
}

// Turning the switch on by hand is refused while the remap has work left,
// unless forced.
func TestSwitchRefusedWhileRemapUnfinished(t *testing.T) {
	s, ctx := testPool(t)
	f, _, _ := legacyFixture(t, s, ctx)
	_ = f
	setHRCodesEnforced(t, s, ctx, false)
	if _, err := s.SetDepartmentMode(ctx, true, false, "test", ""); !errors.Is(err, ErrRemapNotFinished) {
		t.Fatalf("switch on with values to move: %v", err)
	}
	m, err := s.GetDepartmentMode(ctx)
	if err != nil || m.HRCodesEnforced {
		t.Fatalf("switch moved: %+v %v", m, err)
	}
}

// A manual mapping moves a value HR's names do not match, and the apply
// reports whether it turned the switch on (it does when nothing is left).
func TestRemapManualMapping(t *testing.T) {
	s, ctx := testPool(t)
	setHRCodesEnforced(t, s, ctx, false)
	f := newFixture(t, s, ctx)
	code := "F" + strings.ToUpper(uuid.NewString()[:8])
	addTestDepartment(t, s, ctx, code, "Fleet & Transport "+f.suffix)
	typed := "Fleet " + f.suffix
	mustExec(t, s, ctx, `UPDATE wh_items SET department = $2 WHERE id = $1`, f.item.ID, typed)
	mustExec(t, s, ctx, `
		INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status, department)
		VALUES ($1, $2, '', '', 4, 'available', $3)`, f.item.ID, f.bulkBin.ID, typed)

	if _, err := s.ApplyDepartmentRemap(ctx, map[string]string{typed: "NOPE-" + code}, "test"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("mapping onto an unknown code: %v", err)
	}
	plan, err := s.ApplyDepartmentRemap(ctx, map[string]string{typed: code}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if bal := deptRows(t, s, ctx, f.item.ID); len(bal) != 1 || bal[code][0] != 4 {
		t.Fatalf("balances after manual mapping: %v", bal)
	}
	for _, v := range plan.Values {
		if v.Value == typed && v.Match != RemapMatchManual {
			t.Fatalf("value %+v, want match manual", v)
		}
	}
	m, err := s.GetDepartmentMode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.HRCodesEnforced != (plan.Left == "") || plan.HRCodesEnforced != m.HRCodesEnforced {
		t.Fatalf("switch %v / plan %v, left %q: on exactly when nothing is left", m.HRCodesEnforced, plan.HRCodesEnforced, plan.Left)
	}
}
