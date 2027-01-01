package consumer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"iag-warehouse/backend/internal/store"
)

// handleMachine lists a machine of Maintenance's here once Finance has it, so
// the machine is one asset in all three. One Finance has not claimed is left to
// Maintenance, and one out of use is not added. Replays change nothing.
func (c *Consumer) handleMachine(ctx context.Context, eventType string, data map[string]any) error {
	text := func(key string) string { v, _ := strField(data, key); return strings.TrimSpace(v) }
	ref := text("finance_asset_ref")
	if ref == "" || text("status") == "retired" {
		return nil
	}
	tag, outcome, err := c.store.ListClaimedMachine(ctx, store.ClaimedMachine{
		FinanceRef: ref, Tag: text("tag"), StoresTag: text("warehouse_asset_tag"),
		Name: text("name"), Category: text("category"), Maker: text("maker"), Model: text("model"),
		SerialNo: text("serial_no"), Place: text("place"), BoughtOn: text("purchased_on"),
	})
	if errors.Is(err, store.ErrInvalidArgument) {
		return platformevents.Permanent(fmt.Errorf("%s: %w", eventType, err))
	}
	if err == nil && outcome != store.MachineUnchanged {
		log.Printf("warehouse consumer: machine %s is asset %s here (%s)", text("tag"), tag, outcome)
	}
	return err
}
