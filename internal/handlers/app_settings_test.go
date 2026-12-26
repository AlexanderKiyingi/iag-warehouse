package handlers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/db"
	appmw "iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

func TestActivityDayIsAKampalaDay(t *testing.T) {
	from, err := activityDay("2026-12-26", false)
	if err != nil || from.UTC().Format(time.RFC3339) != "2026-12-25T21:00:00Z" {
		t.Fatalf("from = %v, %v", from, err)
	}
	to, err := activityDay("2026-12-26", true)
	if err != nil || to.UTC().Format(time.RFC3339) != "2026-12-26T21:00:00Z" {
		t.Fatalf("to = %v, %v; the end day is included", to, err)
	}
	if d, err := activityDay("", true); d != nil || err != nil {
		t.Fatalf("blank = %v, %v", d, err)
	}
	if _, err := activityDay("yesterday", false); err == nil {
		t.Fatal("a word was accepted as a day")
	}
}

// The app's store through the real handlers: a draft comes back exactly as
// saved, people see their own rows, and only a settings editor can save one.
func TestAppStoreRoutes(t *testing.T) {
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
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwks.Close)
	verifier := authclient.NewVerifier(authclient.Options{JWKSURL: jwks.URL, Issuer: "test-auth", Audience: "iag.warehouse"})
	if err := verifier.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(RouterDeps{
		API:          &API{Cfg: &config.Config{ServiceName: "test"}, Store: store.New(pool)},
		PlatformAuth: appmw.NewPlatformAuth(appmw.PlatformAuthOptions{Mode: "jwt", Verifier: verifier}),
		StrictRBAC:   true,
	})

	person := func(name string, perms ...string) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, authclient.Claims{
			Name: name, Email: strings.ToLower(name) + "@example.test", PrincipalType: authclient.PrincipalUser, Permissions: perms,
			RegisteredClaims: jwt.RegisteredClaims{Subject: uuid.NewString(), Issuer: "test-auth", Audience: jwt.ClaimStrings{"iag.warehouse"},
				IssuedAt: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		})
		tok.Header["kid"] = "k1"
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	do := func(token, method, path, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s = %d %s; want %d", method, path, rec.Code, rec.Body.String(), want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	keeper := person("Keeper", "warehouse.view_item")
	editor := person("Editor", "warehouse.change_threshold")
	admin := person("Admin", "warehouse.admin.read")
	do("", "GET", "/api/v1/app-settings", "", http.StatusUnauthorized)

	// Drafts: returned exactly as saved, department and all, and private.
	saved := do(keeper, "PUT", "/api/v1/me/form-drafts", `{"module":"inventory","entity":"stock-out","title":"Half done","data":{"department":"FLEET","quantity":"3"}}`, http.StatusOK)
	id := saved["data"].(map[string]any)["id"].(string)
	mine := do(keeper, "GET", "/api/v1/me/form-drafts?module=inventory&entity=stock-out", "", http.StatusOK)["data"].([]any)
	data := mine[0].(map[string]any)["data"].(map[string]any)
	if len(mine) != 1 || len(data) != 2 || data["department"] != "FLEET" {
		t.Fatalf("draft came back as %v; want exactly what was saved", data)
	}
	if other := do(editor, "GET", "/api/v1/me/form-drafts", "", http.StatusOK)["data"].([]any); len(other) != 0 {
		t.Fatalf("another person sees %d drafts", len(other))
	}
	do(editor, "DELETE", "/api/v1/me/form-drafts/"+id, "", http.StatusNotFound)
	do(keeper, "DELETE", "/api/v1/me/form-drafts/not-an-id", "", http.StatusBadRequest)
	do(keeper, "DELETE", "/api/v1/me/form-drafts/"+id, "", http.StatusOK)

	// Settings: anyone signed in reads, only a settings editor saves.
	do(keeper, "PUT", "/api/v1/app-settings/footers", `{"value":[]}`, http.StatusForbidden)
	first := do(editor, "PUT", "/api/v1/app-settings/footers", `{"value":[{"id":"a"}]}`, http.StatusOK)
	do(editor, "PUT", "/api/v1/app-settings/footers", `{"value":[],"expectedRevision":"`+first["revision"].(string)+`"}`, http.StatusOK)
	stale := do(editor, "PUT", "/api/v1/app-settings/footers", `{"value":[{"id":"b"}],"expectedRevision":"`+first["revision"].(string)+`"}`, http.StatusConflict)
	if stale["code"] != "REVISION_CONFLICT" {
		t.Fatalf("stale save = %v", stale)
	}
	do(editor, "PUT", "/api/v1/app-settings/email-settings", `{"value":{}}`, http.StatusNotFound)
	if v := do(keeper, "GET", "/api/v1/app-settings/themes", "", http.StatusOK); v["data"] != nil {
		t.Fatalf("a setting never saved = %v; want null", v["data"])
	}

	// Activity: the name comes from the token; people see their own rows, an
	// administrator sees everyone's.
	mark := uuid.NewString()
	do(keeper, "POST", "/api/v1/activity", `{"action":"Created","module":"Inventory","entity":"stock-in","details":"`+mark+`","userName":"Somebody Else"}`, http.StatusCreated)
	do(keeper, "POST", "/api/v1/activity", `{"action":"PageView"}`, http.StatusBadRequest)
	rows := do(admin, "GET", "/api/v1/activity?q="+mark, "", http.StatusOK)["data"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["userName"] != "Keeper" {
		t.Fatalf("admin sees %v", rows)
	}
	if n := len(do(keeper, "GET", "/api/v1/activity?q="+mark, "", http.StatusOK)["data"].([]any)); n != 1 {
		t.Fatalf("the person sees %d of their own rows", n)
	}
	if n := len(do(editor, "GET", "/api/v1/activity?q="+mark, "", http.StatusOK)["data"].([]any)); n != 0 {
		t.Fatalf("another person sees %d rows", n)
	}

	// The costing check carries the list a controller reads before switching on.
	if v := do(admin, "GET", "/api/v1/admin/valuation-health", "", http.StatusOK); v["stocked_items"] == nil {
		t.Fatalf("valuation health = %v; want stocked_items", v)
	}
}
