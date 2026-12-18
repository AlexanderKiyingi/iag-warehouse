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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-warehouse/backend/internal/hrdept"
)

// Departments are HR's (migration 044, inventory plan A1).
//
// wh_departments is a copy of HR's departments, filled from erp.department.*
// events and an hourly catch-up of HR's list. Department values move onto HR
// department CODES (trimmed, upper-case) in two steps, so live stock keeps
// moving while they do; '' is General (no department) throughout.
//
// BEFORE THE SWITCH (wh_department_settings.hr_codes_enforced = false, the
// state 044 leaves): every department is used exactly as stored or sent,
// trimmed. The item's "Maintenance" finds the "Maintenance" stock 043
// backfilled; nothing is refused for naming a department HR does not list.
// This is how the service behaves from deploy until an admin finishes the
// remap, whether or not HR's list has been copied.
//
// THE SWITCH is turned on by POST /api/v1/admin/departments/remap, in the
// same transaction, when the remap leaves no value unmatched or held back
// (manual mappings cover values HR's names do not match), or by hand with
// POST /api/v1/admin/departments/enforce.
//
// AFTER THE SWITCH:
//
//   - A department a write ADDS stock to, or that a record is set to (receipt
//     and production-output lines, bin- and department-transfer
//     to_department, items, stock categories, thresholds), when the caller
//     names it, must be an ACTIVE HR department: its code (any case) or the
//     exact name of exactly one active department. Anything else is refused
//     with 400 `unknown department "X"` (matchDepartment).
//   - A department stock is TAKEN FROM (issues, picks, consumption, counts,
//     adjustments, handling units, transfer and department-transfer sources),
//     when the caller names it, may be any HR department, active or
//     inactive, by code or name (wh_department_code), or a value HR does not
//     list at all as long as this item still has stock kept under it — so
//     stock left under a closed department or an unmatched value can always
//     be drawn or moved out. A value matching nothing and holding nothing is
//     refused, so a typo is not silently served from General.
//   - A line that names no department takes its item's department through
//     wh_department_code, active or not, and is never refused: an item whose
//     department HR has closed, or never matched, keeps receiving into and
//     drawing from that value (a warning is logged) until someone changes
//     the item.
//
// Low stock compares through wh_department_key, the same rule in SQL, so it
// always measures the pool an issue would draw.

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
	// Ambiguous lists the codes when the value is a name more than one active
	// department shares.
	Ambiguous []string
	// Inactive is set when the value names a department HR has closed.
	Inactive bool
}

func (e *UnknownDepartmentError) Error() string {
	msg := fmt.Sprintf("unknown department %q", e.Value)
	if len(e.Ambiguous) > 0 {
		msg += fmt.Sprintf(" (the name matches %s; send the code)", strings.Join(e.Ambiguous, ", "))
	}
	if e.Inactive {
		msg += " (HR has closed this department; stock can be taken from it but not added to it)"
	}
	return msg
}

func (e *UnknownDepartmentError) Is(target error) bool { return target == ErrInvalidArgument }

// IsUnknownDepartment reports whether err is an UnknownDepartmentError.
func IsUnknownDepartment(err error) bool {
	var u *UnknownDepartmentError
	return errors.As(err, &u)
}

// isGeneral is "" or "General" (any case), after trimming.
func isGeneral(raw string) bool {
	v := strings.TrimSpace(raw)
	return v == "" || strings.EqualFold(v, GeneralDepartmentLabel)
}

// matchDepartment is the after-the-switch rule for a department something is
// added to: an active department's code, or the name of exactly one active
// department. cands are the copy's rows whose code or name could match.
func matchDepartment(raw string, cands []DepartmentRef) (string, error) {
	v := strings.TrimSpace(raw)
	if isGeneral(v) {
		return "", nil
	}
	up := strings.ToUpper(v)
	inactive := false
	for _, c := range cands {
		if c.Code == up {
			if c.Active {
				return c.Code, nil
			}
			inactive = true
		}
	}
	var named []string
	for _, c := range cands {
		if strings.EqualFold(strings.TrimSpace(c.Name), v) {
			if c.Active {
				named = append(named, c.Code)
			} else {
				inactive = true
			}
		}
	}
	if len(named) == 1 {
		return named[0], nil
	}
	if len(named) > 1 {
		sort.Strings(named)
		return "", &UnknownDepartmentError{Value: v, Ambiguous: named}
	}
	return "", &UnknownDepartmentError{Value: v, Inactive: inactive}
}

// deptQuerier is the read surface of *pgxpool.Pool and pgx.Tx.
type deptQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// deptSettingsReady latches once wh_department_settings is seen to exist.
var deptSettingsReady atomic.Bool

// hrCodesEnforced reads the switch. Before migration 044 there is no switch,
// which reads as off; that is checked first because a failed query would
// abort the caller's transaction.
//
// The row is read FOR SHARE: a remap apply locks it FOR UPDATE before it
// touches anything, so it waits for every write that has already decided how
// to read departments, and every write that starts while it runs waits for
// it and then sees the switch as it left it. Without that a write could read
// "off", wait out the remap, and then store a legacy value after it.
func hrCodesEnforced(ctx context.Context, q deptQuerier) (bool, error) {
	if !deptSettingsReady.Load() {
		var exists bool
		if err := q.QueryRow(ctx, `SELECT to_regclass('wh_department_settings') IS NOT NULL`).Scan(&exists); err != nil {
			return false, err
		}
		if !exists {
			return false, nil
		}
		deptSettingsReady.Store(true)
	}
	var on bool
	err := q.QueryRow(ctx, `SELECT hr_codes_enforced FROM wh_department_settings WHERE id FOR SHARE`).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return on, err
}

// departmentCandidates reads the copy's rows a value could match.
func departmentCandidates(ctx context.Context, q deptQuerier, v string) ([]DepartmentRef, error) {
	rows, err := q.Query(ctx, `
		SELECT code, name, active FROM wh_departments
		WHERE code = UPPER($1) OR LOWER(name) = LOWER($1)`, v)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cands []DepartmentRef
	for rows.Next() {
		var d DepartmentRef
		if err := rows.Scan(&d.Code, &d.Name, &d.Active); err != nil {
			return nil, err
		}
		cands = append(cands, d)
	}
	return cands, rows.Err()
}

// departmentKey is the pool a value belongs to by the lenient rule: as typed
// (trimmed) before the switch, wh_department_code after it. known says, after
// the switch, whether the value named an HR department at all (active or
// not); before the switch it is always true.
func departmentKey(ctx context.Context, q deptQuerier, raw string) (key string, known, enforced bool, err error) {
	if isGeneral(raw) {
		return "", true, false, nil
	}
	v := strings.TrimSpace(raw)
	enforced, err = hrCodesEnforced(ctx, q)
	if err != nil || !enforced {
		return v, true, enforced, err
	}
	err = q.QueryRow(ctx, `
		SELECT c.code, EXISTS (SELECT 1 FROM wh_departments d WHERE d.code = c.code)
		FROM (SELECT wh_department_code($1) AS code) c`, v).Scan(&key, &known)
	return key, known, true, err
}

// resolveDepartment is the department something is ADDED to or a record is
// set to, as named by a caller: as typed before the switch, an active HR
// department after it (matchDepartment).
func resolveDepartment(ctx context.Context, q deptQuerier, raw string) (string, error) {
	if isGeneral(raw) {
		return "", nil
	}
	v := strings.TrimSpace(raw)
	enforced, err := hrCodesEnforced(ctx, q)
	if err != nil || !enforced {
		return v, err
	}
	cands, err := departmentCandidates(ctx, q, v)
	if err != nil {
		return "", err
	}
	return matchDepartment(v, cands)
}

// resolveSourceDepartment is the department stock is TAKEN FROM, as named by
// a caller, for one item: see the package rules above.
func resolveSourceDepartment(ctx context.Context, q deptQuerier, itemID uuid.UUID, raw string) (string, error) {
	key, known, enforced, err := departmentKey(ctx, q, raw)
	if err != nil || !enforced || known || key == "" {
		return key, err
	}
	var held bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM wh_stock_balances WHERE item_id = $1 AND department = $2)`,
		itemID, key).Scan(&held); err != nil {
		return "", err
	}
	if !held {
		return "", &UnknownDepartmentError{Value: strings.TrimSpace(raw)}
	}
	return key, nil
}

// itemDefaultDepartment is the department a line that names none uses: its
// item's, by the lenient rule. Never refused (see the package rules).
func itemDefaultDepartment(ctx context.Context, q deptQuerier, itemID uuid.UUID) (string, error) {
	dept, err := itemDepartment(ctx, q, itemID)
	if err != nil {
		return "", err
	}
	key, known, enforced, err := departmentKey(ctx, q, dept)
	if err != nil {
		return "", err
	}
	if enforced && !known {
		log.Printf("WARNING warehouse: item %s has department %q, which names no HR department — using it as stored; set the item to an HR department or re-run the department remap", itemID, dept)
	}
	return key, nil
}

// ResolveDepartment is resolveDepartment on the pool, for callers outside a
// transaction (handlers, the consumer).
func (s *Store) ResolveDepartment(ctx context.Context, raw string) (string, error) {
	return resolveDepartment(ctx, s.pool, raw)
}

// ResolveDepartmentFilter resolves a ?department= read filter by the lenient
// rule. Reads never refuse: a value that names no department is used as
// typed, so it still finds rows kept under it.
func (s *Store) ResolveDepartmentFilter(ctx context.Context, raw *string) *string {
	if raw == nil {
		return nil
	}
	key, _, _, err := departmentKey(ctx, s.pool, *raw)
	if err != nil {
		v := strings.TrimSpace(*raw)
		return &v
	}
	return &key
}

// resolveChangedDepartment resolves next only when it differs from current, so
// re-saving a record whose department predates the switch does not fail.
func resolveChangedDepartment(ctx context.Context, q deptQuerier, current, next string) (string, error) {
	if strings.TrimSpace(next) == strings.TrimSpace(current) {
		return strings.TrimSpace(current), nil
	}
	return resolveDepartment(ctx, q, next)
}

// --- the switch ---------------------------------------------------------------

// DepartmentMode is wh_department_settings: whether department values are
// HR codes yet.
type DepartmentMode struct {
	HRCodesEnforced bool       `json:"hr_codes_enforced"`
	ChangedAt       *time.Time `json:"changed_at,omitempty"`
	ChangedBy       string     `json:"changed_by,omitempty"`
	Note            string     `json:"note,omitempty"`
}

// GetDepartmentMode reads the switch.
func (s *Store) GetDepartmentMode(ctx context.Context) (DepartmentMode, error) {
	var m DepartmentMode
	err := s.pool.QueryRow(ctx, `
		SELECT hr_codes_enforced, changed_at, changed_by, note FROM wh_department_settings WHERE id`).
		Scan(&m.HRCodesEnforced, &m.ChangedAt, &m.ChangedBy, &m.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return DepartmentMode{}, nil
	}
	return m, err
}

// setDepartmentModeTx writes the switch; the caller holds the row FOR UPDATE.
func setDepartmentModeTx(ctx context.Context, tx pgx.Tx, on bool, by, note string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO wh_department_settings (id, hr_codes_enforced, changed_at, changed_by, note)
		VALUES (true, $1, NOW(), $2, $3)
		ON CONFLICT (id) DO UPDATE
		SET hr_codes_enforced = EXCLUDED.hr_codes_enforced, changed_at = NOW(),
		    changed_by = EXCLUDED.changed_by, note = EXCLUDED.note`, on, by, note)
	return err
}

// lockDepartmentModeTx takes the switch row FOR UPDATE (see hrCodesEnforced).
func lockDepartmentModeTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO wh_department_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING`); err != nil {
		return false, err
	}
	var on bool
	err := tx.QueryRow(ctx, `SELECT hr_codes_enforced FROM wh_department_settings WHERE id FOR UPDATE`).Scan(&on)
	return on, err
}

// ErrRemapNotFinished refuses turning the switch on while the dry run still
// has values to move, unmatched or held back.
var ErrRemapNotFinished = fmt.Errorf("%w: the department remap is not finished", ErrConflict)

// SetDepartmentMode turns the switch on or off by hand. Turning it on is
// refused while the remap's dry run still has anything to change, unmatched
// or held back (stock under a legacy value would stop being found by its
// item's department), unless force is set. Turning it off is always allowed:
// every value is then used as stored, which after a remap is the HR code.
func (s *Store) SetDepartmentMode(ctx context.Context, on, force bool, by, note string) (DepartmentMode, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DepartmentMode{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, remapLockKey); err != nil {
		return DepartmentMode{}, err
	}
	if _, err := lockDepartmentModeTx(ctx, tx); err != nil {
		return DepartmentMode{}, err
	}
	if on && !force {
		plan, _, _, err := buildRemapPlan(ctx, tx, false, nil)
		if err != nil {
			return DepartmentMode{}, err
		}
		if left := remapLeft(plan); left != "" {
			return DepartmentMode{}, fmt.Errorf("%w: %s; finish the remap (manual mappings cover values HR's names do not match), or send force=true", ErrRemapNotFinished, left)
		}
	}
	if err := setDepartmentModeTx(ctx, tx, on, by, note); err != nil {
		return DepartmentMode{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DepartmentMode{}, err
	}
	return s.GetDepartmentMode(ctx)
}

// remapLeft says what a plan still has to do, "" when nothing.
func remapLeft(plan RemapPlan) string {
	var parts []string
	if plan.DepartmentsInCopy == 0 {
		parts = append(parts, "no HR departments copied yet")
	}
	if plan.ValuesToChange > 0 {
		parts = append(parts, fmt.Sprintf("%d value(s) still to move", plan.ValuesToChange))
	}
	if len(plan.Unmatched) > 0 {
		parts = append(parts, fmt.Sprintf("unmatched: %s", strings.Join(plan.Unmatched, ", ")))
	}
	if len(plan.HeldBack) > 0 {
		parts = append(parts, fmt.Sprintf("held back by a merge conflict: %s", strings.Join(plan.HeldBack, ", ")))
	}
	return strings.Join(parts, "; ")
}

// --- the copy -----------------------------------------------------------------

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
