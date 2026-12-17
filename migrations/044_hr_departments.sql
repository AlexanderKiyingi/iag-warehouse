-- 044: departments are HR's (inventory plan A1, decision G2).
--
-- HR (iag-erp, erp_departments) owns the list of departments. Warehouse keeps
-- a local copy here so a stock write can check a department without calling
-- HR, and so stock keeps moving while HR is down. The copy is filled by HR's
-- erp.department.* events and by a catch-up pull of HR's full list at boot and
-- every hour. A department HR stops listing is marked inactive, never deleted:
-- stock and history still name it.
--
-- From here every department column the warehouse writes (wh_items,
-- wh_stock_balances, the document lines, wh_movements, wh_stock_thresholds)
-- stores the HR department CODE. '' is still General (no department).
-- Existing free-text values (043's backfill copied wh_items.department as
-- typed) are moved onto codes by POST /api/v1/admin/departments/remap, run by
-- an admin once the copy is filled: HR codes are not known when this runs.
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
