package models

import (
	"strings"
	"testing"
)

func TestCategoryCodeFromName(t *testing.T) {
	cases := map[string]string{
		"Fleet spare parts":                           "FLEET-SPARE-PARTS",
		"  Maintenance tools (fleet and production) ": "MAINTENANCE-TOOLS-FLEET-AND-PRODUCTION",
		"Consumables & packaging!!":                   "CONSUMABLES-PACKAGING",
		"--Raw--materials--":                          "RAW-MATERIALS",
		"Café 2":                                      "CAF-2",
		"!!!":                                         "",
		"":                                            "",
	}
	for in, want := range cases {
		if got := CategoryCodeFromName(in); got != want {
			t.Errorf("CategoryCodeFromName(%q) = %q, want %q", in, got, want)
		}
	}
	long := CategoryCodeFromName(strings.Repeat("abcdefghi ", 10))
	if len(long) > MaxCategoryCodeLen || strings.HasSuffix(long, "-") {
		t.Errorf("long name gave %q (len %d)", long, len(long))
	}
}

func TestNormalizeCategoryCode(t *testing.T) {
	good := map[string]string{"fleet-spare": "FLEET-SPARE", " ASSET ": "ASSET", "a_1": "A_1"}
	for in, want := range good {
		got, ok := NormalizeCategoryCode(in)
		if !ok || got != want {
			t.Errorf("NormalizeCategoryCode(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "-X", "A B", "A/B", strings.Repeat("A", MaxCategoryCodeLen+1)} {
		if _, ok := NormalizeCategoryCode(in); ok {
			t.Errorf("NormalizeCategoryCode(%q) accepted", in)
		}
	}
}

func TestApplyCategoryDefaults(t *testing.T) {
	cat := StockCategory{Code: "FLEET-SPARE", MaterialClass: MaterialSparePart, TrackingMode: TrackingSKU, Department: "Fleet"}

	mc, tm, dept := "", "", ""
	ApplyCategoryDefaults(&mc, &tm, &dept, cat)
	if mc != MaterialSparePart || tm != TrackingSKU || dept != "Fleet" {
		t.Errorf("empty fields not filled: %q %q %q", mc, tm, dept)
	}

	mc, tm, dept = MaterialEquipment, TrackingSerial, "Workshop"
	ApplyCategoryDefaults(&mc, &tm, &dept, cat)
	if mc != MaterialEquipment || tm != TrackingSerial || dept != "Workshop" {
		t.Errorf("sent fields overwritten: %q %q %q", mc, tm, dept)
	}

	mc, tm, dept = "  ", "", ""
	ApplyCategoryDefaults(&mc, &tm, &dept, StockCategory{MaterialClass: MaterialConsumable, TrackingMode: TrackingBulk})
	if mc != MaterialConsumable || tm != TrackingBulk || dept != "" {
		t.Errorf("blank class / empty category department: %q %q %q", mc, tm, dept)
	}
}

func TestBinAddress(t *testing.T) {
	if got := BinAddress("MILL1", "BULK", "R01", "B-01"); got != "MILL1 / BULK / R01 / B-01" {
		t.Errorf("with rack: %q", got)
	}
	if got := BinAddress("MILL1", "BULK", "", "B-01"); got != "MILL1 / BULK / B-01" {
		t.Errorf("without rack: %q", got)
	}
}

func TestSiteTypes(t *testing.T) {
	for _, s := range []string{"mill", "fg_warehouse", "workshop", "yard", "general_store", "construction_store", "fleet_store", "maintenance_store"} {
		if !ValidSiteType(s) {
			t.Errorf("%s rejected", s)
		}
	}
	for _, s := range []string{"", "store", "Mill"} {
		if ValidSiteType(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
