package consumer

import (
	"context"
	"fmt"
	"log"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"iag-warehouse/backend/internal/store"
)

// handleReturnPosted takes goods sent back to a supplier
// (procurement.return.posted) off the receipt for their goods receipt. It never
// refuses: what cannot be taken out (already used, moved or reserved) is kept
// on the return as short and raised to the stores desk. A return that arrives
// before its receipt waits and is applied when the receipt is made. The store
// dedupes on the return id, so a redelivery changes nothing.
func (c *Consumer) handleReturnPosted(ctx context.Context, data map[string]any) error {
	ref, _ := strField(data, "return_id")
	if ref == "" {
		return platformevents.Permanent(fmt.Errorf("procurement.return.posted has no return_id"))
	}
	grnID, _ := strField(data, "grn_id")
	poID, _ := strField(data, "po_id")
	returnNo, _ := strField(data, "return_no")
	in := store.SupplierReturnInput{ReturnRef: ref, ReturnNo: returnNo, GRNID: grnID, POID: poID}
	linesRaw, _ := data["lines"].([]any)
	for _, row := range linesRaw {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		qty := numField(m, "qty")
		if qty <= 0 {
			continue
		}
		sku, _ := strField(m, "sku")
		uom, _ := strField(m, "uom")
		reason, _ := strField(m, "reason")
		l := store.SupplierReturnLine{SKU: sku, UOM: uom, Reason: reason, QtyRequested: qty}
		if sku != "" {
			id, err := c.store.GetItemIDBySKU(ctx, sku)
			if err == nil {
				l.ItemID = &id
			} else if err != store.ErrNotFound {
				return err
			}
		}
		in.Lines = append(in.Lines, l)
	}
	if len(in.Lines) == 0 {
		return nil
	}
	r, fresh, err := c.store.RecordSupplierReturn(ctx, in)
	if err != nil {
		return err
	}
	if fresh {
		c.reportShortReturn(ctx, r)
	}
	return nil
}

// reportShortReturn raises a return that could not be fully taken out of
// stock to the stores desk.
func (c *Consumer) reportShortReturn(ctx context.Context, r store.SupplierReturn) {
	if r.Status != store.ReturnShort {
		return
	}
	note := r.ShortNote()
	log.Printf("WARNING warehouse consumer: %s", note)
	if c.cfg.Alerts == nil {
		return
	}
	c.cfg.Alerts.PublishAlertTo(ctx, "", "approvals.warehouse", c.cfg.AlertRecipient, "warehouse.alert", map[string]string{
		"Title": fmt.Sprintf("Return %s: some goods could not be taken out of stock", strings.TrimSpace(r.ReturnNo)),
		"Body":  note,
	}, "warehouse-supplier-return-"+r.ReturnRef)
}
