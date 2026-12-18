# Warehouse — production checklist

## Required env

- [ ] `ENVIRONMENT=production`
- [ ] `AUTO_MIGRATE=false` (run migrations in CI/CD)
- [ ] `DATABASE_URL` with `svc_iag_warehouse` on `iag_platform`
- [ ] `AUDIENCE=iag.warehouse`
- [ ] `SERVICE_CLIENT_SECRET` ≥ 16 chars
- [ ] Non-wildcard `ALLOWED_ORIGINS` / CORS allowlist
- [ ] `EVENT_BUS_ENABLED=true` and `KAFKA_BROKERS` set
- [ ] `JWKS_URL` points at production authentication

## Gateway

- [ ] `UPSTREAM_WAREHOUSE` configured on api-gateway
- [ ] Users hold `platform.access_warehouse` + domain permissions

## Smoke tests

- [ ] `GET /api/v1/warehouse/ready` → 200
- [ ] `GET /api/v1/warehouse/api/v1/bootstrap` with token → facilities list
- [ ] Post receipt → balance updated → `warehouse.receipt.posted` on outbox
- [ ] Procurement GRN Posted → draft receipt created (Kafka)
- [ ] Pick confirm → `warehouse.pick.confirmed` emitted
- [ ] Low-stock scan: set `LOW_STOCK_SCAN_EVERY=24h` on the service (runs inside the server, one replica at a time), or run `go run ./cmd/jobs/lowstock` from a scheduler. Both share one advisory lock and the `wh_low_stock_scan.last_run_at` record (claimed before anything is published, so a failure never resends); the job skips if a scan started under an hour ago. An item counts as low on its total free stock across all bins, active items only

## Operations

- [ ] Outbox drain healthy (no growing `wh_event_outbox` backlog)
- [ ] Admin audit: `GET /api/v1/warehouse/api/v1/admin/monitoring/summary`

## Deploying stock per department (migrations 043 + 044, PR #12)

043 changes the stock balance key from (item, bin, lot, serial) to (item, bin,
lot, serial, department), and the count-line and handling-unit keys the same
way. **Code from before 043 cannot run against the database after it**: its
`ON CONFLICT (item_id, bin_id, lot_key, serial_key)` inserts fail (Postgres
42P10, no matching unique constraint) on receipts, count-line upserts and
handling-unit loads; its new rows get department `''`, so picks reserve and
release against the wrong row; its 4-column updates hit every department's row
at a position. So the old instance must not serve once 043 has run.

The warehouse applies migrations on boot. Railway's default deploy starts the
new deployment while the old one still serves and stops the old one only once
the new one is online (docs.railway.com/reference/deployments: "Once the new
deployment is online, the old deployment is sent a SIGTERM signal").
`RAILWAY_DEPLOYMENT_OVERLAP_SECONDS` only sets how long the old one stays
*after* the new one is Active, and `RAILWAY_DEPLOYMENT_DRAINING_SECONDS` only
the SIGTERM→SIGKILL grace; neither stops the old one before the new one boots
and migrates. Stop it by hand.

### Before (no change to anything)

- [ ] #14 (fix/low-stock-item-totals) is merged and deployed first; #12 contains its commits.
- [ ] Run `docs/planning/warehouse_department_split_preview.sql` (meta-repo) on the warehouse database: how today's stock will split by department. Check the totals per department look right.
- [ ] List the departments items use, and compare with HR's list (iag-erp `erp_departments`): every value that is not exactly an HR code or an HR department's name will need a manual mapping in the remap:
      `SELECT TRIM(department) AS dept, COUNT(*) FROM warehouse.wh_items GROUP BY 1 ORDER BY 1;`
- [ ] No count task is mid-count that you cannot restart (counts become per department).
- [ ] Note which scheduled warehouse jobs (cmd/jobs/*) run from Railway cron or elsewhere; they must not run old code during the window either.
- [ ] Pick a quiet window. Writes fail while no instance runs (a few minutes: build + boot); Kafka events (procurement GRNs, MES, QC) wait in their consumer group and are processed on boot.

### Deploy (stop first, then start)

1. In Railway, open the warehouse service → Deployments → the Active deployment → **Remove** (stops it). Pause any warehouse cron jobs.
2. Merge PR #12 (or redeploy main if already merged). Railway builds and starts the new deployment alone; it runs 043 and 044 on boot.
3. Verify it is live: `GET /api/v1/warehouse/ready` → 200, and Railway's deployments list shows the new commit Active (Railway has skipped pushes before — check, don't assume).
4. Smoke: post a small receipt and an issue for one item; check `GET /items/:id/balances` shows the department.
5. Resume cron jobs.

Nothing about departments changes yet: until the remap below turns the switch
on, every department is used exactly as typed (the item's "Maintenance" finds
the "Maintenance" stock).

### After: move departments onto HR codes

- [ ] HR's departments are copied: `GET /api/v1/departments?include_inactive=true` lists them (needs `UPSTREAM_ERP` or HR's events).
- [ ] Dry run: `GET /api/v1/admin/departments/remap`. Read `unmatched`, `held_back`, `conflicts` and `left`.
- [ ] Preview manual mappings for what is unmatched: `POST /api/v1/admin/departments/remap` `{"mappings": {"Fleet": "FLEET"}, "dry_run": true}`.
- [ ] Apply: the same body without `dry_run`. When nothing is left unmatched or held back the response says `"hr_codes_enforced": true`: from then on departments are HR codes (writes adding stock need an active HR department; stock can still be taken from inactive ones or leftovers).
- [ ] If anything is left (`left` in the response), fix it (clear the conflict, add mappings) and **re-run the remap** until `hr_codes_enforced` is true. Re-run it too if a later dry run shows values to change.
- [ ] To go back to "as typed" at any time: `POST /api/v1/admin/departments/enforce {"enforced": false}`.

### No rollback after 043 — roll forward

There is no down migration, and code from before 043 cannot run on the
database after it (see above). If something is wrong after the deploy, fix it
forward with a new commit. To undo the switch to HR codes, turn the switch off
(above) — that needs no deploy. If the old code must run again, restoring the
database from a backup taken before step 1 is the only way, and loses every
stock movement since.
