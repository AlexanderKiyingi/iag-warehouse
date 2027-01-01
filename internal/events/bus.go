package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/segmentio/kafka-go"

	"iag-warehouse/backend/internal/deptnames"
	"iag-warehouse/backend/internal/outbox"
)

const (
	SpecVersion = "1.0"
	Source      = "iag.warehouse"
	TopicOps    = "iag.operations"

	TypeReceiptPosted      = "warehouse.receipt.posted"
	TypeIssuePosted        = "warehouse.issue.posted"
	TypeTransferCompleted  = "warehouse.transfer.completed"
	TypeProductionConsumed = "warehouse.production.consumed"
	TypeProductionOutput   = "warehouse.production.output"
	TypePickConfirmed      = "warehouse.pick.confirmed"
	TypeAssetCheckedOut    = "warehouse.asset.checked_out"
	TypeAssetCheckedIn     = "warehouse.asset.checked_in"
	TypeAssetDisposed      = "warehouse.asset.disposed"
	TypeAssetReceived      = "warehouse.asset.received"
	TypeStockBelowMinimum  = "warehouse.stock.below_minimum"
	TypeMovementPosted     = "warehouse.movement.posted"
	TypeAlertRaised        = "warehouse.alert.raised"

	// Execution layer.
	TypeCountApproved = "warehouse.count.approved"
	TypeSlipIssued    = "warehouse.slip.issued"
	TypeSlipReleased  = "warehouse.slip.released"
	TypeSlipReturned  = "warehouse.slip.returned"

	// TypeDepartmentTransferred: stock moved from one department to another
	// in place (migration 043).
	TypeDepartmentTransferred = "warehouse.department_transfer.completed"

	// TypeLandedCostApplied: what became of a landed cost, per goods receipt
	// (migration 061). Finance books its figures.
	TypeLandedCostApplied = "warehouse.landed_cost.applied"
)

type PlatformEvent struct {
	ID            string         `json:"id"`
	Type          string         `json:"type"`
	Time          string         `json:"time"`
	Source        string         `json:"source"`
	SpecVersion   string         `json:"specversion"`
	CorrelationID string         `json:"correlationId,omitempty"`
	CausationID   string         `json:"causationId,omitempty"`
	Data          map[string]any `json:"data"`
}

type Bus struct {
	writer  *kafka.Writer
	enabled bool
	outbox  *outbox.Store
	// deptNames labels department codes on outgoing events (migration 044):
	// every department / to_department / from_department in an event's data
	// gains a *_name beside it. Nil leaves events as built.
	deptNames func(ctx context.Context) deptnames.Namer
}

// SetDepartmentNames sets how department codes on events are named.
func (b *Bus) SetDepartmentNames(names func(ctx context.Context) deptnames.Namer) {
	if b != nil {
		b.deptNames = names
	}
}

func (b *Bus) nameDepartments(ctx context.Context, data map[string]any) {
	if b.deptNames != nil && data != nil {
		deptnames.Annotate(data, b.deptNames(ctx))
	}
}

type Config struct {
	Brokers []string
	Enabled bool
}

func New(cfg Config) *Bus {
	if !cfg.Enabled || len(cfg.Brokers) == 0 {
		return &Bus{enabled: false}
	}
	return &Bus{
		enabled: true,
		writer: &kafka.Writer{
			Addr:         kafka.TCP(cfg.Brokers...),
			Topic:        TopicOps,
			Balancer:     &kafka.LeastBytes{},
			RequiredAcks: kafka.RequireAll,
			Transport:    &kafka.Transport{ClientID: Source},
		},
	}
}

func (b *Bus) SetOutbox(store *outbox.Store) {
	if b != nil {
		b.outbox = store
	}
}

func (b *Bus) Enabled() bool { return b != nil && b.enabled }

func (b *Bus) Close() error {
	if b == nil || !b.enabled || b.writer == nil {
		return nil
	}
	return b.writer.Close()
}

func (b *Bus) Publish(ctx context.Context, eventType string, data map[string]any, key string) {
	if b == nil || !b.enabled {
		return
	}
	b.nameDepartments(ctx, data)
	evt := PlatformEvent{
		ID:          uuid.NewString(),
		Type:        eventType,
		Time:        time.Now().UTC().Format(time.RFC3339Nano),
		Source:      Source,
		SpecVersion: SpecVersion,
		Data:        data,
	}
	if b.outbox != nil {
		if err := b.outbox.Enqueue(ctx, eventType, key, evt); err != nil {
			slog.Warn("warehouse event enqueue failed", "type", eventType, "err", err)
		}
		return
	}
	if err := b.publishDirect(ctx, evt, key); err != nil {
		slog.Warn("warehouse event publish failed", "type", eventType, "err", err)
	}
}

func (b *Bus) PublishTx(ctx context.Context, tx pgx.Tx, eventType string, data map[string]any, key string) error {
	if b == nil || !b.enabled {
		return nil
	}
	b.nameDepartments(ctx, data)
	evt := PlatformEvent{
		ID:          uuid.NewString(),
		Type:        eventType,
		Time:        time.Now().UTC().Format(time.RFC3339Nano),
		Source:      Source,
		SpecVersion: SpecVersion,
		Data:        data,
	}
	body, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO wh_event_outbox (event_type, event_key, payload)
		VALUES ($1, $2, $3::jsonb)
	`, eventType, nullableKey(key), body)
	return err
}

func (b *Bus) DispatchOutbox(ctx context.Context, row outbox.Row) error {
	if !b.enabled || b.writer == nil {
		return nil
	}
	var evt PlatformEvent
	if err := json.Unmarshal(row.Payload, &evt); err != nil {
		return fmt.Errorf("decode outbox payload: %w", err)
	}
	if evt.Type == "" {
		evt.Type = row.EventType
	}
	if evt.ID == "" {
		evt.ID = uuid.NewString()
	}
	if evt.Source == "" {
		evt.Source = Source
	}
	if evt.SpecVersion == "" {
		evt.SpecVersion = SpecVersion
	}
	if evt.Time == "" {
		evt.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	key := row.EventKey
	if key == "" {
		key = evt.ID
	}
	return b.publishDirect(ctx, evt, key)
}

func (b *Bus) publishDirect(ctx context.Context, evt PlatformEvent, key string) error {
	body, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	if key == "" {
		key = evt.ID
	}
	// No Topic on the Message: the writer is dedicated to one topic and already
	// carries it, and kafka-go rejects a Message that sets Topic as well ("Topic
	// must not be specified for both Writer and Message"). It fails before
	// sending, so every publish errored while looking transient to the retry loop.
	return b.writer.WriteMessages(ctx, kafka.Message{
		Key:   []byte(key),
		Value: body,
		Headers: []kafka.Header{
			{Key: "ce-type", Value: []byte(evt.Type)},
			{Key: "ce-source", Value: []byte(evt.Source)},
		},
	})
}

// PublishAlert emits warehouse.alert.raised on iag.operations for the
// notifications policy consumer, using the shared
// {channel,recipient,templateId,variables} envelope.
func (b *Bus) PublishAlert(ctx context.Context, channel, recipient, templateID string, variables map[string]string, key string) {
	b.PublishAlertTo(ctx, channel, "", recipient, templateID, variables, key)
}

// PublishAlertTo addresses a logical audience ("approvals.warehouse") whose
// recipients an administrator maintains centrally, falling back to recipient
// until that audience is routed. Prefer it wherever the destination is a desk
// rather than a specific person: changing who is on the desk then stops being
// a redeploy of this service.
func (b *Bus) PublishAlertTo(ctx context.Context, channel, audience, recipient, templateID string, variables map[string]string, key string) {
	if b == nil || !b.enabled || templateID == "" {
		return
	}
	if recipient == "" && audience == "" {
		warnNoNotifyRecipient()
		return
	}
	vars := map[string]any{}
	for k, v := range variables {
		vars[k] = v
	}
	if channel == "" {
		channel = defaultNotifyChannel()
	}
	data := map[string]any{
		"channel":    channel,
		"recipient":  recipient,
		"templateId": templateID,
		"variables":  vars,
	}
	if audience != "" {
		data["audience"] = audience
	}
	b.Publish(ctx, TypeAlertRaised, data, key)
}

func ParseBrokers(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// NotifyChannel is the channel alerts go out on (NOTIFY_CHANNEL, default email).
func NotifyChannel() string { return defaultNotifyChannel() }

func defaultNotifyChannel() string {
	if ch := strings.TrimSpace(os.Getenv("NOTIFY_CHANNEL")); ch != "" {
		return ch
	}
	return "email"
}

// DefaultNotifyRecipient is the fallback recipient (e.g. the warehouse/ops
// desk) used when an alert has no specific user to address.
func DefaultNotifyRecipient() string {
	return strings.TrimSpace(os.Getenv("NOTIFY_DEFAULT_RECIPIENT"))
}

func nullableKey(s string) any {
	if s == "" {
		return nil
	}
	return s
}

var notifyRecipientWarnOnce sync.Once

// warnNoNotifyRecipient logs once when an alert is dropped for want of a
// recipient. Without it an unset NOTIFY_DEFAULT_RECIPIENT is indistinguishable
// from "no alerts were raised": the emitter returns early, nothing reaches the
// notifications service, and no error appears anywhere.
func warnNoNotifyRecipient() {
	notifyRecipientWarnOnce.Do(func() {
		slog.Warn("warehouse alert dropped: no recipient and NOTIFY_DEFAULT_RECIPIENT is unset; warehouse.alert.raised events will not be emitted")
	})
}
