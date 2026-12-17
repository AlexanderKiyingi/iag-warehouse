package handlers

import "testing"

func TestNewStockCategory(t *testing.T) {
	c, msg := newStockCategory("", " Fleet spare parts ", "spare_part", "sku", " Fleet ", 5)
	if msg != "" || c.Code != "FLEET-SPARE-PARTS" || c.Name != "Fleet spare parts" || c.Department != "Fleet" || c.SortOrder != 5 {
		t.Errorf("built from name: %+v %q", c, msg)
	}
	c, msg = newStockCategory("tools-x", "Tools", "equipment", "serial", "", 0)
	if msg != "" || c.Code != "TOOLS-X" {
		t.Errorf("typed code: %+v %q", c, msg)
	}
	for _, tc := range []struct{ code, name, mc, tm string }{
		{"", "", "spare_part", "sku"},
		{"", "X", "parts", "sku"},
		{"", "X", "spare_part", "each"},
		{"", "!!!", "spare_part", "sku"},
		{"A B", "X", "spare_part", "sku"},
	} {
		if _, msg := newStockCategory(tc.code, tc.name, tc.mc, tc.tm, "", 0); msg == "" {
			t.Errorf("accepted %+v", tc)
		}
	}
}
