# IAG Warehouse — platform integration

Physical stock execution behind the **API gateway**, with **iag-authentication** IAM and Kafka on **`iag.operations`**.

| Field | Value |
|-------|-------|
| **Port** | `4005` |
| **Audience** | `iag.warehouse` |
| **Gateway prefix** | `/api/v1/warehouse` |
| **Postgres schema** | `warehouse` |
| **Role** | `svc_iag_warehouse` |

## Gateway routes

| Gateway path | Upstream |
|--------------|----------|
| `/api/v1/warehouse/health` | `:4005/health` |
| `/api/v1/warehouse/ready` | `:4005/ready` |
| `/api/v1/warehouse/api/v1/*` | `:4005/api/v1/*` |

Compose: `UPSTREAM_WAREHOUSE=http://warehouse:4005` on `api-gateway`.

## Environment

| Variable | Purpose |
|----------|---------|
| `DATABASE_URL` | `postgres://svc_iag_warehouse:…@pgbouncer:6432/iag_platform` |
| `AUDIENCE` | `iag.warehouse` |
| `JWKS_URL` / `JWT_ISSUER` | Bearer JWT verification |
| `SERVICE_CLIENT_ID` / `SERVICE_CLIENT_SECRET` | Registers `warehouse.*` permissions at boot |
| `EVENT_BUS_ENABLED` | `true` + `KAFKA_BROKERS` for outbox → `iag.operations` |
| `KAFKA_COMMERCIAL_TOPIC` | Consumes `procurement.grn.posted` |
| `KAFKA_PRODUCTION_TOPIC` | Consumes `mes.*.completed` |
| `KAFKA_QUALITY_TOPIC` | Consumes `qc.coa.issued`, `qc.batch.released`, `qc.batch.held` |
| `KAFKA_OPERATIONS_TOPIC` | Consumes `dms.dispatch.created` |

## Kafka — published (`iag.operations`)

| Event type | When |
|------------|------|
| `warehouse.receipt.posted` | Receipt posted |
| `warehouse.issue.posted` | Issue posted |
| `warehouse.transfer.completed` | Transfer posted |
| `warehouse.production.consumed` | RM backflush |
| `warehouse.production.output` | FG receipt |
| `warehouse.pick.confirmed` | Pick list confirmed |
| `warehouse.asset.checked_out` | Equipment custody transfer: `asset_tag`, `to_department`, `custodian`, `sku`, `item_name`, `serial_no`, `fixed_asset` (true when it was received as a fixed asset; Maintenance then lists it as a machine to install) |
| `warehouse.asset.checked_in` | Equipment put back into a bin: `asset_tag`, `bin_code` |
| `warehouse.asset.received` | A unit received on a purchase order became an asset (`RECEIPTS_CREATE_ASSETS`): `asset_tag`, `serial_no`, `sku`, `item_name`, `category`, `site`, `grn_id`, `grn_event_id`, `po_id`, `receipt_no`, `cost`, `currency`, `stockable` — iag-finance opens the asset under construction and moves its cost out of the account the receipt was booked to |
| `warehouse.asset.disposed` | Asset disposal executed (carries `asset_tag`, `method`, `proceeds`, `currency`, optional `book_value`) — iag-finance books the gain/loss |
| `warehouse.stock.below_minimum` | Low-stock scan, one per (active item, department pool) whose free stock summed over all bins (available status, less reservations) is under its minimum, including pools with no stock at all. Pools: the item's own department (its `min_qty`/`max_qty`), and any other department an Active stock threshold names for the item; a department pool counts its own free stock plus General, as an issue for it would draw. Carries `item_id`, `sku`, `name`, `uom`, `qty`, `min_qty`, `max_qty` (omitted when no maximum is set), `reorder_qty`, `department` / `department_name` (who to charge), `stock_department` / `stock_department_name` (whose stock pool is low: the HR department code once warehouse has switched to HR codes, the stored text before; `""` = General) and `bin_code` (the bin holding the most of what the pool can draw, `""` when none). Also `facility_code`, `facility_name`, `facility_department`: the department-owned site (a site with `wh_facilities.department`) the report is for, all `""` for the central pool (sites with no department; stock at department sites is not counted there). A department site is checked only where a stock threshold names it (`wh_stock_thresholds.facility_id`), and `department` / `stock_department` are then the site's department; the desk alert key gains `-site-<code>`. `LOW_STOCK_GENERAL_DEPARTMENT` (e.g. `STORES`) names the department charged for the General pool. Procurement should dedupe restocks on (`sku`, `stock_department`), and may add `facility_code` to keep two sites of one department apart. |
| `warehouse.movement.posted` | Inventory handoff (Phase 4 bridge) |

## Kafka — consumed

| Topic | Event type | Action |
|-------|------------|--------|
| `iag.commercial` | `procurement.grn.posted` | Draft warehouse receipt |
| `iag.production` | `mes.drymill.completed` | Optional FG output |
| `iag.quality` | `qc.coa.issued`, `qc.batch.released` | Release QC hold on lot/batch |
| `iag.quality` | `qc.batch.held` | Place QC hold on lot/batch |
| `iag.operations` | `dms.dispatch.created` | Dispatch coordination |

## Local dev

```bash
cd services/operations/warehouse
cp config/.env.example .env
go run ./cmd/server
curl http://localhost:4005/ready
curl http://localhost:8080/api/v1/warehouse/ready   # via gateway
```

Full stack: `pnpm infra:up` from repo root (includes `warehouse` service on `:4005`).

## Related services

| Service | Integration |
|---------|-------------|
| **iag-procurement** | GRN posted → draft receipt |
| **iag-mes** | Production stages → FG output (optional consumer) |
| **iag-quality-control** | CoA → release FG hold |
| **iag-dms** | Pick confirm ↔ dispatch |
| **iag-finance** | `warehouse.asset.disposed` → gain/loss on disposal + fixed-asset de-recognition |
| **iag-inventory** | Future qty ledger via `warehouse.movement.posted` |
