-- 051: key stock thresholds and returns by item CODE (wh_items.sku), not by the
-- item's name text (010 stored only a name). The code is stable across renames
-- and across items that share a name, and a base-unit change rescales by it.
--
-- item_code is NULL until it can be established. No foreign key: wh_items.sku
-- is only partially unique (032), so it cannot be a FK target. The name/sku
-- text columns stay, so existing API responses are unchanged.
--
-- Safe to re-run: columns and indexes are IF NOT EXISTS, and the backfill only
-- touches rows whose item_code is still NULL.

ALTER TABLE wh_stock_thresholds ADD COLUMN IF NOT EXISTS item_code TEXT;
ALTER TABLE wh_returns          ADD COLUMN IF NOT EXISTS item_code TEXT;

-- 1. The row's text IS an item code (low-stock already matched thresholds by
--    sku or name, and returns carry a sku column): take it as is, canonical case.
UPDATE wh_stock_thresholds t
   SET item_code = i.sku
  FROM wh_items i
 WHERE t.item_code IS NULL
   AND btrim(i.sku) <> ''
   AND lower(btrim(t.item)) = lower(btrim(i.sku));

UPDATE wh_returns r
   SET item_code = i.sku
  FROM wh_items i
 WHERE r.item_code IS NULL
   AND btrim(i.sku) <> ''
   AND btrim(r.sku) <> ''
   AND lower(btrim(r.sku)) = lower(btrim(i.sku));

-- 2. Otherwise the item name, only when exactly one item carries it.
UPDATE wh_stock_thresholds t
   SET item_code = i.sku
  FROM wh_items i
 WHERE t.item_code IS NULL
   AND btrim(i.sku) <> ''
   AND lower(btrim(t.item)) = lower(btrim(i.name))
   AND (SELECT count(*) FROM wh_items o WHERE lower(btrim(o.name)) = lower(btrim(i.name))) = 1;

UPDATE wh_returns r
   SET item_code = i.sku
  FROM wh_items i
 WHERE r.item_code IS NULL
   AND btrim(i.sku) <> ''
   AND btrim(r.sku) = ''
   AND lower(btrim(r.item)) = lower(btrim(i.name))
   AND (SELECT count(*) FROM wh_items o WHERE lower(btrim(o.name)) = lower(btrim(i.name))) = 1;

CREATE INDEX IF NOT EXISTS wh_stock_thresholds_item_code_idx ON wh_stock_thresholds (lower(item_code)) WHERE item_code IS NOT NULL;
CREATE INDEX IF NOT EXISTS wh_returns_item_code_idx          ON wh_returns (lower(item_code))          WHERE item_code IS NOT NULL;
