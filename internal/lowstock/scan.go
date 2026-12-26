// Package lowstock reports items whose on-hand stock has fallen below their
// minimum. Each report is a warehouse.stock.below_minimum event, which
// procurement turns into a restock requisition charged to the item's using
// department (it raises at most one per SKU and department while one is
// open), plus a "Low stock" alert to the stores desk. An item is low when its
// free stock summed over every bin (see store.ListLowStock) is under its
// minimum.
//
// Nothing else in the warehouse emits that event, so unless a scan runs no
// restock requisition is ever raised. The server runs Scan on the interval set
// in the Inventory app's Settings, or LOW_STOCK_SCAN_EVERY when Settings has
// none (see Run); cmd/jobs/lowstock runs it once (see RunOnce), through the
// same lock and run record.
package lowstock

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/outbox"
	"iag-warehouse/backend/internal/store"
)

// Scan publishes one below-minimum report (and one desk alert) per low item
// and returns how many items were low. With the event bus off, reports go to
// the outbox instead, to be published once the bus is on.
//
// It returns an error only when the low items cannot be listed, which is
// before anything is published; runIfDue relies on that.
func Scan(ctx context.Context, st *store.Store, bus *events.Bus, ob *outbox.Store) (int, error) {
	items, err := st.ListLowStock(ctx)
	if err != nil {
		return 0, fmt.Errorf("low stock scan: %w", err)
	}
	notifyRecipient := events.DefaultNotifyRecipient()

	for _, item := range items {
		data := EventData(item)
		if bus.Enabled() {
			bus.Publish(ctx, events.TypeStockBelowMinimum, data, item.SKU)
			// Raise a user-visible replenishment alert to the warehouse desk.
			if notifyRecipient != "" {
				bus.PublishAlert(ctx, "", notifyRecipient, "warehouse.alert", map[string]string{
					"Title": "Low stock: " + item.SKU,
					"Body":  AlertBody(item),
				}, AlertDedupeKey(item))
			}
		} else if err := ob.Enqueue(ctx, events.TypeStockBelowMinimum, item.SKU, map[string]any{
			"type": events.TypeStockBelowMinimum,
			"data": data,
		}); err != nil {
			log.Printf("low stock: outbox enqueue sku=%s: %v", item.SKU, err)
		}
		log.Printf("low stock: sku=%s stock_department=%q qty=%.2f min=%.2f", item.SKU, item.StockDepartment, item.Qty, item.MinQty)
	}
	return len(items), nil
}

// EventData is the warehouse.stock.below_minimum payload for one low item.
func EventData(item store.LowStockItem) map[string]any {
	data := map[string]any{
		"item_id": item.ItemID.String(),
		"sku":     item.SKU,
		// qty is the item's free stock summed over every bin.
		"qty":     item.Qty,
		"min_qty": item.MinQty,
		// The bin holding the most of the item ("" when it has none). Only
		// for people to look in; the check is on the item's total.
		"bin_code": item.BinCode,
		// Procurement turns this event into a restock requisition charged
		// to the using department, so it needs what to buy, how much, and
		// who for — without calling back.
		"name":            item.Name,
		"uom":             item.UOM,
		"reorder_qty":     item.ReorderQty,
		"department":      item.Department, // HR department code; '' = General
		"department_name": item.DepartmentName,
		// The department whose stock pool is low ("" = General). Procurement
		// dedupes restocks on it when present.
		"stock_department":      item.StockDepartment,
		"stock_department_name": item.StockDepartmentName,
		// The department-owned site this report is for; all "" for the
		// central pool (sites with no department).
		"facility_code":       item.FacilityCode,
		"facility_name":       item.FacilityName,
		"facility_department": item.FacilityDepartment,
	}
	// No maximum set: leave max_qty out rather than send a 0 that reads as
	// "keep none".
	if item.MaxQty != nil {
		data["max_qty"] = *item.MaxQty
	}
	return data
}

// AlertBody is the stores-desk alert text for one low item.
func AlertBody(item store.LowStockItem) string {
	pool := "General stock"
	if item.StockDepartment != "" {
		pool = item.StockDepartment + " stock"
	}
	if item.FacilityCode != "" {
		pool = fmt.Sprintf("%s at %s", pool, item.FacilityCode)
	}
	where := ""
	if item.BinCode != "" {
		where = fmt.Sprintf(" Most of it is in bin %s.", item.BinCode)
	}
	return fmt.Sprintf("SKU %s (%s) is at %.2f across all bins (minimum %.2f) — replenishment needed.%s",
		item.SKU, pool, item.Qty, item.MinQty, where)
}

// AlertDedupeKey keeps one open desk alert per SKU, stock department and (for
// a department-owned site) site. The
// General pool keeps the key alerts had before departments were added, so the
// change raises no duplicate.
func AlertDedupeKey(item store.LowStockItem) string {
	key := "warehouse-lowstock-" + item.SKU
	if dept := strings.ToLower(strings.TrimSpace(item.StockDepartment)); dept != "" {
		key += "-dept-" + dept
	}
	// A department site is its own alert; the central pool keeps the old key.
	if site := strings.ToLower(strings.TrimSpace(item.FacilityCode)); site != "" {
		key += "-site-" + site
	}
	return key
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

// MinGap is the least time between two scans started by cmd/jobs/lowstock:
// each scan alerts the stores desk, and LOW_STOCK_SCAN_EVERY may not be under
// an hour either.
const MinGap = time.Hour

// runIfDue returns whether it scanned.
func runIfDue(ctx context.Context, pool *pgxpool.Pool, envDefault time.Duration, now time.Time, scan func(context.Context) (int, error)) bool {
	ran, _, err := claimAndScan(ctx, pool, now, func(everyHours *int, lastRun *time.Time) bool {
		return Due(Interval(everyHours, envDefault), lastRun, now)
	}, scan)
	if err != nil {
		log.Printf("low stock: %v", err)
	}
	return ran
}

// RunOnce is cmd/jobs/lowstock: it scans now whatever the interval says, but
// through the same lock and run record as the server, so it never scans
// alongside a replica and the server's next scan counts from it. It does
// nothing (ran false) when another scan started less than MinGap ago.
func RunOnce(ctx context.Context, pool *pgxpool.Pool, now time.Time, scan func(context.Context) (int, error)) (ran bool, items int, err error) {
	return claimAndScan(ctx, pool, now, func(_ *int, lastRun *time.Time) bool {
		return Due(MinGap, lastRun, now)
	}, scan)
}

// claimAndScan claims the run, then scans.
//
// The claim — under the advisory lock, read the setting, decide whether a scan
// is due, set last_run_at — is committed BEFORE the scan publishes anything.
// Recording the run after publishing meant a failed commit left the run
// unrecorded with the events already out, so the next round sent them all
// again. Now a failed claim publishes nothing, and once the claim is committed
// every other replica (and the job) reads last_run_at = now and stands down,
// so the lock only has to cover the claim, not the scan.
//
// If the scan fails it has published nothing (Scan errors only when it cannot
// list the low items), so the claim is handed back — last_run_at restored —
// and the next round tries again.
func claimAndScan(ctx context.Context, pool *pgxpool.Pool, now time.Time, due func(everyHours *int, lastRun *time.Time) bool, scan func(context.Context) (int, error)) (bool, int, error) {
	// Postgres keeps microseconds; the hand-back and item count match the
	// claim on last_run_at = now, so now must round-trip exactly.
	now = now.Truncate(time.Microsecond)
	scanCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	claimed, prevRun, err := claim(scanCtx, pool, now, due)
	if err != nil || !claimed {
		return false, 0, err
	}
	n, err := scan(scanCtx)
	if err != nil {
		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelRelease()
		if _, rerr := pool.Exec(releaseCtx, `
			UPDATE wh_low_stock_scan SET last_run_at = $1 WHERE id AND last_run_at = $2`, prevRun, now); rerr != nil {
			log.Printf("low stock: hand back run claim: %v", rerr)
		}
		return false, 0, err
	}
	// The events are out; this only feeds the count Settings shows.
	if _, err := pool.Exec(scanCtx, `UPDATE wh_low_stock_scan SET last_items = $1 WHERE id AND last_run_at = $2`, n, now); err != nil {
		log.Printf("low stock: record item count: %v", err)
	}
	log.Printf("low stock scan complete: %d items", n)
	return true, n, nil
}

// claim records a run at now if due says one should start, under the advisory
// lock. It returns the previous last_run_at so a failed scan can hand the claim
// back.
func claim(ctx context.Context, pool *pgxpool.Pool, now time.Time, due func(everyHours *int, lastRun *time.Time) bool) (bool, *time.Time, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var got bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey).Scan(&got); err != nil {
		return false, nil, fmt.Errorf("lock: %w", err)
	}
	if !got {
		return false, nil, nil // another replica is checking this round
	}
	var everyHours *int
	var lastRun *time.Time
	if err := tx.QueryRow(ctx, `SELECT every_hours, last_run_at FROM wh_low_stock_scan WHERE id`).Scan(&everyHours, &lastRun); err != nil {
		return false, nil, fmt.Errorf("read setting: %w", err)
	}
	if !due(everyHours, lastRun) {
		return false, nil, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE wh_low_stock_scan SET last_run_at = $1 WHERE id`, now); err != nil {
		return false, nil, fmt.Errorf("record run: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, nil, fmt.Errorf("commit run claim: %w", err)
	}
	return true, lastRun, nil
}
