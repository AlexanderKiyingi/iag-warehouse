-- 057: receiving machines as assets is switched on in the Inventory app's Settings.
--
-- One row. enabled NULL means "never saved": RECEIPTS_CREATE_ASSETS then
-- applies, so nothing changes on deploy.
CREATE TABLE IF NOT EXISTS wh_received_assets_setting (
    id         BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    enabled    BOOLEAN,
    updated_at TIMESTAMPTZ,
    updated_by TEXT NOT NULL DEFAULT ''
);

INSERT INTO wh_received_assets_setting (id) VALUES (TRUE) ON CONFLICT (id) DO NOTHING;
