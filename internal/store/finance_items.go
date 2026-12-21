package store

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/finitems"
	"iag-warehouse/backend/internal/models"
)

// Outcomes of ApplyFinanceItem, for logs and tests.
const (
	FinanceItemCreated   = "created"   // a new warehouse item for a finance item
	FinanceItemUpdated   = "updated"   // an existing warehouse item now matches finance
	FinanceItemUnchanged = "unchanged" // already matched; nothing written
	FinanceItemSkipped   = "skipped"   // nothing to do yet (see the log line)
)

// ApplyFinanceItem makes wh_items follow one finance stock item.
//
// The warehouse row is found by finance's id, else by SKU (exact, then
// ignoring case when exactly one row matches), and the link is stored. Found:
// name, unit, class and category follow finance (a blank unit or class, or a
// category warehouse does not have, leaves warehouse's value), and the status
// follows finance.StatusFor, which keeps warehouse's handling holds. Not
// found: an active or draft item is created, its tracking and department
// taken from its category; a retired one, or one finance has not classified
// yet and whose category gives no class, is skipped until a later event.
//
// Tracking, min/max, department, attrs and stock are never touched.
func (s *Store) ApplyFinanceItem(ctx context.Context, fi finitems.Item) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	var cat *models.StockCategory
	if fi.Category != "" {
		var c models.StockCategory
		err := tx.QueryRow(ctx, `SELECT `+stockCategoryColumns+` FROM wh_stock_categories WHERE code = $1`, fi.Category).
			Scan(stockCategoryDest(&c)...)
		switch {
		case err == nil:
			cat = &c
		case errors.Is(err, pgx.ErrNoRows):
			log.Printf("finance item %s: category %s is not a warehouse category; warehouse's is kept", fi.Code, fi.Category)
		default:
			return "", err
		}
	}

	cur, found, err := findFinanceItemRow(ctx, tx, fi)
	if errors.Is(err, errLinkedElsewhere) {
		return FinanceItemSkipped, nil
	}
	if err != nil {
		return "", err
	}
	var outcome string
	if found {
		outcome, err = updateFromFinance(ctx, tx, cur, fi, cat)
	} else {
		outcome, err = createFromFinance(ctx, tx, fi, cat)
	}
	if err != nil {
		return "", err
	}
	if fi.Units != nil && outcome != FinanceItemSkipped {
		changed, err := replaceFinanceUnits(ctx, tx, fi)
		if err != nil {
			return "", err
		}
		if changed && outcome == FinanceItemUnchanged {
			outcome = FinanceItemUpdated
		}
	}
	return outcome, tx.Commit(ctx)
}

type financeRow struct {
	ID       string
	SKU      string
	Name     string
	UOM      string
	Class    string
	Category string
	Status   string
	LinkedTo *string
}

func findFinanceItemRow(ctx context.Context, tx pgx.Tx, fi finitems.Item) (financeRow, bool, error) {
	const cols = `SELECT id::text, sku, name, uom, material_class, COALESCE(category_code, ''), status, finance_item_id FROM wh_items `
	scan := func(row pgx.Row) (financeRow, error) {
		var r financeRow
		err := row.Scan(&r.ID, &r.SKU, &r.Name, &r.UOM, &r.Class, &r.Category, &r.Status, &r.LinkedTo)
		return r, err
	}
	r, err := scan(tx.QueryRow(ctx, cols+`WHERE finance_item_id = $1 FOR UPDATE`, fi.ID))
	if err == nil {
		return r, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return r, false, err
	}
	r, err = scan(tx.QueryRow(ctx, cols+`WHERE sku = $1 FOR UPDATE`, fi.Code))
	if errors.Is(err, pgx.ErrNoRows) {
		// Finance codes are unique regardless of case; warehouse SKUs are not.
		// Take a case-only match when it is the only one.
		rows, qerr := tx.Query(ctx, cols+`WHERE lower(sku) = lower($1) FOR UPDATE`, fi.Code)
		if qerr != nil {
			return r, false, qerr
		}
		var matches []financeRow
		for rows.Next() {
			m, serr := scan(rows)
			if serr != nil {
				rows.Close()
				return r, false, serr
			}
			matches = append(matches, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return r, false, err
		}
		if len(matches) != 1 {
			if len(matches) > 1 {
				log.Printf("finance item %s: %d warehouse items share this code in different cases; none linked", fi.Code, len(matches))
			}
			return r, false, nil
		}
		r, err = matches[0], nil
	}
	if err != nil {
		return r, false, err
	}
	if r.LinkedTo != nil && *r.LinkedTo != fi.ID {
		// The SKU is linked to another finance item. Finance codes do not
		// move between items, so this needs a person, not a guess.
		log.Printf("finance item %s: warehouse item with this SKU is linked to another finance item; left alone", fi.Code)
		return r, false, errLinkedElsewhere
	}
	return r, true, nil
}

var errLinkedElsewhere = errors.New("linked to another finance item")

func updateFromFinance(ctx context.Context, tx pgx.Tx, cur financeRow, fi finitems.Item, cat *models.StockCategory) (string, error) {
	next := cur
	next.Name = fi.Name
	if fi.UOM != "" {
		if cur.UOM != "" && !strings.EqualFold(cur.UOM, fi.UOM) {
			// Finance locks plain unit changes; a different unit here means a
			// base_unit_changed event was missed. Relabelling would leave the
			// balances in the old unit's numbers, so the stored unit stays.
			log.Printf("WARNING finance item %s: base unit is %q in finance but %q here; kept — a base_unit_changed event was missed", fi.Code, fi.UOM, cur.UOM)
		} else {
			next.UOM = fi.UOM
		}
	}
	if fi.Class != "" {
		next.Class = fi.Class
	}
	if cat != nil {
		next.Category = cat.Code
	}
	next.Status = finitems.StatusFor(fi.Status, cur.Status)
	linked := cur.LinkedTo != nil && *cur.LinkedTo == fi.ID
	if linked && next.Name == cur.Name && next.UOM == cur.UOM && next.Class == cur.Class &&
		next.Category == cur.Category && next.Status == cur.Status {
		return FinanceItemUnchanged, nil
	}
	_, err := tx.Exec(ctx, `
		UPDATE wh_items SET name = $2, uom = $3, material_class = $4, category_code = NULLIF($5, ''),
			status = $6, finance_item_id = $7, updated_at = NOW()
		WHERE id = $1::uuid`,
		cur.ID, next.Name, next.UOM, next.Class, next.Category, next.Status, fi.ID)
	if err != nil {
		return "", err
	}
	return FinanceItemUpdated, nil
}

func createFromFinance(ctx context.Context, tx pgx.Tx, fi finitems.Item, cat *models.StockCategory) (string, error) {
	if fi.Status == finitems.StatusRetired {
		return FinanceItemSkipped, nil
	}
	class, tracking, department := fi.Class, "", ""
	if cat != nil {
		models.ApplyCategoryDefaults(&class, &tracking, &department, *cat)
	}
	if class == "" {
		log.Printf("finance item %s: no class yet and no category to take one from; created when finance classifies it", fi.Code)
		return FinanceItemSkipped, nil
	}
	if tracking == "" {
		tracking = finitems.DefaultTracking(class)
	}
	uom := fi.UOM
	if uom == "" {
		uom = "ea"
	}
	// A category's department may predate HR's codes; an unknown one is
	// left blank (General) rather than failing the event.
	dept, err := resolveDepartment(ctx, tx, department)
	var unknown *UnknownDepartmentError
	if err != nil && !errors.As(err, &unknown) {
		return "", err
	}
	if err != nil {
		log.Printf("finance item %s: category department %q is not an HR department; left blank", fi.Code, department)
		dept = ""
	}
	var catCode string
	if cat != nil {
		catCode = cat.Code
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO wh_items (sku, name, material_class, tracking_mode, uom, department, category_code, status, finance_item_id)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9)`,
		fi.Code, fi.Name, class, tracking, uom, strings.TrimSpace(dept), catCode, finitems.StatusFor(fi.Status, ""), fi.ID)
	if err != nil {
		return "", err
	}
	return FinanceItemCreated, nil
}
