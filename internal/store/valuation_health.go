package store

import (
	"context"
	"time"
)

// ValuationHealthSummary is the evidence behind "is P5 actually holding".
type ValuationHealthSummary struct {
	TotalMovements    int `json:"total_movements"`
	ValuedMovements   int `json:"valued_movements"`
	UnvaluedMovements int `json:"unvalued_movements"`
	// ValuationDelta is the signed sum of movement value in the window: what
	// finance should have booked against the inventory account if every event
	// was consumed. It is the figure to reconcile the GL against.
	ValuationDelta   float64 `json:"valuation_delta"`
	ItemsWithoutCost int     `json:"items_without_cost"`
	StockValueOnHand float64 `json:"stock_value_on_hand"`
}

// StockedItem is one item holding stock, with the cost it would leave at.
type StockedItem struct {
	SKU     string  `json:"sku"`
	Name    string  `json:"name"`
	Status  string  `json:"status"`
	UOM     string  `json:"uom"`
	Qty     float64 `json:"qty"`
	AvgCost float64 `json:"avg_cost"`
	Value   float64 `json:"value"`
}

// StockedItems lists what is on hand, items with no cost first: each of those
// posts its issues at zero until a priced receipt gives it a cost. Somebody
// deciding to switch costing on has to read this list first, because every
// line of it becomes an amount Finance's inventory account is credited with
// when the stock leaves.
func (s *Store) StockedItems(ctx context.Context, limit int) ([]StockedItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT i.sku, i.name, i.status, i.uom, SUM(b.qty)::float8, i.avg_cost::float8, (SUM(b.qty) * i.avg_cost)::float8
		FROM wh_items i JOIN wh_stock_balances b ON b.item_id = i.id
		GROUP BY i.id
		HAVING SUM(b.qty) <> 0
		ORDER BY (i.avg_cost = 0) DESC, SUM(b.qty) * i.avg_cost DESC, i.sku
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StockedItem{}
	for rows.Next() {
		var it StockedItem
		if err := rows.Scan(&it.SKU, &it.Name, &it.Status, &it.UOM, &it.Qty, &it.AvgCost, &it.Value); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ValuationHealth measures how much stock movement carried a value.
//
// Only the movement types that have a financial consequence are counted. A
// bin-to-bin transfer moves no value by definition, so including it would
// report a healthy system as broken and train everyone to ignore the number.
func (s *Store) ValuationHealth(ctx context.Context, since time.Time) (ValuationHealthSummary, error) {
	var out ValuationHealthSummary

	err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE total_cost <> 0),
			COUNT(*) FILTER (WHERE total_cost = 0),
			COALESCE(SUM(total_cost), 0)
		FROM wh_movements
		WHERE occurred_at >= $1
		  AND movement_type IN ('receipt', 'issue', 'adjustment',
		                        'production_consume', 'production_output', 'return')`,
		since,
	).Scan(&out.TotalMovements, &out.ValuedMovements, &out.UnvaluedMovements, &out.ValuationDelta)
	if err != nil {
		return out, err
	}

	// Items holding stock but carrying no average cost. Each one is an issue
	// waiting to post at zero, which understates cost of sales and overstates
	// the closing balance — the exact shape of an audit finding.
	err = s.pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT i.id)
		FROM wh_items i
		JOIN wh_stock_balances b ON b.item_id = i.id AND b.qty > 0
		WHERE i.avg_cost = 0`,
	).Scan(&out.ItemsWithoutCost)
	if err != nil {
		return out, err
	}

	err = s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(b.qty * i.avg_cost), 0)
		FROM wh_stock_balances b JOIN wh_items i ON i.id = b.item_id`,
	).Scan(&out.StockValueOnHand)
	return out, err
}
