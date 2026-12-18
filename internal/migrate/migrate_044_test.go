package migrate

import (
	"strings"
	"testing"

	"iag-warehouse/backend/migrations"
)

// 044's function body is dollar-quoted; the splitter must hand it to
// Postgres whole, and every statement must be re-runnable.
func TestMigration044SplitsIntoWholeStatements(t *testing.T) {
	body, err := migrations.FS.ReadFile("044_hr_departments.sql")
	if err != nil {
		t.Fatal(err)
	}
	var stmts []string
	for _, c := range splitStatements(strings.ReplaceAll(string(body), "\r\n", "\n")) {
		if c = strings.TrimSpace(stripComments(c)); c != "" {
			stmts = append(stmts, c)
		}
	}
	if len(stmts) != 6 {
		t.Fatalf("got %d statements, want 6 (table, index, function, settings table, settings row, key function): %q", len(stmts), stmts)
	}
	for _, s := range stmts {
		switch {
		case strings.HasPrefix(s, "CREATE TABLE IF NOT EXISTS wh_departments"),
			strings.HasPrefix(s, "CREATE TABLE IF NOT EXISTS wh_department_settings"),
			strings.HasPrefix(s, "CREATE INDEX IF NOT EXISTS"):
		case strings.HasPrefix(s, "INSERT INTO wh_department_settings"):
			if !strings.Contains(s, "ON CONFLICT (id) DO NOTHING") {
				t.Fatalf("settings row insert not re-runnable: %s", s)
			}
		case strings.HasPrefix(s, "CREATE OR REPLACE FUNCTION wh_department_code"),
			strings.HasPrefix(s, "CREATE OR REPLACE FUNCTION wh_department_key"):
			if !strings.HasSuffix(s, "LANGUAGE sql STABLE;") {
				t.Fatalf("function cut short: %s", s)
			}
		default:
			t.Fatalf("not re-runnable: %s", s)
		}
	}
}

func stripComments(sql string) string {
	var out []string
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
