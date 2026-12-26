package lowstock

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/store"
)

func TestEventDataOmitsUnsetMax(t *testing.T) {
	item := store.LowStockItem{ItemID: uuid.New(), SKU: "SKU-1", Qty: 4, MinQty: 10, ReorderQty: 6,
		Department: "Fleet", StockDepartment: "Production", BinCode: "B-1"}
	data := EventData(item)
	if _, ok := data["max_qty"]; ok {
		t.Fatalf("max_qty sent with no maximum set: %v", data["max_qty"])
	}
	if data["stock_department"] != "Production" || data["department"] != "Fleet" {
		t.Fatalf("departments: stock=%v charged=%v", data["stock_department"], data["department"])
	}
	if data["bin_code"] != "B-1" || data["qty"] != 4.0 || data["reorder_qty"] != 6.0 {
		t.Fatalf("payload: %v", data)
	}

	maxQ := 50.0
	item.MaxQty = &maxQ
	if got := EventData(item)["max_qty"]; got != 50.0 {
		t.Fatalf("max_qty = %v, want 50", got)
	}
}

func TestEventDataGeneralPoolIsEmptyString(t *testing.T) {
	data := EventData(store.LowStockItem{SKU: "SKU-1"})
	if v, ok := data["stock_department"]; !ok || v != "" {
		t.Fatalf("stock_department = %v (present %v), want \"\"", v, ok)
	}
	if data["bin_code"] != "" {
		t.Fatalf("bin_code = %v, want \"\" for an item with no stock", data["bin_code"])
	}
}

func TestAlertDedupeKeyIncludesDepartment(t *testing.T) {
	general := AlertDedupeKey(store.LowStockItem{SKU: "SKU-1"})
	if general != "warehouse-lowstock-SKU-1" {
		t.Fatalf("General pool key changed: %q", general)
	}
	a := AlertDedupeKey(store.LowStockItem{SKU: "SKU-1", StockDepartment: "Fleet"})
	b := AlertDedupeKey(store.LowStockItem{SKU: "SKU-1", StockDepartment: " fleet "})
	c := AlertDedupeKey(store.LowStockItem{SKU: "SKU-1", StockDepartment: "Production"})
	if a != b {
		t.Fatalf("same department, different keys: %q vs %q", a, b)
	}
	if a == general || a == c {
		t.Fatalf("departments share a key: general=%q fleet=%q production=%q", general, a, c)
	}
}

func TestAlertBody(t *testing.T) {
	body := AlertBody(store.LowStockItem{SKU: "SKU-1", Qty: 0, MinQty: 5})
	if !strings.Contains(body, "General stock") || !strings.Contains(body, "across all bins") || strings.Contains(body, "in bin") {
		t.Fatalf("body: %q", body)
	}
	body = AlertBody(store.LowStockItem{SKU: "SKU-1", Qty: 2, MinQty: 5, StockDepartment: "Fleet", BinCode: "B-7"})
	if !strings.Contains(body, "Fleet stock") || !strings.Contains(body, "bin B-7") {
		t.Fatalf("body: %q", body)
	}
}

func TestEventDataCarriesSiteFields(t *testing.T) {
	general := EventData(store.LowStockItem{SKU: "SKU-1"})
	for _, k := range []string{"facility_code", "facility_name", "facility_department"} {
		if v, ok := general[k]; !ok || v != "" {
			t.Fatalf("%s = %v (present %v), want \"\" for the central pool", k, v, ok)
		}
	}
	item := store.LowStockItem{SKU: "SKU-1", Department: "CONSTRUCTION", StockDepartment: "CONSTRUCTION",
		FacilityCode: "SITE-A", FacilityName: "Site A", FacilityDepartment: "CONSTRUCTION", BinCode: "B-1"}
	data := EventData(item)
	if data["facility_code"] != "SITE-A" || data["facility_name"] != "Site A" || data["facility_department"] != "CONSTRUCTION" {
		t.Fatalf("site fields: %v", data)
	}
	if got := AlertDedupeKey(item); got != "warehouse-lowstock-SKU-1-dept-construction-site-site-a" {
		t.Fatalf("site alert key = %q", got)
	}
	if got := AlertDedupeKey(store.LowStockItem{SKU: "SKU-1", StockDepartment: "CONSTRUCTION"}); got != "warehouse-lowstock-SKU-1-dept-construction" {
		t.Fatalf("central key changed: %q", got)
	}
	if body := AlertBody(item); !strings.Contains(body, "SITE-A") {
		t.Fatalf("body: %q", body)
	}
}
