// Package finitems reads finance's stock item master events. Finance owns
// every stock item (user decision 2026-12-18): code (the SKU), name, unit,
// class, category and whether the item is in use. Warehouse follows those
// through finance.stock_item.* (topic iag.finance) and keeps only what is
// about storage: tracking, min/max, department, bins and the handling holds
// restricted and blocked. See gap 3 in
// docs/planning/FINANCE_PROCUREMENT_FLEET_INVENTORY_GAPS_PLAN.md (monorepo).
//
// Nothing here touches the database, so the rules are unit-tested directly.
package finitems

import (
	"errors"
	"strings"

	"iag-warehouse/backend/internal/models"
)

// Finance's item events. The key is the item code, so one item's events
// arrive in order.
const (
	EventCreated       = "finance.stock_item.created"
	EventUpdated       = "finance.stock_item.updated"
	EventStatusChanged = "finance.stock_item.status_changed"
)

// IsEvent reports whether eventType is one of finance's item events.
func IsEvent(eventType string) bool {
	switch eventType {
	case EventCreated, EventUpdated, EventStatusChanged:
		return true
	}
	return false
}

// Finance's lifecycle statuses.
const (
	StatusDraft   = "draft"
	StatusActive  = "active"
	StatusRetired = "retired"
)

// Item is one finance stock item as the events carry it.
type Item struct {
	ID       string // finance's id: the link warehouse stores
	Code     string // the SKU
	Name     string
	UOM      string // may be blank on old finance records
	Class    string // "" when finance has not classified it yet
	Category string // upper case; "" when not set
	Status   string // draft | active | retired
}

// ErrNoID and ErrNoCode mark an event that cannot be applied.
var (
	ErrNoID   = errors.New("finance stock item has no id")
	ErrNoCode = errors.New("finance stock item has no code")
)

// FromMap reads an item from an event's data.
func FromMap(m map[string]any) (Item, error) {
	s := func(k string) string {
		v, _ := m[k].(string)
		return strings.TrimSpace(v)
	}
	it := Item{
		ID:       s("id"),
		Code:     s("code"),
		Name:     s("name"),
		UOM:      s("uom"),
		Class:    strings.ToLower(s("material_class")),
		Category: strings.ToUpper(s("category_code")),
		Status:   strings.ToLower(s("status")),
	}
	if it.ID == "" {
		return it, ErrNoID
	}
	if it.Code == "" {
		return it, ErrNoCode
	}
	if it.Name == "" {
		it.Name = it.Code
	}
	if !validClass(it.Class) {
		it.Class = ""
	}
	return it, nil
}

func validClass(c string) bool {
	for _, v := range models.MaterialClasses {
		if v == c {
			return true
		}
	}
	return false
}

// StatusFor is the warehouse status an item should have, given finance's
// status and the warehouse's current one ("" for a new item).
//
// Finance decides whether an item exists for use (draft, active, retired);
// warehouse keeps its own handling holds. So: retired → obsolete; draft only
// keeps a new or draft item in draft; active brings a draft or obsolete item
// to active but leaves a restricted or blocked hold in place.
func StatusFor(financeStatus, current string) string {
	switch financeStatus {
	case StatusRetired:
		return models.ItemStatusObsolete
	case StatusDraft:
		if current == "" || current == models.ItemStatusDraft {
			return models.ItemStatusDraft
		}
		return current
	default: // active
		switch current {
		case models.ItemStatusRestricted, models.ItemStatusBlocked:
			return current
		}
		return models.ItemStatusActive
	}
}

// DefaultTracking is the tracking mode for a new item whose category gives
// none: lot for what is made or grown, serial for equipment, sku for spare
// parts, bulk otherwise.
func DefaultTracking(class string) string {
	switch class {
	case models.MaterialFinishedGood:
		return models.TrackingLot
	case models.MaterialEquipment:
		return models.TrackingSerial
	case models.MaterialSparePart:
		return models.TrackingSKU
	}
	return models.TrackingBulk
}

// FinanceOwned reports which of a PATCH /items/:id body's fields belong to
// finance once items are created there (ITEMS_CREATED_IN_FINANCE): the code,
// name, unit, class and category. Warehouse keeps tracking, min/max,
// department and attrs.
func FinanceOwned(sku, name, uom, class, category bool) []string {
	var out []string
	for _, f := range []struct {
		set  bool
		name string
	}{{sku, "sku"}, {name, "name"}, {uom, "uom"}, {class, "material_class"}, {category, "category"}} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

// StatusChangeAllowed reports whether warehouse may still make a status
// change once items are created in finance: only the handling holds
// (restricted, blocked) and lifting them back to active. Draft, active from
// draft or obsolete, and obsolete are finance's decisions.
func StatusChangeAllowed(current, target string) bool {
	switch target {
	case models.ItemStatusRestricted, models.ItemStatusBlocked:
		return current != models.ItemStatusDraft && current != models.ItemStatusObsolete
	case models.ItemStatusActive:
		return current == models.ItemStatusRestricted || current == models.ItemStatusBlocked
	}
	return false
}
