package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/alvor-technologies/iag-platform-go/uom"
	"log"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/inventory"
	"iag-warehouse/backend/internal/models"
)

type ReceiptLineInput struct {
	ItemID          uuid.UUID
	Qty             float64
	UOM             string
	BinCode         string
	LotKey          string
	BatchBusinessID *string
	UnitCost        float64 // purchase cost per unit (from PO/GRN); 0 = unpriced
	// Department is whose stock the line receives (nil = the item's
	// department; pointer to "" = General).
	Department *string
	// GRNStockable is where procurement booked the line's value: true to stock,
	// false to expense, nil when it did not say.
	GRNStockable *bool
}

type CreateReceiptInput struct {
	ReceiptType string
	SourceRef   *string
	GRNID       *string
	POID        *string
	Supplier    *string
	ReceivedBy  *string
	Notes       *string
	// FacilityID narrows directed putaway to the site the goods actually arrived
	// at, so a delivery to the mill is never directed to a bin in the yard.
	FacilityID *uuid.UUID
	Lines      []ReceiptLineInput
	CreatedBy  *uuid.UUID
	// AllowRestrictedItems lifts the `restricted` item status for a caller
	// holding warehouse.override_item_status. See CreateIssueInput.
	AllowRestrictedItems bool
	// Currency of the lines' unit costs, and the event the goods receipt came
	// in on; both "" on a receipt typed in here.
	Currency, GRNEventID string
	// FXRateToBase is what one unit of Currency is worth; 0 = not known.
	FXRateToBase float64
}

// receiptReadCols selects a receipt plus its computed monetary value (Σ of the
// priced lines) — value is not a stored column.
const receiptReadCols = `id, receipt_no, receipt_type, status, source_ref, grn_id, po_id, supplier, received_by, notes,
	COALESCE((SELECT SUM(rl.qty * rl.unit_cost) FROM wh_receipt_lines rl WHERE rl.receipt_id = wh_receipts.id), 0) AS value,
	posted_at, created_by, created_at, updated_at`

func scanReceiptRow(row pgx.Row) (models.Receipt, error) {
	var r models.Receipt
	err := row.Scan(&r.ID, &r.ReceiptNo, &r.ReceiptType, &r.Status, &r.SourceRef, &r.GRNID, &r.POID,
		&r.Supplier, &r.ReceivedBy, &r.Notes, &r.Value, &r.PostedAt, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func (s *Store) CreateReceipt(ctx context.Context, in CreateReceiptInput) (models.Receipt, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Receipt{}, err
	}
	defer tx.Rollback(ctx)

	// Refuse the delivery before a receipt header exists. Obsolete is the status
	// that earns its keep here: it is how you stop buying a superseded part
	// without stranding the stock still on the shelf.
	itemIDs := make([]uuid.UUID, 0, len(in.Lines))
	for _, line := range in.Lines {
		itemIDs = append(itemIDs, line.ItemID)
	}
	if err := s.assertItemsTransactable(ctx, tx, itemIDs, ItemActionReceive, in.AllowRestrictedItems, in.CreatedBy); err != nil {
		return models.Receipt{}, err
	}

	// The number is minted in this transaction, so a receipt that fails to
	// commit gives its number back and the GR series stays gap-free.
	receiptNo, err := nextDocumentNumber(ctx, tx, "receipt", "GR")
	if err != nil {
		return models.Receipt{}, err
	}

	var receipt models.Receipt
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_receipts (receipt_no, receipt_type, source_ref, grn_id, po_id, supplier, received_by, notes, created_by, currency, grn_event_id, fx_rate_to_base)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($12::numeric, 0))
		RETURNING id, receipt_no, receipt_type, status, source_ref, grn_id, po_id, supplier, received_by, notes, posted_at, created_by, created_at, updated_at`,
		receiptNo, in.ReceiptType, in.SourceRef, in.GRNID, in.POID, in.Supplier, in.ReceivedBy, in.Notes, in.CreatedBy, strings.ToUpper(strings.TrimSpace(in.Currency)), in.GRNEventID, in.FXRateToBase,
	).Scan(&receipt.ID, &receipt.ReceiptNo, &receipt.ReceiptType, &receipt.Status, &receipt.SourceRef, &receipt.GRNID, &receipt.POID, &receipt.Supplier, &receipt.ReceivedBy, &receipt.Notes, &receipt.PostedAt, &receipt.CreatedBy, &receipt.CreatedAt, &receipt.UpdatedAt)
	if err != nil {
		return receipt, err
	}

	for _, line := range in.Lines {
		// Interpret the unit first: a line for 5 "bag" is 300kg of stock, and both
		// the putaway search and the stored quantity have to be the 300.
		conv, err := s.convertToBase(ctx, tx, line.ItemID, line.Qty, line.UOM, uom.Purchase)
		if err != nil {
			return receipt, err
		}
		// The purchase price arrives per purchase unit. Costing works entirely in
		// base units, so rebase it here rather than leaving every downstream
		// valuation to remember that a "case" was priced as a case.
		unitCost := line.UnitCost
		if conv.Factor > 0 {
			unitCost = line.UnitCost / conv.Factor
		}
		lotKey, _ := normalizeKeys(line.LotKey, "")
		dept, err := lineTargetDepartment(ctx, tx, line.ItemID, line.Department)
		if err != nil {
			return receipt, err
		}

		binCode := line.BinCode
		var ruleID *uuid.UUID
		if binCode == "" {
			// No bin named — this is where the system decides instead of recording
			// a decision somebody else already made.
			sug, perr := s.ResolvePutawayBin(ctx, PutawayRequest{
				ItemID:     line.ItemID,
				Qty:        conv.BaseQty,
				LotKey:     lotKey,
				FacilityID: in.FacilityID,
			})
			if perr != nil {
				return receipt, fmt.Errorf("putaway for item %s: %w", line.ItemID, perr)
			}
			binCode = sug.BinCode
			ruleID = sug.RuleID
		}
		bin, _, err := s.GetBinByCode(ctx, binCode)
		if err != nil {
			return receipt, err
		}

		var rl models.ReceiptLine
		err = tx.QueryRow(ctx, `
			INSERT INTO wh_receipt_lines (receipt_id, item_id, qty, uom, bin_id, lot_key, batch_business_id,
				unit_cost, entered_qty, entered_uom, uom_factor, putaway_rule_id, department, grn_stockable)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			RETURNING id, receipt_id, item_id, qty, uom, bin_id, lot_key, batch_business_id,
				entered_qty, entered_uom, uom_factor, putaway_rule_id, department`,
			receipt.ID, line.ItemID, conv.BaseQty, conv.BaseUOM, bin.ID, lotKey, line.BatchBusinessID,
			unitCost, conv.EnteredQty, conv.EnteredUOM, conv.Factor, ruleID, dept, line.GRNStockable,
		).Scan(&rl.ID, &rl.ReceiptID, &rl.ItemID, &rl.Qty, &rl.UOM, &rl.BinID, &rl.LotKey, &rl.BatchBusinessID,
			&rl.EnteredQty, &rl.EnteredUOM, &rl.UOMFactor, &rl.PutawayRuleID, &rl.Department)
		if err != nil {
			return receipt, err
		}
		rl.BinCode = binCode
		receipt.Lines = append(receipt.Lines, rl)
	}

	if err := tx.Commit(ctx); err != nil {
		return receipt, err
	}
	return receipt, nil
}

func (s *Store) ListReceipts(ctx context.Context, status string, limit int) ([]models.Receipt, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows pgx.Rows
	var err error
	if status != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT `+receiptReadCols+`
			FROM wh_receipts WHERE status = $1 ORDER BY created_at DESC LIMIT $2`, status, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT `+receiptReadCols+`
			FROM wh_receipts ORDER BY created_at DESC LIMIT $1`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReceipts(rows)
}

func (s *Store) GetReceipt(ctx context.Context, id uuid.UUID) (models.Receipt, error) {
	r, err := scanReceiptRow(s.pool.QueryRow(ctx, `
		SELECT `+receiptReadCols+`
		FROM wh_receipts WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	asAssets, err := s.GetReceivedAssetsSetting(ctx)
	if err != nil {
		return r, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rl.id, rl.receipt_id, rl.item_id, rl.qty, rl.uom, rl.bin_id, rl.lot_key, rl.batch_business_id,
			rl.entered_qty, rl.entered_uom, rl.uom_factor, rl.putaway_rule_id, b.code, rl.department,
			$2 AND r.status = 'draft' AND `+lineIsAssetSQL("$3")+`,
			COALESCE((SELECT array_agg(a.asset_tag ORDER BY a.asset_tag) FROM wh_assets a WHERE a.receipt_line_id = rl.id), '{}'),
			i.sku, i.name
		FROM wh_receipt_lines rl
		JOIN wh_receipts r ON r.id = rl.receipt_id
		JOIN wh_items i ON i.id = rl.item_id
		LEFT JOIN wh_stock_categories sc ON sc.code = i.category_code
		JOIN wh_bins b ON b.id = rl.bin_id
		WHERE rl.receipt_id = $1`, id, asAssets.Enabled, s.baseCurrency)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var line models.ReceiptLine
		if err := rows.Scan(&line.ID, &line.ReceiptID, &line.ItemID, &line.Qty, &line.UOM, &line.BinID,
			&line.LotKey, &line.BatchBusinessID, &line.EnteredQty, &line.EnteredUOM, &line.UOMFactor,
			&line.PutawayRuleID, &line.BinCode, &line.Department, &line.NeedsAssetTags, &line.AssetTags,
			&line.ItemSKU, &line.ItemName); err != nil {
			return r, err
		}
		r.Lines = append(r.Lines, line)
	}
	return r, rows.Err()
}

// PostReceipt puts a draft's goods into stock. Lines received as assets (see
// lineIsAssetSQL) become assets instead, and need units: a tag for each one.
func (s *Store) PostReceipt(ctx context.Context, receiptID uuid.UUID, actorID *uuid.UUID, units ...ReceivedUnit) (models.Receipt, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Receipt{}, err
	}
	defer tx.Rollback(ctx)

	var status, currency string
	var grnID *string
	var fxRate *float64
	err = tx.QueryRow(ctx, `SELECT status, grn_id, currency, fx_rate_to_base::float8 FROM wh_receipts WHERE id = $1 FOR UPDATE`, receiptID).Scan(&status, &grnID, &currency, &fxRate)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.Receipt{}, ErrNotFound
	}
	if err != nil {
		return models.Receipt{}, err
	}
	// Where these goods came from. A receipt raised against a procurement GRN is
	// already accounted for by procurement.grn.posted — finance accrues the
	// GR/IR from that event — so the movement this posting emits must say so and
	// let finance stand down. Both events booking the same delivery credited
	// GR/IR twice, and the vendor invoice only ever clears it once.
	sourceDocType := ""
	if grnID != nil && strings.TrimSpace(*grnID) != "" {
		sourceDocType = inventory.SourceDocProcurementGRN
	}
	if status == models.ReceiptPosted {
		return s.GetReceipt(ctx, receiptID)
	}
	if status != models.ReceiptDraft {
		return models.Receipt{}, ErrConflict
	}

	header, assetLines, err := s.receiptAssetLinesTx(ctx, tx, receiptID)
	if err != nil {
		return models.Receipt{}, err
	}
	tagged, err := checkReceivedUnits(assetLines, units)
	if err != nil {
		return models.Receipt{}, err
	}

	rows, err := tx.Query(ctx, `
		SELECT rl.id, rl.item_id, rl.qty, rl.bin_id, rl.lot_key, rl.batch_business_id, i.sku, rl.unit_cost, rl.department
		FROM wh_receipt_lines rl
		JOIN wh_items i ON i.id = rl.item_id
		WHERE rl.receipt_id = $1`, receiptID)
	if err != nil {
		return models.Receipt{}, err
	}
	type lineRow struct {
		id       uuid.UUID
		itemID   uuid.UUID
		qty      float64
		binID    uuid.UUID
		lotKey   string
		batchID  *string
		sku      string
		unitCost float64
		dept     string
	}
	var lines []lineRow
	for rows.Next() {
		var l lineRow
		if err := rows.Scan(&l.id, &l.itemID, &l.qty, &l.binID, &l.lotKey, &l.batchID, &l.sku, &l.unitCost, &l.dept); err != nil {
			rows.Close()
			return models.Receipt{}, err
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return models.Receipt{}, err
	}

	// Stock is valued in the base currency. A price in another one is converted,
	// or left out when nobody said what the currency is worth: 5 dollars must
	// never be averaged in as 5 shillings.
	toBase := 1.0
	if s.baseCurrency != "" && currency != "" && !strings.EqualFold(currency, s.baseCurrency) {
		toBase = 0
		if fxRate != nil {
			toBase = *fxRate
		} else if s.costingEnabled {
			log.Printf("WARNING warehouse: receipt %s is priced in %s with no rate to %s: its cost is left out of stock value", receiptID, currency, s.baseCurrency)
		}
	}

	refType := refType("receipt")
	var eventLines []map[string]any
	for _, l := range lines {
		lotKey, serialKey := normalizeKeys(l.lotKey, "")
		if al, ok := assetLines[l.id]; ok {
			if err := s.receiveAssetsTx(ctx, tx, header, al, tagged[l.id], actorID); err != nil {
				return models.Receipt{}, err
			}
			tags := make([]string, 0, len(tagged[l.id]))
			for _, u := range tagged[l.id] {
				tags = append(tags, u.Tag)
			}
			eventLines = append(eventLines, map[string]any{
				"item_id": l.itemID.String(), "sku": l.sku, "qty": l.qty, "lot_key": lotKey, "department": l.dept, "asset_tags": tags,
			})
			continue
		}
		// Recompute moving-average cost BEFORE applying this line's quantity, so
		// on-hand reflects the pre-receipt balance (no-op when costing is off or
		// the line is unpriced).
		cost, err := s.applyReceiptCostTx(ctx, tx, l.itemID, l.qty, l.unitCost*toBase, receiptID.String())
		if err != nil {
			return models.Receipt{}, err
		}
		if err := s.adjustBalanceTx(ctx, tx, balanceKey{l.itemID, l.binID, lotKey, serialKey, l.dept}, l.qty, models.StatusAvailable); err != nil {
			return models.Receipt{}, err
		}
		movID, err := s.insertMovementTx(ctx, tx, movementInput{
			MovementType:    models.MovementReceipt,
			ItemID:          &l.itemID,
			ToBinID:         &l.binID,
			Qty:             l.qty,
			LotKey:          lotKey,
			SerialKey:       serialKey,
			RefType:         refType,
			RefID:           &receiptID,
			BatchBusinessID: l.batchID,
			ActorID:         actorID,
			Department:      l.dept,
		})
		if err != nil {
			return models.Receipt{}, err
		}
		if err := s.emitInventoryMovement(ctx, tx, movID, models.MovementReceipt, l.itemID, l.sku, nil, &l.binID, l.qty, lotKey, serialKey, l.batchID, cost, sourceDocType); err != nil {
			return models.Receipt{}, err
		}
		eventLines = append(eventLines, map[string]any{
			"item_id":    l.itemID.String(),
			"sku":        l.sku,
			"qty":        l.qty,
			"lot_key":    lotKey,
			"department": l.dept,
		})
	}

	_, err = tx.Exec(ctx, `UPDATE wh_receipts SET status = 'posted', posted_at = NOW(), updated_at = NOW() WHERE id = $1`, receiptID)
	if err != nil {
		return models.Receipt{}, err
	}
	if sourceDocType != "" {
		if err := s.applyWaitingLandedCostsTx(ctx, tx, *grnID); err != nil {
			return models.Receipt{}, err
		}
	}

	if s.bus != nil && s.bus.Enabled() {
		data := map[string]any{"receipt_id": receiptID.String(), "lines": eventLines}
		if err := s.bus.PublishTx(ctx, tx, events.TypeReceiptPosted, data, receiptID.String()); err != nil {
			return models.Receipt{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return models.Receipt{}, err
	}
	return s.GetReceipt(ctx, receiptID)
}

func (s *Store) CreateReceiptFromGRN(ctx context.Context, grnID, poID string, lines []ReceiptLineInput, createdBy *uuid.UUID) (models.Receipt, error) {
	return s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "grn",
		SourceRef:   strPtr("procurement"),
		GRNID:       strPtr(grnID),
		POID:        strPtr(poID),
		Lines:       lines,
		CreatedBy:   createdBy,
	})
}

func (s *Store) LinkExternalRef(ctx context.Context, sourceService, sourceType, sourceID, targetType string, targetID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO wh_external_refs (source_service, source_type, source_id, target_type, target_id)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (source_service, source_type, source_id) DO NOTHING`,
		sourceService, sourceType, sourceID, targetType, targetID)
	return err
}

func scanReceipts(rows pgx.Rows) ([]models.Receipt, error) {
	out := []models.Receipt{}
	for rows.Next() {
		r, err := scanReceiptRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UnmatchedGRNLine is a line of a procurement GRN the warehouse could not tie
// to an item: its SKU names no item, or its item id is malformed, or it names
// no item at all. It is not received; the draft receipt says so in its notes.
type UnmatchedGRNLine struct {
	SKU    string  `json:"sku,omitempty"`
	ItemID string  `json:"item_id,omitempty"`
	Qty    float64 `json:"qty"`
	UOM    string  `json:"uom,omitempty"`
	Reason string  `json:"reason"`
}

// UnmatchedGRNNotes is the receipt note listing lines that were not received.
// It leads with "NOT RECEIVED" so it stands out wherever notes are shown.
func UnmatchedGRNNotes(grnID string, unmatched []UnmatchedGRNLine) string {
	if len(unmatched) == 0 {
		return ""
	}
	parts := make([]string, 0, len(unmatched))
	for _, u := range unmatched {
		what := u.SKU
		if what == "" {
			what = u.ItemID
		}
		if what == "" {
			what = "a line with no item"
		}
		qty := strconv.FormatFloat(u.Qty, 'f', -1, 64)
		if u.UOM != "" {
			qty += " " + u.UOM
		}
		parts = append(parts, fmt.Sprintf("%s × %s (%s)", what, qty, u.Reason))
	}
	return fmt.Sprintf("NOT RECEIVED: %d line(s) on GRN %s could not be matched to an item: %s. "+
		"Correct the SKU in procurement or create the item, then receive these on a separate receipt.",
		len(unmatched), grnID, strings.Join(parts, "; "))
}

// GRNSource is what procurement's event says of the receipt as a whole.
type GRNSource struct {
	EventID, Currency string
	FXRateToBase      float64 // 0 = not said
}

// CreateDraftReceiptFromGRNEvent raises the draft receipt for a posted GRN,
// once per GRN. Lines the consumer could not match are listed in its notes
// rather than dropped without a trace.
func (s *Store) CreateDraftReceiptFromGRNEvent(ctx context.Context, grnID string, poID string, lines []ReceiptLineInput, unmatched []UnmatchedGRNLine, src GRNSource) (models.Receipt, error) {
	var existing uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT target_id FROM wh_external_refs
		WHERE source_service = 'iag-procurement' AND source_type = 'grn' AND source_id = $1`,
		grnID).Scan(&existing)
	if err == nil {
		return s.GetReceipt(ctx, existing)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return models.Receipt{}, err
	}
	var notes *string
	if n := UnmatchedGRNNotes(grnID, unmatched); n != "" {
		notes = &n
	}
	r, err := s.CreateReceipt(ctx, CreateReceiptInput{
		ReceiptType: "grn",
		SourceRef:   strPtr("procurement"),
		GRNID:       strPtr(grnID),
		POID:        strPtr(poID),
		Notes:       notes,
		Lines:       lines,
		Currency:    src.Currency,
		GRNEventID:  src.EventID,

		FXRateToBase: src.FXRateToBase,
	})
	if err != nil {
		return r, err
	}
	_ = s.LinkExternalRef(ctx, "iag-procurement", "grn", grnID, "receipt", r.ID)
	return r, nil
}
