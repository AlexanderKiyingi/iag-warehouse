package store

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
)

// ReceivedUnit is one machine on a receipt line: the tag put on it, and its
// maker's serial number.
type ReceivedUnit struct {
	LineID uuid.UUID
	Tag    string
	Serial string
}

// SetReceiptAssets says whether receipts make assets until Settings says so
// (RECEIPTS_CREATE_ASSETS; see ReceivedAssetsSetting).
func (s *Store) SetReceiptAssets(on bool) { s.receiptAssets = on }

// lineIsAssetSQL is true for a receipt line that is received as assets: its
// category is marked, it came from a purchase order's goods receipt, and
// procurement said where its value was booked. $BASE is the base currency. The
// least cost is in base currency, so it is not applied to a price in another
// one, nor to a line with no price.
func lineIsAssetSQL(base string) string {
	return `(COALESCE(sc.fixed_asset, false) AND r.grn_event_id <> '' AND COALESCE(r.po_id, '') <> '' AND rl.grn_stockable IS NOT NULL
		AND (rl.unit_cost = 0 OR r.currency NOT IN ('', ` + base + `) OR rl.unit_cost >= sc.fixed_asset_min_cost))`
}

// A tag goes into web addresses and onto labels.
var (
	moneyShape    = regexp.MustCompile(`^\d{1,15}(\.\d{1,2})?$`)
	assetTagShape = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._-]{0,63}$`)
)

// NormalizeAssetTag upper-cases a tag, as Finance's are, and checks its shape.
func NormalizeAssetTag(tag string) (string, error) {
	t := strings.ToUpper(strings.TrimSpace(tag))
	if !assetTagShape.MatchString(t) {
		return "", fmt.Errorf("%w: an asset tag is letters, digits, dots and dashes with no spaces, at most 64: %q", ErrInvalidArgument, strings.TrimSpace(tag))
	}
	return t, nil
}

// splitCost shares a line's value between its n units to the cent, the last one
// taking what rounding leaves, so the units add up to the line. The amounts are
// written out as decimals ("33.33").
func splitCost(qty, unitCost float64, n int) []string {
	total := int64(math.Round(qty * unitCost * 100))
	each := total / int64(n)
	out := make([]string, n)
	for i := range out {
		c := each
		if i == n-1 {
			c = total - each*int64(n-1)
		}
		out[i] = fmt.Sprintf("%d.%02d", c/100, c%100)
	}
	return out
}

// checkReceivedUnits matches the tags sent with a posting to the lines that
// need them: one tag per unit, no tag twice, none on an ordinary line.
func checkReceivedUnits(need map[uuid.UUID]receiptAssetLine, units []ReceivedUnit) (map[uuid.UUID][]ReceivedUnit, error) {
	out := map[uuid.UUID][]ReceivedUnit{}
	seen := map[string]bool{}
	for _, u := range units {
		line, ok := need[u.LineID]
		if !ok {
			return nil, fmt.Errorf("%w: tag %q is for a line that is not received as assets", ErrInvalidArgument, u.Tag)
		}
		tag, err := NormalizeAssetTag(u.Tag)
		if err != nil {
			return nil, err
		}
		if seen[tag] {
			return nil, fmt.Errorf("%w: tag %s is given twice", ErrInvalidArgument, tag)
		}
		seen[tag] = true
		out[line.id] = append(out[line.id], ReceivedUnit{LineID: u.LineID, Tag: tag, Serial: strings.TrimSpace(u.Serial)})
	}
	for _, l := range need {
		if l.qty != math.Trunc(l.qty) {
			return nil, fmt.Errorf("%w: %s is received as assets, so its quantity must be a whole number, not %g", ErrInvalidArgument, l.name, l.qty)
		}
		if n := len(out[l.id]); n != int(l.qty) {
			return nil, fmt.Errorf("%w: %s needs an asset tag for each unit: %d of %d given", ErrInvalidArgument, l.name, n, int(l.qty))
		}
	}
	return out, nil
}

// receiptAssetLine is a receipt line received as assets.
type receiptAssetLine struct {
	id, itemID, binID uuid.UUID
	qty, unitCost     float64
	stockable         bool
	sku, name         string
	category, site    string
}

// receiptHeader is what an asset needs to know of its receipt.
type receiptHeader struct {
	id                                          uuid.UUID
	no, grnID, poID, supplier, currency, grnEvt string
}

// receiptAssetLinesTx reads the draft's lines that are received as assets.
func (s *Store) receiptAssetLinesTx(ctx context.Context, tx pgx.Tx, receiptID uuid.UUID) (receiptHeader, map[uuid.UUID]receiptAssetLine, error) {
	h, out := receiptHeader{id: receiptID}, map[uuid.UUID]receiptAssetLine{}
	if on, err := s.receivedAssetsSetting(ctx, tx); err != nil {
		return h, nil, err
	} else if !on.Enabled {
		return h, out, nil
	}
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(receipt_no, ''), COALESCE(grn_id, ''), COALESCE(po_id, ''), COALESCE(supplier, ''), currency, grn_event_id
		FROM wh_receipts WHERE id = $1`, receiptID).Scan(&h.no, &h.grnID, &h.poID, &h.supplier, &h.currency, &h.grnEvt); err != nil {
		return h, nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT rl.id, rl.item_id, rl.bin_id, rl.qty, rl.unit_cost, rl.grn_stockable, i.sku, i.name, sc.name, f.name
		FROM wh_receipt_lines rl
		JOIN wh_receipts r ON r.id = rl.receipt_id
		JOIN wh_items i ON i.id = rl.item_id
		LEFT JOIN wh_stock_categories sc ON sc.code = i.category_code
		JOIN wh_bins b ON b.id = rl.bin_id
		JOIN wh_zones z ON z.id = b.zone_id
		JOIN wh_facilities f ON f.id = z.facility_id
		WHERE rl.receipt_id = $1 AND `+lineIsAssetSQL("$2"), receiptID, s.baseCurrency)
	if err != nil {
		return h, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l receiptAssetLine
		if err := rows.Scan(&l.id, &l.itemID, &l.binID, &l.qty, &l.unitCost, &l.stockable, &l.sku, &l.name, &l.category, &l.site); err != nil {
			return h, nil, err
		}
		out[l.id] = l
	}
	return h, out, rows.Err()
}

// receiveAssetsTx makes the assets of one line, in the bin it was received
// into, and tells Finance what each one cost. They are not added to stock: the
// asset is the unit, and counting both would count the machine twice.
func (s *Store) receiveAssetsTx(ctx context.Context, tx pgx.Tx, h receiptHeader, l receiptAssetLine, units []ReceivedUnit, actorID *uuid.UUID) error {
	if s.bus == nil || !s.bus.Enabled() {
		return fmt.Errorf("%w: events are switched off, so Finance cannot be told about these assets; nothing was posted", ErrConflict)
	}
	costs := splitCost(l.qty, l.unitCost, len(units))
	currency := h.currency
	if currency == "" {
		currency = s.baseCurrency
	}
	for i, u := range units {
		var serial *string
		if u.Serial != "" {
			serial = &u.Serial
		}
		var id uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO wh_assets (asset_tag, serial_no, item_id, current_bin_id, condition, attrs, receipt_line_id, finance_state, finance_asset_ref, finance_at)
			VALUES ($1, $2, $3, $4, 'good', $5, $6, 'claimed', $1, NOW()) RETURNING id`,
			u.Tag, serial, l.itemID, l.binID, map[string]any{"receipt_no": h.no, "po_id": h.poID}, l.id).Scan(&id)
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: tag %s is already on another asset in Stores", ErrConflict, u.Tag)
		}
		if err != nil {
			return err
		}
		if _, err := s.insertMovementTx(ctx, tx, movementInput{
			MovementType: models.MovementAssetCheckin, ItemID: &l.itemID, ToBinID: &l.binID, Qty: 1,
			RefType: refType("asset"), RefID: &id, ActorID: actorID,
			Attrs: map[string]any{"asset_tag": u.Tag, "receipt_no": h.no},
		}); err != nil {
			return err
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeAssetReceived, map[string]any{
			"asset_tag": u.Tag, "serial_no": u.Serial, "item_id": l.itemID.String(), "sku": l.sku, "item_name": l.name,
			"category": l.category, "site": l.site, "receipt_id": h.id.String(), "receipt_no": h.no,
			"grn_id": h.grnID, "grn_event_id": h.grnEvt, "po_id": h.poID, "supplier": h.supplier,
			"cost": costs[i], "currency": currency, "stockable": l.stockable,
		}, u.Tag); err != nil {
			return err
		}
	}
	return nil
}

// receiptAssetTags are the tags of the assets a receipt made of an item.
func receiptAssetTags(ctx context.Context, tx pgx.Tx, receiptID, itemID uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.asset_tag FROM wh_assets a JOIN wh_receipt_lines rl ON rl.id = a.receipt_line_id
		WHERE rl.receipt_id = $1 AND rl.item_id = $2 AND a.disposed_at IS NULL ORDER BY a.asset_tag`, receiptID, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
