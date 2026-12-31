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

// facilityCols is the column list every facility read returns, in facilityDest
// order.
const facilityCols = `id, code, name, site_type, address, status, department, attrs, created_at, updated_at`

func facilityDest(f *models.Facility) []any {
	return []any{&f.ID, &f.Code, &f.Name, &f.SiteType, &f.Address, &f.Status, &f.Department, &f.Attrs, &f.CreatedAt, &f.UpdatedAt}
}

func (s *Store) ListFacilities(ctx context.Context) ([]models.Facility, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+facilityCols+`
		FROM wh_facilities ORDER BY code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFacilities(rows)
}

func (s *Store) CreateFacility(ctx context.Context, in CreateFacilityInput) (models.Facility, error) {
	if in.Status == "" {
		in.Status = models.FacilityActive
	}
	// The owning department is an HR department code, or blank for a central
	// store site (resolveDepartment refuses an unknown one after the switch).
	dept, err := resolveDepartment(ctx, s.pool, in.Department)
	if err != nil {
		return models.Facility{}, err
	}
	var f models.Facility
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return f, err
	}
	defer tx.Rollback(ctx)
	if in.Code == "" {
		if in.Code, err = nextFacilityCode(ctx, tx, in.SiteType); err != nil {
			return f, err
		}
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_facilities (code, name, site_type, address, status, department, attrs)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+facilityCols,
		in.Code, in.Name, in.SiteType, in.Address, in.Status, dept, attrsOrEmpty(in.Attrs),
	).Scan(facilityDest(&f)...)
	if err != nil {
		return f, err
	}
	return f, tx.Commit(ctx)
}

// facilityCodePrefix is what a site's code starts with, by its type.
func facilityCodePrefix(siteType string) string {
	switch {
	case siteType == "fg_warehouse":
		return "WH-"
	case strings.HasSuffix(siteType, "_store"):
		return "ST-"
	default:
		return "LOC-"
	}
}

// nextFacilityCode is the code of a site saved without one: one above the
// highest already used for its kind, in any case, so typed codes are passed
// over. The lock makes a second save wait for this transaction to end, and
// codes of more than nine digits are left out of the count.
func nextFacilityCode(ctx context.Context, tx pgx.Tx, siteType string) (string, error) {
	prefix := facilityCodePrefix(siteType)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('warehouse:facility-code'))`); err != nil {
		return "", err
	}
	var last int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(substr(code, $2)::bigint), 0)
		FROM wh_facilities WHERE code ~* $1`,
		"^"+prefix+"[0-9]{1,9}$", len(prefix)+1).Scan(&last); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%04d", prefix, last+1), nil
}

// CreateFacilityInput carries the site's own properties. Address and status
// arrived with migration 033; before that a client could type both and see
// neither stored.
type CreateFacilityInput struct {
	Code     string
	Name     string
	SiteType string
	Address  string
	Status   string
	// Department is the owning HR department; blank = a central store site.
	Department string
	Attrs      map[string]any
}

func (s *Store) GetFacilityByCode(ctx context.Context, code string) (models.Facility, error) {
	var f models.Facility
	err := s.pool.QueryRow(ctx, `
		SELECT `+facilityCols+`
		FROM wh_facilities WHERE code = $1`, code,
	).Scan(facilityDest(&f)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// UpdateFacility patches a site. department nil keeps it; a pointer to ""
// (or "General") makes the site a central store site.
func (s *Store) UpdateFacility(ctx context.Context, code string, name, siteType, address, status, department *string, attrs map[string]any) (models.Facility, error) {
	f, err := s.GetFacilityByCode(ctx, code)
	if err != nil {
		return f, err
	}
	if name != nil {
		f.Name = *name
	}
	if siteType != nil {
		f.SiteType = *siteType
	}
	if address != nil {
		f.Address = *address
	}
	if status != nil {
		f.Status = *status
	}
	if department != nil {
		dept, err := resolveChangedDepartment(ctx, s.pool, f.Department, *department)
		if err != nil {
			return f, err
		}
		f.Department = dept
	}
	if attrs != nil {
		f.Attrs = attrs
	}
	err = s.pool.QueryRow(ctx, `
		UPDATE wh_facilities
		SET name = $2, site_type = $3, address = $4, status = $5, department = $7, attrs = $6, updated_at = NOW()
		WHERE code = $1
		RETURNING `+facilityCols,
		code, f.Name, f.SiteType, f.Address, f.Status, f.Attrs, f.Department,
	).Scan(facilityDest(&f)...)
	return f, err
}

func (s *Store) ListZones(ctx context.Context, facilityCode string) ([]models.Zone, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT z.id, z.facility_id, z.code, z.name, z.zone_type, z.attrs, z.created_at, z.updated_at
		FROM wh_zones z
		JOIN wh_facilities f ON f.id = z.facility_id
		WHERE f.code = $1 ORDER BY z.code`, facilityCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanZones(rows)
}

func (s *Store) GetZoneByCode(ctx context.Context, code string) (models.Zone, error) {
	var z models.Zone
	err := s.pool.QueryRow(ctx, `
		SELECT id, facility_id, code, name, zone_type, attrs, created_at, updated_at
		FROM wh_zones WHERE code = $1`, code,
	).Scan(&z.ID, &z.FacilityID, &z.Code, &z.Name, &z.ZoneType, &z.Attrs, &z.CreatedAt, &z.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return z, ErrNotFound
	}
	return z, err
}

func (s *Store) UpdateZone(ctx context.Context, code string, name, zoneType *string, attrs map[string]any) (models.Zone, error) {
	z, err := s.GetZoneByCode(ctx, code)
	if err != nil {
		return z, err
	}
	if name != nil {
		z.Name = *name
	}
	if zoneType != nil {
		z.ZoneType = *zoneType
	}
	if attrs != nil {
		z.Attrs = attrs
	}
	err = s.pool.QueryRow(ctx, `
		UPDATE wh_zones SET name = $2, zone_type = $3, attrs = $4, updated_at = NOW()
		WHERE code = $1
		RETURNING id, facility_id, code, name, zone_type, attrs, created_at, updated_at`,
		code, z.Name, z.ZoneType, z.Attrs,
	).Scan(&z.ID, &z.FacilityID, &z.Code, &z.Name, &z.ZoneType, &z.Attrs, &z.CreatedAt, &z.UpdatedAt)
	return z, err
}

func (s *Store) CreateZone(ctx context.Context, facilityCode, code, name, zoneType string, attrs map[string]any) (models.Zone, error) {
	f, err := s.GetFacilityByCode(ctx, facilityCode)
	if err != nil {
		return models.Zone{}, err
	}
	var z models.Zone
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_zones (facility_id, code, name, zone_type, attrs)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, facility_id, code, name, zone_type, attrs, created_at, updated_at`,
		f.ID, code, name, zoneType, attrsOrEmpty(attrs),
	).Scan(&z.ID, &z.FacilityID, &z.Code, &z.Name, &z.ZoneType, &z.Attrs, &z.CreatedAt, &z.UpdatedAt)
	return z, err
}

// binColumns is the column list every bin read returns, in binDest order. The
// facility, zone and rack codes come along so the bin's address can be built
// (migration 042 added racks).
const binColumns = `b.id, b.zone_id, b.code, b.capacity_kg, b.temperature_band, b.status, b.attrs, b.created_at, b.updated_at,
	COALESCE(r.code, ''), f.code, z.code`

const binFrom = ` FROM wh_bins b
	JOIN wh_zones z ON z.id = b.zone_id
	JOIN wh_facilities f ON f.id = z.facility_id
	LEFT JOIN wh_racks r ON r.id = b.rack_id`

func scanBin(row pgx.Row) (models.Bin, error) {
	var b models.Bin
	var facilityCode, zoneCode string
	err := row.Scan(&b.ID, &b.ZoneID, &b.Code, &b.CapacityKg, &b.TemperatureBand, &b.Status, &b.Attrs, &b.CreatedAt, &b.UpdatedAt,
		&b.RackCode, &facilityCode, &zoneCode)
	if err == nil {
		b.Address = models.BinAddress(facilityCode, zoneCode, b.RackCode, b.Code)
	}
	return b, err
}

func (s *Store) ListBinsByZone(ctx context.Context, zoneCode string) ([]models.Bin, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+binColumns+binFrom+` WHERE z.code = $1 ORDER BY r.code NULLS FIRST, b.code`, zoneCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBins(rows)
}

// CreateBin keeps its old shape for callers that put the bin straight in the zone.
func (s *Store) CreateBin(ctx context.Context, zoneCode, code string, capacityKg *float64, tempBand *string, attrs map[string]any) (models.Bin, error) {
	return s.CreateBinInRack(ctx, zoneCode, code, "", capacityKg, tempBand, attrs)
}

// CreateBinInRack creates a bin in a zone, optionally in one of the zone's
// racks (rackCode "" for none). A rack in another zone, a retired rack or an
// unknown rack is ErrInvalidArgument.
func (s *Store) CreateBinInRack(ctx context.Context, zoneCode, code, rackCode string, capacityKg *float64, tempBand *string, attrs map[string]any) (models.Bin, error) {
	var zoneID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT id FROM wh_zones WHERE code = $1`, zoneCode).Scan(&zoneID)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Bin{}, ErrNotFound
	}
	if err != nil {
		return models.Bin{}, err
	}
	var rackID *uuid.UUID
	if rc := strings.TrimSpace(rackCode); rc != "" {
		rack, err := s.rackRefByCode(ctx, rc)
		if err != nil {
			return models.Bin{}, err
		}
		if err := checkRackForBin(rack, zoneID, uuid.Nil); err != nil {
			return models.Bin{}, err
		}
		rackID = &rack.ID
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_bins (zone_id, code, capacity_kg, temperature_band, attrs, rack_id)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id`,
		zoneID, code, capacityKg, tempBand, attrsOrEmpty(attrs), rackID,
	).Scan(&id)
	if err != nil {
		return models.Bin{}, err
	}
	return s.getBinByID(ctx, id)
}

// UpdateBin patches a bin. rackCode nil leaves the rack, "" takes the bin out
// of its rack, and a code moves it into that rack, which must be an active
// rack in the bin's own zone.
func (s *Store) UpdateBin(ctx context.Context, code string, capacityKg *float64, tempBand *string, status *string, rackCode *string, attrs map[string]any) (models.Bin, error) {
	var b models.Bin
	var rackID *uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT id, zone_id, code, capacity_kg, temperature_band, status, attrs, rack_id
		FROM wh_bins WHERE code = $1`, code,
	).Scan(&b.ID, &b.ZoneID, &b.Code, &b.CapacityKg, &b.TemperatureBand, &b.Status, &b.Attrs, &rackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if capacityKg != nil {
		b.CapacityKg = capacityKg
	}
	if tempBand != nil {
		b.TemperatureBand = tempBand
	}
	if status != nil {
		b.Status = *status
	}
	if attrs != nil {
		b.Attrs = attrs
	}
	if rackCode != nil {
		if rc := strings.TrimSpace(*rackCode); rc == "" {
			rackID = nil
		} else {
			rack, err := s.rackRefByCode(ctx, rc)
			if err != nil {
				return b, err
			}
			current := uuid.Nil
			if rackID != nil {
				current = *rackID
			}
			if err := checkRackForBin(rack, b.ZoneID, current); err != nil {
				return b, err
			}
			rackID = &rack.ID
		}
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE wh_bins SET capacity_kg = $2, temperature_band = $3, status = $4, attrs = $5, rack_id = $6, updated_at = NOW()
		WHERE id = $1`,
		b.ID, b.CapacityKg, b.TemperatureBand, b.Status, b.Attrs, rackID)
	if err != nil {
		return b, err
	}
	return s.getBinByID(ctx, b.ID)
}

func (s *Store) GetBinByCode(ctx context.Context, binCode string) (models.Bin, uuid.UUID, error) {
	b, err := scanBin(s.pool.QueryRow(ctx, `SELECT `+binColumns+binFrom+` WHERE b.code = $1`, binCode))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, uuid.Nil, ErrNotFound
	}
	return b, b.ZoneID, err
}

func (s *Store) getBinByID(ctx context.Context, id uuid.UUID) (models.Bin, error) {
	b, err := scanBin(s.pool.QueryRow(ctx, `SELECT `+binColumns+binFrom+` WHERE b.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// ListBinStock is a bin's stock, one row per (item, lot, serial, department).
// department filters to one department ("" = General); nil returns all.
func (s *Store) ListBinStock(ctx context.Context, binCode string, department *string) ([]models.StockBalance, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.item_id, b.bin_id, b.lot_key, b.serial_key, b.qty, b.reserved, b.status, b.updated_at, i.sku, bn.code,
		       b.department
		FROM wh_stock_balances b
		JOIN wh_bins bn ON bn.id = b.bin_id
		JOIN wh_items i ON i.id = b.item_id
		WHERE bn.code = $1 AND b.qty > 0
		  AND ($2::text IS NULL OR b.department = $2)
		ORDER BY i.sku, b.department`, binCode, department)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.StockBalance
	for rows.Next() {
		var bal models.StockBalance
		if err := rows.Scan(&bal.ID, &bal.ItemID, &bal.BinID, &bal.LotKey, &bal.SerialKey, &bal.Qty, &bal.Reserved, &bal.Status, &bal.UpdatedAt, &bal.ItemSKU, &bal.BinCode,
			&bal.Department); err != nil {
			return nil, err
		}
		bal.Available = bal.Qty - bal.Reserved
		out = append(out, bal)
	}
	return out, rows.Err()
}

func scanFacilities(rows pgx.Rows) ([]models.Facility, error) {
	var out []models.Facility
	for rows.Next() {
		var f models.Facility
		if err := rows.Scan(facilityDest(&f)...); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func scanZones(rows pgx.Rows) ([]models.Zone, error) {
	var out []models.Zone
	for rows.Next() {
		var z models.Zone
		if err := rows.Scan(&z.ID, &z.FacilityID, &z.Code, &z.Name, &z.ZoneType, &z.Attrs, &z.CreatedAt, &z.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, z)
	}
	return out, rows.Err()
}

func scanBins(rows pgx.Rows) ([]models.Bin, error) {
	out := []models.Bin{}
	for rows.Next() {
		b, err := scanBin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
