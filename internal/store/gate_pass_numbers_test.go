package store

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

// Both ways of raising a gate pass share one GP- series, and a number someone
// typed ahead of the counter is passed over instead of stalling it.
func TestGatePassNumbersShareOneSeries(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	manager := uuid.New()

	flat := func(no string) int {
		t.Helper()
		g, err := s.CreateGatePass(ctx, models.GatePass{GatePassNo: no, Items: "Drill", IssuedTo: "Tester", Dept: "Maint"})
		if err != nil {
			t.Fatalf("flat gate pass: %v", err)
		}
		return docSeq(t, &g.GatePassNo, "GP")
	}
	slip := func() int {
		t.Helper()
		sl, err := s.CreateSlip(ctx, CreateSlipInput{
			SlipType: models.SlipCargoGatePass, Purpose: "Delivery", DriverName: "J. Okello", VehicleReg: "UAX 123K",
			Destination: "Kampala", FacilityID: &f.facility.ID, IssuedToName: "Buyer",
			Lines: []SlipLineInput{{ItemID: &f.item.ID, Description: "Green coffee", Qty: 1, UOM: "kg"}},
		})
		if err != nil {
			t.Fatalf("slip: %v", err)
		}
		issued, err := s.AuthorizeSlip(ctx, sl.ID, &manager, "Manager", false)
		if err != nil {
			t.Fatalf("authorise: %v", err)
		}
		return docSeq(t, issued.SlipNo, "GP")
	}

	last := flat("")
	for i, next := range []func() int{slip, func() int { return flat("") }, slip} {
		if n := next(); n != last+1 {
			t.Fatalf("pass %d: number %d after %d", i, n, last)
		} else {
			last = n
		}
	}

	g, err := s.CreateGatePass(ctx, models.GatePass{Items: "x", IssuedTo: "Tester", Dept: "Maint"})
	if err != nil {
		t.Fatal(err)
	}
	last = docSeq(t, &g.GatePassNo, "GP")
	flat(fmt.Sprintf("%s%06d", g.GatePassNo[:len("GP-2026-")], last+1))
	if n := slip(); n != last+2 {
		t.Fatalf("after a typed %d the next pass is %d, want %d", last+1, n, last+2)
	}
}
