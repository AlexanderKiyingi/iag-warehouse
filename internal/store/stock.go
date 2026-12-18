package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/inventory"
	"iag-warehouse/backend/internal/models"
)

type balanceKey struct {
	ItemID    uuid.UUID
	BinID     uuid.UUID
	LotKey    string
	SerialKey string
}

func normalizeKeys(lotKey, serialKey string) (string, string) {
	if lotKey == "" {
		lotKey = ""
	}
	if serialKey == "" {
		serialKey = ""
	}
	return lotKey, serialKey
}

// deductAvailableBalanceTx removes qty from a balance row's FREE stock, i.e.
// available = qty - reserved. It blocks hold/damaged rows and refuses to dip
// into stock reserved for an open pick list (so an issue/transfer can't take
// what a pick has already allocated). Reservations default to zero, so for the
// common unreserved case this behaves exactly as a plain on-hand deduction.
func (s *Store) deductAvailableBalanceTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	var currentQty, reserved float64
	var status string
	err := tx.QueryRow(ctx, `
		SELECT qty, reserved, status FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey,
	).Scan(&currentQty, &reserved, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInsufficientStock
	}
	if err != nil {
		return err
	}
	if status != models.StatusAvailable {
		return ErrStockNotAvailable
	}
	if currentQty-reserved < qty {
		return ErrInsufficientStock
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances SET qty = qty - $5, updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4`,
		key.ItemID, key.BinID, lotKey, serialKey, qty,
	)
	return err
}

// reserveBalanceTx allocates qty of a balance row's free stock to an open pick
// list (reserved += qty), failing when the free balance (qty - reserved) can't
// cover it. Locks the row so concurrent reservations/issues serialize.
func (s *Store) reserveBalanceTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	var currentQty, reserved float64
	var status string
	err := tx.QueryRow(ctx, `
		SELECT qty, reserved, status FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey,
	).Scan(&currentQty, &reserved, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInsufficientStock
	}
	if err != nil {
		return err
	}
	if status != models.StatusAvailable {
		return ErrStockNotAvailable
	}
	if currentQty-reserved < qty {
		return ErrInsufficientStock
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances SET reserved = reserved + $5, updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4`,
		key.ItemID, key.BinID, lotKey, serialKey, qty,
	)
	return err
}

// consumeReservedTx fulfils a reservation on pick confirm: it removes qty from
// on-hand and releases the matching reservation (reserved is floored at 0 so a
// legacy pick created before reservations existed still confirms cleanly). The
// on-hand check guards against a stale/over-confirmed line.
func (s *Store) consumeReservedTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	var currentQty float64
	var status string
	err := tx.QueryRow(ctx, `
		SELECT qty, status FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey,
	).Scan(&currentQty, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInsufficientStock
	}
	if err != nil {
		return err
	}
	if status != models.StatusAvailable {
		return ErrStockNotAvailable
	}
	if currentQty < qty {
		return ErrInsufficientStock
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances
		SET qty = qty - $5, reserved = GREATEST(reserved - $5, 0), updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4`,
		key.ItemID, key.BinID, lotKey, serialKey, qty,
	)
	return err
}

// releaseReservationTx frees a reservation on pick cancel (reserved -= qty,
// floored at 0). Lenient: a missing row is a no-op.
func (s *Store) releaseReservationTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	_, err := tx.Exec(ctx, `
		UPDATE wh_stock_balances
		SET reserved = GREATEST(reserved - $5, 0), updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4`,
		key.ItemID, key.BinID, lotKey, serialKey, qty,
	)
	return err
}

// adjustBalanceTx applies a signed delta to a stock position, creating it if it
// does not exist yet.
//
// It cannot be written as a single INSERT ... ON CONFLICT DO UPDATE. Postgres
// evaluates CHECK constraints against the tuple *proposed* for insertion before
// it detects the conflict, so once migration 005 added `qty >= 0` every negative
// delta failed the constraint on the insert candidate even when the row already
// existed and the resulting balance would have been perfectly positive — which
// broke every downward adjustment and cycle-count correction.
//
// So: lock the position, decide, then write. The existing row is locked FOR
// UPDATE so concurrent adjustments to the same position serialise, and the
// insert branch keeps ON CONFLICT DO UPDATE to close the race where two callers
// create the same position at once. That branch is only reachable with a
// non-negative delta, so its insert candidate can never trip the constraint.
func (s *Store) adjustBalanceTx(ctx context.Context, tx pgx.Tx, key balanceKey, delta float64, status string) error {
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	if status == "" {
		status = models.StatusAvailable
	}

	var currentQty float64
	err := tx.QueryRow(ctx, `
		SELECT qty FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey,
	).Scan(&currentQty)

	if errors.Is(err, pgx.ErrNoRows) {
		if delta < 0 {
			return ErrInsufficientStock
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, qty, status)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (item_id, bin_id, lot_key, serial_key) DO UPDATE SET
				qty = wh_stock_balances.qty + EXCLUDED.qty,
				status = CASE WHEN EXCLUDED.qty = 0 THEN wh_stock_balances.status ELSE $6 END,
				updated_at = NOW()`,
			key.ItemID, key.BinID, lotKey, serialKey, delta, status)
		return err
	}
	if err != nil {
		return err
	}
	if currentQty+delta < 0 {
		return ErrInsufficientStock
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances
		SET qty = qty + $5,
			status = CASE WHEN $5 = 0 THEN status ELSE $6 END,
			updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4`,
		key.ItemID, key.BinID, lotKey, serialKey, delta, status)
	return err
}

func (s *Store) setBalanceStatusTx(ctx context.Context, tx pgx.Tx, itemID, binID uuid.UUID, lotKey, status string) error {
	lotKey, _ = normalizeKeys(lotKey, "")
	tag, err := tx.Exec(ctx, `
		UPDATE wh_stock_balances SET status = $4, updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3`,
		itemID, binID, lotKey, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) insertMovementTx(ctx context.Context, tx pgx.Tx, in movementInput) (uuid.UUID, error) {
	lotKey, serialKey := normalizeKeys(in.LotKey, in.SerialKey)
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO wh_movements (
			movement_type, item_id, from_bin_id, to_bin_id, qty, lot_key, serial_key,
			ref_type, ref_id, batch_business_id, actor_id, occurred_at, attrs
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,COALESCE($12,NOW()),$13)
		RETURNING id`,
		in.MovementType, in.ItemID, in.FromBinID, in.ToBinID, in.Qty, lotKey, serialKey,
		// attrs is NOT NULL: pgx encodes a nil map as SQL NULL, not as '{}', and no
		// caller sets it, so passing it through raw makes every movement insert —
		// and therefore every receipt, issue, transfer and adjustment — fail on the
		// constraint. The column default never applies because the value is
		// supplied explicitly.
		in.RefType, in.RefID, in.BatchBusinessID, in.ActorID, in.OccurredAt, attrsOrEmpty(in.Attrs),
	).Scan(&id)
	return id, err
}

type movementInput struct {
	MovementType    string
	ItemID          *uuid.UUID
	FromBinID       *uuid.UUID
	ToBinID         *uuid.UUID
	Qty             float64
	LotKey          string
	SerialKey       string
	RefType         *string
	RefID           *uuid.UUID
	BatchBusinessID *string
	ActorID         *uuid.UUID
	OccurredAt      *time.Time
	Attrs           map[string]any
}

type LowStockItem struct {
	ItemID uuid.UUID `json:"item_id"`
	SKU    string    `json:"sku"`
	Name   string    `json:"name"`
	UOM    string    `json:"uom"`
	// Qty is the item's free stock across every bin: on-hand in 'available'
	// balances less what open pick lists have reserved. Stock on hold or
	// damaged cannot be issued, and reserved stock is already promised, so
	// neither counts towards the minimum. 0 when the item has no stock at all.
	Qty    float64 `json:"qty"`
	MinQty float64 `json:"min_qty"`
	// MaxQty is wh_items.max_qty, nil when the item has no maximum set (a
	// stored 0 counts as none).
	MaxQty *float64 `json:"max_qty"`
	// ReorderQty is how much to buy: up to max_qty when one is set above the
	// current quantity, else back up to min_qty. Never negative.
	ReorderQty float64 `json:"reorder_qty"`
	// Department is who a restock is charged to: the item's own department
	// when set, else the department that drew the most of it on posted issues
	// in the last 90 days, else "".
	Department string `json:"department"`
	// StockDepartment is the department whose stock pool is low. Stock is not
	// split by department yet, so this is the item's own department (trimmed),
	// "" meaning General.
	StockDepartment string `json:"stock_department"`
	// BinID/BinCode name the bin holding the most of the item, for the stores
	// desk to look in. The check itself is on the item's total across bins.
	// Nil/"" when the item has no stock anywhere.
	BinID   *uuid.UUID `json:"bin_id"`
	BinCode string     `json:"bin_code"`
}

// LowStockReorderQty is the quantity procurement should requisition for an item
// that has fallen below its minimum: fill to the maximum when one is set above
// what is on hand, otherwise back up to the minimum. Never negative.
func LowStockReorderQty(qty, minQty, maxQty float64) float64 {
	need := minQty - qty
	if maxQty > qty {
		need = maxQty - qty
	}
	if need < 0 {
		return 0
	}
	return need
}

// lowStockDepartmentWindow is how far back the issue history is read when an
// item has no department of its own.
const lowStockDepartmentWindow = "90 days"

// ListLowStock returns every active item with a minimum whose free stock,
// summed over all bins, is below that minimum — including items with no stock
// rows at all. Draft, restricted, obsolete and blocked items are left out:
// they are not to be restocked automatically.
func (s *Store) ListLowStock(ctx context.Context) ([]LowStockItem, error) {
	rows, err := s.pool.Query(ctx, `
		WITH per_bin AS (
			SELECT b.item_id, b.bin_id,
			       SUM(b.qty) AS on_hand,
			       SUM(GREATEST(b.qty - b.reserved, 0)) AS free
			FROM wh_stock_balances b
			WHERE b.status = 'available'
			GROUP BY b.item_id, b.bin_id
		),
		totals AS (
			SELECT item_id, SUM(free) AS qty FROM per_bin GROUP BY item_id
		),
		top_bin AS (
			SELECT DISTINCT ON (p.item_id) p.item_id, p.bin_id, bn.code
			FROM per_bin p
			JOIN wh_bins bn ON bn.id = p.bin_id
			WHERE p.on_hand > 0
			ORDER BY p.item_id, p.on_hand DESC, bn.code
		),
		low AS (
			SELECT i.id, i.sku, i.name, i.uom, COALESCE(t.qty, 0) AS qty, i.min_qty,
			       NULLIF(i.max_qty, 0) AS max_qty, TRIM(i.department) AS department,
			       tb.bin_id, COALESCE(tb.code, '') AS code
			FROM wh_items i
			LEFT JOIN totals t ON t.item_id = i.id
			LEFT JOIN top_bin tb ON tb.item_id = i.id
			WHERE i.min_qty > 0
			  AND i.status = 'active'
			  AND COALESCE(t.qty, 0) < i.min_qty
		)
		SELECT low.id, low.sku, low.name, low.uom, low.qty, low.min_qty, low.max_qty,
		       COALESCE(NULLIF(low.department, ''), (
		           SELECT TRIM(iss.department)
		           FROM wh_issue_lines l
		           JOIN wh_issues iss ON iss.id = l.issue_id
		           WHERE l.item_id = low.id
		             AND iss.status = 'posted'
		             AND iss.posted_at >= NOW() - $1::interval
		             AND COALESCE(TRIM(iss.department), '') <> ''
		           GROUP BY TRIM(iss.department)
		           ORDER BY SUM(l.qty) DESC, TRIM(iss.department)
		           LIMIT 1
		       ), '') AS department,
		       low.department AS stock_department,
		       low.bin_id, low.code
		FROM low
		ORDER BY low.sku, low.id`, lowStockDepartmentWindow)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LowStockItem
	for rows.Next() {
		var row LowStockItem
		if err := rows.Scan(&row.ItemID, &row.SKU, &row.Name, &row.UOM, &row.Qty, &row.MinQty, &row.MaxQty,
			&row.Department, &row.StockDepartment, &row.BinID, &row.BinCode); err != nil {
			return nil, err
		}
		maxQty := 0.0
		if row.MaxQty != nil {
			maxQty = *row.MaxQty
		}
		row.ReorderQty = LowStockReorderQty(row.Qty, row.MinQty, maxQty)
		out = append(out, row)
	}
	return out, rows.Err()
}

// sourceDocType names the upstream document that caused the movement, where
// that decides who accounts for it (see inventory.SourceDocProcurementGRN).
// Empty for movements this service originates, which is all of them but a
// receipt raised from a procurement GRN.
func (s *Store) emitInventoryMovement(ctx context.Context, tx pgx.Tx, movementID uuid.UUID, movementType string, itemID uuid.UUID, sku string, fromBin, toBin *uuid.UUID, qty float64, lotKey, serialKey string, batchID *string, cost movementCost, sourceDocType string) error {
	return s.emitInventoryMovementWithAttrs(ctx, tx, movementID, movementType, itemID, sku, fromBin, toBin, qty, lotKey, serialKey, batchID, cost, sourceDocType, nil)
}

// emitInventoryMovementWithAttrs is emitInventoryMovement plus the free-form
// bag the payload already carries.
//
// It exists as its own entry point rather than a fifteenth positional argument
// on the common path: only the write-off has anything to put in the bag, and
// every other caller would have gained a `nil` that says nothing.
func (s *Store) emitInventoryMovementWithAttrs(ctx context.Context, tx pgx.Tx, movementID uuid.UUID, movementType string, itemID uuid.UUID, sku string, fromBin, toBin *uuid.UUID, qty float64, lotKey, serialKey string, batchID *string, cost movementCost, sourceDocType string, attrs map[string]any) error {
	// Store the valuation alongside the movement, not only on the event.
	// Clearing an order's WIP, or costing a maintenance work order, needs to
	// know what it already consumed, which is a query over past movements —
	// the event stream is not kept. This ran only when the finance bridge was
	// configured, so a deployment without one valued nothing it moved.
	if _, err := tx.Exec(ctx, `
		UPDATE wh_movements
		SET unit_cost = $2, total_cost = $3, cost_currency = $4
		WHERE id = $1`,
		movementID, cost.UnitCost, cost.TotalCost, cost.Currency); err != nil {
		return err
	}
	if s.invBridge == nil {
		return nil
	}
	payload := inventory.MovementPayload{
		Attrs:        attrs,
		MovementID:   movementID.String(),
		MovementType: movementType,
		ItemID:       itemID.String(),
		SKU:          sku,
		Qty:          qty,
		LotKey:       lotKey,
		SerialKey:    serialKey,
		// Valuation (zero unless costing enabled + priced) — finance books the GL
		// from these; a zero total_cost is a no-op downstream.
		UnitCost:      cost.UnitCost,
		TotalCost:     cost.TotalCost,
		AvgCostAfter:  cost.AvgCostAfter,
		Ref:           cost.Ref,
		Currency:      cost.Currency,
		SourceDocType: sourceDocType,
	}
	if fromBin != nil {
		payload.FromBinID = fromBin.String()
	}
	if toBin != nil {
		payload.ToBinID = toBin.String()
	}
	if batchID != nil {
		payload.BatchBusinessID = *batchID
	}
	if attrs != nil {
		if pc, ok := attrs["plant_code"].(string); ok && pc != "" {
			payload.PlantCode = pc
		}
	}
	return s.invBridge.EmitMovementPosted(ctx, tx, payload)
}

// pickAvailableBinCode chooses a concrete bin to issue an item from when the
// caller didn't specify one. Selection is FEFO (first-expiry-first-out): bins
// are ordered by the lot's earliest expiry (untracked/no-expiry stock last),
// then best-fit by free balance so near-expiry stock leaves first and large bins
// aren't fragmented. Free balance is qty - reserved, so stock already allocated
// to a pick isn't offered. If no single bin can satisfy the qty it falls back to
// the fullest free bin so the downstream deduction returns a clean
// ErrInsufficientStock. Lot/serial-tracked lines target their exact (lot, serial).
func (s *Store) pickAvailableBinCode(ctx context.Context, itemID uuid.UUID, qty float64, lotKey, serialKey string) (string, error) {
	lotKey, serialKey = normalizeKeys(lotKey, serialKey)
	const expiryOrder = `(SELECT MIN(lt.expiry_on) FROM wh_lots lt WHERE lt.lot_key = b.lot_key AND b.lot_key <> '')`
	var code string
	err := s.pool.QueryRow(ctx, `
		SELECT bn.code
		FROM wh_stock_balances b
		JOIN wh_bins bn ON bn.id = b.bin_id
		WHERE b.item_id = $1 AND b.status = 'available'
		  AND b.lot_key = $2 AND b.serial_key = $3 AND (b.qty - b.reserved) >= $4
		ORDER BY `+expiryOrder+` ASC NULLS LAST, (b.qty - b.reserved) ASC
		LIMIT 1`, itemID, lotKey, serialKey, qty).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `
			SELECT bn.code
			FROM wh_stock_balances b
			JOIN wh_bins bn ON bn.id = b.bin_id
			WHERE b.item_id = $1 AND b.status = 'available'
			  AND b.lot_key = $2 AND b.serial_key = $3 AND (b.qty - b.reserved) > 0
			ORDER BY `+expiryOrder+` ASC NULLS LAST, (b.qty - b.reserved) DESC
			LIMIT 1`, itemID, lotKey, serialKey).Scan(&code)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInsufficientStock
	}
	return code, err
}

func (s *Store) getItemSKU(ctx context.Context, tx pgx.Tx, itemID uuid.UUID) (string, error) {
	var sku string
	err := tx.QueryRow(ctx, `SELECT sku FROM wh_items WHERE id = $1`, itemID).Scan(&sku)
	return sku, err
}

func attrsOrEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func refType(s string) *string { return &s }

func fmtErr(wrap string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", wrap, err)
}
