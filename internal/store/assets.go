package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
)

func (s *Store) ListAssets(ctx context.Context) ([]models.Asset, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, asset_tag, serial_no, item_id, current_bin_id, condition, book_value_ref, attrs, disposed_at, created_at, updated_at
		FROM wh_assets ORDER BY asset_tag`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Asset
	for rows.Next() {
		var a models.Asset
		if err := rows.Scan(&a.ID, &a.AssetTag, &a.SerialNo, &a.ItemID, &a.CurrentBinID, &a.Condition, &a.BookValueRef, &a.Attrs, &a.DisposedAt, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) CreateAsset(ctx context.Context, assetTag string, serialNo *string, itemID uuid.UUID, binCode *string, condition string, attrs map[string]any) (models.Asset, error) {
	var binID *uuid.UUID
	if binCode != nil && *binCode != "" {
		bin, _, err := s.GetBinByCode(ctx, *binCode)
		if err != nil {
			return models.Asset{}, err
		}
		binID = &bin.ID
	}
	var a models.Asset
	err := s.pool.QueryRow(ctx, `
		INSERT INTO wh_assets (asset_tag, serial_no, item_id, current_bin_id, condition, attrs)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, asset_tag, serial_no, item_id, current_bin_id, condition, book_value_ref, attrs, disposed_at, created_at, updated_at`,
		assetTag, serialNo, itemID, binID, condition, attrsOrEmpty(attrs),
	).Scan(&a.ID, &a.AssetTag, &a.SerialNo, &a.ItemID, &a.CurrentBinID, &a.Condition, &a.BookValueRef, &a.Attrs, &a.DisposedAt, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

func (s *Store) GetAssetByTag(ctx context.Context, tag string) (models.Asset, error) {
	var a models.Asset
	err := s.pool.QueryRow(ctx, `
		SELECT id, asset_tag, serial_no, item_id, current_bin_id, condition, book_value_ref, attrs, disposed_at, created_at, updated_at
		FROM wh_assets WHERE asset_tag = $1`, tag,
	).Scan(&a.ID, &a.AssetTag, &a.SerialNo, &a.ItemID, &a.CurrentBinID, &a.Condition, &a.BookValueRef, &a.Attrs, &a.DisposedAt, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

func (s *Store) getAssetByID(ctx context.Context, id uuid.UUID) (models.Asset, error) {
	var a models.Asset
	err := s.pool.QueryRow(ctx, `
		SELECT id, asset_tag, serial_no, item_id, current_bin_id, condition, book_value_ref, attrs, disposed_at, created_at, updated_at
		FROM wh_assets WHERE id = $1`, id,
	).Scan(&a.ID, &a.AssetTag, &a.SerialNo, &a.ItemID, &a.CurrentBinID, &a.Condition, &a.BookValueRef, &a.Attrs, &a.DisposedAt, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// ErrNoReturnBin is a check-in with no bin named for an asset that never
// left one (checked out before migration 047, or created without a bin).
var ErrNoReturnBin = fmt.Errorf("%w: name the bin it goes into: this asset has no bin it was checked out from", ErrInvalidArgument)

// CheckInAsset puts an asset back into a bin and clears who held it. An empty
// binCode sends it back to the bin it was checked out from.
func (s *Store) CheckInAsset(ctx context.Context, assetTag, binCode string, actorID *uuid.UUID) (models.Asset, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Asset{}, err
	}
	defer tx.Rollback(ctx)
	a, err := s.checkInAssetTx(ctx, tx, assetTag, binCode, actorID)
	if err != nil {
		return a, err
	}
	if err := tx.Commit(ctx); err != nil {
		return a, err
	}
	return s.GetAssetByTag(ctx, assetTag)
}

func (s *Store) checkInAssetTx(ctx context.Context, tx pgx.Tx, assetTag, binCode string, actorID *uuid.UUID) (models.Asset, error) {
	var (
		a       models.Asset
		fromBin *uuid.UUID
	)
	err := tx.QueryRow(ctx, `SELECT id, item_id, checked_out_from_bin_id FROM wh_assets WHERE asset_tag = $1 FOR UPDATE`, assetTag).
		Scan(&a.ID, &a.ItemID, &fromBin)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	var binID uuid.UUID
	if strings.TrimSpace(binCode) != "" {
		bin, _, err := s.GetBinByCode(ctx, binCode)
		if err != nil {
			return a, err
		}
		binID = bin.ID
	} else if fromBin != nil {
		binID = *fromBin
	} else {
		return a, ErrNoReturnBin
	}

	_, err = tx.Exec(ctx, `
		UPDATE wh_assets SET current_bin_id = $2, custodian = '', custodian_ref = '', custodian_department = '',
			checked_out_at = NULL, checked_out_from_bin_id = NULL, updated_at = NOW()
		WHERE id = $1`, a.ID, binID)
	if err != nil {
		return a, err
	}

	refType := refType("asset")
	_, err = s.insertMovementTx(ctx, tx, movementInput{
		MovementType: models.MovementAssetCheckin,
		ItemID:       &a.ItemID,
		ToBinID:      &binID,
		Qty:          1,
		RefType:      refType,
		RefID:        &a.ID,
		ActorID:      actorID,
		Attrs:        map[string]any{"asset_tag": assetTag},
	})
	if err != nil {
		return a, err
	}
	if s.bus != nil && s.bus.Enabled() {
		return a, s.bus.PublishTx(ctx, tx, events.TypeAssetCheckedIn, map[string]any{"asset_tag": assetTag, "bin_code": binCode}, assetTag)
	}
	return a, nil
}

type CheckOutAssetInput struct {
	AssetTag     string
	ToDepartment string
	Custodian    string
	// CustodianRef is the holder's employee number when HR issues it.
	CustodianRef string
	Notes        string
	ActorID      *uuid.UUID
}

// AssetOutError is a check-out of an asset somebody already holds, or one
// that was disposed of. It reads as a sentence the caller can show.
type AssetOutError struct {
	Tag, Holder string
	Disposed    bool
}

func (e *AssetOutError) Error() string {
	if e.Disposed {
		return fmt.Sprintf("%s has been disposed of", e.Tag)
	}
	if e.Holder != "" {
		return fmt.Sprintf("%s is already out with %s", e.Tag, e.Holder)
	}
	return fmt.Sprintf("%s is already checked out", e.Tag)
}

func (e *AssetOutError) Unwrap() error { return ErrConflict }

func (s *Store) CheckOutAsset(ctx context.Context, in CheckOutAssetInput) (models.Asset, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Asset{}, err
	}
	defer tx.Rollback(ctx)
	a, err := s.checkOutAssetTx(ctx, tx, in)
	if err != nil {
		return a, err
	}
	if err := tx.Commit(ctx); err != nil {
		return a, err
	}
	return s.GetAssetByTag(ctx, in.AssetTag)
}

func (s *Store) checkOutAssetTx(ctx context.Context, tx pgx.Tx, in CheckOutAssetInput) (models.Asset, error) {
	var (
		a        models.Asset
		outSince *time.Time
		holder   string
	)
	err := tx.QueryRow(ctx, `
		SELECT id, item_id, current_bin_id, disposed_at, checked_out_at, custodian
		FROM wh_assets WHERE asset_tag = $1 FOR UPDATE`, in.AssetTag).
		Scan(&a.ID, &a.ItemID, &a.CurrentBinID, &a.DisposedAt, &outSince, &holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	if a.DisposedAt != nil {
		return a, &AssetOutError{Tag: in.AssetTag, Disposed: true}
	}
	if outSince != nil {
		return a, &AssetOutError{Tag: in.AssetTag, Holder: holder}
	}
	fromBinID := a.CurrentBinID

	_, err = tx.Exec(ctx, `
		UPDATE wh_assets SET current_bin_id = NULL, custodian = $2, custodian_ref = $3, custodian_department = $4,
			checked_out_at = NOW(), checked_out_from_bin_id = $5, updated_at = NOW()
		WHERE id = $1`, a.ID, in.Custodian, in.CustodianRef, in.ToDepartment, fromBinID)
	if err != nil {
		return a, err
	}

	refType := refType("asset")
	attrs := map[string]any{
		"asset_tag":     in.AssetTag,
		"to_department": in.ToDepartment,
		"custodian":     in.Custodian,
	}
	if in.CustodianRef != "" {
		attrs["custodian_ref"] = in.CustodianRef
	}
	if strings.TrimSpace(in.Notes) != "" {
		attrs["notes"] = strings.TrimSpace(in.Notes)
	}
	_, err = s.insertMovementTx(ctx, tx, movementInput{
		MovementType: models.MovementAssetCheckout,
		ItemID:       &a.ItemID,
		FromBinID:    fromBinID,
		Qty:          1,
		RefType:      refType,
		RefID:        &a.ID,
		ActorID:      in.ActorID,
		Attrs:        attrs,
	})
	if err != nil {
		return a, err
	}

	if s.bus != nil && s.bus.Enabled() {
		data := map[string]any{
			"asset_tag":     in.AssetTag,
			"to_department": in.ToDepartment,
			"custodian":     in.Custodian,
		}
		if in.CustodianRef != "" {
			data["custodian_ref"] = in.CustodianRef
		}
		// What it is, and whether it came in as a fixed asset (migration 056):
		// Maintenance installs those, not every drill it is lent.
		var sku, name, serial string
		var fixed bool
		if err := tx.QueryRow(ctx, `
			SELECT i.sku, i.name, COALESCE(w.serial_no, ''), w.receipt_line_id IS NOT NULL
			FROM wh_assets w JOIN wh_items i ON i.id = w.item_id WHERE w.id = $1`, a.ID).Scan(&sku, &name, &serial, &fixed); err != nil {
			return a, err
		}
		data["sku"], data["item_name"], data["serial_no"], data["fixed_asset"] = sku, name, serial, fixed
		if err := s.bus.PublishTx(ctx, tx, events.TypeAssetCheckedOut, data, in.AssetTag); err != nil {
			return a, err
		}
	}
	return a, nil
}

type DisposeAssetInput struct {
	AssetTag     string
	Method       string
	Reason       string
	Proceeds     float64
	Currency     string
	BookValue    *float64
	GatePassNo   string
	AuthorizedBy string
	RequestedBy  string // requester email, for approval segregation of duties
	ActorID      *uuid.UUID
}

// DisposeAsset records an asset disposal. With requireApproval false it executes
// immediately — retires the asset, posts the movement, emits
// warehouse.asset.disposed. With requireApproval true it creates a
// pending_approval request that ApproveDisposal executes once its amount-band
// tiers have signed. A second disposal of an already-disposed asset, or one with
// an open request, is ErrConflict.
func (s *Store) DisposeAsset(ctx context.Context, in DisposeAssetInput, requireApproval bool) (models.AssetDisposal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.AssetDisposal{}, err
	}
	defer tx.Rollback(ctx)

	var assetID uuid.UUID
	var disposedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT id, disposed_at FROM wh_assets WHERE asset_tag = $1 FOR UPDATE`, in.AssetTag,
	).Scan(&assetID, &disposedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.AssetDisposal{}, ErrNotFound
	}
	if err != nil {
		return models.AssetDisposal{}, err
	}
	if disposedAt != nil {
		return models.AssetDisposal{}, ErrConflict
	}
	var openCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM wh_asset_disposals WHERE asset_id = $1 AND status IN ('pending_approval','approved')`, assetID,
	).Scan(&openCount); err != nil {
		return models.AssetDisposal{}, err
	}
	if openCount > 0 {
		return models.AssetDisposal{}, ErrConflict
	}

	currency := in.Currency
	if currency == "" {
		currency = "UGX"
	}
	value := in.Proceeds
	if in.BookValue != nil && *in.BookValue > value {
		value = *in.BookValue
	}
	status := "executed"
	pin := ""
	if requireApproval {
		status = "pending_approval"
		// The bands this disposal will be judged on, fixed now.
		if pin, err = s.disposalPin(ctx); err != nil {
			return models.AssetDisposal{}, err
		}
	}

	d, err := scanDisposalRow(tx.QueryRow(ctx, `
		INSERT INTO wh_asset_disposals (asset_id, asset_tag, method, reason, proceeds, currency, book_value, gate_pass_no, authorized_by, disposed_by, status, disposal_value, requested_by, chain_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		RETURNING `+disposalCols,
		assetID, in.AssetTag, in.Method, in.Reason, in.Proceeds, currency, in.BookValue, in.GatePassNo, in.AuthorizedBy, in.ActorID, status, value, in.RequestedBy, pin,
	))
	if err != nil {
		return models.AssetDisposal{}, err
	}

	if !requireApproval {
		if err := s.executeDisposalTx(ctx, tx, d.ID, in.ActorID); err != nil {
			return models.AssetDisposal{}, err
		}
		d.Status = "executed"
	}

	if err := tx.Commit(ctx); err != nil {
		return models.AssetDisposal{}, err
	}
	return d, nil
}

func (s *Store) ListSparePartsByAsset(ctx context.Context, assetTag string) ([]models.Item, error) {
	a, err := s.GetAssetByTag(ctx, assetTag)
	if err != nil {
		return nil, err
	}
	item, err := s.GetItem(ctx, a.ItemID)
	if err != nil {
		return nil, err
	}
	assetType := ""
	if v, ok := item.Attrs["asset_type"].(string); ok {
		assetType = v
	}
	if assetType == "" {
		assetType = "equipment"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+itemColumns+itemFrom+`
		JOIN wh_spare_compat sc ON sc.item_id = i.id
		WHERE sc.asset_type = $1 AND i.material_class = 'spare_part'
		ORDER BY i.sku`, assetType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}
