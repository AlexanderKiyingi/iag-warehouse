package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/config"
)

// With ITEMS_CREATED_IN_FINANCE on, creating an item and editing finance's
// fields are refused before the store is reached (there is none here).
func TestItemsCreatedInFinanceRefusals(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &API{Cfg: &config.Config{ItemsCreatedInFinance: true}}
	r := gin.New()
	r.POST("/items", a.CreateItem)
	r.PATCH("/items/:id", a.PatchItem)

	for _, tc := range []struct{ method, path, body, want string }{
		{"POST", "/items", `{"sku":"A-1","name":"A","material_class":"consumable"}`, "Request new item"},
		{"PATCH", "/items/7f0c3f43-5b0a-4f0e-9a43-6a1d1f7f0b11", `{"name":"New name","min_qty":4}`, "Finance owns name"},
		{"PATCH", "/items/7f0c3f43-5b0a-4f0e-9a43-6a1d1f7f0b11", `{"sku":"B","category":"ASSET"}`, "sku, category"},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s %s %s: %d %s", tc.method, tc.path, tc.body, w.Code, w.Body.String())
		}
	}
}
