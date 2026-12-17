// Package lowstock reports items whose on-hand stock has fallen below their
// minimum. Each report is a warehouse.stock.below_minimum event, which
// procurement turns into a restock requisition charged to the item's using
// department (it raises at most one per SKU while one is open), plus a
// "Low stock" alert to the stores desk.
//
// Nothing else in the warehouse emits that event, so unless a scan runs no
// restock requisition is ever raised. The server runs Scan on a timer when
// LOW_STOCK_SCAN_EVERY is set (see RunEvery); cmd/jobs/lowstock runs it once.
package lowstock

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/outbox"
	"iag-warehouse/backend/internal/store"
)

// Scan publishes one below-minimum report (and one desk alert) per low item
// and returns how many items were low. With the event bus off, reports go to
// the outbox instead, to be published once the bus is on.
func Scan(ctx context.Context, st *store.Store, bus *events.Bus, ob *outbox.Store) (int, error) {
	items, err := st.ListLowStock(ctx)
	if err != nil {
		return 0, fmt.Errorf("low stock scan: %w", err)
	}
	notifyRecipient := events.DefaultNotifyRecipient()

	for _, item := range items {
		data := map[string]any{
			"item_id":  item.ItemID.String(),
			"sku":      item.SKU,
			"qty":      item.Qty,
			"min_qty":  item.MinQty,
			"bin_code": item.BinCode,
			// Procurement turns this event into a restock requisition charged
			// to the using department, so it needs what to buy, how much, and
			// who for — without calling back.
			"name":        item.Name,
			"uom":         item.UOM,
			"max_qty":     item.MaxQty,
			"reorder_qty": item.ReorderQty,
			"department":  item.Department,
		}
		if bus.Enabled() {
			bus.Publish(ctx, events.TypeStockBelowMinimum, data, item.SKU)
			// Raise a user-visible replenishment alert to the warehouse desk.
			if notifyRecipient != "" {
				bus.PublishAlert(ctx, "", notifyRecipient, "warehouse.alert", map[string]string{
					"Title": "Low stock: " + item.SKU,
					"Body":  fmt.Sprintf("SKU %s in bin %s is at %.2f (minimum %.2f) — replenishment needed.", item.SKU, item.BinCode, item.Qty, item.MinQty),
				}, "warehouse-lowstock-"+item.SKU)
			}
		} else if err := ob.Enqueue(ctx, events.TypeStockBelowMinimum, item.SKU, map[string]any{
			"type": events.TypeStockBelowMinimum,
			"data": data,
		}); err != nil {
			log.Printf("low stock: outbox enqueue sku=%s: %v", item.SKU, err)
		}
		log.Printf("low stock: sku=%s qty=%.2f min=%.2f", item.SKU, item.Qty, item.MinQty)
	}
	return len(items), nil
}

// lockKey is the Postgres advisory-lock key that keeps two warehouse replicas
// from scanning at the same moment (and so alerting the desk twice).
const lockKey int64 = 0x5748_4c4f_5753_544b // "WHLOWSTK"

// RunEvery scans once shortly after start and then every `every`, until ctx is
// done. Each scan runs only on the replica that wins a Postgres advisory lock;
// the others skip that round.
func RunEvery(ctx context.Context, pool *pgxpool.Pool, every time.Duration, scan func(context.Context) (int, error)) {
	log.Printf("low stock: scanning every %s", every)
	// A short delay so a rolling deploy's boot isn't slowed and the old
	// replica has gone before the first scan.
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runLocked(ctx, pool, scan)
		timer.Reset(every)
	}
}

func runLocked(ctx context.Context, pool *pgxpool.Pool, scan func(context.Context) (int, error)) {
	scanCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	tx, err := pool.Begin(scanCtx)
	if err != nil {
		log.Printf("low stock: begin: %v", err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var got bool
	if err := tx.QueryRow(scanCtx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey).Scan(&got); err != nil {
		log.Printf("low stock: lock: %v", err)
		return
	}
	if !got {
		log.Printf("low stock: another replica is scanning; skipped")
		return
	}
	n, err := scan(scanCtx)
	if err != nil {
		log.Printf("low stock: %v", err)
		return
	}
	log.Printf("low stock scan complete: %d items", n)
}
