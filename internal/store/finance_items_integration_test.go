package store

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/finitems"
	"iag-warehouse/backend/internal/models"
)

func whItemBySKU(t *testing.T, s *Store, sku string) (models.Item, string) {
	t.Helper()
	ctx := t.Context()
	it, err := s.GetItemBySKU(ctx, sku)
	if err != nil {
		t.Fatalf("item %s: %v", sku, err)
	}
	var link *string
	if err := s.pool.QueryRow(ctx, `SELECT finance_item_id FROM wh_items WHERE id = $1`, it.ID).Scan(&link); err != nil {
		t.Fatal(err)
	}
	if link == nil {
		return it, ""
	}
	return it, *link
}

func TestApplyFinanceItemDB(t *testing.T) {
	s, ctx := testPool(t)
	suffix := strings.ToUpper(uuid.NewString()[:8])

	// A new finance item: created with tracking and class from its category.
	fin := finitems.Item{ID: uuid.NewString(), Code: "FI-" + suffix, Name: "Brake pad", UOM: "pcs",
		Category: "FLEET-SPARE", Status: finitems.StatusActive}
	out, err := s.ApplyFinanceItem(ctx, fin)
	if err != nil || out != FinanceItemCreated {
		t.Fatalf("create: %s %v", out, err)
	}
	it, link := whItemBySKU(t, s, fin.Code)
	if link != fin.ID || it.MaterialClass != models.MaterialSparePart || it.TrackingMode != models.TrackingSKU ||
		it.Category != "FLEET-SPARE" || it.Status != models.ItemStatusActive || it.UOM != "pcs" {
		t.Fatalf("created item: %+v link %q", it, link)
	}

	// Same event again: nothing written.
	if out, err = s.ApplyFinanceItem(ctx, fin); err != nil || out != FinanceItemUnchanged {
		t.Fatalf("replay: %s %v", out, err)
	}

	// Warehouse holds the item; finance renames it: the name follows, the hold stays.
	if _, err := s.SetItemStatus(ctx, it.ID, models.ItemStatusBlocked); err != nil {
		t.Fatal(err)
	}
	fin.Name = "Brake pad, front"
	if out, err = s.ApplyFinanceItem(ctx, fin); err != nil || out != FinanceItemUpdated {
		t.Fatalf("rename: %s %v", out, err)
	}
	it, _ = whItemBySKU(t, s, fin.Code)
	if it.Name != "Brake pad, front" || it.Status != models.ItemStatusBlocked {
		t.Fatalf("rename/hold: %+v", it)
	}

	// Finance retires it.
	fin.Status = finitems.StatusRetired
	if _, err = s.ApplyFinanceItem(ctx, fin); err != nil {
		t.Fatal(err)
	}
	if it, _ = whItemBySKU(t, s, fin.Code); it.Status != models.ItemStatusObsolete {
		t.Fatalf("retire: %s", it.Status)
	}

	// An existing warehouse item with the same SKU in another case is linked,
	// not duplicated; its tracking and min stay warehouse's.
	f := newFixture(t, s, ctx)
	existing := finitems.Item{ID: uuid.NewString(), Code: strings.ToLower(f.item.SKU), Name: "From finance",
		UOM: "", Class: "", Category: "NOT-A-CATEGORY", Status: finitems.StatusActive}
	if out, err = s.ApplyFinanceItem(ctx, existing); err != nil || out != FinanceItemUpdated {
		t.Fatalf("link existing: %s %v", out, err)
	}
	linked, l := whItemBySKU(t, s, f.item.SKU)
	if l != existing.ID || linked.Name != "From finance" || linked.UOM != f.item.UOM ||
		linked.MaterialClass != f.item.MaterialClass || linked.TrackingMode != f.item.TrackingMode || linked.Category != f.item.Category {
		t.Fatalf("linked item: %+v (was %+v)", linked, f.item)
	}

	// A different finance item on that SKU is left alone.
	other := existing
	other.ID = uuid.NewString()
	if out, err = s.ApplyFinanceItem(ctx, other); err != nil || out != FinanceItemSkipped {
		t.Fatalf("linked elsewhere: %s %v", out, err)
	}

	// Unclassified with no category, and retired-but-unknown: not created.
	for _, fi := range []finitems.Item{
		{ID: uuid.NewString(), Code: "UC-" + suffix, Name: "Unclassified", Status: finitems.StatusDraft},
		{ID: uuid.NewString(), Code: "RT-" + suffix, Name: "Gone", Class: "consumable", Status: finitems.StatusRetired},
	} {
		if out, err = s.ApplyFinanceItem(ctx, fi); err != nil || out != FinanceItemSkipped {
			t.Fatalf("%s: %s %v", fi.Code, out, err)
		}
		if _, err := s.GetItemBySKU(ctx, fi.Code); err == nil {
			t.Fatalf("%s should not exist", fi.Code)
		}
	}
}
