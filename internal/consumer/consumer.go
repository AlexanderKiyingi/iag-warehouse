package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
	"github.com/alvor-technologies/iag-platform-go/uom"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"iag-warehouse/backend/internal/finitems"
	"iag-warehouse/backend/internal/hrdept"
	"iag-warehouse/backend/internal/store"
)

type Config struct {
	Brokers          []string
	GroupID          string
	CommercialTopic  string
	ProductionTopic  string
	QualityTopic     string
	OperationsTopic  string
	SupplyChainTopic string
	// HRTopic carries HR's erp.department.* events (KAFKA_HR_TOPIC, default
	// iag.operations — the topic iag-erp publishes erp.employee.* on). When it
	// is the same as another topic it is consumed once.
	HRTopic string
	// DLQTopic receives messages the handler cannot process. Empty disables it,
	// and poison messages are logged and skipped instead.
	DLQTopic string
	// AutoMESProductionPost — see config.Config.AutoMESProductionPost.
	AutoMESProductionPost bool
	// FinanceTopic carries finance.stock_item.*; it is read, and those events
	// applied to wh_items, only when ItemsFollowFinance is on (see
	// config.Config.ItemsFollowFinance).
	FinanceTopic       string
	ItemsFollowFinance bool
	// Alerts raises warehouse.alert.raised for the stores desk (events.Bus).
	// Nil disables alerts; unmatched GRN lines are still logged and noted.
	Alerts Alerter
	// AlertRecipient is the fallback when the desk audience is not routed.
	AlertRecipient string
}

// Alerter is the part of events.Bus the consumer uses.
type Alerter interface {
	PublishAlertTo(ctx context.Context, channel, audience, recipient, templateID string, variables map[string]string, key string)
}

// An event that cannot be identified or routed is a producer contract problem,
// not a transient failure — it is dead-lettered rather than retried.
var (
	errMissingEventID   = errors.New("event has no id; cannot be deduplicated safely")
	errMissingEventType = errors.New("event has no type; cannot be routed")
)

type Consumer struct {
	cfg   Config
	store *store.Store
}

func New(cfg Config, st *store.Store) *Consumer {
	return &Consumer{cfg: cfg, store: st}
}

// Run consumes every configured topic through the shared platform consumer.
//
// This service used to drive its own Kafka loop. That loop marked an event
// handled before handling it, so a failed dispatch was never retried and the
// redelivery skipped the work — a goods receipt lost to a transient error. It
// also had no retries and no dead-letter path, which left a permanently failing
// message blocking its offset forever.
//
// The shared consumer already answers all three: it dedupes on the way in,
// retries transient failures with backoff, marks the event only after the
// handler succeeds, and routes poison messages to a DLQ. One consumer is run
// per topic because it takes a single topic; they share the dedupe table and
// the handler.
func (c *Consumer) Run(ctx context.Context) error {
	if len(c.cfg.Brokers) == 0 {
		log.Printf("warehouse consumer: KAFKA_BROKERS unset — skipping")
		return nil
	}
	financeTopic := ""
	if c.cfg.ItemsFollowFinance {
		financeTopic = c.cfg.FinanceTopic
	}
	topics := uniqueTopics(c.cfg.CommercialTopic, c.cfg.ProductionTopic, c.cfg.QualityTopic, c.cfg.OperationsTopic, c.cfg.SupplyChainTopic, c.cfg.HRTopic, financeTopic)
	if len(topics) == 0 {
		return nil
	}

	var dlq *platformevents.Producer
	if c.cfg.DLQTopic != "" {
		dlq = platformevents.NewProducer(platformevents.ProducerConfig{
			Brokers:  c.cfg.Brokers,
			ClientID: "iag-warehouse-dlq",
		})
		defer dlq.Close()
	} else {
		// Without a DLQ the shared consumer logs a poison message and moves on,
		// which is still better than the old loop wedging on it — but it is a
		// silent drop, so say so at boot rather than at three in the morning.
		log.Printf("warehouse consumer: KAFKA_DLQ_TOPIC unset — poison messages will be logged and skipped")
	}

	dedupe := platformevents.PostgresDedupe(c.store.Pool(), "kafka_dedupe")

	log.Printf("warehouse consumer: listening on %v (group=%s)", topics, c.cfg.GroupID)
	grp, gctx := errgroup.WithContext(ctx)
	for _, topic := range topics {
		inner, err := platformevents.NewConsumer(platformevents.ConsumerConfig{
			Brokers:     c.cfg.Brokers,
			Topic:       topic,
			GroupID:     c.cfg.GroupID,
			Handler:     platformevents.HandlerFunc(c.handle),
			Dedupe:      dedupe,
			DLQProducer: dlq,
			DLQTopic:    c.cfg.DLQTopic,
		})
		if err != nil {
			return err
		}
		grp.Go(func() error { return inner.Run(gctx) })
	}
	return grp.Wait()
}

// handle routes one event to its handler.
//
// An event with no id is refused rather than processed. Dedupe is keyed on that
// id and none of these handlers is idempotent on its own, so an unidentifiable
// event cannot be replayed safely — every redelivery would add the stock again.
// Sending it to the DLQ makes it a question for a person instead of a silent
// duplicate.
func (c *Consumer) handle(ctx context.Context, env platformevents.Envelope) error {
	if strings.TrimSpace(env.ID) == "" {
		return platformevents.Permanent(errMissingEventID)
	}
	if env.Type == "" {
		return platformevents.Permanent(errMissingEventType)
	}
	return c.dispatch(context.WithValue(ctx, eventIDKey{}, env.ID), env.Type, env.Data)
}

// eventIDKey carries the event's id to handlers that keep it.
type eventIDKey struct{}

func eventID(ctx context.Context) string {
	id, _ := ctx.Value(eventIDKey{}).(string)
	return id
}

func (c *Consumer) dispatch(ctx context.Context, eventType string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	switch eventType {
	case "procurement.grn.posted":
		return c.handleGRNPosted(ctx, data)
	case "procurement.return.posted":
		return c.handleReturnPosted(ctx, data)
	case "procurement.landed_cost.posted":
		return c.handleLandedCostPosted(ctx, data)
	case "procurement.landed_cost.cancelled":
		return c.handleLandedCostCancelled(ctx, data)
	case "mes.wetmill.completed", "mes.drying.completed", "mes.drymill.completed":
		if !c.cfg.AutoMESProductionPost {
			return nil
		}
		if eventType == "mes.drymill.completed" {
			return c.handleMESCompleted(ctx, eventType, data)
		}
		return c.handleMESBackflush(ctx, eventType, data)
	case "mes.asset.created", "mes.asset.updated":
		return c.handleMachine(ctx, eventType, data)
	case "scm.intake.received", "scm.batch.received":
		return c.handleSCMIntake(ctx, data)
	case "qc.coa.issued":
		return c.handleCOAIssued(ctx, data)
	case "qc.batch.released":
		return c.handleQCBatchReleased(ctx, data)
	case "qc.batch.held":
		return c.handleQCBatchHeld(ctx, data)
	case "dms.dispatch.created", "logistics.shipment.dispatched":
		// iag-logistics-service sends the same keys (dispatch_id = the
		// shipment reference, order_refs = its sales order) when a shipment
		// goes In transit.
		return c.handleDispatchCreated(ctx, data)
	case uom.EventUnitCreated, uom.EventUnitUpdated, uom.EventUnitRetired:
		// Finance owns units: a unit added or changed there is known here at once.
		return c.handleFinanceUnit(eventType, data)
	case hrdept.EventCreated, hrdept.EventUpdated, hrdept.EventDeactivated, hrdept.EventReactivated:
		return c.handleDepartment(ctx, eventType, data)
	case finitems.EventBaseUnitChanged:
		// Before the generic item events: this one rescales, it is not a plain update.
		if !c.cfg.ItemsFollowFinance {
			return nil
		}
		return c.handleBaseUnitChanged(ctx, data)
	case finitems.EventCreated, finitems.EventUpdated, finitems.EventStatusChanged:
		if !c.cfg.ItemsFollowFinance {
			return nil
		}
		return c.handleFinanceItem(ctx, eventType, data)
	default:
		return nil
	}
}

// handleFinanceUnit applies one finance.unit.* event to the live unit catalogue.
// An event with no valid code, family or factor goes to the DLQ.
func (c *Consumer) handleFinanceUnit(eventType string, data map[string]any) error {
	u, err := uom.UnitFromEvent(data)
	if err != nil {
		return platformevents.Permanent(fmt.Errorf("%s: %w", eventType, err))
	}
	uom.ApplyUnit(u)
	return nil
}

// handleDepartment keeps wh_departments in step with HR. Replays are safe:
// the shared consumer dedupes on the event id (kafka_dedupe), and the upsert
// itself ignores an event older than the stored row. An event with no code
// cannot be keyed and goes to the DLQ.
func (c *Consumer) handleDepartment(ctx context.Context, eventType string, data map[string]any) error {
	d, err := hrdept.FromEvent(eventType, data)
	if err != nil {
		return platformevents.Permanent(fmt.Errorf("%s: %w", eventType, err))
	}
	return c.store.UpsertDepartment(ctx, d)
}

// handleFinanceItem applies one finance stock item to wh_items. Every event
// carries the whole item, so created, updated and status_changed are applied
// the same way; replays are deduped on the event id and the apply itself
// writes nothing when the row already matches. An event with no id or code
// cannot be keyed and goes to the DLQ.
func (c *Consumer) handleFinanceItem(ctx context.Context, eventType string, data map[string]any) error {
	fi, err := finitems.FromMap(data)
	if err != nil {
		return platformevents.Permanent(fmt.Errorf("%s: %w", eventType, err))
	}
	outcome, err := c.store.ApplyFinanceItem(ctx, fi)
	if err != nil {
		return err
	}
	if outcome != store.FinanceItemUnchanged {
		log.Printf("warehouse consumer: finance item %s %s", fi.Code, outcome)
	}
	return nil
}

// handleBaseUnitChanged rescales one item for finance's base unit change. The
// change_id makes a replay a no-op; an incomplete event goes to the DLQ.
func (c *Consumer) handleBaseUnitChanged(ctx context.Context, data map[string]any) error {
	ch, err := finitems.ChangeFromMap(data)
	if err != nil {
		return platformevents.Permanent(fmt.Errorf("%s: %w", finitems.EventBaseUnitChanged, err))
	}
	outcome, err := c.store.ApplyBaseUnitChange(ctx, ch)
	if err != nil {
		return err
	}
	log.Printf("warehouse consumer: finance item %s base unit change %s: %s", ch.Item.Code, ch.ChangeID, outcome)
	return nil
}

func (c *Consumer) handleGRNPosted(ctx context.Context, data map[string]any) error {
	grnID, _ := strField(data, "grn_id")
	poID, _ := strField(data, "po_id")
	if grnID == "" {
		return nil
	}
	currency, _ := strField(data, "currency")
	src := store.GRNSource{EventID: eventID(ctx), Currency: currency, FXRateToBase: numField(data, "fx_rate_to_base")}
	linesRaw, ok := data["lines"].([]any)
	if services, _ := data["services"].([]any); len(linesRaw) == 0 && len(services) > 0 {
		return nil // work, not goods: nothing arrives at the warehouse
	}
	if !ok {
		_, err := c.store.CreateDraftReceiptFromGRNEvent(ctx, grnID, poID, nil, nil, src)
		return err
	}
	// The receiving department, when procurement sends one (the
	// requisition's department). A line's own department wins; with neither,
	// each line takes its item's department.
	grnDept := firstStrField(data, "department", "dept", "requisition_department")
	var lines []store.ReceiptLineInput
	// Lines that cannot be tied to an item. These used to be skipped with no
	// trace: a delivery for a mistyped or renamed SKU vanished from the
	// receipt and nobody was told. They are now listed on the receipt, logged
	// and raised to the stores desk.
	var unmatched []store.UnmatchedGRNLine
	for _, row := range linesRaw {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		itemIDStr, _ := strField(m, "item_id")
		sku, _ := strField(m, "sku")
		binCode, _ := strField(m, "bin_code")
		qty := numField(m, "qty")
		if qty <= 0 {
			continue
		}
		uom, _ := strField(m, "uom")
		miss := func(reason string) {
			unmatched = append(unmatched, store.UnmatchedGRNLine{SKU: sku, ItemID: itemIDStr, Qty: qty, UOM: uom, Reason: reason})
		}
		var itemID uuid.UUID
		if itemIDStr != "" {
			id, err := uuid.Parse(itemIDStr)
			if err != nil {
				miss("the item id is not valid")
				continue
			}
			itemID = id
		} else if sku != "" {
			id, err := c.store.GetItemIDBySKU(ctx, sku)
			if errors.Is(err, store.ErrNotFound) {
				miss("no item has this SKU")
				continue
			}
			if err != nil {
				// A database fault, not a missing item: retry the event.
				return err
			}
			itemID = id
		} else {
			miss("the line names no item")
			continue
		}
		if binCode == "" {
			binCode = c.store.DefaultReceivingBinCode(ctx)
		}
		if uom == "" {
			uom = "ea"
		}
		lotKey, _ := strField(m, "lot_key")
		var batchID *string
		if b, ok := strField(m, "batch_business_id"); ok {
			batchID = &b
		}
		// The PO price, so the intake is valued rather than received at zero
		// cost. Safe now that a GRN-raised receipt no longer books its own GL
		// entry: while it did, a priced receipt double-counted the delivery
		// against GR/IR. Absent on emitters predating the field → unpriced, and
		// the weighted-average engine leaves the item's cost alone.
		lineDept := firstStrField(m, "department", "dept", "requisition_department")
		if lineDept == "" {
			lineDept = grnDept
		}
		lines = append(lines, store.ReceiptLineInput{
			ItemID: itemID, Qty: qty, UOM: uom, BinCode: binCode, LotKey: lotKey, BatchBusinessID: batchID,
			UnitCost:   numField(m, "unit_price"),
			Department: c.grnDepartment(ctx, grnID, lineDept),

			GRNStockable: boolField(m, "stockable"),
		})
	}
	r, err := c.store.CreateDraftReceiptFromGRNEvent(ctx, grnID, poID, lines, unmatched, src)
	if err != nil {
		// A line that names no department takes its item's and is never
		// refused for it, and grnDepartment already dropped a GRN
		// department that cannot be received into, so this is a safety net:
		// retrying cannot fix it, so it goes to the DLQ for a person.
		if store.IsUnknownDepartment(err) {
			return platformevents.Permanent(fmt.Errorf("GRN %s: %w", grnID, err))
		}
		return err
	}
	if len(unmatched) > 0 {
		c.reportUnmatched(ctx, grnID, poID, r.ID.String(), unmatched)
	}
	// A return that got here before this receipt did is applied now.
	waiting, err := c.store.ApplyWaitingSupplierReturns(ctx, grnID)
	if err != nil {
		return err
	}
	for _, w := range waiting {
		c.reportShortReturn(ctx, w)
	}
	return nil
}

// boolField is nil when the key is absent or not a boolean.
func boolField(m map[string]any, key string) *bool {
	if v, ok := m[key].(bool); ok {
		return &v
	}
	return nil
}

// grnDepartment is the department a GRN line is received into: the one
// procurement named (an HR code or name), resolved to its code. A department
// that names no HR department is logged and dropped, so the line takes its
// item's department rather than the delivery being refused: the goods are in
// the building either way, and a department transfer can move them.
func (c *Consumer) grnDepartment(ctx context.Context, grnID, raw string) *string {
	requested := store.ParseDepartmentParam(raw)
	if requested == nil {
		return nil
	}
	code, err := c.store.ResolveDepartment(ctx, *requested)
	if err != nil {
		log.Printf("WARNING warehouse consumer: GRN %s: %v — receiving into the item's department instead", grnID, err)
		return nil
	}
	return &code
}

// reportUnmatched makes GRN lines that were not received impossible to miss:
// an error in the log, and an alert to the stores desk.
func (c *Consumer) reportUnmatched(ctx context.Context, grnID, poID, receiptID string, unmatched []store.UnmatchedGRNLine) {
	note := store.UnmatchedGRNNotes(grnID, unmatched)
	log.Printf("ERROR warehouse consumer: GRN %s (PO %s, receipt %s): %s", grnID, poID, receiptID, note)
	if c.cfg.Alerts == nil {
		return
	}
	c.cfg.Alerts.PublishAlertTo(ctx, "", "approvals.warehouse", c.cfg.AlertRecipient, "warehouse.alert", map[string]string{
		"Title": fmt.Sprintf("GRN %s: %d line(s) not received", grnID, len(unmatched)),
		"Body":  note,
	}, "warehouse-grn-unmatched-"+grnID)
}

func (c *Consumer) handleMESCompleted(ctx context.Context, eventType string, data map[string]any) error {
	batchID, _ := strField(data, "batch_business_id")
	if batchID == "" {
		return nil
	}
	if eventType != "mes.drymill.completed" {
		return nil
	}
	sku, _ := strField(data, "sku")
	binCode, _ := strField(data, "bin_code")
	qty := numField(data, "qty")
	if sku == "" || binCode == "" || qty <= 0 {
		return nil
	}
	items, err := c.store.ListItems(ctx, "finished_good", "")
	if err != nil {
		return err
	}
	var itemID uuid.UUID
	for _, it := range items {
		if it.SKU == sku {
			itemID = it.ID
			break
		}
	}
	if itemID == uuid.Nil {
		return nil
	}
	lotKey, _ := strField(data, "lot_key")
	unit, _ := strField(data, "uom")
	_, err = c.store.ProductionOutput(ctx, store.ProductionOutputInput{
		BatchBusinessID: batchID,
		SKU:             sku,
		ItemID:          itemID,
		Qty:             qty,
		UOM:             unit,
		BinCode:         binCode,
		LotKey:          lotKey,
		QCHold:          true,
	})
	return err
}

func (c *Consumer) handleCOAIssued(ctx context.Context, data map[string]any) error {
	return c.releaseQC(ctx, data)
}

// handleQCBatchReleased mirrors CoA release for signed QC release decisions
// (qc.batch.released). Idempotent with qc.coa.issued when both fire.
func (c *Consumer) handleQCBatchReleased(ctx context.Context, data map[string]any) error {
	return c.releaseQC(ctx, data)
}

func (c *Consumer) releaseQC(ctx context.Context, data map[string]any) error {
	lotKey, ok := strField(data, "lot_business_id")
	if !ok || lotKey == "" {
		lotKey, _ = strField(data, "lot_key")
	}
	if lotKey != "" {
		err := c.store.ReleaseQCHold(ctx, lotKey)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	batchID, _ := strField(data, "batch_business_id")
	if batchID == "" {
		batchID, _ = strField(data, "batch_ref")
	}
	if batchID != "" {
		return c.store.ReleaseQCHoldByBatch(ctx, batchID)
	}
	return nil
}

// handleQCBatchHeld places warehouse stock on hold from QC quality decisions.
func (c *Consumer) handleQCBatchHeld(ctx context.Context, data map[string]any) error {
	lotKey, ok := strField(data, "lot_business_id")
	if !ok || lotKey == "" {
		lotKey, _ = strField(data, "lot_key")
	}
	if lotKey != "" {
		return c.store.PlaceQCHold(ctx, lotKey)
	}
	batchID, _ := strField(data, "batch_business_id")
	if batchID == "" {
		batchID, _ = strField(data, "batch_ref")
	}
	if batchID != "" {
		return c.store.PlaceQCHoldByBatch(ctx, batchID)
	}
	return nil
}

func (c *Consumer) handleMESBackflush(ctx context.Context, _ string, data map[string]any) error {
	batchID, _ := strField(data, "batch_business_id")
	if batchID == "" {
		return nil
	}
	linesRaw, ok := data["backflush_lines"].([]any)
	if !ok {
		return nil
	}
	var lines []store.ProductionConsumeLine
	for _, row := range linesRaw {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		sku, _ := strField(m, "sku")
		binCode, _ := strField(m, "bin_code")
		qty := numField(m, "qty")
		if sku == "" || binCode == "" || qty <= 0 {
			continue
		}
		itemID, err := c.store.GetItemIDBySKU(ctx, sku)
		if err != nil {
			continue
		}
		lotKey, _ := strField(m, "lot_key")
		unit, _ := strField(m, "uom")
		lines = append(lines, store.ProductionConsumeLine{
			ItemID: itemID, Qty: qty, UOM: unit, BinCode: binCode, LotKey: lotKey,
		})
	}
	if len(lines) == 0 {
		return nil
	}
	facility, _ := strField(data, "facility_code")
	plant, _ := strField(data, "plant_code")
	_, err := c.store.ProductionConsume(ctx, store.ProductionConsumeInput{
		BatchBusinessID: batchID,
		FacilityCode:    facility,
		PlantCode:       plant,
		Lines:           lines,
	})
	return err
}

func (c *Consumer) handleSCMIntake(ctx context.Context, data map[string]any) error {
	batchID, _ := strField(data, "batch_business_id")
	if batchID == "" {
		batchID, _ = strField(data, "batch_id")
	}
	sku, _ := strField(data, "sku")
	qty := numField(data, "qty")
	if batchID == "" || sku == "" || qty <= 0 {
		return nil
	}
	itemID, err := c.store.GetItemIDBySKU(ctx, sku)
	if err != nil {
		return nil
	}
	binCode := c.store.DefaultReceivingBinCode(ctx)
	lotKey, _ := strField(data, "lot_key")
	if lotKey == "" {
		lotKey = batchID
	}
	_, err = c.store.CreateReceipt(ctx, store.CreateReceiptInput{
		ReceiptType: "scm_intake",
		SourceRef:   strPtr("scm"),
		Notes:       strPtr("auto-draft from scm intake"),
		Lines: []store.ReceiptLineInput{{
			ItemID: itemID, Qty: qty, UOM: "kg", BinCode: binCode, LotKey: lotKey,
			BatchBusinessID: &batchID,
		}},
	})
	return err
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// handleDispatchCreated confirms the open pick list of every order a DMS
// dispatch or a dispatched logistics shipment carries. A dispatch loads several orders onto one truck, so DMS
// sends them as order_refs; a single order_ref / order_id is still accepted.
// Until DMS sent order_refs the event held only {id, truckId}, so no dispatch
// ever confirmed a pick list.
func (c *Consumer) handleDispatchCreated(ctx context.Context, data map[string]any) error {
	dispatchID, _ := strField(data, "dispatch_id")
	if dispatchID == "" {
		dispatchID, _ = strField(data, "id")
	}
	refs := dispatchOrderRefs(data)
	if len(refs) == 0 {
		log.Printf("warehouse consumer: dispatch %q carries no order reference; no pick list confirmed", dispatchID)
		return nil
	}
	for _, ref := range refs {
		if err := c.store.HandleDispatchCreated(ctx, dispatchID, ref); err != nil {
			return fmt.Errorf("dispatch %s order %s: %w", dispatchID, ref, err)
		}
	}
	return nil
}

// dispatchOrderRefs reads the orders of a dispatch event: order_refs (or
// order_ids) as a list, else the single order_ref / order_id. Blanks and
// repeats are dropped; order is kept.
func dispatchOrderRefs(data map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, key := range []string{"order_refs", "order_ids"} {
		switch v := data[key].(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					add(s)
				}
			}
		case []string:
			for _, s := range v {
				add(s)
			}
		}
	}
	for _, key := range []string{"order_ref", "order_id"} {
		if s, ok := strField(data, key); ok {
			add(s)
		}
	}
	return out
}

func strField(data map[string]any, key string) (string, bool) {
	v, ok := data[key]
	if !ok {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, t != ""
	default:
		return "", false
	}
}

func numField(data map[string]any, key string) float64 {
	v, ok := data[key]
	if !ok {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	default:
		return 0
	}
}

func uniqueTopics(parts ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// firstStrField is the first of keys holding a non-blank string.
func firstStrField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := strField(m, k); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
