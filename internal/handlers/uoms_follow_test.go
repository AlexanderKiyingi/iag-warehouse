package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/config"
)

// While warehouse follows finance's item master, local edits to an item's
// units are refused before anything is read or written.
func TestItemUOMWritesRefusedWhileFollowingFinance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &API{Cfg: &config.Config{ItemsFollowFinance: true}}
	r := gin.New()
	r.POST("/items/:id/uoms", a.UpsertItemUOM)
	r.DELETE("/uoms/:id", a.DeleteItemUOM)
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/items/x/uoms", strings.NewReader(`{"uom":"bag","factor":60}`)),
		httptest.NewRequest(http.MethodDelete, "/uoms/x", nil),
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Finance owns") {
			t.Errorf("%s %s: %d %s", req.Method, req.URL.Path, w.Code, w.Body.String())
		}
	}
}
