package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
)

// DepartmentTransferInput moves stock from one department to another without
// moving it: same item, bin, lot and serial.
type DepartmentTransferInput struct {
	ItemID    uuid.UUID
	BinCode   string
	LotKey    string
	SerialKey string
	// FromDepartment / ToDepartment: nil = the item's department, pointer to
	// "" = General (no department).
	FromDepartment *string
	ToDepartment   *string
	Qty            float64
	Reason         string
	ActorID        *uuid.UUID
}

// ValidateDepartmentTransfer is the request-shape check, separate so it can be
// tested without a database: the quantity must be positive and the two
// departments must differ once resolved.
func ValidateDepartmentTransfer(from, to string, qty float64) error {
	if qty <= 0 {
		return fmt.Errorf("%w: qty must be greater than zero", ErrInvalidArgument)
	}
	if from == to {
		return fmt.Errorf("%w: from_department and to_department are the same (%s)", ErrInvalidArgument, DepartmentLabel(from))
	}
	return nil
}

// CreateDepartmentTransfer hands qty of one department's stock to another in
// place. It takes only the source department's free stock (never General as a
// fallback: the caller named whose stock it is), refuses stock on QC hold, and
// refuses to take stock that sits on a handling unit, since the plate's
// contents would then claim more than the department holds. It writes one
// department_transfer movement and publishes the usual movement event, at no
// cost: the item's average cost is the same whoever owns the stock.
func (s *Store) CreateDepartmentTransfer(ctx context.Context, in DepartmentTransferInput) (models.DepartmentTransfer, error) {
	if in.Qty <= 0 {
		return models.DepartmentTransfer{}, fmt.Errorf("%w: qty must be greater than zero", ErrInvalidArgument)
	}
	bin, _, err := s.GetBinByCode(ctx, strings.TrimSpace(in.BinCode))
	if err != nil {
		return models.DepartmentTransfer{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.DepartmentTransfer{}, err
	}
	defer tx.Rollback(ctx)

	from, err := lineDepartment(ctx, tx, in.ItemID, in.FromDepartment)
	if err != nil {
		return models.DepartmentTransfer{}, err
	}
	// From may be any department this item has stock under, including one HR
	// has closed or a value the remap left unmatched, so such stock can always
	// be moved out; to must be one stock may be added to (an active HR
	// department after the switch), or General.
	to, err := lineTargetDepartment(ctx, tx, in.ItemID, in.ToDepartment)
	if err != nil {
		return models.DepartmentTransfer{}, err
	}
	if err := ValidateDepartmentTransfer(from, to, in.Qty); err != nil {
		return models.DepartmentTransfer{}, err
	}

	lotKey, serialKey := normalizeKeys(in.LotKey, in.SerialKey)
	fromKey := balanceKey{in.ItemID, bin.ID, lotKey, serialKey, from}
	if err := s.deductAvailableBalanceTx(ctx, tx, fromKey, in.Qty); err != nil {
		return models.DepartmentTransfer{}, err
	}

	// Handling-unit contents of the source department may not exceed what it
	// still holds here.
	var left, onPlates float64
	if err := tx.QueryRow(ctx, `
		SELECT qty FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
		in.ItemID, bin.ID, lotKey, serialKey, from).Scan(&left); err != nil {
		return models.DepartmentTransfer{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(c.qty), 0)
		FROM wh_hu_contents c JOIN wh_handling_units h ON h.id = c.hu_id
		WHERE h.bin_id = $1 AND c.item_id = $2 AND c.lot_key = $3 AND c.serial_key = $4 AND c.department = $5
		  AND h.status IN ('open', 'closed')`,
		bin.ID, in.ItemID, lotKey, serialKey, from).Scan(&onPlates); err != nil {
		return models.DepartmentTransfer{}, err
	}
	if left < onPlates {
		return models.DepartmentTransfer{}, fmt.Errorf("%w: %.3f of %s stock here is on handling units — unload it first",
			ErrConflict, onPlates, DepartmentLabel(from))
	}

	if err := s.adjustBalanceTx(ctx, tx, balanceKey{in.ItemID, bin.ID, lotKey, serialKey, to}, in.Qty, models.StatusAvailable); err != nil {
		return models.DepartmentTransfer{}, err
	}

	reason := strings.TrimSpace(in.Reason)
	var attrs map[string]any
	if reason != "" {
		attrs = map[string]any{"reason": reason}
	}
	movID, err := s.insertMovementTx(ctx, tx, movementInput{
		MovementType: models.MovementDepartmentTransfer,
		ItemID:       &in.ItemID,
		FromBinID:    &bin.ID,
		ToBinID:      &bin.ID,
		Qty:          in.Qty,
		LotKey:       lotKey,
		SerialKey:    serialKey,
		RefType:      refType("department_transfer"),
		ActorID:      in.ActorID,
		Attrs:        attrs,
		Department:   from,
		ToDepartment: to,
	})
	if err != nil {
		return models.DepartmentTransfer{}, err
	}
	sku, err := s.getItemSKU(ctx, tx, in.ItemID)
	if err != nil {
		return models.DepartmentTransfer{}, err
	}
	// Cost-neutral, like a bin transfer: the stock stays in the warehouse at
	// the same average cost.
	if err := s.emitInventoryMovementWithAttrs(ctx, tx, movID, models.MovementDepartmentTransfer, in.ItemID, sku,
		&bin.ID, &bin.ID, in.Qty, lotKey, serialKey, nil, movementCost{}, "", attrs); err != nil {
		return models.DepartmentTransfer{}, err
	}

	if s.bus != nil && s.bus.Enabled() {
		data := map[string]any{
			"movement_id":     movID.String(),
			"item_id":         in.ItemID.String(),
			"sku":             sku,
			"bin_code":        bin.Code,
			"lot_key":         lotKey,
			"serial_key":      serialKey,
			"qty":             in.Qty,
			"from_department": from,
			"to_department":   to,
			"department":      from,
			"reason":          reason,
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeDepartmentTransferred, data, movID.String()); err != nil {
			return models.DepartmentTransfer{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return models.DepartmentTransfer{}, err
	}
	return s.GetDepartmentTransfer(ctx, movID)
}

const departmentTransferCols = `
	SELECT m.id, m.item_id, i.sku, i.name, i.uom, m.from_bin_id, b.code, m.lot_key, m.serial_key,
	       m.department, m.to_department, m.qty, COALESCE(m.attrs->>'reason', ''), m.actor_id, m.occurred_at
	FROM wh_movements m
	JOIN wh_items i ON i.id = m.item_id
	JOIN wh_bins b ON b.id = m.from_bin_id
	WHERE m.movement_type = 'department_transfer'`

func scanDepartmentTransfer(row pgx.Row) (models.DepartmentTransfer, error) {
	var t models.DepartmentTransfer
	err := row.Scan(&t.ID, &t.ItemID, &t.SKU, &t.ItemName, &t.UOM, &t.BinID, &t.BinCode, &t.LotKey, &t.SerialKey,
		&t.FromDepartment, &t.ToDepartment, &t.Qty, &t.Reason, &t.ActorID, &t.OccurredAt)
	return t, err
}

// GetDepartmentTransfer reads one department transfer by its movement id.
func (s *Store) GetDepartmentTransfer(ctx context.Context, id uuid.UUID) (models.DepartmentTransfer, error) {
	t, err := scanDepartmentTransfer(s.pool.QueryRow(ctx, departmentTransferCols+` AND m.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// ListDepartmentTransfers lists department transfers newest first. department,
// when set, keeps transfers out of or into it ("" = General); itemID narrows to
// one item.
func (s *Store) ListDepartmentTransfers(ctx context.Context, department *string, itemID *uuid.UUID, limit int) ([]models.DepartmentTransfer, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := departmentTransferCols
	var args []any
	if department != nil {
		args = append(args, *department)
		n := strconv.Itoa(len(args))
		query += ` AND (m.department = $` + n + ` OR m.to_department = $` + n + `)`
	}
	if itemID != nil {
		args = append(args, *itemID)
		query += ` AND m.item_id = $` + strconv.Itoa(len(args))
	}
	args = append(args, limit)
	query += ` ORDER BY m.occurred_at DESC, m.id LIMIT $` + strconv.Itoa(len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.DepartmentTransfer{}
	for rows.Next() {
		t, err := scanDepartmentTransfer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
