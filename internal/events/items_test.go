package events

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

func TestItemUpsertedData(t *testing.T) {
	id := uuid.New()
	max := 40.0
	item := models.Item{
		ID: id, SKU: "FLT-OIL-15W40", Name: "Engine oil 15W-40", UOM: "l",
		MaterialClass: models.MaterialConsumable, TrackingMode: models.TrackingBulk,
		Department: "Fleet", Category: "FLEET-SPARE", CategoryName: "Fleet spare parts",
		Status: "active", MinQty: 10, MaxQty: &max,
		UpdatedAt: time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC),
	}
	got := ItemUpsertedData(item)
	want := map[string]any{
		"item_id": id.String(), "sku": "FLT-OIL-15W40", "name": "Engine oil 15W-40", "uom": "l",
		"material_class": models.MaterialConsumable, "tracking_mode": models.TrackingBulk,
		"department": "Fleet", "category": "FLEET-SPARE", "category_name": "Fleet spare parts",
		"status": "active", "min_qty": 10.0, "max_qty": 40.0,
		"updated_at": "2026-12-18T09:30:00.000Z",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %#v, want %#v", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("payload has %d keys, want %d: %v", len(got), len(want), got)
	}

	item.MaxQty = nil
	if _, ok := ItemUpsertedData(item)["max_qty"]; ok {
		t.Error("max_qty sent for an item with no maximum")
	}
}
