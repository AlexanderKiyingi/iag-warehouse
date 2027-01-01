package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

type fakeTags struct {
	taken string
	err   error
	aucOn bool
}

func (f fakeTags) UnderConstructionOn(context.Context) (bool, error) { return f.aucOn, f.err }

func (f fakeTags) Taken(_ context.Context, tag string) (bool, error) { return tag == f.taken, f.err }

func (f fakeTags) Status(_ context.Context, ref string) (string, error) {
	if ref == "GONE" {
		return "disposed", nil
	}
	if ref == f.taken {
		return "active", f.err
	}
	return "", f.err
}

// Posting a machine asks Finance about its tag first, and posts nothing unless
// Finance answers that it is free. Requires WAREHOUSE_TEST_DB.
func TestPostReceiptChecksTagsWithFinance(t *testing.T) {
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB not set")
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
	st.SetEventBus(events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}}))
	st.SetReceiptAssets(true)
	x := strings.ToUpper(uuid.NewString()[:8])
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "F" + x, Name: "Site " + x, SiteType: "mill"})
	must(err)
	zone, err := st.CreateZone(ctx, fac.Code, "Z"+x, "Receiving", "receiving", nil)
	must(err)
	_, err = st.CreateBin(ctx, zone.Code, "B"+x, nil, nil, nil)
	must(err)
	_, err = st.CreateItem(ctx, "I"+x, "Roaster", "equipment", "serial", "pcs", 0, nil, "", nil)
	must(err)
	_, err = st.CreateStockCategory(ctx, models.StockCategory{Code: "C" + x, Name: "Machines " + x, MaterialClass: "equipment", TrackingMode: "serial", FixedAsset: true})
	must(err)
	_, err = pool.Exec(ctx, `UPDATE wh_items SET category_code = $2 WHERE sku = $1`, "I"+x, "C"+x)
	must(err)
	item, err := st.GetItemIDBySKU(ctx, "I"+x)
	must(err)
	yes := true
	r, err := st.CreateDraftReceiptFromGRNEvent(ctx, "GRN"+x, "PO1", []store.ReceiptLineInput{{ItemID: item, Qty: 1, UOM: "pcs", BinCode: "B" + x, UnitCost: 900, GRNStockable: &yes}},
		nil, store.GRNSource{EventID: "evt" + x, Currency: "UGX"})
	must(err)

	gin.SetMode(gin.TestMode)
	post := func(tags AssetTags, body string) (int, string) {
		e := gin.New()
		e.POST("/receipts/:id/post", (&API{Store: st, FinanceAssets: tags}).PostReceipt)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/receipts/"+r.ID.String()+"/post", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		e.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	good := `{"assets":[{"line_id":"` + r.Lines[0].ID.String() + `","asset_tag":"t` + x + `","serial_no":"9"}]}`
	for name, tc := range map[string]struct {
		tags AssetTags
		body string
		want int
	}{
		"no tag":              {fakeTags{}, "", 400},
		"bad tag":             {fakeTags{}, strings.Replace(good, `"t`, `"t/`, 1), 400},
		"finance has the tag": {fakeTags{taken: "T" + x}, good, 409},
		"finance is down":     {fakeTags{err: errors.New("down")}, good, 502},
		"finance not set up":  {nil, good, 503},
	} {
		if code, body := post(tc.tags, tc.body); code != tc.want {
			t.Errorf("%s = %d %s, want %d", name, code, body, tc.want)
		}
	}
	got, err := st.GetReceipt(ctx, r.ID)
	must(err)
	if got.Status != models.ReceiptDraft {
		t.Fatalf("a refused posting left it %s", got.Status)
	}
	if l := got.Lines[0]; !l.NeedsAssetTags || l.ItemSKU != "I"+x || l.ItemName != "Roaster" {
		t.Fatalf("line = %+v", l)
	}
	if code, body := post(fakeTags{}, good); code != 200 || !strings.Contains(body, `"asset_tags":["T`+x+`"]`) {
		t.Fatalf("good = %d %s", code, body)
	}
	// Sent again after Finance has the asset, it is still the same answer.
	if code, _ := post(fakeTags{taken: "T" + x}, good); code != 200 {
		t.Errorf("again = %d", code)
	}
}
