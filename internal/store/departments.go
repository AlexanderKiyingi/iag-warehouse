package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

// Stock per department (migration 043).
//
// A stock position is (item, bin, lot, serial, department). Department values
// are the stored text until the switch to HR codes and HR department codes
// after it (migration 044; see hr_departments.go for how a caller's value is
// resolved); "" is General (no department) stock, which any department may
// fall back on.
//
// The rules every write path follows:
//
//   - A line's department defaults to its item's department when the caller
//     names none (lineDepartment / lineTargetDepartment); an issue line's
//     defaults to the issue's department first, when that names a stock pool
//     (headerDepartment).
//   - Issues, production consumption and picks draw only from the line's
//     department, then from General when that runs out, never from another
//     named department (planDepartmentDraw with fallback).
//   - Receipts, adjustments and counts touch exactly the line's department.
//   - Bin transfers keep the department unless the caller names to_department.
//   - Moving stock between departments in place is a department transfer.

// GeneralDepartmentLabel is what a caller sends, in a body or a ?department=
// filter, to mean General (no department) stock. Matched case-insensitively.
const GeneralDepartmentLabel = "General"

// DepartmentLabel is how a department reads in a message: General stock is
// named as such rather than shown as an empty string.
func DepartmentLabel(dept string) string {
	if dept == "" {
		return "General (no department)"
	}
	return dept
}

// ParseDepartmentParam reads a department a caller sent. Empty (after
// trimming) means "not sent" and returns nil, so the item's department
// applies; "General" in any case means General stock and returns "".
func ParseDepartmentParam(raw string) *string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.EqualFold(raw, GeneralDepartmentLabel) {
		empty := ""
		return &empty
	}
	return &raw
}

// ResolveLineDepartment is a line's department: the one the caller named, else
// the item's own (trimmed). A named department is trimmed too, so " Fleet " and
// "Fleet" are one pool.
func ResolveLineDepartment(requested *string, itemDepartment string) string {
	if requested != nil {
		return strings.TrimSpace(*requested)
	}
	return strings.TrimSpace(itemDepartment)
}

// InsufficientStockError is ErrInsufficientStock naming the department whose
// stock ran short. errors.Is(err, ErrInsufficientStock) still holds, so every
// existing check keeps working.
type InsufficientStockError struct {
	Department string
	// WithGeneral is true when General stock was also counted (issues, picks,
	// production consumption by a named department).
	WithGeneral bool
}

func (e *InsufficientStockError) Error() string {
	if e.Department == "" {
		return "insufficient stock in General (no department) stock"
	}
	if e.WithGeneral {
		return fmt.Sprintf("insufficient stock for department %q (its own stock plus General)", e.Department)
	}
	return fmt.Sprintf("insufficient stock in department %q", e.Department)
}

func (e *InsufficientStockError) Is(target error) bool { return target == ErrInsufficientStock }

func insufficientIn(dept string, withGeneral bool) error {
	return &InsufficientStockError{Department: dept, WithGeneral: withGeneral && dept != ""}
}

// poolState is one department's balance row at a position, as locked.
type poolState struct {
	Department string
	Exists     bool
	Status     string
	Qty        float64
	Reserved   float64
}

// poolDraw is how much to take from one department's row.
type poolDraw struct {
	Department string
	Qty        float64
}

func (p poolState) free() float64 {
	if !p.Exists || p.Status != models.StatusAvailable {
		return 0
	}
	if f := p.Qty - p.Reserved; f > 0 {
		return f
	}
	return 0
}

// planDepartmentDraw decides which department rows cover qty of free stock.
//
// The line's own department goes first. With fallback and a named department,
// General stock covers what is left; General is never drawn when the own
// department covers the whole quantity, and another named department is never
// drawn at all. Without fallback only the own department counts.
//
// When nothing is free because every row that exists is on hold or damaged,
// the error is ErrStockNotAvailable, as it was for a single row; otherwise a
// shortfall is an InsufficientStockError naming the department.
func planDepartmentDraw(dept string, own, general poolState, qty float64, fallback bool) ([]poolDraw, error) {
	if qty <= 0 {
		return nil, nil
	}
	pools := []poolState{own}
	useGeneral := fallback && dept != ""
	if useGeneral {
		pools = append(pools, general)
	}
	var total float64
	existing, blocked := 0, 0
	for _, p := range pools {
		total += p.free()
		if p.Exists {
			existing++
			if p.Status != models.StatusAvailable {
				blocked++
			}
		}
	}
	if total < qty {
		if existing > 0 && blocked == existing {
			return nil, ErrStockNotAvailable
		}
		return nil, insufficientIn(dept, useGeneral)
	}
	var out []poolDraw
	remaining := qty
	for _, p := range pools {
		if remaining <= 0 {
			break
		}
		take := p.free()
		if take > remaining {
			take = remaining
		}
		if take <= 0 {
			continue
		}
		out = append(out, poolDraw{Department: p.Department, Qty: take})
		remaining -= take
	}
	return out, nil
}

// lockPoolsTx locks the rows of the named departments at one (item, bin, lot,
// serial) position, in department order so two transactions locking the same
// pair cannot deadlock. A department with no row comes back with Exists false.
func (s *Store) lockPoolsTx(ctx context.Context, tx pgx.Tx, key balanceKey, depts []string) (map[string]poolState, error) {
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	rows, err := tx.Query(ctx, `
		SELECT department, qty, reserved, status FROM wh_stock_balances
		WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4
		  AND department = ANY($5::text[])
		ORDER BY department
		FOR UPDATE`,
		key.ItemID, key.BinID, lotKey, serialKey, depts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]poolState, len(depts))
	for _, d := range depts {
		out[d] = poolState{Department: d}
	}
	for rows.Next() {
		var p poolState
		if err := rows.Scan(&p.Department, &p.Qty, &p.Reserved, &p.Status); err != nil {
			return nil, err
		}
		p.Exists = true
		out[p.Department] = p
	}
	return out, rows.Err()
}

// planPoolsTx locks the line's department (and General, with fallback) and
// plans the draw.
func (s *Store) planPoolsTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64, fallback bool) ([]poolDraw, error) {
	depts := []string{key.Department}
	if fallback && key.Department != "" {
		depts = append(depts, "")
	}
	pools, err := s.lockPoolsTx(ctx, tx, key, depts)
	if err != nil {
		return nil, err
	}
	return planDepartmentDraw(key.Department, pools[key.Department], pools[""], qty, fallback)
}

// drawDepartmentStockTx takes qty of free stock for key.Department: its own
// stock first, then General. It returns what came from which department so the
// caller can write one movement per department actually drawn.
func (s *Store) drawDepartmentStockTx(ctx context.Context, tx pgx.Tx, key balanceKey, qty float64) ([]poolDraw, error) {
	draws, err := s.planPoolsTx(ctx, tx, key, qty, true)
	if err != nil {
		return nil, err
	}
	lotKey, serialKey := normalizeKeys(key.LotKey, key.SerialKey)
	for _, d := range draws {
		if _, err := tx.Exec(ctx, `
			UPDATE wh_stock_balances SET qty = qty - $6, updated_at = NOW()
			WHERE item_id = $1 AND bin_id = $2 AND lot_key = $3 AND serial_key = $4 AND department = $5`,
			key.ItemID, key.BinID, lotKey, serialKey, d.Department, d.Qty); err != nil {
			return nil, err
		}
	}
	return draws, nil
}

// itemDepartment is the item's own department, trimmed, as stored.
func itemDepartment(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, itemID uuid.UUID) (string, error) {
	var dept string
	err := q.QueryRow(ctx, `SELECT TRIM(department) FROM wh_items WHERE id = $1`, itemID).Scan(&dept)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return dept, err
}

// lineDepartment is the department a line TAKES stock from: the one the
// caller named (resolveSourceDepartment: before the switch as typed; after it
// any HR department, active or not, or a value this item still has stock
// under), else the item's own (itemDefaultDepartment, never refused). See
// hr_departments.go.
func lineDepartment(ctx context.Context, q deptQuerier, itemID uuid.UUID, requested *string) (string, error) {
	if requested != nil {
		return resolveSourceDepartment(ctx, q, itemID, *requested)
	}
	return itemDefaultDepartment(ctx, q, itemID)
}

// lineTargetDepartment is the department a line ADDS stock to: the one the
// caller named (resolveDepartment: after the switch, an active HR department
// only), else the item's own (itemDefaultDepartment, never refused, so goods
// for an item whose department HR has closed are still received).
func lineTargetDepartment(ctx context.Context, q deptQuerier, itemID uuid.UUID, requested *string) (string, error) {
	if requested != nil {
		return resolveDepartment(ctx, q, *requested)
	}
	return itemDefaultDepartment(ctx, q, itemID)
}

// headerDepartment is the department an issue's lines draw from when they
// name none: the issue's own department, when it names a stock pool — after
// the switch, an HR department (active or not); before it, a value some stock
// or item is already kept under. Otherwise nil, and each line takes its
// item's department as before. An issue's department is free text saying who
// took the goods, so a value that names no pool (a person, a crew) must not
// turn the line into a draw on General stock alone.
func headerDepartment(ctx context.Context, q deptQuerier, header *string) (*string, error) {
	if header == nil || strings.TrimSpace(*header) == "" {
		return nil, nil
	}
	key, known, enforced, err := departmentKey(ctx, q, *header)
	if err != nil {
		return nil, err
	}
	if key == "" {
		// "General" as the issue's department: draw General.
		return &key, nil
	}
	if enforced {
		if !known {
			return nil, nil
		}
		return &key, nil
	}
	var inUse bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM wh_stock_balances WHERE department = $1)
		    OR EXISTS (SELECT 1 FROM wh_items WHERE TRIM(department) = $1)`, key).Scan(&inUse); err != nil {
		return nil, err
	}
	if !inUse {
		return nil, nil
	}
	return &key, nil
}
