package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ItemInUseError says what keeps an item from being deleted. It is a conflict
// (errors.Is(err, ErrConflict)), and its text is the whole sentence a client
// shows, without a "conflict" suffix.
type ItemInUseError struct{ msg string }

func (e *ItemInUseError) Error() string { return e.msg }
func (e *ItemInUseError) Unwrap() error { return ErrConflict }

// itemRef counts rows that hold an item. byText refs are matched with $1 =
// the SKU and $2 = the name; the rest with $1 = the item id.
type itemRef struct {
	table, where, label string
	byText              bool
}

// What records an item's stock or names it on a document. Any of these keeps
// the item: it is history, and the way out of circulation is the obsolete
// status, not deletion.
//
// The first group points at wh_items by foreign key; the last three name the
// item in free text (the SKU or the name, whichever was typed) and declare
// nothing, which is exactly why they are counted here. A false match only
// refuses the delete, which is the safe way round.
var itemHistory = []itemRef{
	{"wh_movements", "item_id = $1", "stock movements", false},
	{"wh_receipt_lines", "item_id = $1", "receipts", false},
	{"wh_issue_lines", "item_id = $1", "issues", false},
	{"wh_transfer_lines", "item_id = $1", "transfers", false},
	{"wh_adjustments", "item_id = $1", "adjustments", false},
	{"wh_pick_lines", "item_id = $1", "picks", false},
	{"wh_count_lines", "item_id = $1", "stock counts", false},
	{"wh_hu_contents", "item_id = $1", "handling units", false},
	{"wh_replen_tasks", "item_id = $1", "replenishment tasks", false},
	{"wh_slip_lines", "item_id = $1", "slips", false},
	{"wh_assets", "item_id = $1", "tracked assets", false},
	{"wh_stock_balances", "item_id = $1 AND qty <> 0", "stock on hand", false},
	{"wh_returns", "sku = $1 OR item IN ($1, $2)", "returns", true},
	{"wh_warranties", "item IN ($1, $2)", "warranties", true},
	{"wh_stock_thresholds", "item IN ($1, $2)", "stock thresholds", true},
}

// Configuration that exists only for the item and goes with it. Some of it
// cascades by foreign key already (unit conversions, putaway rules,
// replenishment levels); these do not, and are removed in the same
// transaction.
var itemConfig = []string{
	`DELETE FROM wh_spare_compat WHERE item_id = $1`,
	// A balance row at zero is a placeholder left by a bin assignment, not
	// stock. Any movement would have been counted above.
	`DELETE FROM wh_stock_balances WHERE item_id = $1 AND qty = 0`,
}

// DeleteItem removes an item created by mistake.
//
// An item that has ever held stock or appeared on a document is refused,
// naming what holds it; set it obsolete instead. An item that never did --
// a duplicate, a typo in the SKU -- is deleted with its own configuration
// (machine compatibility, unit conversions, putaway and replenishment rules).
func (s *Store) DeleteItem(ctx context.Context, id uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var sku, name string
	err = tx.QueryRow(ctx, `SELECT sku, name FROM wh_items WHERE id = $1 FOR UPDATE`, id).Scan(&sku, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	// Which of these tables this deployment has, asked once: a query against
	// a missing table aborts the transaction and every statement after it.
	names := make([]string, 0, len(itemHistory))
	for _, r := range itemHistory {
		names = append(names, r.table)
	}
	present := map[string]bool{}
	rows, err := tx.Query(ctx, `
		SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = ANY($1)`, names)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		present[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	var holding []string
	for _, r := range itemHistory {
		if !present[r.table] {
			continue
		}
		var n int
		// Table and condition come from the constant list above, never from input.
		args := []any{id}
		if r.byText {
			args = []any{sku, name}
		}
		if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM `+r.table+` WHERE `+r.where, args...).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			holding = append(holding, r.label)
		}
	}
	if len(holding) > 0 {
		return &ItemInUseError{msg: fmt.Sprintf(
			"%s has %s, so it is part of the stock record — set it obsolete instead of deleting it",
			sku, strings.Join(holding, ", "))}
	}

	for _, q := range itemConfig {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wh_items WHERE id = $1`, id); err != nil {
		// A table added after this list was written still stops the delete by
		// its foreign key; say so as a refusal, not a server error.
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23503" {
			return &ItemInUseError{msg: fmt.Sprintf(
				"%s is still used in %s — set it obsolete instead of deleting it", sku, pg.TableName)}
		}
		return err
	}
	return tx.Commit(ctx)
}
