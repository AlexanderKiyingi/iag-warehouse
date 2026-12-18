package hrdept

import (
	"errors"
	"testing"
	"time"
)

func TestParseListItemsEnvelope(t *testing.T) {
	// The shape iag-erp's ListDepartments answers with.
	body := []byte(`{"items":[
		{"id":"7d0c","code":"flt","name":"Fleet","plant_code":null,"active":true,"attrs":{},"created_at":"2026-01-01T00:00:00Z"},
		{"code":" MNT ","name":" Maintenance ","active":false,"parent_code":"ops","updated_at":"2026-12-18T10:00:00Z"},
		{"name":"No code"},
		{"code":"FLT","name":"Fleet & Transport","active":true}
	]}`)
	got, err := ParseList(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d departments, want 2 (no-code skipped, duplicate code kept once): %+v", len(got), got)
	}
	if got[0].Code != "FLT" || got[0].Name != "Fleet & Transport" || !got[0].Active {
		t.Errorf("duplicate code should keep its last entry: %+v", got[0])
	}
	m := got[1]
	if m.Code != "MNT" || m.Name != "Maintenance" || m.Active || m.ParentCode != "OPS" {
		t.Errorf("trimmed/upper-cased fields: %+v", m)
	}
	if m.UpdatedAt == nil || !m.UpdatedAt.Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("updated_at: %v", m.UpdatedAt)
	}
}

func TestParseListOtherShapes(t *testing.T) {
	for _, body := range []string{
		`[{"code":"QC","name":"Quality"}]`,
		`{"data":[{"code":"QC","name":"Quality"}]}`,
	} {
		got, err := ParseList([]byte(body))
		if err != nil || len(got) != 1 || got[0].Code != "QC" || !got[0].Active {
			t.Errorf("%s: %+v %v", body, got, err)
		}
	}
	if _, err := ParseList([]byte(`{"error":"forbidden"}`)); err == nil {
		t.Error("a body with no list must be an error, not an empty list (an empty list would deactivate nothing, but must not look like success)")
	}
	if _, err := ParseList([]byte(`not json`)); err == nil {
		t.Error("garbage must be an error")
	}
	got, err := ParseList([]byte(`{"items":[]}`))
	if err != nil || len(got) != 0 {
		t.Errorf("empty items: %+v %v", got, err)
	}
}

func TestFromEvent(t *testing.T) {
	d, err := FromEvent(EventCreated, map[string]any{"code": "fin", "name": "Finance"})
	if err != nil || d.Code != "FIN" || d.Name != "Finance" || !d.Active {
		t.Fatalf("created: %+v %v", d, err)
	}
	d, err = FromEvent(EventDeactivated, map[string]any{"code": "FIN", "name": "Finance", "active": true})
	if err != nil || d.Active {
		t.Fatalf("deactivated must be inactive whatever data says: %+v %v", d, err)
	}
	d, err = FromEvent(EventReactivated, map[string]any{"code": "FIN", "active": false})
	if err != nil || !d.Active || d.Name != "FIN" {
		t.Fatalf("reactivated must be active; name defaults to the code: %+v %v", d, err)
	}
	d, err = FromEvent(EventUpdated, map[string]any{"code": "FIN", "name": "Finance", "active": false})
	if err != nil || d.Active {
		t.Fatalf("updated keeps the data's active: %+v %v", d, err)
	}
	if _, err := FromEvent(EventUpdated, map[string]any{"name": "No code"}); !errors.Is(err, ErrNoCode) {
		t.Fatalf("missing code: %v", err)
	}
}

func TestIsEvent(t *testing.T) {
	for _, e := range []string{EventCreated, EventUpdated, EventDeactivated, EventReactivated} {
		if !IsEvent(e) {
			t.Errorf("%s", e)
		}
	}
	if IsEvent("erp.employee.created") {
		t.Error("employee events are not department events")
	}
}
