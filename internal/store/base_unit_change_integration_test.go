package store

import (
	"math"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/finitems"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.0005 }

func TestApplyBaseUnitChangeDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 600, 10) // 600 kg at 10 per kg
	fid := uuid.NewString()
	if _, err := s.pool.Exec(ctx, `UPDATE wh_items SET finance_item_id = $2, min_qty = 120, max_qty = 1200, avg_cost = 10 WHERE id = $1`, f.item.ID, fid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE wh_stock_balances SET reserved = 60 WHERE item_id = $1`, f.item.ID); err != nil {
		t.Fatal(err)
	}
	// A draft receipt of 120 kg at 9 per kg, still open.
	if _, err := s.CreateReceipt(ctx, CreateReceiptInput{ReceiptType: "standard",
		Lines: []ReceiptLineInput{{ItemID: f.item.ID, Qty: 120, UOM: "kg", BinCode: f.bulkBin.Code, UnitCost: 9}}}); err != nil {
		t.Fatal(err)
	}

	ch := finitems.BaseUnitChange{
		Item: finitems.Item{ID: fid, Code: f.item.SKU, Name: f.item.Name, UOM: "bag", Status: finitems.StatusActive,
			Units: []finitems.Unit{{Code: "kg", Factor: 1.0 / 60, Purposes: []string{}}}},
		ChangeID: uuid.NewString(), OldUOM: "kg", NewUOM: "bag", OldPerNew: 60, QtyFactor: 1.0 / 60, ChangedBy: "tester", Reason: "buy by the bag",
	}
	out, err := s.ApplyBaseUnitChange(ctx, ch)
	if err != nil || out != BaseUnitApplied {
		t.Fatalf("apply: %s %v", out, err)
	}
	var uomCode string
	var minQ, maxQ, cost float64
	if err := s.pool.QueryRow(ctx, `SELECT uom, min_qty, max_qty, avg_cost FROM wh_items WHERE id = $1`, f.item.ID).Scan(&uomCode, &minQ, &maxQ, &cost); err != nil {
		t.Fatal(err)
	}
	if uomCode != "bag" || !near(minQ, 2) || !near(maxQ, 20) || !near(cost, 600) {
		t.Fatalf("item: %s min %v max %v cost %v", uomCode, minQ, maxQ, cost)
	}
	if q, r := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); !near(q, 10) || !near(r, 1) {
		t.Fatalf("balance: qty %v reserved %v", q, r)
	}
	var rq, rc, rf float64
	var ru string
	if err := s.pool.QueryRow(ctx, `SELECT qty, unit_cost, uom_factor, uom FROM wh_receipt_lines WHERE item_id = $1 AND receipt_id IN (SELECT id FROM wh_receipts WHERE status='draft')`, f.item.ID).Scan(&rq, &rc, &rf, &ru); err != nil {
		t.Fatal(err)
	}
	if !near(rq, 2) || !near(rc, 540) || ru != "bag" {
		t.Fatalf("draft receipt line: %v %v %s", rq, rc, ru)
	}
	// History: the posted receipt keeps 600 kg, and the log has the entry.
	var histQty float64
	var histUOM string
	if err := s.pool.QueryRow(ctx, `SELECT qty, uom FROM wh_receipt_lines WHERE item_id = $1 AND receipt_id IN (SELECT id FROM wh_receipts WHERE status='posted')`, f.item.ID).Scan(&histQty, &histUOM); err != nil {
		t.Fatal(err)
	}
	if histQty != 600 || histUOM != "kg" {
		t.Fatalf("posted line rewritten: %v %s", histQty, histUOM)
	}
	var logged int
	s.pool.QueryRow(ctx, `SELECT count(*) FROM wh_movements WHERE item_id = $1 AND movement_type = 'base_unit_change' AND attrs->>'change_id' = $2`, f.item.ID, ch.ChangeID).Scan(&logged)
	if logged != 1 {
		t.Fatalf("movement log entries: %d", logged)
	}
	var units int
	s.pool.QueryRow(ctx, `SELECT count(*) FROM wh_item_uoms WHERE item_id = $1 AND uom = 'kg'`, f.item.ID).Scan(&units)
	if units != 1 {
		t.Fatalf("alternate units not replaced: %d", units)
	}

	// Replay: a no-op.
	if out, err = s.ApplyBaseUnitChange(ctx, ch); err != nil || out != BaseUnitReplayed {
		t.Fatalf("replay: %s %v", out, err)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); !near(q, 10) {
		t.Fatalf("replay rescaled again: %v", q)
	}

	// A plain updated event with the old unit does not relabel the balances.
	if _, err := s.ApplyFinanceItem(ctx, finitems.Item{ID: fid, Code: f.item.SKU, Name: f.item.Name, UOM: "kg", Status: finitems.StatusActive}); err != nil {
		t.Fatal(err)
	}
	s.pool.QueryRow(ctx, `SELECT uom FROM wh_items WHERE id = $1`, f.item.ID).Scan(&uomCode)
	if uomCode != "bag" {
		t.Fatalf("plain update relabelled the item: %s", uomCode)
	}

	// An item warehouse does not have is ignored.
	other := ch
	other.ChangeID = uuid.NewString()
	other.Item.ID, other.Item.Code = uuid.NewString(), "NOPE-"+f.suffix
	if out, err = s.ApplyBaseUnitChange(ctx, other); err != nil || out != BaseUnitIgnored {
		t.Fatalf("unknown item: %s %v", out, err)
	}
}

func TestChangeFromMap(t *testing.T) {
	ch, err := finitems.ChangeFromMap(map[string]any{"id": "x", "code": "C", "uom": "bag", "change_id": "c1",
		"old_uom": "kg", "new_uom": "bag", "old_per_new": 60.0})
	if err != nil || ch.QtyFactor != 1.0/60 {
		t.Fatalf("%+v %v", ch, err)
	}
	if _, err := finitems.ChangeFromMap(map[string]any{"id": "x", "code": "C", "old_uom": "kg"}); err == nil {
		t.Fatal("incomplete change accepted")
	}
}
