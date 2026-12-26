-- Low stock by site (store-owned stock).
--
--   * wh_facilities.department: the HR department that owns the site, as an HR
--     department code (or the stored text before the department switch, like
--     every other department column). '' = a central store site: its stock is
--     the central pool low stock has always measured.
--   * wh_stock_thresholds.facility_id: a threshold for one site. NULL = the
--     central pool, exactly as before. A site threshold counts only while the
--     site has a department.
--
-- Both are additive and default to today's behaviour, so nothing changes until
-- a site is given a department. Re-runnable.

ALTER TABLE wh_facilities
    ADD COLUMN IF NOT EXISTS department TEXT NOT NULL DEFAULT '';

ALTER TABLE wh_stock_thresholds
    ADD COLUMN IF NOT EXISTS facility_id UUID REFERENCES wh_facilities(id);

CREATE INDEX IF NOT EXISTS wh_stock_thresholds_facility_idx
    ON wh_stock_thresholds (facility_id) WHERE facility_id IS NOT NULL;
