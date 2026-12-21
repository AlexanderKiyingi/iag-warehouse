package store

import (
	"errors"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/uom"
)

func bagItem() uom.Item {
	return uom.Item{Base: "kg", Units: []uom.ItemUnit{
		{Code: "bag", Factor: 60, Purposes: []uom.Purpose{uom.Purchase, uom.Issue}, Defaults: []uom.Purpose{uom.Purchase}},
		{Code: "sack", Factor: 50},
	}}
}

func TestResolveUnit(t *testing.T) {
	cat := uom.Default()
	cases := []struct {
		name     string
		item     uom.Item
		qty      float64
		unit     string
		purpose  uom.Purpose
		strict   bool
		wantBase float64
		wantUnit string
		wantErr  bool
		lenient  bool
		deflt    bool
	}{
		{name: "no unit is base", item: bagItem(), qty: 5, unit: "", purpose: uom.Issue, wantBase: 5, wantUnit: "kg", deflt: true},
		{name: "listed unit", item: bagItem(), qty: 3, unit: "bag", purpose: uom.Purchase, wantBase: 180, wantUnit: "bag"},
		{name: "family unit g", item: bagItem(), qty: 500, unit: "g", purpose: uom.Issue, wantBase: 0.5, wantUnit: "g"},
		{name: "family unit t", item: bagItem(), qty: 2, unit: "t", purpose: uom.Purchase, wantBase: 2000, wantUnit: "t"},
		{name: "family unit on item with no listed units", item: uom.Item{Base: "kg"}, qty: 1, unit: "t", purpose: uom.Issue, wantBase: 1000, wantUnit: "t"},
		{name: "purpose refused", item: bagItem(), qty: 1, unit: "bag", purpose: uom.Production, wantErr: true},
		{name: "unlimited unit any purpose", item: bagItem(), qty: 1, unit: "sack", purpose: uom.Production, wantBase: 50, wantUnit: "sack"},
		{name: "unknown label, listed units: refused", item: bagItem(), qty: 1, unit: "crate", purpose: uom.Issue, wantErr: true},
		{name: "unknown label, none listed, lenient", item: uom.Item{Base: "kg"}, qty: 7, unit: "crate", purpose: uom.Issue, wantBase: 7, wantUnit: "crate", lenient: true},
		{name: "unknown label, none listed, strict", item: uom.Item{Base: "kg"}, qty: 7, unit: "crate", purpose: uom.Issue, strict: true, wantErr: true},
		{name: "wrong family, none listed, lenient", item: uom.Item{Base: "kg"}, qty: 2, unit: "L", purpose: uom.Issue, wantBase: 2, wantUnit: "L", lenient: true},
		{name: "wrong family, none listed, strict", item: uom.Item{Base: "kg"}, qty: 2, unit: "L", purpose: uom.Issue, strict: true, wantErr: true},
		{name: "wrong family, listed units: refused", item: bagItem(), qty: 2, unit: "L", purpose: uom.Issue, wantErr: true},
		{name: "pack without size, none listed, lenient", item: uom.Item{Base: "kg"}, qty: 2, unit: "bag", purpose: uom.Issue, wantBase: 2, wantUnit: "bag", lenient: true},
		{name: "too many decimals, base pcs, lenient", item: uom.Item{Base: "pcs"}, qty: 2.5, unit: "pcs", purpose: uom.Issue, wantBase: 2.5, wantUnit: "pc", lenient: true},
		{name: "too many decimals, base pcs, strict", item: uom.Item{Base: "pcs"}, qty: 2.5, unit: "pcs", purpose: uom.Issue, strict: true, wantErr: true},
		{name: "too many decimals, base ea no unit, lenient", item: uom.Item{Base: "ea"}, qty: 2.5, unit: "", purpose: uom.Issue, wantBase: 2.5, wantUnit: "pc", lenient: true, deflt: false},
		{name: "0.5 bag, lenient", item: bagItem(), qty: 0.5, unit: "bag", purpose: uom.Purchase, wantBase: 30, wantUnit: "bag", lenient: true},
		{name: "0.5 bag, strict", item: bagItem(), qty: 0.5, unit: "bag", purpose: uom.Purchase, strict: true, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveUnit(cat, c.item, c.qty, c.unit, c.purpose, c.strict)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %+v", got)
				}
				if !errors.Is(err, ErrInvalidArgument) {
					t.Fatalf("error must map to ErrInvalidArgument: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.BaseQty != c.wantBase || got.EnteredUOM != c.wantUnit {
				t.Errorf("got base %v entered %q, want %v %q", got.BaseQty, got.EnteredUOM, c.wantBase, c.wantUnit)
			}
			if (got.lenient != "") != c.lenient {
				t.Errorf("lenient fallback = %v, want %v", got.lenient != "", c.lenient)
			}
			if got.Defaulted != c.deflt {
				t.Errorf("defaulted = %v, want %v", got.Defaulted, c.deflt)
			}
			if got.BaseUOM != c.item.Base {
				t.Errorf("base label %q, want %q", got.BaseUOM, c.item.Base)
			}
		})
	}
}
