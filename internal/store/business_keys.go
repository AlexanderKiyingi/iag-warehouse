package store

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/models"
)

// DefaultBinCodeForFacility picks the bin a stock write lands in when the
// caller named a facility but not a bin.
//
// Preference order is receiving zone first, then any active bin at the site.
// Receiving is the right default because it is where goods physically arrive
// and where directed putaway expects to find them — putting an unaddressed
// receipt straight into bulk would record stock as already put away when
// nobody has moved it. Blocked bins are never chosen: a blocked bin is blocked
// for a reason, and silently defaulting into one turns a location control into
// a surprise.
func (s *Store) DefaultBinCodeForFacility(ctx context.Context, facilityCode string) (string, error) {
	var code string
	err := s.pool.QueryRow(ctx, `
		SELECT b.code
		FROM wh_bins b
		JOIN wh_zones z ON z.id = b.zone_id
		JOIN wh_facilities f ON f.id = z.facility_id
		WHERE f.code = $1 AND b.status = 'active'
		ORDER BY (z.zone_type = 'receiving') DESC, z.code, b.code
		LIMIT 1`, strings.TrimSpace(facilityCode)).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return code, err
}

// ListStockSummary is the bulk answer to "how much of each item is on hand".
//
// The per-item endpoint (ListItemBalances) is the right shape for one item's
// bin-by-bin detail, but a list screen showing a hundred items would need a
// hundred calls to fill one column, so it doesn't — it shows nothing. One
// aggregate query serves the whole list.
//
// Items with no balance row are included at zero rather than omitted. A
// catalogued item that has never been stocked is a real answer to "how much is
// on hand", and dropping it would make the summary silently disagree with the
// item list it is joined onto in the client.
//
// department narrows every figure to one department's stock ("" = General);
// nil sums all departments. Either way each row carries Departments, the
// per-department breakdown of what it counted.
func (s *Store) ListStockSummary(ctx context.Context, facilityCode string, department *string) ([]models.ItemStockSummary, error) {
	facility := strings.TrimSpace(facilityCode)

	// The balances subqueries are filtered by facility (and department) rather
	// than the outer join, so an item with no stock *there* still reports zero
	// instead of dropping out of the list.
	from := `
			FROM wh_stock_balances sb`
	var args []any
	var where []string
	if facility != "" {
		from += `
			JOIN wh_bins bn ON bn.id = sb.bin_id
			JOIN wh_zones z ON z.id = bn.zone_id
			JOIN wh_facilities f ON f.id = z.facility_id`
		args = append(args, facility)
		where = append(where, "f.code = $"+strconv.Itoa(len(args)))
	}
	if department != nil {
		args = append(args, *department)
		where = append(where, "sb.department = $"+strconv.Itoa(len(args)))
	}
	if len(where) > 0 {
		from += `
			WHERE ` + strings.Join(where, " AND ")
	}
	query := `
		SELECT i.id, i.sku, i.name, i.uom,
		       COALESCE(b.qty, 0), COALESCE(b.reserved, 0), COALESCE(b.bin_count, 0),
		       b.updated_at, COALESCE(bd.departments, '[]'::jsonb)
		FROM wh_items i
		LEFT JOIN (
			SELECT sb.item_id,
			       SUM(sb.qty) AS qty,
			       SUM(sb.reserved) AS reserved,
			       COUNT(DISTINCT sb.bin_id) AS bin_count,
			       MAX(sb.updated_at) AS updated_at` + from + `
			GROUP BY sb.item_id
		) b ON b.item_id = i.id
		LEFT JOIN (
			SELECT d.item_id,
			       jsonb_agg(jsonb_build_object(
			           'department', d.department,
			           'qty', d.qty,
			           'reserved', d.reserved,
			           'available', d.qty - d.reserved) ORDER BY d.department) AS departments
			FROM (
				SELECT sb.item_id, sb.department, SUM(sb.qty) AS qty, SUM(sb.reserved) AS reserved` + from + `
				GROUP BY sb.item_id, sb.department
			) d
			GROUP BY d.item_id
		) bd ON bd.item_id = i.id
		ORDER BY i.sku`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []models.ItemStockSummary{}
	for rows.Next() {
		var row models.ItemStockSummary
		if err := rows.Scan(&row.ItemID, &row.SKU, &row.Name, &row.UOM,
			&row.Qty, &row.Reserved, &row.BinCount, &row.UpdatedAt, &row.Departments); err != nil {
			return nil, err
		}
		if row.Departments == nil {
			row.Departments = []models.DepartmentStockQty{}
		}
		row.Available = row.Qty - row.Reserved
		row.Department = department
		out = append(out, row)
	}
	return out, rows.Err()
}
