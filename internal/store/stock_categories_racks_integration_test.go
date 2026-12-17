package store

import (
	"errors"
	"testing"

	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/migrations"
)

// Database tests for migration 042: stock categories, site types, racks.
// Skipped unless WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL) is set.

func TestMigration042RerunIsSafe(t *testing.T) {
	s, ctx := testPool(t)
	sql, err := migrations.FS.ReadFile("042_stock_categories_sites_racks.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("second run of 042: %v", err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_constraint
		WHERE conrelid = 'wh_facilities'::regclass AND contype = 'c'
		  AND pg_get_constraintdef(oid) ILIKE '%site_type%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("site_type CHECKs on wh_facilities = %d, want 1", n)
	}
	cats, err := s.ListStockCategories(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cats {
		seen[c.Code] = true
	}
	for _, code := range []string{"PROD-OUT", "PROD-RAW", "CONSTR-MAT", "FLEET-SPARE", "MAINT-SPARE", "CONSTR-TOOL", "MAINT-TOOL", "CONSUMABLE", "ASSET"} {
		if !seen[code] {
			t.Errorf("seed category %s missing", code)
		}
	}
}

func TestStockCategoriesAndItems(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)

	// The fixture item is created without a category, as old callers do.
	if f.item.Category != "" {
		t.Errorf("item without category got %q", f.item.Category)
	}

	name := "Test category " + f.suffix
	cat, err := s.CreateStockCategory(ctx, models.StockCategory{
		Code: models.CategoryCodeFromName(name), Name: name,
		MaterialClass: models.MaterialSparePart, TrackingMode: models.TrackingSKU, Department: "Fleet",
	})
	if err != nil {
		t.Fatalf("create category: %v", err)
	}
	if _, err := s.CreateStockCategory(ctx, models.StockCategory{
		Code: cat.Code + "-B", Name: name, MaterialClass: models.MaterialSparePart, TrackingMode: models.TrackingSKU,
	}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name: got %v, want ErrConflict", err)
	}

	item, err := s.CreateItemInCategory(ctx, "CAT-"+f.suffix, "Brake pad", models.MaterialSparePart, models.TrackingSKU, "ea", 0, nil, "Fleet", cat.Code, nil)
	if err != nil {
		t.Fatalf("create item in category: %v", err)
	}
	if item.Category != cat.Code || item.CategoryName != name {
		t.Errorf("created item category = %q / %q", item.Category, item.CategoryName)
	}
	got, err := s.GetItem(ctx, item.ID)
	if err != nil || got.CategoryName != name {
		t.Errorf("GetItem category_name = %q, %v", got.CategoryName, err)
	}
	list, err := s.ListItems(ctx, "", cat.Code)
	if err != nil || len(list) != 1 || list[0].ID != item.ID {
		t.Errorf("ListItems by category = %v, %v", list, err)
	}

	renamed := name + " renamed"
	inactive := false
	if _, err := s.UpdateStockCategory(ctx, cat.Code, StockCategoryPatch{Name: &renamed, Active: &inactive}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	got, _ = s.GetItem(ctx, item.ID)
	if got.CategoryName != renamed {
		t.Errorf("rename did not read through: %q", got.CategoryName)
	}
	if _, err := s.ResolveItemCategory(ctx, cat.Code, ""); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("inactive category for a new item: got %v, want ErrInvalidArgument", err)
	}
	if _, err := s.ResolveItemCategory(ctx, cat.Code, cat.Code); err != nil {
		t.Errorf("item keeping its inactive category: %v", err)
	}
	if _, err := s.ResolveItemCategory(ctx, "NO-SUCH-"+f.suffix, ""); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("unknown category: got %v, want ErrInvalidArgument", err)
	}
	clear := ""
	got, err = s.UpdateItem(ctx, item.ID, UpdateItemInput{Category: &clear})
	if err != nil || got.Category != "" || got.CategoryName != "" {
		t.Errorf("clear category: %+v, %v", got, err)
	}
}

func TestRacksAndBinAddresses(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)

	if _, err := s.CreateFacility(ctx, CreateFacilityInput{Code: "FS-" + f.suffix, Name: "Fleet store " + f.suffix, SiteType: "fleet_store"}); err != nil {
		t.Fatalf("fleet_store site: %v", err)
	}

	rack, err := s.CreateRack(ctx, f.bulk.Code, "RK-"+f.suffix, "Rack one", nil)
	if err != nil {
		t.Fatalf("create rack: %v", err)
	}
	if _, err := s.CreateRack(ctx, f.pickZone.Code, rack.Code, "", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate rack code: got %v, want ErrConflict", err)
	}

	bin, err := s.CreateBinInRack(ctx, f.bulk.Code, "RB-"+f.suffix, rack.Code, nil, nil, nil)
	if err != nil {
		t.Fatalf("bin in rack: %v", err)
	}
	want := f.facility.Code + " / " + f.bulk.Code + " / " + rack.Code + " / " + bin.Code
	if bin.RackCode != rack.Code || bin.Address != want {
		t.Errorf("bin rack/address = %q / %q, want %q", bin.RackCode, bin.Address, want)
	}
	if _, err := s.CreateBinInRack(ctx, f.pickZone.Code, "RX-"+f.suffix, rack.Code, nil, nil, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("rack from another zone: got %v, want ErrInvalidArgument", err)
	}
	if f.bulkBin.Address != f.facility.Code+" / "+f.bulk.Code+" / "+f.bulkBin.Code {
		t.Errorf("rackless address = %q", f.bulkBin.Address)
	}

	// Move the fixture's bulk bin into the rack, then out again.
	rc := rack.Code
	moved, err := s.UpdateBin(ctx, f.bulkBin.Code, nil, nil, nil, &rc, nil)
	if err != nil || moved.RackCode != rack.Code {
		t.Fatalf("move into rack: %+v, %v", moved, err)
	}
	pickRack, err := s.CreateRack(ctx, f.pickZone.Code, "RP-"+f.suffix, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	prc := pickRack.Code
	if _, err := s.UpdateBin(ctx, f.bulkBin.Code, nil, nil, nil, &prc, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("patch into another zone's rack: got %v, want ErrInvalidArgument", err)
	}

	bins, err := s.ListBinsByRack(ctx, rack.Code)
	if err != nil || len(bins) != 2 {
		t.Errorf("rack bins = %d, %v", len(bins), err)
	}

	// Stock in an active bin in the rack blocks retiring it.
	f.seed(t, s, ctx, f.bulkBin.Code, 5, 100)
	retired := models.RackRetired
	if _, err := s.UpdateRack(ctx, rack.Code, nil, &retired, nil); !errors.Is(err, ErrConflict) {
		t.Errorf("retire stocked rack: got %v, want ErrConflict", err)
	}
	none := ""
	if _, err := s.UpdateBin(ctx, f.bulkBin.Code, nil, nil, nil, &none, nil); err != nil {
		t.Fatalf("take bin out of rack: %v", err)
	}
	r, err := s.UpdateRack(ctx, rack.Code, nil, &retired, nil)
	if err != nil || r.Status != models.RackRetired {
		t.Fatalf("retire empty rack: %+v, %v", r, err)
	}
	if _, err := s.CreateBinInRack(ctx, f.bulk.Code, "RR-"+f.suffix, rack.Code, nil, nil, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("new bin in retired rack: got %v, want ErrInvalidArgument", err)
	}
}
