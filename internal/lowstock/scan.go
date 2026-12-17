// Package lowstock reports items whose on-hand stock has fallen below their
// minimum. Each report is a warehouse.stock.below_minimum event, which
// procurement turns into a restock requisition charged to the item's using
// department (it raises at most one per SKU while one is open), plus a
// "Low stock" alert to the stores desk.
//
// Nothing else in the warehouse emits that event, so unless a scan runs no
// restock requisition is ever raised. The server runs Scan on the interval set
// in the Inventory app's Settings, or LOW_STOCK_SCAN_EVERY when Settings has
// none (see Run); cmd/jobs/lowstock runs it once.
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

// tick is how often the server checks whether a scan is due. The interval
// itself (hours) comes from Settings or the env default on every tick, so a
// change in Settings takes effect without a restart.
const tick = 5 * time.Minute

// Run checks every few minutes whether a scan is due and runs it if so, until
// ctx is done. A scan is due when the interval is on (Settings' every_hours,
// else envDefault) and that long has passed since the last scan, which is kept
// in the database so restarts and other replicas see it. Only the replica that
// wins a Postgres advisory lock checks in a given round.
func Run(ctx context.Context, pool *pgxpool.Pool, envDefault time.Duration, scan func(context.Context) (int, error)) {
	// A short delay so a rolling deploy's boot isn't slowed and the old
	// replica has gone before the first check.
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runIfDue(ctx, pool, envDefault, time.Now(), scan)
		timer.Reset(tick)
	}
}

// Interval is the effective scan interval: Settings' every_hours when set,
// otherwise the env default. Zero means off.
func Interval(everyHours *int, envDefault time.Duration) time.Duration {
	if everyHours != nil {
		return time.Duration(*everyHours) * time.Hour
	}
	return envDefault
}

// Due reports whether a scan should run now.
func Due(interval time.Duration, lastRun *time.Time, now time.Time) bool {
	if interval <= 0 {
		return false
	}
	return lastRun == nil || !now.Before(lastRun.Add(interval))
}

// runIfDue returns whether it scanned.
func runIfDue(ctx context.Context, pool *pgxpool.Pool, envDefault time.Duration, now time.Time, scan func(context.Context) (int, error)) bool {
	scanCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	tx, err := pool.Begin(scanCtx)
	if err != nil {
		log.Printf("low stock: begin: %v", err)
		return false
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var got bool
	if err := tx.QueryRow(scanCtx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey).Scan(&got); err != nil {
		log.Printf("low stock: lock: %v", err)
		return false
	}
	if !got {
		return false // another replica is checking this round
	}
	var everyHours *int
	var lastRun *time.Time
	if err := tx.QueryRow(scanCtx, `SELECT every_hours, last_run_at FROM wh_low_stock_scan WHERE id`).Scan(&everyHours, &lastRun); err != nil {
		log.Printf("low stock: read setting: %v", err)
		return false
	}
	if !Due(Interval(everyHours, envDefault), lastRun, now) {
		return false
	}
	n, err := scan(scanCtx)
	if err != nil {
		log.Printf("low stock: %v", err)
		return false
	}
	if _, err := tx.Exec(scanCtx, `UPDATE wh_low_stock_scan SET last_run_at = $1, last_items = $2 WHERE id`, now, n); err != nil {
		log.Printf("low stock: record run: %v", err)
		return true
	}
	if err := tx.Commit(scanCtx); err != nil {
		log.Printf("low stock: commit: %v", err)
	}
	log.Printf("low stock scan complete: %d items", n)
	return true
}
