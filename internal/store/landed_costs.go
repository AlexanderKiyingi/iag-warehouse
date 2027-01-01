package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
)

// Landed cost statuses (see migration 061).
const (
	LandedCostWaiting    = "waiting"
	LandedCostApplied    = "applied"
	LandedCostNotApplied = "not_applied"
	LandedCostCancelled  = "cancelled"
	LandedCostReversed   = "reversed"
)

// LandedCostLine is one item's share of the cost, in the base currency.
type LandedCostLine struct {
	SKU    string
	ItemID *uuid.UUID
	Amount float64
}

// LandedCostInput is the share of a landed cost that falls on one goods receipt.
type LandedCostInput struct {
	Ref, No, GRNID, Currency string
	Lines                    []LandedCostLine
}

// landedShare splits an amount spread over `received` units between the units
// still here and those already used. An item holds one average, so the units on
// hand are taken to be the received ones as far as they go.
func landedShare(amount, received, onHand float64) (stock, used, covered float64) {
	covered = math.Min(math.Max(onHand, 0), received)
	if received <= 0 || covered <= 0 {
		return 0, amount, 0
	}
	stock = round2(amount * covered / received)
	return stock, round2(amount - stock), covered
}

// landedReversal is what a reversal takes out of stock value: the share of the
// units still here, never more than the stock is worth.
func landedReversal(stock, covered, onHand, avg float64) float64 {
	if covered <= 0 || onHand <= 0 {
		return 0
	}
	return math.Min(round2(stock*math.Min(onHand, covered)/covered), math.Floor(onHand*avg*100)/100)
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// RecordLandedCost stores a landed cost's share for one goods receipt once, and
// applies it if that receipt is already posted. Otherwise it waits, and posting
// the receipt applies it. A redelivery changes nothing.
func (s *Store) RecordLandedCost(ctx context.Context, in LandedCostInput) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	var id uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_landed_costs (landed_cost_ref, landed_cost_no, grn_id, currency)
		VALUES ($1, $2, $3, $4) ON CONFLICT (landed_cost_ref, grn_id) DO NOTHING RETURNING id`,
		in.Ref, in.No, in.GRNID, strings.ToUpper(strings.TrimSpace(in.Currency))).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) { // seen before
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM wh_landed_costs WHERE landed_cost_ref = $1 AND grn_id = $2`, in.Ref, in.GRNID).Scan(&status)
		return status, err
	}
	if err != nil {
		return "", err
	}
	for _, l := range in.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO wh_landed_cost_lines (landed_cost_id, sku, item_id, amount) VALUES ($1, $2, $3, $4)`,
			id, l.SKU, l.ItemID, round2(l.Amount)); err != nil {
			return "", err
		}
	}
	// Locking the receipt settles the race with someone posting it right now:
	// either they see this row, or we see the receipt posted.
	var receiptStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM wh_receipts WHERE grn_id = $1 ORDER BY created_at LIMIT 1 FOR UPDATE`, in.GRNID).Scan(&receiptStatus)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	status := LandedCostWaiting
	if receiptStatus == models.ReceiptPosted {
		if status, err = s.applyLandedCostTx(ctx, tx, id); err != nil {
			return "", err
		}
	}
	return status, tx.Commit(ctx)
}

// applyWaitingLandedCostsTx applies what was waiting for this receipt. Called
// by PostReceipt once the goods are in stock, in the same transaction.
func (s *Store) applyWaitingLandedCostsTx(ctx context.Context, tx pgx.Tx, grnID string) error {
	rows, err := tx.Query(ctx, `
		SELECT id FROM wh_landed_costs WHERE grn_id = $1 AND status = 'waiting' ORDER BY created_at, id FOR UPDATE`, grnID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.applyLandedCostTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

type landedLine struct {
	id            uuid.UUID
	sku           string
	itemID        *uuid.UUID
	amount, stock float64
	used, covered float64
	note          string
}

// landedCostTx reads a landed cost with its lines, in item order so two of them
// lock their items the same way round.
func landedCostTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) (in LandedCostInput, lines []landedLine, err error) {
	if err = tx.QueryRow(ctx, `SELECT landed_cost_ref, landed_cost_no, grn_id, currency FROM wh_landed_costs WHERE id = $1`, id).
		Scan(&in.Ref, &in.No, &in.GRNID, &in.Currency); err != nil {
		return in, nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, sku, item_id, amount::float8, stock_amount::float8, used_amount::float8, covered_qty::float8, note
		FROM wh_landed_cost_lines WHERE landed_cost_id = $1 ORDER BY item_id, id`, id)
	if err != nil {
		return in, nil, err
	}
	lines, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (landedLine, error) {
		var l landedLine
		err := r.Scan(&l.id, &l.sku, &l.itemID, &l.amount, &l.stock, &l.used, &l.covered, &l.note)
		return l, err
	})
	return in, lines, err
}

// itemValueTx locks an item and returns its average cost and quantity on hand.
func itemValueTx(ctx context.Context, tx pgx.Tx, itemID uuid.UUID) (avg, onHand float64, err error) {
	if err = tx.QueryRow(ctx, `SELECT avg_cost::float8 FROM wh_items WHERE id = $1 FOR UPDATE`, itemID).Scan(&avg); err != nil {
		return 0, 0, err
	}
	err = tx.QueryRow(ctx, `SELECT COALESCE(SUM(qty), 0)::float8 FROM wh_stock_balances WHERE item_id = $1`, itemID).Scan(&onHand)
	return avg, onHand, err
}

func (s *Store) addItemValueTx(ctx context.Context, tx pgx.Tx, itemID uuid.UUID, value, onHand float64) error {
	if value == 0 || onHand <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE wh_items SET avg_cost = GREATEST(avg_cost + ($2::float8 / $3::float8)::numeric, 0), updated_at = NOW() WHERE id = $1`, itemID, value, onHand)
	return err
}

// applyLandedCostTx adds a landed cost to the value of the goods it was for.
func (s *Store) applyLandedCostTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, error) {
	in, lines, err := landedCostTx(ctx, tx, id)
	if err != nil {
		return "", err
	}
	status := LandedCostNotApplied
	for i := range lines {
		l := &lines[i]
		switch {
		case !s.costingEnabled:
			l.note = "stock values are switched off in the warehouse"
		case in.Currency != "" && s.baseCurrency != "" && !strings.EqualFold(in.Currency, s.baseCurrency):
			l.note = fmt.Sprintf("the amount is in %s, stock is valued in %s", in.Currency, s.baseCurrency)
		case l.itemID == nil:
			l.note = "no item has this code"
		}
		if l.note != "" {
			continue
		}
		// Units that became tagged assets are not stock: Finance holds their cost.
		var received, asAssets float64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(rl.qty) FILTER (WHERE NOT a.is_asset), 0)::float8, COALESCE(SUM(rl.qty) FILTER (WHERE a.is_asset), 0)::float8
			FROM wh_receipt_lines rl
			JOIN wh_receipts r ON r.id = rl.receipt_id
			CROSS JOIN LATERAL (SELECT EXISTS (SELECT 1 FROM wh_assets WHERE receipt_line_id = rl.id) AS is_asset) a
			WHERE r.grn_id = $1 AND r.status = 'posted' AND rl.item_id = $2`, in.GRNID, l.itemID).Scan(&received, &asAssets); err != nil {
			return "", err
		}
		// Nor are units since sent back to the supplier.
		var sentBack float64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(m.qty), 0)::float8 FROM wh_movements m
			JOIN wh_supplier_returns r ON r.id = m.ref_id
			WHERE r.grn_id = $1 AND m.item_id = $2 AND m.movement_type = 'issue'`, in.GRNID, l.itemID).Scan(&sentBack); err != nil {
			return "", err
		}
		received -= sentBack
		if received <= 0 {
			if l.note = "the item is not on the posted receipt"; asAssets > 0 {
				l.note = "received as fixed assets, which Finance values"
			}
			continue
		}
		_, onHand, err := itemValueTx(ctx, tx, *l.itemID)
		if err != nil {
			return "", err
		}
		l.stock, l.used, l.covered = landedShare(l.amount, received, onHand)
		if err := s.addItemValueTx(ctx, tx, *l.itemID, l.stock, onHand); err != nil {
			return "", err
		}
		status = LandedCostApplied
	}
	for _, l := range lines {
		if _, err := tx.Exec(ctx, `
			UPDATE wh_landed_cost_lines SET stock_amount = $2, used_amount = $3, covered_qty = $4, note = $5 WHERE id = $1`,
			l.id, l.stock, l.used, l.covered, l.note); err != nil {
			return "", err
		}
	}
	return status, s.closeLandedCostTx(ctx, tx, id, in, lines, status)
}

// CancelLandedCost takes a cancelled landed cost back out. One still waiting is
// dropped; one applied is reversed for the units still here, and the rest comes
// off the expense. A redelivery changes nothing.
func (s *Store) CancelLandedCost(ctx context.Context, ref string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id, status FROM wh_landed_costs WHERE landed_cost_ref = $1 ORDER BY id FOR UPDATE`, ref)
	if err != nil {
		return err
	}
	type found struct {
		ID     uuid.UUID
		Status string
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[found])
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return ErrNotFound
	}
	for _, f := range all {
		in, lines, err := landedCostTx(ctx, tx, f.ID)
		if err != nil {
			return err
		}
		switch f.Status {
		case LandedCostWaiting, LandedCostNotApplied:
			for i := range lines {
				lines[i].amount = 0
			}
			if err := s.closeLandedCostTx(ctx, tx, f.ID, in, lines, LandedCostCancelled); err != nil {
				return err
			}
		case LandedCostApplied:
			for i := range lines {
				l := &lines[i]
				booked := l.stock + l.used
				l.amount = -booked
				if l.itemID == nil || booked == 0 {
					l.stock, l.used = 0, -booked
					continue
				}
				avg, onHand, err := itemValueTx(ctx, tx, *l.itemID)
				if err != nil {
					return err
				}
				back := landedReversal(l.stock, l.covered, onHand, avg)
				if err := s.addItemValueTx(ctx, tx, *l.itemID, -back, onHand); err != nil {
					return err
				}
				l.stock, l.used = -back, round2(back-booked)
			}
			if err := s.closeLandedCostTx(ctx, tx, f.ID, in, lines, LandedCostReversed); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// closeLandedCostTx records the outcome and tells Finance, which books these
// figures, and Procurement, which shows them.
func (s *Store) closeLandedCostTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, in LandedCostInput, lines []landedLine, status string) error {
	if _, err := tx.Exec(ctx, `UPDATE wh_landed_costs SET status = $2, updated_at = NOW() WHERE id = $1`, id, status); err != nil {
		return err
	}
	if s.bus == nil || !s.bus.Enabled() {
		return nil
	}
	var total, stock, used float64
	var notes []string
	for _, l := range lines {
		total, stock, used = total+l.amount, stock+l.stock, used+l.used
		if note := l.sku + ": " + l.note; l.note != "" && !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	money := func(v float64) string { return fmt.Sprintf("%.2f", round2(v)+0) }
	return s.bus.PublishTx(ctx, tx, events.TypeLandedCostApplied, map[string]any{
		"landed_cost_id": in.Ref, "landed_cost_no": in.No, "grn_id": in.GRNID, "currency": s.baseCurrency, "outcome": status,
		"stock_amount": money(stock), "used_amount": money(used), "unapplied_amount": money(total - stock - used),
		"note": strings.Join(notes, "; "),
	}, in.Ref)
}
