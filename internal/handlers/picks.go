package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

func (a *API) CreatePickList(c *gin.Context) {
	var body struct {
		OrderRef string `json:"order_ref"`
		Notes    string `json:"notes"`
		Lines    []struct {
			ItemID  string  `json:"item_id"`
			Qty     float64 `json:"qty"`
			BinCode string  `json:"bin_code"`
			LotKey  string  `json:"lot_key"`
			// Department is whose stock the line picks (empty = the item's
			// department): its own first, then General. A line needing both
			// comes back as one pick line per department.
			Department string `json:"department"`
		} `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || len(body.Lines) == 0 {
		badRequest(c, "lines are required")
		return
	}
	var lines []store.PickLineInput
	for _, l := range body.Lines {
		itemID, err := uuid.Parse(l.ItemID)
		if err != nil {
			badRequest(c, "invalid item_id")
			return
		}
		lines = append(lines, store.PickLineInput{ItemID: itemID, Qty: l.Qty, BinCode: l.BinCode, LotKey: l.LotKey,
			Department: departmentBody(l.Department)})
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		pl, err := a.Store.CreatePickList(c.Request.Context(), store.CreatePickListInput{
			OrderRef: strPtr(body.OrderRef), Notes: strPtr(body.Notes), Lines: lines, CreatedBy: createdBy,
		})
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			if errors.Is(err, store.ErrStockNotAvailable) {
				return http.StatusUnprocessableEntity, gin.H{"error": "stock on QC hold or damaged"}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, pl
	})
}

func (a *API) ConfirmPickList(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid pick list id")
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		pl, err := a.Store.ConfirmPickList(c.Request.Context(), id, actorID)
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				// The message names the department whose stock ran short.
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			if err == store.ErrStockNotAvailable {
				return http.StatusUnprocessableEntity, gin.H{"error": "stock on QC hold or damaged"}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusOK, pl
	})
}

func (a *API) CancelPickList(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid pick list id")
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		pl, err := a.Store.CancelPickList(c.Request.Context(), id, actorID)
		if err != nil {
			switch err {
			case store.ErrNotFound:
				return http.StatusNotFound, gin.H{"error": "pick list not found"}
			case store.ErrConflict:
				return http.StatusConflict, gin.H{"error": "a confirmed pick list cannot be cancelled"}
			default:
				return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
			}
		}
		return http.StatusOK, pl
	})
}

func (a *API) CreatePackSession(c *gin.Context) {
	var body struct {
		PickListID string         `json:"pick_list_id"`
		Attrs      map[string]any `json:"attrs"`
	}
	_ = c.ShouldBindJSON(&body)
	var pickID *uuid.UUID
	if body.PickListID != "" {
		id, err := uuid.Parse(body.PickListID)
		if err != nil {
			badRequest(c, "invalid pick_list_id")
			return
		}
		pickID = &id
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		id, err := a.Store.CreatePackSession(c.Request.Context(), pickID, createdBy, body.Attrs)
		if err != nil {
			return http.StatusInternalServerError, gin.H{"error": err.Error()}
		}
		return http.StatusCreated, gin.H{"id": id}
	})
}

// UpdatePackSession backs PATCH /api/v1/pack-sessions/:id.
//
// A pack session was create-and-forget: an operator could open one and then
// had no way to mark it packed or correct the packaging recorded on it, so the
// status column never moved off 'open' in practice.
func (a *API) UpdatePackSession(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid pack session id")
		return
	}
	var body struct {
		Status *string        `json:"status"`
		Attrs  map[string]any `json:"attrs"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	row, err := a.Store.UpdatePackSession(c.Request.Context(), id, body.Status, body.Attrs)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, row)
}
