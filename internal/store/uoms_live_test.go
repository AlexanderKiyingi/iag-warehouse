package store

import (
	"testing"

	"github.com/alvor-technologies/iag-platform-go/uom"
)

// A unit Finance adds after start-up converts on a kg item with no redeploy:
// the store reads uom.Default() at use.
func TestAppliedUnitResolves(t *testing.T) {
	t.Cleanup(func() { uom.Apply(nil, nil) })
	uom.Apply(nil, nil)
	s := &Store{}
	item := uom.Item{Base: "kg"}
	if _, err := resolveUnit(s.uomCatalogue(), item, 10, "xlb", uom.Purchase, true); err == nil {
		t.Fatal("xlb should be refused before it is applied (strict)")
	}
	uom.Apply([]uom.Unit{{Code: "xlb", Name: "Test pound", Symbol: "xlb", Family: uom.Mass, ToRef: 0.45359237, Decimals: 3, Active: true}}, nil)
	r, err := resolveUnit(s.uomCatalogue(), item, 10, "xlb", uom.Purchase, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.BaseUOM != "kg" || r.BaseQty < 4.535 || r.BaseQty > 4.536 {
		t.Fatalf("10 xlb = %+v", r.UOMConversion)
	}
}
