-- 044: departments are HR's (inventory plan A1, decision G2).
--
-- HR (iag-erp, erp_departments) owns the list of departments. Warehouse keeps
-- a local copy here so a stock write can check a department without calling
-- HR, and so stock keeps moving while HR is down. The copy is filled by HR's
-- erp.department.* events and by a catch-up pull of HR's full list at boot and
-- every hour. A department HR stops listing is marked inactive, never deleted:
-- stock and history still name it.
--
-- Department columns (wh_items, wh_stock_balances, the document lines,
-- wh_movements, wh_stock_thresholds) move onto the HR department CODE in two
-- steps. Existing free-text values (043's backfill copied wh_items.department
-- as typed) are moved onto codes by POST /api/v1/admin/departments/remap, run
-- by an admin once the copy is filled: HR codes are not known when this runs.
-- Until that remap finishes (wh_department_settings.hr_codes_enforced, below)
-- values are used and written exactly as typed, so nothing changes for live
-- operations; from then on writes store codes. '' is still General.
--
-- Safe to run twice: everything is IF NOT EXISTS / CREATE OR REPLACE.

CREATE TABLE IF NOT EXISTS wh_departments (
    code        TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    active      BOOLEAN NOT NULL DEFAULT true,
    parent_code TEXT NOT NULL DEFAULT '',
    -- HR's own updated_at for the record, when it sent one. An event older
    -- than the stored row does not overwrite it.
    updated_at  TIMESTAMPTZ,
    -- When this copy last heard about the department (event or pull).
    synced_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS wh_departments_lower_name_idx ON wh_departments (LOWER(name));

-- wh_department_code maps a stored department value onto an HR code for
-- reads that compare departments written at different times (low stock
-- matches thresholds and issue history against balances). Exact code first
-- (case-insensitive), then an exact name (case-insensitive), active rows
-- first; a value matching nothing comes back trimmed and unchanged, so a
-- legacy value still matches itself.
CREATE OR REPLACE FUNCTION wh_department_code(raw TEXT) RETURNS TEXT AS $$
    SELECT CASE
        WHEN raw IS NULL OR TRIM(raw) = '' THEN ''
        ELSE COALESCE(
            (SELECT d.code FROM wh_departments d
             WHERE d.code = UPPER(TRIM(raw)) OR LOWER(d.name) = LOWER(TRIM(raw))
             ORDER BY (d.code = UPPER(TRIM(raw))) DESC, d.active DESC, d.code
             LIMIT 1),
            TRIM(raw))
    END
$$ LANGUAGE sql STABLE;

-- The switch to HR codes (review of PR #12). Until an admin finishes the
-- remap, every department is used exactly as stored (trimmed): the item's
-- "Maintenance" still finds the "Maintenance" stock 043 backfilled, and no
-- write is refused for naming a department HR does not list. The remap apply
-- turns hr_codes_enforced on, in the same transaction, once it leaves nothing
-- unmatched or held back; POST /api/v1/admin/departments/enforce sets or
-- clears it by hand. While it is on, a department a write ADDS stock to must
-- be an active HR department; one stock is taken FROM may also be an inactive
-- one, or a leftover value some stock is still kept under.
CREATE TABLE IF NOT EXISTS wh_department_settings (
    id                BOOLEAN PRIMARY KEY DEFAULT true CHECK (id),
    hr_codes_enforced BOOLEAN NOT NULL DEFAULT false,
    changed_at        TIMESTAMPTZ,
    changed_by        TEXT NOT NULL DEFAULT '',
    note              TEXT NOT NULL DEFAULT ''
);

INSERT INTO wh_department_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING;

-- wh_department_key is the stock pool a stored department value belongs to,
-- the same way the service resolves it on a write: as stored (trimmed) before
-- the switch, wh_department_code after it. "General" (any case) is ''. Low
-- stock compares items, thresholds and issue history through it, so it
-- agrees with what an issue would draw.
CREATE OR REPLACE FUNCTION wh_department_key(raw TEXT) RETURNS TEXT AS $$
    SELECT CASE
        WHEN raw IS NULL OR TRIM(raw) = '' OR LOWER(TRIM(raw)) = 'general' THEN ''
        WHEN COALESCE((SELECT s.hr_codes_enforced FROM wh_department_settings s WHERE s.id), false)
            THEN wh_department_code(raw)
        ELSE TRIM(raw)
    END
$$ LANGUAGE sql STABLE;
