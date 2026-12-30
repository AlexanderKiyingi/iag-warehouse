package handlers

import (
	"context"
	"encoding/json"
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
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

// An asset handed to the wrong department comes back to the bin it left; what
// HR issued to a person is returned by HR only. Requires WAREHOUSE_TEST_DB.
func TestAssetsOutAndReturned(t *testing.T) {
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
	fac, err := st.CreateFacility(ctx, store.CreateFacilityInput{Code: "AF-" + x, Name: "Store " + x, SiteType: "mill"})
	must(err)
	zone, err := st.CreateZone(ctx, fac.Code, "AZ-"+x, "Stores", "receiving", nil)
	must(err)
	bin := "AB-" + x
	_, err = st.CreateBin(ctx, zone.Code, bin, nil, nil, nil)
	must(err)
	item, err := st.CreateItem(ctx, "RST-"+x, "Roaster "+x, "equipment", "serial", "ea", 0, nil, "", nil)
	must(err)
	machine, laptop := "ME-"+x, "LT-"+x
	for _, tag := range []string{machine, laptop} {
		_, err = st.CreateAsset(ctx, tag, nil, item.ID, &bin, "good", nil)
		must(err)
	}

	api := &API{Cfg: &config.Config{}, Store: st}
	gin.SetMode(gin.TestMode)
	call := func(method, path, body, caller string) (int, map[string]any) {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) {
			claims := &authclient.Claims{}
			if caller == "service" {
				claims.PrincipalType = authclient.PrincipalService
			}
			c.Set(ctxkeys.Claims, claims)
		})
		r.GET("/assets/checked-out", api.ListAssetsOut)
		r.POST("/assets/:tag/check-in", api.CheckInAsset)
		r.POST("/assets/:tag/check-out", api.CheckOutAsset)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	held := func(tag string) map[string]any {
		t.Helper()
		code, out := call("GET", "/assets/checked-out", "", "")
		if code != 200 {
			t.Fatalf("list = %d %v", code, out)
		}
		for _, i := range out["items"].([]any) {
			if row := i.(map[string]any); row["tag"] == tag {
				return row
			}
		}
		return nil
	}

	if held(machine) != nil {
		t.Fatal("an asset in a bin is listed as out")
	}
	if code, out := call("POST", "/assets/"+machine+"/check-in", "", ""); code != 409 || out["error"] != machine+" is already in the store" {
		t.Fatalf("returning what is in the store = %d %v", code, out)
	}
	if code, out := call("POST", "/assets/"+machine+"/check-out", `{"to_department":"Finance"}`, ""); code != 200 {
		t.Fatalf("hand over = %d %v", code, out)
	}
	row := held(machine)
	if row == nil || row["department"] != "Finance" || row["return_bin"] != bin || row["issued_by_hr"] != false || row["name"] != "Roaster "+x {
		t.Fatalf("held = %v", row)
	}
	if code, out := call("POST", "/assets/"+machine+"/check-in", "", ""); code != 200 {
		t.Fatalf("return = %d %v", code, out)
	}
	a, err := st.GetAssetByTag(ctx, machine)
	must(err)
	b, _, err := st.GetBinByCode(ctx, bin)
	must(err)
	if a.CurrentBinID == nil || *a.CurrentBinID != b.ID || held(machine) != nil {
		t.Fatalf("after the return: bin %v, still out %v", a.CurrentBinID, held(machine))
	}

	_, err = st.IssueToStaff(ctx, store.StaffIssueInput{EmployeeNo: "E1", Name: "Ann Test", Department: "Finance", Tags: []string{laptop}})
	must(err)
	if row := held(laptop); row == nil || row["issued_by_hr"] != true || row["custodian"] != "Ann Test" {
		t.Fatalf("issued by HR = %v", row)
	}
	if code, out := call("POST", "/assets/"+laptop+"/check-in", "", ""); code != 409 || !strings.Contains(out["error"].(string), "HR issued "+laptop+" to Ann Test") {
		t.Fatalf("a person returning HR's = %d %v", code, out)
	}
	if code, out := call("POST", "/assets/"+laptop+"/check-in", "{}", "service"); code != 200 {
		t.Fatalf("HR returning it = %d %v", code, out)
	}

	// A disposed asset does not come back.
	if _, err := pool.Exec(ctx, `UPDATE wh_assets SET disposed_at = NOW(), current_bin_id = NULL WHERE asset_tag = $1`, machine); err != nil {
		t.Fatal(err)
	}
	if code, out := call("POST", "/assets/"+machine+"/check-in", `{"bin_code":"`+bin+`"}`, ""); code != 409 {
		t.Fatalf("returning a disposed asset = %d %v", code, out)
	}
}
