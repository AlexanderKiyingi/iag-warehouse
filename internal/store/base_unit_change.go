package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/finitems"
)

// Outcomes of ApplyBaseUnitChange.
const (
	BaseUnitApplied   = "applied"       // the item was rescaled
	BaseUnitReplayed  = "replayed"      // this change_id was applied before; nothing written
	BaseUnitIgnored   = "ignored"       // no warehouse item for it
	BaseUnitNoRescale = "unit_mismatch" // item not in the old unit: recorded, nothing rescaled
)

// ApplyBaseUnitChange follows finance's "change base unit" for one item, in
// one transaction (units of measure plan §5).
//
// Rescaled, with qty_factor = 1/old_per_new:
//   - quantities in the base unit × qty_factor: stock balances (qty, reserved),
//     handling-unit contents, min/max on the item and replenishment levels, and
//     the open documents that have not posted: replenishment tasks, draft
//     transfers/issues/receipts, open pick lists, counts in progress, open
//     slips and open supplier returns;
//   - costs per base unit × old_per_new: wh_items.avg_cost and the unit cost of
//     draft receipt lines; weight_kg (kg per one base unit) the same way;
//   - the stores-domain records that name the item by TEXT rather than id:
//     wh_stock_thresholds (current, minimum and reorder quantity) and
//     wh_returns (qty), see rescaleByName (by item code; by unique name only for rows with no code);
//   - alternate units: finance's list replaces wh_item_uoms; with no list in the
//     event the local factors are divided by old_per_new.
//
// Left alone: movements, adjustments, posted receipts/issues/transfers, closed
// counts and returned slips. A draft line keeps the quantity and unit as typed
// (entered_*); its uom_factor becomes old factor × qty_factor so entered ×
// factor is still the base quantity.
//
// Storage is NUMERIC(18,3) for quantities and (18,4) for costs, so results
// round there: shrinking a unit by a large factor can round a tiny balance to
// zero (0.4 g → 0.0004 kg → 0.000).
//
// An item not found is ignored. A change already applied (same change_id) is a
// no-op. An item whose stored unit is not old_uom (it was created after the
// change, or already follows the new unit) is recorded but not rescaled.
func (s *Store) ApplyBaseUnitChange(ctx context.Context, ch finitems.BaseUnitChange) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	cur, found, err := findFinanceItemRow(ctx, tx, ch.Item)
	if errors.Is(err, errLinkedElsewhere) {
		return BaseUnitIgnored, nil
	}
	if err != nil {
		return "", err
	}
	if !found {
		log.Printf("base unit change %s: no warehouse item for finance item %s; ignored", ch.ChangeID, ch.Item.Code)
		return BaseUnitIgnored, nil
	}

	outcome := BaseUnitApplied
	rescale := strings.EqualFold(cur.UOM, ch.OldUOM)
	if !rescale {
		outcome = BaseUnitNoRescale
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO wh_base_unit_changes (change_id, item_id, old_uom, new_uom, old_per_new, qty_factor,
			outcome, reason, changed_by, changed_at)
		VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, '')::timestamptz)
		ON CONFLICT (change_id) DO NOTHING`,
		ch.ChangeID, cur.ID, ch.OldUOM, ch.NewUOM, ch.OldPerNew, ch.QtyFactor, outcome, ch.Reason, ch.ChangedBy, ch.ChangedAt)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return BaseUnitReplayed, nil
	}
	if !rescale {
		log.Printf("WARNING base unit change %s: item %s is in %q here, not %q; nothing rescaled", ch.ChangeID, ch.Item.Code, cur.UOM, ch.OldUOM)
	}

	qf, pn := ch.QtyFactor, ch.OldPerNew
	exec := func(sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}
	if rescale {
		steps := []struct {
			sql  string
			args []any
		}{
			{`UPDATE wh_stock_balances SET qty = qty * $2::numeric, reserved = reserved * $2::numeric, updated_at = NOW() WHERE item_id = $1::uuid`, []any{cur.ID, qf}},
			{`UPDATE wh_hu_contents SET qty = qty * $2::numeric, updated_at = NOW() WHERE item_id = $1::uuid`, []any{cur.ID, qf}},
			{`UPDATE wh_replen_levels SET min_qty = min_qty * $2::numeric, max_qty = max_qty * $2::numeric, updated_at = NOW() WHERE item_id = $1::uuid`, []any{cur.ID, qf}},
			{`UPDATE wh_replen_tasks SET qty = qty * $2::numeric, moved_qty = moved_qty * $2::numeric WHERE item_id = $1::uuid AND status = 'open'`, []any{cur.ID, qf}},
			{`UPDATE wh_transfer_lines SET qty = qty * $2::numeric, uom = $3, uom_factor = uom_factor * $2::numeric WHERE item_id = $1::uuid
				AND transfer_id IN (SELECT id FROM wh_transfers WHERE status = 'draft')`, []any{cur.ID, qf, ch.NewUOM}},
			{`UPDATE wh_issue_lines SET qty = qty * $2::numeric, uom = $3, uom_factor = uom_factor * $2::numeric WHERE item_id = $1::uuid
				AND issue_id IN (SELECT id FROM wh_issues WHERE status = 'draft')`, []any{cur.ID, qf, ch.NewUOM}},
			{`UPDATE wh_receipt_lines SET qty = qty * $2::numeric, unit_cost = unit_cost * $4::numeric, uom = $3,
				uom_factor = uom_factor * $2::numeric WHERE item_id = $1::uuid
				AND receipt_id IN (SELECT id FROM wh_receipts WHERE status = 'draft')`, []any{cur.ID, qf, ch.NewUOM, pn}},
			{`UPDATE wh_pick_lines SET qty = qty * $2::numeric, picked_qty = picked_qty * $2::numeric WHERE item_id = $1::uuid
				AND pick_list_id IN (SELECT id FROM wh_pick_lists WHERE status = 'open')`, []any{cur.ID, qf}},
			{`UPDATE wh_count_lines SET system_qty = system_qty * $2::numeric, counted_qty = counted_qty * $2::numeric,
				variance_qty = variance_qty * $2::numeric WHERE item_id = $1::uuid
				AND count_task_id IN (SELECT id FROM wh_count_tasks WHERE status IN ('counting', 'review'))`, []any{cur.ID, qf}},
			{`UPDATE wh_slip_lines SET qty = qty * $2::numeric, returned_qty = returned_qty * $2::numeric,
				uom = CASE WHEN lower(uom) = lower($3) THEN $4 ELSE uom END WHERE item_id = $1::uuid
				AND slip_id IN (SELECT id FROM wh_slips WHERE status IN ('draft', 'issued', 'released'))`, []any{cur.ID, qf, ch.OldUOM, ch.NewUOM}},
			{`UPDATE wh_supplier_return_lines SET qty_requested = qty_requested * $2::numeric, qty_removed = qty_removed * $2::numeric,
				qty_short = qty_short * $2::numeric, uom = CASE WHEN lower(uom) = lower($3) THEN $4 ELSE uom END WHERE item_id = $1::uuid
				AND return_id IN (SELECT id FROM wh_supplier_returns WHERE status IN ('short', 'waiting'))`, []any{cur.ID, qf, ch.OldUOM, ch.NewUOM}},
			{`UPDATE wh_items SET uom = $2, min_qty = min_qty * $3::numeric, max_qty = max_qty * $3::numeric,
				avg_cost = avg_cost * $4::numeric, weight_kg = weight_kg * $4::numeric, finance_item_id = $5, updated_at = NOW()
				WHERE id = $1::uuid`, []any{cur.ID, ch.NewUOM, qf, pn, ch.Item.ID}},
		}
		for _, st := range steps {
			if err := exec(st.sql, st.args...); err != nil {
				return "", fmt.Errorf("base unit change: %w", err)
			}
		}
		if err := rescaleByName(ctx, tx, ch, cur.ID, cur.SKU, qf); err != nil {
			return "", fmt.Errorf("base unit change: %w", err)
		}
		if ch.Item.Units == nil {
			// No list from finance: local alternates keep their meaning, so
			// their size in the new base unit shrinks by old_per_new.
			if err := exec(`DELETE FROM wh_item_uoms WHERE item_id = $1::uuid AND lower(uom) = lower($2)`, cur.ID, ch.NewUOM); err != nil {
				return "", err
			}
			if err := exec(`UPDATE wh_item_uoms SET factor = factor / $2::numeric, updated_at = NOW() WHERE item_id = $1::uuid`, cur.ID, pn); err != nil {
				return "", err
			}
		}
	}
	if ch.Item.Units != nil {
		if err := exec(`UPDATE wh_items SET finance_item_id = $2 WHERE id = $1::uuid AND finance_item_id IS NULL`, cur.ID, ch.Item.ID); err != nil {
			return "", err
		}
		if _, err := replaceFinanceUnits(ctx, tx, ch.Item); err != nil {
			return "", err
		}
	}

	attrs, _ := json.Marshal(map[string]any{
		"kind": "base_unit_change", "change_id": ch.ChangeID, "old_uom": ch.OldUOM, "new_uom": ch.NewUOM,
		"old_per_new": ch.OldPerNew, "qty_factor": ch.QtyFactor, "reason": ch.Reason, "changed_by": ch.ChangedBy,
		"outcome": outcome, "sku": cur.SKU,
	})
	if err := exec(`INSERT INTO wh_movements (movement_type, item_id, qty, ref_type, attrs, department)
		VALUES ('base_unit_change', $1::uuid, 0, 'base_unit_change', $2::jsonb, '')`, cur.ID, string(attrs)); err != nil {
		return "", err
	}
	return outcome, tx.Commit(ctx)
}

// rescaleByName rescales the two stores-domain tables, wh_stock_thresholds and
// wh_returns, which hold no item id and no unit (010_stores_domains.sql), so the
// generic id-keyed steps cannot reach them.
//
// Rows are matched by item CODE (item_code = the item's sku, migration 051),
// which is exact: a rename or a second item with the same name changes nothing.
// Only rows that still have no code fall back to the item's NAME, and then
// conservatively — a wrong guess rescales someone else's stock:
//   - the row's item text equals the item's current name, case-insensitively
//     and trimmed, exactly (no prefix or fuzzy match);
//   - if that name belongs to more than one wh_items row it is ambiguous:
//     those rows are untouched and it is logged;
//   - a returns row carrying a SKU that is not this item's SKU is skipped.
//
// The rows hold no unit, so there is nothing to relabel; the quantities are
// simply multiplied by qty_factor, inside the caller's transaction.
func rescaleByName(ctx context.Context, tx pgx.Tx, ch finitems.BaseUnitChange, itemID any, sku string, qf float64) error {
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM wh_items WHERE id = $1::uuid`, itemID).Scan(&name); err != nil {
		return err
	}
	var byCodeT, byCodeR int64
	if code := strings.ToLower(strings.TrimSpace(sku)); code != "" {
		tag, err := tx.Exec(ctx, `UPDATE wh_stock_thresholds SET current_qty = current_qty * $2::numeric,
			min_qty = min_qty * $2::numeric, reorder_qty = reorder_qty * $2::numeric, updated_at = NOW()
			WHERE item_code IS NOT NULL AND lower(btrim(item_code)) = $1`, code, qf)
		if err != nil {
			return err
		}
		rtag, err := tx.Exec(ctx, `UPDATE wh_returns SET qty = qty * $2::numeric, updated_at = NOW()
			WHERE item_code IS NOT NULL AND lower(btrim(item_code)) = $1`, code, qf)
		if err != nil {
			return err
		}
		byCodeT, byCodeR = tag.RowsAffected(), rtag.RowsAffected()
	}
	var n, m int64
	key := strings.ToLower(strings.TrimSpace(name))
	if key != "" {
		var same int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM wh_items WHERE lower(btrim(name)) = $1`, key).Scan(&same); err != nil {
			return err
		}
		if same > 1 {
			log.Printf("WARNING base unit change %s: %d warehouse items are named %q; stock thresholds and returns with no item code under that name were NOT rescaled", ch.ChangeID, same, name)
		} else {
			tag, err := tx.Exec(ctx, `UPDATE wh_stock_thresholds SET current_qty = current_qty * $2::numeric,
				min_qty = min_qty * $2::numeric, reorder_qty = reorder_qty * $2::numeric, updated_at = NOW()
				WHERE item_code IS NULL AND lower(btrim(item)) = $1`, key, qf)
			if err != nil {
				return err
			}
			rtag, err := tx.Exec(ctx, `UPDATE wh_returns SET qty = qty * $2::numeric, updated_at = NOW()
				WHERE item_code IS NULL AND lower(btrim(item)) = $1 AND (btrim(sku) = '' OR lower(btrim(sku)) = lower(btrim($3)))`, key, qf, sku)
			if err != nil {
				return err
			}
			n, m = tag.RowsAffected(), rtag.RowsAffected()
		}
	}
	if byCodeT+byCodeR+n+m > 0 {
		log.Printf("base unit change %s: rescaled %d+%d stock threshold(s) and %d+%d return(s) for %q (by code + by name)", ch.ChangeID, byCodeT, n, byCodeR, m, name)
	}
	return nil
}
