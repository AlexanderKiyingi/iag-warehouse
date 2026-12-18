package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

func (a *API) ListIssues(c *gin.Context) {
	items, err := a.Store.ListIssues(c.Request.Context(), c.Query("status"), 100)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

// errNoIssueReference is the refusal text for an unreferenced issue. It names
// all three acceptable fields rather than saying "reference required", because
// a caller reading it is one field away from a valid request and should not
// have to read the schema to find out which.
const errNoIssueReference = "an issue needs a reason: supply cost_center, production_order_ref or work_order_ref " +
	"(department records who took the stock, not what consumed it)"

// hasIssueReference reports whether an issue names the document that caused it.
//
// Department is deliberately not accepted. It answers "who", and an issue that
// can only answer "who" cannot be costed to an order, reconciled against a
// backflush, or defended in a variance review — which is the whole reason the
// reference is mandatory.
func hasIssueReference(in store.CreateIssueInput) bool {
	for _, ref := range []*string{in.CostCenter, in.ProductionOrderRef, in.WorkOrderRef} {
		if ref != nil && strings.TrimSpace(*ref) != "" {
			return true
		}
	}
	return false
}

func (a *API) CreateIssue(c *gin.Context) {
	in, createdBy, err := a.bindIssueInput(c)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	if a.Cfg.IssueRequireReference && !hasIssueReference(in) {
		badRequest(c, errNoIssueReference)
		return
	}
	in.CreatedBy = createdBy
	a.withIdempotency(c, func() (int, any) {
		iss, err := a.Store.CreateIssue(c.Request.Context(), in)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, iss
	})
}

func (a *API) IssueForDepartment(c *gin.Context) {
	in, createdBy, err := a.bindIssueInput(c)
	if err != nil {
		badRequest(c, err.Error())
		return
	}
	if in.Department == nil || *in.Department == "" {
		badRequest(c, "department is required")
		return
	}
	// This path creates and posts in one call, so an unreferenced issue here
	// reaches the ledger immediately rather than sitting in draft where somebody
	// might notice. FR-ISS-14 allows a consumables issue straight to a cost
	// centre — the cost centre is the reference, and it still has to be named.
	if a.Cfg.IssueRequireReference && !hasIssueReference(in) {
		badRequest(c, errNoIssueReference)
		return
	}
	in.CreatedBy = createdBy
	a.withIdempotency(c, func() (int, any) {
		iss, err := a.Store.CreateIssue(c.Request.Context(), in)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		iss, err = a.Store.PostIssue(c.Request.Context(), iss.ID, createdBy)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, iss
	})
}

func (a *API) PostIssue(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid issue id")
		return
	}
	var actorID *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		actorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		iss, err := a.Store.PostIssue(c.Request.Context(), id, actorID)
		if err != nil {
			if errors.Is(err, store.ErrInsufficientStock) {
				// The message names the department whose stock ran short.
				return http.StatusUnprocessableEntity, gin.H{"error": insufficientStockMessage(err)}
			}
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusOK, iss
	})
}

func (a *API) bindIssueInput(c *gin.Context) (store.CreateIssueInput, *uuid.UUID, error) {
	var body struct {
		Department         string `json:"department"`
		CostCenter         string `json:"cost_center"`
		ProductionOrderRef string `json:"production_order_ref"`
		WorkOrderRef       string `json:"work_order_ref"`
		RequestedBy        string `json:"requested_by"`
		Priority           string `json:"priority"`
		BatchBusinessID    string `json:"batch_business_id"`
		Notes              string `json:"notes"`
		// FacilityCode is the line-level bin fallback, for a caller that knows
		// the site but not the bin — same as receipts and adjustments.
		FacilityCode string `json:"facility_code"`
		Lines        []struct {
			ItemID    string  `json:"item_id"`
			ItemSKU   string  `json:"item_sku"`
			Qty       float64 `json:"qty"`
			UOM       string  `json:"uom"`
			BinCode   string  `json:"bin_code"`
			LotKey    string  `json:"lot_key"`
			SerialKey string  `json:"serial_key"`
			// Department is whose stock the line draws (its own first, then
			// General): a department code or name, or "General". Empty means
			// the issue's department when that names a stock pool (an HR
			// department, or before the switch to HR codes a department
			// some stock or item is kept under), else the item's department.
			Department string `json:"department"`
		} `json:"lines"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		return store.CreateIssueInput{}, nil, err
	}
	var lines []store.IssueLineInput
	for _, l := range body.Lines {
		// Issuing was the last write path still demanding a UUID, which meant
		// stock could be received and adjusted from a flat-record client but
		// never issued — the app had a Stock In and no Stock Out.
		itemID, err := a.resolveItemID(c.Request.Context(), l.ItemID, l.ItemSKU)
		if err != nil {
			return store.CreateIssueInput{}, nil, err
		}
		binCode, err := a.resolveBinCode(c.Request.Context(), l.BinCode, body.FacilityCode)
		if err != nil {
			return store.CreateIssueInput{}, nil, err
		}
		uom := l.UOM
		if uom == "" {
			uom = "ea"
		}
		lines = append(lines, store.IssueLineInput{
			ItemID: itemID, Qty: l.Qty, UOM: uom, BinCode: binCode, LotKey: l.LotKey, SerialKey: l.SerialKey,
			Department: departmentBody(l.Department),
		})
	}
	var createdBy *uuid.UUID
	if uid, ok := middleware.UserID(c); ok {
		createdBy = &uid
	}
	return store.CreateIssueInput{
		Department:         strPtr(body.Department),
		CostCenter:         strPtr(body.CostCenter),
		ProductionOrderRef: strPtr(body.ProductionOrderRef),
		WorkOrderRef:       strPtr(body.WorkOrderRef),
		RequestedBy:        strPtr(body.RequestedBy),
		Priority:           strPtr(body.Priority),
		BatchBusinessID:    strPtr(body.BatchBusinessID),
		Notes:              strPtr(body.Notes),
		Lines:              lines,
		// Resolved here rather than in the store: whether this caller may move a
		// restricted item is a fact about the request, and the store has no
		// claims to ask.
		AllowRestrictedItems: callerHolds(c, PermOverrideItemStatus),
	}, createdBy, nil
}

// ListWorkOrderConsumption answers "what did these work orders consume, and
// what did it cost" — the parts half of a maintenance job's cost. Callers pass
// work_order_ref (repeatable, or comma-separated) and/or since/until (RFC 3339
// or YYYY-MM-DD) over posted_at.
func (a *API) ListWorkOrderConsumption(c *gin.Context) {
	var refs []string
	for _, raw := range c.QueryArray("work_order_ref") {
		for _, r := range strings.Split(raw, ",") {
			if r = strings.TrimSpace(r); r != "" {
				refs = append(refs, r)
			}
		}
	}
	if len(refs) > 500 {
		badRequest(c, "at most 500 work_order_ref values per request")
		return
	}
	since, err := parseOptionalTime(c.Query("since"))
	if err != nil {
		badRequest(c, "since: "+err.Error())
		return
	}
	until, err := parseOptionalTime(c.Query("until"))
	if err != nil {
		badRequest(c, "until: "+err.Error())
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	items, err := a.Store.ListWorkOrderConsumption(c.Request.Context(), store.ConsumptionFilter{
		WorkOrderRefs: refs, Since: since, Until: until, Limit: limit,
	})
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func parseOptionalTime(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return &t, nil
		}
	}
	return nil, errors.New("use RFC 3339 or YYYY-MM-DD")
}
