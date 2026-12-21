package finitems

import (
	"errors"
	"testing"

	"iag-warehouse/backend/internal/models"
)

func TestFromMap(t *testing.T) {
	it, err := FromMap(map[string]any{"id": " f1 ", "code": " RB-250 ", "name": "", "uom": "kg",
		"material_class": "Finished_Good", "category_code": "prod-out", "status": "Active", "list_price": "12"})
	if err != nil {
		t.Fatal(err)
	}
	if it.ID != "f1" || it.Code != "RB-250" || it.Name != "RB-250" || it.Class != "finished_good" || it.Category != "PROD-OUT" || it.Status != "active" {
		t.Fatalf("%+v", it)
	}
	if it, _ := FromMap(map[string]any{"id": "x", "code": "A", "material_class": nil}); it.Class != "" {
		t.Fatalf("null class must read blank: %+v", it)
	}
	if it, _ := FromMap(map[string]any{"id": "x", "code": "A", "material_class": "gadget"}); it.Class != "" {
		t.Fatalf("unknown class must read blank: %+v", it)
	}
	if _, err := FromMap(map[string]any{"code": "A"}); !errors.Is(err, ErrNoID) {
		t.Fatalf("no id: %v", err)
	}
	if _, err := FromMap(map[string]any{"id": "x"}); !errors.Is(err, ErrNoCode) {
		t.Fatalf("no code: %v", err)
	}
}

func TestStatusFor(t *testing.T) {
	d, a, r, o, b := models.ItemStatusDraft, models.ItemStatusActive, models.ItemStatusRestricted, models.ItemStatusObsolete, models.ItemStatusBlocked
	cases := []struct{ fin, cur, want string }{
		{StatusDraft, "", d},
		{StatusDraft, d, d},
		{StatusDraft, a, a}, // finance draft never takes an item in use out of use
		{StatusActive, "", a},
		{StatusActive, d, a},
		{StatusActive, o, a},
		{StatusActive, r, r}, // warehouse's holds stay
		{StatusActive, b, b},
		{StatusRetired, a, o},
		{StatusRetired, b, o},
	}
	for _, c := range cases {
		if got := StatusFor(c.fin, c.cur); got != c.want {
			t.Errorf("StatusFor(%s, %q) = %s, want %s", c.fin, c.cur, got, c.want)
		}
	}
}

func TestStatusChangeAllowed(t *testing.T) {
	d, a, r, o, b := models.ItemStatusDraft, models.ItemStatusActive, models.ItemStatusRestricted, models.ItemStatusObsolete, models.ItemStatusBlocked
	allowed := [][2]string{{a, r}, {a, b}, {r, b}, {b, r}, {r, a}, {b, a}}
	refused := [][2]string{{a, o}, {a, d}, {d, a}, {o, a}, {d, r}, {o, b}, {r, o}}
	for _, p := range allowed {
		if !StatusChangeAllowed(p[0], p[1]) {
			t.Errorf("%s → %s should be allowed", p[0], p[1])
		}
	}
	for _, p := range refused {
		if StatusChangeAllowed(p[0], p[1]) {
			t.Errorf("%s → %s should be refused", p[0], p[1])
		}
	}
}

func TestFinanceOwnedAndTracking(t *testing.T) {
	if got := FinanceOwned(false, true, false, true, false); len(got) != 2 || got[0] != "name" || got[1] != "material_class" {
		t.Fatalf("%v", got)
	}
	if got := FinanceOwned(false, false, false, false, false); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if DefaultTracking(models.MaterialSparePart) != models.TrackingSKU || DefaultTracking(models.MaterialConsumable) != models.TrackingBulk {
		t.Fatal("tracking defaults")
	}
}

func TestFromMapUnits(t *testing.T) {
	base := map[string]any{"id": "f1", "code": "A"}
	if it, _ := FromMap(base); it.Units != nil {
		t.Fatalf("an event with no units key must leave Units nil: %+v", it.Units)
	}
	base["units"] = []any{}
	if it, _ := FromMap(base); it.Units == nil || len(it.Units) != 0 {
		t.Fatalf("an empty list is finance saying none: %+v", it.Units)
	}
	base["units"] = []any{
		map[string]any{"code": "bag", "factor": 60.0, "purposes": []any{"purchase", "Issue", "bogus"}, "defaults": []any{"purchase"}},
		map[string]any{"code": " ", "factor": 1.0},
		map[string]any{"code": "sack", "factor": 50.0, "purposes": []any{}},
	}
	it, _ := FromMap(base)
	if len(it.Units) != 2 || it.Units[0].Code != "bag" || it.Units[0].Factor != 60 ||
		len(it.Units[0].Purposes) != 2 || it.Units[0].Purposes[1] != "issue" || it.Units[0].Defaults[0] != "purchase" ||
		len(it.Units[1].Purposes) != 0 {
		t.Fatalf("%+v", it.Units)
	}
}
