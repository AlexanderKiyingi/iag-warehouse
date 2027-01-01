-- 061: landed costs on goods already received, and deliveries in other currencies.
--
-- Freight, duty and other costs of bringing goods in arrive after the goods do.
-- Procurement shares them over the delivery's lines and tells us the share of
-- each. We add it to the item's average cost for what is still here; the part
-- for units already used is an expense. Finance books exactly these figures, so
-- its stock account and ours cannot drift apart.
--
-- fx_rate_to_base is what procurement says one unit of the receipt's currency is
-- worth. NULL: it did not say.
--
-- Safe to run twice.

ALTER TABLE wh_receipts ADD COLUMN IF NOT EXISTS fx_rate_to_base NUMERIC(18, 8) NULL;

CREATE TABLE IF NOT EXISTS wh_landed_costs (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    landed_cost_ref  TEXT NOT NULL,
    landed_cost_no   TEXT NOT NULL DEFAULT '',
    grn_id           TEXT NOT NULL,
    currency         TEXT NOT NULL DEFAULT '',
    -- waiting: its receipt is not posted yet.
    status           TEXT NOT NULL DEFAULT 'waiting'
                     CHECK (status IN ('waiting', 'applied', 'not_applied', 'cancelled', 'reversed')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (landed_cost_ref, grn_id)
);
CREATE INDEX IF NOT EXISTS wh_landed_costs_waiting_idx ON wh_landed_costs (grn_id) WHERE status = 'waiting';

CREATE TABLE IF NOT EXISTS wh_landed_cost_lines (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    landed_cost_id  UUID NOT NULL REFERENCES wh_landed_costs(id) ON DELETE CASCADE,
    sku             TEXT NOT NULL,
    item_id         UUID NULL REFERENCES wh_items(id) ON DELETE SET NULL,
    amount          NUMERIC(18, 2) NOT NULL CHECK (amount > 0),
    -- What became of the amount: on stock still here, on units already gone, or
    -- nowhere, with the reason in note.
    stock_amount    NUMERIC(18, 2) NOT NULL DEFAULT 0,
    used_amount     NUMERIC(18, 2) NOT NULL DEFAULT 0,
    covered_qty     NUMERIC(18, 6) NOT NULL DEFAULT 0,
    note            TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS wh_landed_cost_lines_parent_idx ON wh_landed_cost_lines (landed_cost_id);
