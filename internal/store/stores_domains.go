package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

// CRUD for the flat stores-domain record tables (migration 010). These carry no
// stock side-effects — they are workspace record keeping for the storesiag
// alerts, returns, gate-pass, warranty, and event views.
//
// Update semantics: every text column uses COALESCE(NULLIF($n, ''), col) so a
// PATCH that omits a field (or sends it empty) PRESERVES the stored value rather
// than blanking it. This is a partial-update contract — clients only need to send
// the fields they are changing. It notably protects columns set by side-channel
// actions (e.g. a gate pass's return_date stamped by ReturnGatePass) from being
// wiped when the record is later edited from a form that never carried that field.
// Trade-off: a text field cannot be cleared back to empty via update (acceptable
// for these record tables). Numeric columns are set directly.

// --- stock thresholds (alerts) ---------------------------------------------

// A threshold names its item by code (wh_stock_thresholds.item_code, migration
// 051). The item text stays for display and for rows not yet matched; when the
// code is known the list shows the item's CURRENT name.
const thresholdCols = `t.id, COALESCE(i.name, t.item), COALESCE(t.item_code, ''), t.dept, t.facility_id, COALESCE(fc.code, ''), COALESCE(fc.name, ''), t.current_qty, t.min_qty, t.reorder_qty, t.alert_method, t.status, t.deactivated_at, COALESCE(t.deactivated_by, ''), t.created_at, t.updated_at`
const thresholdFrom = ` FROM wh_stock_thresholds t LEFT JOIN wh_items i ON t.item_code IS NOT NULL AND lower(i.sku) = lower(t.item_code)
	LEFT JOIN wh_facilities fc ON fc.id = t.facility_id`

func scanThreshold(row pgx.Row) (models.StockThreshold, error) {
	var t models.StockThreshold
	err := row.Scan(&t.ID, &t.Item, &t.ItemCode, &t.Dept, &t.FacilityID, &t.FacilityCode, &t.FacilityName, &t.CurrentQty, &t.MinQty, &t.ReorderQty, &t.AlertMethod, &t.Status, &t.DeactivatedAt, &t.DeactivatedBy, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (s *Store) getThreshold(ctx context.Context, id uuid.UUID) (models.StockThreshold, error) {
	out, err := scanThreshold(s.pool.QueryRow(ctx, `SELECT `+thresholdCols+thresholdFrom+` WHERE t.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.StockThreshold{}, ErrNotFound
	}
	return out, err
}

// thresholdInactive is the SQL test for a deactivated threshold; low stock
// uses the same status reading (it only counts 'active').
const thresholdInactive = `lower(btrim(t.status)) = 'inactive'`

// ListThresholds returns active thresholds; includeInactive adds the
// deactivated ones (shown with status Inactive and who/when).
func (s *Store) ListThresholds(ctx context.Context, includeInactive bool) ([]models.StockThreshold, error) {
	where := ` WHERE NOT (` + thresholdInactive + `)`
	if includeInactive {
		where = ``
	}
	rows, err := s.pool.Query(ctx, `SELECT `+thresholdCols+thresholdFrom+where+` ORDER BY COALESCE(i.name, t.item)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.StockThreshold{}
	for rows.Next() {
		t, err := scanThreshold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) CreateThreshold(ctx context.Context, t models.StockThreshold) (models.StockThreshold, error) {
	// A threshold's department is an HR department code (migration 044):
	// low stock matches it against balances' codes.
	dept, err := resolveDepartment(ctx, s.pool, t.Dept)
	if err != nil {
		return models.StockThreshold{}, err
	}
	t.Dept = dept
	code, name, err := resolveItemRef(ctx, s.pool, t.ItemCode, t.Item)
	if err != nil {
		return models.StockThreshold{}, err
	}
	facilityID, err := s.resolveThresholdFacility(ctx, t)
	if err != nil {
		return models.StockThreshold{}, err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_stock_thresholds (item, item_code, dept, current_qty, min_qty, reorder_qty, alert_method, status, facility_id)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE(NULLIF($7, ''), 'System'), COALESCE(NULLIF($8, ''), 'Active'), $9)
		RETURNING id`, name, nullIfEmpty(code), t.Dept, t.CurrentQty, t.MinQty, t.ReorderQty, t.AlertMethod, t.Status, facilityID).Scan(&id)
	if err != nil {
		return models.StockThreshold{}, err
	}
	return s.getThreshold(ctx, id)
}

func (s *Store) UpdateThreshold(ctx context.Context, id uuid.UUID, t models.StockThreshold, by string) (models.StockThreshold, error) {
	var curItem, curCode, curDept string
	err := s.pool.QueryRow(ctx, `SELECT item, COALESCE(item_code, ''), dept FROM wh_stock_thresholds WHERE id = $1`, id).Scan(&curItem, &curCode, &curDept)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.StockThreshold{}, ErrNotFound
	}
	if err != nil {
		return models.StockThreshold{}, err
	}
	// An empty dept leaves the stored one (partial update); a value is
	// resolved to its HR code unless it is unchanged.
	if strings.TrimSpace(t.Dept) != "" {
		dept, err := resolveChangedDepartment(ctx, s.pool, curDept, t.Dept)
		if err != nil {
			return models.StockThreshold{}, err
		}
		t.Dept = dept
	}
	code, name, err := resolveItemRefUpdate(ctx, s.pool, curItem, curCode, t.ItemCode, t.Item)
	if err != nil {
		return models.StockThreshold{}, err
	}
	// Naming no site leaves the stored one (a site threshold cannot be moved
	// back to the central pool by a partial update: deactivate it and add a new one).
	facilityID, err := s.resolveThresholdFacility(ctx, t)
	if err != nil {
		return models.StockThreshold{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_stock_thresholds SET facility_id=COALESCE($11, facility_id), item=COALESCE(NULLIF($2, ''), item), item_code=$9, dept=COALESCE(NULLIF($3, ''), dept),
			current_qty=$4, min_qty=$5, reorder_qty=$6,
			alert_method=COALESCE(NULLIF($7, ''), alert_method), status=COALESCE(NULLIF($8, ''), status),
			-- who/when follow the status: stamped when it becomes Inactive (kept if it already was), cleared otherwise
			deactivated_at = CASE WHEN lower(btrim(COALESCE(NULLIF($8, ''), status))) = 'inactive' THEN COALESCE(deactivated_at, NOW()) END,
			deactivated_by = CASE WHEN lower(btrim(COALESCE(NULLIF($8, ''), status))) = 'inactive' THEN COALESCE(NULLIF(deactivated_by, ''), $10) ELSE '' END,
			updated_at=NOW()
		WHERE id=$1`, id, name, t.Dept, t.CurrentQty, t.MinQty, t.ReorderQty, t.AlertMethod, t.Status, nullIfEmpty(code), by, facilityID)
	if err != nil {
		return models.StockThreshold{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.StockThreshold{}, ErrNotFound
	}
	return s.getThreshold(ctx, id)
}

// resolveThresholdFacility is the site a threshold names, by facility_code or
// facility_id; nil when it names none (the central pool). An unknown site is
// ErrInvalidArgument. A site threshold is checked only while its site has a
// department (see ListLowStock).
func (s *Store) resolveThresholdFacility(ctx context.Context, t models.StockThreshold) (*uuid.UUID, error) {
	code := strings.TrimSpace(t.FacilityCode)
	if code == "" && t.FacilityID == nil {
		return nil, nil
	}
	var id uuid.UUID
	var err error
	if code != "" {
		err = s.pool.QueryRow(ctx, `SELECT id FROM wh_facilities WHERE code = $1`, code).Scan(&id)
	} else {
		err = s.pool.QueryRow(ctx, `SELECT id FROM wh_facilities WHERE id = $1`, *t.FacilityID).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: unknown site %q", ErrInvalidArgument, code)
	}
	if err != nil {
		return nil, err
	}
	if code != "" && t.FacilityID != nil && *t.FacilityID != id {
		return nil, fmt.Errorf("%w: facility_code and facility_id name different sites", ErrInvalidArgument)
	}
	return &id, nil
}

// DeactivateThreshold is what DELETE /stock-thresholds/:id does: the row stays,
// with status Inactive and who/when. Already inactive is a no-op (the first
// deactivation's who/when is kept). Low stock ignores it; base-unit changes
// still rescale it, so reactivating gives the right numbers.
func (s *Store) DeactivateThreshold(ctx context.Context, id uuid.UUID, by string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_stock_thresholds SET status='Inactive', deactivated_at=COALESCE(deactivated_at, NOW()),
			deactivated_by=COALESCE(NULLIF(deactivated_by, ''), $2), updated_at=NOW()
		WHERE id=$1 AND lower(btrim(status)) <> 'inactive'`, id, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var one int
		if err := s.pool.QueryRow(ctx, `SELECT 1 FROM wh_stock_thresholds WHERE id=$1`, id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
	}
	return nil
}

// ReactivateThreshold sets an Inactive threshold back to Active and clears
// who/when. Already active is a no-op.
func (s *Store) ReactivateThreshold(ctx context.Context, id uuid.UUID) (models.StockThreshold, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_stock_thresholds SET status='Active', deactivated_at=NULL, deactivated_by='', updated_at=NOW()
		WHERE id=$1 AND lower(btrim(status)) = 'inactive'`, id)
	if err != nil {
		return models.StockThreshold{}, err
	}
	_ = tag
	return s.getThreshold(ctx, id)
}

// --- stock returns ----------------------------------------------------------

const returnCols = `r.id, COALESCE(i.name, r.item), COALESCE(r.item_code, ''), r.sku, r.qty, r.returned_by, r.condition, r.linked_ref, r.action, r.status, r.notes, r.return_date, r.fleet_claim_ref, r.cancel_reason, r.cancelled_at, r.cancelled_by, r.created_at, r.updated_at`
const returnFrom = ` FROM wh_returns r LEFT JOIN wh_items i ON r.item_code IS NOT NULL AND lower(i.sku) = lower(r.item_code)`

func scanReturn(row pgx.Row) (models.StockReturn, error) {
	var r models.StockReturn
	err := row.Scan(&r.ID, &r.Item, &r.ItemCode, &r.SKU, &r.Qty, &r.ReturnedBy, &r.Condition, &r.LinkedRef, &r.Action, &r.Status, &r.Notes, &r.ReturnDate, &r.FleetClaimRef, &r.CancelReason, &r.CancelledAt, &r.CancelledBy, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func (s *Store) getReturn(ctx context.Context, id uuid.UUID) (models.StockReturn, error) {
	out, err := scanReturn(s.pool.QueryRow(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.StockReturn{}, ErrNotFound
	}
	return out, err
}

func (s *Store) ListReturns(ctx context.Context) ([]models.StockReturn, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+returnCols+returnFrom+` ORDER BY r.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.StockReturn{}
	for rows.Next() {
		r, err := scanReturn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// returnCodeInput is the code a caller named for a return: item_code, else the
// older sku field (which has always carried the item code).
func returnCodeInput(r models.StockReturn) string {
	if strings.TrimSpace(r.ItemCode) != "" {
		return r.ItemCode
	}
	return r.SKU
}

func (s *Store) CreateReturn(ctx context.Context, r models.StockReturn) (models.StockReturn, error) {
	code, name, err := resolveItemRef(ctx, s.pool, returnCodeInput(r), r.Item)
	if err != nil {
		return models.StockReturn{}, err
	}
	sku := r.SKU
	if code != "" {
		sku = code
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_returns (item, item_code, sku, qty, returned_by, condition, linked_ref, action, status, notes, return_date, fleet_claim_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE(NULLIF($9, ''), 'Pending'), $10, $11, COALESCE($12, ''))
		RETURNING id`, name, nullIfEmpty(code), sku, r.Qty, r.ReturnedBy, r.Condition, r.LinkedRef, r.Action, r.Status, r.Notes, r.ReturnDate, r.FleetClaimRef).Scan(&id)
	if err != nil {
		return models.StockReturn{}, err
	}
	return s.getReturn(ctx, id)
}

func (s *Store) UpdateReturn(ctx context.Context, id uuid.UUID, r models.StockReturn) (models.StockReturn, error) {
	var curItem, curCode, curStatus string
	err := s.pool.QueryRow(ctx, `SELECT item, COALESCE(item_code, ''), status FROM wh_returns WHERE id = $1`, id).Scan(&curItem, &curCode, &curStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.StockReturn{}, ErrNotFound
	}
	if err != nil {
		return models.StockReturn{}, err
	}
	// A cancelled return is closed; and cancelling goes through Cancel so the
	// reason, who and when are always recorded.
	if returnIsCancelled(curStatus) {
		return models.StockReturn{}, fmt.Errorf("%w: this return is cancelled and can no longer be edited", ErrConflict)
	}
	if returnIsCancelled(r.Status) {
		return models.StockReturn{}, fmt.Errorf("%w: cancel a return with POST /returns/{id}/cancel and a reason", ErrConflict)
	}
	code, name, err := resolveItemRefUpdate(ctx, s.pool, curItem, curCode, returnCodeInput(r), r.Item)
	if err != nil {
		return models.StockReturn{}, err
	}
	sku := r.SKU
	if code != "" {
		sku = code
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_returns SET item=COALESCE(NULLIF($2, ''), item), item_code=$13, sku=COALESCE(NULLIF($3, ''), sku), qty=$4,
			returned_by=COALESCE(NULLIF($5, ''), returned_by), condition=COALESCE(NULLIF($6, ''), condition),
			linked_ref=COALESCE(NULLIF($7, ''), linked_ref), action=COALESCE(NULLIF($8, ''), action),
			status=COALESCE(NULLIF($9, ''), status), notes=COALESCE(NULLIF($10, ''), notes),
			return_date=COALESCE(NULLIF($11, ''), return_date),
			fleet_claim_ref=COALESCE(NULLIF($12, ''), fleet_claim_ref), updated_at=NOW()
		WHERE id=$1`, id, name, sku, r.Qty, r.ReturnedBy, r.Condition, r.LinkedRef, r.Action, r.Status, r.Notes, r.ReturnDate, r.FleetClaimRef, nullIfEmpty(code))
	if err != nil {
		return models.StockReturn{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.StockReturn{}, ErrNotFound
	}
	return s.getReturn(ctx, id)
}

func returnIsCancelled(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "cancelled")
}

// A return here is a record of goods handed back; no stock movement is posted
// for one (nothing links wh_returns to wh_movements), so cancelling needs no
// reversal. It is still a document: it is cancelled with a reason, and only a
// return nobody has acted on may be deleted outright.
//
// CancelReturn sets status Cancelled with the reason, who and when. A reason
// is required; an already cancelled return is a conflict.
func (s *Store) CancelReturn(ctx context.Context, id uuid.UUID, reason, by string) (models.StockReturn, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return models.StockReturn{}, fmt.Errorf("%w: a reason is required to cancel a return", ErrInvalidArgument)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_returns SET status='Cancelled', cancel_reason=$2, cancelled_at=NOW(), cancelled_by=$3, updated_at=NOW()
		WHERE id=$1 AND lower(btrim(status)) <> 'cancelled'`, id, reason, by)
	if err != nil {
		return models.StockReturn{}, err
	}
	if tag.RowsAffected() == 0 {
		var one int
		if err := s.pool.QueryRow(ctx, `SELECT 1 FROM wh_returns WHERE id=$1`, id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return models.StockReturn{}, ErrNotFound
		} else if err != nil {
			return models.StockReturn{}, err
		}
		return models.StockReturn{}, fmt.Errorf("%w: this return is already cancelled", ErrConflict)
	}
	return s.getReturn(ctx, id)
}

// DeleteReturn removes a return only when nothing has happened to it: status
// still Pending and no fleet claim attached. Otherwise it is a conflict that
// tells the caller to cancel instead. (No return moves stock in this service;
// "never moved stock" is therefore always true, and Pending is the extra guard
// that it was never processed.)
func (s *Store) DeleteReturn(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM wh_returns WHERE id=$1 AND lower(btrim(status)) = 'pending' AND btrim(fleet_claim_ref) = ''`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var one int
		if err := s.pool.QueryRow(ctx, `SELECT 1 FROM wh_returns WHERE id=$1`, id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		return fmt.Errorf("%w: this return has been processed and cannot be deleted; cancel it with a reason instead (POST /v1/returns/%s/cancel)", ErrConflict, id)
	}
	return nil
}

// --- warranties -------------------------------------------------------------

const warrantyCols = `id, item, supplier, asset_ref, purchase_date, expiry_date, duration, covers, contact, status, created_at, updated_at`

func scanWarranty(row pgx.Row) (models.Warranty, error) {
	var w models.Warranty
	err := row.Scan(&w.ID, &w.Item, &w.Supplier, &w.AssetRef, &w.PurchaseDate, &w.ExpiryDate, &w.Duration, &w.Covers, &w.Contact, &w.Status, &w.CreatedAt, &w.UpdatedAt)
	return w, err
}

func (s *Store) ListWarranties(ctx context.Context) ([]models.Warranty, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+warrantyCols+` FROM wh_warranties ORDER BY expiry_date`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.Warranty{}
	for rows.Next() {
		w, err := scanWarranty(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) CreateWarranty(ctx context.Context, w models.Warranty) (models.Warranty, error) {
	return scanWarranty(s.pool.QueryRow(ctx, `
		INSERT INTO wh_warranties (item, supplier, asset_ref, purchase_date, expiry_date, duration, covers, contact, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE(NULLIF($9, ''), 'Active'))
		RETURNING `+warrantyCols, w.Item, w.Supplier, w.AssetRef, w.PurchaseDate, w.ExpiryDate, w.Duration, w.Covers, w.Contact, w.Status))
}

func (s *Store) UpdateWarranty(ctx context.Context, id uuid.UUID, w models.Warranty) (models.Warranty, error) {
	out, err := scanWarranty(s.pool.QueryRow(ctx, `
		UPDATE wh_warranties SET item=COALESCE(NULLIF($2, ''), item), supplier=COALESCE(NULLIF($3, ''), supplier),
			asset_ref=COALESCE(NULLIF($4, ''), asset_ref), purchase_date=COALESCE(NULLIF($5, ''), purchase_date),
			expiry_date=COALESCE(NULLIF($6, ''), expiry_date), duration=COALESCE(NULLIF($7, ''), duration),
			covers=COALESCE(NULLIF($8, ''), covers), contact=COALESCE(NULLIF($9, ''), contact),
			status=COALESCE(NULLIF($10, ''), status), updated_at=NOW()
		WHERE id=$1 RETURNING `+warrantyCols, id, w.Item, w.Supplier, w.AssetRef, w.PurchaseDate, w.ExpiryDate, w.Duration, w.Covers, w.Contact, w.Status))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Warranty{}, ErrNotFound
	}
	return out, err
}

func (s *Store) DeleteWarranty(ctx context.Context, id uuid.UUID) error {
	return s.deleteByID(ctx, `DELETE FROM wh_warranties WHERE id=$1`, id)
}

// --- event requests ---------------------------------------------------------

const eventCols = `id, event_name, items, qty, dept, requested_by, needed_by, return_date, status, notes, created_at, updated_at`

func scanEvent(row pgx.Row) (models.EventRequest, error) {
	var e models.EventRequest
	err := row.Scan(&e.ID, &e.EventName, &e.Items, &e.Qty, &e.Dept, &e.RequestedBy, &e.NeededBy, &e.ReturnDate, &e.Status, &e.Notes, &e.CreatedAt, &e.UpdatedAt)
	return e, err
}

func (s *Store) ListEventRequests(ctx context.Context) ([]models.EventRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+eventCols+` FROM wh_event_requests ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.EventRequest{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CreateEventRequest(ctx context.Context, e models.EventRequest) (models.EventRequest, error) {
	return scanEvent(s.pool.QueryRow(ctx, `
		INSERT INTO wh_event_requests (event_name, items, qty, dept, requested_by, needed_by, return_date, status, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE(NULLIF($8, ''), 'Requested'), $9)
		RETURNING `+eventCols, e.EventName, e.Items, e.Qty, e.Dept, e.RequestedBy, e.NeededBy, e.ReturnDate, e.Status, e.Notes))
}

func (s *Store) UpdateEventRequest(ctx context.Context, id uuid.UUID, e models.EventRequest) (models.EventRequest, error) {
	out, err := scanEvent(s.pool.QueryRow(ctx, `
		UPDATE wh_event_requests SET event_name=COALESCE(NULLIF($2, ''), event_name), items=COALESCE(NULLIF($3, ''), items),
			qty=$4, dept=COALESCE(NULLIF($5, ''), dept), requested_by=COALESCE(NULLIF($6, ''), requested_by),
			needed_by=COALESCE(NULLIF($7, ''), needed_by), return_date=COALESCE(NULLIF($8, ''), return_date),
			status=COALESCE(NULLIF($9, ''), status), notes=COALESCE(NULLIF($10, ''), notes), updated_at=NOW()
		WHERE id=$1 RETURNING `+eventCols, id, e.EventName, e.Items, e.Qty, e.Dept, e.RequestedBy, e.NeededBy, e.ReturnDate, e.Status, e.Notes))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.EventRequest{}, ErrNotFound
	}
	return out, err
}

func (s *Store) DeleteEventRequest(ctx context.Context, id uuid.UUID) error {
	return s.deleteByID(ctx, `DELETE FROM wh_event_requests WHERE id=$1`, id)
}

// --- small tools ------------------------------------------------------------

const smallToolCols = `id, tag_no, name, category, custodian, dept, issued, return_by, condition, status, notes, created_at, updated_at`

func scanSmallTool(row pgx.Row) (models.SmallTool, error) {
	var t models.SmallTool
	err := row.Scan(&t.ID, &t.TagNo, &t.Name, &t.Category, &t.Custodian, &t.Dept, &t.Issued, &t.ReturnBy, &t.Condition, &t.Status, &t.Notes, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (s *Store) ListSmallTools(ctx context.Context) ([]models.SmallTool, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+smallToolCols+` FROM wh_small_tools ORDER BY tag_no, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.SmallTool{}
	for rows.Next() {
		t, err := scanSmallTool(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) CreateSmallTool(ctx context.Context, t models.SmallTool) (models.SmallTool, error) {
	return scanSmallTool(s.pool.QueryRow(ctx, `
		INSERT INTO wh_small_tools (tag_no, name, category, custodian, dept, issued, return_by, condition, status, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE(NULLIF($8, ''), 'Good'), COALESCE(NULLIF($9, ''), 'In Store'), $10)
		RETURNING `+smallToolCols, t.TagNo, t.Name, t.Category, t.Custodian, t.Dept, t.Issued, t.ReturnBy, t.Condition, t.Status, t.Notes))
}

func (s *Store) UpdateSmallTool(ctx context.Context, id uuid.UUID, t models.SmallTool) (models.SmallTool, error) {
	out, err := scanSmallTool(s.pool.QueryRow(ctx, `
		UPDATE wh_small_tools SET tag_no=COALESCE(NULLIF($2, ''), tag_no), name=COALESCE(NULLIF($3, ''), name),
			category=COALESCE(NULLIF($4, ''), category), custodian=COALESCE(NULLIF($5, ''), custodian), dept=COALESCE(NULLIF($6, ''), dept),
			issued=COALESCE(NULLIF($7, ''), issued), return_by=COALESCE(NULLIF($8, ''), return_by),
			condition=COALESCE(NULLIF($9, ''), condition), status=COALESCE(NULLIF($10, ''), status),
			notes=COALESCE(NULLIF($11, ''), notes), updated_at=NOW()
		WHERE id=$1 RETURNING `+smallToolCols, id, t.TagNo, t.Name, t.Category, t.Custodian, t.Dept, t.Issued, t.ReturnBy, t.Condition, t.Status, t.Notes))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.SmallTool{}, ErrNotFound
	}
	return out, err
}

func (s *Store) DeleteSmallTool(ctx context.Context, id uuid.UUID) error {
	return s.deleteByID(ctx, `DELETE FROM wh_small_tools WHERE id=$1`, id)
}

// --- shared -----------------------------------------------------------------

func (s *Store) deleteByID(ctx context.Context, query string, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, query, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
