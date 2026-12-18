-- 043: separate stock per department (decision D2).
--
-- Until now one stock position was (item, bin, lot, serial), shared by every
-- department. From here a position is (item, bin, lot, serial, department):
-- two departments holding the same item in the same bin hold two separate
-- quantities, and taking another department's stock needs a department
-- transfer.
--
-- Department values are plain text department names, the same values as
-- wh_items.department (migration 040). '' means "General (no department)":
-- stock any department may fall back on when its own runs out.
--
-- Backfill rule: every existing stock line, and every existing document line
-- that names an item, takes TRIM(wh_items.department) of its item. So an item
-- with no department keeps all its stock in General, exactly as before, and an
-- item with a department finds all of today's stock under that department.
-- docs/planning/warehouse_department_split_preview.sql shows the split before
-- this runs.
--
-- History in wh_movements is NOT backfilled: a movement posted before this
-- migration keeps department '' because no department was recorded when it
-- happened.
--
-- Safe to run twice. Each column is added, and its table backfilled, only when
-- the column is missing; a second run finds every column present and changes
-- nothing. Unique keys and the movement_type CHECK are found through
-- pg_constraint / pg_index scoped to the table (conrelid = '...'::regclass) and
-- matched on their columns, never by name alone, because the database is shared.

-- Stock balances: the position key gains department.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'wh_stock_balances'::regclass AND attname = 'department' AND NOT attisdropped
    ) THEN
        ALTER TABLE wh_stock_balances ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_stock_balances b
        SET department = TRIM(i.department)
        FROM wh_items i
        WHERE i.id = b.item_id
          AND TRIM(i.department) <> '';
    END IF;
END
$$;

-- Replace UNIQUE (item_id, bin_id, lot_key, serial_key) with
-- UNIQUE (item_id, bin_id, lot_key, serial_key, department). The backfill sets
-- department from the item alone, so no two rows that were distinct under the
-- old key can collide under the new one.
DO $$
DECLARE
    r RECORD;
    old_cols CONSTANT text[] := ARRAY['bin_id', 'item_id', 'lot_key', 'serial_key'];
    new_cols CONSTANT text[] := ARRAY['bin_id', 'department', 'item_id', 'lot_key', 'serial_key'];
BEGIN
    FOR r IN
        SELECT c.conname
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_stock_balances'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = old_cols
    LOOP
        EXECUTE format('ALTER TABLE wh_stock_balances DROP CONSTRAINT %I', r.conname);
    END LOOP;

    -- A bare unique index on the old columns (not backing a constraint) would
    -- keep enforcing the old key just the same.
    FOR r IN
        SELECT ic.relname
        FROM pg_index ix
        JOIN pg_class ic ON ic.oid = ix.indexrelid
        WHERE ix.indrelid = 'wh_stock_balances'::regclass
          AND ix.indisunique
          AND ix.indexprs IS NULL
          AND ix.indpred IS NULL
          AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = ix.indexrelid)
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(ix.indkey::int2[]) k
               JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k) = old_cols
    LOOP
        EXECUTE format('DROP INDEX %I.%I',
            (SELECT n.nspname FROM pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace
             WHERE t.oid = 'wh_stock_balances'::regclass),
            r.relname);
    END LOOP;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_stock_balances'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = new_cols
    ) THEN
        ALTER TABLE wh_stock_balances
            ADD CONSTRAINT wh_stock_balances_item_bin_lot_serial_dept_key
            UNIQUE (item_id, bin_id, lot_key, serial_key, department);
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS wh_stock_balances_item_dept_idx ON wh_stock_balances (item_id, department);

-- Movements record which department's stock moved, and for a department
-- transfer (or a bin transfer that changes department) where it went.
ALTER TABLE wh_movements ADD COLUMN IF NOT EXISTS department TEXT NOT NULL DEFAULT '';

ALTER TABLE wh_movements ADD COLUMN IF NOT EXISTS to_department TEXT NOT NULL DEFAULT '';

-- movement_type gains department_transfer. The loop drops every CHECK on
-- wh_movements that constrains movement_type (on a re-run, the one added
-- below) and adds the wider one. The new list is every type the service
-- writes, a superset of migration 003's list: asset_dispose is in it because
-- asset disposal has always written it. NOT VALID so that a historical row of
-- a type nobody expected cannot fail the deploy; new rows are still checked.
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
            'pick', 'department_transfer'
        )) NOT VALID;
END
$$;

CREATE INDEX IF NOT EXISTS wh_movements_dept_transfer_idx
    ON wh_movements (occurred_at DESC) WHERE movement_type = 'department_transfer';

-- Document lines carry the department whose stock they move. Backfilled from
-- the item so a draft created before this migration still finds its stock
-- when it is posted, and an open pick or replenishment task still releases the
-- reservation it made.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_receipt_lines'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_receipt_lines ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_receipt_lines l SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = l.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_issue_lines'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_issue_lines ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_issue_lines l SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = l.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_transfer_lines'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_transfer_lines ADD COLUMN department TEXT NOT NULL DEFAULT '';
        ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS to_department TEXT NOT NULL DEFAULT '';
        UPDATE wh_transfer_lines l SET department = TRIM(i.department), to_department = TRIM(i.department)
        FROM wh_items i WHERE i.id = l.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_adjustments'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_adjustments ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_adjustments a SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = a.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_pick_lines'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_pick_lines ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_pick_lines l SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = l.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_replen_tasks'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_replen_tasks ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_replen_tasks t SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = t.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_count_lines'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_count_lines ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_count_lines l SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = l.item_id AND TRIM(i.department) <> '';
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'wh_hu_contents'::regclass AND attname = 'department' AND NOT attisdropped) THEN
        ALTER TABLE wh_hu_contents ADD COLUMN department TEXT NOT NULL DEFAULT '';
        UPDATE wh_hu_contents c SET department = TRIM(i.department)
        FROM wh_items i WHERE i.id = c.item_id AND TRIM(i.department) <> '';
    END IF;
END
$$;

-- A pick request line that needs its department's stock and General becomes
-- two pick lines; request_line (1-based position in the request) lets the
-- caller match them back. Null for lines created before this migration.
ALTER TABLE wh_pick_lines ADD COLUMN IF NOT EXISTS request_line INTEGER;

-- Belt and braces: to_department is added with department above, but make
-- sure it exists even where department was already present.
ALTER TABLE wh_transfer_lines ADD COLUMN IF NOT EXISTS to_department TEXT NOT NULL DEFAULT '';

-- Count lines: one line per position, so the key gains department too.
DO $$
DECLARE
    r RECORD;
    old_cols CONSTANT text[] := ARRAY['bin_id', 'count_task_id', 'item_id', 'lot_key', 'serial_key'];
    new_cols CONSTANT text[] := ARRAY['bin_id', 'count_task_id', 'department', 'item_id', 'lot_key', 'serial_key'];
BEGIN
    FOR r IN
        SELECT c.conname
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_count_lines'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = old_cols
    LOOP
        EXECUTE format('ALTER TABLE wh_count_lines DROP CONSTRAINT %I', r.conname);
    END LOOP;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_count_lines'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = new_cols
    ) THEN
        ALTER TABLE wh_count_lines
            ADD CONSTRAINT wh_count_lines_task_position_dept_key
            UNIQUE (count_task_id, item_id, bin_id, lot_key, serial_key, department);
    END IF;
END
$$;

-- Handling-unit contents name the balance they sit on, so they key on
-- department too.
DO $$
DECLARE
    r RECORD;
    old_cols CONSTANT text[] := ARRAY['hu_id', 'item_id', 'lot_key', 'serial_key'];
    new_cols CONSTANT text[] := ARRAY['department', 'hu_id', 'item_id', 'lot_key', 'serial_key'];
BEGIN
    FOR r IN
        SELECT c.conname
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_hu_contents'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = old_cols
    LOOP
        EXECUTE format('ALTER TABLE wh_hu_contents DROP CONSTRAINT %I', r.conname);
    END LOOP;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        WHERE c.conrelid = 'wh_hu_contents'::regclass
          AND c.contype = 'u'
          AND (SELECT array_agg(a.attname::text ORDER BY a.attname::text)
               FROM unnest(c.conkey) k
               JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k) = new_cols
    ) THEN
        ALTER TABLE wh_hu_contents
            ADD CONSTRAINT wh_hu_contents_hu_item_lot_serial_dept_key
            UNIQUE (hu_id, item_id, lot_key, serial_key, department);
    END IF;
END
$$;
