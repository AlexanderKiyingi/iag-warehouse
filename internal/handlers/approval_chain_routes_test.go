package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

// With APPROVAL_CHAINS_FROM_DB on, the shared chain routes mount beside the
// existing ones without clashing (gin panics at startup on a clash) and refuse
// drafts naming what warehouse ignores. Requires WAREHOUSE_TEST_DATABASE_URL.
func TestRouterMountsApprovalChains(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("WAREHOUSE_TEST_DATABASE_URL"))
	if url == "" {
		t.Skip("set WAREHOUSE_TEST_DATABASE_URL")
	}
	pool, err := db.NewPool(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx := context.Background()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// The router reads the store the Store holds.
	st := store.New(pool)
	if err := st.UseChainStore(ctx); err != nil {
		t.Fatal(err)
	}
	defer st.DisableChainStore()

	r := NewRouter(RouterDeps{API: &API{Cfg: &config.Config{ServiceName: "warehouse"}, Store: st}})
	want := map[string]bool{
		"GET /api/v1/admin/approval-chains":                 false,
		"PUT /api/v1/admin/approval-chains/:chain":          false,
		"POST /api/v1/admin/approval-chains/:chain/confirm": false,
		"DELETE /api/v1/admin/approval-chains/:chain/draft": false,
		"GET /api/v1/admin/approval-chains/:chain/history":  false,
		"POST /api/v1/admin/approval-chains/reload":         false,
		"GET /api/v1/approval-chains":                       false,
		"GET /api/v1/asset-disposals/approval-tiers":        false,
	}
	for _, rt := range r.Routes() {
		if _, ok := want[rt.Method+" "+rt.Path]; ok {
			want[rt.Method+" "+rt.Path] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Errorf("route %s not mounted", k)
		}
	}

	for name, b := range map[string]string{
		"groups":    `{"desks":[{"key":"t","label":"T","groups":["wh-heads"],"requiredPerm":"p"}]}`,
		"roles":     `{"desks":[{"key":"t","label":"T","rolePatterns":["Boss"],"requiredPerm":"p"}]}`,
		"scope":     `{"desks":[{"key":"t","label":"T","scopeBy":"department","requiredPerm":"p"}]}`,
		"measure":   `{"desks":[{"key":"t","label":"T","measure":"x","requiredPerm":"p"}]}`,
		"requester": `{"desks":[{"key":"t","label":"T","allowRequester":true,"requiredPerm":"p"}]}`,
		"no-perm":   `{"desks":[{"key":"t","label":"T"}]}`,
		"skippable": `{"desks":[{"key":"t","label":"T","skippable":true,"requiredPerm":"p"}]}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/api/v1/admin/approval-chains/disposal", strings.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("draft with %s: %d, want 400 (%s)", name, w.Code, w.Body.String())
		}
	}

	// Without claims nobody may confirm a money chain.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/admin/approval-chains/disposal/confirm", strings.NewReader(`{}`)))
	if w.Code == http.StatusOK {
		t.Errorf("confirm without the permission succeeded")
	}
}
