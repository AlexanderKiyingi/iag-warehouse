package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/models"
)

type PickLineInput struct {
	ItemID  uuid.UUID
	Qty     float64
	BinCode string
	LotKey  string
	// Department is whose stock the line picks (nil = the item's department;
	// pointer to "" = General). Its own stock is reserved first, then General.
	Department *string
}

type CreatePickListInput struct {
	OrderRef  *string
	Notes     *string
	Lines     []PickLineInput
	CreatedBy *uuid.UUID
}

func (s *Store) CreatePickList(ctx context.Context, in CreatePickListInput) (models.PickList, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.PickList{}, err
	}
	defer tx.Rollback(ctx)

	var pl models.PickList
	err = tx.QueryRow(ctx, `
		INSERT INTO wh_pick_lists (order_ref, notes, created_by)
		VALUES ($1, $2, $3)
		RETURNING id, status, order_ref, notes, confirmed_at, created_by, created_at, updated_at`,
		in.OrderRef, in.Notes, in.CreatedBy,
	).Scan(&pl.ID, &pl.Status, &pl.OrderRef, &pl.Notes, &pl.ConfirmedAt, &pl.CreatedBy, &pl.CreatedAt, &pl.UpdatedAt)
	if err != nil {
		return pl, err
	}

	for i, line := range in.Lines {
		// request_line is the line's place in the request (1-based): a line
		// that needs both its department's stock and General comes back as
		// two pick lines, and this is how the caller matches them up.
		requestLine := i + 1
		bin, _, err := s.GetBinByCode(ctx, line.BinCode)
		if err != nil {
			return pl, err
		}
		lotKey, _ := normalizeKeys(line.LotKey, "")
		dept, err := lineDepartment(ctx, tx, line.ItemID, line.Department)
		if err != nil {
			return pl, err
		}
		// Reserve the stock now so it can't be issued or picked twice while this
		// list is open. Fails the whole pick if free stock can't cover the line.
		// The line's department goes first, then General; a line that needs
		// both becomes one pick line per department, so confirming or
		// cancelling each one touches exactly the stock it reserved.
		key := balanceKey{line.ItemID, bin.ID, lotKey, "", dept}
		draws, err := s.planPoolsTx(ctx, tx, key, line.Qty, true)
		if err != nil {
			return pl, err
		}
		for _, d := range draws {
			key.Department = d.Department
			if err := s.reserveBalanceTx(ctx, tx, key, d.Qty); err != nil {
				return pl, err
			}
			var pline models.PickLine
			err = tx.QueryRow(ctx, `
				INSERT INTO wh_pick_lines (pick_list_id, item_id, qty, bin_id, lot_key, department, request_line)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				RETURNING id, pick_list_id, item_id, qty, bin_id, lot_key, department, picked_qty, request_line`,
				pl.ID, line.ItemID, d.Qty, bin.ID, lotKey, d.Department, requestLine,
			).Scan(&pline.ID, &pline.PickListID, &pline.ItemID, &pline.Qty, &pline.BinID, &pline.LotKey, &pline.Department, &pline.PickedQty, &pline.RequestLine)
			if err != nil {
				return pl, err
			}
			pl.Lines = append(pl.Lines, pline)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return pl, err
	}
	return pl, nil
}

func (s *Store) ConfirmPickList(ctx context.Context, pickListID uuid.UUID, actorID *uuid.UUID) (models.PickList, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.PickList{}, err
	}
	defer tx.Rollback(ctx)

	var status string
	var orderRef *string
	err = tx.QueryRow(ctx, `SELECT status, order_ref FROM wh_pick_lists WHERE id = $1 FOR UPDATE`, pickListID).Scan(&status, &orderRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.PickList{}, ErrNotFound
	}
	if err != nil {
		return models.PickList{}, err
	}
	if status == "confirmed" {
		return s.getPickList(ctx, pickListID)
	}

	rows, err := tx.Query(ctx, `
		SELECT pl.item_id, pl.qty, pl.bin_id, pl.lot_key, i.sku, pl.picked_set, pl.picked_qty, pl.department
		FROM wh_pick_lines pl JOIN wh_items i ON i.id = pl.item_id
		WHERE pl.pick_list_id = $1`, pickListID)
	if err != nil {
		return models.PickList{}, err
	}
	type lineRow struct {
		itemID, binID uuid.UUID
		qty           float64
		lotKey, sku   string
		pickedSet     bool
		pickedQty     float64
		dept          string
	}
	var lines []lineRow
	var eventLines []map[string]any
	for rows.Next() {
		var l lineRow
		if err := rows.Scan(&l.itemID, &l.qty, &l.binID, &l.lotKey, &l.sku, &l.pickedSet, &l.pickedQty, &l.dept); err != nil {
			rows.Close()
			return models.PickList{}, err
		}
		lines = append(lines, l)
	}
	rows.Close()

	refTypePick := refType("pick_list")
	for _, l := range lines {
		lotKey, _ := normalizeKeys(l.lotKey, "")
		// What actually leaves the bin is what the picker recorded. A line nobody
		// scanned falls back to its full quantity, which is exactly how confirm
		// behaved before short picks existed, so lists raised by callers that know
		// nothing about scanning still confirm the way they always did.
		picked := l.qty
		if l.pickedSet {
			picked = l.pickedQty
		}
		if picked > 0 {
			// Consume the reservation made at pick creation: removes on-hand and
			// releases the held quantity in one step.
			if err := s.consumeReservedTx(ctx, tx, balanceKey{l.itemID, l.binID, lotKey, "", l.dept}, picked); err != nil {
				return models.PickList{}, err
			}
			movID, err := s.insertMovementTx(ctx, tx, movementInput{
				MovementType: models.MovementPick,
				ItemID:       &l.itemID,
				FromBinID:    &l.binID,
				Qty:          picked,
				LotKey:       lotKey,
				RefType:      refTypePick,
				RefID:        &pickListID,
				ActorID:      actorID,
				Department:   l.dept,
			})
			if err != nil {
				return models.PickList{}, err
			}
			// A pick is an internal allocation, not a costed goods-out event (the
			// subsequent issue/dispatch carries COGS), so it emits no valuation.
			if err := s.emitInventoryMovement(ctx, tx, movID, models.MovementPick, l.itemID, l.sku, &l.binID, nil, picked, lotKey, "", nil, movementCost{}, ""); err != nil {
				return models.PickList{}, err
			}
		}
		// Whatever was reserved but not picked has to go back to free stock here.
		// A reservation left behind on a closed list is stock that silently stops
		// existing for everyone else.
		if short := l.qty - picked; short > 0 {
			if err := s.releaseReservationTx(ctx, tx, balanceKey{l.itemID, l.binID, lotKey, "", l.dept}, short); err != nil {
				return models.PickList{}, err
			}
		}
		eventLines = append(eventLines, map[string]any{
			"item_id":     l.itemID.String(),
			"sku":         l.sku,
			"qty":         picked,
			"ordered_qty": l.qty,
			"short_qty":   l.qty - picked,
			"lot_key":     lotKey,
			"department":  l.dept,
		})
	}

	_, err = tx.Exec(ctx, `
		UPDATE wh_pick_lists SET status = 'confirmed', confirmed_at = NOW(), updated_at = NOW() WHERE id = $1`, pickListID)
	if err != nil {
		return models.PickList{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE wh_pick_lines SET picked_qty = qty WHERE pick_list_id = $1 AND NOT picked_set`, pickListID)
	if err != nil {
		return models.PickList{}, err
	}

	if s.bus != nil && s.bus.Enabled() {
		data := map[string]any{
			"pick_list_id": pickListID.String(),
			"order_ref":    orderRef,
			"lines":        eventLines,
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypePickConfirmed, data, pickListID.String()); err != nil {
			return models.PickList{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return models.PickList{}, err
	}
	return s.getPickList(ctx, pickListID)
}

// CancelPickList releases the stock reserved by an open pick list and marks it
// cancelled. Idempotent (a second cancel returns the already-cancelled list);
// a confirmed list cannot be cancelled (its stock is already consumed).
func (s *Store) CancelPickList(ctx context.Context, pickListID uuid.UUID, actorID *uuid.UUID) (models.PickList, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.PickList{}, err
	}
	defer tx.Rollback(ctx)

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM wh_pick_lists WHERE id = $1 FOR UPDATE`, pickListID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.PickList{}, ErrNotFound
	}
	if err != nil {
		return models.PickList{}, err
	}
	if status == "cancelled" {
		return s.getPickList(ctx, pickListID)
	}
	if status == "confirmed" {
		return models.PickList{}, ErrConflict
	}

	rows, err := tx.Query(ctx, `SELECT item_id, qty, bin_id, lot_key, department FROM wh_pick_lines WHERE pick_list_id = $1`, pickListID)
	if err != nil {
		return models.PickList{}, err
	}
	type lineRow struct {
		itemID, binID uuid.UUID
		qty           float64
		lotKey        string
		dept          string
	}
	var lines []lineRow
	for rows.Next() {
		var l lineRow
		if err := rows.Scan(&l.itemID, &l.qty, &l.binID, &l.lotKey, &l.dept); err != nil {
			rows.Close()
			return models.PickList{}, err
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return models.PickList{}, err
	}

	for _, l := range lines {
		lotKey, _ := normalizeKeys(l.lotKey, "")
		if err := s.releaseReservationTx(ctx, tx, balanceKey{l.itemID, l.binID, lotKey, "", l.dept}, l.qty); err != nil {
			return models.PickList{}, err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE wh_pick_lists SET status = 'cancelled', updated_at = NOW() WHERE id = $1`, pickListID); err != nil {
		return models.PickList{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return models.PickList{}, err
	}
	return s.getPickList(ctx, pickListID)
}

func (s *Store) ListPickLists(ctx context.Context, status string, limit int) ([]models.PickList, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows pgx.Rows
	var err error
	if status != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, status, order_ref, notes, confirmed_at, created_by, created_at, updated_at
			FROM wh_pick_lists WHERE status = $1 ORDER BY created_at DESC LIMIT $2`, status, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, status, order_ref, notes, confirmed_at, created_by, created_at, updated_at
			FROM wh_pick_lists ORDER BY created_at DESC LIMIT $1`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.PickList
	for rows.Next() {
		var pl models.PickList
		if err := rows.Scan(&pl.ID, &pl.Status, &pl.OrderRef, &pl.Notes, &pl.ConfirmedAt, &pl.CreatedBy, &pl.CreatedAt, &pl.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, pl)
	}
	return out, rows.Err()
}

func (s *Store) GetPickList(ctx context.Context, id uuid.UUID) (models.PickList, error) {
	return s.getPickList(ctx, id)
}

func (s *Store) getPickList(ctx context.Context, id uuid.UUID) (models.PickList, error) {
	var pl models.PickList
	err := s.pool.QueryRow(ctx, `
		SELECT id, status, order_ref, notes, confirmed_at, created_by, created_at, updated_at
		FROM wh_pick_lists WHERE id = $1`, id,
	).Scan(&pl.ID, &pl.Status, &pl.OrderRef, &pl.Notes, &pl.ConfirmedAt, &pl.CreatedBy, &pl.CreatedAt, &pl.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return pl, ErrNotFound
	}
	if err != nil {
		return pl, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT pl.id, pl.pick_list_id, pl.item_id, pl.qty, pl.bin_id, pl.lot_key, pl.picked_qty,
			pl.picked_set, pl.picked_by, pl.picked_at, pl.short_reason, i.sku, b.code, pl.department, pl.request_line
		FROM wh_pick_lines pl
		JOIN wh_items i ON i.id = pl.item_id
		JOIN wh_bins b ON b.id = pl.bin_id
		WHERE pl.pick_list_id = $1
		ORDER BY b.code, i.sku, pl.request_line NULLS LAST, pl.department DESC`, id)
	if err != nil {
		return pl, err
	}
	defer rows.Close()
	for rows.Next() {
		var line models.PickLine
		if err := rows.Scan(&line.ID, &line.PickListID, &line.ItemID, &line.Qty, &line.BinID, &line.LotKey,
			&line.PickedQty, &line.PickedSet, &line.PickedBy, &line.PickedAt, &line.ShortReason,
			&line.ItemSKU, &line.BinCode, &line.Department, &line.RequestLine); err != nil {
			return pl, err
		}
		pl.Lines = append(pl.Lines, line)
	}
	return pl, rows.Err()
}

// RecordPick captures what a picker actually took off the shelf, which is the
// step an RF terminal drives one line at a time. It is separate from confirming
// the list because the two are genuinely different events: picking happens in
// the aisle over several minutes, confirming happens once at the end.
//
// A short pick must say why. "There were only four" and "I could not find the
// bin" lead to completely different follow-up — the first is a count variance,
// the second is a slotting problem — and a shortfall with no reason attached is
// the one that never gets investigated.
func (s *Store) RecordPick(ctx context.Context, pickListID, lineID uuid.UUID, pickedQty float64, shortReason string, actorID *uuid.UUID) (models.PickList, error) {
	if pickedQty < 0 {
		return models.PickList{}, fmt.Errorf("%w: picked_qty cannot be negative", ErrInvalidArgument)
	}

	var status string
	err := s.pool.QueryRow(ctx, `SELECT status FROM wh_pick_lists WHERE id = $1`, pickListID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.PickList{}, ErrNotFound
	}
	if err != nil {
		return models.PickList{}, err
	}
	if status != "open" {
		return models.PickList{}, ErrConflict
	}

	var qty float64
	err = s.pool.QueryRow(ctx,
		`SELECT qty FROM wh_pick_lines WHERE id = $1 AND pick_list_id = $2`, lineID, pickListID).Scan(&qty)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.PickList{}, ErrNotFound
	}
	if err != nil {
		return models.PickList{}, err
	}
	if pickedQty > qty {
		return models.PickList{}, fmt.Errorf("%w: cannot pick more than the %.3f this line reserved", ErrInvalidArgument, qty)
	}
	reason := strings.TrimSpace(shortReason)
	if pickedQty < qty && reason == "" {
		return models.PickList{}, fmt.Errorf("%w: a short pick needs a reason", ErrInvalidArgument)
	}

	if _, err := s.pool.Exec(ctx, `
		UPDATE wh_pick_lines
		SET picked_qty = $3, picked_set = TRUE, picked_by = $4, picked_at = NOW(),
			short_reason = NULLIF($5, '')
		WHERE id = $1 AND pick_list_id = $2`,
		lineID, pickListID, pickedQty, actorID, reason); err != nil {
		return models.PickList{}, err
	}
	return s.getPickList(ctx, pickListID)
}

func (s *Store) CreatePackSession(ctx context.Context, pickListID *uuid.UUID, createdBy *uuid.UUID, attrs map[string]any) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO wh_pack_sessions (pick_list_id, created_by, attrs)
		VALUES ($1, $2, $3) RETURNING id`, pickListID, createdBy, attrsOrEmpty(attrs)).Scan(&id)
	return id, err
}

func (s *Store) ListPackSessions(ctx context.Context, limit int) ([]models.PackSession, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, pick_list_id, status, attrs, created_by, created_at
		FROM wh_pack_sessions ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.PackSession{}
	for rows.Next() {
		var p models.PackSession
		if err := rows.Scan(&p.ID, &p.PickListID, &p.Status, &p.Attrs, &p.CreatedBy, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetPackSession(ctx context.Context, id uuid.UUID) (models.PackSession, error) {
	var p models.PackSession
	err := s.pool.QueryRow(ctx, `
		SELECT id, pick_list_id, status, attrs, created_by, created_at
		FROM wh_pack_sessions WHERE id = $1`, id,
	).Scan(&p.ID, &p.PickListID, &p.Status, &p.Attrs, &p.CreatedBy, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// UpdatePackSession sets the status and/or replaces the attrs bag.
//
// attrs is replaced rather than merged, deliberately: a merge cannot express
// removal, so a packer clearing a wrong packaging type would find it silently
// preserved. Callers send the whole bag, which is what the read returns.
func (s *Store) UpdatePackSession(
	ctx context.Context,
	id uuid.UUID,
	status *string,
	attrs map[string]any,
) (models.PackSession, error) {
	var p models.PackSession
	err := s.pool.QueryRow(ctx, `
		UPDATE wh_pack_sessions
		SET status = COALESCE($2, status),
			attrs  = COALESCE($3, attrs)
		WHERE id = $1
		RETURNING id, pick_list_id, status, attrs, created_by, created_at`,
		id, status, attrsOrNil(attrs),
	).Scan(&p.ID, &p.PickListID, &p.Status, &p.Attrs, &p.CreatedBy, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// attrsOrNil keeps an omitted attrs key distinct from an explicit empty one.
// attrsOrEmpty would coerce "don't touch attrs" into "wipe attrs", which on an
// UPDATE is data loss rather than a default.
func attrsOrNil(attrs map[string]any) any {
	if attrs == nil {
		return nil
	}
	return attrsOrEmpty(attrs)
}

func (s *Store) HandleDispatchCreated(ctx context.Context, dispatchID, orderRef string) error {
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM wh_pick_lists WHERE order_ref = $1 AND status = 'open' LIMIT 1`, orderRef)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	var pickID uuid.UUID
	if err := rows.Scan(&pickID); err != nil {
		return err
	}
	_, err = s.ConfirmPickList(ctx, pickID, nil)
	return err
}
