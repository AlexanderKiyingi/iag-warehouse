package store

import (
	"context"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/finitems"
)

// replaceFinanceUnits makes the item's wh_item_uoms rows equal finance's list
// (the finance_item_id link is set by now). Units not in the list are removed,
// listed ones are inserted or updated, and a unit finance lists with no size
// (factor not above zero) or the item's own base unit is skipped, because the
// table holds neither. At most one unit per default purpose is kept (the
// first). Reports whether anything changed.
func replaceFinanceUnits(ctx context.Context, tx pgx.Tx, fi finitems.Item) (bool, error) {
	var itemID, base string
	if err := tx.QueryRow(ctx, `SELECT id::text, uom FROM wh_items WHERE finance_item_id = $1`, fi.ID).Scan(&itemID, &base); err != nil {
		return false, err
	}
	type row struct {
		factor   float64
		purposes []string
		defaults map[string]bool
	}
	want := map[string]*row{}
	var order []string
	taken := map[string]bool{}
	for _, u := range fi.Units {
		key := strings.ToLower(u.Code)
		if u.Factor <= 0 {
			slog.Warn("finance unit has no size for this item; not stored", "item", fi.Code, "unit", u.Code)
			continue
		}
		if strings.EqualFold(u.Code, base) {
			continue
		}
		if _, dup := want[key]; dup {
			continue
		}
		r := &row{factor: u.Factor, purposes: u.Purposes, defaults: map[string]bool{}}
		if r.purposes == nil {
			r.purposes = []string{}
		}
		for _, d := range u.Defaults {
			if !taken[d] {
				taken[d] = true
				r.defaults[d] = true
			}
		}
		want[key] = r
		order = append(order, u.Code)
	}

	type have struct {
		factor              float64
		purposes            []string
		pur, sal, iss, prod bool
	}
	cur := map[string]have{}
	rows, err := tx.Query(ctx, `SELECT lower(uom), factor, purposes, is_purchase_default, is_sales_default,
		is_issue_default, is_production_default FROM wh_item_uoms WHERE item_id = $1::uuid`, itemID)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var k string
		var h have
		if err := rows.Scan(&k, &h.factor, &h.purposes, &h.pur, &h.sal, &h.iss, &h.prod); err != nil {
			rows.Close()
			return false, err
		}
		cur[k] = h
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}

	same := func(k string, r *row) bool {
		h, ok := cur[k]
		if !ok || h.factor != r.factor || len(h.purposes) != len(r.purposes) {
			return false
		}
		for i := range h.purposes {
			if h.purposes[i] != r.purposes[i] {
				return false
			}
		}
		return h.pur == r.defaults["purchase"] && h.sal == r.defaults["sales"] &&
			h.iss == r.defaults["issue"] && h.prod == r.defaults["production"]
	}
	changed := len(cur) != len(want)
	for k, r := range want {
		if !same(k, r) {
			changed = true
		}
	}
	if !changed {
		return false, nil
	}

	// Clear first so the one-default-per-purpose indexes never trip mid-way.
	if _, err := tx.Exec(ctx, `DELETE FROM wh_item_uoms WHERE item_id = $1::uuid`, itemID); err != nil {
		return false, err
	}
	for _, code := range order {
		r := want[strings.ToLower(code)]
		if _, err := tx.Exec(ctx, `
			INSERT INTO wh_item_uoms (item_id, uom, factor, purposes,
				is_purchase_default, is_sales_default, is_issue_default, is_production_default)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8)`,
			itemID, code, r.factor, r.purposes,
			r.defaults["purchase"], r.defaults["sales"], r.defaults["issue"], r.defaults["production"]); err != nil {
			return false, err
		}
	}
	return true, nil
}
