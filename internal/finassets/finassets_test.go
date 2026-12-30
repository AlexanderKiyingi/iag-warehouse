package finassets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTaken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/v1/fixed-assets/options" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Query().Get("ref") {
		case "ME 1&2":
			_, _ = w.Write([]byte(`{"items":[{"assetRef":"ME 1&2"}]}`))
		case "NEW":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := func(context.Context) (string, error) { return "tok", nil }
	c := New(srv.URL+"/", tok)
	if got, err := c.Taken(context.Background(), "ME 1&2"); err != nil || !got {
		t.Errorf("taken = %v, %v", got, err)
	}
	if got, err := c.Taken(context.Background(), "NEW"); err != nil || got {
		t.Errorf("new = %v, %v", got, err)
	}
	// An answer that is not a list is not "free".
	if _, err := c.Taken(context.Background(), "ODD"); err == nil {
		t.Error("an answer without items passed as free")
	}
	bad := New(srv.URL, func(context.Context) (string, error) { return "no", nil })
	if _, err := bad.Taken(context.Background(), "NEW"); err == nil {
		t.Error("a refusal passed as free")
	}
	if New("", tok) != nil || New(srv.URL, nil) != nil {
		t.Error("an unconfigured client was built")
	}
}
