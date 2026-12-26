package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The Inventory app's activity log (migration 054): what people changed, and
// saves that failed. The app reports these itself, so a row says what the
// signed-in person's screen did; wh_movements and wh_api_audit remain the
// service's own record.

// AppActivityActions are the events the log takes. Page visits are left out on
// purpose (user decision 2026-12-26, D2).
var AppActivityActions = map[string]bool{
	"Created":    true,
	"Updated":    true,
	"Deleted":    true,
	"Cloned":     true,
	"Copied":     true,
	"Imported":   true,
	"Posted":     true,
	"SaveFailed": true,
}

// appActivityRepeat is how long an identical failed save is counted once. The
// app retries, and one outage should not fill the log.
const appActivityRepeat = 5 * time.Minute

// AppActor is who did it. It comes from the token, never from the request body.
type AppActor struct{ ID, Name, Email string }

// AppActivityInput is one event as the app reports it.
type AppActivityInput struct {
	Action, Module, Entity, RecordID, RecordLabel, Details string
}

// AppActivity is one stored event, in the shape the app's log already reads.
type AppActivity struct {
	ID          uuid.UUID `json:"id"`
	At          time.Time `json:"at"`
	Action      string    `json:"action"`
	Module      string    `json:"module"`
	Entity      string    `json:"entity"`
	RecordID    string    `json:"recordId"`
	RecordLabel string    `json:"recordLabel"`
	Details     string    `json:"details"`
	UserID      string    `json:"userId"`
	UserName    string    `json:"userName"`
	Email       string    `json:"email"`
}

// clip trims a value and cuts it to n characters.
func clip(v string, n int) string {
	r := []rune(strings.TrimSpace(strings.ToValidUTF8(v, "")))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

const appActivityColumns = `id, occurred_at, action, module, entity, record_id, record_label, details, actor_id, actor_name, actor_email`

// RecordAppActivity stores one event. recorded is false when the same failed
// save was already logged for this person within appActivityRepeat.
func (s *Store) RecordAppActivity(ctx context.Context, actor AppActor, in AppActivityInput) (recorded bool, err error) {
	action := strings.TrimSpace(in.Action)
	if !AppActivityActions[action] {
		return false, fmt.Errorf("%w: %q is not an event this log keeps", ErrInvalidArgument, clip(action, 40))
	}
	if strings.TrimSpace(actor.ID) == "" {
		return false, fmt.Errorf("%w: activity belongs to a signed-in person", ErrForbidden)
	}
	module, entity := clip(in.Module, 80), clip(in.Entity, 80)
	recordID, details := clip(in.RecordID, 120), clip(in.Details, 1000)
	if action == "SaveFailed" {
		var seen bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM wh_app_activity
			WHERE actor_id = $1 AND occurred_at > NOW() - make_interval(secs => $2)
			  AND action = $3 AND module = $4 AND entity = $5 AND record_id = $6 AND details = $7)`,
			actor.ID, appActivityRepeat.Seconds(), action, module, entity, recordID, details).Scan(&seen); err != nil {
			return false, err
		}
		if seen {
			return false, nil
		}
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO wh_app_activity
		(actor_id, actor_name, actor_email, action, module, entity, record_id, record_label, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		actor.ID, clip(actor.Name, 200), clip(actor.Email, 200), action, module, entity, recordID, clip(in.RecordLabel, 200), details)
	return err == nil, err
}

// AppActivityFilter narrows the log. ActorID limits it to one person's rows.
type AppActivityFilter struct {
	ActorID, Query, User, Module, Action string
	From, To                             *time.Time
	Limit                                int
}

// ListAppActivity is the log, newest first.
func (s *Store) ListAppActivity(ctx context.Context, f AppActivityFilter) ([]AppActivity, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	where, args := []string{"TRUE"}, []any{}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	if v := strings.TrimSpace(f.ActorID); v != "" {
		add("actor_id = ?", v)
	}
	if v := strings.TrimSpace(f.Module); v != "" {
		add("module ILIKE ?", likeExact(v))
	}
	if v := strings.TrimSpace(f.Action); v != "" {
		add("action = ?", v)
	}
	if v := strings.TrimSpace(f.User); v != "" {
		add("(actor_name ILIKE ? OR actor_email ILIKE ?)", likeContains(v))
	}
	if v := strings.TrimSpace(f.Query); v != "" {
		add("(record_label ILIKE ? OR details ILIKE ? OR entity ILIKE ?)", likeContains(v))
	}
	if f.From != nil {
		add("occurred_at >= ?", *f.From)
	}
	if f.To != nil {
		add("occurred_at < ?", *f.To)
	}
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, `SELECT `+appActivityColumns+` FROM wh_app_activity
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY occurred_at DESC, id LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppActivity{}
	for rows.Next() {
		var a AppActivity
		if err := rows.Scan(&a.ID, &a.At, &a.Action, &a.Module, &a.Entity, &a.RecordID, &a.RecordLabel,
			&a.Details, &a.UserID, &a.UserName, &a.Email); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func likeExact(v string) string    { return likeEscaper.Replace(v) }
func likeContains(v string) string { return "%" + likeEscaper.Replace(v) + "%" }
