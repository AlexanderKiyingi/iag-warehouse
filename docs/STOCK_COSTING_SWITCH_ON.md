# Switching on stock costing

For the person in Finance who decides, and whoever changes the settings in
Railway. Written 26 December 2026.

## What it does

Today stock moves in the warehouse but carries no value to Finance: a sale takes
the quantity off and books nothing. With costing on, every movement carries its
value, worked out from each item's **average cost**, and Finance books it:

| Movement | Debit | Credit |
|---|---|---|
| Goods received from a purchase order | 1400 Inventory | 2150 Goods received, not invoiced (booked from the procurement receipt, not here) |
| Goods received any other way | 1400 Inventory | 2150 Goods received, not invoiced |
| Stock issued or sold | 5000 Cost of goods sold | 1400 Inventory |
| Count or adjustment, less stock | 5000 Cost of goods sold | 1400 Inventory |
| Count or adjustment, more stock | 1400 Inventory | 5000 Cost of goods sold |
| Materials used in production | 1450 Work in progress | 1400 Inventory |
| Goods made in production | 1400 Inventory | 1450 Work in progress |

The account numbers above are the ones Finance ships with. Finance books to
whatever **Settings, System accounts** says, and production differs: Inventory
is **1250** there, and 1400 is "Tax Claimable Accounts". Before switching on,
Finance must check the accounts set for Inventory, Work in progress, Goods
received not invoiced, Cost of goods sold and Landed costs not yet billed.

Average cost is the only method. The warehouse does not do FIFO or LIFO.

## Two switches, both needed

| Service in Railway | Setting | Value |
|---|---|---|
| iag-warehouse | `INVENTORY_COSTING_ENABLED` | `true` |
| iag-finance | `INVENTORY_VALUATION_SOURCE` | `warehouse` |

Only the first: values are sent, and Finance logs them without booking.
Only the second: Finance's own documents stop booking stock, and nothing
replaces them. **Never leave only the second one on.**

Finance does **not** go back over movements it skipped. Whatever happens before
the switch stays unbooked.

## Before switching on

1. **Clear out test stock.** On 26 December the live warehouse held about
   UGX 5.5 million of stock by average cost, and 151 of the 152 units on hand
   belonged to old test items. Adjust these to zero **while costing is off**:
   nothing is booked. Afterwards the same adjustment books a loss that never
   happened.
2. **Count the real stock** and correct the quantities of items that already
   have an average cost.
3. **Take items with no average cost down to zero too**, and note the counted
   quantity and unit cost of each. They are received again after the switch,
   because only a receipt with a unit cost, made while costing is on, gives an
   item its cost. Left as they are, they would leave the warehouse at zero.
4. **Agree the opening balance.** The Inventory account in Finance should equal the
   warehouse's stock value just before the switch. Post one journal for the
   difference.
5. **Stop entering stock documents in the Finance app.** Finance must confirm
   nobody enters stock-in, write-offs, stocktakes or production there. In
   `warehouse` mode those documents book nothing.

`GET /api/v1/admin/valuation-health` lists every stocked item with its quantity,
average cost and value (`stocked_items`), items without a cost first. The
Inventory app shows the same list under Settings, Stock costing.

## Switching on

Pick a quiet time, with no stock moving.

1. Set the warehouse switch and wait for it to redeploy.
2. Set the Finance switch straight after, and wait for it to redeploy.
3. Receive the items from step 3 above: counted quantity, with a unit cost.
   This debits Inventory and credits 2150. No supplier bill will follow, so Finance
   moves that amount from 2150 to opening balances with one journal.
4. Issue one unit of a cheap item. Finance should show a journal: debit 5000,
   credit Inventory, for the item's average cost.

## Switching off

Set the Finance switch back to `document` **first**, then the warehouse switch
to `false`. Journals already booked stay; reverse them in Finance if needed.
