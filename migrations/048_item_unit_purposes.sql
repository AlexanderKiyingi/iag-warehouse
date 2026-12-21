-- 048: purposes and issue/production defaults for item units.
--
-- Finance owns the item unit setup now (units of measure plan, phase 1): each
-- unit of an item says which purposes it may be used for (purchase, sales,
-- issue, production; none listed = all) and which purposes it is the default
-- for. wh_item_uoms already had purchase and sales defaults; this adds the
-- other two defaults and the purposes list. Additive only: existing rows get
-- no purposes (= usable everywhere) and no new defaults, which is what they
-- meant before.

ALTER TABLE wh_item_uoms ADD COLUMN IF NOT EXISTS is_issue_default BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE wh_item_uoms ADD COLUMN IF NOT EXISTS is_production_default BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE wh_item_uoms ADD COLUMN IF NOT EXISTS purposes TEXT[] NOT NULL DEFAULT '{}';

CREATE UNIQUE INDEX IF NOT EXISTS wh_item_uoms_issue_default_uniq
    ON wh_item_uoms (item_id) WHERE is_issue_default;

CREATE UNIQUE INDEX IF NOT EXISTS wh_item_uoms_production_default_uniq
    ON wh_item_uoms (item_id) WHERE is_production_default;
