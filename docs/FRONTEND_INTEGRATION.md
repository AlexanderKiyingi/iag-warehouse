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
2. `POST /receipts/:id/post` — posts to stock (idempotent with `Idempotency-Key` header).
3. `GET /receipts/:id` — detail with lines.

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

### Stock per department (migration 043)

Every stock position belongs to one department: `(item, bin, lot, serial, department)`. Department values are **HR department codes** (migration 044), the same as an item's `department`. `""` is **General (no department)** stock.

- **Departments come from HR.** `GET /departments[?include_inactive=true]` (`warehouse.view_item`) lists warehouse's copy of HR's departments `{code, name, active, ...}`; use it for pickers and send the `code`. A body may also send a department's exact HR name (any case); it is stored as the code. A department HR does not know (or has deactivated) is refused with `400 unknown department "X"`. While warehouse has no HR departments at all (HR never reached), the value is accepted as typed.
- **Responses and events** carry `department` (the code) **and** `department_name` (HR's name; `"General"` for `""`), likewise `to_department_name` / `from_department_name`.

- **Request bodies.** Receipt, issue, transfer, pick, production consume/output, adjustment, cycle-count, count-line, handling-unit load/unload, replenishment-task and scan-move lines accept `department`. Empty or absent = the item's own department; `"General"` (any case) = General stock; anything else = that department. Transfers also take `to_department` (default: keep the department).
- **Issues, production consumption and picks** draw the line's department first, then General, never another department. A pick line that needs both comes back as two pick lines. Short → `422` naming the department, e.g. `insufficient stock for department "Fleet" (its own stock plus General)`.
- **Transfers, adjustments, counts and handling units** touch only the named department.
- **Department transfer.** `POST /department-transfers` `{sku | item_id, bin_code, lot_key?, serial_key?, from_department, to_department, qty, uom?, reason?}` moves stock between departments in the same bin (`warehouse.add_transfer`). `400` when the departments are the same or `qty <= 0`; `422` when the source department is short. `GET /department-transfers[?department=&item_id=]` (`warehouse.view_transfer`) lists them newest first.
- **Reads.** Balances (`/items/:id/balances`, `/bins/:code/stock`), `/stock/summary` (plus a `departments` breakdown per item), `/reservations`, `/movements` (`department`, `to_department`), `/spare-parts/low-stock` and `/department-transfers` accept `?department=`. `?department=General` means General stock; absent or empty means every department.
- **Low stock** is per (item, department): the item's own department uses the item's min/max; another department uses an Active stock threshold for that item and department. A department's quantity is its own stock plus General.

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
