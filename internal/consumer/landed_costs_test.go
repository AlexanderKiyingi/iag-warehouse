package consumer

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

func landedEnv(t *testing.T) (*returnsEnv, string) {
	e := newReturnsEnv(t)
	e.st.SetCosting(true, "UGX")
	e.st.SetEventBus(events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}}))
	return e, "GRN-LC" + strings.ToUpper(uuid.NewString()[:8])
}

func (e *returnsEnv) landed(action, ref, grn string, lines ...any) {
	e.t.Helper()
	data := map[string]any{"landed_cost_id": ref, "landed_cost_no": "LC-1", "currency": "UGX"}
	if action == "posted" {
		data["receipts"] = []any{map[string]any{"grn_id": grn, "lines": lines}}
	}
	if err := e.c.handle(e.ctx, platformevents.Envelope{ID: uuid.NewString(), Type: "procurement.landed_cost." + action, Data: data}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *returnsEnv) avg() float64 {
	e.t.Helper()
	var v float64
	if err := e.pool.QueryRow(e.ctx, `SELECT avg_cost::float8 FROM wh_items WHERE sku = $1`, e.sku).Scan(&v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

// outcomes are the events sent for a landed cost, oldest first, as
// "outcome stock used unapplied".
func (e *returnsEnv) outcomes(ref string) []string {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT payload FROM wh_event_outbox WHERE event_type = 'warehouse.landed_cost.applied' AND event_key = $1 ORDER BY id`, ref)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body []byte
		var env struct {
			Data map[string]string `json:"data"`
		}
		if err := rows.Scan(&body); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(body, &env); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, strings.Join([]string{env.Data["outcome"], env.Data["stock_amount"], env.Data["used_amount"], env.Data["unapplied_amount"]}, " "))
	}
	return out
}

func (e *returnsEnv) want(ref string, avg float64, outcomes ...string) {
	e.t.Helper()
	if got := e.avg(); got != avg {
		e.t.Errorf("average cost = %v, want %v", got, avg)
	}
	if got := strings.Join(e.outcomes(ref), " | "); got != strings.Join(outcomes, " | ") {
		e.t.Errorf("sent %q, want %q", got, strings.Join(outcomes, " | "))
	}
}

func (e *returnsEnv) line(amount float64) map[string]any {
	// As procurement sends it: money is text.
	return map[string]any{"sku": e.sku, "amount": strconv.FormatFloat(amount, 'f', 2, 64)}
}

func (e *returnsEnv) postReceipt(r models.Receipt) {
	e.t.Helper()
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *returnsEnv) setStock(qty float64) {
	e.t.Helper()
	id, err := e.st.GetItemIDBySKU(e.ctx, e.sku)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateAdjustment(e.ctx, store.AdjustmentInput{ItemID: id, BinCode: e.bin, QtyAfter: qty}); err != nil {
		e.t.Fatal(err)
	}
}

// The cost lands on what is still here; the rest is for units already used.
func TestLandedCostRaisesTheValueOfStockStillHere(t *testing.T) {
	e, grn := landedEnv(t)
	ref := uuid.NewString()
	e.postReceipt(e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0}))
	e.setStock(4)
	e.landed("posted", ref, grn, e.line(50))
	e.want(ref, 105, "applied 20.00 30.00 0.00")
	e.landed("posted", ref, grn, e.line(50)) // delivered twice
	e.want(ref, 105, "applied 20.00 30.00 0.00")

	e.setStock(2)
	e.landed("cancelled", ref, grn)
	e.landed("cancelled", ref, grn)
	e.want(ref, 100, "applied 20.00 30.00 0.00", "reversed -10.00 -40.00 0.00")
}

// Goods already sent back to the supplier carry none of it.
func TestLandedCostIgnoresUnitsSentBack(t *testing.T) {
	e, grn := landedEnv(t)
	ref := uuid.NewString()
	e.postReceipt(e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0}))
	if err := e.sendReturn("R-"+grn, grn, 5); err != nil {
		t.Fatal(err)
	}
	e.landed("posted", ref, grn, e.line(50))
	e.want(ref, 110, "applied 50.00 0.00 0.00")
}

// Costs known before the goods are put away wait for the receipt.
func TestLandedCostWaitsForTheReceipt(t *testing.T) {
	e, grn := landedEnv(t)
	ref := uuid.NewString()
	e.landed("posted", ref, grn, e.line(50))
	r := e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0})
	e.want(ref, 0)
	e.postReceipt(r)
	e.want(ref, 105, "applied 50.00 0.00 0.00")
}

func TestLandedCostCancelledWhileWaiting(t *testing.T) {
	e, grn := landedEnv(t)
	ref := uuid.NewString()
	e.landed("posted", ref, grn, e.line(50))
	e.landed("cancelled", ref, grn)
	e.postReceipt(e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0}))
	e.want(ref, 100, "cancelled 0.00 0.00 0.00")
}

// With stock values off nothing is booked anywhere, and Procurement is told.
func TestLandedCostWithStockValuesOff(t *testing.T) {
	e, grn := landedEnv(t)
	e.st.SetCosting(false, "UGX")
	ref := uuid.NewString()
	e.postReceipt(e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0}))
	e.landed("posted", ref, grn, e.line(50))
	e.want(ref, 0, "not_applied 0.00 0.00 50.00")
}

// What cannot be tied to stock is reported, not expensed.
func TestLandedCostForAnItemNotReceived(t *testing.T) {
	e, grn := landedEnv(t)
	ref := uuid.NewString()
	e.postReceipt(e.grnEvent(grn, "UGX", 100, map[string]any{"qty": 10.0}))
	e.landed("posted", ref, grn, e.line(50), map[string]any{"sku": "NO-SUCH", "amount": "7.00"})
	e.want(ref, 105, "applied 50.00 0.00 7.00")
}

// An amount nobody can read goes to a person, not into thin air.
func TestLandedCostWithAnUnreadableAmount(t *testing.T) {
	e, grn := landedEnv(t)
	err := e.c.handle(e.ctx, platformevents.Envelope{ID: uuid.NewString(), Type: "procurement.landed_cost.posted", Data: map[string]any{
		"landed_cost_id": uuid.NewString(), "receipts": []any{map[string]any{"grn_id": grn, "lines": []any{map[string]any{"sku": e.sku, "amount": "a lot"}}}}}})
	var permanent *platformevents.PermanentError
	if !errors.As(err, &permanent) {
		t.Fatalf("got %v, want it sent to the dead letters", err)
	}
}

// Five dollars is not five shillings.
func TestReceiptInAnotherCurrencyIsValuedInBase(t *testing.T) {
	e, grn := landedEnv(t)
	receive := func(grn string, rate any) {
		data := map[string]any{"grn_id": grn, "po_id": "PO-1", "currency": "USD", "lines": []any{map[string]any{
			"sku": e.sku, "qty": 10.0, "uom": "pcs", "bin_code": e.bin, "unit_price": 5.0}}}
		if rate != nil {
			data["fx_rate_to_base"] = rate
		}
		if err := e.c.handle(e.ctx, platformevents.Envelope{ID: uuid.NewString(), Type: "procurement.grn.posted", Data: data}); err != nil {
			t.Fatal(err)
		}
		e.post(grn)
	}
	receive(grn, 3700.0)
	if got := e.avg(); got != 18500 {
		t.Fatalf("average = %v, want 18500", got)
	}
	receive(grn+"-2", nil)
	if got := e.avg(); got != 18500 {
		t.Fatalf("a price with no rate changed the average to %v", got)
	}
}
