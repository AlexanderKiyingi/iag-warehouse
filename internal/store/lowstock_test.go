package store

import (
	"context"
	"testing"
)

// The low-stock job feeds procurement's restock requisitions, so each event
// says what to buy, how much, and which department to charge.

func TestLowStockReorderQty(t *testing.T) {
	cases := []struct {
		name               string
		qty, minQ, maxQ, w float64
	}{
		{"fills to max", 4, 10, 50, 46},
		{"no max: back to min", 4, 10, 0, 6},
		{"max not above qty: back to min", 4, 10, 3, 6},
		{"never negative", 12, 10, 0, 0},
		{"negative stock fills to max", -2, 10, 20, 22},
	}
	for _, c := range cases {
		if got := LowStockReorderQty(c.qty, c.minQ, c.maxQ); got != c.w {
			t.Errorf("%s: LowStockReorderQty(%v, %v, %v) = %v, want %v", c.name, c.qty, c.minQ, c.maxQ, got, c.w)
		}
	}
}

func findLowStock(t *testing.T, s *Store, ctx context.Context, f fixture) LowStockItem {
	t.Helper()
	rows, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatalf("list low stock: %v", err)
	}
	for _, r := range rows {
		if r.ItemID == f.item.ID {
			return r
		}
	}
	t.Fatalf("item %s not reported as low stock", f.item.SKU)
	return LowStockItem{}
}

func TestListLowStockCarriesRestockDetails(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)

	minQ, maxQ := 100.0, 150.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ, MaxQty: &maxQ}); err != nil {
		t.Fatalf("set levels: %v", err)
	}
	f.seed(t, s, ctx, f.bulkBin.Code, 120, 1)

	cc := "CC-" + f.suffix
	issue := func(dept string, qty float64) {
		t.Helper()
		d := dept
		iss, err := s.CreateIssue(ctx, CreateIssueInput{
			Department: &d,
			CostCenter: &cc,
			Lines:      []IssueLineInput{{ItemID: f.item.ID, Qty: qty, UOM: "kg", BinCode: f.bulkBin.Code}},
		})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		if _, err := s.PostIssue(ctx, iss.ID, nil); err != nil {
			t.Fatalf("post issue: %v", err)
		}
		if dept == "Old"+f.suffix {
			// Outside the 90-day window: must not count however large.
			if _, err := s.pool.Exec(ctx, `UPDATE wh_issues SET posted_at = NOW() - INTERVAL '100 days' WHERE id = $1`, iss.ID); err != nil {
				t.Fatalf("backdate: %v", err)
			}
		}
	}
	maint, fleet := "Maintenance"+f.suffix, "Fleet"+f.suffix
	issue(maint, 5)
	issue(fleet, 10)
	issue(fleet, 3)
	issue("Old"+f.suffix, 50)

	got := findLowStock(t, s, ctx, f)
	if got.Qty != 52 || got.MinQty != 100 || got.MaxQty != 150 || got.ReorderQty != 98 {
		t.Fatalf("levels: qty=%v min=%v max=%v reorder=%v, want 52/100/150/98", got.Qty, got.MinQty, got.MaxQty, got.ReorderQty)
	}
	if got.Name != "Test Coffee" || got.UOM != "kg" || got.BinCode != f.bulkBin.Code {
		t.Fatalf("identity: name=%q uom=%q bin=%q", got.Name, got.UOM, got.BinCode)
	}
	if got.Department != fleet {
		t.Fatalf("department from issue history = %q, want %q (most drawn in 90 days)", got.Department, fleet)
	}

	// The item's own department wins over the history.
	own := "  Production  "
	item, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{Department: &own})
	if err != nil {
		t.Fatalf("set department: %v", err)
	}
	if item.Department != "Production" {
		t.Fatalf("patched department = %q, want trimmed %q", item.Department, "Production")
	}
	if got := findLowStock(t, s, ctx, f); got.Department != "Production" {
		t.Fatalf("department = %q, want the item's own %q", got.Department, "Production")
	}
	if read, err := s.GetItem(ctx, f.item.ID); err != nil || read.Department != "Production" {
		t.Fatalf("get item lost department: %v %q", err, read.Department)
	}

	// Clearing it falls back to history again; no max means fill to min.
	empty := ""
	zero := 0.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{Department: &empty, MaxQty: &zero}); err != nil {
		t.Fatalf("clear department: %v", err)
	}
	got = findLowStock(t, s, ctx, f)
	if got.Department != fleet || got.ReorderQty != 48 {
		t.Fatalf("after clear: department=%q reorder=%v, want %q/48", got.Department, got.ReorderQty, fleet)
	}
}

func TestListLowStockNoHistoryGivesEmptyDepartment(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 10.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	f.seed(t, s, ctx, f.bulkBin.Code, 4, 1)
	got := findLowStock(t, s, ctx, f)
	if got.Department != "" || got.MaxQty != 0 || got.ReorderQty != 6 {
		t.Fatalf("department=%q max=%v reorder=%v, want \"\"/0/6", got.Department, got.MaxQty, got.ReorderQty)
	}
}

func TestCreateItemStoresDepartment(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	item, err := s.CreateItem(ctx, "SKU-DEPT-"+f.suffix, "Gloves", "consumable", "bulk", "pair", 0, nil, " Quality ", nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if item.Department != "Quality" {
		t.Fatalf("department = %q, want %q", item.Department, "Quality")
	}
	list, err := s.ListItems(ctx, "consumable", "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, it := range list {
		if it.ID == item.ID && it.Department != "Quality" {
			t.Fatalf("list lost department: %q", it.Department)
		}
	}
}
