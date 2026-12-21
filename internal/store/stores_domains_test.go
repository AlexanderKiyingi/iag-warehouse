package store

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/models"
)

// Integration round-trip for the migration-010 stores-domain CRUD. Skipped
// unless WAREHOUSE_TEST_DB points at a disposable Postgres, e.g.:
//
//	WAREHOUSE_TEST_DB="postgres://postgres:postgres@localhost:5432/warehouse_test?sslmode=disable" \
//	  go test ./internal/store -run StoresDomains -v
//
// It applies all migrations (incl. 010) then exercises create→list→update→
// delete (plus the gate-pass return action) against the real tables.
func TestStoresDomainsCRUD(t *testing.T) {
	dsn := testDSN()
	if dsn == "" {
		t.Skip("set WAREHOUSE_TEST_DB (or WAREHOUSE_TEST_DATABASE_URL) to run database tests")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s := New(pool)

	t.Run("thresholds", func(t *testing.T) {
		c, err := s.CreateThreshold(ctx, models.StockThreshold{Item: "Test Item", Dept: "Stores", MinQty: 5, ReorderQty: 20})
		if err != nil || c.ID == uuid.Nil {
			t.Fatalf("create: %v id=%v", err, c.ID)
		}
		if _, err := s.ListThresholds(ctx, false); err != nil {
			t.Fatalf("list: %v", err)
		}
		c.MinQty = 9
		u, err := s.UpdateThreshold(ctx, c.ID, c, "tester")
		if err != nil || u.MinQty != 9 {
			t.Fatalf("update: %v min=%v", err, u.MinQty)
		}
		if err := s.DeactivateThreshold(ctx, c.ID, "tester"); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		// kept, hidden from the default list, shown with include_inactive, who/when recorded
		g, err := s.getThreshold(ctx, c.ID)
		if err != nil || g.Status != "Inactive" || g.DeactivatedAt == nil || g.DeactivatedBy != "tester" {
			t.Fatalf("after deactivate: %v %+v", err, g)
		}
		first := *g.DeactivatedAt
		if err := s.DeactivateThreshold(ctx, c.ID, "someone else"); err != nil {
			t.Fatalf("repeat deactivate: %v", err)
		}
		g, _ = s.getThreshold(ctx, c.ID)
		if g.DeactivatedBy != "tester" || !g.DeactivatedAt.Equal(first) {
			t.Fatalf("repeat deactivate changed who/when: %+v", g)
		}
		has := func(include bool) bool {
			l, err := s.ListThresholds(ctx, include)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range l {
				if x.ID == c.ID {
					return true
				}
			}
			return false
		}
		if has(false) || !has(true) {
			t.Fatalf("list visibility wrong: default=%v include=%v", has(false), has(true))
		}
		r, err := s.ReactivateThreshold(ctx, c.ID)
		if err != nil || r.Status != "Active" || r.DeactivatedAt != nil || r.DeactivatedBy != "" || !has(false) {
			t.Fatalf("reactivate: %v %+v", err, r)
		}
		// setting the status by hand stamps and clears the same way
		g.Status = "Inactive"
		if u, err := s.UpdateThreshold(ctx, c.ID, models.StockThreshold{Status: "Inactive", MinQty: 9}, "editor"); err != nil || u.DeactivatedBy != "editor" || u.DeactivatedAt == nil {
			t.Fatalf("patch inactive: %v %+v", err, u)
		}
		if u, err := s.UpdateThreshold(ctx, c.ID, models.StockThreshold{Status: "Active", MinQty: 9}, "editor"); err != nil || u.DeactivatedAt != nil || u.DeactivatedBy != "" {
			t.Fatalf("patch active: %v %+v", err, u)
		}
		if err := s.DeactivateThreshold(ctx, uuid.New(), "x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
		if _, err := s.ReactivateThreshold(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("returns", func(t *testing.T) {
		c, err := s.CreateReturn(ctx, models.StockReturn{Item: "Returned Item", Qty: 3, Condition: "Good", Action: "Restocked"})
		if err != nil || c.ID == uuid.Nil {
			t.Fatalf("create: %v", err)
		}
		c.Action = "Write-off"
		u, err := s.UpdateReturn(ctx, c.ID, c)
		if err != nil || u.Action != "Write-off" {
			t.Fatalf("update: %v", err)
		}
		if _, err := s.ListReturns(ctx); err != nil {
			t.Fatalf("list: %v", err)
		}
		// Pending and untouched: a real delete is allowed
		if err := s.DeleteReturn(ctx, c.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if err := s.DeleteReturn(ctx, c.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}

		// A processed return cannot be deleted; it is cancelled with a reason.
		p, _ := s.CreateReturn(ctx, models.StockReturn{Item: "Processed Item", Qty: 1})
		p.Status = "Received"
		if _, err := s.UpdateReturn(ctx, p.ID, p); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteReturn(ctx, p.ID); !errors.Is(err, ErrConflict) {
			t.Fatalf("delete of processed return: want ErrConflict, got %v", err)
		}
		if _, err := s.CancelReturn(ctx, p.ID, "  ", "tester"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("cancel without reason: want ErrInvalidArgument, got %v", err)
		}
		cx, err := s.CancelReturn(ctx, p.ID, "entered twice", "tester")
		if err != nil || cx.Status != "Cancelled" || cx.CancelReason != "entered twice" || cx.CancelledBy != "tester" || cx.CancelledAt == nil {
			t.Fatalf("cancel: %v %+v", err, cx)
		}
		if _, err := s.CancelReturn(ctx, p.ID, "again", "tester"); !errors.Is(err, ErrConflict) {
			t.Fatalf("second cancel: want ErrConflict, got %v", err)
		}
		if _, err := s.UpdateReturn(ctx, p.ID, models.StockReturn{Notes: "x"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("edit of cancelled: want ErrConflict, got %v", err)
		}
		if err := s.DeleteReturn(ctx, p.ID); !errors.Is(err, ErrConflict) {
			t.Fatalf("delete of cancelled: want ErrConflict, got %v", err)
		}
		if _, err := s.CancelReturn(ctx, uuid.New(), "x", "t"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
		// a fleet claim attached also blocks delete
		f, _ := s.CreateReturn(ctx, models.StockReturn{Item: "Claimed Item", Qty: 1, FleetClaimRef: "FC-1"})
		if err := s.DeleteReturn(ctx, f.ID); !errors.Is(err, ErrConflict) {
			t.Fatalf("delete with fleet claim: want ErrConflict, got %v", err)
		}
	})

	t.Run("gate_passes", func(t *testing.T) {
		c, err := s.CreateGatePass(ctx, models.GatePass{Items: "Laptop", IssuedTo: "Tester", Dept: "IT"})
		if err != nil || c.ID == uuid.Nil {
			t.Fatalf("create: %v", err)
		}
		r, err := s.ReturnGatePass(ctx, c.ID, "2026-06-30")
		if err != nil || r.Status != "Returned" || r.ReturnDate != "2026-06-30" {
			t.Fatalf("return: %v status=%q date=%q", err, r.Status, r.ReturnDate)
		}
		if _, err := s.ListGatePasses(ctx); err != nil {
			t.Fatalf("list: %v", err)
		}
		if err := s.DeleteGatePass(ctx, c.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})

	t.Run("warranties", func(t *testing.T) {
		c, err := s.CreateWarranty(ctx, models.Warranty{Item: "Generator", Supplier: "ACME", Duration: "1 year"})
		if err != nil || c.ID == uuid.Nil {
			t.Fatalf("create: %v", err)
		}
		c.Status = "Expired"
		u, err := s.UpdateWarranty(ctx, c.ID, c)
		if err != nil || u.Status != "Expired" {
			t.Fatalf("update: %v", err)
		}
		if _, err := s.ListWarranties(ctx); err != nil {
			t.Fatalf("list: %v", err)
		}
		if err := s.DeleteWarranty(ctx, c.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})

	t.Run("event_requests", func(t *testing.T) {
		c, err := s.CreateEventRequest(ctx, models.EventRequest{EventName: "AGM", Items: "chairs", Qty: 50, Dept: "Events"})
		if err != nil || c.ID == uuid.Nil {
			t.Fatalf("create: %v", err)
		}
		c.Status = "Approved"
		u, err := s.UpdateEventRequest(ctx, c.ID, c)
		if err != nil || u.Status != "Approved" {
			t.Fatalf("update: %v", err)
		}
		if _, err := s.ListEventRequests(ctx); err != nil {
			t.Fatalf("list: %v", err)
		}
		if err := s.DeleteEventRequest(ctx, c.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})

	// Partial-update contract: an update that omits a text field must PRESERVE
	// the stored value (COALESCE(NULLIF(...))), not blank it. Regression guard for
	// the gate-pass return_date being wiped by a later edit.
	t.Run("gatepass_partial_update_preserves", func(t *testing.T) {
		c, err := s.CreateGatePass(ctx, models.GatePass{Items: "Drill", IssuedTo: "Tester", Dept: "Maint", ReturnDate: "2026-07-05"})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		// Edit only the department; leave return_date empty in the incoming model.
		c.Dept = "Workshop"
		c.ReturnDate = ""
		u, err := s.UpdateGatePass(ctx, c.ID, c)
		if err != nil {
			t.Fatalf("update: %v", err)
		}
		if u.Dept != "Workshop" {
			t.Fatalf("dept not applied: %q", u.Dept)
		}
		if u.ReturnDate != "2026-07-05" {
			t.Fatalf("return_date was blanked by partial update: %q", u.ReturnDate)
		}
		_ = s.DeleteGatePass(ctx, c.ID)
	})

	// The new capability read endpoints must run cleanly against the schema even
	// with no seeded rows (empty, non-nil slices).
	t.Run("capability_reads", func(t *testing.T) {
		if _, err := s.ListAdjustments(ctx, "", 50); err != nil {
			t.Fatalf("list adjustments: %v", err)
		}
		if _, err := s.ListAdjustments(ctx, "cycle_count", 50); err != nil {
			t.Fatalf("list cycle counts: %v", err)
		}
		if _, err := s.ListTransfers(ctx, "", 50); err != nil {
			t.Fatalf("list transfers: %v", err)
		}
		if _, err := s.ListPackSessions(ctx, 50); err != nil {
			t.Fatalf("list pack sessions: %v", err)
		}
	})
}
