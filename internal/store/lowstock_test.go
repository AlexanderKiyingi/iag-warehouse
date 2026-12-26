package store

import (
	"context"
	"testing"

	"github.com/google/uuid"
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
	if got.Qty != 52 || got.MinQty != 100 || got.MaxQty == nil || *got.MaxQty != 150 || got.ReorderQty != 98 {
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
	if got := findLowStock(t, s, ctx, f); got.Department != "Production" || got.StockDepartment != "Production" {
		t.Fatalf("department = %q stock_department = %q, want the item's own %q", got.Department, got.StockDepartment, "Production")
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
	if got.Department != fleet || got.ReorderQty != 48 || got.MaxQty != nil {
		t.Fatalf("after clear: department=%q reorder=%v max=%v, want %q/48/nil", got.Department, got.ReorderQty, got.MaxQty, fleet)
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
	if got.Department != "" || got.StockDepartment != "" || got.MaxQty != nil || got.ReorderQty != 6 {
		t.Fatalf("department=%q stock_department=%q max=%v reorder=%v, want \"\"/\"\"/nil/6", got.Department, got.StockDepartment, got.MaxQty, got.ReorderQty)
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

func lowStockHas(t *testing.T, s *Store, ctx context.Context, itemID uuid.UUID) bool {
	t.Helper()
	rows, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatalf("list low stock: %v", err)
	}
	for _, r := range rows {
		if r.ItemID == itemID {
			return true
		}
	}
	return false
}

// The minimum is on the item's total, not per bin: short in one bin but
// stocked in another is not low.
func TestListLowStockSumsAcrossBins(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 10.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	f.seed(t, s, ctx, f.bulkBin.Code, 7, 1)
	f.seed(t, s, ctx, f.pickBin.Code, 4, 1)
	if lowStockHas(t, s, ctx, f.item.ID) {
		t.Fatal("reported low with 11 on hand across two bins (minimum 10)")
	}

	// Below in total: reported once, at the total, naming the fuller bin.
	if _, err := s.pool.Exec(ctx, `UPDATE wh_stock_balances SET qty = 2 WHERE item_id = $1 AND bin_id = $2`, f.item.ID, f.pickBin.ID); err != nil {
		t.Fatalf("lower: %v", err)
	}
	rows, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var hits []LowStockItem
	for _, r := range rows {
		if r.ItemID == f.item.ID {
			hits = append(hits, r)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("reported %d times, want once per item", len(hits))
	}
	got := hits[0]
	if got.Qty != 9 || got.ReorderQty != 1 || got.BinCode != f.bulkBin.Code || got.BinID == nil || *got.BinID != f.bulkBin.ID {
		t.Fatalf("qty=%v reorder=%v bin=%q, want 9/1/%q", got.Qty, got.ReorderQty, got.BinCode, f.bulkBin.Code)
	}
}

// Reserved, held and damaged stock cannot be issued, so it does not count.
func TestListLowStockCountsOnlyFreeStock(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 10.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	f.seed(t, s, ctx, f.bulkBin.Code, 12, 1)
	if lowStockHas(t, s, ctx, f.item.ID) {
		t.Fatal("reported low with 12 free (minimum 10)")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE wh_stock_balances SET reserved = 5 WHERE item_id = $1`, f.item.ID); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if got := findLowStock(t, s, ctx, f); got.Qty != 7 {
		t.Fatalf("qty = %v, want 7 (12 on hand less 5 reserved)", got.Qty)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE wh_stock_balances SET reserved = 0, status = 'hold' WHERE item_id = $1`, f.item.ID); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if got := findLowStock(t, s, ctx, f); got.Qty != 0 || got.BinCode != "" || got.BinID != nil {
		t.Fatalf("held stock counted: qty=%v bin=%q", got.Qty, got.BinCode)
	}
}

// An item with a minimum and no stock rows at all is the most out of stock
// there is.
func TestListLowStockIncludesItemsNeverStocked(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 3.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	got := findLowStock(t, s, ctx, f)
	if got.Qty != 0 || got.ReorderQty != 3 || got.BinCode != "" || got.BinID != nil {
		t.Fatalf("qty=%v reorder=%v bin=%q, want 0/3/\"\"", got.Qty, got.ReorderQty, got.BinCode)
	}
}

// Only active items are restocked: draft, restricted, obsolete and blocked
// ones are not.
func TestListLowStockOnlyActiveItems(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 3.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	for _, st := range []string{"draft", "restricted", "obsolete", "blocked"} {
		if _, err := s.pool.Exec(ctx, `UPDATE wh_items SET status = $2 WHERE id = $1`, f.item.ID, st); err != nil {
			t.Fatalf("set status %s: %v", st, err)
		}
		if lowStockHas(t, s, ctx, f.item.ID) {
			t.Fatalf("%s item reported low", st)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE wh_items SET status = 'active' WHERE id = $1`, f.item.ID); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	if !lowStockHas(t, s, ctx, f.item.ID) {
		t.Fatal("active item not reported")
	}
}

// A store that owns shared items restocks them: with a general-pool department
// set, low General stock is charged to it instead of the top issuer; a
// department's own pool is unaffected.
func TestListLowStockGeneralDepartmentSetting(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 100.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	f.seed(t, s, ctx, f.bulkBin.Code, 120, 1)
	cc, fleet := "CC-"+f.suffix, "Fleet"+f.suffix
	iss, err := s.CreateIssue(ctx, CreateIssueInput{
		Department: &fleet, CostCenter: &cc,
		Lines: []IssueLineInput{{ItemID: f.item.ID, Qty: 30, UOM: "kg", BinCode: f.bulkBin.Code}},
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := s.PostIssue(ctx, iss.ID, nil); err != nil {
		t.Fatalf("post issue: %v", err)
	}
	t.Cleanup(func() { s.SetLowStockGeneralDepartment("") })

	// Unset: today's behaviour, the top issuer.
	if got := findLowStock(t, s, ctx, f); got.Department != fleet || got.StockDepartment != "" {
		t.Fatalf("unset: department=%q stock_department=%q, want %q/\"\"", got.Department, got.StockDepartment, fleet)
	}

	// Set (padded, any case is normalised like other department values).
	s.SetLowStockGeneralDepartment("  Stores ")
	got := findLowStock(t, s, ctx, f)
	if got.Department != "Stores" || got.StockDepartment != "" {
		t.Fatalf("set: department=%q stock_department=%q, want Stores/\"\"", got.Department, got.StockDepartment)
	}

	// An item with its own department is charged to it, not to the setting.
	own := "Production"
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{Department: &own}); err != nil {
		t.Fatalf("set department: %v", err)
	}
	if got := findLowStock(t, s, ctx, f); got.Department != "Production" || got.StockDepartment != "Production" {
		t.Fatalf("owned item: department=%q stock_department=%q, want Production", got.Department, got.StockDepartment)
	}
}
