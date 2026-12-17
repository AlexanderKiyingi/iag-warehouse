package handlers

import (
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/store"
)

// departmentQuery reads the ?department= filter on stock reads.
//
// Absent or empty means "every department". "General" (any case) means
// General (no department) stock, which is stored as "". Anything else is an
// HR department code or exact name, resolved to the code; a value naming no
// HR department is used as typed (reads never refuse), so it still finds rows
// written before the remap.
func (a *API) departmentQuery(c *gin.Context) *string {
	return a.Store.ResolveDepartmentFilter(c.Request.Context(), departmentParam(c))
}

// departmentParam is ?department= before resolution: nil when absent or
// blank, "" for General, else the trimmed value.
func departmentParam(c *gin.Context) *string {
	return store.ParseDepartmentParam(c.Query("department"))
}

// departmentBody reads a department named in a request body: empty means "not
// sent" (nil, so the item's department applies), "General" means General stock.
// The store resolves anything else to an HR department code, refusing an
// unknown one with 400 (see store/hr_departments.go).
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

// ListDepartments backs GET /api/v1/departments: the local copy of HR's
// departments (migration 044), active ones only unless ?include_inactive=true.
// Send a department's code wherever a department is asked for.
func (a *API) ListDepartments(c *gin.Context) {
	items, err := a.Store.ListDepartmentCopy(c.Request.Context(), c.Query("include_inactive") == "true")
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

// PlanDepartmentRemap backs GET /api/v1/admin/departments/remap: the dry run.
// For every distinct department value stored in items, balances, document
// lines, movements and thresholds, what it would map to (exact code, else
// exact name, else unmatched), which balances would merge, and which values
// are held back by a conflict. Changes nothing.
func (a *API) PlanDepartmentRemap(c *gin.Context) {
	plan, err := a.Store.PlanDepartmentRemap(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, plan)
}

// ApplyDepartmentRemap backs POST /api/v1/admin/departments/remap: applies the
// dry run's plan in one transaction and returns it with applied=true.
// Unmatched and held-back values are left untouched and listed; running it
// again changes nothing more. 409 while the HR copy is empty.
func (a *API) ApplyDepartmentRemap(c *gin.Context) {
	plan, err := a.Store.ApplyDepartmentRemap(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, plan)
}
