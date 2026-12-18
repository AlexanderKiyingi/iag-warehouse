package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

// Stock per department (migration 043). These need a scratch database
// (WAREHOUSE_TEST_DB or WAREHOUSE_TEST_DATABASE_URL) and skip without one.

func deptPtr(s string) *string { return &s }

// deptFixture is a fixture whose item belongs to its own department, with a
// second department that does not own the item.
type deptFixture struct {
	fixture
	own, other string
}

func newDeptFixture(t *testing.T, s *Store, ctx context.Context) deptFixture {
	t.Helper()
	f := newFixture(t, s, ctx)
	// Departments are HR codes (migration 044): register both in the copy so
	// they resolve whether or not the copy held anything before.
	d := deptFixture{fixture: f, own: strings.ToUpper("FLEET-" + f.suffix), other: strings.ToUpper("MAINT-" + f.suffix)}
	addTestDepartment(t, s, ctx, d.own, "Fleet "+f.suffix)
	addTestDepartment(t, s, ctx, d.other, "Maintenance "+f.suffix)
	item, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{Department: deptPtr(d.own)})
	if err != nil {
		t.Fatalf("set item department: %v", err)
	}
	d.item = item
	return d
}

// receiveInto posts a receipt of qty into binCode for department (nil = the
// item's own).
func (d deptFixture) receiveInto(t *testing.T, s *Store, ctx context.Context, binCode string, qty float64, department *string) {
	t.Helper()
	r, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "standard",
		Lines: []ReceiptLineInput{{
			ItemID: d.item.ID, Qty: qty, UOM: "kg", BinCode: binCode, UnitCost: 1, Department: department,
		}},
	})
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if _, err := s.PostReceipt(ctx, r.ID, nil); err != nil {
		t.Fatalf("post receipt: %v", err)
	}
}

func deptQty(t *testing.T, s *Store, ctx context.Context, itemID uuid.UUID, binCode, dept string) (qty, reserved float64) {
	t.Helper()
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(sb.qty), 0), COALESCE(SUM(sb.reserved), 0)
		FROM wh_stock_balances sb JOIN wh_bins b ON b.id = sb.bin_id
		WHERE sb.item_id = $1 AND b.code = $2 AND sb.department = $3`, itemID, binCode, dept).Scan(&qty, &reserved)
	if err != nil {
		t.Fatalf("balance read: %v", err)
	}
	return qty, reserved
}

func TestReceiptDefaultsToItemDepartment(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	d.receiveInto(t, s, ctx, d.bulkBin.Code, 10, nil)
	d.receiveInto(t, s, ctx, d.bulkBin.Code, 4, deptPtr(""))
	if q, _ := deptQty(t, s, ctx, d.item.ID, d.bulkBin.Code, d.own); q != 10 {
		t.Fatalf("own department = %v, want 10", q)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, d.bulkBin.Code, ""); q != 4 {
		t.Fatalf("General = %v, want 4", q)
	}
	bals, err := s.ListItemBalances(ctx, d.item.ID, deptPtr(""))
	if err != nil || len(bals) != 1 || bals[0].Department != "" || bals[0].Qty != 4 {
		t.Fatalf("General filter: %+v %v", bals, err)
	}
}

func TestIssueDrawsOwnDepartmentThenGeneralNeverOther(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)               // own
	d.receiveInto(t, s, ctx, bin, 5, deptPtr(""))        // General
	d.receiveInto(t, s, ctx, bin, 100, deptPtr(d.other)) // another department

	cc := "CC-" + d.suffix
	issue := func(qty float64, dept *string) (models.Issue, error) {
		t.Helper()
		iss, err := s.CreateIssue(ctx, CreateIssueInput{
			CostCenter: &cc,
			Lines:      []IssueLineInput{{ItemID: d.item.ID, Qty: qty, UOM: "kg", BinCode: bin, Department: dept}},
		})
		if err != nil {
			t.Fatalf("create issue: %v", err)
		}
		return s.PostIssue(ctx, iss.ID, nil)
	}

	posted, err := issue(12, nil)
	if err != nil {
		t.Fatalf("post 12: %v", err)
	}
	if posted.Lines[0].Department != d.own {
		t.Fatalf("line department = %q, want the item's %q", posted.Lines[0].Department, d.own)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.own); q != 0 {
		t.Fatalf("own after = %v, want 0", q)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, ""); q != 3 {
		t.Fatalf("General after = %v, want 3", q)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.other); q != 100 {
		t.Fatalf("other department touched: %v, want 100", q)
	}

	// One movement per department drawn.
	rows, err := s.pool.Query(ctx, `
		SELECT department, qty FROM wh_movements
		WHERE ref_type = 'issue' AND ref_id = $1 ORDER BY qty DESC`, posted.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []poolDraw
	for rows.Next() {
		var p poolDraw
		if err := rows.Scan(&p.Department, &p.Qty); err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	rows.Close()
	if len(got) != 2 || got[0] != (poolDraw{d.own, 10}) || got[1] != (poolDraw{"", 2}) {
		t.Fatalf("movements = %+v, want own 10 + General 2", got)
	}

	// 3 General left, 100 in the other department: 4 is short.
	_, err = issue(4, nil)
	var de *InsufficientStockError
	if !errors.As(err, &de) || de.Department != d.own {
		t.Fatalf("short issue: err = %v, want insufficient stock naming %q", err, d.own)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, ""); q != 3 {
		t.Fatalf("failed issue changed General: %v", q)
	}

	// Naming the other department draws its stock.
	if _, err := issue(50, deptPtr(d.other)); err != nil {
		t.Fatalf("issue from other department: %v", err)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.other); q != 50 {
		t.Fatalf("other after = %v, want 50", q)
	}
}

func TestPickSplitsAcrossOwnAndGeneralAndCancelReleasesBoth(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	d.receiveInto(t, s, ctx, bin, 5, deptPtr(""))

	pl, err := s.CreatePickList(ctx, CreatePickListInput{
		OrderRef: deptPtr("SO-" + d.suffix),
		Lines:    []PickLineInput{{ItemID: d.item.ID, Qty: 12, BinCode: bin}},
	})
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if len(pl.Lines) != 2 {
		t.Fatalf("pick lines = %d, want 2 (own + General)", len(pl.Lines))
	}
	if _, r := deptQty(t, s, ctx, d.item.ID, bin, d.own); r != 10 {
		t.Fatalf("own reserved = %v, want 10", r)
	}
	if _, r := deptQty(t, s, ctx, d.item.ID, bin, ""); r != 2 {
		t.Fatalf("General reserved = %v, want 2", r)
	}
	if _, err := s.CancelPickList(ctx, pl.ID, nil); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, r := deptQty(t, s, ctx, d.item.ID, bin, d.own); r != 0 {
		t.Fatalf("own reserved after cancel = %v", r)
	}
	if _, r := deptQty(t, s, ctx, d.item.ID, bin, ""); r != 0 {
		t.Fatalf("General reserved after cancel = %v", r)
	}
}

func TestDepartmentTransfer(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 20, nil)

	tr, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, ToDepartment: deptPtr(d.other), Qty: 8, Reason: "loan to workshop",
	})
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if tr.FromDepartment != d.own || tr.ToDepartment != d.other || tr.Qty != 8 || tr.BinCode != bin ||
		tr.SKU != d.item.SKU || tr.Reason != "loan to workshop" {
		t.Fatalf("transfer read = %+v", tr)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.own); q != 12 {
		t.Fatalf("own after = %v, want 12", q)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.other); q != 8 {
		t.Fatalf("other after = %v, want 8", q)
	}

	var mtype, mdept, mto string
	if err := s.pool.QueryRow(ctx, `SELECT movement_type, department, to_department FROM wh_movements WHERE id = $1`, tr.ID).
		Scan(&mtype, &mdept, &mto); err != nil {
		t.Fatal(err)
	}
	if mtype != models.MovementDepartmentTransfer || mdept != d.own || mto != d.other {
		t.Fatalf("movement = %s %q→%q", mtype, mdept, mto)
	}

	list, err := s.ListDepartmentTransfers(ctx, deptPtr(d.other), nil, 0)
	if err != nil || len(list) != 1 || list[0].ID != tr.ID {
		t.Fatalf("list by department: %+v %v", list, err)
	}

	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, FromDepartment: deptPtr(d.own), ToDepartment: deptPtr(d.own), Qty: 1,
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("same department: err = %v, want ErrInvalidArgument", err)
	}
	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, ToDepartment: deptPtr(""), Qty: 0,
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("zero qty: err = %v, want ErrInvalidArgument", err)
	}
	// Never falls back on General: only the named department's stock moves.
	d.receiveInto(t, s, ctx, bin, 50, deptPtr(""))
	if _, err := s.CreateDepartmentTransfer(ctx, DepartmentTransferInput{
		ItemID: d.item.ID, BinCode: bin, FromDepartment: deptPtr(d.other), ToDepartment: deptPtr(d.own), Qty: 9,
	}); !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("more than the department holds: err = %v, want insufficient stock", err)
	}
}

func TestLowStockPerDepartment(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	minQ := 50.0
	if _, err := s.UpdateItem(ctx, d.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	d.receiveInto(t, s, ctx, bin, 5, deptPtr(""))
	d.receiveInto(t, s, ctx, bin, 100, deptPtr(d.other))

	// The other department's minimum comes from an Active threshold; an
	// inactive one for a third department is ignored.
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{
		Item: d.item.SKU, Dept: d.other, MinQty: 200, ReorderQty: 150, Status: "Active", AlertMethod: "System",
	}); err != nil {
		t.Fatalf("threshold: %v", err)
	}
	third := "Stores-" + d.suffix
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{
		Item: d.item.Name, Dept: third, MinQty: 999, Status: "Inactive", AlertMethod: "System",
	}); err != nil {
		t.Fatalf("threshold: %v", err)
	}

	rows, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatalf("low stock: %v", err)
	}
	byDept := map[string]LowStockItem{}
	for _, r := range rows {
		if r.ItemID == d.item.ID {
			if r.Department != r.StockDepartment {
				t.Fatalf("a department pool is charged to itself: %+v", r)
			}
			byDept[r.StockDepartment] = r
		}
	}
	own, ok := byDept[d.own]
	if !ok || own.Qty != 15 || own.MinQty != 50 || own.BinCode != bin {
		t.Fatalf("own department row = %+v (present %v), want qty 15 (own 10 + General 5) min 50", own, ok)
	}
	other, ok := byDept[d.other]
	if !ok || other.Qty != 105 || other.MinQty != 200 || other.ReorderQty != 150 {
		t.Fatalf("other department row = %+v (present %v), want qty 105 min 200 reorder 150", other, ok)
	}
	if _, ok := byDept[third]; ok {
		t.Fatal("inactive threshold reported")
	}
	if len(byDept) != 2 {
		t.Fatalf("rows for item = %v, want own and other only", byDept)
	}
}

func TestCountAdjustsOnlyItsDepartment(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	bin := d.bulkBin.Code
	d.receiveInto(t, s, ctx, bin, 10, nil)
	d.receiveInto(t, s, ctx, bin, 6, deptPtr(""))

	task, err := s.CreateCountTask(ctx, CountTaskInput{ScopeType: models.CountScopeItem, ScopeRef: d.item.SKU})
	if err != nil {
		t.Fatalf("count task: %v", err)
	}
	if len(task.Lines) != 2 {
		t.Fatalf("count lines = %d, want one per department", len(task.Lines))
	}
	for _, l := range task.Lines {
		counted := 6.0 // General matches
		if l.Department == d.own {
			counted = 7 // own is three short
		}
		if _, err := s.RecordCount(ctx, task.ID, l.ID, counted, nil, nil); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	task, err = s.SubmitCountTask(ctx, task.ID, nil)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	for _, l := range task.Lines {
		if l.Status == models.CountLineCounted {
			if _, err := s.SetCountLineStatus(ctx, task.ID, l.ID, models.CountLineAccepted, nil); err != nil {
				t.Fatalf("accept: %v", err)
			}
		}
	}
	if _, err := s.ApproveCountTask(ctx, task.ID, nil, false); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, d.own); q != 7 {
		t.Fatalf("own after count = %v, want 7", q)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, bin, ""); q != 6 {
		t.Fatalf("General after count = %v, want 6 (untouched)", q)
	}
	var adjDept string
	if err := s.pool.QueryRow(ctx, `
		SELECT a.department FROM wh_adjustments a JOIN wh_count_lines l ON l.adjustment_id = a.id
		WHERE l.count_task_id = $1`, task.ID).Scan(&adjDept); err != nil || adjDept != d.own {
		t.Fatalf("adjustment department = %q (%v), want %q", adjDept, err, d.own)
	}
}

func TestBinTransferKeepsDepartmentUnlessToDepartmentSet(t *testing.T) {
	s, ctx := testPool(t)
	d := newDeptFixture(t, s, ctx)
	d.receiveInto(t, s, ctx, d.bulkBin.Code, 10, nil)

	if _, err := s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: d.item.ID, Qty: 4, FromBinCode: d.bulkBin.Code, ToBinCode: d.pickBin.Code,
	}}}); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, d.pickBin.Code, d.own); q != 4 {
		t.Fatalf("destination own = %v, want 4", q)
	}
	if _, err := s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: d.item.ID, Qty: 2, FromBinCode: d.bulkBin.Code, ToBinCode: d.pickBin.Code, ToDepartment: deptPtr(d.other),
	}}}); err != nil {
		t.Fatalf("transfer to other department: %v", err)
	}
	if q, _ := deptQty(t, s, ctx, d.item.ID, d.pickBin.Code, d.other); q != 2 {
		t.Fatalf("destination other = %v, want 2", q)
	}
	// General stock is not a transfer's fallback.
	d.receiveInto(t, s, ctx, d.bulkBin.Code, 50, deptPtr(""))
	if _, err := s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: d.item.ID, Qty: 5, FromBinCode: d.bulkBin.Code, ToBinCode: d.pickBin.Code,
	}}}); !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("transfer beyond own stock: err = %v, want insufficient", err)
	}
}
