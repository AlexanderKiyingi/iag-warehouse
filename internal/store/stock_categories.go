package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

const stockCategoryColumns = `code, name, material_class, tracking_mode, department, active, sort_order, fixed_asset, fixed_asset_min_cost, created_at, updated_at`

func stockCategoryDest(c *models.StockCategory) []any {
	return []any{&c.Code, &c.Name, &c.MaterialClass, &c.TrackingMode, &c.Department, &c.Active, &c.SortOrder, &c.FixedAsset, &c.FixedAssetMinCost, &c.CreatedAt, &c.UpdatedAt}
}

// ListStockCategories returns the stock categories in display order. Inactive
// ones are left out unless includeInactive is set.
func (s *Store) ListStockCategories(ctx context.Context, includeInactive bool) ([]models.StockCategory, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+stockCategoryColumns+`
		FROM wh_stock_categories
		WHERE $1 OR active
		ORDER BY sort_order, name`, includeInactive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.StockCategory{}
	for rows.Next() {
		var c models.StockCategory
		if err := rows.Scan(stockCategoryDest(&c)...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetStockCategory looks a category up by code (case-insensitive input; codes
// are stored upper case).
func (s *Store) GetStockCategory(ctx context.Context, code string) (models.StockCategory, error) {
	var c models.StockCategory
	err := s.pool.QueryRow(ctx, `SELECT `+stockCategoryColumns+` FROM wh_stock_categories WHERE code = $1`,
		strings.ToUpper(strings.TrimSpace(code))).Scan(stockCategoryDest(&c)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ResolveItemCategory checks a category an item is being put into. An unknown
// or inactive category is the caller's mistake (ErrInvalidArgument), not a
// missing resource: the path named the item, not the category. current is the
// item's present category ("" on create); keeping an item in a category that
// has since been deactivated is allowed.
func (s *Store) ResolveItemCategory(ctx context.Context, code, current string) (models.StockCategory, error) {
	c, err := s.GetStockCategory(ctx, code)
	if errors.Is(err, ErrNotFound) {
		return c, fmt.Errorf("%w: unknown category %q", ErrInvalidArgument, strings.TrimSpace(code))
	}
	if err != nil {
		return c, err
	}
	if !c.Active && c.Code != strings.ToUpper(strings.TrimSpace(current)) {
		return c, fmt.Errorf("%w: category %s is inactive", ErrInvalidArgument, c.Code)
	}
	return c, nil
}

// CheckFixedAssetCategory refuses a fixed-asset mark that could not work: only
// equipment is tagged one by one, and a least cost cannot be negative.
func CheckFixedAssetCategory(c models.StockCategory) error {
	if c.FixedAsset && c.MaterialClass != models.MaterialEquipment {
		return fmt.Errorf("%w: only an equipment category can be fixed assets", ErrInvalidArgument)
	}
	if c.FixedAssetMinCost < 0 {
		return fmt.Errorf("%w: the least cost cannot be negative", ErrInvalidArgument)
	}
	return nil
}

// CreateStockCategory inserts a category. A duplicate code or name is
// ErrConflict.
func (s *Store) CreateStockCategory(ctx context.Context, in models.StockCategory) (models.StockCategory, error) {
	var c models.StockCategory
	if err := CheckFixedAssetCategory(in); err != nil {
		return c, err
	}
	// The default department is an HR department code (migration 044).
	dept, err := resolveDepartment(ctx, s.pool, in.Department)
	if err != nil {
		return c, err
	}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO wh_stock_categories (code, name, material_class, tracking_mode, department, sort_order, fixed_asset, fixed_asset_min_cost)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+stockCategoryColumns,
		in.Code, in.Name, in.MaterialClass, in.TrackingMode, dept, in.SortOrder, in.FixedAsset, in.FixedAssetMinCost,
	).Scan(stockCategoryDest(&c)...)
	if isUniqueViolation(err) {
		return c, fmt.Errorf("%w: a category with that code or name already exists", ErrConflict)
	}
	return c, err
}

// StockCategoryPatch is a patch: nil leaves a field as it is.
type StockCategoryPatch struct {
	Name          *string
	MaterialClass *string
	TrackingMode  *string
	Department    *string
	Active        *bool
	SortOrder     *int

	FixedAsset        *bool
	FixedAssetMinCost *float64
}

// UpdateStockCategory patches a category. There is no delete: a category is
// deactivated instead, because items keep pointing at it.
func (s *Store) UpdateStockCategory(ctx context.Context, code string, p StockCategoryPatch) (models.StockCategory, error) {
	c, err := s.GetStockCategory(ctx, code)
	if err != nil {
		return c, err
	}
	if p.Name != nil {
		c.Name = strings.TrimSpace(*p.Name)
	}
	if p.MaterialClass != nil {
		c.MaterialClass = *p.MaterialClass
	}
	if p.TrackingMode != nil {
		c.TrackingMode = *p.TrackingMode
	}
	if p.Department != nil {
		dept, err := resolveChangedDepartment(ctx, s.pool, c.Department, *p.Department)
		if err != nil {
			return c, err
		}
		c.Department = dept
	}
	if p.Active != nil {
		c.Active = *p.Active
	}
	if p.SortOrder != nil {
		c.SortOrder = *p.SortOrder
	}
	if p.FixedAsset != nil {
		c.FixedAsset = *p.FixedAsset
	}
	if p.FixedAssetMinCost != nil {
		c.FixedAssetMinCost = *p.FixedAssetMinCost
	}
	if err := CheckFixedAssetCategory(c); err != nil {
		return c, err
	}
	err = s.pool.QueryRow(ctx, `
		UPDATE wh_stock_categories
		SET name = $2, material_class = $3, tracking_mode = $4, department = $5,
		    active = $6, sort_order = $7, fixed_asset = $8, fixed_asset_min_cost = $9, updated_at = NOW()
		WHERE code = $1
		RETURNING `+stockCategoryColumns,
		c.Code, c.Name, c.MaterialClass, c.TrackingMode, c.Department, c.Active, c.SortOrder, c.FixedAsset, c.FixedAssetMinCost,
	).Scan(stockCategoryDest(&c)...)
	if isUniqueViolation(err) {
		return c, fmt.Errorf("%w: another category already uses that name", ErrConflict)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}
