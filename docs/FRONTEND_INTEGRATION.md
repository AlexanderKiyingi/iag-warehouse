# Warehouse Frontend Integration Guide

Connect a SPA or BFF to **iag-warehouse** (`aud=iag.warehouse`, port **4005**).

## Authentication

Every route except `/health`, `/healthz`, `/ready` requires:

```
Authorization: Bearer <jwt>
```

Obtain tokens from `POST /api/v1/authentication/oauth/token`. The JWT must include `iag.warehouse` in `aud` and warehouse permission codenames (`warehouse.*`).

## Base URLs

| Environment | API base |
|---|---|
| Local direct | `http://localhost:4005/api/v1` |
| Via gateway | `http://localhost:8080/api/v1/warehouse/api/v1` |

## Core flows

### Bootstrap

`GET /bootstrap` — facilities, recent receipts/issues (last 8), low-stock summary, and pending disposal count. Requires `warehouse.view_overview`.

```json
{
  "service": "iag-warehouse",
  "gateway": "/api/v1/warehouse",
  "facilities": [],
  "recent_receipts": { "items": [] },
  "recent_issues": { "items": [] },
  "low_stock": { "items": [] },
  "pending_disposals": 0
}
```

### Stores-domain flat records

| Endpoint | Permission | Purpose |
|---|---|---|
| `GET/POST/PATCH/DELETE /small-tools` | `warehouse.view_tool` / `add_tool` / `change_tool` | Small-tools custodian register |
| `GET /asset-disposals?status=` | `warehouse.view_asset` | Disposal history list |

### Receipts (inbound)

1. `POST /receipts` — draft with lines (`item_id`, `qty`, `bin_code`, `lot_key`).
2. `POST /receipts/:id/post` — posts to stock (idempotent with `Idempotency-Key` header). A line with `needs_asset_tags: true` (from `GET /receipts/:id`) is received as assets, not stock: send `{"assets":[{"line_id","asset_tag","serial_no"}]}` with one entry per unit. A tag Finance already has is refused (409); if Finance cannot be reached nothing is posted (502/503).
3. `GET /receipts/:id` — detail with lines, each with `item_sku` and `item_name`.

GRN automation: procurement emits `procurement.grn.posted`; warehouse creates a linked draft. Operators complete bin assignment and post.

### Issues (outbound)

1. `POST /issues` or `POST /issues/for-department` (auto-post).
2. `GET /issues/:id`
3. Stock on **QC hold** returns `422` with `"stock on QC hold or damaged"`.

### Pick / dispatch

1. `POST /pick-lists` with `order_ref` (DMS order id) and lines — **reserves** stock (`reserved += qty`); the line's free balance must cover it.
2. `POST /pick-lists/:id/confirm` — consumes the reservation and deducts stock, emits `warehouse.pick.confirmed`.
3. `POST /pick-lists/:id/cancel` — releases the reservation (open lists only; `409` once confirmed).
4. DMS advances matching orders from `picking` → `delivery`.

Balances expose `qty`, `reserved`, and `available` (= `qty − reserved`); issues/transfers can only take `available`.

### Stock per department (migrations 043, 044)

Every stock position belongs to one department: `(item, bin, lot, serial, department)`. `""` is **General (no department)** stock: any department falls back on it.

**Department values, before and after the switch to HR codes.** Migration 043 copies each item's department onto its stock exactly as it was typed (`"Maintenance"`). HR's departments are copied into warehouse (`GET /departments`), but nothing changes for live operations until an admin finishes the department remap (`/admin/departments/remap`, see below), which turns on the switch (`GET /admin/departments/enforce` → `{"hr_codes_enforced": ...}`).

- **Before the switch** every department is used exactly as sent or stored (trimmed). The item's `"Maintenance"` finds the `"Maintenance"` stock; nothing is refused for naming a department HR does not list. Send what the item uses.
- **After the switch** departments are **HR department codes**. Send the `code` from `GET /departments`; an exact HR name (any case) is also accepted and stored as the code.
  - A department you **add** stock to or set a record to — receipt and production-output lines, `to_department` on transfers and department transfers, items, stock categories, thresholds — must be an **active** HR department, else `400 unknown department "X"` (`"... HR has closed this department ..."` for an inactive one).
  - A department you **take** stock from — issue, pick, consumption, adjustment, count and handling-unit lines, `department` / `from_department` on transfers — may also be an inactive HR department, or an old value some of the item's stock is still kept under, so such stock can always be issued or moved out. A value that is neither (a typo) is `400`, rather than quietly drawing General stock.
  - A line that names no department uses its item's department, active or not, and is never refused for it.
- **Responses and events** carry `department` **and** `department_name` (HR's name; `"General"` for `""`; the value itself when it is not an HR code), likewise `to_department_name` / `from_department_name`.

**Request bodies.** Receipt, issue, transfer, pick, production consume/output, adjustment, cycle-count, count-line, handling-unit load/unload, replenishment-task and scan-move lines accept `department`. `"General"` (any case) = General stock; anything else = that department. **Empty or absent** means:

- on an **issue** line: the issue's own `department` when that names a stock pool (after the switch: an HR department; before it: a department some stock or item is already kept under), else the item's department. An issue's `department` that names no pool (a person, a crew) is ignored for this;
- on every other line: the item's department.

Transfers also take `to_department` (default: keep the department).

- **Issues, production consumption and picks** draw the line's department first, then General, never another department. Short → `422` naming the department, e.g. `insufficient stock for department "MAINT" (its own stock plus General)`.
- **Picks split.** A pick request line that needs both its department's stock and General comes back as **two pick lines** (one per department, each with the quantity reserved from that department). Every pick line carries `request_line`, the 1-based position of the request line it came from, so match pick lines to your request lines on `request_line`, not on position or count. Lines created before this was recorded have `request_line: null`.
- **Transfers, adjustments, counts and handling units** touch only the named department.
- **Department transfer.** `POST /department-transfers` `{sku | item_id, bin_code, lot_key?, serial_key?, from_department, to_department, qty, uom?, reason?}` moves stock between departments in the same bin (`warehouse.add_transfer`). `400` when the departments are the same, `qty <= 0`, or (after the switch) `to_department` is not an active HR department; `422` when the source department is short. `from_department` may be any department the stock is kept under (see above). `GET /department-transfers[?department=&item_id=]` (`warehouse.view_transfer`) lists them newest first.
- **Reads.** Balances (`/items/:id/balances`, `/bins/:code/stock`), `/stock/summary` (plus a `departments` breakdown per item), `/reservations`, `/movements` (`department`, `to_department`), `/spare-parts/low-stock` and `/department-transfers` accept `?department=`. `?department=General` means General stock only; **absent or empty** (`?department=`) means every department. Reads never refuse a value: one that names no department is matched as typed.
- **QC holds** belong to the goods: stock added under a new department at a bin/lot whose other rows are on QC hold is on hold too.
- **Low stock** (`/spare-parts/low-stock`, and the `warehouse.stock.below_minimum` event) is per (item, department pool), on free stock (available less reserved) across all bins, active items only, including items with no stock: the item's own department pool against the item's min/max; another department only when an Active stock threshold names that item and department. A department pool's quantity is its own free stock plus General — what an issue for it could draw; the General pool (items with no department) is General stock only. `stock_department` is the pool (`""` = General) and is what `?department=` filters on; `department` is who a restock is charged to. `bin_code` is the bin holding the most of what the pool can draw. Pools are matched exactly as draws are, so the two always agree.
- **Sites owned by a department.** A site (`/facilities`) has a `department` (HR department code; `""` = central store site; set on create/PATCH, validated like other departments, omit on PATCH to keep). Sites with no department together form the central pool measured above; stock held at a department-owned site does **not** count toward it. A department-owned site is checked on its own, **only where an Active stock threshold names it**: `facility_code` (or `facility_id`) on `/stock-thresholds` create/PATCH, returned with `facility_id`, `facility_code`, `facility_name` on list/get (no site = the central pool; a PATCH that omits it keeps it; to move a threshold back to the central pool, deactivate it and add a new one). The site's free stock over all its bins (its department's rows plus General rows held there) is compared with the threshold's minimum and charged to the site's department; a site threshold on a site with no department is not checked. Setting a site's department raises nothing until it has a threshold. Rows carry `facility_code`, `facility_name`, `facility_department` (all `""` for the central pool). With `LOW_STOCK_GENERAL_DEPARTMENT` set, the General pool is charged to that department.
- **Counts are per department.** A count line counts one department's stock at a position; two departments in one bin are two lines.

#### Admin: department remap and the switch

- `GET /admin/departments/remap` (`warehouse.admin.read`): dry run — every stored department value, what it maps to (`manual`, `code`, `name`, `blank`, `unmatched`), merges, conflicts, and `left` (what still stops the switch).
- `POST /admin/departments/remap` (+ `warehouse.adjust_stock`) `{"mappings": {"Fleet": "FLEET-TRANSPORT", "Misc": "General"}, "dry_run": false}` (body optional): applies in one transaction. `mappings` move values HR's names do not match (onto a code in the copy, active or not, or General). When nothing is left unmatched or held back, the same transaction turns the switch on (`hr_codes_enforced: true` in the response). Otherwise re-run with mappings for what `left` lists; re-run it too if a later dry run shows anything (e.g. written by an old instance).
- `GET|POST /admin/departments/enforce` `{"enforced": true|false, "force": false, "note": ""}`: read or set the switch by hand. Turning it on is `409` while the dry run has anything left, unless `force`. Turning it off is always allowed.

### Asset disposal

1. `POST /assets/:tag/dispose` — `{method, reason, proceeds, currency, book_value?, gate_pass_no?, authorized_by?}`. Executes immediately, or creates a `pending_approval` request when `WAREHOUSE_REQUIRE_DISPOSAL_APPROVAL=true`. Emits `warehouse.asset.disposed` on execution (iag-finance books the gain/loss).
2. `GET /asset-disposals/approval-tiers` — the amount-band matrix.
3. `POST /asset-disposals/:id/approve` / `/reject` — tiered, distinct approvers; the disposal executes on the final tier's signature (requester may not approve their own).

### Read models

| Endpoint | Permission |
|---|---|
| `GET /movements?movement_type=&item_id=` | `warehouse.view_stock` |
| `GET /pick-lists?status=` | `warehouse.view_stock` |
| `GET /items/:id/balances` | `warehouse.view_stock` |
| `PATCH /zones/:code`, `PATCH /bins/:code` | `warehouse.change_location` |
| `GET/POST/DELETE /spare-compat` | `warehouse.view_item` / `change_item` |

## Permissions

Register via auth seed (`warehouse-operator` group) or runtime `POST /v1/permissions/register` from `iag-warehouse`.

Typical operator group: view/post receipts, issues, picks, transfers, asset check-in/out.

## Events (read-only for FE)

Warehouse publishes on `iag.operations`: `warehouse.receipt.posted`, `warehouse.issue.posted`, `warehouse.pick.confirmed`, `warehouse.stock.below_minimum`, etc. See `packages/events` `warehouseEventTypes`.
