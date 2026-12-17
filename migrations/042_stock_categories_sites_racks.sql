-- 042: stock categories, more site types, racks.
--
-- The warehouse holds stock for every department now, not just coffee: fleet
-- and factory spare parts, construction materials and tools, maintenance tools
-- and other procured assets. Three changes make room for that, all additive:
--
--   * wh_stock_categories: an editable list of stock types. Each one carries
--     the defaults a new item takes (material class, tracking, department).
--     The five material_class values stay underneath for costing and putaway.
--   * wh_facilities.site_type gains general_store, construction_store,
--     fleet_store and maintenance_store.
--   * wh_racks: site -> zone -> rack -> bin. A bin may sit in a rack.
--
-- Every statement is safe to run twice.

CREATE TABLE IF NOT EXISTS wh_stock_categories (
    code           TEXT PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    material_class TEXT NOT NULL CHECK (material_class IN ('raw_material', 'finished_good', 'consumable', 'spare_part', 'equipment')),
    tracking_mode  TEXT NOT NULL CHECK (tracking_mode IN ('bulk', 'lot', 'sku', 'serial')),
    department     TEXT NOT NULL DEFAULT '',
    active         BOOLEAN NOT NULL DEFAULT true,
    sort_order     INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Seeded departments are empty: the user sets them in Inventory Settings from
-- HR's department names. ON CONFLICT DO NOTHING (no target) also skips a seed
-- row whose name someone has since given to another category.
INSERT INTO wh_stock_categories (code, name, material_class, tracking_mode, sort_order) VALUES
    ('PROD-OUT',    'Products from production',                 'finished_good', 'lot',    10),
    ('PROD-RAW',    'Raw materials for production',             'raw_material',  'lot',    20),
    ('CONSTR-MAT',  'Construction materials',                   'raw_material',  'bulk',   30),
    ('FLEET-SPARE', 'Fleet spare parts',                        'spare_part',    'sku',    40),
    ('MAINT-SPARE', 'Factory maintenance spare parts',          'spare_part',    'sku',    50),
    ('CONSTR-TOOL', 'Construction tools',                       'equipment',     'serial', 60),
    ('MAINT-TOOL',  'Maintenance tools (fleet and production)', 'equipment',     'serial', 70),
    ('CONSUMABLE',  'Consumables and packaging',                'consumable',    'bulk',   80),
    ('ASSET',       'Other procured assets',                    'equipment',     'serial', 90)
ON CONFLICT DO NOTHING;

-- ADD COLUMN IF NOT EXISTS skips the REFERENCES clause too when the column is
-- already there, so a second run adds no duplicate foreign key.
ALTER TABLE wh_items
    ADD COLUMN IF NOT EXISTS category_code TEXT NULL
    REFERENCES wh_stock_categories(code) ON UPDATE CASCADE;

CREATE INDEX IF NOT EXISTS wh_items_category_code_idx ON wh_items (category_code);

-- Backfill from the material class. Only items with no category are touched,
-- and only onto a category that exists, so a re-run neither overwrites a
-- category somebody chose nor trips the foreign key.
UPDATE wh_items i
SET category_code = m.code
FROM (VALUES
    ('finished_good', 'PROD-OUT'),
    ('raw_material',  'PROD-RAW'),
    ('consumable',    'CONSUMABLE'),
    ('spare_part',    'MAINT-SPARE'),
    ('equipment',     'ASSET')
) AS m (material_class, code)
JOIN wh_stock_categories c ON c.code = m.code
WHERE i.category_code IS NULL
  AND i.material_class = m.material_class;

-- Site types. The database is shared, so the old CHECK is found by what it
-- constrains on this table (conrelid + definition), never by name alone. The
-- loop drops every site_type CHECK on wh_facilities, which on a re-run is the
-- one added below, and then adds the wider one. The new set is a superset of
-- the old, so every existing row passes.
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'wh_facilities'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) ILIKE '%site_type%'
    LOOP
        EXECUTE format('ALTER TABLE wh_facilities DROP CONSTRAINT %I', r.conname);
    END LOOP;

    ALTER TABLE wh_facilities
        ADD CONSTRAINT wh_facilities_site_type_check
        CHECK (site_type IN (
            'mill', 'fg_warehouse', 'workshop', 'yard',
            'general_store', 'construction_store', 'fleet_store', 'maintenance_store'
        ));
END
$$;

-- Racks sit inside a zone. Codes are unique across the warehouse because
-- zones and bins are looked up by code alone too.
CREATE TABLE IF NOT EXISTS wh_racks (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    zone_id    UUID NOT NULL REFERENCES wh_zones(id),
    code       TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL DEFAULT '',
    status     TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),
    attrs      JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS wh_racks_zone_idx ON wh_racks (zone_id);

ALTER TABLE wh_bins
    ADD COLUMN IF NOT EXISTS rack_id UUID NULL REFERENCES wh_racks(id);

CREATE INDEX IF NOT EXISTS wh_bins_rack_idx ON wh_bins (rack_id);
