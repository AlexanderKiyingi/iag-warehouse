package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

// Racks sit between zones and bins: site -> zone -> rack -> bin (migration
// 042). A rack is never deleted; it is retired, and a retired rack takes no
// new bins.

const rackColumns = `r.id, r.zone_id, z.code, r.code, r.name, r.status, r.attrs, r.created_at, r.updated_at`

const rackFrom = ` FROM wh_racks r JOIN wh_zones z ON z.id = r.zone_id`

func rackDest(r *models.Rack) []any {
	return []any{&r.ID, &r.ZoneID, &r.ZoneCode, &r.Code, &r.Name, &r.Status, &r.Attrs, &r.CreatedAt, &r.UpdatedAt}
}

// rackRef is what a bin write needs to know about the rack it names.
type rackRef struct {
	ID     uuid.UUID
	Code   string
	ZoneID uuid.UUID
	Status string
}

// checkRackForBin says whether a bin in zoneID may be put in rack. The rack
// must be in the bin's own zone, and must be active unless the bin is already
// in it (currentRackID), so re-saving a bin in a retired rack still works.
func checkRackForBin(rack rackRef, zoneID, currentRackID uuid.UUID) error {
	if rack.ZoneID != zoneID {
		return fmt.Errorf("%w: rack %s is in another zone", ErrInvalidArgument, rack.Code)
	}
	if rack.Status != models.RackActive && rack.ID != currentRackID {
		return fmt.Errorf("%w: rack %s is retired", ErrInvalidArgument, rack.Code)
	}
	return nil
}

// rackRefByCode looks up a rack named in a bin body. An unknown rack is the
// caller's mistake in a field, so it is ErrInvalidArgument, not ErrNotFound.
func (s *Store) rackRefByCode(ctx context.Context, code string) (rackRef, error) {
	var r rackRef
	err := s.pool.QueryRow(ctx, `SELECT id, code, zone_id, status FROM wh_racks WHERE code = $1`, code).
		Scan(&r.ID, &r.Code, &r.ZoneID, &r.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, fmt.Errorf("%w: unknown rack %q", ErrInvalidArgument, code)
	}
	return r, err
}

// ListRacksByZone lists a zone's racks, retired ones included. An unknown zone
// is ErrNotFound.
func (s *Store) ListRacksByZone(ctx context.Context, zoneCode string) ([]models.Rack, error) {
	if _, err := s.GetZoneByCode(ctx, zoneCode); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+rackColumns+rackFrom+` WHERE z.code = $1 ORDER BY r.code`, zoneCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.Rack{}
	for rows.Next() {
		var r models.Rack
		if err := rows.Scan(rackDest(&r)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRackByCode(ctx context.Context, code string) (models.Rack, error) {
	var r models.Rack
	err := s.pool.QueryRow(ctx, `SELECT `+rackColumns+rackFrom+` WHERE r.code = $1`, code).Scan(rackDest(&r)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// CreateRack adds a rack to a zone. An unknown zone is ErrNotFound; a code
// already used by any rack is ErrConflict.
func (s *Store) CreateRack(ctx context.Context, zoneCode, code, name string, attrs map[string]any) (models.Rack, error) {
	z, err := s.GetZoneByCode(ctx, zoneCode)
	if err != nil {
		return models.Rack{}, err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_racks (zone_id, code, name, attrs)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, z.ID, code, strings.TrimSpace(name), attrsOrEmpty(attrs)).Scan(&id)
	if isUniqueViolation(err) {
		return models.Rack{}, fmt.Errorf("%w: a rack with code %s already exists", ErrConflict, code)
	}
	if err != nil {
		return models.Rack{}, err
	}
	return s.GetRackByCode(ctx, code)
}

// UpdateRack renames a rack or changes its status. Retiring a rack that holds
// an active bin with stock in it is ErrConflict: move the stock or block the
// bin first. The rack row is locked so two edits of the same rack serialise; the
// stock check itself is as of the moment of the edit.
func (s *Store) UpdateRack(ctx context.Context, code string, name, status *string, attrs map[string]any) (models.Rack, error) {
	if status != nil && !models.ValidRackStatus(*status) {
		return models.Rack{}, fmt.Errorf("%w: status must be one of %s", ErrInvalidArgument, strings.Join(models.RackStatuses, ", "))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Rack{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id uuid.UUID
	var curName, curStatus string
	var curAttrs map[string]any
	err = tx.QueryRow(ctx, `SELECT id, name, status, attrs FROM wh_racks WHERE code = $1 FOR UPDATE`, code).
		Scan(&id, &curName, &curStatus, &curAttrs)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Rack{}, ErrNotFound
	}
	if err != nil {
		return models.Rack{}, err
	}
	if name != nil {
		curName = strings.TrimSpace(*name)
	}
	if attrs != nil {
		curAttrs = attrs
	}
	if status != nil {
		if *status == models.RackRetired && curStatus != models.RackRetired {
			var stocked bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM wh_bins b
					JOIN wh_stock_balances sb ON sb.bin_id = b.id
					WHERE b.rack_id = $1 AND b.status = 'active' AND sb.qty > 0
				)`, id).Scan(&stocked); err != nil {
				return models.Rack{}, err
			}
			if stocked {
				return models.Rack{}, fmt.Errorf("%w: rack %s holds an active bin with stock in it", ErrConflict, code)
			}
		}
		curStatus = *status
	}
	if _, err := tx.Exec(ctx, `
		UPDATE wh_racks SET name = $2, status = $3, attrs = $4, updated_at = NOW() WHERE id = $1`,
		id, curName, curStatus, attrsOrEmpty(curAttrs)); err != nil {
		return models.Rack{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return models.Rack{}, err
	}
	return s.GetRackByCode(ctx, code)
}

// ListBinsByRack lists the bins in a rack. An unknown rack is ErrNotFound.
func (s *Store) ListBinsByRack(ctx context.Context, rackCode string) ([]models.Bin, error) {
	if _, err := s.GetRackByCode(ctx, rackCode); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+binColumns+binFrom+` WHERE r.code = $1 ORDER BY b.code`, rackCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBins(rows)
}
