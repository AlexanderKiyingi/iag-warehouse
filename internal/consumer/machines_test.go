package consumer

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/store"
)

// A machine Maintenance has is one asset here once Finance claims it, whether
// Stores knew it or not. Requires WAREHOUSE_TEST_DB.
func TestClaimedMachinesAreListedHere(t *testing.T) {
	e := assetEnv(t)
	c := &Consumer{store: e.st}
	x := strings.ToUpper(uuid.NewString()[:8])
	ptr := func(v string) *string { return &v }
	send := func(tag, ref string, extra map[string]any) {
		t.Helper()
		d := map[string]any{"tag": tag, "name": "Mill " + x, "category": "Grinder", "status": "idle", "finance_asset_ref": ref,
			"maker": "Probat", "serial_no": "SN" + x, "place": "Roastery, Coffee Park", "purchased_on": "2026-02-03"}
		for k, v := range extra {
			d[k] = v
		}
		if err := c.dispatch(e.ctx, "mes.asset.updated", d); err != nil {
			t.Fatal(err)
		}
	}
	get := func(tag string) store.AssetRecord {
		t.Helper()
		a, err := e.st.GetAssetRecord(e.ctx, tag)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		return a
	}
	count := func(where string, arg any) (n int) {
		t.Helper()
		if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM wh_assets WHERE `+where, arg).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Not claimed, or out of use: nothing here.
	send("M1-"+x, "", nil)
	send("M1-"+x, "ME1-"+x, map[string]any{"status": "retired"})
	if count("asset_tag = $1", "M1-"+x) != 0 {
		t.Fatal("listed a machine nobody claimed")
	}

	// Claimed: listed once, in Finance already, where it stands.
	send("M1-"+x, "ME1-"+x, nil)
	send("M1-"+x, "ME1-"+x, map[string]any{"name": "Renamed"})
	a := get("M1-" + x)
	if a.FinanceState != "claimed" || *a.FinanceRef != "ME1-"+x || a.Name != "Mill "+x || a.Maker != "Probat" || *a.SerialNo != "SN"+x ||
		a.Place != "Roastery, Coffee Park" || *a.BoughtOn != "2026-02-03" || a.Department != "" || a.AddedBy != "Maintenance" {
		t.Fatalf("listed as %+v", a)
	}
	if count("finance_asset_ref = $1", "ME1-"+x) != 1 {
		t.Fatal("listed twice")
	}

	// Stores wrote it down first, under the same tag: that one is claimed, and
	// what people typed stays.
	if _, err := e.st.AddAsset(e.ctx, store.NewAsset{Tag: "M2-" + x, AssetDetails: store.AssetDetails{Name: ptr("Our mill"), Maker: ptr("Buhler")}}); err != nil {
		t.Fatal(err)
	}
	send("M2-"+x, "ME2-"+x, nil)
	if a = get("M2-" + x); a.FinanceState != "claimed" || a.Name != "Our mill" || a.Maker != "Buhler" || a.Category != "Grinder" {
		t.Fatalf("claimed as %+v", a)
	}

	// Stores' asset was linked to that fixed asset under another tag: no second one.
	if _, err := e.st.AddAsset(e.ctx, store.NewAsset{Tag: "OURS-" + x, AssetDetails: store.AssetDetails{Name: ptr("Press")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ClaimAsset(e.ctx, "OURS-"+x, "ME3-"+x, "Finn"); err != nil {
		t.Fatal(err)
	}
	send("M3-"+x, "ME3-"+x, nil)
	if count("asset_tag = $1", "M3-"+x) != 0 || get("OURS-"+x).FinanceBy != "Finn" {
		t.Fatal("the same machine is here twice")
	}

	// Its tag is on something else here, linked to another fixed asset.
	send("OURS-"+x, "ME4-"+x, nil)
	var tag string
	if err := e.pool.QueryRow(e.ctx, `SELECT asset_tag FROM wh_assets WHERE finance_asset_ref = $1`, "ME4-"+x).Scan(&tag); err != nil || !strings.HasPrefix(tag, "AST-") {
		t.Fatalf("tag %q, %v", tag, err)
	}
	if *get("OURS-" + x).FinanceRef != "ME3-"+x {
		t.Fatal("took over another asset")
	}

	// A disposed asset stays disposed.
	if _, err := e.pool.Exec(e.ctx, `UPDATE wh_assets SET disposed_at = NOW() WHERE asset_tag = $1`, "M1-"+x); err != nil {
		t.Fatal(err)
	}
	send("M1-"+x, "ME1-"+x, map[string]any{"model": "P25"})
	if a = get("M1-" + x); a.DisposedAt == nil || a.Model != "" {
		t.Fatalf("changed after disposal: %+v", a)
	}
}
