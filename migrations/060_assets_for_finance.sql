-- 060: assets people add themselves, for Finance to claim.
--
-- An asset could only be a tag on a stock item, so a generator, a laptop or a
-- press that never was stock could not be written down here. An asset can now
-- stand on its own, with what is known about it, and Finance says which fixed
-- asset it is: it registers it, links it to one it already has, or says it is
-- not a fixed asset.
--
-- Assets made by a goods receipt are in Finance already (migration 056), under
-- the same tag. Every other asset starts out waiting.
--
-- Safe to run twice.

ALTER TABLE wh_assets ALTER COLUMN item_id DROP NOT NULL;

ALTER TABLE wh_assets
    ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS category TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS maker TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS model TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS supplier TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS place TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS notes TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS bought_on DATE,
    ADD COLUMN IF NOT EXISTS cost NUMERIC(18, 2),
    ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS added_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS finance_state TEXT NOT NULL DEFAULT 'waiting',
    ADD COLUMN IF NOT EXISTS finance_asset_ref TEXT,
    ADD COLUMN IF NOT EXISTS finance_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS finance_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS finance_reason TEXT NOT NULL DEFAULT '';

UPDATE wh_assets SET finance_state = 'claimed', finance_asset_ref = asset_tag, finance_at = created_at
WHERE receipt_line_id IS NOT NULL AND finance_state = 'waiting';

ALTER TABLE wh_assets DROP CONSTRAINT IF EXISTS wh_assets_named;
ALTER TABLE wh_assets ADD CONSTRAINT wh_assets_named CHECK (item_id IS NOT NULL OR name <> '');
ALTER TABLE wh_assets DROP CONSTRAINT IF EXISTS wh_assets_finance_state;
ALTER TABLE wh_assets ADD CONSTRAINT wh_assets_finance_state CHECK (
    finance_state IN ('waiting', 'claimed', 'not_asset') AND (finance_state = 'claimed') = (finance_asset_ref IS NOT NULL));

-- One fixed asset is one asset here.
CREATE UNIQUE INDEX IF NOT EXISTS wh_assets_finance_ref_idx ON wh_assets (finance_asset_ref) WHERE finance_asset_ref IS NOT NULL;
