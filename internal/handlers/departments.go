package handlers

import (
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/store"
)

// departmentQuery reads the ?department= filter on stock reads.
//
// Absent or empty means "every department". "General" (any case) means
// General (no department) stock, which is stored as "". Anything else is a
// department name, matched exactly after trimming.
func departmentQuery(c *gin.Context) *string {
	return store.ParseDepartmentParam(c.Query("department"))
}

// departmentBody reads a department named in a request body: empty means "not
// sent" (nil, so the item's department applies), "General" means General stock.
func departmentBody(raw string) *string {
	return store.ParseDepartmentParam(raw)
}

// firstNonBlank is the first value that is not empty after trimming.
func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
