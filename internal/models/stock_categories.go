package models

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// StockCategory is one row of wh_stock_categories (migration 042): a stock
// type such as "Fleet spare parts", with the defaults a new item in it takes.
// MaterialClass stays one of the five classes, which costing and putaway key on.
type StockCategory struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	MaterialClass string `json:"material_class"`
	TrackingMode  string `json:"tracking_mode"`
	Department    string `json:"department"`
	Active        bool   `json:"active"`
	SortOrder     int    `json:"sort_order"`
	// FixedAsset marks items that are received as assets, one tag each, when a
	// unit costs at least FixedAssetMinCost in base currency (migration 056).
	FixedAsset        bool      `json:"fixed_asset"`
	FixedAssetMinCost float64   `json:"fixed_asset_min_cost"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// CategoryCodeFromName builds a category code from its name: upper case, runs
// of anything that is not a letter or digit become one "-", and the result is
// trimmed to 40 characters. "Fleet spare parts" -> "FLEET-SPARE-PARTS". It
// returns "" when the name has no letters or digits at all.
func CategoryCodeFromName(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToUpper(strings.TrimSpace(name)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	code := strings.TrimRight(b.String(), "-")
	if len(code) > MaxCategoryCodeLen {
		code = strings.TrimRight(code[:MaxCategoryCodeLen], "-")
	}
	return code
}

// MaxCategoryCodeLen bounds a category code, typed or built.
const MaxCategoryCodeLen = 40

// NormalizeCategoryCode upper-cases a typed code and reports whether it is
// well formed: letters, digits, "-" and "_", starting with a letter or digit.
func NormalizeCategoryCode(code string) (string, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" || len(code) > MaxCategoryCodeLen {
		return code, false
	}
	for i, r := range code {
		alnum := (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !alnum && (i == 0 || (r != '-' && r != '_')) {
			return code, false
		}
	}
	return code, true
}

// ApplyCategoryDefaults fills an item's empty material class, tracking mode
// and department from its category. A value the caller sent is kept.
func ApplyCategoryDefaults(materialClass, trackingMode, department *string, cat StockCategory) {
	if strings.TrimSpace(*materialClass) == "" {
		*materialClass = cat.MaterialClass
	}
	if strings.TrimSpace(*trackingMode) == "" {
		*trackingMode = cat.TrackingMode
	}
	if strings.TrimSpace(*department) == "" {
		*department = cat.Department
	}
}

// Site types allowed on wh_facilities.site_type. The last four arrived with
// migration 042.
var SiteTypes = []string{
	"mill", "fg_warehouse", "workshop", "yard",
	"general_store", "construction_store", "fleet_store", "maintenance_store",
}

func ValidSiteType(s string) bool {
	for _, v := range SiteTypes {
		if v == s {
			return true
		}
	}
	return false
}

// Rack states. A retired rack takes no new bins.
const (
	RackActive  = "active"
	RackRetired = "retired"
)

var RackStatuses = []string{RackActive, RackRetired}

func ValidRackStatus(s string) bool {
	return s == RackActive || s == RackRetired
}

// Rack is one row of wh_racks: site -> zone -> rack -> bin.
type Rack struct {
	ID        uuid.UUID      `json:"id"`
	ZoneID    uuid.UUID      `json:"zone_id"`
	ZoneCode  string         `json:"zone_code"`
	Code      string         `json:"code"`
	Name      string         `json:"name"`
	Status    string         `json:"status"`
	Attrs     map[string]any `json:"attrs,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// BinAddress is "FAC / ZONE / RACK / BIN". An empty part (no rack) is left out.
func BinAddress(facilityCode, zoneCode, rackCode, binCode string) string {
	parts := make([]string, 0, 4)
	for _, p := range []string{facilityCode, zoneCode, rackCode, binCode} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " / ")
}
