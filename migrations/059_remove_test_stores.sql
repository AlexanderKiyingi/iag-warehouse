-- One-off: removes the stores and placement rules made while testing in 2026,
-- and the four test documents still standing in those stores: GR-2026-000024
-- (one unit of AGO - PMS that never existed), two draft issues and one draft
-- transfer. The item itself stays. Each removed row is kept in
-- wh_removed_records. Nothing is removed if anything that is not a test record
-- would go with it; the service starts either way.
DO $$
DECLARE
  codes  TEXT[] := ARRAY['QA32025','QACHR4A','QACHR4AB','QADSCIC','QADSCICB','QAED28S','QAED28SB','QAEV2YOB','QAFWLV3','QAFWLV3B','QAGBSUS','QAGBSUSB','QAGQWUT','QAGQWUTB','QAHADAZ','QAHADAZB','QAHNO8D','QAHNO8DB','QAI2IGD','QAI2IGDB','QAIIRYH','QAIIRYHB','QAJ34GB','QAJ34GBB','QAJHPJC','QAJHPJCB','QAK05PK','QAK05PKB','QAPEEK2','QAPEEK4','QAPEEK7','QAPROBE1','QAPROBE3','QAPX7X3L-WH','QAULHPP','QAULHPPB','QAY59TU','QAY59TUB'];
  rules  CONSTANT TEXT[] := ARRAY['QADSCIC Rule','QAGBSUS Rule','QAHNO8D Rule'];
  test   CONSTANT TEXT := 'QAPX7X3L';
  known  CONSTANT TEXT[] := ARRAY['wh_zones','wh_bins','wh_putaway_rules','wh_stock_balances','wh_movements','wh_receipt_lines','wh_issue_lines','wh_transfer_lines','wh_transfers'];
  stores UUID[];
  zones  UUID[];
  bins   UUID[];
  rcpts  UUID[];
  issues UUID[];
  moves  UUID[];
  r      RECORD;
  c      BIGINT;
  put    CONSTANT TEXT := 'WITH d AS (DELETE FROM %1$I t WHERE %2$s RETURNING t.*) INSERT INTO wh_removed_records (table_name, record) SELECT %1$L, to_jsonb(d) FROM d';
BEGIN
  SELECT COALESCE(array_agg(id), '{}') INTO stores FROM wh_facilities WHERE code = ANY(codes);
  SELECT COALESCE(array_agg(id), '{}') INTO zones FROM wh_zones WHERE facility_id = ANY(stores);
  SELECT COALESCE(array_agg(id), '{}') INTO bins FROM wh_bins WHERE zone_id = ANY(zones);
  SELECT COALESCE(array_agg(id), '{}') INTO rcpts FROM wh_receipts WHERE receipt_no = 'GR-2026-000024' AND notes = test;
  SELECT COALESCE(array_agg(id), '{}') INTO issues FROM wh_issues WHERE issue_no IN ('IS-2026-000008','IS-2026-000009') AND status = 'draft' AND notes LIKE '%' || test || '%';
  SELECT COALESCE(array_agg(id), '{}') INTO moves FROM wh_transfers WHERE status = 'draft' AND notes = test AND from_facility_id = ANY(stores) AND to_facility_id = ANY(stores);

  SELECT count(*) INTO c FROM wh_facilities WHERE id = ANY(stores) AND status <> 'inactive';
  IF c > 0 THEN RAISE EXCEPTION '% of the test stores are in use again', c; END IF;

  -- Anything else pointing at a test store, zone or bin stops the removal,
  -- including links Postgres would quietly blank or delete.
  FOR r IN SELECT k.conrelid::regclass::text AS t, a.attname AS col, k.confrelid::regclass::text AS target
           FROM pg_constraint k JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = k.conkey[1]
           WHERE k.contype = 'f' AND k.confrelid IN ('wh_facilities'::regclass, 'wh_zones'::regclass, 'wh_bins'::regclass) LOOP
    CONTINUE WHEN r.t = ANY(known);
    EXECUTE format('SELECT count(*) FROM %s WHERE %I = ANY($1)', r.t, r.col) INTO c
      USING CASE r.target WHEN 'wh_facilities' THEN stores WHEN 'wh_zones' THEN zones ELSE bins END;
    IF c > 0 THEN RAISE EXCEPTION '% rows of % use a test store', c, r.t; END IF;
  END LOOP;

  SELECT count(*) INTO c FROM wh_putaway_rules WHERE name <> ALL(rules)
    AND (facility_id = ANY(stores) OR target_zone_id = ANY(zones) OR target_bin_id = ANY(bins));
  IF c > 0 THEN RAISE EXCEPTION '% other placement rules use a test store', c; END IF;
  SELECT (SELECT count(*) FROM wh_receipt_lines WHERE (receipt_id = ANY(rcpts)) <> (bin_id = ANY(bins)))
       + (SELECT count(*) FROM wh_issue_lines WHERE (issue_id = ANY(issues)) <> COALESCE(bin_id = ANY(bins), FALSE))
       + (SELECT count(*) FROM wh_transfer_lines WHERE (transfer_id = ANY(moves)) <> COALESCE(from_bin_id = ANY(bins) AND to_bin_id = ANY(bins), FALSE))
       + (SELECT count(*) FROM wh_transfers WHERE id <> ALL(moves) AND (from_facility_id = ANY(stores) OR to_facility_id = ANY(stores)))
       + (SELECT count(*) FROM wh_movements WHERE (COALESCE(from_bin_id = ANY(bins), FALSE) OR COALESCE(to_bin_id = ANY(bins), FALSE)) AND (ref_type IS DISTINCT FROM 'receipt' OR ref_id <> ALL(rcpts)))
       + (SELECT count(*) FROM wh_stock_balances b WHERE bin_id = ANY(bins) AND (reserved <> 0 OR qty <> COALESCE(
            (SELECT sum(l.qty) FROM wh_receipt_lines l WHERE l.receipt_id = ANY(rcpts) AND l.item_id = b.item_id AND l.bin_id = b.bin_id), 0)))
    INTO c;
  IF c > 0 THEN RAISE EXCEPTION '% other stock records are in the test stores', c; END IF;
  SELECT (SELECT count(*) FROM wh_slips WHERE issue_id = ANY(issues))
       + (SELECT count(*) FROM wh_assets WHERE receipt_line_id IN (SELECT id FROM wh_receipt_lines WHERE receipt_id = ANY(rcpts))) INTO c;
  IF c > 0 THEN RAISE EXCEPTION '% slips or assets came from the test documents', c; END IF;

  EXECUTE format(put, 'wh_stock_balances', 'bin_id = ANY($1)') USING bins;
  EXECUTE format(put, 'wh_movements', 'ref_type = ''receipt'' AND ref_id = ANY($1)') USING rcpts;
  EXECUTE format(put, 'wh_receipt_lines', 'receipt_id = ANY($1)') USING rcpts;
  EXECUTE format(put, 'wh_receipts', 'id = ANY($1)') USING rcpts;
  EXECUTE format(put, 'wh_issue_lines', 'issue_id = ANY($1)') USING issues;
  EXECUTE format(put, 'wh_issues', 'id = ANY($1)') USING issues;
  EXECUTE format(put, 'wh_transfer_lines', 'transfer_id = ANY($1)') USING moves;
  EXECUTE format(put, 'wh_transfers', 'id = ANY($1)') USING moves;
  EXECUTE format(put, 'wh_putaway_rules', 'name = ANY($1)') USING rules;
  EXECUTE format(put, 'wh_bins', 'id = ANY($1)') USING bins;
  EXECUTE format(put, 'wh_zones', 'id = ANY($1)') USING zones;
  EXECUTE format(put, 'wh_facilities', 'id = ANY($1)') USING stores;
EXCEPTION WHEN OTHERS THEN
  RAISE WARNING 'test stores not removed: %', SQLERRM;
END $$;
