package consumer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

type fakeAlerts struct {
	calls []map[string]string
	keys  []string
}

func (f *fakeAlerts) PublishAlertTo(_ context.Context, _, audience, _, templateID string, vars map[string]string, key string) {
	f.calls = append(f.calls, map[string]string{"audience": audience, "template": templateID, "Title": vars["Title"], "Body": vars["Body"]})
	f.keys = append(f.keys, key)
}

func TestUnmatchedGRNNotesListsEveryLine(t *testing.T) {
	got := store.UnmatchedGRNNotes("GRN-7", []store.UnmatchedGRNLine{
		{SKU: "SKU-0041", Qty: 5, UOM: "kg", Reason: "no item has this SKU"},
		{ItemID: "not-a-uuid", Qty: 2, Reason: "the item id is not valid"},
		{Qty: 1, Reason: "the line names no item"},
	})
	for _, want := range []string{"NOT RECEIVED: 3 line(s) on GRN GRN-7", "SKU-0041 × 5 kg (no item has this SKU)", "not-a-uuid × 2 (the item id is not valid)", "a line with no item × 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("note missing %q:\n%s", want, got)
		}
	}
	if store.UnmatchedGRNNotes("GRN-7", nil) != "" {
		t.Error("no unmatched lines should give no note")
	}
}

// A GRN line whose SKU the warehouse does not know is no longer dropped
// without a trace: the matched lines are received, the receipt notes name the
// missing line, and the stores desk is alerted once.
//
//	WAREHOUSE_TEST_DB=... go test ./internal/consumer
func TestGRNWithUnknownSKUIsNotedAndAlerted(t *testing.T) {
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
	defer pool.Close()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)

	stamp := time.Now().Format("150405.000000")
	sfx := strings.ReplaceAll(stamp, ".", "")
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "FAC-" + sfx, Name: "Mill " + sfx, SiteType: "mill"})
	if err != nil {
		t.Fatal(err)
	}
	zone, err := st.CreateZone(ctx, fac.Code, "ZR-"+sfx, "Receiving", "receiving", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBin(ctx, zone.Code, "RECV-"+sfx, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	known := "GRNOK-" + stamp
	if _, err := st.CreateItem(ctx, known, "Known part", "spare_part", "bulk", "pcs", 0, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	alerts := &fakeAlerts{}
	c := New(Config{Alerts: alerts}, st)

	grnID := "GRN-T-" + stamp
	event := map[string]any{
		"grn_id": grnID,
		"po_id":  "PO-T-" + stamp,
		"lines": []any{
			map[string]any{"sku": known, "qty": float64(3), "uom": "pcs"},
			map[string]any{"sku": "TYPO-" + stamp, "qty": float64(5), "uom": "kg"},
			map[string]any{"qty": float64(1)},
		},
	}
	if err := c.handleGRNPosted(ctx, event); err != nil {
		t.Fatal(err)
	}

	var notes string
	var lines int
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(r.notes, ''), (SELECT count(*) FROM wh_receipt_lines l WHERE l.receipt_id = r.id)
		FROM wh_receipts r WHERE r.grn_id = $1`, grnID).Scan(&notes, &lines); err != nil {
		t.Fatal(err)
	}
	if lines != 1 {
		t.Errorf("received lines = %d, want 1 (the known SKU)", lines)
	}
	if !strings.Contains(notes, "NOT RECEIVED: 2 line(s)") || !strings.Contains(notes, "TYPO-"+stamp+" × 5 kg (no item has this SKU)") {
		t.Errorf("receipt notes do not name the missing lines:\n%s", notes)
	}
	if len(alerts.calls) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alerts.calls))
	}
	a := alerts.calls[0]
	if a["template"] != "warehouse.alert" || a["audience"] != "approvals.warehouse" || !strings.Contains(a["Title"], "2 line(s) not received") || a["Body"] != notes {
		t.Errorf("alert = %+v", a)
	}
	if alerts.keys[0] != "warehouse-grn-unmatched-"+grnID {
		t.Errorf("alert key = %q", alerts.keys[0])
	}
}
