-- 047: who holds a checked-out asset, and where it came from.
--
-- A check-out cleared the asset's bin and wrote the custodian only into the
-- movement's attrs, so "who has laptop LT-014?" meant reading movements, and
-- nothing stopped the same asset being checked out twice. HR now issues
-- assets to people from this register (iag-erp staff items), so custody is
-- kept on the asset itself: who, which department, since when, and the bin it
-- left, which is where a return goes back to.
--
-- Safe to run twice.

ALTER TABLE wh_assets ADD COLUMN IF NOT EXISTS custodian TEXT NOT NULL DEFAULT '';
-- The holder's employee number when HR issued it; '' for a custodian typed by hand.
ALTER TABLE wh_assets ADD COLUMN IF NOT EXISTS custodian_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_assets ADD COLUMN IF NOT EXISTS custodian_department TEXT NOT NULL DEFAULT '';
ALTER TABLE wh_assets ADD COLUMN IF NOT EXISTS checked_out_at TIMESTAMPTZ;
ALTER TABLE wh_assets ADD COLUMN IF NOT EXISTS checked_out_from_bin_id UUID REFERENCES wh_bins (id);

-- Assets out today: their latest asset movement is a check-out. Take the
-- custodian, department, time and bin from it.
UPDATE wh_assets a
SET custodian = COALESCE(m.attrs->>'custodian', ''),
    custodian_department = COALESCE(m.attrs->>'to_department', ''),
    checked_out_at = m.occurred_at,
    checked_out_from_bin_id = m.from_bin_id
FROM (
    SELECT DISTINCT ON (ref_id) ref_id, movement_type, attrs, occurred_at, from_bin_id
    FROM wh_movements
    WHERE ref_type = 'asset' AND movement_type IN ('asset_checkin', 'asset_checkout')
    ORDER BY ref_id, occurred_at DESC, created_at DESC
) m
WHERE m.ref_id = a.id
  AND m.movement_type = 'asset_checkout'
  AND a.checked_out_at IS NULL
  AND a.current_bin_id IS NULL
  AND a.disposed_at IS NULL;

CREATE INDEX IF NOT EXISTS wh_assets_custodian_ref_idx ON wh_assets (custodian_ref) WHERE custodian_ref <> '';
