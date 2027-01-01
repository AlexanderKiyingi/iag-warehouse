package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

// Stock routes need a scratch database (WAREHOUSE_TEST_DB / WAREHOUSE_TEST_DATABASE_URL).
func TestStockRoutesSurviveAndRetire(t *testing.T) {
	s, ctx := testPool(t)
	sfx := uuid.NewString()[:8]
	f, err := s.CreateFacility(ctx, CreateFacilityInput{Code: "SR-" + sfx, Name: "Route Mill " + sfx, SiteType: "mill"})
	if err != nil {
		t.Fatalf("facility: %v", err)
	}

	made, err := s.CreateStockRoute(ctx, StockRouteInput{
		Name: "Inbound " + sfx, Kind: "Receipt", Steps: "Receipt → quality hold → putaway", FacilityCode: f.Code, Notes: "n",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if made.Kind != "receipt" || made.Status != "active" || made.FacilityCode != f.Code {
		t.Fatalf("stored wrong: %+v", made)
	}

	// The same name again is refused, whatever its case.
	if _, err := s.CreateStockRoute(ctx, StockRouteInput{Name: "INBOUND " + sfx, Kind: "receipt"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("duplicate name: want invalid argument, got %v", err)
	}
	// An unknown warehouse and a bad kind are refused, not stored.
	if _, err := s.CreateStockRoute(ctx, StockRouteInput{Name: "X " + sfx, Kind: "receipt", FacilityCode: "NOPE-" + sfx}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("unknown warehouse: got %v", err)
	}
	if _, err := s.CreateStockRoute(ctx, StockRouteInput{Name: "Y " + sfx, Kind: "teleport"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad kind: got %v", err)
	}

	// Retiring keeps the row.
	got, err := s.UpdateStockRoute(ctx, made.ID, StockRouteInput{Name: made.Name, Kind: "receipt", Steps: made.Steps, Status: "inactive"})
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if got.Status != "inactive" || got.FacilityCode != "" {
		t.Fatalf("retire wrong: %+v", got)
	}
	list, err := s.ListStockRoutes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range list {
		if r.ID == made.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("a retired route must stay listed")
	}
	if _, err := s.UpdateStockRoute(ctx, uuid.New(), StockRouteInput{Name: "Z", Kind: "issue"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing route: got %v", err)
	}
}
