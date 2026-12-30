package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/alvor-technologies/iag-platform-go/uom"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/inventory"
	"iag-warehouse/backend/internal/models"
)

// Supplier return statuses (see migration 046).
const (
	ReturnApplied  = "applied"
	ReturnShort    = "short"
	ReturnWaiting  = "waiting"
	ReturnResolved = "resolved"
)

// SupplierReturnLine is one item sent back. ItemID is nil when the SKU is not
// one the warehouse knows; that line is recorded as short for a person.
type SupplierReturnLine struct {
	ID           uuid.UUID  `json:"id,omitempty"`
	ItemID       *uuid.UUID `json:"item_id,omitempty"`
	SKU          string     `json:"sku"`
	UOM          string     `json:"uom"`
	Reason       string     `json:"reason,omitempty"`
	QtyRequested float64    `json:"qty_requested"`
	QtyRemoved   float64    `json:"qty_removed"`
	QtyShort     float64    `json:"qty_short"`
	Note         string     `json:"note,omitempty"`
}

// SupplierReturn is what procurement told the warehouse and what was done.
type SupplierReturn struct {
	ID         uuid.UUID            `json:"id"`
	ReturnRef  string               `json:"return_ref"`
	ReturnNo   string               `json:"return_no"`
	GRNID      string               `json:"grn_id"`
	POID       string               `json:"po_id"`
	ReceiptID  *uuid.UUID           `json:"receipt_id,omitempty"`
	Status     string               `json:"status"`
	Notes      string               `json:"notes"`
	ResolvedBy string               `json:"resolved_by,omitempty"`
	ResolvedAt *time.Time           `json:"resolved_at,omitempty"`
	CreatedAt  time.Time            `json:"created_at"`
	Lines      []SupplierReturnLine `json:"lines"`
}

// SupplierReturnInput is the event, parsed.
type SupplierReturnInput struct {
	ReturnRef, ReturnNo, GRNID, POID string
	Lines                            []SupplierReturnLine
}

// ShortNote says, for the stores desk, what could not be taken out.
func (r SupplierReturn) ShortNote() string {
	var parts []string
	for _, l := range r.Lines {
		if l.QtyShort > 0 {
			name := l.SKU
			if name == "" {
				name = "an unknown item"
			}
			parts = append(parts, fmt.Sprintf("%s × %g %s (%s)", name, l.QtyShort, l.UOM, l.Note))
		}
	}
	return fmt.Sprintf("Return %s to the supplier: %s could not be taken out of stock. Check the goods and decide what to do.",
		r.ReturnNo, strings.Join(parts, "; "))
}

// RecordSupplierReturn stores a return once and applies it when the goods
// receipt for it is known. It never refuses for lack of stock: a return is a
// fact that already happened at the supplier's door, so what cannot be taken
// out is recorded as short for a person. A redelivery returns the stored row.
func (s *Store) RecordSupplierReturn(ctx context.Context, in SupplierReturnInput) (SupplierReturn, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SupplierReturn{}, false, err
	}
	defer tx.Rollback(ctx)

	var id uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_supplier_returns (return_ref, return_no, grn_id, po_id)
		VALUES ($1,$2,$3,$4) ON CONFLICT (return_ref) DO NOTHING RETURNING id`,
		in.ReturnRef, in.ReturnNo, in.GRNID, in.POID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) { // seen before
		_ = tx.Rollback(ctx)
		r, err := s.GetSupplierReturnByRef(ctx, in.ReturnRef)
		return r, false, err
	}
	if err != nil {
		return SupplierReturn{}, false, err
	}
	for _, l := range in.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO wh_supplier_return_lines (return_id, item_id, sku, uom, reason, qty_requested, qty_short, note)
			VALUES ($1,$2,$3,$4,$5,$6,$6,'')`, id, l.ItemID, l.SKU, l.UOM, l.Reason, l.QtyRequested); err != nil {
			return SupplierReturn{}, false, err
		}
	}
	if err := s.applyReturnTx(ctx, tx, id); err != nil {
		return SupplierReturn{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SupplierReturn{}, false, err
	}
	r, err := s.GetSupplierReturn(ctx, id)
	return r, true, err
}

// ApplyWaitingSupplierReturns applies the returns that arrived before the
// receipt for their goods receipt did. Called once the receipt exists.
func (s *Store) ApplyWaitingSupplierReturns(ctx context.Context, grnID string) ([]SupplierReturn, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM wh_supplier_returns WHERE grn_id = $1 AND status = 'waiting' ORDER BY created_at`, grnID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	var out []SupplierReturn
	for _, id := range ids {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return out, err
		}
		if err := s.applyReturnTx(ctx, tx, id); err != nil {
			_ = tx.Rollback(ctx)
			return out, err
		}
		if err := tx.Commit(ctx); err != nil {
			return out, err
		}
		r, err := s.GetSupplierReturn(ctx, id)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// applyReturnTx takes a stored return's goods out of its receipt: off the
// draft receipt's lines when it is not posted yet, out of the bins' stock
// when it is. Only free stock moves (on hand less reserved, any quality
// status); the rest stays on the return as short.
func (s *Store) applyReturnTx(ctx context.Context, tx pgx.Tx, returnID uuid.UUID) error {
	var grnID, returnNo string
	var status string
	if err := tx.QueryRow(ctx, `SELECT grn_id, return_no, status FROM wh_supplier_returns WHERE id = $1 FOR UPDATE`, returnID).Scan(&grnID, &returnNo, &status); err != nil {
		return err
	}
	if status != ReturnWaiting {
		return nil
	}
	var receiptID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT target_id FROM wh_external_refs
		WHERE source_service = 'iag-procurement' AND source_type = 'grn' AND source_id = $1`, grnID).Scan(&receiptID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // stays waiting until the receipt is made
	}
	if err != nil {
		return err
	}
	var receiptStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM wh_receipts WHERE id = $1 FOR UPDATE`, receiptID).Scan(&receiptStatus); err != nil {
		return err
	}

	rows, err := tx.Query(ctx, `
		SELECT l.id, l.item_id, l.qty_requested, l.uom, i.sku
		FROM wh_supplier_return_lines l LEFT JOIN wh_items i ON i.id = l.item_id
		WHERE l.return_id = $1 ORDER BY l.id`, returnID)
	if err != nil {
		return err
	}
	type want struct {
		id     uuid.UUID
		itemID *uuid.UUID
		qty    float64
		uom    string
		sku    string
	}
	var wants []want
	for rows.Next() {
		var w want
		var sku *string
		if err := rows.Scan(&w.id, &w.itemID, &w.qty, &w.uom, &sku); err != nil {
			rows.Close()
			return err
		}
		if sku != nil {
			w.sku = *sku
		}
		wants = append(wants, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	anyShort := false
	for _, w := range wants {
		// The return speaks in the purchase unit, as the receipt did: 1 "bag" is
		// 60 kg of stock. Stock moves in the base unit; the return keeps its own.
		removed, note, factor := 0.0, "", 1.0
		want := w.qty
		badUnit := false
		if w.itemID != nil {
			conv, cerr := s.convertToBase(ctx, tx, *w.itemID, w.qty, w.uom, uom.Purchase)
			switch {
			case errors.Is(cerr, ErrInvalidArgument):
				badUnit = true
			case cerr != nil:
				return cerr
			default:
				want, factor = conv.BaseQty, conv.Factor
			}
		}
		if w.itemID == nil {
			note = "the warehouse has no item with this SKU"
		} else if badUnit {
			note = fmt.Sprintf("the item has no unit called %q", w.uom)
		} else if receiptStatus == models.ReceiptDraft {
			removed, err = s.cutDraftReceiptTx(ctx, tx, receiptID, *w.itemID, want)
			if removed < want {
				note = "the receipt does not list this much"
			}
		} else {
			removed, note, err = s.takeBackPostedTx(ctx, tx, receiptID, returnID, *w.itemID, w.sku, want)
		}
		if err != nil {
			return err
		}
		removed /= factor
		short := w.qty - removed
		if short < 0.0005 {
			short = 0
		}
		if short > 0 {
			anyShort = true
		}
		if _, err := tx.Exec(ctx, `UPDATE wh_supplier_return_lines SET qty_removed = $2, qty_short = $3, note = $4 WHERE id = $1`,
			w.id, removed, short, note); err != nil {
			return err
		}
	}
	next := ReturnApplied
	if anyShort {
		next = ReturnShort
	}
	_, err = tx.Exec(ctx, `UPDATE wh_supplier_returns SET status = $2, receipt_id = $3, updated_at = NOW() WHERE id = $1`, returnID, next, receiptID)
	return err
}

// cutDraftReceiptTx lowers a draft receipt's lines for an item by up to qty,
// so staff post only what was kept. Lines that reach zero are removed.
func (s *Store) cutDraftReceiptTx(ctx context.Context, tx pgx.Tx, receiptID, itemID uuid.UUID, qty float64) (float64, error) {
	rows, err := tx.Query(ctx, `SELECT id, qty FROM wh_receipt_lines WHERE receipt_id = $1 AND item_id = $2 ORDER BY qty DESC, id`, receiptID, itemID)
	if err != nil {
		return 0, err
	}
	type line struct {
		id  uuid.UUID
		qty float64
	}
	var lines []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.qty); err != nil {
			rows.Close()
			return 0, err
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	left := qty
	for _, l := range lines {
		if left <= 0 {
			break
		}
		cut := min(l.qty, left)
		if cut >= l.qty {
			if _, err := tx.Exec(ctx, `DELETE FROM wh_receipt_lines WHERE id = $1`, l.id); err != nil {
				return 0, err
			}
		} else if _, err := tx.Exec(ctx, `UPDATE wh_receipt_lines SET qty = qty - $2, entered_qty = GREATEST(entered_qty - $2 / uom_factor, 0) WHERE id = $1`, l.id, cut); err != nil {
			return 0, err
		}
		left -= cut
	}
	return qty - left, nil
}

// takeBackPostedTx takes returned goods out of the bins a posted receipt put
// them in, as an issue that finance does not value (it books the return from
// procurement's event). It takes only free stock and records what is left.
func (s *Store) takeBackPostedTx(ctx context.Context, tx pgx.Tx, receiptID, returnID uuid.UUID, itemID uuid.UUID, sku string, qty float64) (float64, string, error) {
	rows, err := tx.Query(ctx, `SELECT bin_id, lot_key, department, batch_business_id FROM wh_receipt_lines WHERE receipt_id = $1 AND item_id = $2 ORDER BY id`, receiptID, itemID)
	if err != nil {
		return 0, "", err
	}
	type pos struct {
		bin     uuid.UUID
		lot     string
		dept    string
		batchID *string
	}
	var positions []pos
	for rows.Next() {
		var p pos
		if err := rows.Scan(&p.bin, &p.lot, &p.dept, &p.batchID); err != nil {
			rows.Close()
			return 0, "", err
		}
		positions = append(positions, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	if len(positions) == 0 {
		return 0, "the receipt did not list this item", nil
	}
	left := qty
	for _, p := range positions {
		if left <= 0 {
			break
		}
		var have, reserved float64
		err := tx.QueryRow(ctx, `
			SELECT qty, reserved FROM wh_stock_balances
			WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = '' AND department = $4 FOR UPDATE`,
			itemID, p.bin, p.lot, p.dept).Scan(&have, &reserved)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, "", err
		}
		take := min(have-reserved, left)
		if take <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE wh_stock_balances SET qty = qty - $5, updated_at = NOW()
			WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = '' AND department = $4`,
			itemID, p.bin, p.lot, p.dept, take); err != nil {
			return 0, "", err
		}
		bin := p.bin
		movID, err := s.insertMovementTx(ctx, tx, movementInput{
			MovementType: models.MovementIssue, ItemID: &itemID, FromBinID: &bin, Qty: take, LotKey: p.lot,
			RefType: refType("supplier_return"), RefID: &returnID, BatchBusinessID: p.batchID, Department: p.dept,
		})
		if err != nil {
			return 0, "", err
		}
		if err := s.emitInventoryMovement(ctx, tx, movID, models.MovementIssue, itemID, sku, &bin, nil, take, p.lot, "", p.batchID,
			movementCost{}, inventory.SourceDocProcurementReturn); err != nil {
			return 0, "", err
		}
		left -= take
	}
	removed := qty - left
	note := ""
	if left > 0.0005 {
		note = "the rest has already been used, moved or reserved"
		tags, err := receiptAssetTags(ctx, tx, receiptID, itemID)
		if err != nil {
			return 0, "", err
		}
		if len(tags) > 0 {
			note = "received as assets " + strings.Join(tags, ", ") + ": record which one went back, and tell Finance"
		}
	}
	return removed, note, nil
}

func (s *Store) GetSupplierReturnByRef(ctx context.Context, ref string) (SupplierReturn, error) {
	var id uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM wh_supplier_returns WHERE return_ref = $1`, ref).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SupplierReturn{}, ErrNotFound
		}
		return SupplierReturn{}, err
	}
	return s.GetSupplierReturn(ctx, id)
}

func (s *Store) GetSupplierReturn(ctx context.Context, id uuid.UUID) (SupplierReturn, error) {
	list, err := s.supplierReturns(ctx, `WHERE r.id = $1`, id)
	if err != nil {
		return SupplierReturn{}, err
	}
	if len(list) == 0 {
		return SupplierReturn{}, ErrNotFound
	}
	return list[0], nil
}

// ListSupplierReturns lists returns, newest first; status may be empty.
func (s *Store) ListSupplierReturns(ctx context.Context, status string) ([]SupplierReturn, error) {
	if status == "" {
		return s.supplierReturns(ctx, `WHERE $1::text = '' ORDER BY r.created_at DESC LIMIT 200`, "")
	}
	return s.supplierReturns(ctx, `WHERE r.status = $1 ORDER BY r.created_at DESC LIMIT 200`, status)
}

func (s *Store) supplierReturns(ctx context.Context, where string, arg any) ([]SupplierReturn, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.return_ref, r.return_no, r.grn_id, r.po_id, r.receipt_id, r.status, r.notes, r.resolved_by, r.resolved_at, r.created_at
		FROM wh_supplier_returns r `+where, arg)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(x pgx.CollectableRow) (r SupplierReturn, err error) {
		err = x.Scan(&r.ID, &r.ReturnRef, &r.ReturnNo, &r.GRNID, &r.POID, &r.ReceiptID, &r.Status, &r.Notes, &r.ResolvedBy, &r.ResolvedAt, &r.CreatedAt)
		return
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		lr, err := s.pool.Query(ctx, `
			SELECT id, item_id, sku, uom, reason, qty_requested::float8, qty_removed::float8, qty_short::float8, note
			FROM wh_supplier_return_lines WHERE return_id = $1 ORDER BY id`, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Lines, err = pgx.CollectRows(lr, func(x pgx.CollectableRow) (l SupplierReturnLine, err error) {
			err = x.Scan(&l.ID, &l.ItemID, &l.SKU, &l.UOM, &l.Reason, &l.QtyRequested, &l.QtyRemoved, &l.QtyShort, &l.Note)
			return
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ErrReturnNotOpen is a resolve on a return that has no shortfall to settle.
var ErrReturnNotOpen = errors.New("this return has nothing left to settle")

// ResolveSupplierReturn closes a shortfall once a person has dealt with it.
func (s *Store) ResolveSupplierReturn(ctx context.Context, id uuid.UUID, by, note string) (SupplierReturn, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_supplier_returns SET status = 'resolved', notes = $2, resolved_by = $3, resolved_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'short'`, id, strings.TrimSpace(note), by)
	if err != nil {
		return SupplierReturn{}, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.GetSupplierReturn(ctx, id); err != nil {
			return SupplierReturn{}, err
		}
		return SupplierReturn{}, ErrReturnNotOpen
	}
	return s.GetSupplierReturn(ctx, id)
}
