-- 049: base unit changes followed from Finance (units of measure plan, §5).
--
-- When Finance changes an active item's base unit it publishes
-- finance.stock_item.base_unit_changed with a change_id. Warehouse rescales the
-- item's quantities and per-unit costs in one transaction and records the
-- change here; the change_id primary key makes a replay a no-op. Additive only.

CREATE TABLE IF NOT EXISTS wh_base_unit_changes (
    change_id    TEXT PRIMARY KEY,
    item_id      UUID NOT NULL REFERENCES wh_items(id),
    old_uom      TEXT NOT NULL,
    new_uom      TEXT NOT NULL,
    old_per_new  NUMERIC(24, 8) NOT NULL,
    qty_factor   NUMERIC(24, 12) NOT NULL,
    outcome      TEXT NOT NULL DEFAULT 'applied',
    reason       TEXT NOT NULL DEFAULT '',
    changed_by   TEXT NOT NULL DEFAULT '',
    changed_at   TIMESTAMPTZ,
    applied_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS wh_base_unit_changes_item_idx ON wh_base_unit_changes (item_id, applied_at DESC);

-- The movement log gets a base_unit_change entry (quantity 0; the change is in
-- attrs). Same widening as 043: drop every CHECK on movement_type, add the
-- wider one NOT VALID so no historical row can fail the deploy.
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'wh_movements'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) ILIKE '%movement_type%'
    LOOP
        EXECUTE format('ALTER TABLE wh_movements DROP CONSTRAINT %I', r.conname);
    END LOOP;

    ALTER TABLE wh_movements
        ADD CONSTRAINT wh_movements_movement_type_check
        CHECK (movement_type IN (
            'receipt', 'issue', 'transfer', 'production_consume', 'production_output',
            'return', 'adjustment', 'asset_checkin', 'asset_checkout', 'asset_dispose',
            'pick', 'department_transfer', 'base_unit_change'
        )) NOT VALID;
END
$$;
