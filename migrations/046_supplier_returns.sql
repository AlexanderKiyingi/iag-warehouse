-- Goods sent back to a supplier (procurement.return.posted). One row per
-- return, keyed on procurement's return id so a redelivery changes nothing.
--   applied  - everything asked for was taken out
--   short    - some could not be (already used, moved or reserved): a person decides
--   waiting  - the receipt for this goods receipt has not arrived yet
--   resolved - a person has dealt with the shortfall
CREATE TABLE IF NOT EXISTS wh_supplier_returns (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    return_ref   TEXT NOT NULL UNIQUE,
    return_no    TEXT NOT NULL DEFAULT '',
    grn_id       TEXT NOT NULL DEFAULT '',
    po_id        TEXT NOT NULL DEFAULT '',
    receipt_id   UUID REFERENCES wh_receipts(id),
    status       TEXT NOT NULL DEFAULT 'waiting' CHECK (status IN ('applied', 'short', 'waiting', 'resolved')),
    notes        TEXT NOT NULL DEFAULT '',
    resolved_by  TEXT NOT NULL DEFAULT '',
    resolved_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_wh_supplier_returns_grn ON wh_supplier_returns (grn_id);
CREATE INDEX IF NOT EXISTS idx_wh_supplier_returns_open ON wh_supplier_returns (status) WHERE status IN ('short', 'waiting');

CREATE TABLE IF NOT EXISTS wh_supplier_return_lines (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    return_id     UUID NOT NULL REFERENCES wh_supplier_returns(id) ON DELETE CASCADE,
    item_id       UUID REFERENCES wh_items(id),
    sku           TEXT NOT NULL DEFAULT '',
    uom           TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL DEFAULT '',
    qty_requested NUMERIC(18, 3) NOT NULL,
    qty_removed   NUMERIC(18, 3) NOT NULL DEFAULT 0,
    qty_short     NUMERIC(18, 3) NOT NULL DEFAULT 0,
    note          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_wh_supplier_return_lines_return ON wh_supplier_return_lines (return_id);
