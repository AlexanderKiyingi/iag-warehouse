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

// StockRoute is a named path stock takes (receipt, issue or transfer) and the
// steps on it. Routes are not deleted: one is set inactive.
type StockRoute struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Steps        string    `json:"steps"`
	FacilityCode string    `json:"facility_code"`
	Status       string    `json:"status"`
	Notes        string    `json:"notes"`
	CreatedAt    string    `json:"created_at"`
	UpdatedAt    string    `json:"updated_at"`
}

type StockRouteInput struct {
	Name         string
	Kind         string
	Steps        string
	FacilityCode string
	Status       string
	Notes        string
	CreatedBy    *uuid.UUID
}

const stockRouteSelect = `
	SELECT r.id, r.name, r.kind, r.steps, COALESCE(f.code, ''), r.status, r.notes,
	       to_char(r.created_at, 'YYYY-MM-DD"T"HH24:MI:SSOF'), to_char(r.updated_at, 'YYYY-MM-DD"T"HH24:MI:SSOF')
	FROM wh_stock_routes r LEFT JOIN wh_facilities f ON f.id = r.facility_id`

func scanStockRoute(row pgx.Row) (StockRoute, error) {
	var r StockRoute
	err := row.Scan(&r.ID, &r.Name, &r.Kind, &r.Steps, &r.FacilityCode, &r.Status, &r.Notes, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func (s *Store) ListStockRoutes(ctx context.Context) ([]StockRoute, error) {
	rows, err := s.pool.Query(ctx, stockRouteSelect+` ORDER BY lower(r.name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StockRoute{}
	for rows.Next() {
		r, err := scanStockRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetStockRoute(ctx context.Context, id uuid.UUID) (StockRoute, error) {
	r, err := scanStockRoute(s.pool.QueryRow(ctx, stockRouteSelect+` WHERE r.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func normalizeStockRoute(in *StockRouteInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.Status = strings.ToLower(strings.TrimSpace(in.Status))
	if in.Name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}
	switch in.Kind {
	case "receipt", "issue", "transfer":
	default:
		return fmt.Errorf("%w: kind must be receipt, issue or transfer", ErrInvalidArgument)
	}
	if in.Status == "" {
		in.Status = "active"
	}
	if in.Status != "active" && in.Status != "inactive" {
		return fmt.Errorf("%w: status must be active or inactive", ErrInvalidArgument)
	}
	return nil
}

func (s *Store) facilityIDForRoute(ctx context.Context, code string) (*uuid.UUID, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, nil
	}
	f, err := s.GetFacilityByCode(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("%w: unknown warehouse code", ErrInvalidArgument)
	}
	return &f.ID, nil
}

func routeNameTaken(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return fmt.Errorf("%w: a route with this name already exists", ErrInvalidArgument)
	}
	return err
}

func (s *Store) CreateStockRoute(ctx context.Context, in StockRouteInput) (StockRoute, error) {
	if err := normalizeStockRoute(&in); err != nil {
		return StockRoute{}, err
	}
	fid, err := s.facilityIDForRoute(ctx, in.FacilityCode)
	if err != nil {
		return StockRoute{}, err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_stock_routes (name, kind, steps, facility_id, status, notes, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
		in.Name, in.Kind, strings.TrimSpace(in.Steps), fid, in.Status, strings.TrimSpace(in.Notes), in.CreatedBy).Scan(&id)
	if err != nil {
		return StockRoute{}, routeNameTaken(err)
	}
	return s.GetStockRoute(ctx, id)
}

// UpdateStockRoute replaces the route's fields. Setting status inactive is how
// a route is retired; there is no delete.
func (s *Store) UpdateStockRoute(ctx context.Context, id uuid.UUID, in StockRouteInput) (StockRoute, error) {
	if err := normalizeStockRoute(&in); err != nil {
		return StockRoute{}, err
	}
	fid, err := s.facilityIDForRoute(ctx, in.FacilityCode)
	if err != nil {
		return StockRoute{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE wh_stock_routes SET name=$2, kind=$3, steps=$4, facility_id=$5, status=$6, notes=$7, updated_at=NOW()
		WHERE id=$1`,
		id, in.Name, in.Kind, strings.TrimSpace(in.Steps), fid, in.Status, strings.TrimSpace(in.Notes))
	if err != nil {
		return StockRoute{}, routeNameTaken(err)
	}
	if tag.RowsAffected() == 0 {
		return StockRoute{}, ErrNotFound
	}
	return s.GetStockRoute(ctx, id)
}
