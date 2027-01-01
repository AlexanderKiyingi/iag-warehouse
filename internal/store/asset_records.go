package store

// Assets people add themselves, and what Finance says about each one. Stores
// keeps the thing, its tag, where it is and who holds it. Finance keeps the
// fixed asset: it registers the one added here, links it to one it already has,
// or says it is not a fixed asset. Nothing here posts to the ledger.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

// What Finance has said about an asset.
const (
	FinanceWaiting  = "waiting"
	FinanceClaimed  = "claimed"
	FinanceNotAsset = "not_asset"
)

// assetName is what an asset is called: its own name, or its stock item's.
// It reads wh_assets a and wh_items i.
const assetName = `COALESCE(NULLIF(a.name, ''), i.name, a.asset_tag)`

// AssetRecord is an asset as the Inventory and Finance apps show it.
type AssetRecord struct {
	ID            uuid.UUID      `json:"id"`
	AssetTag      string         `json:"asset_tag"`
	Name          string         `json:"name"`
	ItemID        *uuid.UUID     `json:"item_id"` // null: not a stock item
	SKU           string         `json:"sku"`
	Category      string         `json:"category"`
	Maker         string         `json:"maker"`
	Model         string         `json:"model"`
	SerialNo      *string        `json:"serial_no"`
	Condition     string         `json:"condition"`
	CurrentBinID  *uuid.UUID     `json:"current_bin_id"`
	BinCode       string         `json:"bin_code"`
	Store         string         `json:"store"`
	Department    string         `json:"department"`
	Custodian     string         `json:"custodian"`
	IssuedByHR    bool           `json:"issued_by_hr"`
	CheckedOutAt  *time.Time     `json:"checked_out_at"`
	ReturnBin     string         `json:"return_bin"` // where a return goes when no bin is named
	Place         string         `json:"place"`
	Supplier      string         `json:"supplier"`
	BoughtOn      *string        `json:"bought_on"` // YYYY-MM-DD
	Cost          *string        `json:"cost"`      // a decimal; null when not known
	Currency      string         `json:"currency"`
	Notes         string         `json:"notes"`
	AddedBy       string         `json:"added_by"`
	FromReceipt   bool           `json:"from_receipt"`
	FinanceState  string         `json:"finance_state"`
	FinanceRef    *string        `json:"finance_asset_ref"`
	FinanceBy     string         `json:"finance_by"`
	FinanceAt     *time.Time     `json:"finance_at"`
	FinanceReason string         `json:"finance_reason"`
	BookValueRef  *string        `json:"book_value_ref"`
	Attrs         map[string]any `json:"attrs"`
	DisposedAt    *time.Time     `json:"disposed_at"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

const assetRecordSQL = `
	SELECT a.id, a.asset_tag, ` + assetName + `, a.item_id, COALESCE(i.sku, ''), a.category, a.maker, a.model, a.serial_no, a.condition,
	       a.current_bin_id, COALESCE(b.code, ''), COALESCE(f.name, ''), a.custodian_department, a.custodian, a.custodian_ref <> '', a.checked_out_at, COALESCE(rb.code, ''), a.place,
	       a.supplier, to_char(a.bought_on, 'YYYY-MM-DD'), a.cost::text, a.currency, a.notes, a.added_by, a.receipt_line_id IS NOT NULL,
	       a.finance_state, a.finance_asset_ref, a.finance_by, a.finance_at, a.finance_reason,
	       a.book_value_ref, a.attrs, a.disposed_at, a.created_at, a.updated_at
	FROM wh_assets a
	LEFT JOIN wh_items i ON i.id = a.item_id
	LEFT JOIN wh_bins b ON b.id = a.current_bin_id
	LEFT JOIN wh_bins rb ON rb.id = a.checked_out_from_bin_id
	LEFT JOIN wh_zones z ON z.id = b.zone_id
	LEFT JOIN wh_facilities f ON f.id = z.facility_id`

func (s *Store) assetRecords(ctx context.Context, where string, args ...any) ([]AssetRecord, error) {
	rows, err := s.pool.Query(ctx, assetRecordSQL+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AssetRecord])
	if out == nil {
		out = []AssetRecord{}
	}
	return out, err
}

// ListAssets is every asset, disposed ones included.
func (s *Store) ListAssets(ctx context.Context) ([]AssetRecord, error) {
	return s.assetRecords(ctx, ` ORDER BY a.asset_tag`)
}

// AssetsForFinance are the assets Finance has not claimed: the ones waiting
// first, oldest first, then the ones it said are not fixed assets.
func (s *Store) AssetsForFinance(ctx context.Context) ([]AssetRecord, error) {
	return s.assetRecords(ctx, ` WHERE a.finance_state <> 'claimed' AND a.disposed_at IS NULL
		ORDER BY a.finance_state = 'not_asset', a.created_at, a.asset_tag`)
}

// GetAssetRecord is one asset by its tag.
func (s *Store) GetAssetRecord(ctx context.Context, tag string) (AssetRecord, error) {
	out, err := s.assetRecords(ctx, ` WHERE a.asset_tag = $1`, tag)
	if err != nil {
		return AssetRecord{}, err
	}
	if len(out) == 0 {
		return AssetRecord{}, ErrNotFound
	}
	return out[0], nil
}

// AssetDetails is what people fill in about an asset. A nil field is left as it
// is; "" clears one that may be empty.
type AssetDetails struct {
	Name      *string
	Category  *string
	Maker     *string
	Model     *string
	SerialNo  *string
	Condition *string
	Place     *string
	Supplier  *string
	BoughtOn  *string // YYYY-MM-DD
	Cost      *string // a decimal
	Currency  *string
	Notes     *string
}

// NewAsset is an asset somebody adds. It is in a bin, or with a department that
// uses it already, or its place is not said.
type NewAsset struct {
	Tag        string // blank: given here
	ItemID     *uuid.UUID
	BinCode    string
	Department string
	Attrs      map[string]any
	Actor      string
	ActorID    *uuid.UUID
	AssetDetails
}

const maxAssetText = 500

// columns turns the details into column values, checking each one.
func (d AssetDetails) columns() (map[string]any, error) {
	out := map[string]any{}
	for _, f := range []struct {
		col, label string
		v          *string
	}{
		{"name", "name", d.Name}, {"category", "category", d.Category}, {"maker", "maker", d.Maker}, {"model", "model", d.Model},
		{"serial_no", "serial number", d.SerialNo}, {"condition", "condition", d.Condition}, {"place", "place", d.Place},
		{"supplier", "supplier", d.Supplier}, {"notes", "notes", d.Notes}, {"currency", "currency", d.Currency},
	} {
		if f.v == nil {
			continue
		}
		v := strings.TrimSpace(*f.v)
		if len([]rune(v)) > maxAssetText {
			return nil, fmt.Errorf("%w: the %s is too long", ErrInvalidArgument, f.label)
		}
		out[f.col] = v
	}
	if v, ok := out["serial_no"]; ok && v == "" {
		out["serial_no"] = nil
	}
	if v, ok := out["condition"]; ok && v == "" {
		out["condition"] = "good"
	}
	if v, ok := out["currency"]; ok {
		out["currency"] = strings.ToUpper(v.(string))
	}
	if d.BoughtOn != nil {
		out["bought_on"] = nil
		if v := strings.TrimSpace(*d.BoughtOn); v != "" {
			day, err := time.Parse("2006-01-02", v)
			if err != nil {
				return nil, fmt.Errorf("%w: the day it was bought must be a date", ErrInvalidArgument)
			}
			if day.After(time.Now().AddDate(0, 0, 1)) {
				return nil, fmt.Errorf("%w: the day it was bought is in the future", ErrInvalidArgument)
			}
			out["bought_on"] = day
		}
	}
	if d.Cost != nil {
		out["cost"] = nil
		if v := strings.ReplaceAll(strings.TrimSpace(*d.Cost), ",", ""); v != "" {
			if !moneyShape.MatchString(v) {
				return nil, fmt.Errorf("%w: the cost must be an amount, with no letters", ErrInvalidArgument)
			}
			out["cost"] = v
		}
	}
	return out, nil
}

// AddAsset writes an asset down, for Finance to claim. Without a tag it gets the
// next AST- number.
func (s *Store) AddAsset(ctx context.Context, in NewAsset) (AssetRecord, error) {
	none := AssetRecord{}
	cols, err := in.columns()
	if err != nil {
		return none, err
	}
	if name, _ := cols["name"].(string); name == "" && in.ItemID == nil {
		return none, fmt.Errorf("%w: say what the asset is", ErrInvalidArgument)
	}
	if cols["cost"] != nil && (cols["currency"] == nil || cols["currency"] == "") {
		cols["currency"] = s.baseCurrency
	}
	in.Department, in.BinCode = strings.TrimSpace(in.Department), strings.TrimSpace(in.BinCode)
	if in.Department != "" && in.BinCode != "" {
		return none, fmt.Errorf("%w: an asset is in a bin or with a department, not both", ErrInvalidArgument)
	}
	var binID *uuid.UUID
	if in.BinCode != "" {
		bin, _, err := s.GetBinByCode(ctx, in.BinCode)
		if errors.Is(err, ErrNotFound) {
			return none, fmt.Errorf("%w: there is no bin %s", ErrInvalidArgument, in.BinCode)
		}
		if err != nil {
			return none, err
		}
		binID = &bin.ID
	}
	if in.ItemID != nil {
		if _, err := s.GetItem(ctx, *in.ItemID); errors.Is(err, ErrNotFound) {
			return none, fmt.Errorf("%w: that stock item does not exist", ErrInvalidArgument)
		} else if err != nil {
			return none, err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	if in.Department != "" {
		if in.Department, err = resolveDepartment(ctx, tx, in.Department); err != nil {
			return none, err
		}
	}
	tag := strings.TrimSpace(in.Tag)
	if tag == "" {
		tag, err = nextFreeDocumentNumber(ctx, tx, "asset", "AST", `SELECT EXISTS (SELECT 1 FROM wh_assets WHERE asset_tag = $1)`)
	} else {
		tag, err = NormalizeAssetTag(tag)
	}
	if err != nil {
		return none, err
	}

	cols["asset_tag"], cols["item_id"], cols["current_bin_id"] = tag, in.ItemID, binID
	cols["attrs"], cols["added_by"], cols["custodian_department"] = attrsOrEmpty(in.Attrs), in.Actor, in.Department
	if in.Department != "" {
		cols["checked_out_at"] = time.Now()
	}
	names, marks, args := []string{}, []string{}, []any{}
	for col, v := range cols {
		args = append(args, v)
		names, marks = append(names, col), append(marks, fmt.Sprintf("$%d", len(args)))
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO wh_assets (`+strings.Join(names, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`) RETURNING id`, args...).Scan(&id)
	if isUniqueViolation(err) {
		return none, fmt.Errorf("%w: tag %s is already on another asset", ErrConflict, tag)
	}
	if err != nil {
		return none, err
	}

	// Where it is today is its first movement. Nobody hands it over now, so no
	// department is told of a machine to install.
	if binID != nil || in.Department != "" {
		kind, attrs := models.MovementAssetCheckin, map[string]any{"asset_tag": tag, "added": true}
		if in.Department != "" {
			kind, attrs["to_department"] = models.MovementAssetCheckout, in.Department
		}
		if _, err := s.insertMovementTx(ctx, tx, movementInput{
			MovementType: kind, ItemID: in.ItemID, ToBinID: binID, Qty: 1, RefType: refType("asset"), RefID: &id, ActorID: in.ActorID, Attrs: attrs,
		}); err != nil {
			return none, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return none, err
	}
	return s.GetAssetRecord(ctx, tag)
}

// CreateAsset is AddAsset for a tagged unit of a stock item.
func (s *Store) CreateAsset(ctx context.Context, assetTag string, serialNo *string, itemID uuid.UUID, binCode *string, condition string, attrs map[string]any) (AssetRecord, error) {
	in := NewAsset{Tag: assetTag, ItemID: &itemID, Attrs: attrs, AssetDetails: AssetDetails{SerialNo: serialNo, Condition: &condition}}
	if binCode != nil {
		in.BinCode = *binCode
	}
	return s.AddAsset(ctx, in)
}

// lockAsset reads what decides whether an asset may still change.
type lockedAsset struct {
	id         uuid.UUID
	tag, state string
	ref        *string
	disposed   bool
}

func lockAsset(ctx context.Context, tx pgx.Tx, tag string) (lockedAsset, error) {
	var a lockedAsset
	err := tx.QueryRow(ctx, `SELECT id, asset_tag, finance_state, finance_asset_ref, disposed_at IS NOT NULL FROM wh_assets WHERE asset_tag = $1 FOR UPDATE`, tag).
		Scan(&a.id, &a.tag, &a.state, &a.ref, &a.disposed)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err == nil && a.disposed {
		return a, fmt.Errorf("%w: %s is no longer in use", ErrConflict, tag)
	}
	return a, err
}

// changeAsset runs fn on a locked asset and returns the asset after it.
func (s *Store) changeAsset(ctx context.Context, tag string, fn func(tx pgx.Tx, a lockedAsset) error) (AssetRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AssetRecord{}, err
	}
	defer tx.Rollback(ctx)
	a, err := lockAsset(ctx, tx, tag)
	if err != nil {
		return AssetRecord{}, err
	}
	if err := fn(tx, a); err != nil {
		return AssetRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AssetRecord{}, err
	}
	return s.GetAssetRecord(ctx, tag)
}

// UpdateAsset changes an asset's details. Once Finance has it, what it cost and
// when it was bought are Finance's to say.
func (s *Store) UpdateAsset(ctx context.Context, tag string, d AssetDetails) (AssetRecord, error) {
	cols, err := d.columns()
	if err != nil {
		return AssetRecord{}, err
	}
	return s.changeAsset(ctx, tag, func(tx pgx.Tx, a lockedAsset) error {
		if a.state == FinanceClaimed && (d.Cost != nil || d.BoughtOn != nil || d.Currency != nil) {
			return fmt.Errorf("%w: Finance has %s, so its cost and the day it was bought are changed there", ErrConflict, a.tag)
		}
		if cols["cost"] != nil && cols["currency"] == nil {
			if _, err := tx.Exec(ctx, `UPDATE wh_assets SET currency = $2 WHERE id = $1 AND currency = ''`, a.id, s.baseCurrency); err != nil {
				return err
			}
		}
		if len(cols) == 0 {
			return nil
		}
		set, args := []string{"updated_at = NOW()"}, []any{a.id}
		for col, v := range cols {
			args = append(args, v)
			set = append(set, fmt.Sprintf("%s = $%d", col, len(args)))
		}
		if v, ok := cols["name"]; ok && v == "" {
			var stock bool
			if err := tx.QueryRow(ctx, `SELECT item_id IS NOT NULL FROM wh_assets WHERE id = $1`, a.id).Scan(&stock); err != nil {
				return err
			}
			if !stock {
				return fmt.Errorf("%w: say what the asset is", ErrInvalidArgument)
			}
		}
		_, err := tx.Exec(ctx, `UPDATE wh_assets SET `+strings.Join(set, ", ")+` WHERE id = $1`, args...)
		return err
	})
}

// RemoveAsset takes off an asset that should not have been added. The row and
// the reason are kept, and its tag stays used. One Finance has is disposed of
// instead, and one HR issued is returned in HR first.
func (s *Store) RemoveAsset(ctx context.Context, tag, reason, actor string) (AssetRecord, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return AssetRecord{}, fmt.Errorf("%w: say why it is being removed", ErrInvalidArgument)
	}
	return s.changeAsset(ctx, tag, func(tx pgx.Tx, a lockedAsset) error {
		if a.state == FinanceClaimed {
			return fmt.Errorf("%w: Finance has %s, so it cannot be removed; dispose of it instead", ErrConflict, a.tag)
		}
		var holder string
		if err := tx.QueryRow(ctx, `SELECT CASE WHEN custodian_ref <> '' THEN custodian ELSE '' END FROM wh_assets WHERE id = $1`, a.id).Scan(&holder); err != nil {
			return err
		}
		if holder != "" {
			return &AssetReturnError{Tag: a.tag, HRHolder: holder}
		}
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wh_asset_disposals WHERE asset_id = $1 AND status IN ('pending_approval', 'approved'))`, a.id).Scan(&open); err != nil {
			return err
		}
		if open {
			return fmt.Errorf("%w: a disposal of %s is waiting for approval", ErrConflict, a.tag)
		}
		_, err := tx.Exec(ctx, `
			UPDATE wh_assets SET disposed_at = NOW(), condition = 'removed', current_bin_id = NULL, updated_at = NOW(),
				attrs = attrs || jsonb_build_object('removed_by', $2::text, 'removed_reason', $3::text)
			WHERE id = $1`, a.id, actor, reason)
		return err
	})
}

// SendAssetToFinance asks Finance again about an asset it said is not one.
func (s *Store) SendAssetToFinance(ctx context.Context, tag string) (AssetRecord, error) {
	return s.changeAsset(ctx, tag, func(tx pgx.Tx, a lockedAsset) error {
		if a.state == FinanceClaimed {
			return alreadyClaimed(a)
		}
		_, err := tx.Exec(ctx, `UPDATE wh_assets SET finance_state = 'waiting', finance_by = '', finance_at = NULL, finance_reason = '', updated_at = NOW() WHERE id = $1`, a.id)
		return err
	})
}

func alreadyClaimed(a lockedAsset) error {
	return fmt.Errorf("%w: Finance already has %s, as %s", ErrConflict, a.tag, *a.ref)
}

// ClaimAsset records which fixed asset of Finance's this is. The tag stays.
func (s *Store) ClaimAsset(ctx context.Context, tag, ref, actor string) (AssetRecord, error) {
	if ref = strings.TrimSpace(ref); ref == "" {
		return AssetRecord{}, fmt.Errorf("%w: say which fixed asset it is", ErrInvalidArgument)
	}
	return s.changeAsset(ctx, tag, func(tx pgx.Tx, a lockedAsset) error {
		if a.state == FinanceClaimed {
			if *a.ref == ref {
				return nil // asked twice
			}
			return alreadyClaimed(a)
		}
		var other string
		err := tx.QueryRow(ctx, `SELECT asset_tag FROM wh_assets
			WHERE id <> $1 AND (finance_asset_ref = $2 OR (asset_tag = $2 AND disposed_at IS NULL)) LIMIT 1`, a.id, ref).Scan(&other)
		if err == nil {
			return fmt.Errorf("%w: fixed asset %s is already linked to %s in Stores", ErrConflict, ref, other)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE wh_assets SET finance_state = 'claimed', finance_asset_ref = $2, finance_by = $3, finance_at = NOW(), finance_reason = '', updated_at = NOW() WHERE id = $1`, a.id, ref, actor)
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: fixed asset %s is already linked to another asset in Stores", ErrConflict, ref)
		}
		return err
	})
}

// RefuseAsset records that Finance does not keep this as a fixed asset.
func (s *Store) RefuseAsset(ctx context.Context, tag, reason, actor string) (AssetRecord, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return AssetRecord{}, fmt.Errorf("%w: say why it is not a fixed asset", ErrInvalidArgument)
	}
	return s.changeAsset(ctx, tag, func(tx pgx.Tx, a lockedAsset) error {
		if a.state == FinanceClaimed {
			return alreadyClaimed(a)
		}
		_, err := tx.Exec(ctx, `UPDATE wh_assets SET finance_state = 'not_asset', finance_by = $2, finance_at = NOW(), finance_reason = $3, updated_at = NOW() WHERE id = $1`, a.id, actor, reason)
		return err
	})
}
