package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/hrdept"
)

// Departments are HR's (migration 044, inventory plan A1).
//
// wh_departments is a copy of HR's departments, filled from erp.department.*
// events and an hourly catch-up of HR's list. Every department value this
// service writes is an HR department CODE (trimmed, upper-case); '' is General
// (no department).
//
// A caller may name a department by its code or by its exact HR name (any
// case); either is stored as the code. The rules (matchDepartment):
//
//   - "" or "General" (any case) is General, stored as ''.
//   - A value equal to an active department's code, or to exactly one active
//     department's name, is that department's code.
//   - Anything else (unknown, inactive, or a name two departments share) is
//     refused with 400 `unknown department "X"` — but ONLY while the copy
//     holds at least one department.
//   - FALLBACK: while the copy is empty (HR never synced, or unreachable since
//     boot) the trimmed value is accepted as typed and a warning is logged.
//     Stock must keep moving when HR is down; the remap
//     (POST /api/v1/admin/departments/remap) moves such values onto codes once
//     HR has been synced.

// DepartmentRef is one department in the local copy.
type DepartmentRef struct {
	Code       string     `json:"code"`
	Name       string     `json:"name"`
	Active     bool       `json:"active"`
	ParentCode string     `json:"parent_code,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	SyncedAt   time.Time  `json:"synced_at"`
}

// UnknownDepartmentError is a department value that names no active HR
// department. It is a bad request: errors.Is(err, ErrInvalidArgument) holds.
type UnknownDepartmentError struct {
	Value string
	// FromItem is set when the value is the item's own department (the line
	// named none), so the fix is on the item, not the request.
	FromItem bool
	// Ambiguous lists the codes when the value is a name more than one active
	// department shares.
	Ambiguous []string
}

func (e *UnknownDepartmentError) Error() string {
	msg := fmt.Sprintf("unknown department %q", e.Value)
	if len(e.Ambiguous) > 0 {
		msg += fmt.Sprintf(" (the name matches %s; send the code)", strings.Join(e.Ambiguous, ", "))
	}
	if e.FromItem {
		msg += " (the item's department; set the item to an HR department or name one on the line)"
	}
	return msg
}

func (e *UnknownDepartmentError) Is(target error) bool { return target == ErrInvalidArgument }

// IsUnknownDepartment reports whether err is an UnknownDepartmentError.
func IsUnknownDepartment(err error) bool {
	var u *UnknownDepartmentError
	return errors.As(err, &u)
}

// matchDepartment applies the resolution rules to a value against the copy's
// candidate rows (those whose code or name could match). copyEmpty says the
// copy holds no department at all, which switches on the fallback. fallback
// is true when the value was accepted unchecked.
func matchDepartment(raw string, cands []DepartmentRef, copyEmpty bool) (code string, fallback bool, err error) {
	v := strings.TrimSpace(raw)
	if v == "" || strings.EqualFold(v, GeneralDepartmentLabel) {
		return "", false, nil
	}
	up := strings.ToUpper(v)
	for _, c := range cands {
		if c.Active && c.Code == up {
			return c.Code, false, nil
		}
	}
	var named []string
	for _, c := range cands {
		if c.Active && strings.EqualFold(strings.TrimSpace(c.Name), v) {
			named = append(named, c.Code)
		}
	}
	if len(named) == 1 {
		return named[0], false, nil
	}
	if len(named) > 1 {
		sort.Strings(named)
		return "", false, &UnknownDepartmentError{Value: v, Ambiguous: named}
	}
	if copyEmpty {
		return v, true, nil
	}
	return "", false, &UnknownDepartmentError{Value: v}
}

// deptQuerier is the read surface of *pgxpool.Pool and pgx.Tx.
type deptQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// departmentCandidates reads the copy's rows a value could match, and whether
// the copy is empty (only asked when nothing matched).
func departmentCandidates(ctx context.Context, q deptQuerier, v string) ([]DepartmentRef, bool, error) {
	// Migration 044 not applied yet (production migrates out of band): no
	// copy at all is an empty copy, so writes keep working. Checked before
	// querying, because a failed query would abort the caller's transaction.
	if !deptTableReady.Load() {
		var exists bool
		if err := q.QueryRow(ctx, `SELECT to_regclass('wh_departments') IS NOT NULL`).Scan(&exists); err != nil {
			return nil, false, err
		}
		if !exists {
			return nil, true, nil
		}
		deptTableReady.Store(true)
	}
	rows, err := q.Query(ctx, `
		SELECT code, name, active FROM wh_departments
		WHERE code = UPPER($1) OR LOWER(name) = LOWER($1)`, v)
	if err != nil {
		return nil, false, err
	}
	var cands []DepartmentRef
	for rows.Next() {
		var d DepartmentRef
		if err := rows.Scan(&d.Code, &d.Name, &d.Active); err != nil {
			rows.Close()
			return nil, false, err
		}
		cands = append(cands, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(cands) > 0 {
		return cands, false, nil
	}
	var empty bool
	if err := q.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM wh_departments)`).Scan(&empty); err != nil {
		return nil, false, err
	}
	return nil, empty, nil
}

// resolveDepartment turns a department a caller (or an item) names into the
// code to store. See matchDepartment for the rules.
func resolveDepartment(ctx context.Context, q deptQuerier, raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" || strings.EqualFold(v, GeneralDepartmentLabel) {
		return "", nil
	}
	cands, empty, err := departmentCandidates(ctx, q, v)
	if err != nil {
		return "", err
	}
	code, fallback, err := matchDepartment(v, cands, empty)
	if fallback {
		log.Printf("WARNING warehouse: no HR departments copied yet (wh_departments is empty) — accepting department %q unchecked; run the department remap once HR has synced", v)
	}
	return code, err
}

// ResolveDepartment is resolveDepartment on the pool, for callers outside a
// transaction (handlers, the consumer).
func (s *Store) ResolveDepartment(ctx context.Context, raw string) (string, error) {
	return resolveDepartment(ctx, s.pool, raw)
}

// ResolveDepartmentFilter resolves a ?department= read filter. Reads never
// refuse: a value that names no department is used as typed, so a filter on
// a value written before the remap still finds its rows.
func (s *Store) ResolveDepartmentFilter(ctx context.Context, raw *string) *string {
	if raw == nil {
		return nil
	}
	code, err := resolveDepartment(ctx, s.pool, *raw)
	if err != nil {
		v := strings.TrimSpace(*raw)
		return &v
	}
	return &code
}

// resolveChangedDepartment resolves next only when it differs from current, so
// re-saving a record whose department predates the HR copy does not fail.
func resolveChangedDepartment(ctx context.Context, q deptQuerier, current, next string) (string, error) {
	if strings.TrimSpace(next) == strings.TrimSpace(current) {
		return strings.TrimSpace(current), nil
	}
	return resolveDepartment(ctx, q, next)
}

// --- the copy -----------------------------------------------------------------

// deptTableReady latches once wh_departments is seen to exist.
var deptTableReady atomic.Bool

// UpsertDepartment stores one department from an HR event. An event whose
// updated_at is older than the stored row's is ignored, so a late redelivery
// cannot undo a newer change.
func (s *Store) UpsertDepartment(ctx context.Context, d hrdept.Department) error {
	if err := upsertDepartment(ctx, s.pool, d); err != nil {
		return err
	}
	s.depts.invalidate()
	return nil
}

func upsertDepartment(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, d hrdept.Department) error {
	d.Code = hrdept.NormalizeCode(d.Code)
	if d.Code == "" {
		return hrdept.ErrNoCode
	}
	if strings.TrimSpace(d.Name) == "" {
		d.Name = d.Code
	}
	var applied bool
	err := q.QueryRow(ctx, `
		INSERT INTO wh_departments (code, name, active, parent_code, updated_at, synced_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (code) DO UPDATE
		SET name = EXCLUDED.name, active = EXCLUDED.active, parent_code = EXCLUDED.parent_code,
		    updated_at = COALESCE(EXCLUDED.updated_at, wh_departments.updated_at), synced_at = NOW()
		WHERE wh_departments.updated_at IS NULL OR EXCLUDED.updated_at IS NULL
		   OR EXCLUDED.updated_at >= wh_departments.updated_at
		RETURNING true`,
		d.Code, strings.TrimSpace(d.Name), d.Active, d.ParentCode, d.UpdatedAt).Scan(&applied)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // older than what is stored
	}
	return err
}

// SyncDepartments stores HR's full list: every department listed is upserted,
// and every stored department HR no longer lists is marked inactive (never
// deleted: stock and history still name it). An empty list changes nothing —
// HR answering with no departments at all is far likelier a fault than a
// company with none, and deactivating everything would stop every stock write.
func (s *Store) SyncDepartments(ctx context.Context, list []hrdept.Department) (hrdept.SyncResult, error) {
	var res hrdept.SyncResult
	if len(list) == 0 {
		return res, errors.New("HR listed no departments; copy left as it was")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	codes := make([]string, 0, len(list))
	for _, d := range list {
		if err := upsertDepartment(ctx, tx, d); err != nil {
			if errors.Is(err, hrdept.ErrNoCode) {
				continue
			}
			return res, err
		}
		codes = append(codes, hrdept.NormalizeCode(d.Code))
		res.Upserted++
	}
	tag, err := tx.Exec(ctx, `
		UPDATE wh_departments SET active = false, synced_at = NOW()
		WHERE active AND NOT (code = ANY($1::text[]))`, codes)
	if err != nil {
		return res, err
	}
	res.Deactivated = int(tag.RowsAffected())
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	s.depts.invalidate()
	return res, nil
}

// ListDepartmentCopy is the local copy, active first then by name.
func (s *Store) ListDepartmentCopy(ctx context.Context, includeInactive bool) ([]DepartmentRef, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT code, name, active, parent_code, updated_at, synced_at FROM wh_departments
		WHERE active OR $1
		ORDER BY active DESC, name, code`, includeInactive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DepartmentRef{}
	for rows.Next() {
		var d DepartmentRef
		if err := rows.Scan(&d.Code, &d.Name, &d.Active, &d.ParentCode, &d.UpdatedAt, &d.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- names --------------------------------------------------------------------

// GeneralDepartmentName is department_name for General ("") stock.
const GeneralDepartmentName = GeneralDepartmentLabel

// deptNameCache keeps code → name for responses and events. It is reloaded at
// most every deptNameTTL, and at once after this instance changes the copy.
type deptNameCache struct {
	mu     sync.Mutex
	names  map[string]string
	loaded time.Time
}

const deptNameTTL = 30 * time.Second

func (c *deptNameCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.loaded = time.Time{}
	c.mu.Unlock()
}

// DepartmentNames is code → name for every department in the copy. On a read
// failure the last good map is kept (or an empty one), so a response is never
// failed for want of a label.
func (s *Store) DepartmentNames(ctx context.Context) map[string]string {
	c := s.depts
	if c == nil || s.pool == nil {
		return map[string]string{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.names != nil && time.Since(c.loaded) < deptNameTTL {
		return c.names
	}
	rows, err := s.pool.Query(ctx, `SELECT code, name FROM wh_departments`)
	if err != nil {
		if c.names == nil {
			return map[string]string{}
		}
		return c.names
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var code, name string
		if err := rows.Scan(&code, &name); err != nil {
			return names
		}
		names[code] = name
	}
	c.names, c.loaded = names, time.Now()
	return names
}

// DepartmentName labels a stored department value: General for "", the HR
// name for a known code, and the value itself for anything else (a value
// written before the remap).
func DepartmentName(names map[string]string, code string) string {
	if code == "" {
		return GeneralDepartmentName
	}
	if n, ok := names[code]; ok && n != "" {
		return n
	}
	return code
}
