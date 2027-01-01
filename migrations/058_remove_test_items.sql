-- One-off: removes the items made while testing in 2026, and the stock,
-- movements, receipts, issues and transfers recorded against them alone.
-- Each removed row is kept in wh_removed_records. Nothing is removed if
-- anything that is not a test record would go with it; the service starts
-- either way. The items stay in Finance, retired, so they do not come back.
CREATE TABLE IF NOT EXISTS wh_removed_records (
    id          BIGSERIAL PRIMARY KEY,
    table_name  TEXT NOT NULL,
    record      JSONB NOT NULL,
    removed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

DO $$
DECLARE
  skus   TEXT[] := ARRAY['QA32025-ITEM','QADSCIC-GRN','QADXRFD-SP1','QAED28S-GRN','QAEV2YO-GRN','QAFWLV3-GRN','QAGBSUS-GRN','QAGQWUT-GRN','QAHADAZ-GRN','QAHNO8D-GRN','QAI2IGD-GRN','QAIIRYH-GRN','QAJ34GB-GRN','QAJHPJC-GRN','QAK05PK-GRN','QAMT26W-SP1','QAMT26X-SP1','QAMT27A-SP1','QAPX7X3L-SKU','QAULHPP-GRN','QAY59TU-GRN','ZZQA9A1MP-SP','ZZQA9QR1M-SP','ZZQAA1R4G-SP'];
  -- What the tests left behind. An item found anywhere else stops the removal.
  known  CONSTANT TEXT[] := ARRAY['wh_movements','wh_adjustments','wh_stock_balances','wh_spare_compat','wh_receipt_lines','wh_issue_lines','wh_transfer_lines'];
  ids    UUID[];
  docs   UUID[];
  r      RECORD;
  c      BIGINT;
  put    CONSTANT TEXT := 'WITH d AS (DELETE FROM %1$I t WHERE %2$s RETURNING t.*) INSERT INTO wh_removed_records (table_name, record) SELECT %1$L, to_jsonb(d) FROM d';
BEGIN
  SELECT COALESCE(array_agg(id), '{}') INTO ids FROM wh_items WHERE sku = ANY(skus);

  SELECT count(*) INTO c FROM wh_items WHERE id = ANY(ids) AND status <> 'obsolete';
  IF c > 0 THEN RAISE EXCEPTION '% of the test items are in use again', c; END IF;

  FOR r IN SELECT k.table_name AS t, k.column_name AS col FROM information_schema.columns k
           JOIN information_schema.tables b USING (table_schema, table_name)
           WHERE k.table_schema = current_schema() AND b.table_type = 'BASE TABLE'
             AND ((k.column_name = 'item_id' AND k.data_type = 'uuid') OR k.column_name = 'sku')
             AND k.table_name <> 'wh_items' AND k.table_name <> ALL(known) LOOP
    EXECUTE format('SELECT count(*) FROM %I WHERE %I = ANY(%s)', r.t, r.col, CASE r.col WHEN 'sku' THEN '$2' ELSE '$1' END) INTO c USING ids, skus;
    IF c > 0 THEN RAISE EXCEPTION '% rows of % name a test item', c, r.t; END IF;
  END LOOP;

  FOR r IN SELECT * FROM (VALUES ('wh_receipts','wh_receipt_lines','receipt_id'),
                                 ('wh_issues','wh_issue_lines','issue_id'),
                                 ('wh_transfers','wh_transfer_lines','transfer_id')) v(head, line, col) LOOP
    EXECUTE format('SELECT COALESCE(array_agg(DISTINCT %I), ''{}'') FROM %I WHERE item_id = ANY($1)', r.col, r.line) INTO docs USING ids;
    EXECUTE format('SELECT count(*) FROM %I WHERE %I = ANY($1) AND item_id <> ALL($2)', r.line, r.col) INTO c USING docs, ids;
    IF c > 0 THEN RAISE EXCEPTION '% lines of % are for other items', c, r.head; END IF;
    -- Links that Postgres would quietly blank rather than refuse.
    IF r.head = 'wh_issues' THEN
      SELECT count(*) INTO c FROM wh_slips WHERE issue_id = ANY(docs);
      IF c > 0 THEN RAISE EXCEPTION '% slips belong to test issues', c; END IF;
    ELSIF r.head = 'wh_receipts' THEN
      SELECT count(*) INTO c FROM wh_assets WHERE receipt_line_id IN (SELECT id FROM wh_receipt_lines WHERE receipt_id = ANY(docs));
      IF c > 0 THEN RAISE EXCEPTION '% assets came from test receipts', c; END IF;
    END IF;
    EXECUTE format(put, r.line, format('%I = ANY($1)', r.col)) USING docs;
    EXECUTE format(put, r.head, 'id = ANY($1)') USING docs;
  END LOOP;

  SELECT count(*) INTO c FROM wh_count_lines WHERE adjustment_id IN (SELECT id FROM wh_adjustments WHERE item_id = ANY(ids));
  IF c > 0 THEN RAISE EXCEPTION '% stock counts use a test adjustment', c; END IF;
  EXECUTE format(put, 'wh_movements', 'item_id = ANY($1)') USING ids;
  EXECUTE format(put, 'wh_adjustments', 'item_id = ANY($1)') USING ids;
  EXECUTE format(put, 'wh_stock_balances', 'item_id = ANY($1)') USING ids;
  EXECUTE format(put, 'wh_spare_compat', 'item_id = ANY($1)') USING ids;
  EXECUTE format(put, 'wh_items', 'id = ANY($1)') USING ids;
EXCEPTION WHEN OTHERS THEN
  RAISE WARNING 'test items not removed: %', SQLERRM;
END $$;
