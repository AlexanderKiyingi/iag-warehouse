package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-platform-go/uom"
	"iag-warehouse/backend/internal/models"
)

// Unit-of-measure conversion.
//
// Every quantity this service stores — balances, movements, costs — is in the
// item's base unit (wh_items.uom). Alternate units live in wh_item_uoms with a
// factor giving how many base units one alternate unit contains, and document
// lines are converted on entry rather than on read, so nothing downstream has to
// know that alternates exist.

// ItemUOMInput is the write shape for an alternate unit.
type ItemUOMInput struct {
	UOM               string
	Factor            float64
	IsPurchaseDefault bool
	IsSalesDefault    bool
}

func (s *Store) ListItemUOMs(ctx context.Context, itemID uuid.UUID) ([]models.ItemUOM, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, item_id, uom, factor, is_purchase_default, is_sales_default,
		       is_issue_default, is_production_default, purposes, created_at, updated_at
		FROM wh_item_uoms WHERE item_id = $1 ORDER BY factor`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ItemUOM{}
	for rows.Next() {
		var u models.ItemUOM
		if err := rows.Scan(&u.ID, &u.ItemID, &u.UOM, &u.Factor, &u.IsPurchaseDefault, &u.IsSalesDefault,
			&u.IsIssueDefault, &u.IsProductionDefault, &u.Purposes, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		if u.Purposes == nil {
			u.Purposes = []string{}
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpsertItemUOM defines (or redefines) an alternate unit. The base unit cannot
// be redefined here — it is always factor 1 by definition — and setting a
// purchase/sales default clears whichever row previously held it, since the
// partial unique indexes allow only one of each per item.
func (s *Store) UpsertItemUOM(ctx context.Context, itemID uuid.UUID, in ItemUOMInput) (models.ItemUOM, error) {
	uom := strings.TrimSpace(in.UOM)
	if uom == "" {
		return models.ItemUOM{}, fmt.Errorf("%w: uom is required", ErrInvalidArgument)
	}
	if in.Factor <= 0 {
		return models.ItemUOM{}, fmt.Errorf("%w: factor must be greater than zero", ErrInvalidArgument)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.ItemUOM{}, err
	}
	defer tx.Rollback(ctx)

	var baseUOM string
	err = tx.QueryRow(ctx, `SELECT uom FROM wh_items WHERE id = $1`, itemID).Scan(&baseUOM)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.ItemUOM{}, ErrNotFound
	}
	if err != nil {
		return models.ItemUOM{}, err
	}
	if strings.EqualFold(uom, baseUOM) {
		return models.ItemUOM{}, fmt.Errorf("%w: %q is the item's base unit and is always factor 1", ErrInvalidArgument, baseUOM)
	}

	if in.IsPurchaseDefault {
		if _, err := tx.Exec(ctx,
			`UPDATE wh_item_uoms SET is_purchase_default = FALSE, updated_at = NOW()
			 WHERE item_id = $1 AND is_purchase_default AND uom <> $2`, itemID, uom); err != nil {
			return models.ItemUOM{}, err
		}
	}
	if in.IsSalesDefault {
		if _, err := tx.Exec(ctx,
			`UPDATE wh_item_uoms SET is_sales_default = FALSE, updated_at = NOW()
			 WHERE item_id = $1 AND is_sales_default AND uom <> $2`, itemID, uom); err != nil {
			return models.ItemUOM{}, err
		}
	}

	var u models.ItemUOM
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_item_uoms (item_id, uom, factor, is_purchase_default, is_sales_default)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (item_id, uom) DO UPDATE SET
			factor = EXCLUDED.factor,
			is_purchase_default = EXCLUDED.is_purchase_default,
			is_sales_default = EXCLUDED.is_sales_default,
			updated_at = NOW()
		RETURNING id, item_id, uom, factor, is_purchase_default, is_sales_default,
		          is_issue_default, is_production_default, purposes, created_at, updated_at`,
		itemID, uom, in.Factor, in.IsPurchaseDefault, in.IsSalesDefault,
	).Scan(&u.ID, &u.ItemID, &u.UOM, &u.Factor, &u.IsPurchaseDefault, &u.IsSalesDefault,
		&u.IsIssueDefault, &u.IsProductionDefault, &u.Purposes, &u.CreatedAt, &u.UpdatedAt)
	if u.Purposes == nil {
		u.Purposes = []string{}
	}
	if err != nil {
		return u, err
	}
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) DeleteItemUOM(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM wh_item_uoms WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UOMConversion is the resolved result of interpreting a document line's unit.
type UOMConversion struct {
	EnteredQty float64
	EnteredUOM string
	Factor     float64
	BaseQty    float64
	BaseUOM    string
	// Defaulted is true when no unit was given and the base unit was assumed.
	Defaulted bool
}

// ConvertToBase interprets qty expressed in uom for an item and returns the
// equivalent in the item's base unit. purpose says what the quantity is for
// (receipt = uom.Purchase, issue/transfer/count = uom.Issue, production lines
// = uom.Production, sales = uom.Sales; uom.AnyPurpose when none applies), so a
// unit limited to other purposes is refused.
//
// The arithmetic is platform-go/uom's: no unit means the base unit; the base
// unit; a unit listed for the item; a catalogue unit of the base unit's family
// (g or t for a kg item); anything else is refused.
//
// One legacy rule stays while UOM_STRICT is off (the default): an item with NO
// listed units used to accept any label at factor 1, so existing callers and
// data keep working. That fallback logs a warning each time it fires, and goes
// away with UOM_STRICT=true. An item that does list units never falls back.
func (s *Store) ConvertToBase(ctx context.Context, itemID uuid.UUID, qty float64, unit string, purpose uom.Purpose) (UOMConversion, error) {
	return s.convertToBase(ctx, s.pool, itemID, qty, unit, purpose)
}

// SetUOMStrict turns the lenient "any label at factor 1" fallback off (true).
func (s *Store) SetUOMStrict(strict bool) { s.uomStrict = strict }

// uomCatalogue is the unit catalogue the conversion runs against.
func (s *Store) uomCatalogue() *uom.Catalogue {
	if s.uomCat != nil {
		return s.uomCat
	}
	return uom.Default()
}

// itemUnits reads an item's base unit and listed units.
func itemUnits(ctx context.Context, q querierRows, itemID uuid.UUID) (uom.Item, error) {
	var it uom.Item
	err := q.QueryRow(ctx, `SELECT uom FROM wh_items WHERE id = $1`, itemID).Scan(&it.Base)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrNotFound
	}
	if err != nil {
		return it, err
	}
	rows, err := q.Query(ctx, `
		SELECT uom, factor, purposes, is_purchase_default, is_sales_default, is_issue_default, is_production_default
		FROM wh_item_uoms WHERE item_id = $1 ORDER BY factor`, itemID)
	if err != nil {
		return it, err
	}
	defer rows.Close()
	for rows.Next() {
		var u uom.ItemUnit
		var purposes []string
		var pur, sal, iss, prod bool
		if err := rows.Scan(&u.Code, &u.Factor, &purposes, &pur, &sal, &iss, &prod); err != nil {
			return it, err
		}
		for _, p := range purposes {
			u.Purposes = append(u.Purposes, uom.Purpose(p))
		}
		for _, d := range []struct {
			on bool
			p  uom.Purpose
		}{{pur, uom.Purchase}, {sal, uom.Sales}, {iss, uom.Issue}, {prod, uom.Production}} {
			if d.on {
				u.Defaults = append(u.Defaults, d.p)
			}
		}
		it.Units = append(it.Units, u)
	}
	return it, rows.Err()
}

func (s *Store) convertToBase(ctx context.Context, q querierRows, itemID uuid.UUID, qty float64, unit string, purpose uom.Purpose) (UOMConversion, error) {
	it, err := itemUnits(ctx, q, itemID)
	if err != nil {
		return UOMConversion{}, err
	}
	conv, err := resolveUnit(s.uomCatalogue(), it, qty, unit, purpose, s.uomStrict)
	if err != nil {
		return UOMConversion{}, err
	}
	if conv.lenient != "" {
		slog.Warn("unit not defined for item; taken 1:1 with the base unit (set UOM_STRICT=true to refuse)",
			"item_id", itemID, "unit", conv.EnteredUOM, "base_unit", it.Base, "reason", conv.lenient)
	}
	return conv.UOMConversion, nil
}

type resolved struct {
	UOMConversion
	// lenient is set (to the reason) when the legacy 1:1 fallback was used.
	lenient string
}

// resolveUnit is convertToBase without the database: the item's units are
// already read.
func resolveUnit(cat *uom.Catalogue, it uom.Item, qty float64, unit string, purpose uom.Purpose, strict bool) (resolved, error) {
	rc, err := cat.Resolve(it, qty, unit, purpose)
	if err != nil {
		var ue *uom.Error
		if !errors.As(err, &ue) {
			return resolved{}, err
		}
		// Too many decimals for the unit (2.5 pc, 0.5 bag) was accepted before
		// units had decimal rules. Not strict: take the line, warn, and convert at
		// the factor the unit resolves to with a whole-number quantity.
		if !strict && errors.Is(err, uom.ErrTooManyDecimals) {
			if one, oerr := cat.Resolve(it, 1, unit, purpose); oerr == nil {
				slog.Warn("quantity has more decimal places than the unit allows; accepted (set UOM_STRICT=true to refuse)",
					"unit", one.EnteredUnit, "qty", qty, "base_unit", it.Base)
				return resolved{
					UOMConversion: UOMConversion{
						EnteredQty: qty, EnteredUOM: one.EnteredUnit, Factor: one.Factor,
						BaseQty: uom.Round(qty*one.Factor, 3), BaseUOM: it.Base,
					},
					lenient: err.Error(),
				}, nil
			}
		}
		fallback := !strict && len(it.Units) == 0 &&
			(errors.Is(err, uom.ErrUnknownUnit) || errors.Is(err, uom.ErrIncompatibleUnit) || errors.Is(err, uom.ErrPackSizeMissing))
		if !fallback {
			return resolved{}, fmt.Errorf("%w: %s", ErrInvalidArgument, ue.Msg)
		}
		return resolved{
			UOMConversion: UOMConversion{EnteredQty: qty, EnteredUOM: strings.TrimSpace(unit), Factor: 1, BaseQty: qty, BaseUOM: it.Base},
			lenient:       err.Error(),
		}, nil
	}
	// Stored quantities keep the item's own base label and the base unit's
	// decimal places.
	return resolved{UOMConversion: UOMConversion{
		EnteredQty: rc.EnteredQty,
		EnteredUOM: rc.EnteredUnit,
		Factor:     rc.Factor,
		BaseQty:    cat.RoundFor(rc.BaseQty, rc.BaseUnit),
		BaseUOM:    it.Base,
		Defaulted:  rc.Defaulted,
	}}, nil
}

// querierRows is the read surface shared by *pgxpool.Pool and pgx.Tx, so
// conversion can run either standalone or inside a document's transaction.
type querierRows interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}
