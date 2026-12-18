package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDepartmentParam(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		url  string
		nil_ bool
		want string
	}{
		{"/x", true, ""},
		{"/x?department=", true, ""},
		{"/x?department=General", false, ""},
		{"/x?department=general", false, ""},
		{"/x?department=Fleet", false, "Fleet"},
		{"/x?department=%20Fleet%20", false, "Fleet"},
	}
	for _, tc := range cases {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", tc.url, nil)
		got := departmentParam(c)
		if tc.nil_ {
			if got != nil {
				t.Errorf("%s: got %q, want no filter", tc.url, *got)
			}
			continue
		}
		if got == nil || *got != tc.want {
			t.Errorf("%s: got %v, want %q", tc.url, got, tc.want)
		}
	}
}

func TestFirstNonBlank(t *testing.T) {
	if got := firstNonBlank("", "  ", "Fleet", "Other"); got != "Fleet" {
		t.Fatalf("got %q", got)
	}
	if got := firstNonBlank("", " "); got != "" {
		t.Fatalf("got %q", got)
	}
}
