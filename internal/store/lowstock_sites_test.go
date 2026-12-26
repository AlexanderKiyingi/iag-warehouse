package store

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

// addSite makes a second site with one bin, owned by dept ("" = central).
func addSite(t *testing.T, s *Store, ctx context.Context, f fixture, tag, dept string) (models.Facility, models.Bin) {
	t.Helper()
	fac, err := s.CreateFacility(ctx, CreateFacilityInput{
		Code: "SITE-" + tag + "-" + f.suffix, Name: "Site " + tag, SiteType: "mill", Department: dept,
	})
	if err != nil {
		t.Fatalf("site %s: %v", tag, err)
	}
	z, err := s.CreateZone(ctx, fac.Code, "SZ-"+tag+"-"+f.suffix, "Store", "bulk", nil)
	if err != nil {
		t.Fatalf("zone: %v", err)
	}
	b, err := s.CreateBin(ctx, z.Code, "SB-"+tag+"-"+f.suffix, nil, nil, nil)
	if err != nil {
		t.Fatalf("bin: %v", err)
	}
	return fac, b
}

func lowRowsFor(t *testing.T, s *Store, ctx context.Context, item uuid.UUID) []LowStockItem {
	t.Helper()
	rows, err := s.ListLowStock(ctx)
	if err != nil {
		t.Fatalf("list low stock: %v", err)
	}
	var out []LowStockItem
	for _, r := range rows {
		if r.ItemID == item {
			out = append(out, r)
		}
	}
	return out
}

func TestFacilityDepartmentRoundTrip(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	if f.facility.Department != "" {
		t.Fatalf("new site department = %q, want blank (central store)", f.facility.Department)
	}
	fac, _ := addSite(t, s, ctx, f, "RT", " Construction ")
	if fac.Department != "Construction" {
		t.Fatalf("department = %q, want trimmed Construction", fac.Department)
	}
	// Omitting it keeps it; "" makes the site central again.
	name := "Renamed"
	if got, err := s.UpdateFacility(ctx, fac.Code, &name, nil, nil, nil, nil, nil); err != nil || got.Department != "Construction" {
		t.Fatalf("patch without department: %v %q", err, got.Department)
	}
	blank := ""
	if got, err := s.UpdateFacility(ctx, fac.Code, nil, nil, nil, nil, &blank, nil); err != nil || got.Department != "" {
		t.Fatalf("clear: %v %q", err, got.Department)
	}
	list, err := s.ListFacilities(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, x := range list {
		if x.Code == fac.Code {
			found = true
		}
	}
	if !found {
		t.Fatal("site missing from list")
	}
}

// With no site owned by a department nothing changes: one central pool, no
// site fields, and a threshold naming a (central) site is ignored.
func TestLowStockUnchangedWithoutSiteDepartments(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 10.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	other, otherBin := addSite(t, s, ctx, f, "C2", "")
	f.seed(t, s, ctx, f.bulkBin.Code, 4, 1)
	f.seed(t, s, ctx, otherBin.Code, 3, 1)
	// A site threshold on a site with no department has nothing to check.
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{Item: f.item.SKU, FacilityCode: other.Code, MinQty: 100, Status: "Active"}); err != nil {
		t.Fatalf("threshold: %v", err)
	}
	rows := lowRowsFor(t, s, ctx, f.item.ID)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one central row", rows)
	}
	r := rows[0]
	if r.Qty != 7 || r.MinQty != 10 || r.FacilityCode != "" || r.FacilityName != "" || r.FacilityDepartment != "" || r.StockDepartment != "" {
		t.Fatalf("central row = %+v, want qty 7 (both central sites summed), no site fields", r)
	}
}

func TestLowStockDepartmentSite(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	minQ := 10.0
	if _, err := s.UpdateItem(ctx, f.item.ID, UpdateItemInput{MinQty: &minQ}); err != nil {
		t.Fatalf("set min: %v", err)
	}
	dept := "Construction" + f.suffix
	site, siteBin := addSite(t, s, ctx, f, "DEP", dept)
	// A department site with no threshold must raise nothing, however empty.
	_, _ = addSite(t, s, ctx, f, "NOTHR", dept)

	// Central: 4 (low against 10). Site: 50 — plenty for the site, and it must
	// not lift the central pool.
	f.seed(t, s, ctx, f.bulkBin.Code, 4, 1)
	f.seed(t, s, ctx, siteBin.Code, 50, 1)
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{
		Item: f.item.SKU, FacilityCode: site.Code, MinQty: 20, ReorderQty: 40, Status: "Active", AlertMethod: "System",
	}); err != nil {
		t.Fatalf("site threshold: %v", err)
	}
	rows := lowRowsFor(t, s, ctx, f.item.ID)
	if len(rows) != 1 || rows[0].FacilityCode != "" || rows[0].Qty != 4 {
		t.Fatalf("rows = %+v, want only the central pool at 4 (site stock is not central stock)", rows)
	}

	// Site stock falls under its own minimum: one more row, charged to the site's department.
	if _, err := s.pool.Exec(ctx, `UPDATE wh_stock_balances SET qty = 5 WHERE item_id = $1 AND bin_id = $2`, f.item.ID, siteBin.ID); err != nil {
		t.Fatalf("lower: %v", err)
	}
	rows = lowRowsFor(t, s, ctx, f.item.ID)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want central + the department site", rows)
	}
	central, siteRow := rows[0], rows[1]
	if central.FacilityCode != "" {
		central, siteRow = siteRow, central
	}
	if central.Qty != 4 || central.FacilityCode != "" || central.FacilityDepartment != "" {
		t.Fatalf("central = %+v", central)
	}
	if siteRow.FacilityCode != site.Code || siteRow.FacilityName != site.Name || siteRow.FacilityDepartment != dept ||
		siteRow.Department != dept || siteRow.StockDepartment != dept ||
		siteRow.Qty != 5 || siteRow.MinQty != 20 || siteRow.ReorderQty != 40 || siteRow.BinCode != siteBin.Code {
		t.Fatalf("site row = %+v, want %s at %s: qty 5 min 20 reorder 40 charged to %s", siteRow, f.item.SKU, site.Code, dept)
	}

	// An inactive site threshold, or a site that is made central again, stops the check.
	blank := ""
	if _, err := s.UpdateFacility(ctx, site.Code, nil, nil, nil, nil, &blank, nil); err != nil {
		t.Fatalf("make central: %v", err)
	}
	if rows := lowRowsFor(t, s, ctx, f.item.ID); len(rows) != 1 || rows[0].FacilityCode != "" || rows[0].Qty != 9 {
		t.Fatalf("after making the site central: %+v, want one central row at 9", rows)
	}
}

func TestThresholdFacilityRoundTrip(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	site, _ := addSite(t, s, ctx, f, "TH", "Farm"+f.suffix)
	th, err := s.CreateThreshold(ctx, models.StockThreshold{Item: f.item.SKU, FacilityCode: site.Code, MinQty: 5, Status: "Active"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if th.FacilityID == nil || *th.FacilityID != site.ID || th.FacilityCode != site.Code || th.FacilityName != site.Name {
		t.Fatalf("threshold = %+v", th)
	}
	// A partial update keeps the site.
	up, err := s.UpdateThreshold(ctx, th.ID, models.StockThreshold{MinQty: 8}, "tester")
	if err != nil || up.FacilityCode != site.Code || up.MinQty != 8 {
		t.Fatalf("update: %v %+v", err, up)
	}
	if _, err := s.CreateThreshold(ctx, models.StockThreshold{Item: f.item.SKU, FacilityCode: "NO-SUCH-" + f.suffix, MinQty: 1}); err == nil {
		t.Fatal("unknown site accepted")
	}
	list, err := s.ListThresholds(ctx, false)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, x := range list {
		if x.ID == th.ID && x.FacilityCode != site.Code {
			t.Fatalf("list lost the site: %+v", x)
		}
	}
}
