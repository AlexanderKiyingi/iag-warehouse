package consumer

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

type returnsEnv struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	st     *store.Store
	c      *Consumer
	alerts *fakeAlerts
	sku    string
	bin    string
}

func newReturnsEnv(t *testing.T) *returnsEnv {
	t.Helper()
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		url = os.Getenv("WAREHOUSE_TEST_DATABASE_URL")
	}
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB / WAREHOUSE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	sfx := strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "RF-" + sfx, Name: "Mill " + sfx, SiteType: "mill"})
	if err != nil {
		t.Fatal(err)
	}
	zone, err := st.CreateZone(ctx, fac.Code, "RZ-"+sfx, "Receiving", "receiving", nil)
	if err != nil {
		t.Fatal(err)
	}
	bin := "RB-" + sfx
	if _, err := st.CreateBin(ctx, zone.Code, bin, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	sku := "RET-" + sfx
	if _, err := st.CreateItem(ctx, sku, "Returnable part", "spare_part", "bulk", "pcs", 0, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	alerts := &fakeAlerts{}
	return &returnsEnv{t: t, ctx: ctx, pool: pool, st: st, c: New(Config{Alerts: alerts}, st), alerts: alerts, sku: sku, bin: bin}
}

func (e *returnsEnv) receive(grn string, qty float64) {
	e.t.Helper()
	err := e.c.handleGRNPosted(e.ctx, map[string]any{"grn_id": grn, "po_id": "PO-" + grn, "lines": []any{
		map[string]any{"sku": e.sku, "qty": qty, "uom": "pcs", "bin_code": e.bin}}})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *returnsEnv) post(grn string) {
	e.t.Helper()
	var id uuid.UUID
	if err := e.pool.QueryRow(e.ctx, `SELECT id FROM wh_receipts WHERE grn_id = $1`, grn).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.PostReceipt(e.ctx, id, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *returnsEnv) sendReturn(ref, grn string, qty float64) error {
	return e.c.dispatch(e.ctx, "procurement.return.posted", map[string]any{
		"return_id": ref, "return_no": "RTN-" + ref, "grn_id": grn, "po_id": "PO-" + grn,
		"lines": []any{map[string]any{"sku": e.sku, "qty": qty, "uom": "pcs", "reason": "damaged"}}})
}

func (e *returnsEnv) onHand() float64 {
	var q float64
	if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(SUM(b.qty),0) FROM wh_stock_balances b JOIN wh_items i ON i.id=b.item_id WHERE i.sku=$1`, e.sku).Scan(&q); err != nil {
		e.t.Fatal(err)
	}
	return q
}

func (e *returnsEnv) draftQty(grn string) float64 {
	var q float64
	if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(SUM(l.qty),0) FROM wh_receipt_lines l JOIN wh_receipts r ON r.id=l.receipt_id WHERE r.grn_id=$1`, grn).Scan(&q); err != nil {
		e.t.Fatal(err)
	}
	return q
}

func (e *returnsEnv) status(ref string) store.SupplierReturn {
	e.t.Helper()
	r, err := e.st.GetSupplierReturnByRef(e.ctx, ref)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// A return before staff post the receipt: the draft is cut, so only what was
// kept is posted. A redelivery cuts nothing more.
func TestSupplierReturnCutsADraftReceipt(t *testing.T) {
	e := newReturnsEnv(t)
	grn := "GRN-" + uuid.NewString()[:8]
	e.receive(grn, 10)
	for i := 0; i < 2; i++ {
		if err := e.sendReturn("R-"+grn, grn, 4); err != nil {
			t.Fatal(err)
		}
	}
	if q := e.draftQty(grn); q != 6 {
		t.Fatalf("draft should list 6, got %v", q)
	}
	if r := e.status("R-" + grn); r.Status != store.ReturnApplied || r.Lines[0].QtyRemoved != 4 {
		t.Fatalf("%+v", r)
	}
	e.post(grn)
	if q := e.onHand(); q != 6 {
		t.Fatalf("posted stock should be 6, got %v", q)
	}
	if len(e.alerts.calls) != 0 {
		t.Fatal("nothing was short, nobody should be alerted")
	}
}

// A return after posting takes stock out with an unvalued issue.
func TestSupplierReturnTakesPostedStockOut(t *testing.T) {
	e := newReturnsEnv(t)
	grn := "GRN-" + uuid.NewString()[:8]
	e.receive(grn, 10)
	e.post(grn)
	for i := 0; i < 2; i++ {
		if err := e.sendReturn("R-"+grn, grn, 4); err != nil {
			t.Fatal(err)
		}
	}
	if q := e.onHand(); q != 6 {
		t.Fatalf("on hand %v, want 6", q)
	}
	var n int
	var cost float64
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*), COALESCE(SUM(total_cost),0) FROM wh_movements WHERE ref_type='supplier_return' AND movement_type='issue' AND qty=4 AND ref_id=(SELECT id FROM wh_supplier_returns WHERE return_ref=$1)`, "R-"+grn).Scan(&n, &cost); err != nil {
		t.Fatal(err)
	}
	if n != 1 || cost != 0 {
		t.Fatalf("one unvalued issue expected, got %d movements, cost %v", n, cost)
	}
}

// Stock already used cannot be refused: the shortfall is recorded, raised once,
// listed, and a person closes it.
func TestSupplierReturnShortfallIsRecordedAndRaised(t *testing.T) {
	e := newReturnsEnv(t)
	grn := "GRN-" + uuid.NewString()[:8]
	e.receive(grn, 10)
	e.post(grn)
	if _, err := e.pool.Exec(e.ctx, `UPDATE wh_stock_balances SET qty = 3 WHERE item_id = (SELECT id FROM wh_items WHERE sku=$1)`, e.sku); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := e.sendReturn("R-"+grn, grn, 5); err != nil {
			t.Fatalf("a return must never be refused: %v", err)
		}
	}
	r := e.status("R-" + grn)
	if r.Status != store.ReturnShort || r.Lines[0].QtyRemoved != 3 || r.Lines[0].QtyShort != 2 {
		t.Fatalf("%+v", r)
	}
	if e.onHand() != 0 {
		t.Fatalf("on hand %v", e.onHand())
	}
	if len(e.alerts.calls) != 1 || !strings.Contains(e.alerts.calls[0]["Body"], e.sku) {
		t.Fatalf("alerts %+v", e.alerts.calls)
	}
	list, err := e.st.ListSupplierReturns(e.ctx, store.ReturnShort)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range list {
		found = found || x.ReturnRef == "R-"+grn
	}
	if !found {
		t.Fatal("shortfall not listed")
	}
	if _, err := e.st.ResolveSupplierReturn(e.ctx, r.ID, "tester", "written off with the supplier"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ResolveSupplierReturn(e.ctx, r.ID, "tester", "again"); !errors.Is(err, store.ErrReturnNotOpen) {
		t.Fatalf("second resolve: %v", err)
	}
}

// A return that arrives before the receipt waits for it.
func TestSupplierReturnBeforeReceiptWaits(t *testing.T) {
	e := newReturnsEnv(t)
	grn := "GRN-" + uuid.NewString()[:8]
	if err := e.sendReturn("R-"+grn, grn, 4); err != nil {
		t.Fatal(err)
	}
	if r := e.status("R-" + grn); r.Status != store.ReturnWaiting {
		t.Fatalf("%+v", r)
	}
	e.receive(grn, 10)
	if q := e.draftQty(grn); q != 6 {
		t.Fatalf("draft should list 6, got %v", q)
	}
	if r := e.status("R-" + grn); r.Status != store.ReturnApplied {
		t.Fatalf("%+v", r)
	}
	// The GRN event delivered again changes nothing.
	e.receive(grn, 10)
	if q := e.draftQty(grn); q != 6 {
		t.Fatalf("redelivery changed the draft: %v", q)
	}
}

// Events the warehouse does not know are ignored, and a return with no id is
// sent to a person rather than guessed at.
func TestSupplierReturnEventTolerance(t *testing.T) {
	e := newReturnsEnv(t)
	if err := e.c.dispatch(e.ctx, "procurement.claim_note.raised", map[string]any{"x": 1}); err != nil {
		t.Fatal(err)
	}
	var perm *platformevents.PermanentError
	if err := e.c.dispatch(e.ctx, "procurement.return.posted", map[string]any{"grn_id": "G"}); !errors.As(err, &perm) {
		t.Fatalf("%v", err)
	}
	if err := e.c.dispatch(e.ctx, "procurement.return.posted", map[string]any{"return_id": "R-empty"}); err != nil {
		t.Fatalf("return with no lines: %v", err)
	}
}

// Goods bought by the bag are stocked in the base unit. A return of 1 bag takes
// out the bag's worth, and the return still reads in bags.
func TestSupplierReturnConvertsThePurchaseUnit(t *testing.T) {
	for _, posted := range []bool{false, true} {
		e := newReturnsEnv(t)
		grn := "GRN-" + uuid.NewString()[:8]
		if _, err := e.pool.Exec(e.ctx, `INSERT INTO wh_item_uoms (item_id, uom, factor) SELECT id, 'bag', 60 FROM wh_items WHERE sku = $1`, e.sku); err != nil {
			t.Fatal(err)
		}
		bags := func(qty float64) []any {
			return []any{map[string]any{"sku": e.sku, "qty": qty, "uom": "bag", "bin_code": e.bin}}
		}
		if err := e.c.handleGRNPosted(e.ctx, map[string]any{"grn_id": grn, "po_id": "PO-" + grn, "lines": bags(3)}); err != nil {
			t.Fatal(err)
		}
		if posted {
			e.post(grn)
		}
		if err := e.c.dispatch(e.ctx, "procurement.return.posted", map[string]any{"return_id": "R-" + grn, "grn_id": grn, "lines": bags(1)}); err != nil {
			t.Fatal(err)
		}
		left := e.draftQty(grn)
		if posted {
			left = e.onHand()
		}
		if r := e.status("R-" + grn); left != 120 || r.Status != store.ReturnApplied || r.Lines[0].QtyRemoved != 1 {
			t.Fatalf("posted=%v: %v left, want 120; return %+v", posted, left, r)
		}
		var entered float64
		if err := e.pool.QueryRow(e.ctx, `SELECT entered_qty FROM wh_receipt_lines l JOIN wh_receipts r ON r.id = l.receipt_id WHERE r.grn_id = $1`, grn).Scan(&entered); err != nil {
			t.Fatal(err)
		}
		if !posted && entered != 2 {
			t.Fatalf("draft should list 2 bags, got %v", entered)
		}
	}
}

// A receipt that holds only services has nothing to put away.
func TestServiceOnlyReceiptMakesNoWarehouseReceipt(t *testing.T) {
	e := newReturnsEnv(t)
	grn := "GRN-" + uuid.NewString()[:8]
	if err := e.c.handleGRNPosted(e.ctx, map[string]any{"grn_id": grn, "po_id": "PO", "lines": []any{},
		"services": []any{map[string]any{"description": "Survey"}}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM wh_receipts WHERE grn_id = $1`, grn).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d receipts made for a service", n)
	}
}
