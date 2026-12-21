package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

func (a *API) CreateTransfer(c *gin.Context) {
	var body struct {
		FromFacilityCode string `json:"from_facility_code"`
		ToFacilityCode   string `json:"to_facility_code"`
		Notes            string `json:"notes"`
		// ReceivedBy: who signed for it at the far end (migration 035).
		ReceivedBy string `json:"received_by"`
		Lines      []struct {
			ItemID  string  `json:"item_id"`
			ItemSKU string  `json:"item_sku"`
			Qty     float64 `json:"qty"`
			// UOM is the unit qty is in (empty = the item's base unit).
			UOM         string `json:"uom"`
			FromBinCode string `json:"from_bin_code"`
			ToBinCode   string `json:"to_bin_code"`
			LotKey      string `json:"lot_key"`
			SerialKey   string `json:"serial_key"`
			// Department is whose stock moves (empty = the item's department,
			// "General" = stock with no department); only that department's
			// stock is taken. ToDepartment, when set, is whose it becomes in
			// the destination bin; otherwise it keeps its department.
			Department   string `json:"department"`
			ToDepartment string `json:"to_department"`
		} `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || len(body.Lines) == 0 {
		badRequest(c, "lines are required")
		return
	}
	var lines []store.TransferLineInput
	for _, l := range body.Lines {
		itemID, err := a.resolveItemID(c.Request.Context(), l.ItemID, l.ItemSKU)
		if err != nil {
			badRequest(c, err.Error())
			return
		}
		// A line that names no bin takes the facility default at each end, so a
		// caller that thinks in sites rather than bins can still move stock.
		fromBin, err := a.resolveBinCode(c.Request.Context(), l.FromBinCode, body.FromFacilityCode)
		if err != nil {
			badRequest(c, "from: "+err.Error())
			return
		}
		toBin, err := a.resolveBinCode(c.Request.Context(), l.ToBinCode, body.ToFacilityCode)
		if err != nil {
			badRequest(c, "to: "+err.Error())
			return
		}
		lines = append(lines, store.TransferLineInput{
			ItemID: itemID, Qty: l.Qty, UOM: l.UOM, FromBinCode: fromBin, ToBinCode: toBin,
			LotKey: l.LotKey, SerialKey: l.SerialKey,
			Department: departmentBody(l.Department), ToDepartment: departmentBody(l.ToDepartment),
		})
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		tr, err := a.Store.CreateTransfer(c.Request.Context(), store.CreateTransferInput{
			FromFacilityCode: strPtr(body.FromFacilityCode),
			ToFacilityCode:   strPtr(body.ToFacilityCode),
			Notes:            strPtr(body.Notes),
			ReceivedBy:       strings.TrimSpace(body.ReceivedBy),
			Lines:            lines,
			CreatedBy:        createdBy,
		})
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				// The message names the department whose stock ran short.
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, tr
	})
}

func (a *API) CreateAdjustment(c *gin.Context) {
	a.adjustmentHandler(c, false)
}

func (a *API) CreateCycleCount(c *gin.Context) {
	a.adjustmentHandler(c, true)
}

func (a *API) adjustmentHandler(c *gin.Context, cycle bool) {
	var body struct {
		ItemID  string `json:"item_id"`
		ItemSKU string `json:"item_sku"`
		BinCode string `json:"bin_code"`
		// FacilityCode stands in for BinCode when the caller knows the site but
		// not the bin — see resolveBinCode.
		FacilityCode string `json:"facility_code"`
		LotKey       string `json:"lot_key"`
		SerialKey    string `json:"serial_key"`
		// Department is whose stock is adjusted (empty = the item's
		// department, "General" = stock with no department). qty_after and
		// qty_delta are that department's quantity only.
		Department string   `json:"department"`
		QtyAfter   *float64 `json:"qty_after"`
		// UOM is the unit qty_after / qty_delta are typed in (empty = base unit).
		UOM      string   `json:"uom"`
		QtyDelta *float64 `json:"qty_delta"`
		Reason   string   `json:"reason"`
		// Write-off provenance (migration 034). A free-text reason moves the
		// stock; these are what make the movement reviewable afterwards — what
		// kind of loss it was, who wears it, and what it was worth.
		ReasonCode     string   `json:"reason_code"`
		ExpenseAccount string   `json:"expense_account"`
		UnitCost       *float64 `json:"unit_cost"`
		Value          *float64 `json:"value"`
		EvidenceNotes  string   `json:"evidence_notes"`
		// References to files held in iag-dms (migration 036). Passed through
		// untouched — this service does not own the shape and should not
		// pretend to validate it beyond "it is JSON".
		Attachments json.RawMessage `json:"attachments"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	// Exactly one quantity. Accepting both would leave the caller's intent
	// ambiguous on the one field that decides what the stock becomes.
	if (body.QtyAfter == nil) == (body.QtyDelta == nil) {
		badRequest(c, "send exactly one of qty_after (the counted quantity) or qty_delta (the movement)")
		return
	}
	// A manual adjustment must carry a reason (audit trail for shrinkage/damage/
	// recount). A cycle count is self-justifying — the physical count is the reason.
	if !cycle && strings.TrimSpace(body.Reason) == "" {
		badRequest(c, "reason is required for a stock adjustment")
		return
	}
	// Same rule as the quantity pair above, for the same reason: a screen knows
	// either a unit cost or a total, and storing an unreconciled pair leaves two
	// numbers that can disagree about one movement. Send one; the other is
	// derived from the quantity that actually moved.
	if body.UnitCost != nil && body.Value != nil {
		badRequest(c, "send at most one of unit_cost or value — the other is derived from the quantity moved")
		return
	}
	body.ReasonCode = strings.ToLower(strings.TrimSpace(body.ReasonCode))
	if body.ReasonCode != "" && !models.ValidAdjustmentReasonCode(body.ReasonCode) {
		badRequest(c, "unknown reason_code — expected one of "+strings.Join(models.AdjustmentReasonCodes, ", "))
		return
	}
	itemID, err := a.resolveItemID(c.Request.Context(), body.ItemID, body.ItemSKU)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	binCode, err := a.resolveBinCode(c.Request.Context(), body.BinCode, body.FacilityCode)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	in := store.AdjustmentInput{
		ItemID: itemID, BinCode: binCode, LotKey: body.LotKey, SerialKey: body.SerialKey,
		Department: departmentBody(body.Department), UOM: strings.TrimSpace(body.UOM),
		QtyDelta: body.QtyDelta, Reason: strPtr(body.Reason), ActorID: actorID,
		ReasonCode:       body.ReasonCode,
		ExpenseAccount:   strings.TrimSpace(body.ExpenseAccount),
		EvidenceNotes:    strings.TrimSpace(body.EvidenceNotes),
		DeclaredUnitCost: body.UnitCost,
		DeclaredValue:    body.Value,
		Attachments:      body.Attachments,
	}
	if body.QtyAfter != nil {
		in.QtyAfter = *body.QtyAfter
	}
	a.withIdempotency(c, func() (int, any) {
		var adj any
		var err error
		if cycle {
			adj, err = a.Store.CreateCycleCount(c.Request.Context(), in)
		} else {
			adj, err = a.Store.CreateAdjustment(c.Request.Context(), in)
		}
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, adj
	})
}
