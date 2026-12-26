package store_test

import (
	"encoding/json"
	"errors"
	"testing"

	"iag-warehouse/backend/internal/store"
)

func TestAppSettingsKeepRevisionsAndRefuseUnknownNames(t *testing.T) {
	s, ctx, _ := staffIssueStore(t)

	if got, err := s.GetAppSetting(ctx, "custom-fields"); err != nil || got.Revision != 0 || len(got.Value) != 0 {
		t.Fatalf("unset setting = %+v, %v; want empty, revision 0", got, err)
	}
	first, err := s.PutAppSetting(ctx, "custom-fields", json.RawMessage(`[{"name":"Roastery"}]`), "", "stores@example.test")
	if err != nil || first.Revision != 1 {
		t.Fatalf("first save = %+v, %v", first, err)
	}
	second, err := s.PutAppSetting(ctx, "custom-fields", json.RawMessage(`[{"name":"Roastery"},{"name":"Farm"}]`), "1", "stores@example.test")
	if err != nil || second.Revision != 2 {
		t.Fatalf("save on revision 1 = %+v, %v", second, err)
	}
	stale, err := s.PutAppSetting(ctx, "custom-fields", json.RawMessage(`[]`), "1", "someone@example.test")
	if !errors.Is(err, store.ErrRevisionConflict) || stale.Revision != 2 {
		t.Fatalf("stale save = %+v, %v; want conflict at revision 2", stale, err)
	}
	got, _ := s.GetAppSetting(ctx, "custom-fields")
	if string(got.Value) != `[{"name": "Roastery"}, {"name": "Farm"}]` && string(got.Value) != `[{"name":"Roastery"},{"name":"Farm"}]` {
		t.Fatalf("value after conflict = %s; the stale write must not land", got.Value)
	}
	all, err := s.ListAppSettings(ctx)
	if err != nil || len(all["custom-fields"]) == 0 {
		t.Fatalf("list = %v, %v", all, err)
	}

	for _, name := range []string{"divisions", "exchange-rates", "users", "roles", "sessions", "email-settings", "field-audit", "../etc"} {
		if _, err := s.PutAppSetting(ctx, name, json.RawMessage(`[]`), "", ""); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("save %q = %v; want refused", name, err)
		}
	}
	if _, err := s.PutAppSetting(ctx, "custom-fields", json.RawMessage(`not json`), "", ""); !errors.Is(err, store.ErrInvalidArgument) {
		t.Errorf("bad json = %v; want ErrInvalidArgument", err)
	}
}

func TestFormDraftsBelongToTheirOwner(t *testing.T) {
	s, ctx, _ := staffIssueStore(t)

	d, err := s.SaveFormDraft(ctx, "owner-a", store.FormDraftInput{Module: "inventory", Entity: "stock-in", Title: "G4", Data: json.RawMessage(`{"grade":"G4"}`)})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if mine, _ := s.ListFormDrafts(ctx, "owner-a", "inventory", "stock-in"); len(mine) != 1 || mine[0].ID != d.ID {
		t.Fatalf("owner's list = %+v", mine)
	}
	if theirs, _ := s.ListFormDrafts(ctx, "owner-b", "inventory", "stock-in"); len(theirs) != 0 {
		t.Fatalf("another person sees %d drafts; want 0", len(theirs))
	}
	if _, err := s.SaveFormDraft(ctx, "owner-b", store.FormDraftInput{ID: &d.ID, Module: "inventory", Entity: "stock-in", Data: json.RawMessage(`{}`)}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another person's update = %v; want not found", err)
	}
	if err := s.DeleteFormDraft(ctx, "owner-b", d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another person's delete = %v; want not found", err)
	}
	upd, err := s.SaveFormDraft(ctx, "owner-a", store.FormDraftInput{ID: &d.ID, Module: "inventory", Entity: "stock-in", Title: "G5", Data: json.RawMessage(`{"grade":"G5"}`)})
	if err != nil || upd.Title != "G5" {
		t.Fatalf("owner's update = %+v, %v", upd, err)
	}
	if err := s.DeleteFormDraft(ctx, "owner-a", d.ID); err != nil {
		t.Fatalf("owner's delete: %v", err)
	}
	if _, err := s.SaveFormDraft(ctx, "", store.FormDraftInput{Module: "inventory", Entity: "stock-in"}); !errors.Is(err, store.ErrInvalidArgument) {
		t.Fatalf("no owner = %v; want ErrInvalidArgument", err)
	}
}
