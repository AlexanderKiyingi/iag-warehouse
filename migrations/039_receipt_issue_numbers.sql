-- 039: readable numbers for goods receipts (GR-2026-000001) and stock issues
-- (IS-2026-000001).
--
-- Receipts and issues are quoted on the phone and on paper as often as count
-- sheets and gate passes are, but until now the only handle they had was a
-- UUID. The number is minted by nextDocumentNumber in the creating
-- transaction (series "receipt" and "issue"), so it is gap-free per year.
--
-- Existing rows are backfilled in creation order (created_at, then id), using
-- the UTC year each row was created in, and the counters are then moved past
-- the backfill so the next new record continues the series. The backfill only
-- touches rows that have no number yet, so re-running it is harmless.

ALTER TABLE wh_receipts ADD COLUMN IF NOT EXISTS receipt_no TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS wh_receipts_receipt_no_key
    ON wh_receipts (receipt_no) WHERE receipt_no IS NOT NULL;

ALTER TABLE wh_issues ADD COLUMN IF NOT EXISTS issue_no TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS wh_issues_issue_no_key
    ON wh_issues (issue_no) WHERE issue_no IS NOT NULL;

WITH todo AS (
    SELECT id,
           EXTRACT(YEAR FROM created_at AT TIME ZONE 'UTC')::int AS yr,
           ROW_NUMBER() OVER (
               PARTITION BY EXTRACT(YEAR FROM created_at AT TIME ZONE 'UTC')
               ORDER BY created_at, id
           ) AS rn
    FROM wh_receipts
    WHERE receipt_no IS NULL
), numbered AS (
    SELECT t.id, t.yr,
           t.rn + COALESCE((SELECT c.next_value - 1 FROM wh_document_counters c
                            WHERE c.scope = 'receipt:' || t.yr), 0) AS n
    FROM todo t
)
UPDATE wh_receipts r
SET receipt_no = 'GR-' || nb.yr || '-' || LPAD(nb.n::text, GREATEST(6, LENGTH(nb.n::text)), '0')
FROM numbered nb
WHERE r.id = nb.id;

INSERT INTO wh_document_counters (scope, next_value)
SELECT 'receipt:' || yr, MAX(n) + 1
FROM (
    SELECT SPLIT_PART(receipt_no, '-', 2) AS yr, SPLIT_PART(receipt_no, '-', 3)::bigint AS n
    FROM wh_receipts
    WHERE receipt_no ~ '^GR-[0-9]{4}-[0-9]+$'
) x
GROUP BY yr
ON CONFLICT (scope) DO UPDATE SET
    next_value = GREATEST(wh_document_counters.next_value, EXCLUDED.next_value),
    updated_at = NOW();

WITH todo AS (
    SELECT id,
           EXTRACT(YEAR FROM created_at AT TIME ZONE 'UTC')::int AS yr,
           ROW_NUMBER() OVER (
               PARTITION BY EXTRACT(YEAR FROM created_at AT TIME ZONE 'UTC')
               ORDER BY created_at, id
           ) AS rn
    FROM wh_issues
    WHERE issue_no IS NULL
), numbered AS (
    SELECT t.id, t.yr,
           t.rn + COALESCE((SELECT c.next_value - 1 FROM wh_document_counters c
                            WHERE c.scope = 'issue:' || t.yr), 0) AS n
    FROM todo t
)
UPDATE wh_issues i
SET issue_no = 'IS-' || nb.yr || '-' || LPAD(nb.n::text, GREATEST(6, LENGTH(nb.n::text)), '0')
FROM numbered nb
WHERE i.id = nb.id;

INSERT INTO wh_document_counters (scope, next_value)
SELECT 'issue:' || yr, MAX(n) + 1
FROM (
    SELECT SPLIT_PART(issue_no, '-', 2) AS yr, SPLIT_PART(issue_no, '-', 3)::bigint AS n
    FROM wh_issues
    WHERE issue_no ~ '^IS-[0-9]{4}-[0-9]+$'
) x
GROUP BY yr
ON CONFLICT (scope) DO UPDATE SET
    next_value = GREATEST(wh_document_counters.next_value, EXCLUDED.next_value),
    updated_at = NOW();
