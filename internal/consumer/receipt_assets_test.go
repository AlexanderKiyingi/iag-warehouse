package consumer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

// assetEnv is a warehouse where the returns item is in a category marked as
// fixed assets from 500 up.
func assetEnv(t *testing.T) *returnsEnv {
	e := newReturnsEnv(t)
	code := "FA-" + strings.ToUpper(uuid.NewString()[:8])
	if _, err := e.st.CreateStockCategory(e.ctx, models.StockCategory{Code: code, Name: "Machines " + code, MaterialClass: "equipment", TrackingMode: "serial",
		FixedAsset: true, FixedAssetMinCost: 500}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(e.ctx, `UPDATE wh_items SET category_code = $2, material_class = 'equipment' WHERE sku = $1`, e.sku, code); err != nil {
		t.Fatal(err)
	}
	e.st.SetEventBus(events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}}))
	e.st.SetReceiptAssets(true)
	return e
}

func (e *returnsEnv) grnEvent(grn, currency string, price float64, line map[string]any) models.Receipt {
	e.t.Helper()
	l := map[string]any{"sku": e.sku, "qty": 2.0, "uom": "pcs", "bin_code": e.bin, "unit_price": price}
	for k, v := range line {
		l[k] = v
	}
	if err := e.c.handle(e.ctx, platformevents.Envelope{ID: "evt-" + grn, Type: "procurement.grn.posted",
		Data: map[string]any{"grn_id": grn, "po_id": "PO-1", "currency": currency, "lines": []any{l}}}); err != nil {
		e.t.Fatal(err)
	}
	var id uuid.UUID
	if err := e.pool.QueryRow(e.ctx, `SELECT id FROM wh_receipts WHERE grn_id = $1`, grn).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	r, err := e.st.GetReceipt(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *returnsEnv) receivedEvents(tags ...string) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	for _, tag := range tags {
		var body []byte
		if err := e.pool.QueryRow(e.ctx, `SELECT payload FROM wh_event_outbox WHERE event_type = 'warehouse.asset.received' AND event_key = $1`, tag).Scan(&body); err != nil {
			e.t.Fatalf("%s: %v", tag, err)
		}
		var env struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, env.Data)
	}
	return out
}

func TestMachinesOnAReceiptBecomeAssets(t *testing.T) {
	e := assetEnv(t)
	sfx := strings.ToUpper(uuid.NewString()[:6])
	r := e.grnEvent("GRN-A"+sfx, "UGX", 1000.005, map[string]any{"stockable": true})
	if len(r.Lines) != 1 || !r.Lines[0].NeedsAssetTags {
		t.Fatalf("lines = %+v", r.Lines)
	}
	line := r.Lines[0].ID
	// Without its tags nothing is posted.
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil); !errors.Is(err, store.ErrInvalidArgument) {
		t.Fatalf("no tags err = %v", err)
	}
	a, b := "RM1-"+sfx, "RM2-"+sfx
	units := []store.ReceivedUnit{{LineID: line, Tag: a, Serial: "S1"}, {LineID: line, Tag: b}}
	got, err := e.st.PostReceipt(e.ctx, r.ID, nil, units...)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.ReceiptPosted || got.Lines[0].NeedsAssetTags || strings.Join(got.Lines[0].AssetTags, ",") != a+","+b {
		t.Fatalf("posted = %+v", got)
	}
	// Assets, not stock as well.
	if q := e.onHand(); q != 0 {
		t.Errorf("on hand = %v, want 0", q)
	}
	asset, err := e.st.GetAssetByTag(e.ctx, a)
	if err != nil || asset.CurrentBinID == nil || asset.SerialNo == nil || *asset.SerialNo != "S1" {
		t.Fatalf("asset = %+v, %v", asset, err)
	}
	ev := e.receivedEvents(a, b)
	if ev[0]["cost"] != "1000.00" || ev[1]["cost"] != "1000.01" || ev[0]["stockable"] != true || ev[0]["grn_event_id"] != "evt-GRN-A"+sfx || ev[0]["currency"] != "UGX" {
		t.Errorf("events = %v", ev)
	}
	// Posting again changes nothing.
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil, units...); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT COUNT(*) FROM wh_event_outbox WHERE event_type = 'warehouse.asset.received' AND event_key = ANY($1)`, []string{a, b}).Scan(&n); err != nil || n != 2 {
		t.Errorf("events after a second post = %d, %v", n, err)
	}
	// A tag already in Stores is refused, and the whole receipt stays a draft.
	r2 := e.grnEvent("GRN-B"+sfx, "UGX", 900, map[string]any{"stockable": false})
	l2 := r2.Lines[0].ID
	if _, err := e.st.PostReceipt(e.ctx, r2.ID, nil, store.ReceivedUnit{LineID: l2, Tag: "RM9-" + sfx}, store.ReceivedUnit{LineID: l2, Tag: a}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("taken tag err = %v", err)
	}
	if again, _ := e.st.GetReceipt(e.ctx, r2.ID); again.Status != models.ReceiptDraft {
		t.Errorf("status = %s", again.Status)
	}
	if _, err := e.st.GetAssetByTag(e.ctx, "RM9-"+sfx); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("half a receipt was kept: %v", err)
	}
	// A machine sent back is not in stock to take out: the note names the tags.
	if err := e.sendReturn("R-"+sfx, "GRN-A"+sfx, 1); err != nil {
		t.Fatal(err)
	}
	if ret := e.status("R-" + sfx); ret.Status != store.ReturnShort || !strings.Contains(ret.Lines[0].Note, a) {
		t.Errorf("return = %+v", ret)
	}
}

func TestReceiptLinesThatStayStock(t *testing.T) {
	e := assetEnv(t)
	sfx := uuid.NewString()[:6]
	yes := map[string]any{"stockable": true}
	for name, tc := range map[string]struct {
		currency string
		price    float64
		line     map[string]any
		asset    bool
	}{
		"below the least cost":           {"UGX", 499, yes, false},
		"at the least cost":              {"UGX", 500, yes, true},
		"a dollar price is not compared": {"USD", 20, yes, true},
		"no price":                       {"UGX", 0, yes, true},
		"procurement did not say":        {"UGX", 900, nil, false},
	} {
		r := e.grnEvent("G-"+name+sfx, tc.currency, tc.price, tc.line)
		if r.Lines[0].NeedsAssetTags != tc.asset {
			t.Errorf("%s: needs tags = %v", name, r.Lines[0].NeedsAssetTags)
		}
	}
	// Switched off, everything is stock as before.
	e.st.SetReceiptAssets(false)
	r := e.grnEvent("G-OFF"+sfx, "UGX", 900, yes)
	if r.Lines[0].NeedsAssetTags {
		t.Error("asked for tags while off")
	}
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	if q := e.onHand(); q != 2 {
		t.Errorf("on hand = %v, want 2", q)
	}
	// Events off: refused rather than Finance never hearing of it.
	e.st.SetReceiptAssets(true)
	r = e.grnEvent("G-NOBUS"+sfx, "UGX", 900, yes)
	e.st.SetEventBus(nil)
	l := r.Lines[0].ID
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil, store.ReceivedUnit{LineID: l, Tag: "X1" + sfx}, store.ReceivedUnit{LineID: l, Tag: "X2" + sfx}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("no bus err = %v", err)
	}
	// Only equipment can be marked.
	if _, err := e.st.CreateStockCategory(e.ctx, models.StockCategory{Code: "BAD" + sfx, Name: "Bad " + sfx, MaterialClass: "consumable", TrackingMode: "bulk", FixedAsset: true}); !errors.Is(err, store.ErrInvalidArgument) {
		t.Errorf("consumable marked: %v", err)
	}
}
