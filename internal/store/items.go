package store

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

// itemColumns is the column list every item read returns, in scanItem order.
// Category arrived with migration 042; it is joined from wh_stock_categories
// so a renamed category reads through everywhere at once. The item table is
// aliased i and the category table cat in every query that uses this.
const itemColumns = `i.id, i.sku, i.name, i.material_class, i.tracking_mode, i.uom, i.min_qty, i.max_qty,
	i.department, COALESCE(i.category_code, ''), COALESCE(cat.name, ''), i.status, i.attrs, i.created_at, i.updated_at`

// itemFrom is the FROM clause that goes with itemColumns.
const itemFrom = ` FROM wh_items i LEFT JOIN wh_stock_categories cat ON cat.code = i.category_code`

// itemWrite wraps an INSERT or UPDATE on wh_items that ends in RETURNING * so
// the written row comes back with its category name, in itemColumns order.
func itemWrite(write string) string {
	return `WITH i AS (` + write + `) SELECT ` + itemColumns + ` FROM i LEFT JOIN wh_stock_categories cat ON cat.code = i.category_code`
}

func itemDest(item *models.Item) []any {
	return []any{&item.ID, &item.SKU, &item.Name, &item.MaterialClass, &item.TrackingMode, &item.UOM,
		&item.MinQty, &item.MaxQty, &item.Department, &item.Category, &item.CategoryName,
		&item.Status, &item.Attrs, &item.CreatedAt, &item.UpdatedAt}
}

// ListItems lists items, optionally narrowed by material class and category
// code (both "" for all).
func (s *Store) ListItems(ctx context.Context, materialClass, category string) ([]models.Item, error) {
	q := `SELECT ` + itemColumns + itemFrom + ` WHERE ($1 = '' OR i.material_class = $1) AND ($2 = '' OR i.category_code = $2) ORDER BY i.sku`
	rows, err := s.pool.Query(ctx, q, materialClass, category)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}

// CreateItem keeps its old shape for callers that know nothing of categories.
func (s *Store) CreateItem(ctx context.Context, sku, name, materialClass, trackingMode, uom string, minQty float64, maxQty *float64, department string, attrs map[string]any) (models.Item, error) {
	return s.CreateItemInCategory(ctx, sku, name, materialClass, trackingMode, uom, minQty, maxQty, department, "", attrs)
}

// CreateItemInCategory creates an item in a stock category ("" for none). The
// caller has already checked the category and filled defaults from it.
func (s *Store) CreateItemInCategory(ctx context.Context, sku, name, materialClass, trackingMode, uom string, minQty float64, maxQty *float64, department, category string, attrs map[string]any) (models.Item, error) {
	var item models.Item
	// The item's department is an HR department code (migration 044).
	department, err := resolveDepartment(ctx, s.pool, department)
	if err != nil {
		return item, err
	}
	err = s.pool.QueryRow(ctx, itemWrite(`
		INSERT INTO wh_items (sku, name, material_class, tracking_mode, uom, min_qty, max_qty, department, category_code, attrs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), $10)
		RETURNING *`),
		sku, name, materialClass, trackingMode, uom, minQty, maxQty, strings.TrimSpace(department), category, attrsOrEmpty(attrs),
	).Scan(itemDest(&item)...)
	return item, err
}

func (s *Store) GetItemBySKU(ctx context.Context, sku string) (models.Item, error) {
	var item models.Item
	err := s.pool.QueryRow(ctx, `SELECT `+itemColumns+itemFrom+` WHERE i.sku = $1`, sku).Scan(itemDest(&item)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, ErrNotFound
	}
	return item, err
}

func (s *Store) GetItemIDBySKU(ctx context.Context, sku string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT id FROM wh_items WHERE sku = $1`, sku).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

func (s *Store) GetItem(ctx context.Context, id uuid.UUID) (models.Item, error) {
	var item models.Item
	err := s.pool.QueryRow(ctx, `SELECT `+itemColumns+itemFrom+` WHERE i.id = $1`, id).Scan(itemDest(&item)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, ErrNotFound
	}
	return item, err
}

// UpdateItemInput is a patch: every nil field is left as it is.
//
// Attrs is replace-not-merge, matching the previous behaviour. A caller that
// wants to keep existing keys reads the item first and sends the union — which
// is what a form does anyway, since it renders the stored values.
type UpdateItemInput struct {
	Name          *string
	SKU           *string
	UOM           *string
	MaterialClass *string
	TrackingMode  *string
	MinQty        *float64
	MaxQty        *float64
	Department    *string
	// Category is a stock category code: nil leaves it, "" clears it. The
	// handler has already checked that a non-empty code exists and is active.
	Category *string
	Attrs    map[string]any
}

// ErrDuplicateSKU is a unique-violation on wh_items.sku, which migration 032
// made unique. It is a caller conflict, not a server failure.
var ErrDuplicateSKU = errors.New("duplicate sku")

func (s *Store) UpdateItem(ctx context.Context, id uuid.UUID, in UpdateItemInput) (models.Item, error) {
	item, err := s.GetItem(ctx, id)
	if err != nil {
		return item, err
	}
	if in.Name != nil {
		item.Name = *in.Name
	}
	if in.SKU != nil {
		item.SKU = *in.SKU
	}
	if in.UOM != nil {
		item.UOM = *in.UOM
	}
	if in.MaterialClass != nil {
		item.MaterialClass = *in.MaterialClass
	}
	if in.TrackingMode != nil {
		item.TrackingMode = *in.TrackingMode
	}
	if in.MinQty != nil {
		item.MinQty = *in.MinQty
	}
	if in.MaxQty != nil {
		item.MaxQty = in.MaxQty
	}
	if in.Department != nil {
		// An HR department code. Only a changed value is checked, so saving
		// an item whose department predates the HR copy still works.
		dept, err := resolveChangedDepartment(ctx, s.pool, item.Department, *in.Department)
		if err != nil {
			return item, err
		}
		item.Department = dept
	}
	if in.Attrs != nil {
		item.Attrs = in.Attrs
	}
	if in.Category != nil {
		item.Category = strings.TrimSpace(*in.Category)
	}
	err = s.pool.QueryRow(ctx, itemWrite(`
		UPDATE wh_items
		SET name = $2, sku = $3, uom = $4, material_class = $5, tracking_mode = $6,
		    min_qty = $7, max_qty = $8, attrs = $9, department = $10,
		    category_code = NULLIF($11, ''), updated_at = NOW()
		WHERE id = $1
		RETURNING *`),
		id, item.Name, item.SKU, item.UOM, item.MaterialClass, item.TrackingMode,
		item.MinQty, item.MaxQty, item.Attrs, item.Department, item.Category,
	).Scan(itemDest(&item)...)
	if isUniqueViolation(err) {
		return item, ErrDuplicateSKU
	}
	return item, err
}

// ListItemBalances is one item's stock, one row per (bin, lot, serial,
// department). department filters to one department ("" = General); nil
// returns every department.
func (s *Store) ListItemBalances(ctx context.Context, itemID uuid.UUID, department *string) ([]models.StockBalance, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.item_id, b.bin_id, b.lot_key, b.serial_key, b.qty, b.reserved, b.status, b.updated_at, i.sku, bn.code,
		       b.department
		FROM wh_stock_balances b
		JOIN wh_items i ON i.id = b.item_id
		JOIN wh_bins bn ON bn.id = b.bin_id
		WHERE b.item_id = $1 AND b.qty > 0
		  AND ($2::text IS NULL OR b.department = $2)
		ORDER BY bn.code, b.department`, itemID, department)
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

func scanItems(rows pgx.Rows) ([]models.Item, error) {
	var out []models.Item
	for rows.Next() {
		var item models.Item
		if err := rows.Scan(itemDest(&item)...); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
