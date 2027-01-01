package consumer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"iag-warehouse/backend/internal/store"
)

// handleLandedCostPosted adds freight, duty and the like to the value of goods
// already received (procurement.landed_cost.posted). Procurement has shared the
// cost over the lines; each goods receipt is applied on its own, because one may
// be posted here before another. A redelivery changes nothing.
func (c *Consumer) handleLandedCostPosted(ctx context.Context, data map[string]any) error {
	ref, _ := strField(data, "landed_cost_id")
	if ref == "" {
		return platformevents.Permanent(errors.New("procurement.landed_cost.posted has no landed_cost_id"))
	}
	no, _ := strField(data, "landed_cost_no")
	currency, _ := strField(data, "currency")
	receipts, _ := data["receipts"].([]any)
	for _, raw := range receipts {
		r, _ := raw.(map[string]any)
		grnID, _ := strField(r, "grn_id")
		if grnID == "" {
			return platformevents.Permanent(fmt.Errorf("landed cost %s names a receipt with no grn_id", no))
		}
		in := store.LandedCostInput{Ref: ref, No: no, GRNID: grnID, Currency: currency}
		lines, _ := r["lines"].([]any)
		for _, rawLine := range lines {
			m, _ := rawLine.(map[string]any)
			sku, _ := strField(m, "sku")
			// Money travels as text ("47000.00"). An amount that cannot be read
			// must reach a person: skipped, the cost would quietly be nowhere.
			amount := numField(m, "amount")
			if text, ok := strField(m, "amount"); ok {
				var err error
				if amount, err = strconv.ParseFloat(text, 64); err != nil {
					return platformevents.Permanent(fmt.Errorf("landed cost %s: the amount %q for %s is not a number", no, text, sku))
				}
			}
			if amount < 0.005 {
				continue
			}
			l := store.LandedCostLine{SKU: sku, Amount: amount}
			if sku != "" {
				id, err := c.store.GetItemIDBySKU(ctx, sku)
				if err == nil {
					l.ItemID = &id
				} else if !errors.Is(err, store.ErrNotFound) {
					return err
				}
			}
			in.Lines = append(in.Lines, l)
		}
		if len(in.Lines) == 0 {
			continue
		}
		status, err := c.store.RecordLandedCost(ctx, in)
		if err != nil {
			return err
		}
		log.Printf("warehouse consumer: landed cost %s on goods receipt %s: %s", no, grnID, status)
	}
	return nil
}

// handleLandedCostCancelled takes it back out. One we never saw is retried: the
// posting travels on the same key, so it is on its way or in the dead letters.
func (c *Consumer) handleLandedCostCancelled(ctx context.Context, data map[string]any) error {
	ref, _ := strField(data, "landed_cost_id")
	if ref == "" {
		return platformevents.Permanent(errors.New("procurement.landed_cost.cancelled has no landed_cost_id"))
	}
	if err := c.store.CancelLandedCost(ctx, ref); err != nil {
		return fmt.Errorf("cancel landed cost %s: %w", ref, err)
	}
	return nil
}
