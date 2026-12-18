package events

import (
	"iag-warehouse/backend/internal/models"
)

// TypeItemUpserted is published whenever a stock item is created, edited or
// changes status. Warehouse owns the stock-item list (spare parts, raw
// materials, tools, consumables); procurement and fleet keep their own rows
// for purchasing and vehicle data but take the item's identity from this
// event: item_id is the link, sku/name/uom follow the warehouse.
//
// The event carries the whole item, not a diff, so a consumer can apply it
// with an upsert and needs no ordering beyond the per-item key (the item id).
// POST /api/v1/admin/items/republish sends one for every item, for a backfill.
const TypeItemUpserted = "warehouse.item.upserted"

// ItemUpsertedData is the payload of warehouse.item.upserted.
func ItemUpsertedData(item models.Item) map[string]any {
	data := map[string]any{
		"item_id":        item.ID.String(),
		"sku":            item.SKU,
		"name":           item.Name,
		"uom":            item.UOM,
		"material_class": item.MaterialClass,
		"tracking_mode":  item.TrackingMode,
		"department":     item.Department,
		"category":       item.Category,
		"category_name":  item.CategoryName,
		"status":         item.Status,
		"min_qty":        item.MinQty,
		"updated_at":     item.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	}
	if item.MaxQty != nil {
		data["max_qty"] = *item.MaxQty
	}
	return data
}
