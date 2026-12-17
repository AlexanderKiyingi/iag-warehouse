-- 041: how often the low-stock scan runs, set from the Inventory app's Settings.
--
-- One row. every_hours NULL means "not set in Settings": the server then uses
-- LOW_STOCK_SCAN_EVERY from its environment. 0 means off. last_run_at is kept
-- here (not in memory) so a restart or a second replica doesn't scan again
-- before the interval is up, and so Settings can show when it last ran.
CREATE TABLE IF NOT EXISTS wh_low_stock_scan (
    id          BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    every_hours INTEGER CHECK (every_hours IS NULL OR every_hours BETWEEN 0 AND 720),
    last_run_at TIMESTAMPTZ,
    last_items  INTEGER,
    updated_at  TIMESTAMPTZ,
    updated_by  UUID
);

INSERT INTO wh_low_stock_scan (id) VALUES (TRUE) ON CONFLICT (id) DO NOTHING;
