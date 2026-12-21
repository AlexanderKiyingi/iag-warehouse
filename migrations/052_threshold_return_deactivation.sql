-- 052: stock thresholds are deactivated and returns are cancelled, never
-- deleted by a normal call (shared records: deactivate, not delete).
--
-- Thresholds already carry a status ('Active' by default, 010) and low stock
-- already ignores any threshold that is not Active (ListLowStock). 'Inactive'
-- is the deactivated state; these columns record who and when.
--
-- Returns are documents in this service: a row is a record of goods handed
-- back. Nothing here posts a stock movement for one (no table links to it),
-- so cancelling needs no reversal. A cancelled return keeps status 'Cancelled'
-- with the reason, who and when.
--
-- Safe to re-run: every column and index is IF NOT EXISTS; the backfill only
-- touches rows that are inactive but have no timestamp yet.

ALTER TABLE wh_stock_thresholds ADD COLUMN IF NOT EXISTS deactivated_at TIMESTAMPTZ;
ALTER TABLE wh_stock_thresholds ADD COLUMN IF NOT EXISTS deactivated_by TEXT NOT NULL DEFAULT '';

ALTER TABLE wh_returns ADD COLUMN IF NOT EXISTS cancel_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_returns ADD COLUMN IF NOT EXISTS cancelled_at  TIMESTAMPTZ;
ALTER TABLE wh_returns ADD COLUMN IF NOT EXISTS cancelled_by  TEXT NOT NULL DEFAULT '';

-- Rows already set to Inactive by hand: stamp when they were last changed.
UPDATE wh_stock_thresholds
   SET deactivated_at = updated_at
 WHERE deactivated_at IS NULL AND lower(btrim(status)) = 'inactive';

CREATE INDEX IF NOT EXISTS wh_stock_thresholds_inactive_idx ON wh_stock_thresholds (updated_at)
    WHERE lower(btrim(status)) = 'inactive';
