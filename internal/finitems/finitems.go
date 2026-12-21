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
	// EventBaseUnitChanged is finance's "change base unit" action. It is NOT
	// applied like the three above: it rescales quantities (ApplyBaseUnitChange).
	EventBaseUnitChanged = "finance.stock_item.base_unit_changed"
)

// IsEvent reports whether eventType is one of finance's item events.
func IsEvent(eventType string) bool {
	switch eventType {
	case EventCreated, EventUpdated, EventStatusChanged:
		return true
	}
	return false
}

// BaseUnitChange is a finance.stock_item.base_unit_changed event: the item
// (with its new base unit and new alternate units) and how to rescale.
type BaseUnitChange struct {
	Item      Item
	ChangeID  string
	OldUOM    string
	NewUOM    string
	OldPerNew float64 // old base units in one new base unit (prices × this)
	QtyFactor float64 // 1 / OldPerNew (quantities × this)
	ChangedAt string
	ChangedBy string
	Reason    string
}

// ErrBadChange marks a base_unit_changed event that cannot be applied.
var ErrBadChange = errors.New("finance base unit change is incomplete")

// ChangeFromMap reads a base_unit_changed event's data. qty_factor is taken
// from old_per_new when absent; both must be above zero.
func ChangeFromMap(m map[string]any) (BaseUnitChange, error) {
	it, err := FromMap(m)
	if err != nil {
		return BaseUnitChange{}, err
	}
	s := func(k string) string {
		v, _ := m[k].(string)
		return strings.TrimSpace(v)
	}
	c := BaseUnitChange{Item: it, ChangeID: s("change_id"), OldUOM: s("old_uom"), NewUOM: s("new_uom"),
		ChangedAt: s("changed_at"), ChangedBy: s("changed_by"), Reason: s("reason")}
	c.OldPerNew, _ = m["old_per_new"].(float64)
	c.QtyFactor, _ = m["qty_factor"].(float64)
	if c.QtyFactor <= 0 && c.OldPerNew > 0 {
		c.QtyFactor = 1 / c.OldPerNew
	}
	if c.OldPerNew <= 0 && c.QtyFactor > 0 {
		c.OldPerNew = 1 / c.QtyFactor
	}
	if c.NewUOM == "" {
		c.NewUOM = it.UOM
	}
	if c.ChangeID == "" || c.OldUOM == "" || c.NewUOM == "" || c.OldPerNew <= 0 || c.QtyFactor <= 0 {
		return c, ErrBadChange
	}
	return c, nil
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
	// Units is finance's list of the item's units besides its base unit. nil
	// means the event had no "units" key (an older finance): leave the item's
	// local units alone. An empty, non-nil list means finance has none.
	Units []Unit
}

// Unit is one unit of an item as finance lists it: how many base units one of
// it holds, which purposes it may be used for (none = all) and which it is the
// default for.
type Unit struct {
	Code     string
	Factor   float64
	Purposes []string
	Defaults []string
}

var unitPurposes = map[string]bool{"purchase": true, "sales": true, "issue": true, "production": true}

// unitsFromAny reads the event's "units" array. ok is false when the key is
// absent or not a list. Entries with no code are dropped; unknown purposes are
// ignored, so a newer finance cannot break an older warehouse.
func unitsFromAny(v any) ([]Unit, bool) {
	list, isList := v.([]any)
	if !isList {
		return nil, false
	}
	strs := func(x any) []string {
		var out []string
		arr, _ := x.([]any)
		for _, e := range arr {
			s, _ := e.(string)
			s = strings.ToLower(strings.TrimSpace(s))
			if unitPurposes[s] {
				out = append(out, s)
			}
		}
		return out
	}
	out := []Unit{}
	for _, e := range list {
		m, _ := e.(map[string]any)
		code, _ := m["code"].(string)
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		f, _ := m["factor"].(float64)
		out = append(out, Unit{Code: code, Factor: f, Purposes: strs(m["purposes"]), Defaults: strs(m["defaults"])})
	}
	return out, true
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
	if u, ok := unitsFromAny(m["units"]); ok {
		it.Units = u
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

// UnitsFollowFinance is the message for a local change to an item's units
// while warehouse follows finance's item master.
const UnitsFollowFinance = "Finance owns the units of stock items; change them in Finance."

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
