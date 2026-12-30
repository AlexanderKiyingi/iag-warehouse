package consumer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/store"
)

// Maintenance installs what was received as a fixed asset, so the hand-over
// says which that is, and the return is announced too.
func TestHandoverSaysWhatTheAssetIs(t *testing.T) {
	e := assetEnv(t)
	sfx := strings.ToUpper(uuid.NewString()[:6])
	r := e.grnEvent("GRN-H"+sfx, "UGX", 1000, map[string]any{"stockable": true})
	machine, spare, drill := "HO1-"+sfx, "HO2-"+sfx, "HO3-"+sfx
	if _, err := e.st.PostReceipt(e.ctx, r.ID, nil, store.ReceivedUnit{LineID: r.Lines[0].ID, Tag: machine, Serial: "S9"}, store.ReceivedUnit{LineID: r.Lines[0].ID, Tag: spare}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(e.ctx, `INSERT INTO wh_assets (asset_tag, item_id, current_bin_id, condition)
		SELECT $1, item_id, current_bin_id, condition FROM wh_assets WHERE asset_tag = $2`, drill, machine); err != nil {
		t.Fatal(err)
	}
	last := func(kind, tag string) map[string]any {
		t.Helper()
		var raw []byte
		if err := e.pool.QueryRow(e.ctx, `SELECT payload->'data' FROM wh_event_outbox WHERE event_type = $1 AND event_key = $2 ORDER BY id DESC LIMIT 1`, "warehouse.asset."+kind, tag).Scan(&raw); err != nil {
			t.Fatalf("%s %s: %v", kind, tag, err)
		}
		var d map[string]any
		_ = json.Unmarshal(raw, &d)
		return d
	}
	for _, tag := range []string{machine, drill} {
		if _, err := e.st.CheckOutAsset(e.ctx, store.CheckOutAssetInput{AssetTag: tag, ToDepartment: "Maintenance", Custodian: "Okello"}); err != nil {
			t.Fatal(err)
		}
	}
	if d := last("checked_out", machine); d["fixed_asset"] != true || d["serial_no"] != "S9" || d["sku"] != e.sku || d["item_name"] == "" || d["to_department"] != "Maintenance" {
		t.Errorf("machine = %v", d)
	}
	if d := last("checked_out", drill); d["fixed_asset"] != false {
		t.Errorf("drill = %v", d)
	}
	if _, err := e.st.CheckInAsset(e.ctx, machine, "", nil); err != nil {
		t.Fatal(err)
	}
	if d := last("checked_in", machine); d["asset_tag"] != machine {
		t.Errorf("back = %v", d)
	}
}
