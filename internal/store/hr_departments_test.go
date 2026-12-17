package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

var testCopy = []DepartmentRef{
	{Code: "FLEET", Name: "Fleet & Transport", Active: true},
	{Code: "MAINT", Name: "Maintenance", Active: true},
	{Code: "OLDQC", Name: "Quality", Active: false},
	{Code: "QC", Name: "Quality", Active: true},
	{Code: "HR1", Name: "Human Resources", Active: true},
	{Code: "HR2", Name: "Human Resources", Active: true},
}

func TestMatchDepartmentByCode(t *testing.T) {
	for _, in := range []string{"FLEET", "fleet", "  Fleet "} {
		code, fb, err := matchDepartment(in, testCopy, false)
		if err != nil || fb || code != "FLEET" {
			t.Errorf("%q: %q %v %v", in, code, fb, err)
		}
	}
}

func TestMatchDepartmentByName(t *testing.T) {
	for _, in := range []string{"Fleet & Transport", "fleet & transport", " MAINTENANCE "} {
		code, _, err := matchDepartment(in, testCopy, false)
		if err != nil || (code != "FLEET" && code != "MAINT") {
			t.Errorf("%q: %q %v", in, code, err)
		}
	}
	// A name shared by an inactive and an active department is the active one.
	if code, _, err := matchDepartment("quality", testCopy, false); err != nil || code != "QC" {
		t.Errorf("quality: %q %v", code, err)
	}
}

func TestMatchDepartmentGeneral(t *testing.T) {
	for _, in := range []string{"", "  ", "General", "general"} {
		code, fb, err := matchDepartment(in, testCopy, false)
		if err != nil || fb || code != "" {
			t.Errorf("%q: %q %v %v", in, code, fb, err)
		}
	}
}

func TestMatchDepartmentUnknownIsRefused(t *testing.T) {
	for _, in := range []string{"Fleet-ish", "OLDQC", "oldqc"} { // unknown; inactive by code
		_, _, err := matchDepartment(in, testCopy, false)
		var u *UnknownDepartmentError
		if !errors.As(err, &u) || !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%q: want UnknownDepartmentError (400), got %v", in, err)
		}
		if !strings.HasPrefix(err.Error(), `unknown department "`+strings.TrimSpace(in)+`"`) {
			t.Errorf("message: %s", err)
		}
	}
	_, _, err := matchDepartment("human resources", testCopy, false)
	var u *UnknownDepartmentError
	if !errors.As(err, &u) || !reflect.DeepEqual(u.Ambiguous, []string{"HR1", "HR2"}) {
		t.Fatalf("a shared name must be refused and list the codes: %v", err)
	}
	item := &UnknownDepartmentError{Value: "Stores", FromItem: true}
	if !strings.Contains(item.Error(), "item's department") {
		t.Errorf("item message: %s", item)
	}
}

func TestMatchDepartmentEmptyCopyFallsBack(t *testing.T) {
	// HR never synced (or the copy is empty): accept the trimmed value as
	// typed, so stock keeps moving while HR is down.
	code, fb, err := matchDepartment("  Fleet ", nil, true)
	if err != nil || !fb || code != "Fleet" {
		t.Fatalf("got %q %v %v", code, fb, err)
	}
	// With a copy, no candidate means refused, not fallback.
	if _, fb, err := matchDepartment("Fleet-ish", nil, false); err == nil || fb {
		t.Fatalf("non-empty copy must refuse: %v %v", fb, err)
	}
}

func TestDepartmentName(t *testing.T) {
	names := map[string]string{"FLEET": "Fleet & Transport"}
	if DepartmentName(names, "") != "General" || DepartmentName(names, "FLEET") != "Fleet & Transport" ||
		DepartmentName(names, "Legacy") != "Legacy" {
		t.Fatal("names")
	}
}

func TestMatchRemapValue(t *testing.T) {
	cases := []struct {
		in, code, match string
	}{
		{"FLEET", "FLEET", RemapMatchCode},
		{"fleet ", "FLEET", RemapMatchCode},
		{"Fleet & Transport", "FLEET", RemapMatchName},
		{"QUALITY", "QC", RemapMatchName},  // active wins over inactive
		{"oldqc", "OLDQC", RemapMatchCode}, // history maps onto an inactive code
		{"Human Resources", "", RemapMatchUnmatched},
		{"Stores misc", "", RemapMatchUnmatched},
		{"   ", "", RemapMatchBlank},
	}
	for _, tc := range cases {
		code, match, _ := matchRemapValue(tc.in, testCopy)
		if code != tc.code || match != tc.match {
			t.Errorf("%q: got %q/%s, want %q/%s", tc.in, code, match, tc.code, tc.match)
		}
	}
	inactiveOnly := []DepartmentRef{{Code: "OLD", Name: "Old Dept", Active: false}}
	if code, match, note := matchRemapValue("old dept", inactiveOnly); code != "OLD" || match != RemapMatchName || note == "" {
		t.Errorf("inactive name: %q %s %q", code, match, note)
	}
}

func TestPlanRemapValues(t *testing.T) {
	src := map[string][]RemapSource{
		"FLEET":       {{Table: "wh_items", Column: "department", Rows: 2}},
		"Fleet":       {{Table: "wh_stock_balances", Column: "department", Rows: 3}},
		"Maintenance": {{Table: "wh_movements", Column: "department", Rows: 9}},
		"Nobody":      {{Table: "wh_items", Column: "department", Rows: 1}},
	}
	values, mapping := planRemapValues(src, testCopy)
	want := map[string]string{"Fleet": "FLEET", "Maintenance": "MAINT"}
	if !reflect.DeepEqual(mapping, want) {
		t.Fatalf("mapping %v, want %v", mapping, want)
	}
	if len(values) != 4 || values[0].Value != "FLEET" || values[0].Change {
		t.Fatalf("an exact code is listed but does not change: %+v", values[0])
	}
	for _, v := range values {
		if v.Value == "Nobody" && (v.Match != RemapMatchUnmatched || v.Change) {
			t.Errorf("unmatched: %+v", v)
		}
		if v.Value == "Maintenance" && v.MapsToName != "Maintenance" {
			t.Errorf("maps_to_name: %+v", v)
		}
	}
}

func balancesTable() remapKeyedTable { return remapKeyedTables[0] }

func TestPlanKeyedRemapCollapsesAndSums(t *testing.T) {
	rows := []keyedRow{
		// One bin/lot/serial holding "Fleet", "fleet" and "FLEET": one row after.
		{ID: "b", Pos: "P1", Dept: "Fleet", Qty: 3, Status: "available"},
		{ID: "a", Pos: "P1", Dept: "fleet", Qty: 2, Status: "available"},
		{ID: "c", Pos: "P1", Dept: "FLEET", Qty: 5, Status: "available"},
		// A position with only a legacy value just moves.
		{ID: "d", Pos: "P2", Dept: "Fleet", Qty: 7, Status: "available"},
		// Already a code, nothing else there: untouched.
		{ID: "e", Pos: "P3", Dept: "FLEET", Qty: 1, Status: "available"},
	}
	plan := planKeyedRemap(balancesTable(), rows, map[string]string{"Fleet": "FLEET", "fleet": "FLEET"})
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts: %+v", plan.Conflicts)
	}
	if len(plan.Groups) != 2 {
		t.Fatalf("groups: %+v", plan.Groups)
	}
	g := plan.Groups[0]
	if g.Survivor != "c" || g.Changed || g.Target != "FLEET" || !reflect.DeepEqual(g.Losers, []string{"a", "b"}) || len(g.IDs) != 3 {
		t.Fatalf("the row already at FLEET survives and absorbs the others: %+v", g)
	}
	if m := plan.Merges[0]; m.Qty != 10 || m.Rows != 3 || !reflect.DeepEqual(m.From, []string{"FLEET", "Fleet", "fleet"}) {
		t.Fatalf("merge summary: %+v", m)
	}
	if g := plan.Groups[1]; g.Survivor != "d" || !g.Changed || len(g.Losers) != 0 {
		t.Fatalf("plain move: %+v", g)
	}
}

func TestPlanKeyedRemapNoSurvivorAtTarget(t *testing.T) {
	rows := []keyedRow{
		{ID: "z", Pos: "P1", Dept: "Fleet", Qty: 3, Status: "available"},
		{ID: "y", Pos: "P1", Dept: "fleet", Qty: 2, Status: "available"},
	}
	plan := planKeyedRemap(balancesTable(), rows, map[string]string{"Fleet": "FLEET", "fleet": "FLEET"})
	if len(plan.Groups) != 1 || plan.Groups[0].Survivor != "y" || !plan.Groups[0].Changed || plan.Merges[0].Qty != 5 {
		t.Fatalf("lowest id survives and moves: %+v %+v", plan.Groups, plan.Merges)
	}
}

func TestPlanKeyedRemapConflictHoldsTheValueBack(t *testing.T) {
	rows := map[string][]keyedRow{
		"wh_stock_balances": {
			// Same position, one on hold: cannot be summed.
			{ID: "a", Pos: "P1", Dept: "Fleet", Qty: 3, Status: "hold"},
			{ID: "b", Pos: "P1", Dept: "FLEET", Qty: 5, Status: "available"},
			// Elsewhere "Fleet" could move, but it is held back everywhere.
			{ID: "c", Pos: "P2", Dept: "Fleet", Qty: 1, Status: "available"},
			// "Maintenance" is unaffected.
			{ID: "d", Pos: "P3", Dept: "Maintenance", Qty: 1, Status: "available"},
		},
	}
	mapping, plans, conflicts, held := planAllKeyed(rows, map[string]string{"Fleet": "FLEET", "Maintenance": "MAINT"})
	if !held["Fleet"] || held["Maintenance"] {
		t.Fatalf("held: %v", held)
	}
	if _, ok := mapping["Fleet"]; ok || mapping["Maintenance"] != "MAINT" {
		t.Fatalf("mapping: %v", mapping)
	}
	if len(conflicts) != 1 || conflicts[0].Into != "FLEET" {
		t.Fatalf("conflicts: %+v", conflicts)
	}
	bp := plans["wh_stock_balances"]
	if len(bp.Groups) != 1 || bp.Groups[0].Survivor != "d" {
		t.Fatalf("only Maintenance moves: %+v", bp.Groups)
	}
}

func TestPlanKeyedRemapCountedLinesConflict(t *testing.T) {
	counts := remapKeyedTables[1]
	if counts.Table != "wh_count_lines" {
		t.Fatal("table order changed")
	}
	rows := []keyedRow{
		{ID: "a", Pos: "P1", Dept: "Fleet", Status: "pending", Qty: 1},
		{ID: "b", Pos: "P1", Dept: "FLEET", Status: "counted:b", Qty: 1},
	}
	plan := planKeyedRemap(counts, rows, map[string]string{"Fleet": "FLEET"})
	if len(plan.Conflicts) != 1 || len(plan.Groups) != 0 {
		t.Fatalf("a counted line cannot absorb another: %+v", plan)
	}
}
