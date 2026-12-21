package store_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

func staffIssueStore(t *testing.T) (*store.Store, context.Context, string) {
	t.Helper()
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		url = os.Getenv("WAREHOUSE_TEST_DATABASE_URL")
	}
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB / WAREHOUSE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return store.New(pool), ctx, strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
}

// Issuing to a person: assets go out with their holder recorded, a held asset
// is refused in words, counted stock comes off the shelf, and a return goes
// back to the bin the asset came from.
func TestIssueToStaff(t *testing.T) {
	st, ctx, sfx := staffIssueStore(t)
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "SF-" + sfx, Name: "Store " + sfx, SiteType: "mill"})
	if err != nil {
		t.Fatal(err)
	}
	zone, err := st.CreateZone(ctx, fac.Code, "SZ-"+sfx, "Stores", "receiving", nil)
	if err != nil {
		t.Fatal(err)
	}
	bin, other := "SB-"+sfx, "SO-"+sfx
	for _, b := range []string{bin, other} {
		if _, err := st.CreateBin(ctx, zone.Code, b, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	laptop, err := st.CreateItem(ctx, "LAP-"+sfx, "Laptop "+sfx, "equipment", "serial", "ea", 0, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	gloves, err := st.CreateItem(ctx, "GLV-"+sfx, "Gloves "+sfx, "consumable", "bulk", "pair", 0, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ten := 10.0
	general := ""
	if _, err := st.CreateAdjustment(ctx, store.AdjustmentInput{ItemID: gloves.ID, BinCode: bin, QtyDelta: &ten, Department: &general}); err != nil {
		t.Fatal(err)
	}
	tagA, tagB := "LT-A-"+sfx, "LT-B-"+sfx
	for _, tag := range []string{tagA, tagB} {
		b := bin
		if _, err := st.CreateAsset(ctx, tag, nil, laptop.ID, &b, "good", nil); err != nil {
			t.Fatal(err)
		}
	}

	cat, err := st.StaffCatalogue(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	has := func(tag string) bool {
		for _, a := range cat.Assets {
			if a.Tag == tag {
				return true
			}
		}
		return false
	}
	gloveStock := 0.0
	for _, s := range cat.Stock {
		if s.SKU == gloves.SKU {
			gloveStock = s.Available
		}
		if s.SKU == laptop.SKU {
			t.Fatal("serial-tracked items are issued by tag, not listed as stock")
		}
	}
	if !has(tagA) || !has(tagB) || gloveStock != 10 {
		t.Fatalf("catalogue: assets A %v B %v, gloves %v; want both and 10", has(tagA), has(tagB), gloveStock)
	}

	// Nothing named: refused in words.
	if _, err := st.IssueToStaff(ctx, store.StaffIssueInput{EmployeeNo: "E1", Name: "Ann Test", Department: "General"}); !errors.Is(err, store.ErrInvalidArgument) {
		t.Fatalf("no items: %v", err)
	}
	// More gloves than there are: nothing moves, not even the laptop.
	_, err = st.IssueToStaff(ctx, store.StaffIssueInput{EmployeeNo: "E1", Name: "Ann Test", Department: "General",
		Tags: []string{tagA}, Stock: []store.StaffStockLine{{SKU: gloves.SKU, Qty: 50}}})
	if !errors.Is(err, store.ErrInsufficientStock) {
		t.Fatalf("50 pairs from 10: %v, want insufficient stock", err)
	}
	if a, _ := st.GetAssetByTag(ctx, tagA); a.CurrentBinID == nil {
		t.Fatal("a shortage of gloves still checked the laptop out")
	}

	res, err := st.IssueToStaff(ctx, store.StaffIssueInput{EmployeeNo: "E1", Name: "Ann Test", Department: "General",
		Tags: []string{tagA}, Stock: []store.StaffStockLine{{SKU: gloves.SKU, Qty: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Assets) != 1 || res.Assets[0].Bin != bin || res.IssueNo == "" || len(res.Stock) != 1 || res.Stock[0].Qty != 2 {
		t.Fatalf("result %+v", res)
	}
	cat, _ = st.StaffCatalogue(ctx, "")
	if has(tagA) {
		t.Fatal("an issued asset is still offered")
	}

	// Somebody holds it: refused, naming them.
	_, err = st.IssueToStaff(ctx, store.StaffIssueInput{EmployeeNo: "E2", Name: "Ben Test", Department: "General", Tags: []string{tagA}})
	var out *store.AssetOutError
	if !errors.As(err, &out) || !strings.Contains(err.Error(), "Ann Test") || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("held asset: %v", err)
	}
	if _, err := st.CheckOutAsset(ctx, store.CheckOutAssetInput{AssetTag: tagA, ToDepartment: "Ops"}); !errors.As(err, &out) {
		t.Fatalf("a second check-out by hand: %v, want refused", err)
	}

	// Back to where it came from.
	a, err := st.CheckInAsset(ctx, tagA, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := st.GetBinByCode(ctx, bin)
	if a.CurrentBinID == nil || *a.CurrentBinID != b.ID {
		t.Fatalf("returned to %v, want the bin it left", a.CurrentBinID)
	}
	// An asset that never left a bin needs one named.
	if _, err := st.CheckInAsset(ctx, tagA, "", nil); !errors.Is(err, store.ErrNoReturnBin) {
		t.Fatalf("check-in of an asset in store with no bin: %v", err)
	}
	if _, err := st.CheckInAsset(ctx, tagA, other, nil); err != nil {
		t.Fatalf("moving it to a named bin: %v", err)
	}
}
