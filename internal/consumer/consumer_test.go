package consumer

import (
	"context"
	"errors"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
)

func TestUniqueTopics(t *testing.T) {
	got := uniqueTopics("iag.commercial", "", "iag.commercial", "iag.production")
	if len(got) != 2 || got[0] != "iag.commercial" || got[1] != "iag.production" {
		t.Fatalf("uniqueTopics: got %v", got)
	}
}

func TestStrField(t *testing.T) {
	data := map[string]any{"grn_id": "GRN-1", "qty": 12}
	if v, ok := strField(data, "grn_id"); !ok || v != "GRN-1" {
		t.Fatalf("grn_id: got %q ok=%v", v, ok)
	}
	if _, ok := strField(data, "missing"); ok {
		t.Fatal("expected missing key to be absent")
	}
}

func TestNumField(t *testing.T) {
	data := map[string]any{"qty": float64(42.5), "n": 3}
	if numField(data, "qty") != 42.5 {
		t.Fatal("qty")
	}
	if numField(data, "n") != 3 {
		t.Fatal("n")
	}
}

func TestDispatchOrderRefs(t *testing.T) {
	cases := []struct {
		name string
		data map[string]any
		want []string
	}{
		{"list from DMS", map[string]any{"dispatch_id": "D1", "order_refs": []any{"O1", " O2 ", "", "O1"}}, []string{"O1", "O2"}},
		{"order_ids list", map[string]any{"order_ids": []string{"O3"}}, []string{"O3"}},
		{"single order_ref", map[string]any{"order_ref": "O4"}, []string{"O4"}},
		{"single order_id", map[string]any{"order_id": "O5"}, []string{"O5"}},
		{"old DMS payload", map[string]any{"id": "D2", "truckId": "T1"}, nil},
		// logistics.shipment.dispatched, as decoded from JSON.
		{"logistics shipment", map[string]any{"dispatch_id": "SHP-000123", "shipment_id": "s1", "order_refs": []any{"SO-2026-001"}}, []string{"SO-2026-001"}},
		{"logistics shipment, no order", map[string]any{"dispatch_id": "SHP-000124", "order_refs": []any{}}, nil},
	}
	for _, tc := range cases {
		got := dispatchOrderRefs(tc.data)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
			}
		}
	}
}

func TestDepartmentEventWithoutCodeIsPermanent(t *testing.T) {
	c := &Consumer{}
	err := c.dispatch(context.Background(), "erp.department.updated", map[string]any{"name": "No code"})
	var perm *platformevents.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("an HR department event with no code must go to the DLQ, got %v", err)
	}
}

func TestHRTopicIsConsumedOnceWhenSharedWithOperations(t *testing.T) {
	got := uniqueTopics("iag.commercial", "iag.production", "iag.quality", "iag.operations", "iag.supply-chain", "iag.operations")
	if len(got) != 5 {
		t.Fatalf("got %v", got)
	}
}
