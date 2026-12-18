package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDepartmentNamesMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &API{} // no store: names fall back to General / the code itself
	r := gin.New()
	r.Use(a.departmentNames())
	r.GET("/json", func(c *gin.Context) {
		c.JSON(http.StatusCreated, gin.H{"items": []gin.H{{"department": "", "to_department": "FLEET"}}})
	})
	r.GET("/text", func(c *gin.Context) { c.String(http.StatusOK, `"department":"x"`) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/json", nil))
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d", w.Code)
	}
	var body struct {
		Items []map[string]string `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.Items[0]; got["department_name"] != "General" || got["to_department_name"] != "FLEET" {
		t.Fatalf("names: %v", got)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/text", nil))
	if w.Body.String() != `"department":"x"` {
		t.Fatalf("non-JSON must pass through: %s", w.Body.String())
	}
}
