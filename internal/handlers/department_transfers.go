package handlers

import (
	"errors"
	"github.com/alvor-technologies/iag-platform-go/uom"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// CreateDepartmentTransfer backs POST /api/v1/department-transfers: hand
// stock from one department to another in the same bin.
//
// Departments follow the same convention as every other body: a department
// name, "General" for stock with no department, or empty for the item's own
// department.
func (a *API) CreateDepartmentTransfer(c *gin.Context) {
	var body struct {
		SKU            string  `json:"sku"`
		ItemSKU        string  `json:"item_sku"`
		ItemID         string  `json:"item_id"`
		BinCode        string  `json:"bin_code"`
		LotKey         string  `json:"lot_key"`
		SerialKey      string  `json:"serial_key"`
		FromDepartment string  `json:"from_department"`
		ToDepartment   string  `json:"to_department"`
		Qty            float64 `json:"qty"`
		UOM            string  `json:"uom"`
		Reason         string  `json:"reason"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	if strings.TrimSpace(body.BinCode) == "" {
		badRequest(c, "bin_code is required")
		return
	}
	if body.Qty <= 0 {
		badRequest(c, "qty must be greater than zero")
		return
	}
	ctx := c.Request.Context()
	itemID, err := a.resolveItemID(ctx, body.ItemID, firstNonBlank(body.SKU, body.ItemSKU))
	if err != nil {
		badRequest(c, "sku (or item_id) is required")
		return
	}
	qty := body.Qty
	if strings.TrimSpace(body.UOM) != "" {
		conv, cerr := a.Store.ConvertToBase(ctx, itemID, body.Qty, body.UOM, uom.Issue)
		if cerr != nil {
			storeErr(c, cerr)
			return
		}
		qty = conv.BaseQty
	}
	in := store.DepartmentTransferInput{
		ItemID:         itemID,
		BinCode:        body.BinCode,
		LotKey:         body.LotKey,
		SerialKey:      body.SerialKey,
		FromDepartment: departmentBody(body.FromDepartment),
		ToDepartment:   departmentBody(body.ToDepartment),
		Qty:            qty,
		Reason:         body.Reason,
	}
	if uid, okUID := middleware.UserID(c); okUID {
		in.ActorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		t, err := a.Store.CreateDepartmentTransfer(ctx, in)
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, t
	})
}

// ListDepartmentTransfers backs GET /api/v1/department-transfers, newest
// first. Optional ?department= keeps transfers out of or into it ("General"
// for stock with no department) and ?item_id= narrows to one item.
func (a *API) ListDepartmentTransfers(c *gin.Context) {
	var itemID *uuid.UUID
	if raw := c.Query("item_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			badRequest(c, "invalid item_id")
			return
		}
		itemID = &id
	}
	items, err := a.Store.ListDepartmentTransfers(c.Request.Context(), a.departmentQuery(c), itemID, 200)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}
