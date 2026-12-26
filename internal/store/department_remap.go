package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The department remap (migration 044, inventory plan A1).
//
// Migration 043 backfilled stock departments from wh_items.department as
// typed ("Fleet", "fleet ", "Maintenance"), and until the switch to HR codes
// a write stores whatever it is sent. HR codes are not known when a migration
// runs, so moving those values onto codes is an admin action, run once HR has
// been synced:
//
//	GET  /api/v1/admin/departments/remap   dry run: what each value maps to
//	POST /api/v1/admin/departments/remap   apply, in one transaction
//
// Every distinct non-empty department value in the tables below is matched
// against the copy: a manual mapping the admin sent first ({"mappings":
// {"Fleet": "FLEET-TRANSPORT"}}, for values HR's names do not match, or "" /
// "General" to fold a value into General stock), else an exact code (any
// case), else an exact name (any case, active departments preferred), else
// UNMATCHED. Unmatched values are left as they are and listed. Running it
// again finds nothing left to change.
//
// When an apply leaves nothing unmatched or held back it also turns the
// switch to HR codes on (wh_department_settings, see hr_departments.go), in
// the same transaction. Until then every department is used as stored, so a
// partial remap changes no write's behaviour; re-run it (with mappings for
// what is left) until the switch comes on. A write that raced the apply is
// either finished before it or starts after it (the switch row is locked),
// but anything written by an instance still running older code is not: run
// the dry run again after the deploy and re-apply if it shows anything.
//
// Stock balances, count lines and handling-unit contents are keyed on
// department, so two values that land on the same code at one position
// ("Fleet" and "FLEET" in one bin/lot/serial) are merged into one row whose
// quantities are the sum. Rows that cannot be summed (a balance on hold
// against one available; a count line already counted) are a conflict: the
// values involved are left untouched everywhere, and listed, until the
// conflict is cleared and the remap is run again.

// remapPlainColumns are department columns with no unique key on them.
var remapPlainColumns = []struct{ Table, Column string }{
	{"wh_items", "department"},
	{"wh_facilities", "department"},
	{"wh_stock_categories", "department"},
	{"wh_stock_thresholds", "dept"},
	{"wh_receipt_lines", "department"},
	{"wh_issue_lines", "department"},
	{"wh_transfer_lines", "department"},
	{"wh_transfer_lines", "to_department"},
	{"wh_adjustments", "department"},
	{"wh_pick_lines", "department"},
	{"wh_replen_tasks", "department"},
	{"wh_movements", "department"},
	{"wh_movements", "to_department"},
}

// remapKeyedTable is a table whose unique key includes department.
type remapKeyedTable struct {
	Table string
	// Pos is the SQL for the rest of the key, as one text value.
	Pos string
	// QtyCols are summed on a merge.
	QtyCols []string
	// Status is the SQL for what must agree for rows to be summed.
	Status string
	// Reason explains a conflict.
	Reason string
}

var remapKeyedTables = []remapKeyedTable{
	{
		Table:   "wh_stock_balances",
		Pos:     `item_id::text || chr(31) || bin_id::text || chr(31) || lot_key || chr(31) || serial_key`,
		QtyCols: []string{"qty", "reserved"},
		Status:  `status`,
		Reason:  "balances at one position differ in status (available / hold / damaged)",
	},
	{
		Table:   "wh_count_lines",
		Pos:     `count_task_id::text || chr(31) || item_id::text || chr(31) || bin_id::text || chr(31) || lot_key || chr(31) || serial_key`,
		QtyCols: []string{"system_qty"},
		// Only lines nobody has counted yet can be summed.
		Status: `CASE WHEN status = 'pending' AND counted_qty IS NULL THEN 'pending' ELSE 'counted:' || id::text END`,
		Reason: "count lines at one position have already been counted",
	},
	{
		Table:   "wh_hu_contents",
		Pos:     `hu_id::text || chr(31) || item_id::text || chr(31) || lot_key || chr(31) || serial_key`,
		QtyCols: []string{"qty"},
		Status:  `''`,
	},
}

// Remap match kinds.
const (
	RemapMatchCode      = "code"
	RemapMatchName      = "name"
	RemapMatchBlank     = "blank"
	RemapMatchUnmatched = "unmatched"
	RemapMatchManual    = "manual"
)

// RemapSource is how many rows of one column hold a value.
type RemapSource struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Rows   int64  `json:"rows"`
}

// RemapValue is one distinct department value and what it maps to.
type RemapValue struct {
	Value string `json:"value"`
	// Match is manual (an admin's mapping), code, name, blank (whitespace
	// only: General) or unmatched.
	Match      string `json:"match"`
	MapsTo     string `json:"maps_to"`
	MapsToName string `json:"maps_to_name,omitempty"`
	// Change is false when the value is already the code, or is unmatched or
	// held back by a conflict.
	Change  bool          `json:"change"`
	Note    string        `json:"note,omitempty"`
	Sources []RemapSource `json:"sources"`
}

// RemapMerge is one position where rows collapse onto one code.
type RemapMerge struct {
	Table    string   `json:"table"`
	Position string   `json:"position"`
	From     []string `json:"from"`
	Into     string   `json:"into"`
	Rows     int      `json:"rows"`
	Qty      float64  `json:"qty"`
}

// RemapConflict is a position whose rows cannot be summed.
type RemapConflict struct {
	Table    string   `json:"table"`
	Position string   `json:"position"`
	Values   []string `json:"values"`
	Into     string   `json:"into"`
	Reason   string   `json:"reason"`
}

// RemapPlan is the dry run, and after apply what was done.
type RemapPlan struct {
	DepartmentsInCopy int             `json:"departments_in_copy"`
	Warning           string          `json:"warning,omitempty"`
	Values            []RemapValue    `json:"values"`
	Unmatched         []string        `json:"unmatched"`
	HeldBack          []string        `json:"held_back"`
	Merges            []RemapMerge    `json:"merges"`
	Conflicts         []RemapConflict `json:"conflicts"`
	ValuesToChange    int             `json:"values_to_change"`
	Applied           bool            `json:"applied"`
	// HRCodesEnforced is the switch after this call: an apply that leaves
	// nothing unmatched or held back turns it on.
	HRCodesEnforced bool `json:"hr_codes_enforced"`
	// Left says what still stops the switch coming on, "" when nothing.
	Left        string `json:"left,omitempty"`
	RowsUpdated int64  `json:"rows_updated"`
	RowsMerged  int64  `json:"rows_merged_away"`
}

// ErrDepartmentCopyEmpty refuses an apply before HR has been synced: every
// value would be unmatched, and the dry run already says so.
var ErrDepartmentCopyEmpty = fmt.Errorf("%w: no HR departments copied yet; wait for the HR sync (UPSTREAM_ERP) or erp.department events, then re-run", ErrConflict)

// matchRemapValue maps one stored value onto a code. Unlike a write it maps
// onto inactive departments too: history from a department HR has since
// closed still belongs to it.
func matchRemapValue(value string, depts []DepartmentRef) (code, match, note string) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", RemapMatchBlank, "whitespace only: General"
	}
	up := strings.ToUpper(v)
	for _, d := range depts {
		if d.Code == up {
			return d.Code, RemapMatchCode, ""
		}
	}
	var active, inactive []string
	for _, d := range depts {
		if strings.EqualFold(strings.TrimSpace(d.Name), v) {
			if d.Active {
				active = append(active, d.Code)
			} else {
				inactive = append(inactive, d.Code)
			}
		}
	}
	switch {
	case len(active) == 1:
		return active[0], RemapMatchName, ""
	case len(active) > 1:
		sort.Strings(active)
		return "", RemapMatchUnmatched, "name matches more than one HR department: " + strings.Join(active, ", ")
	case len(inactive) == 1:
		return inactive[0], RemapMatchName, "HR department is inactive"
	case len(inactive) > 1:
		sort.Strings(inactive)
		return "", RemapMatchUnmatched, "name matches more than one inactive HR department: " + strings.Join(inactive, ", ")
	}
	return "", RemapMatchUnmatched, ""
}

// planRemapValues matches every value and returns the mapping of the values
// that change (value → code).
func planRemapValues(sources map[string][]RemapSource, depts []DepartmentRef, manual map[string]string) ([]RemapValue, map[string]string) {
	names := map[string]string{}
	for _, d := range depts {
		names[d.Code] = d.Name
	}
	keys := make([]string, 0, len(sources))
	for v := range sources {
		keys = append(keys, v)
	}
	sort.Strings(keys)
	out := make([]RemapValue, 0, len(keys))
	mapping := map[string]string{}
	for _, v := range keys {
		code, match, note := matchRemapValue(v, depts)
		if m, ok := manual[strings.TrimSpace(v)]; ok {
			code, match, note = m, RemapMatchManual, ""
		}
		rv := RemapValue{Value: v, Match: match, MapsTo: code, Note: note, Sources: sources[v]}
		if match == RemapMatchCode || match == RemapMatchName || match == RemapMatchManual {
			rv.MapsToName = names[code]
			if code == "" {
				rv.MapsToName = GeneralDepartmentName
			}
		}
		if match != RemapMatchUnmatched && code != v {
			rv.Change = true
			mapping[v] = code
		}
		out = append(out, rv)
	}
	return out, mapping
}

// keyedRow is one row of a keyed table, as the planner sees it.
type keyedRow struct {
	ID     string
	Pos    string
	Dept   string
	Qty    float64
	Status string
}

// keyedGroup is the rows that end up at one (position, department).
type keyedGroup struct {
	Survivor string
	Target   string
	IDs      []string // every row in the group, survivor included
	Losers   []string
	Changed  bool // the survivor's department changes
}

type keyedPlan struct {
	Groups    []keyedGroup
	Merges    []RemapMerge
	Conflicts []RemapConflict
}

// planKeyedRemap decides, for one keyed table, which rows move, which merge
// (summed into one survivor, the others deleted) and which conflict.
func planKeyedRemap(t remapKeyedTable, rows []keyedRow, mapping map[string]string) keyedPlan {
	type gk struct{ pos, target string }
	groups := map[gk][]keyedRow{}
	var order []gk
	for _, r := range rows {
		target := r.Dept
		if m, ok := mapping[r.Dept]; ok {
			target = m
		}
		k := gk{r.Pos, target}
		if _, seen := groups[k]; !seen {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].pos != order[j].pos {
			return order[i].pos < order[j].pos
		}
		return order[i].target < order[j].target
	})
	var plan keyedPlan
	for _, k := range order {
		g := groups[k]
		sort.Slice(g, func(i, j int) bool {
			// The row already at the target survives; then by id.
			ai, aj := g[i].Dept == k.target, g[j].Dept == k.target
			if ai != aj {
				return ai
			}
			return g[i].ID < g[j].ID
		})
		if len(g) == 1 {
			if g[0].Dept != k.target {
				plan.Groups = append(plan.Groups, keyedGroup{Survivor: g[0].ID, Target: k.target, IDs: []string{g[0].ID}, Changed: true})
			}
			continue
		}
		var values []string
		seen := map[string]bool{}
		same := true
		var qty float64
		for _, r := range g {
			if !seen[r.Dept] {
				seen[r.Dept] = true
				values = append(values, r.Dept)
			}
			if r.Status != g[0].Status {
				same = false
			}
			qty += r.Qty
		}
		sort.Strings(values)
		pos := strings.ReplaceAll(k.pos, "\x1f", " / ")
		if !same {
			plan.Conflicts = append(plan.Conflicts, RemapConflict{Table: t.Table, Position: pos, Values: values, Into: k.target, Reason: t.Reason})
			continue
		}
		grp := keyedGroup{Survivor: g[0].ID, Target: k.target, Changed: g[0].Dept != k.target}
		for _, r := range g {
			grp.IDs = append(grp.IDs, r.ID)
			if r.ID != g[0].ID {
				grp.Losers = append(grp.Losers, r.ID)
			}
		}
		plan.Groups = append(plan.Groups, grp)
		plan.Merges = append(plan.Merges, RemapMerge{Table: t.Table, Position: pos, From: values, Into: k.target, Rows: len(g), Qty: qty})
	}
	return plan
}

// withoutValues drops held-back values from a mapping.
func withoutValues(mapping map[string]string, drop map[string]bool) map[string]string {
	out := make(map[string]string, len(mapping))
	for k, v := range mapping {
		if !drop[k] {
			out[k] = v
		}
	}
	return out
}

// planAllKeyed plans every keyed table, holding back (dropping from the
// mapping) every value caught in a conflict until none is left: a value is
// remapped everywhere or nowhere.
func planAllKeyed(rows map[string][]keyedRow, mapping map[string]string) (map[string]string, map[string]keyedPlan, []RemapConflict, map[string]bool) {
	held := map[string]bool{}
	var conflicts []RemapConflict
	for {
		plans := map[string]keyedPlan{}
		var newHeld bool
		var round []RemapConflict
		for _, t := range remapKeyedTables {
			p := planKeyedRemap(t, rows[t.Table], mapping)
			plans[t.Table] = p
			for _, c := range p.Conflicts {
				round = append(round, c)
				for _, v := range c.Values {
					if _, mapped := mapping[v]; mapped && !held[v] {
						held[v] = true
						newHeld = true
					}
				}
			}
		}
		// A conflict found in this round disappears from the next one (its
		// value no longer moves), so keep every round's.
		conflicts = append(conflicts, round...)
		if !newHeld {
			return mapping, plans, conflicts, held
		}
		mapping = withoutValues(mapping, held)
	}
}

// remapSources counts every distinct department value per column.
func remapSources(ctx context.Context, q deptQuerier) (map[string][]RemapSource, error) {
	out := map[string][]RemapSource{}
	cols := append([]struct{ Table, Column string }{}, remapPlainColumns...)
	for _, t := range remapKeyedTables {
		cols = append(cols, struct{ Table, Column string }{t.Table, "department"})
	}
	for _, c := range cols {
		rows, err := q.Query(ctx, fmt.Sprintf(
			`SELECT %[2]s, COUNT(*) FROM %[1]s WHERE %[2]s <> '' GROUP BY %[2]s`, c.Table, c.Column))
		if err != nil {
			return nil, fmt.Errorf("read %s.%s: %w", c.Table, c.Column, err)
		}
		for rows.Next() {
			var v string
			var n int64
			if err := rows.Scan(&v, &n); err != nil {
				rows.Close()
				return nil, err
			}
			out[v] = append(out[v], RemapSource{Table: c.Table, Column: c.Column, Rows: n})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// remapKeyedRows reads the rows of each keyed table a mapping could touch:
// those holding a mapped value, and those already at a target (a merge
// survivor).
func remapKeyedRows(ctx context.Context, q deptQuerier, mapping map[string]string, forUpdate bool) (map[string][]keyedRow, error) {
	from := make([]string, 0, len(mapping))
	to := make([]string, 0, len(mapping))
	for k, v := range mapping {
		from = append(from, k)
		to = append(to, v)
	}
	out := map[string][]keyedRow{}
	if len(from) == 0 {
		return out, nil
	}
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE"
	}
	for _, t := range remapKeyedTables {
		qtyExpr := t.QtyCols[0] + "::float8"
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT id::text, %s, department, %s, %s
			FROM %s
			WHERE department = ANY($1::text[]) OR department = ANY($2::text[])%s`,
			t.Pos, qtyExpr, t.Status, t.Table, lock), from, to)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", t.Table, err)
		}
		for rows.Next() {
			var r keyedRow
			if err := rows.Scan(&r.ID, &r.Pos, &r.Dept, &r.Qty, &r.Status); err != nil {
				rows.Close()
				return nil, err
			}
			out[t.Table] = append(out[t.Table], r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// buildRemapPlan reads everything and plans, on q (the pool for a dry run,
// the transaction for an apply).
func buildRemapPlan(ctx context.Context, q deptQuerier, forUpdate bool, manual map[string]string) (RemapPlan, map[string]string, map[string]keyedPlan, error) {
	var plan RemapPlan
	depts, err := listDepartmentRefs(ctx, q)
	if err != nil {
		return plan, nil, nil, err
	}
	manual, err = normalizeManualMappings(manual, depts)
	if err != nil {
		return plan, nil, nil, err
	}
	plan.DepartmentsInCopy = len(depts)
	if len(depts) == 0 {
		plan.Warning = "no HR departments copied yet: every value is unmatched until HR has synced"
	}
	sources, err := remapSources(ctx, q)
	if err != nil {
		return plan, nil, nil, err
	}
	values, mapping := planRemapValues(sources, depts, manual)
	rows, err := remapKeyedRows(ctx, q, mapping, forUpdate)
	if err != nil {
		return plan, nil, nil, err
	}
	mapping, keyed, conflicts, held := planAllKeyed(rows, mapping)

	plan.Values = values
	plan.Unmatched = []string{}
	plan.HeldBack = []string{}
	plan.Merges = []RemapMerge{}
	plan.Conflicts = conflicts
	if plan.Conflicts == nil {
		plan.Conflicts = []RemapConflict{}
	}
	for i := range plan.Values {
		v := &plan.Values[i]
		if v.Match == RemapMatchUnmatched {
			plan.Unmatched = append(plan.Unmatched, v.Value)
		}
		if held[v.Value] {
			v.Change = false
			v.Note = strings.TrimSpace(v.Note + " held back: a merge conflict (see conflicts)")
			plan.HeldBack = append(plan.HeldBack, v.Value)
		}
		if v.Change {
			plan.ValuesToChange++
		}
	}
	for _, t := range remapKeyedTables {
		plan.Merges = append(plan.Merges, keyed[t.Table].Merges...)
	}
	return plan, mapping, keyed, nil
}

func listDepartmentRefs(ctx context.Context, q deptQuerier) ([]DepartmentRef, error) {
	rows, err := q.Query(ctx, `SELECT code, name, active FROM wh_departments ORDER BY code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DepartmentRef
	for rows.Next() {
		var d DepartmentRef
		if err := rows.Scan(&d.Code, &d.Name, &d.Active); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// normalizeManualMappings checks an admin's mappings: each value (trimmed,
// matched exactly) must map onto a department in the copy, active or not (by
// code, any case), or onto General ("" or "General").
func normalizeManualMappings(manual map[string]string, depts []DepartmentRef) (map[string]string, error) {
	if len(manual) == 0 {
		return nil, nil
	}
	codes := map[string]bool{}
	for _, d := range depts {
		codes[d.Code] = true
	}
	out := make(map[string]string, len(manual))
	for from, to := range manual {
		f := strings.TrimSpace(from)
		if f == "" {
			return nil, fmt.Errorf("%w: a mapping needs the value to move", ErrInvalidArgument)
		}
		if isGeneral(to) {
			out[f] = ""
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(to))
		if !codes[code] {
			return nil, fmt.Errorf("%w: mapping %q → %q: no HR department has that code", ErrInvalidArgument, f, to)
		}
		out[f] = code
	}
	return out, nil
}

// PlanDepartmentRemap is the dry run: it changes nothing. manual is the
// admin's mappings (may be nil).
func (s *Store) PlanDepartmentRemap(ctx context.Context, manual map[string]string) (RemapPlan, error) {
	plan, _, _, err := buildRemapPlan(ctx, s.pool, false, manual)
	if err != nil {
		return plan, err
	}
	plan.Left = remapLeft(plan)
	if m, err := s.GetDepartmentMode(ctx); err == nil {
		plan.HRCodesEnforced = m.HRCodesEnforced
	}
	return plan, nil
}

// remapLockKey keeps two remaps from running at once.
const remapLockKey int64 = 0x5748_4445_5054_524d // "WHDEPTRM"

// ApplyDepartmentRemap moves every matched value onto its code in one
// transaction. Writes to the keyed tables are blocked (reads are not) while
// it runs, so no stock moves between planning and applying.
//
// If nothing is left unmatched or held back afterwards it turns the switch to
// HR codes on. by is recorded against the switch.
func (s *Store) ApplyDepartmentRemap(ctx context.Context, manual map[string]string, by string) (RemapPlan, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RemapPlan{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, remapLockKey); err != nil {
		return RemapPlan{}, err
	}
	// The switch row first (see hrCodesEnforced): every write that already
	// read it finishes before this goes on, every later one waits for it.
	enforced, err := lockDepartmentModeTx(ctx, tx)
	if err != nil {
		return RemapPlan{}, err
	}
	for _, t := range remapKeyedTables {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`LOCK TABLE %s IN SHARE ROW EXCLUSIVE MODE`, t.Table)); err != nil {
			return RemapPlan{}, err
		}
	}
	plan, mapping, keyed, err := buildRemapPlan(ctx, tx, true, manual)
	if err != nil {
		return plan, err
	}
	if plan.DepartmentsInCopy == 0 {
		return plan, ErrDepartmentCopyEmpty
	}

	// Keyed tables first: sum each merge into its survivor and move it, then
	// delete the rows merged away. The survivor is the row already at the
	// target when there is one, so moving it never meets an existing key.
	for _, t := range remapKeyedTables {
		for _, g := range keyed[t.Table].Groups {
			n, err := applyKeyedGroup(ctx, tx, t, g)
			if err != nil {
				return plan, fmt.Errorf("remap %s: %w", t.Table, err)
			}
			plan.RowsUpdated++
			plan.RowsMerged += n
		}
	}
	for _, c := range remapPlainColumns {
		for from, to := range mapping {
			tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %[1]s SET %[2]s = $2 WHERE %[2]s = $1`, c.Table, c.Column), from, to)
			if err != nil {
				return plan, fmt.Errorf("remap %s.%s: %w", c.Table, c.Column, err)
			}
			plan.RowsUpdated += tag.RowsAffected()
		}
	}
	// What is left once this is applied: the unmatched and held-back values
	// stay where they are.
	left := RemapPlan{DepartmentsInCopy: plan.DepartmentsInCopy, Unmatched: plan.Unmatched, HeldBack: plan.HeldBack}
	plan.Left = remapLeft(left)
	if plan.Left == "" && !enforced {
		if err := setDepartmentModeTx(ctx, tx, true, by, "turned on by the department remap"); err != nil {
			return plan, err
		}
		enforced = true
	}
	if err := tx.Commit(ctx); err != nil {
		return plan, err
	}
	plan.Applied = true
	plan.HRCodesEnforced = enforced
	return plan, nil
}

// applyKeyedGroup writes one group: the survivor takes the group's summed
// quantities and the target department, the others are deleted. It returns
// how many rows were merged away.
func applyKeyedGroup(ctx context.Context, tx pgx.Tx, t remapKeyedTable, g keyedGroup) (int64, error) {
	if len(g.Losers) > 0 {
		sets := make([]string, 0, len(t.QtyCols))
		for _, c := range t.QtyCols {
			sets = append(sets, fmt.Sprintf(`%[1]s = (SELECT SUM(%[1]s) FROM %[2]s WHERE id::text = ANY($2::text[]))`, c, t.Table))
		}
		// Sum first (the losers still exist), then delete them, then move
		// the survivor.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE id::text = $1`, t.Table, strings.Join(sets, ", ")), g.Survivor, g.IDs); err != nil {
			return 0, err
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id::text = ANY($1::text[])`, t.Table), g.Losers)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() != int64(len(g.Losers)) {
			return 0, errors.New("merged rows changed under the remap")
		}
	}
	if g.Changed {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET department = $2 WHERE id::text = $1`, t.Table), g.Survivor, g.Target); err != nil {
			return 0, err
		}
	}
	return int64(len(g.Losers)), nil
}
