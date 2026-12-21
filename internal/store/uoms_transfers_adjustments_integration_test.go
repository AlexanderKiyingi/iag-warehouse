package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/finitems"
)

func TestTransferLineConvertsUnitDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 600, 10)
	if _, err := s.UpsertItemUOM(ctx, f.item.ID, ItemUOMInput{UOM: "bag", Factor: 60}); err != nil {
		t.Fatal(err)
	}

	// 3 bags = 180 kg move; the line keeps both figures.
	tr, err := s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: f.item.ID, Qty: 3, UOM: "bag", FromBinCode: f.bulkBin.Code, ToBinCode: f.pickBin.Code}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTransfer(ctx, tr.ID)
	if err != nil || len(got.Lines) != 1 {
		t.Fatalf("read back: %v %+v", err, got)
	}
	l := got.Lines[0]
	if l.Qty != 180 || l.UOM != "kg" || l.EnteredQty != 3 || l.EnteredUOM != "bag" || l.UOMFactor != 60 {
		t.Fatalf("line: %+v", l)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.pickBin.Code); q != 180 {
		t.Fatalf("destination: %v", q)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); q != 420 {
		t.Fatalf("source: %v", q)
	}

	// No unit = base unit, as before.
	if _, err := s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: f.item.ID, Qty: 20, FromBinCode: f.bulkBin.Code, ToBinCode: f.pickBin.Code}}}); err != nil {
		t.Fatal(err)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.pickBin.Code); q != 200 {
		t.Fatalf("destination after base-unit line: %v", q)
	}

	// A unit the item does not have is refused and nothing moves.
	_, err = s.CreateTransfer(ctx, CreateTransferInput{Lines: []TransferLineInput{{
		ItemID: f.item.ID, Qty: 1, UOM: "crate", FromBinCode: f.bulkBin.Code, ToBinCode: f.pickBin.Code}}})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); q != 400 {
		t.Fatalf("source moved on a refused line: %v", q)
	}
}

func TestAdjustmentConvertsUnitDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 600, 10)
	if _, err := s.UpsertItemUOM(ctx, f.item.ID, ItemUOMInput{UOM: "bag", Factor: 60}); err != nil {
		t.Fatal(err)
	}

	// Write off 2 bags (delta -2 bag = -120 kg).
	d := -2.0
	adj, err := s.CreateAdjustment(ctx, AdjustmentInput{ItemID: f.item.ID, BinCode: f.bulkBin.Code,
		QtyDelta: &d, UOM: "bag", Reason: strPtrT("damaged")})
	if err != nil {
		t.Fatal(err)
	}
	if adj.QtyBefore != 600 || adj.QtyAfter != 480 || adj.EnteredQty == nil || *adj.EnteredQty != -2 ||
		adj.EnteredUOM != "bag" || adj.UOMFactor != 60 {
		t.Fatalf("adjustment: %+v", adj)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); q != 480 {
		t.Fatalf("balance: %v", q)
	}

	// Cycle count: counted 7 bags (420 kg).
	cc, err := s.CreateCycleCount(ctx, AdjustmentInput{ItemID: f.item.ID, BinCode: f.bulkBin.Code, QtyAfter: 7, UOM: "bag"})
	if err != nil {
		t.Fatal(err)
	}
	if cc.QtyAfter != 420 || cc.EnteredQty == nil || *cc.EnteredQty != 7 {
		t.Fatalf("count: %+v", cc)
	}

	// No unit: unchanged behaviour, nothing recorded about units.
	d2 := -20.0
	plain, err := s.CreateAdjustment(ctx, AdjustmentInput{ItemID: f.item.ID, BinCode: f.bulkBin.Code, QtyDelta: &d2, Reason: strPtrT("spill")})
	if err != nil || plain.QtyAfter != 400 || plain.EnteredQty != nil {
		t.Fatalf("plain: %+v %v", plain, err)
	}

	// Unknown unit refused, balance untouched.
	d3 := -1.0
	if _, err := s.CreateAdjustment(ctx, AdjustmentInput{ItemID: f.item.ID, BinCode: f.bulkBin.Code, QtyDelta: &d3, UOM: "crate", Reason: strPtrT("x")}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); q != 400 {
		t.Fatalf("balance changed on a refused unit: %v", q)
	}
}

func strPtrT(v string) *string { return &v }

func TestBaseUnitChangeRescalesNameKeyedRecordsDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 600, 10)
	fid := uuid.NewString()
	if _, err := s.pool.Exec(ctx, `UPDATE wh_items SET finance_item_id = $2, name = $3 WHERE id = $1`, f.item.ID, fid, "Gap Beans "+f.suffix); err != nil {
		t.Fatal(err)
	}
	name := "Gap Beans " + f.suffix
	mk := func(table, itemText string) {
		var q string
		switch table {
		case "t":
			q = `INSERT INTO wh_stock_thresholds (item, current_qty, min_qty, reorder_qty) VALUES ($1, 600, 120, 300)`
		case "r":
			q = `INSERT INTO wh_returns (item, qty) VALUES ($1, 60)`
		}
		if _, err := s.pool.Exec(ctx, q, itemText); err != nil {
			t.Fatal(err)
		}
	}
	mk("t", "  "+name+" ") // matches, case and padding ignored
	mk("r", "GAP BEANS "+f.suffix)
	mk("t", name+" extra") // a different text: left alone
	mk("r", name+" extra")

	ch := finitems.BaseUnitChange{
		Item:     finitems.Item{ID: fid, Code: f.item.SKU, Name: name, UOM: "bag", Status: finitems.StatusActive},
		ChangeID: uuid.NewString(), OldUOM: "kg", NewUOM: "bag", OldPerNew: 60, QtyFactor: 1.0 / 60,
	}
	if out, err := s.ApplyBaseUnitChange(ctx, ch); err != nil || out != BaseUnitApplied {
		t.Fatalf("apply: %s %v", out, err)
	}
	var cur, mn, ro float64
	if err := s.pool.QueryRow(ctx, `SELECT current_qty, min_qty, reorder_qty FROM wh_stock_thresholds WHERE lower(btrim(item)) = lower($1)`, name).Scan(&cur, &mn, &ro); err != nil {
		t.Fatal(err)
	}
	if !near(cur, 10) || !near(mn, 2) || !near(ro, 5) {
		t.Fatalf("threshold: %v %v %v", cur, mn, ro)
	}
	var rq float64
	s.pool.QueryRow(ctx, `SELECT qty FROM wh_returns WHERE lower(btrim(item)) = lower($1)`, name).Scan(&rq)
	if !near(rq, 1) {
		t.Fatalf("return: %v", rq)
	}
	s.pool.QueryRow(ctx, `SELECT current_qty FROM wh_stock_thresholds WHERE item = $1`, name+" extra").Scan(&cur)
	s.pool.QueryRow(ctx, `SELECT qty FROM wh_returns WHERE item = $1`, name+" extra").Scan(&rq)
	if cur != 600 || rq != 60 {
		t.Fatalf("a different name was rescaled: %v %v", cur, rq)
	}

	// Replay does not rescale again.
	if out, _ := s.ApplyBaseUnitChange(ctx, ch); out != BaseUnitReplayed {
		t.Fatalf("replay: %s", out)
	}
	s.pool.QueryRow(ctx, `SELECT current_qty FROM wh_stock_thresholds WHERE lower(btrim(item)) = lower($1)`, name).Scan(&cur)
	if !near(cur, 10) {
		t.Fatalf("rescaled twice: %v", cur)
	}
}

func TestBaseUnitChangeSkipsAmbiguousNameDB(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)
	f.seed(t, s, ctx, f.bulkBin.Code, 600, 10)
	fid := uuid.NewString()
	name := "Twin Beans " + f.suffix
	if _, err := s.pool.Exec(ctx, `UPDATE wh_items SET finance_item_id = $2, name = $3 WHERE id = $1`, f.item.ID, fid, name); err != nil {
		t.Fatal(err)
	}
	// A second item with the same name (different case).
	if _, err := s.CreateItem(ctx, "TWIN-"+f.suffix, "TWIN beans "+f.suffix, "raw_material", "bulk", "kg", 0, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO wh_stock_thresholds (item, current_qty) VALUES ($1, 600)`, name); err != nil {
		t.Fatal(err)
	}
	ch := finitems.BaseUnitChange{
		Item:     finitems.Item{ID: fid, Code: f.item.SKU, Name: name, UOM: "bag", Status: finitems.StatusActive},
		ChangeID: uuid.NewString(), OldUOM: "kg", NewUOM: "bag", OldPerNew: 60, QtyFactor: 1.0 / 60,
	}
	if out, err := s.ApplyBaseUnitChange(ctx, ch); err != nil || out != BaseUnitApplied {
		t.Fatalf("apply: %s %v", out, err)
	}
	var cur float64
	s.pool.QueryRow(ctx, `SELECT current_qty FROM wh_stock_thresholds WHERE item = $1`, name).Scan(&cur)
	if cur != 600 {
		t.Fatalf("ambiguous name was rescaled: %v", cur)
	}
	// The item itself still rescaled.
	if q, _ := binQty(t, s, ctx, f.item.ID, f.bulkBin.Code); !near(q, 10) {
		t.Fatalf("balance: %v", q)
	}
}
