package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// ListSupplierReturns lists goods sent back to suppliers. ?status=short shows
// the ones the stores desk still has to settle.
func (a *API) ListSupplierReturns(c *gin.Context) {
	items, err := a.Store.ListSupplierReturns(c.Request.Context(), c.Query("status"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

// ResolveSupplierReturn closes a shortfall after a person has dealt with it.
func (a *API) ResolveSupplierReturn(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid return id")
		return
	}
	var body struct {
		Note string `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Note == "" {
		badRequest(c, "say what was done about the shortfall")
		return
	}
	by := ""
	if uid, found := middleware.UserID(c); found {
		by = uid.String()
	}
	r, err := a.Store.ResolveSupplierReturn(c.Request.Context(), id, by, body.Note)
	if errors.Is(err, store.ErrReturnNotOpen) {
		c.JSON(http.StatusConflict, gin.H{"error": "This return has nothing left to settle."})
		return
	}
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, r)
}
