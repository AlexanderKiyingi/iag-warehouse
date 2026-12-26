package models

import (
	"time"

	"github.com/google/uuid"
)

// Flat stores-domain records backing storesiag views that have no deeper
// warehouse model (alerts, returns, gate passes, warranties, event requests).

type StockThreshold struct {
	ID       uuid.UUID `json:"id"`
	Item     string    `json:"item"`
	ItemCode string    `json:"item_code"` // wh_items.sku; set from the name when that is unique
	Dept     string    `json:"dept"`
	// FacilityID/FacilityCode/FacilityName: the site the threshold is for, nil
	// and "" for the central pool (migration 055). On write, facility_code
	// (or facility_id) names the site; on PATCH, leaving both out keeps it.
	FacilityID   *uuid.UUID `json:"facility_id"`
	FacilityCode string     `json:"facility_code"`
	FacilityName string     `json:"facility_name"`
	CurrentQty   float64    `json:"current_qty"`
	MinQty       float64    `json:"min_qty"`
	ReorderQty   float64    `json:"reorder_qty"`
	AlertMethod  string     `json:"alert_method"`
	Status       string     `json:"status"`
	// Set when the threshold is made Inactive (DELETE, or status set by hand);
	// cleared on reactivation.
	DeactivatedAt *time.Time `json:"deactivated_at"`
	DeactivatedBy string     `json:"deactivated_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type StockReturn struct {
	ID            uuid.UUID `json:"id"`
	Item          string    `json:"item"`
	ItemCode      string    `json:"item_code"` // wh_items.sku; set from sku or a unique name
	SKU           string    `json:"sku"`
	Qty           float64   `json:"qty"`
	ReturnedBy    string    `json:"returned_by"`
	Condition     string    `json:"condition"`
	LinkedRef     string    `json:"linked_ref"`
	Action        string    `json:"action"`
	Status        string    `json:"status"`
	Notes         string    `json:"notes"`
	ReturnDate    string    `json:"return_date"`
	FleetClaimRef string    `json:"fleet_claim_ref"`
	// Set by POST /returns/:id/cancel (status becomes Cancelled).
	CancelReason string     `json:"cancel_reason"`
	CancelledAt  *time.Time `json:"cancelled_at"`
	CancelledBy  string     `json:"cancelled_by"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type GatePass struct {
	ID           uuid.UUID `json:"id"`
	GatePassNo   string    `json:"gate_pass_no"`
	Items        string    `json:"items"`
	IssuedTo     string    `json:"issued_to"`
	Dept         string    `json:"dept"`
	Purpose      string    `json:"purpose"`
	DateOut      string    `json:"date_out"`
	ReturnBy     string    `json:"return_by"`
	ReturnDate   string    `json:"return_date"`
	Status       string    `json:"status"`
	AuthorizedBy string    `json:"authorized_by"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Warranty struct {
	ID           uuid.UUID `json:"id"`
	Item         string    `json:"item"`
	Supplier     string    `json:"supplier"`
	AssetRef     string    `json:"asset_ref"`
	PurchaseDate string    `json:"purchase_date"`
	ExpiryDate   string    `json:"expiry_date"`
	Duration     string    `json:"duration"`
	Covers       string    `json:"covers"`
	Contact      string    `json:"contact"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type EventRequest struct {
	ID          uuid.UUID `json:"id"`
	EventName   string    `json:"event_name"`
	Items       string    `json:"items"`
	Qty         float64   `json:"qty"`
	Dept        string    `json:"dept"`
	RequestedBy string    `json:"requested_by"`
	NeededBy    string    `json:"needed_by"`
	ReturnDate  string    `json:"return_date"`
	Status      string    `json:"status"`
	Notes       string    `json:"notes"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type SmallTool struct {
	ID        uuid.UUID `json:"id"`
	TagNo     string    `json:"tag_no"`
	Name      string    `json:"name"`
	Category  string    `json:"category"`
	Custodian string    `json:"custodian"`
	Dept      string    `json:"dept"`
	Issued    string    `json:"issued"`
	ReturnBy  string    `json:"return_by"`
	Condition string    `json:"condition"`
	Status    string    `json:"status"`
	Notes     string    `json:"notes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
