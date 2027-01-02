-- 062: stock routes — the named paths stock takes through a warehouse
-- (receipt, issue, transfer) and the steps on each.
--
-- The Inventory app kept these in the browser, where a saved route was gone on
-- reload. A route is a reference the people who run the warehouse maintain; it
-- is not deleted (something may come to refer to it), it is set inactive.
-- Additive and safe to run twice.

CREATE TABLE IF NOT EXISTS wh_stock_routes (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        TEXT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('receipt', 'issue', 'transfer')),
    steps       TEXT NOT NULL DEFAULT '',
    facility_id UUID REFERENCES wh_facilities(id) ON DELETE SET NULL,
    status      TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive')),
    notes       TEXT NOT NULL DEFAULT '',
    created_by  UUID,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS wh_stock_routes_name_uniq ON wh_stock_routes (lower(name));
