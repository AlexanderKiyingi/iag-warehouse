package handlers

import (
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// departmentQuery reads the ?department= filter on stock reads.
//
// Absent or empty means "every department". "General" (any case) means
// General (no department) stock, which is stored as "". Anything else is used
// as typed until the switch to HR codes, and after it resolved to the HR code
// when it is one (code or name, active or not); a value naming no HR
// department is used as typed (reads never refuse), so it still finds rows
// kept under it.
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
// The store resolves anything else (see store/hr_departments.go): as typed
// until the switch to HR codes, to an HR code after it.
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
// exact name, else unmatched), which balances would merge, which values are
// held back by a conflict, and what still stops the switch to HR codes
// ("left"). Changes nothing. To preview manual mappings, POST with
// "dry_run": true.
func (a *API) PlanDepartmentRemap(c *gin.Context) {
	plan, err := a.Store.PlanDepartmentRemap(c.Request.Context(), nil)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, plan)
}

// remapBody is POST /admin/departments/remap's optional body.
type remapBody struct {
	// Mappings maps a stored value onto an HR department code ("" or
	// "General" for General stock), for values HR's names do not match:
	// {"Fleet": "FLEET-TRANSPORT"}. Values are matched exactly after trimming.
	Mappings map[string]string `json:"mappings"`
	// DryRun previews with the mappings and changes nothing.
	DryRun bool `json:"dry_run"`
}

// ApplyDepartmentRemap backs POST /api/v1/admin/departments/remap: applies the
// plan (with any manual mappings sent) in one transaction and returns it with
// applied=true. Unmatched and held-back values are left untouched and listed;
// running it again changes nothing more. When nothing is left unmatched or
// held back it also turns the switch to HR codes on (hr_codes_enforced). 409
// while the HR copy is empty; 400 for a mapping onto an unknown code.
func (a *API) ApplyDepartmentRemap(c *gin.Context) {
	var body remapBody
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&body); err != nil {
			badRequest(c, "body must be {\"mappings\": {\"stored value\": \"HR code\"}, \"dry_run\": false}")
			return
		}
	}
	var (
		plan store.RemapPlan
		err  error
	)
	if body.DryRun {
		plan, err = a.Store.PlanDepartmentRemap(c.Request.Context(), body.Mappings)
	} else {
		plan, err = a.Store.ApplyDepartmentRemap(c.Request.Context(), body.Mappings, middleware.ActorName(c))
	}
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, plan)
}

// GetDepartmentMode backs GET /api/v1/admin/departments/enforce: whether
// department values are HR codes yet (see store/hr_departments.go).
func (a *API) GetDepartmentMode(c *gin.Context) {
	m, err := a.Store.GetDepartmentMode(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, m)
}

// SetDepartmentMode backs POST /api/v1/admin/departments/enforce
// {"enforced": true|false, "force": false, "note": "..."}. Turning it on is
// refused (409) while the remap's dry run has anything left, unless force;
// turning it off is always allowed and puts every write back on values as
// stored.
func (a *API) SetDepartmentMode(c *gin.Context) {
	var body struct {
		Enforced *bool  `json:"enforced"`
		Force    bool   `json:"force"`
		Note     string `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Enforced == nil {
		badRequest(c, "enforced (true or false) is required")
		return
	}
	m, err := a.Store.SetDepartmentMode(c.Request.Context(), *body.Enforced, body.Force, middleware.ActorName(c), strings.TrimSpace(body.Note))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, m)
}
