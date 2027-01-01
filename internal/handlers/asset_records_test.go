package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/ctxkeys"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

// An asset is added in Stores without a stock item, Finance says which fixed
// asset it is or that it is not one, and each side is held to its own part.
// Requires WAREHOUSE_TEST_DB.
func TestAssetsAddedHereAreClaimedByFinance(t *testing.T) {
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
	st := store.New(pool)
	x := strings.ToUpper(uuid.NewString()[:8])
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "RF-" + x, Name: "Store " + x, SiteType: "mill"})
	must(err)
	zone, err := st.CreateZone(ctx, fac.Code, "RZ-"+x, "Stores", "receiving", nil)
	must(err)
	bin := "RB-" + x
	_, err = st.CreateBin(ctx, zone.Code, bin, nil, nil, nil)
	must(err)

	fixed := "ME-" + x
	api := &API{Cfg: &config.Config{}, Store: st, FinanceAssets: fakeTags{taken: fixed}}
	gin.SetMode(gin.TestMode)
	call := func(perm, method, path, body string, want int) map[string]any {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(ctxkeys.Claims, &authclient.Claims{Permissions: []string{perm}, Name: "Grace"})
			c.Set(ctxkeys.Permissions, []string{perm})
		})
		registerAssetRecordRoutes(r.Group(""), api)
		r.GET("/assets", api.ListAssets)
		r.GET("/catalogue", api.StaffCatalogue)
		r.POST("/assets/:tag/check-out", api.CheckOutAsset)
		r.GET("/assets/checked-out", api.ListAssetsOut)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != want {
			t.Fatalf("%s %s as %s = %d %v, want %d", method, path, perm, w.Code, out, want)
		}
		return out
	}
	const stores, finance = "warehouse.add_asset", "finance.run_depreciation"
	says := func(out map[string]any, words string) {
		t.Helper()
		if msg, _ := out["error"].(string); !strings.Contains(msg, words) {
			t.Fatalf("said %q, want %q", msg, words)
		}
	}
	waiting := func(tag string) map[string]any {
		t.Helper()
		for _, i := range call(finance, "GET", "/finance-claims", "", 200)["items"].([]any) {
			if row := i.(map[string]any); row["asset_tag"] == tag {
				return row
			}
		}
		return nil
	}

	// Each side is kept to its own part.
	call("warehouse.view_asset", "POST", "/assets", `{"name":"Generator"}`, 403)
	call(stores, "GET", "/finance-claims", "", 403)
	call(finance, "POST", "/assets", `{"name":"Generator"}`, 403)

	// What cannot be right is refused in words.
	says(call(stores, "POST", "/assets", `{"name":"  "}`, 400), "Say what the asset is")
	says(call(stores, "POST", "/assets", `{"name":"Generator","cost":"about 5m"}`, 400), "cost must be an amount")
	says(call(stores, "POST", "/assets", `{"name":"Generator","bought_on":"2999-01-01"}`, 400), "future")
	says(call(stores, "POST", "/assets", `{"name":"Generator","bin_code":"NOPE-`+x+`"}`, 400), "There is no bin")
	says(call(stores, "POST", "/assets", `{"name":"Generator","bin_code":"`+bin+`","department":"Fleet"}`, 400), "not both")

	// Added in the store: it gets a number, and can be handed out.
	gen := call(stores, "POST", "/assets", `{"name":"Generator `+x+`","bin_code":"`+bin+`","cost":"12,500,000","bought_on":"2026-03-01","serial_no":"G-77"}`, 201)
	tag, _ := gen["asset_tag"].(string)
	if !regexp.MustCompile(`^AST-\d{4}-\d{6}$`).MatchString(tag) || gen["cost"] != "12500000.00" || gen["currency"] != "UGX" ||
		gen["finance_state"] != "waiting" || gen["added_by"] != "Grace" || gen["bin_code"] != bin || gen["item_id"] != nil {
		t.Fatalf("added = %v", gen)
	}
	cat := false
	for _, i := range call(stores, "GET", "/catalogue", "", 200)["assets"].([]any) {
		cat = cat || i.(map[string]any)["tag"] == tag
	}
	if !cat {
		t.Fatal("an asset with no stock item cannot be handed out")
	}
	// Added where it is used: it is out with that department.
	press := call(stores, "POST", "/assets", `{"asset_tag":"pr-`+x+`","name":"Press `+x+`","department":"Fleet"}`, 201)
	if press["asset_tag"] != "PR-"+x || press["department"] != "Fleet" || press["checked_out_at"] == nil {
		t.Fatalf("press = %v", press)
	}
	says(call(stores, "POST", "/assets", `{"asset_tag":"PR-`+x+`","name":"Other"}`, 409), "already on another asset")

	// Finance sees both, and links one to the asset it has.
	if waiting(tag) == nil || waiting("PR-"+x) == nil {
		t.Fatal("Finance does not see them")
	}
	says(call(finance, "POST", "/finance-claims/"+tag+"/claim", `{"asset_ref":"NONE"}`, 400), "Finance has no asset NONE")
	says(call(finance, "POST", "/finance-claims/"+tag+"/claim", `{"asset_ref":"GONE"}`, 409), "disposed in Finance")
	for range 2 { // asked twice: the same answer
		if got := call(finance, "POST", "/finance-claims/"+tag+"/claim", `{"asset_ref":"`+fixed+`"}`, 200); got["finance_state"] != "claimed" || got["finance_asset_ref"] != fixed {
			t.Fatalf("claimed = %v", got)
		}
	}
	if waiting(tag) != nil {
		t.Fatal("a claimed asset still waits")
	}
	says(call(finance, "POST", "/finance-claims/PR-"+x+"/claim", `{"asset_ref":"`+fixed+`"}`, 409), "already linked to "+tag)
	says(call(finance, "POST", "/finance-claims/"+tag+"/not-an-asset", `{"reason":"x"}`, 409), "Finance already has")

	// Claimed: its cost is Finance's, its details stay Stores', and it is not removed.
	says(call(stores, "PATCH", "/assets/"+tag, `{"cost":"1"}`, 409), "changed there")
	if got := call(stores, "PATCH", "/assets/"+tag, `{"place":"Behind the mill"}`, 200); got["place"] != "Behind the mill" || got["cost"] != "12500000.00" || got["serial_no"] != "G-77" {
		t.Fatalf("edited = %v", got)
	}
	says(call(stores, "POST", "/assets/"+tag+"/remove", `{"reason":"mistake"}`, 409), "dispose of it")

	// Not a fixed asset: a reason, seen in Stores, which can ask again.
	pr := "/finance-claims/PR-" + x
	says(call(finance, "POST", pr+"/not-an-asset", `{}`, 400), "Say why")
	if got := call(finance, "POST", pr+"/not-an-asset", `{"reason":"Too small"}`, 200); got["finance_state"] != "not_asset" || got["finance_reason"] != "Too small" {
		t.Fatalf("refused = %v", got)
	}
	if got := call(stores, "POST", "/assets/PR-"+x+"/send-to-finance", "", 200); got["finance_state"] != "waiting" || got["finance_reason"] != "" {
		t.Fatalf("sent again = %v", got)
	}

	// Removed with a reason: gone from Finance's list and from who holds what,
	// and its tag is not given out again.
	says(call(stores, "PATCH", "/assets/PR-"+x, `{"name":""}`, 400), "Say what the asset is")
	says(call(stores, "POST", "/assets/PR-"+x+"/remove", `{}`, 400), "Say why")
	call(stores, "POST", "/assets/PR-"+x+"/remove", `{"reason":"Entered twice"}`, 200)
	if waiting("PR-"+x) != nil {
		t.Fatal("a removed asset still waits")
	}
	for _, i := range call(stores, "GET", "/assets/checked-out", "", 200)["items"].([]any) {
		if i.(map[string]any)["tag"] == "PR-"+x {
			t.Fatal("a removed asset is still held")
		}
	}
	says(call(stores, "PATCH", "/assets/PR-"+x, `{"place":"x"}`, 409), "no longer in use")

	// An asset with no stock item leaves the store and is disposed of like any other.
	call(stores, "POST", "/assets/"+tag+"/check-out", `{"to_department":"Maintenance"}`, 200)
	if d, err := st.DisposeAsset(ctx, store.DisposeAssetInput{AssetTag: tag, Method: "scrap", Reason: "Burnt"}, false); err != nil || d.Status != "executed" {
		t.Fatalf("disposed = %v %v", d.Status, err)
	}
}
