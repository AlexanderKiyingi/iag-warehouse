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

// balanceKey is one stock position. Department is part of the key since
// migration 043; "" is General (no department) stock.
type balanceKey struct {
	ItemID     uuid.UUID
	BinID      uuid.UUID
	LotKey     string
	SerialKey  string
	Department string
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

// deductAvailableBalanceTx removes qty from one department's FREE stock at a
// position, i.e. available = qty - reserved. It blocks hold/damaged rows and
// refuses to dip into stock reserved for an open pick list (so an issue or
// transfer can't take what a pick has already allocated). It draws from
// key.Department only — never General, never another department — which is
// what a bin transfer or a department transfer wants. Issues and production
// consumption use drawDepartmentStockTx, which falls back on General.
func (s *Store) deductAvailableBalanceTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	draws, err := s.planPoolsTx(ctx, tx, key, qty, false)
	if err != nil {
		return err
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	for _, d := range draws {
		if _, err := tx.Exec(ctx, `
			UPDATE wh_stock_balances SET qty = qty - $6, updated_at = NOW()
			WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
			key.ItemID, key.BinID, lotKey, serialKey, d.Department, d.Qty); err != nil {
			return err
		}
	}
	return nil
}

// reserveBalanceTx allocates qty of one department's free stock at a position
// to an open pick list or replenishment task (reserved += qty), failing when
// the free balance (qty - reserved) can't cover it. Locks the row so
// concurrent reservations/issues serialize. Callers that may fall back on
// General plan the split first (planPoolsTx) and reserve each part here.
func (s *Store) reserveBalanceTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) error {
	if qty <= 0 {
		return nil
	}
	draws, err := s.planPoolsTx(ctx, tx, key, qty, false)
	if err != nil {
		return err
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	for _, d := range draws {
		if _, err := tx.Exec(ctx, `
			UPDATE wh_stock_balances SET reserved = reserved + $6, updated_at = NOW()
			WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
			key.ItemID, key.BinID, lotKey, serialKey, d.Department, d.Qty); err != nil {
			return err
		}
	}
	return nil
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
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey, key.Department,
	).Scan(&currentQty, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return insufficientIn(key.Department, false)
	}
	if err != nil {
		return err
	}
	if status != models.StatusAvailable {
		return ErrStockNotAvailable
	}
	if currentQty < qty {
		return insufficientIn(key.Department, false)
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances
		SET qty = qty - $6, reserved = GREATEST(reserved - $6, 0), updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
		key.ItemID, key.BinID, lotKey, serialKey, key.Department, qty,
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
		SET reserved = GREATEST(reserved - $6, 0), updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
		key.ItemID, key.BinID, lotKey, serialKey, key.Department, qty,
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
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey, key.Department,
	).Scan(&currentQty)

	if errors.Is(err, pgx.ErrNoRows) {
		if delta < 0 {
			return insufficientIn(key.Department, false)
		}
		// A quality status belongs to the goods, not to who owns them: a new
		// department row at a position whose other rows are on QC hold is on
		// hold too, so receiving a held lot under another department cannot
		// make part of it issuable (ReleaseQCHold then frees every row).
		if status == models.StatusAvailable {
			var held bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM wh_stock_balances
				               WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
				                 AND department <> $5 AND status = 'hold')`,
				key.ItemID, key.BinID, lotKey, serialKey, key.Department).Scan(&held); err != nil {
				return err
			}
			if held {
				status = models.StatusHold
			}
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO wh_stock_balances (item_id, bin_id, lot_key, serial_key, department, qty, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (item_id, bin_id, lot_key, serial_key, department) DO UPDATE SET
				qty = wh_stock_balances.qty + EXCLUDED.qty,
				status = CASE WHEN EXCLUDED.qty = 0 THEN wh_stock_balances.status ELSE $7 END,
				updated_at = NOW()`,
			key.ItemID, key.BinID, lotKey, serialKey, key.Department, delta, status)
		return err
	}
	if err != nil {
		return err
	}
	if currentQty+delta < 0 {
		return insufficientIn(key.Department, false)
	}
	_, err = tx.Exec(ctx, `
		UPDATE wh_stock_balances
		SET qty = qty + $6,
			status = CASE WHEN $6 = 0 THEN status ELSE $7 END,
			updated_at = NOW()
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
		key.ItemID, key.BinID, lotKey, serialKey, key.Department, delta, status)
	return err
}

// setBalanceStatusTx sets the status of a lot at a position in every
// department: a quality status belongs to the goods, not to who owns them.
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
			ref_type, ref_id, batch_business_id, actor_id, occurred_at, attrs,
			department, to_department
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,COALESCE($12,NOW()),$13,$14,$15)
		RETURNING id`,
		in.MovementType, in.ItemID, in.FromBinID, in.ToBinID, in.Qty, lotKey, serialKey,
		// attrs is NOT NULL: pgx encodes a nil map as SQL NULL, not as '{}', and no
		// caller sets it, so passing it through raw makes every movement insert —
		// and therefore every receipt, issue, transfer and adjustment — fail on the
		// constraint. The column default never applies because the value is
		// supplied explicitly.
		in.RefType, in.RefID, in.BatchBusinessID, in.ActorID, in.OccurredAt, attrsOrEmpty(in.Attrs),
		in.Department, in.ToDepartment,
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
	// Department is whose stock moved ("" = General). ToDepartment is whose
	// stock it became, for transfer and department_transfer movements (the
	// same as Department for a transfer that kept it); otherwise "".
	Department   string
	ToDepartment string
}

// LowStockItem is one (item, department pool) whose free stock has fallen
// below its minimum.
type LowStockItem struct {
	ItemID uuid.UUID `json:"item_id"`
	SKU    string    `json:"sku"`
	Name   string    `json:"name"`
	UOM    string    `json:"uom"`
	// Qty is what the pool can draw, the same stock an issue for that
	// department would take: free stock (on-hand in 'available' balances less
	// what open pick lists have reserved) in the department's own rows plus
	// General rows, summed over every bin. For the General pool it is General
	// rows only. Stock on hold or damaged cannot be issued, and reserved stock
	// is already promised, so neither counts. 0 when the pool has no stock.
	Qty    float64 `json:"qty"`
	MinQty float64 `json:"min_qty"`
	// MaxQty is wh_items.max_qty for the item's own department pool, nil when
	// the item has no maximum set (a stored 0 counts as none) or the minimum
	// came from a stock threshold.
	MaxQty *float64 `json:"max_qty"`
	// ReorderQty is how much to buy: up to max_qty when one is set above the
	// current quantity, else back up to min_qty (or a threshold's own reorder
	// quantity). Never negative.
	ReorderQty float64 `json:"reorder_qty"`
	// Department is who a restock is charged to: the pool's department; for
	// the General pool of an item with no department, the department that
	// drew the most of it on posted issues in the last 90 days, else "".
	Department string `json:"department"`
	// StockDepartment is the department whose stock pool is low, as stock
	// stores it: the HR code after the switch to HR codes, the stored text
	// before it; "" = General.
	StockDepartment string `json:"stock_department"`
	// DepartmentName and StockDepartmentName are the HR names of Department
	// and StockDepartment ("General" for '').
	DepartmentName      string `json:"department_name"`
	StockDepartmentName string `json:"stock_department_name"`
	// BinID/BinCode name the bin holding the most of what the pool can draw,
	// for the stores desk to look in. The check itself is on the pool's total
	// across bins. Nil/"" when the pool has no stock anywhere.
	BinID   *uuid.UUID `json:"bin_id"`
	BinCode string     `json:"bin_code"`
	// FacilityCode/FacilityName/FacilityDepartment name the department-owned
	// site this row is for (migration 055); all "" for the central pool.
	// Department and StockDepartment are then the site's department.
	FacilityCode       string `json:"facility_code"`
	FacilityName       string `json:"facility_name"`
	FacilityDepartment string `json:"facility_department"`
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

// ListLowStock reports every (active item, department pool) whose free stock
// is below its minimum, including pools with no stock rows at all. Draft,
// restricted, obsolete and blocked items are left out: they are not to be
// restocked automatically.
//
// Pools are matched exactly as a write would draw them: balances by their
// stored department, and the item's department, threshold departments and
// issue history through wh_department_key (migration 044) — as stored before
// the switch to HR codes, mapped onto the HR code after it, the same rule
// itemDefaultDepartment and resolveSourceDepartment apply. So the pool low
// stock measures is always the stock an issue for that department could
// take.
//
// Sites (wh_facilities.department, migration 055). A site with no department
// is a central store site; the sites of the central pool, taken together, are
// measured exactly as before, and stock held at a department-owned site does
// NOT count toward them. A site WITH a department is checked on its own, and
// only where an Active threshold names that site (wh_stock_thresholds.facility_id):
// its free stock over all its bins (the site department's rows plus General
// rows held there) against that threshold's minimum, charged to the site's
// department. Setting a site's department therefore raises no request until a
// site threshold exists. With no site departments set the result is the same
// as before sites had one.
//
// The pools checked for an item, each measured on what it can draw (its own
// free stock plus General, as an issue for it would draw):
//
//   - The item's own department (General when it has none), against
//     wh_items.min_qty / max_qty.
//   - Any other department named by an Active wh_stock_thresholds row for the
//     item (by item code; by SKU or name for rows with no code yet), against the threshold's minimum (the largest
//     when several match). A threshold naming the item's own department, or
//     none, is ignored: wh_items.min_qty governs those.
//
// A department pool that holds stock but has neither is not checked: it has
// no minimum.
//
// The department charged for a department's pool is that department. For the
// General pool it is the store's lowStockGeneralDept (LOW_STOCK_GENERAL_DEPARTMENT,
// e.g. STORES: the central store restocks shared items), normalised through
// wh_department_key like every other department value; with none set, the
// department that issued the item most in the last 90 days, else ''.
func (s *Store) ListLowStock(ctx context.Context) ([]LowStockItem, error) {
	rows, err := s.pool.Query(ctx, `
		WITH per_bin AS (
			SELECT b.item_id, b.department, b.bin_id, f.id AS facility_id,
			       wh_department_key(f.department) AS site_dept,
			       SUM(b.qty) AS on_hand,
			       SUM(GREATEST(b.qty - b.reserved, 0)) AS free
			FROM wh_stock_balances b
			JOIN wh_bins bn ON bn.id = b.bin_id
			JOIN wh_zones z ON z.id = bn.zone_id
			JOIN wh_facilities f ON f.id = z.facility_id
			WHERE b.status = 'available'
			GROUP BY b.item_id, b.department, b.bin_id, f.id, wh_department_key(f.department)
		),
		thr AS (
			SELECT i.id AS item_id, wh_department_key(t.dept) AS department,
			       MAX(t.min_qty) AS min_qty, MAX(t.reorder_qty) AS reorder_qty
			FROM wh_stock_thresholds t
			JOIN wh_items i ON CASE WHEN t.item_code IS NOT NULL
			                        THEN LOWER(TRIM(t.item_code)) = LOWER(i.sku)
			                        ELSE LOWER(TRIM(t.item)) IN (LOWER(i.sku), LOWER(i.name)) END
			WHERE LOWER(TRIM(t.status)) = 'active'
			  AND i.status = 'active'
			  AND t.facility_id IS NULL
			  AND wh_department_key(t.dept) <> ''
			  AND wh_department_key(t.dept) <> wh_department_key(i.department)
			GROUP BY i.id, wh_department_key(t.dept)
		),
		site_thr AS (
			SELECT i.id AS item_id, f.id AS facility_id, wh_department_key(f.department) AS department,
			       MAX(t.min_qty) AS min_qty, MAX(t.reorder_qty) AS reorder_qty
			FROM wh_stock_thresholds t
			JOIN wh_facilities f ON f.id = t.facility_id
			JOIN wh_items i ON CASE WHEN t.item_code IS NOT NULL
			                        THEN LOWER(TRIM(t.item_code)) = LOWER(i.sku)
			                        ELSE LOWER(TRIM(t.item)) IN (LOWER(i.sku), LOWER(i.name)) END
			WHERE LOWER(TRIM(t.status)) = 'active'
			  AND i.status = 'active'
			  AND wh_department_key(f.department) <> ''
			GROUP BY i.id, f.id, wh_department_key(f.department)
		),
		targets AS (
			SELECT i.id AS item_id, NULL::uuid AS facility_id, wh_department_key(i.department) AS department, i.min_qty AS min_qty,
			       NULLIF(i.max_qty, 0) AS max_qty, 0::numeric AS reorder_qty
			FROM wh_items i
			WHERE i.min_qty > 0
			  AND i.status = 'active'
			UNION ALL
			SELECT thr.item_id, NULL::uuid, thr.department, thr.min_qty, NULL::numeric, thr.reorder_qty
			FROM thr
			WHERE thr.min_qty > 0
			UNION ALL
			SELECT st.item_id, st.facility_id, st.department, st.min_qty, NULL::numeric, st.reorder_qty
			FROM site_thr st
			WHERE st.min_qty > 0
		),
		pooled AS (
			SELECT tg.item_id, tg.facility_id, tg.department, tg.min_qty, tg.max_qty, tg.reorder_qty,
			       COALESCE((SELECT SUM(pb.free) FROM per_bin pb
			                 WHERE pb.item_id = tg.item_id
			                   AND (pb.department = tg.department OR pb.department = '')
			                   AND (CASE WHEN tg.facility_id IS NULL THEN pb.site_dept = ''
			                             ELSE pb.facility_id = tg.facility_id END)), 0) AS qty,
			       (SELECT pb.bin_id FROM per_bin pb
			        JOIN wh_bins bn ON bn.id = pb.bin_id
			        WHERE pb.item_id = tg.item_id
			          AND (pb.department = tg.department OR pb.department = '')
			          AND (CASE WHEN tg.facility_id IS NULL THEN pb.site_dept = ''
			                    ELSE pb.facility_id = tg.facility_id END)
			        GROUP BY pb.bin_id, bn.code
			        HAVING SUM(pb.on_hand) > 0
			        ORDER BY SUM(pb.on_hand) DESC, bn.code
			        LIMIT 1) AS bin_id
			FROM targets tg
		)
		SELECT i.id, i.sku, i.name, i.uom, p.qty, p.min_qty, p.max_qty, p.reorder_qty,
		       COALESCE(NULLIF(p.department, ''), NULLIF(wh_department_key($2), ''), (
		           SELECT wh_department_key(iss.department)
		           FROM wh_issue_lines l
		           JOIN wh_issues iss ON iss.id = l.issue_id
		           WHERE l.item_id = i.id
		             AND iss.status = 'posted'
		             AND iss.posted_at >= NOW() - $1::interval
		             AND COALESCE(TRIM(iss.department), '') <> ''
		           GROUP BY wh_department_key(iss.department)
		           ORDER BY SUM(l.qty) DESC, wh_department_key(iss.department)
		           LIMIT 1
		       ), '') AS department,
		       p.department AS stock_department,
		       p.bin_id, COALESCE(bn.code, ''),
		       COALESCE(fc.code, ''), COALESCE(fc.name, ''),
		       CASE WHEN p.facility_id IS NULL THEN '' ELSE p.department END
		FROM pooled p
		JOIN wh_items i ON i.id = p.item_id
		LEFT JOIN wh_bins bn ON bn.id = p.bin_id
		LEFT JOIN wh_facilities fc ON fc.id = p.facility_id
		WHERE p.qty < p.min_qty
		ORDER BY i.sku, i.id, p.department, COALESCE(fc.code, '')`, lowStockDepartmentWindow, s.lowStockGeneralDept)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := s.DepartmentNames(ctx)
	var out []LowStockItem
	for rows.Next() {
		var row LowStockItem
		var thresholdReorder float64
		if err := rows.Scan(&row.ItemID, &row.SKU, &row.Name, &row.UOM, &row.Qty, &row.MinQty, &row.MaxQty,
			&thresholdReorder, &row.Department, &row.StockDepartment, &row.BinID, &row.BinCode,
			&row.FacilityCode, &row.FacilityName, &row.FacilityDepartment); err != nil {
			return nil, err
		}
		maxQty := 0.0
		if row.MaxQty != nil {
			maxQty = *row.MaxQty
		}
		row.ReorderQty = lowStockReorder(row.Qty, row.MinQty, maxQty, thresholdReorder)
		row.DepartmentName = DepartmentName(names, row.Department)
		row.StockDepartmentName = DepartmentName(names, row.StockDepartment)
		out = append(out, row)
	}
	return out, rows.Err()
}

// lowStockReorder is LowStockReorderQty, except that a stock threshold's own
// reorder quantity, when it set one, is what to buy for that department.
func lowStockReorder(qty, minQty, maxQty, thresholdReorder float64) float64 {
	if thresholdReorder > 0 {
		return thresholdReorder
	}
	return LowStockReorderQty(qty, minQty, maxQty)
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
	//
	// The department comes back from the stored row, so the event can never
	// disagree with the ledger about whose stock moved.
	var department, toDepartment string
	if err := tx.QueryRow(ctx, `
		UPDATE wh_movements
		SET unit_cost = $2, total_cost = $3, cost_currency = $4
		WHERE id = $1
		RETURNING department, to_department`,
		movementID, cost.UnitCost, cost.TotalCost, cost.Currency).Scan(&department, &toDepartment); err != nil {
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
		Department:    department,
		ToDepartment:  toDepartment,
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
// caller didn't specify one. Only stock the line may draw counts: the line's
// department plus General (just General for a line with no department). Within
// a bin those are added together, because the draw itself falls back on General.
// Selection is FEFO (first-expiry-first-out): bins are ordered by the lot's
// earliest expiry (untracked/no-expiry stock last), then bins whose own
// department stock covers the line (so General is only touched when needed),
// then best-fit by free balance so near-expiry stock leaves first and large
// bins aren't fragmented. Free balance is qty - reserved, so stock already
// allocated to a pick isn't offered. If no single bin can satisfy the qty it
// falls back to the fullest free bin so the downstream deduction returns a
// clean insufficient-stock error. Lot/serial-tracked lines target their exact
// (lot, serial).
func (s *Store) pickAvailableBinCode(ctx context.Context, itemID uuid.UUID, qty float64, lotKey, serialKey, dept string) (string, error) {
	lotKey, serialKey = normalizeKeys(lotKey, serialKey)
	const expiryOrder = `(SELECT MIN(lt.expiry_on) FROM wh_lots lt WHERE lt.lot_key = $2 AND $2 <> '')`
	const pooled = `
		SELECT bn.code,
		       SUM(b.qty - b.reserved) AS free,
		       SUM(CASE WHEN b.department = $5 THEN b.qty - b.reserved ELSE 0 END) AS own_free
		FROM wh_stock_balances b
		JOIN wh_bins bn ON bn.id = b.bin_id
		WHERE b.item_id = $1 AND b.status = 'available'
		  AND b.lot_key = $2 AND b.serial_key = $3
		  AND (b.department = $5 OR b.department = '')
		GROUP BY bn.code`
	var code string
	err := s.pool.QueryRow(ctx, `
		SELECT code FROM (`+pooled+`) p
		WHERE p.free >= $4
		ORDER BY `+expiryOrder+` ASC NULLS LAST, (p.own_free >= $4) DESC, p.free ASC, p.code
		LIMIT 1`, itemID, lotKey, serialKey, qty, dept).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `
			SELECT code FROM (`+pooled+`) p
			WHERE p.free > 0 AND $4::numeric IS NOT NULL
			ORDER BY `+expiryOrder+` ASC NULLS LAST, p.free DESC, p.code
			LIMIT 1`, itemID, lotKey, serialKey, qty, dept).Scan(&code)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", insufficientIn(dept, true)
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
