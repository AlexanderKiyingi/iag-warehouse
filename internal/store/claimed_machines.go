package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ClaimedMachine is a machine Maintenance has and Finance has said which fixed
// asset it is.
type ClaimedMachine struct {
	FinanceRef, Tag, StoresTag                    string
	Name, Category, Maker, Model, SerialNo, Place string
	BoughtOn                                      string // YYYY-MM-DD
}

// What ListClaimedMachine did.
const (
	MachineUnchanged = "unchanged"
	MachineLinked    = "linked"
	MachineAdded     = "added"
)

// ListClaimedMachine makes sure the machine is one asset here: the one already
// linked to that fixed asset, else the one under its tag, else a new one under
// its tag. It fills in what is not known and never writes over what people
// typed. No movement and no hand-over is announced: the machine is in use
// already and Maintenance has it.
func (s *Store) ListClaimedMachine(ctx context.Context, m ClaimedMachine) (tag, outcome string, err error) {
	if m.FinanceRef == "" {
		return "", "", fmt.Errorf("%w: a machine without its fixed asset", ErrInvalidArgument)
	}
	if m.Tag, err = NormalizeAssetTag(m.Tag); err != nil {
		return "", "", err
	}
	if m.Name == "" {
		m.Name = m.Tag
	}
	d := AssetDetails{Name: &m.Name, Category: &m.Category, Maker: &m.Maker, Model: &m.Model, SerialNo: &m.SerialNo, Place: &m.Place, BoughtOn: &m.BoughtOn}
	cols, err := d.columns()
	if err != nil {
		return "", "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback(ctx)
	// Two events about one fixed asset wait for each other.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('wh_assets:' || $1))`, m.FinanceRef); err != nil {
		return "", "", err
	}

	// The one linked already comes first, then the tags from the most certain.
	var id uuid.UUID
	var linked bool
	err = tx.QueryRow(ctx, `
		SELECT id, asset_tag, finance_state = 'claimed' FROM wh_assets
		WHERE finance_asset_ref = $1
		   OR (finance_state <> 'claimed' AND disposed_at IS NULL AND asset_tag IN (upper($2), $3, upper($1)))
		ORDER BY finance_asset_ref = $1 DESC NULLS LAST, asset_tag = upper($2) DESC, asset_tag = $3 DESC LIMIT 1
		FOR UPDATE`, m.FinanceRef, strings.TrimSpace(m.StoresTag), m.Tag).Scan(&id, &tag, &linked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		outcome = MachineAdded
		// Its tag may be on another asset here: then it gets a number of ours.
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wh_assets WHERE asset_tag = $1)`, m.Tag).Scan(&taken); err != nil {
			return "", "", err
		}
		if tag = m.Tag; taken {
			if tag, err = nextFreeDocumentNumber(ctx, tx, "asset", "AST", `SELECT EXISTS (SELECT 1 FROM wh_assets WHERE asset_tag = $1)`); err != nil {
				return "", "", err
			}
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO wh_assets (asset_tag, name, category, maker, model, serial_no, place, bought_on, condition, attrs, added_by,
			                       finance_state, finance_asset_ref, finance_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'good', jsonb_build_object('machine_tag', $9::text), 'Maintenance', 'claimed', $10, NOW())`,
			tag, cols["name"], cols["category"], cols["maker"], cols["model"], cols["serial_no"], cols["place"], cols["bought_on"], m.Tag, m.FinanceRef)
	case err != nil:
		return "", "", err
	default:
		outcome = MachineLinked
		var res int64
		ct, e := tx.Exec(ctx, `
			UPDATE wh_assets SET
				name = CASE WHEN name = '' AND item_id IS NULL THEN $2 ELSE name END,
				category = CASE WHEN category = '' THEN $3 ELSE category END,
				maker = CASE WHEN maker = '' THEN $4 ELSE maker END,
				model = CASE WHEN model = '' THEN $5 ELSE model END,
				serial_no = COALESCE(NULLIF(serial_no, ''), $6),
				place = CASE WHEN place = '' THEN $7 ELSE place END,
				bought_on = COALESCE(bought_on, $8),
				attrs = attrs || jsonb_build_object('machine_tag', $9::text),
				finance_state = 'claimed', finance_asset_ref = $10, finance_reason = '',
				finance_at = CASE WHEN finance_state = 'claimed' THEN finance_at ELSE NOW() END, updated_at = NOW()
			WHERE id = $1 AND disposed_at IS NULL AND (finance_state <> 'claimed' OR attrs->>'machine_tag' IS DISTINCT FROM $9
				OR (category = '' AND $3 <> '') OR (maker = '' AND $4 <> '') OR (model = '' AND $5 <> '')
				OR (COALESCE(serial_no, '') = '' AND $6::text IS NOT NULL) OR (place = '' AND $7 <> '') OR (bought_on IS NULL AND $8::date IS NOT NULL))`,
			id, cols["name"], cols["category"], cols["maker"], cols["model"], cols["serial_no"], cols["place"], cols["bought_on"], m.Tag, m.FinanceRef)
		if err = e; err == nil {
			res = ct.RowsAffected()
		}
		if res == 0 || linked {
			outcome = MachineUnchanged
		}
	}
	if err != nil {
		return "", "", err
	}
	return tag, outcome, tx.Commit(ctx)
}
