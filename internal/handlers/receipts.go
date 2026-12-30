package handlers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

func (a *API) ListReceipts(c *gin.Context) {
	items, err := a.Store.ListReceipts(c.Request.Context(), c.Query("status"), 100)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateReceipt(c *gin.Context) {
	var body struct {
		ReceiptType string `json:"receipt_type"`
		SourceRef   string `json:"source_ref"`
		GRNID       string `json:"grn_id"`
		POID        string `json:"po_id"`
		Supplier    string `json:"supplier"`
		ReceivedBy  string `json:"received_by"`
		Notes       string `json:"notes"`
		// FacilityCode says where the goods arrived. It is what lets directed
		// putaway pick a bin at this site rather than any site, and is required
		// for a line that leaves bin_code empty.
		FacilityCode string            `json:"facility_code"`
		Lines        []receiptLineBody `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	if body.ReceiptType == "" {
		body.ReceiptType = "standard"
	}
	// A receipt with no lines received nothing. It used to be accepted, which
	// meant a client could "successfully" record a delivery that moved no stock
	// and left no way to add the lines afterwards — there is no add-line verb, so
	// such a receipt could never become real. A refused receipt is recoverable;
	// a phantom one is not.
	if len(body.Lines) == 0 {
		badRequest(c, "at least one line is required — a receipt with no lines receives no stock")
		return
	}
	lines, err := a.receiptLinesFromBody(c.Request.Context(), body.Lines)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	var facilityID *uuid.UUID
	if s := strings.TrimSpace(body.FacilityCode); s != "" {
		f, ferr := a.Store.GetFacilityByCode(c.Request.Context(), s)
		if ferr != nil {
			badRequest(c, "unknown facility_code")
			return
		}
		facilityID = &f.ID
	}
	a.withIdempotency(c, func() (int, any) {
		r, err := a.Store.CreateReceipt(c.Request.Context(), store.CreateReceiptInput{
			ReceiptType: body.ReceiptType,
			SourceRef:   strPtr(body.SourceRef),
			GRNID:       strPtr(body.GRNID),
			POID:        strPtr(body.POID),
			Supplier:    strPtr(body.Supplier),
			ReceivedBy:  strPtr(body.ReceivedBy),
			Notes:       strPtr(body.Notes),
			FacilityID:  facilityID,
			Lines:       lines,
			CreatedBy:   createdBy,

			AllowRestrictedItems: callerHolds(c, PermOverrideItemStatus),
		})
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, r
	})
}

func (a *API) CreateReceiptFromGRN(c *gin.Context) {
	var body struct {
		GRNID string `json:"grn_id"`
		POID  string `json:"po_id"`
		// Department is the receiving department (the requisition's), used
		// for lines that name none; else each line takes its item's.
		Department string            `json:"department"`
		Dept       string            `json:"dept"`
		Lines      []receiptLineBody `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || body.GRNID == "" || len(body.Lines) == 0 {
		badRequest(c, "grn_id and lines are required")
		return
	}
	lines, err := a.receiptLinesFromBody(c.Request.Context(), body.Lines, body.Department, body.Dept)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		r, err := a.Store.CreateReceiptFromGRN(c.Request.Context(), body.GRNID, body.POID, lines, createdBy)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, r
	})
}

func (a *API) PostReceipt(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid receipt id")
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	// Tags for the lines received as assets. The body is optional: a receipt
	// of ordinary stock is posted without one.
	var body struct {
		Assets []struct {
			LineID   string `json:"line_id"`
			AssetTag string `json:"asset_tag"`
			SerialNo string `json:"serial_no"`
		} `json:"assets"`
	}
	if c.Request.ContentLength != 0 {
		if err := bindJSONCoerced(c, &body); err != nil && !errors.Is(err, io.EOF) {
			badRequest(c, "invalid JSON")
			return
		}
	}
	units := make([]store.ReceivedUnit, 0, len(body.Assets))
	for _, u := range body.Assets {
		lineID, err := uuid.Parse(strings.TrimSpace(u.LineID))
		if err != nil {
			badRequest(c, "an asset tag names no receipt line")
			return
		}
		units = append(units, store.ReceivedUnit{LineID: lineID, Tag: u.AssetTag, Serial: u.SerialNo})
	}
	a.withIdempotency(c, func() (int, any) {
		if code, msg := a.tagsFree(c.Request.Context(), id, units); msg != "" {
			return code, gin.H{"error": msg}
		}
		r, err := a.Store.PostReceipt(c.Request.Context(), id, actorID, units...)
		if err != nil {
			if err == store.ErrNotFound {
				return http.StatusNotFound, gin.H{"error": "not found"}
			}
			if errors.Is(err, store.ErrInsufficientStock) {
				// The message names the department whose stock ran short.
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusOK, r
	})
}

// tagsFree checks with Finance that none of the tags is on an asset it already
// has. It returns a message when the receipt cannot be posted. A receipt that
// is posted already is left to PostReceipt, which answers with it: its own tags
// are in Finance by then.
func (a *API) tagsFree(ctx context.Context, receiptID uuid.UUID, units []store.ReceivedUnit) (int, string) {
	if len(units) == 0 {
		return 0, ""
	}
	if r, err := a.Store.GetReceipt(ctx, receiptID); err != nil || r.Status != models.ReceiptDraft {
		return 0, ""
	}
	if a.FinanceAssets == nil {
		return http.StatusServiceUnavailable, "Finance is not connected to Stores (UPSTREAM_FINANCE), so the asset tags cannot be checked. Nothing was posted."
	}
	for _, u := range units {
		tag, err := store.NormalizeAssetTag(u.Tag)
		if err != nil {
			return http.StatusBadRequest, messageForStoreErr(err)
		}
		taken, err := a.FinanceAssets.Taken(ctx, tag)
		if err != nil {
			slog.Error("asset tag check with finance", "tag", tag, "err", err)
			return http.StatusBadGateway, "Finance could not be reached to check the asset tags. Nothing was posted. Try again in a moment."
		}
		if taken {
			return http.StatusConflict, "Finance already has an asset with tag " + tag + ". Use another tag."
		}
	}
	return 0, ""
}

type receiptLineBody struct {
	ItemID          string  `json:"item_id"`
	ItemSKU         string  `json:"item_sku"`
	Qty             float64 `json:"qty"`
	UOM             string  `json:"uom"`
	BinCode         string  `json:"bin_code"`
	LotKey          string  `json:"lot_key"`
	BatchBusinessID string  `json:"batch_business_id"`
	UnitCost        float64 `json:"unit_cost"` // purchase cost per unit (from PO/GRN)
	// Department is whose stock the line receives: a department name,
	// "General" for stock with no department, or empty for the item's own
	// department. Dept is accepted as an alias (procurement's spelling).
	Department string `json:"department"`
	Dept       string `json:"dept"`
}

// receiptLinesFromBody builds store lines. headerDept is a document-level
// department (from-grn only) that applies to lines naming none.
func (a *API) receiptLinesFromBody(ctx context.Context, lines []receiptLineBody, headerDept ...string) ([]store.ReceiptLineInput, error) {
	var out []store.ReceiptLineInput
	for _, l := range lines {
		dept := firstNonBlank(append([]string{l.Department, l.Dept}, headerDept...)...)
		itemID, err := a.resolveItemID(ctx, l.ItemID, l.ItemSKU)
		if err != nil {
			return nil, err
		}
		uom := l.UOM
		if uom == "" {
			uom = "ea"
		}
		out = append(out, store.ReceiptLineInput{
			ItemID: itemID, Qty: l.Qty, UOM: uom, BinCode: l.BinCode,
			LotKey: l.LotKey, BatchBusinessID: strPtr(l.BatchBusinessID), UnitCost: l.UnitCost,
			Department: departmentBody(dept),
		})
	}
	return out, nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
