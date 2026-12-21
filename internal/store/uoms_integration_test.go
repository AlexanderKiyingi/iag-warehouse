package store

import (
	"testing"

	"github.com/alvor-technologies/iag-platform-go/uom"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/finitems"
)

func TestConvertToBaseFamilyAndPurposeDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)

	// A kg item with no listed units accepts a tonne through the catalogue.
	conv, err := s.ConvertToBase(ctx, f.item.ID, 2, "t", uom.Issue)
	if err != nil || conv.BaseQty != 2000 || conv.EnteredUOM != "t" {
		t.Fatalf("t on a kg item: %+v %v", conv, err)
	}

	// Finance's units: bag usable for purchase and issue only.
	fin := finitems.Item{ID: uuid.NewString(), Code: f.item.SKU, Name: "Test Coffee", Status: finitems.StatusActive,
		Units: []finitems.Unit{{Code: "bag", Factor: 60, Purposes: []string{"purchase", "issue"}, Defaults: []string{"purchase"}}}}
	if out, err := s.ApplyFinanceItem(ctx, fin); err != nil || out != FinanceItemUpdated {
		t.Fatalf("apply: %s %v", out, err)
	}
	if conv, err = s.ConvertToBase(ctx, f.item.ID, 3, "bag", uom.Purchase); err != nil || conv.BaseQty != 180 {
		t.Fatalf("bag for purchase: %+v %v", conv, err)
	}
	if _, err = s.ConvertToBase(ctx, f.item.ID, 1, "bag", uom.Production); err == nil {
		t.Error("bag is not a production unit; expected a refusal")
	}
	// Items with listed units never fall back to 1:1.
	if _, err = s.ConvertToBase(ctx, f.item.ID, 1, "crate", uom.Issue); err == nil {
		t.Error("expected an unknown unit to be refused")
	}
}

func TestStrictRefusesUnknownLabelDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	if _, err := s.ConvertToBase(ctx, f.item.ID, 1, "crate", uom.Issue); err != nil {
		t.Fatalf("lenient default should accept: %v", err)
	}
	s.SetUOMStrict(true)
	if _, err := s.ConvertToBase(ctx, f.item.ID, 1, "crate", uom.Issue); err == nil {
		t.Fatal("strict should refuse an unknown label")
	}
}

func TestFinanceUnitsAppliedAndAbsentDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	if _, err := s.UpsertItemUOM(ctx, f.item.ID, ItemUOMInput{UOM: "sack", Factor: 50}); err != nil {
		t.Fatal(err)
	}
	fin := finitems.Item{ID: uuid.NewString(), Code: f.item.SKU, Name: f.item.Name, Status: finitems.StatusActive}

	// An event with no units key (old finance) leaves local units alone.
	if _, err := s.ApplyFinanceItem(ctx, fin); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ListItemUOMs(ctx, f.item.ID)
	if len(got) != 1 || got[0].UOM != "sack" {
		t.Fatalf("units must be untouched: %+v", got)
	}

	// With units, the list is replaced: sack goes, bag and drum come, the base
	// unit and an unsized unit are not stored, one default per purpose.
	fin.Units = []finitems.Unit{
		{Code: "bag", Factor: 60, Purposes: []string{"purchase", "issue"}, Defaults: []string{"purchase", "issue"}},
		{Code: "drum", Factor: 200, Defaults: []string{"purchase"}},
		{Code: "kg", Factor: 1},
		{Code: "pallet", Factor: 0},
	}
	if out, err := s.ApplyFinanceItem(ctx, fin); err != nil || out != FinanceItemUpdated {
		t.Fatalf("apply: %s %v", out, err)
	}
	got, _ = s.ListItemUOMs(ctx, f.item.ID)
	if len(got) != 2 || got[0].UOM != "bag" || got[1].UOM != "drum" {
		t.Fatalf("replaced units: %+v", got)
	}
	if !got[0].IsPurchaseDefault || !got[0].IsIssueDefault || got[1].IsPurchaseDefault || len(got[0].Purposes) != 2 {
		t.Fatalf("defaults/purposes: %+v", got)
	}

	// Same event again changes nothing; an empty list clears.
	if out, err := s.ApplyFinanceItem(ctx, fin); err != nil || out != FinanceItemUnchanged {
		t.Fatalf("replay: %s %v", out, err)
	}
	fin.Units = []finitems.Unit{}
	if _, err := s.ApplyFinanceItem(ctx, fin); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListItemUOMs(ctx, f.item.ID); len(got) != 0 {
		t.Fatalf("empty list should clear: %+v", got)
	}
}

func TestProductionLinesConvertDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 1000, 10)
	if _, err := s.UpsertItemUOM(ctx, f.item.ID, ItemUOMInput{UOM: "bag", Factor: 60}); err != nil {
		t.Fatal(err)
	}
	batch := "B-" + f.suffix
	line := func(qty float64, unit string) ProductionConsumeInput {
		return ProductionConsumeInput{BatchBusinessID: batch, FacilityCode: f.facility.Code,
			Lines: []ProductionConsumeLine{{ItemID: f.item.ID, Qty: qty, UOM: unit, BinCode: f.bulkBin.Code}}}
	}
	// 2 bags = 120 kg; no unit = the base unit; 500 g = 0.5 kg.
	for _, c := range []struct {
		qty  float64
		unit string
		want float64
	}{{2, "bag", 120}, {30, "", 30}, {500, "g", 0.5}} {
		if _, err := s.ProductionConsume(ctx, line(c.qty, c.unit)); err != nil {
			t.Fatalf("%v %q: %v", c.qty, c.unit, err)
		}
	}
	left, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code)
	if left != 1000-120-30-0.5 {
		t.Fatalf("stock left %v", left)
	}
	if _, err := s.ProductionConsume(ctx, line(1, "crate")); err == nil {
		t.Error("an unknown unit on an item with listed units must be refused")
	}

	// Output: 1 bag of the item = 60 kg into the bin.
	out := ProductionOutputInput{BatchBusinessID: batch, SKU: f.item.SKU, ItemID: f.item.ID, Qty: 1, UOM: "bag",
		BinCode: f.bulkBin.Code, FacilityCode: f.facility.Code}
	if _, err := s.ProductionOutput(ctx, out); err != nil {
		t.Fatal(err)
	}
	after, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code)
	if after != left+60 {
		t.Fatalf("output should add 60 kg: %v -> %v", left, after)
	}
}
