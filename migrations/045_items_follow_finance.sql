-- 045: Warehouse items follow finance's stock item master.
--
-- Finance owns every stock item from 2026-12-18 (user decision): code, name,
-- unit, class, category and whether it is in use. With ITEMS_FOLLOW_FINANCE
-- on, the consumer applies finance.stock_item.* to wh_items and records
-- finance's id here, so a later rename in finance still finds the row.
-- Warehouse keeps tracking, min/max, department, bins and its handling holds.
--
-- TEXT, not UUID: it is another service's id, read from an event, and is only
-- ever compared. One warehouse item per finance item.
--
-- Safe to run twice.

ALTER TABLE wh_items ADD COLUMN IF NOT EXISTS finance_item_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS wh_items_finance_item_id_unique
    ON wh_items (finance_item_id)
 WHERE finance_item_id IS NOT NULL;
