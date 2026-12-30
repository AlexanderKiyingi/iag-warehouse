package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/ctxkeys"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

// Receiving machines as assets is turned on in Settings, only once Finance can
// take them, and Finance's people may mark the categories without rights over
// the item list. Requires WAREHOUSE_TEST_DB.
func TestReceivedAssetsSetting(t *testing.T) {
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB not set")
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
	reset := func() {
		_, _ = pool.Exec(context.Background(), `UPDATE wh_received_assets_setting SET enabled = NULL, updated_at = NULL, updated_by = ''`)
	}
	reset()
	t.Cleanup(reset)
	st := store.New(pool)
	x := strings.ToUpper(uuid.NewString()[:8])
	for code, class := range map[string]string{"M" + x: models.MaterialEquipment, "S" + x: "spare_part"} {
		if _, err := st.CreateStockCategory(ctx, models.StockCategory{Code: code, Name: "Cat " + code, MaterialClass: class, TrackingMode: "serial"}); err != nil {
			t.Fatal(err)
		}
	}
	bus := events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}})
	api := &API{Cfg: &config.Config{BaseCurrency: "UGX"}, Store: st, Bus: bus}
	gin.SetMode(gin.TestMode)
	call := func(method, path, body string, perms ...string) (int, map[string]any) {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(ctxkeys.Claims, &authclient.Claims{Permissions: perms, Email: "stores@example.com"})
			c.Set(ctxkeys.Permissions, perms)
		})
		registerReceivedAssetsRoutes(r.Group(""), api)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	const base, stores, finance = "/settings/received-assets", "warehouse.change_item", "finance.run_depreciation"

	if code, out := call("GET", base, "", "warehouse.view_item"); code != 200 || out["enabled"] != false || out["source"] != "default" {
		t.Fatalf("before anyone saves = %d %v", code, out)
	}
	if code, _ := call("GET", base, "", "fleet.view_vehicle"); code != http.StatusForbidden {
		t.Fatalf("an outsider read it: %d", code)
	}

	// On is refused until Finance is connected, reachable and ready.
	for _, c := range []struct {
		fin  AssetTags
		want int
	}{{nil, 409}, {fakeTags{err: errors.New("down")}, 502}, {fakeTags{}, 409}} {
		api.FinanceAssets = c.fin
		if code, out := call("PUT", base, `{"enabled":true}`, stores); code != c.want || out["error"] == "" {
			t.Fatalf("on with %+v = %d %v, want %d", c.fin, code, out, c.want)
		}
	}
	if on, _ := st.GetReceivedAssetsSetting(ctx); on.Saved {
		t.Fatal("a refused save was kept")
	}
	api.FinanceAssets = fakeTags{aucOn: true}
	if code, _ := call("PUT", base, `{"enabled":true}`, finance); code != http.StatusForbidden {
		t.Fatalf("finance turned Stores' switch on: %d", code)
	}
	if code, out := call("PUT", base, `{"enabled":true}`, stores); code != 200 || out["enabled"] != true || out["source"] != "settings" || out["updated_by"] != "stores@example.com" {
		t.Fatalf("on = %d %v", code, out)
	}

	// Off always works, and beats a deployment that says on.
	st.SetReceiptAssets(true)
	api.FinanceAssets = nil
	if code, out := call("PUT", base, `{"enabled":false}`, stores); code != 200 || out["enabled"] != false {
		t.Fatalf("off = %d %v", code, out)
	}

	// Finance marks a category; only equipment is offered or taken.
	code, out := call("PATCH", base+"/categories/M"+x, `{"fixed_asset":true,"fixed_asset_min_cost":1000000}`, finance)
	found := false
	for _, c := range out["categories"].([]any) {
		m := c.(map[string]any)
		if m["code"] == "S"+x {
			t.Fatal("a spare part category was offered")
		}
		found = found || (m["code"] == "M"+x && m["fixed_asset"] == true && m["fixed_asset_min_cost"] == float64(1000000))
	}
	if code != 200 || !found {
		t.Fatalf("mark = %d %v", code, out)
	}
	for path, want := range map[string]int{"/categories/S" + x: 400, "/categories/NONE" + x: 404} {
		if code, out := call("PATCH", base+path, `{"fixed_asset":true}`, finance); code != want {
			t.Fatalf("PATCH %s = %d %v, want %d", path, code, out, want)
		}
	}
	if code, _ := call("PATCH", base+"/categories/M"+x, `{"fixed_asset":false}`, "finance.view_ledger"); code != http.StatusForbidden {
		t.Fatalf("a finance reader marked a category: %d", code)
	}
}
