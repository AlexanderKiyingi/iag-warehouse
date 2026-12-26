package store_test

import (
	"errors"
	"strings"
	"testing"

	"iag-warehouse/backend/internal/store"
)

func TestAppActivityKeepsChangesAndFailedSavesOnly(t *testing.T) {
	s, ctx, stamp := staffIssueStore(t)
	amina := store.AppActor{ID: "amina-" + stamp, Name: "Amina " + stamp, Email: "amina" + stamp + "@example.test"}
	brian := store.AppActor{ID: "brian-" + stamp, Name: "Brian " + stamp}

	if ok, err := s.RecordAppActivity(ctx, amina, store.AppActivityInput{Action: "Updated", Module: "Inventory", Entity: "inventory-items",
		RecordLabel: "100%_cotton bags", Details: strings.Repeat("é", 1500)}); err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}
	if ok, err := s.RecordAppActivity(ctx, brian, store.AppActivityInput{Action: "Created", Module: "Inventory", Entity: "stock-in", RecordLabel: "RC-1"}); err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}
	if _, err := s.RecordAppActivity(ctx, amina, store.AppActivityInput{Action: "PageView"}); !errors.Is(err, store.ErrInvalidArgument) {
		t.Fatalf("page view = %v; want refused", err)
	}
	if _, err := s.RecordAppActivity(ctx, store.AppActor{}, store.AppActivityInput{Action: "Created"}); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("nobody = %v; want refused", err)
	}

	// The app retries a failed save; one outage is one row. A different
	// reason is a different row, and so is another person's.
	fail := store.AppActivityInput{Action: "SaveFailed", Module: "inventory", Entity: "stock-in", Details: "HTTP 502"}
	for i, want := range []bool{true, false} {
		if ok, err := s.RecordAppActivity(ctx, amina, fail); err != nil || ok != want {
			t.Fatalf("failed save %d = %v, %v; want %v", i, ok, err, want)
		}
	}
	other := fail
	other.Details = "HTTP 422"
	if ok, _ := s.RecordAppActivity(ctx, amina, other); !ok {
		t.Fatal("a different failure was merged")
	}
	if ok, _ := s.RecordAppActivity(ctx, brian, fail); !ok {
		t.Fatal("another person's failure was merged")
	}

	mine, err := s.ListAppActivity(ctx, store.AppActivityFilter{ActorID: amina.ID})
	if err != nil || len(mine) != 3 {
		t.Fatalf("amina's rows = %d, %v; want 3", len(mine), err)
	}
	if n := len([]rune(mine[2].Details)); n != 1000 {
		t.Fatalf("details kept %d characters; want 1000", n)
	}
	if got, _ := s.ListAppActivity(ctx, store.AppActivityFilter{User: stamp, Action: "Created"}); len(got) != 1 || got[0].UserName != brian.Name {
		t.Fatalf("created rows = %+v", got)
	}
	// % and _ typed in the search box are characters, not wildcards.
	if got, _ := s.ListAppActivity(ctx, store.AppActivityFilter{ActorID: amina.ID, Query: "100%_c"}); len(got) != 1 {
		t.Fatalf("literal search = %d rows; want 1", len(got))
	}
	if got, _ := s.ListAppActivity(ctx, store.AppActivityFilter{ActorID: amina.ID, Query: "1_0"}); len(got) != 0 {
		t.Fatalf("wildcard search = %d rows; want 0", len(got))
	}
	if got, _ := s.ListAppActivity(ctx, store.AppActivityFilter{ActorID: amina.ID, Module: "INVENTORY", Limit: 2}); len(got) != 2 {
		t.Fatalf("limit = %d rows; want 2", len(got))
	}
}

func TestStockedItemsPutsItemsWithNoCostFirst(t *testing.T) {
	s, ctx, _ := staffIssueStore(t)
	items, err := s.StockedItems(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	priced := false
	for _, it := range items {
		if it.Qty == 0 {
			t.Errorf("%s holds nothing and is listed", it.SKU)
		}
		if it.AvgCost > 0 {
			priced = true
		} else if priced {
			t.Errorf("%s has no cost but comes after a priced item", it.SKU)
		}
	}
}
