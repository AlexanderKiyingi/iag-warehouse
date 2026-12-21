-- 050: units on stock transfers and adjustments / write-offs / cycle counts
-- (units of measure plan §4). Same shape as 018's receipt and issue lines:
-- qty stays in the item's base unit; entered_qty / entered_uom / uom_factor keep
-- what the operator typed and what converted it. Additive only.

ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS uom TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS entered_qty NUMERIC(18, 3) NOT NULL DEFAULT 0;
ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS entered_uom TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS uom_factor NUMERIC(18, 6) NOT NULL DEFAULT 1;

UPDATE wh_transfer_lines l
   SET uom = i.uom, entered_qty = l.qty, entered_uom = i.uom
  FROM wh_items i
 WHERE i.id = l.item_id AND l.entered_uom = '';

-- An adjustment records a before/after pair; the entered figure is whichever
-- of qty_after or qty_delta the operator typed, in the unit they typed it.
-- NULL entered_qty = recorded before units, or sent in the base unit.
ALTER TABLE wh_adjustments ADD COLUMN IF NOT EXISTS entered_qty NUMERIC(18, 3);
ALTER TABLE wh_adjustments ADD COLUMN IF NOT EXISTS entered_uom TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_adjustments ADD COLUMN IF NOT EXISTS uom_factor NUMERIC(18, 6) NOT NULL DEFAULT 1;
