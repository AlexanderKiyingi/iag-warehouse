package consumer

import (
	"context"
	"errors"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
	"github.com/alvor-technologies/iag-platform-go/uom"
)

func TestFinanceUnitEventAppliesUnit(t *testing.T) {
	t.Cleanup(func() { uom.Apply(nil, nil) })
	uom.Apply(nil, nil)
	c := New(Config{}, nil) // no store: a unit event must not touch it
	data := map[string]any{"code": "xlb", "name": "Test pound", "symbol": "xlb", "family": "mass", "to_ref": 0.45359237, "decimals": float64(3), "active": true}
	for _, typ := range []string{"finance.unit.created", "finance.unit.updated"} {
		if err := c.dispatch(context.Background(), typ, data); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
	u, ok := uom.Default().Lookup("xlb")
	if !ok || u.Family != uom.Mass || u.ToRef != 0.45359237 {
		t.Fatalf("unit not applied: %+v ok=%v", u, ok)
	}
	// Retired keeps converting old records.
	data["active"] = false
	if err := c.dispatch(context.Background(), "finance.unit.retired", data); err != nil {
		t.Fatal(err)
	}
	if u, ok := uom.Default().Lookup("xlb"); !ok || u.Active {
		t.Fatalf("retired unit: %+v ok=%v", u, ok)
	}
}

func TestFinanceUnitEventWithoutFamilyIsPermanent(t *testing.T) {
	c := New(Config{}, nil)
	err := c.dispatch(context.Background(), "finance.unit.created", map[string]any{"code": "zz"})
	var perm *platformevents.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("want a permanent error, got %v", err)
	}
}
