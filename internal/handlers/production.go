package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

func (a *API) ProductionConsume(c *gin.Context) {
	var body struct {
		BatchBusinessID string `json:"batch_business_id"`
		FacilityCode    string `json:"facility_code"`
		PlantCode       string `json:"plant_code"`
		Lines           []struct {
			ItemID  string  `json:"item_id"`
			Qty     float64 `json:"qty"`
			UOM     string  `json:"uom"`
			BinCode string  `json:"bin_code"`
			LotKey  string  `json:"lot_key"`
			// Department is whose stock is consumed (empty = the item's
			// department): its own first, then General.
			Department string `json:"department"`
		} `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || body.BatchBusinessID == "" {
		badRequest(c, "batch_business_id and lines are required")
		return
	}
	var lines []store.ProductionConsumeLine
	for _, l := range body.Lines {
		itemID, err := uuid.Parse(l.ItemID)
		if err != nil {
			badRequest(c, "invalid item_id")
			return
		}
		lines = append(lines, store.ProductionConsumeLine{
			ItemID: itemID, Qty: l.Qty, UOM: l.UOM, BinCode: l.BinCode, LotKey: l.LotKey,
			Department: departmentBody(l.Department),
		})
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		result, err := a.Store.ProductionConsume(c.Request.Context(), store.ProductionConsumeInput{
			BatchBusinessID: body.BatchBusinessID,
			FacilityCode:    body.FacilityCode,
			PlantCode:       body.PlantCode,
			Lines:           lines,
			ActorID:         actorID,
		})
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				// The message names the department whose stock ran short.
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusOK, result
	})
}

func (a *API) ProductionOutput(c *gin.Context) {
	var body struct {
		BatchBusinessID string  `json:"batch_business_id"`
		SKU             string  `json:"sku"`
		ItemID          string  `json:"item_id"`
		Qty             float64 `json:"qty"`
		UOM             string  `json:"uom"`
		BinCode         string  `json:"bin_code"`
		LotKey          string  `json:"lot_key"`
		QCHold          bool    `json:"qc_hold"`
		FacilityCode    string  `json:"facility_code"`
		PlantCode       string  `json:"plant_code"`
		// Department is whose stock the output becomes (empty = the item's
		// department, "General" = stock with no department).
		Department string `json:"department"`
	}
	// bin_code may be omitted: the store picks a facility default (or receiving) bin.
	if err := bindJSONCoerced(c, &body); err != nil || body.BatchBusinessID == "" || body.ItemID == "" || body.Qty <= 0 {
		badRequest(c, "batch_business_id, item_id, and qty are required")
		return
	}
	itemID, err := uuid.Parse(body.ItemID)
	if err != nil {
		badRequest(c, "invalid item_id")
		return
	}
	if !body.QCHold {
		body.QCHold = true
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		result, err := a.Store.ProductionOutput(c.Request.Context(), store.ProductionOutputInput{
			BatchBusinessID: body.BatchBusinessID,
			SKU:             body.SKU,
			ItemID:          itemID,
			Qty:             body.Qty,
			UOM:             body.UOM,
			BinCode:         body.BinCode,
			LotKey:          body.LotKey,
			QCHold:          body.QCHold,
			FacilityCode:    body.FacilityCode,
			PlantCode:       body.PlantCode,
			ActorID:         actorID,
			Department:      departmentBody(body.Department),
		})
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusOK, result
	})
}
