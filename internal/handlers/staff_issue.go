package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// Issuing to a person, for HR (iag-erp): what can be issued, and the
// handing-over itself. Both are open to the HR service by its service token
// (WAREHOUSE_SERVICE_CALLERS) as well as to store staff by permission.

// StaffCatalogue lists assets in a bin and counted stock the person's
// department (?department=) may draw.
func (a *API) StaffCatalogue(c *gin.Context) {
	cat, err := a.Store.StaffCatalogue(c.Request.Context(), c.Query("department"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, cat)
}

// IssueToStaff checks assets out to one person and issues counted stock
// against their department. Refusals are sentences: 409 for an asset somebody
// holds, 422 for a shortage, 400 for anything missing.
func (a *API) IssueToStaff(c *gin.Context) {
	var body struct {
		EmployeeNo string                 `json:"employee_no"`
		Name       string                 `json:"name"`
		Department string                 `json:"department"`
		IssuedBy   string                 `json:"issued_by"`
		Notes      string                 `json:"notes"`
		Assets     []string               `json:"assets"`
		Stock      []store.StaffStockLine `json:"stock"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "send employee_no, name, department, assets and stock")
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		res, err := a.Store.IssueToStaff(c.Request.Context(), store.StaffIssueInput{
			EmployeeNo: body.EmployeeNo, Name: body.Name, Department: body.Department, IssuedBy: body.IssuedBy,
			Notes: body.Notes, Tags: body.Assets, Stock: body.Stock, ActorID: actorID,
		})
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": plainRefusal(messageForStoreErr(err))}
		}
		return http.StatusCreated, res
	})
}

// plainRefusal drops the sentinel's prefix ("invalid argument: ") so HR shows
// the sentence alone.
func plainRefusal(msg string) string {
	for _, p := range []string{"invalid argument: ", "conflict: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	if msg == "" {
		return msg
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}
