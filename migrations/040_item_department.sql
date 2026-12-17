-- 040: the department that uses an item.
--
-- Procurement turns warehouse.stock.below_minimum into a restock requisition
-- charged to the department that uses the item. Items carried no department,
-- so the low-stock job had nothing to charge it to. Empty means "not set": the
-- job then falls back to whichever department drew the most of the item in the
-- last 90 days of posted issues.
ALTER TABLE wh_items ADD COLUMN IF NOT EXISTS department TEXT NOT NULL DEFAULT '';

-- Some items were created with the department tucked into attrs (the 002 seed
-- did this for diesel). Lift it into the column so it is not lost.
UPDATE wh_items
SET department = TRIM(attrs->>'department')
WHERE department = ''
  AND COALESCE(TRIM(attrs->>'department'), '') <> '';
