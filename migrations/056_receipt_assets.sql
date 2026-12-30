-- 056: a machine received on a purchase order becomes a tagged asset.
--
-- A stock category can be marked as fixed assets, with the least a unit must
-- cost to count as one. While RECEIPTS_CREATE_ASSETS is on, posting a goods
-- receipt for such an item asks for a tag per unit and makes assets instead of
-- loose stock, and tells Finance what each one cost.
--
-- Finance has to take that cost out of the account the goods receipt was booked
-- to, so the receipt now keeps what procurement said about it: the event it came
-- from, its currency, and per line whether the value went to stock.
--
-- Every column has a default, no category is marked, and every statement is
-- safe to run twice.

ALTER TABLE wh_stock_categories
    ADD COLUMN IF NOT EXISTS fixed_asset BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS fixed_asset_min_cost NUMERIC(18, 2) NOT NULL DEFAULT 0;

ALTER TABLE wh_receipts
    ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS grn_event_id TEXT NOT NULL DEFAULT '';

-- NULL: procurement did not say, so the line is received as stock as before.
ALTER TABLE wh_receipt_lines
    ADD COLUMN IF NOT EXISTS grn_stockable BOOLEAN NULL;

ALTER TABLE wh_assets
    ADD COLUMN IF NOT EXISTS receipt_line_id UUID NULL REFERENCES wh_receipt_lines(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS wh_assets_receipt_line_idx ON wh_assets (receipt_line_id) WHERE receipt_line_id IS NOT NULL;
