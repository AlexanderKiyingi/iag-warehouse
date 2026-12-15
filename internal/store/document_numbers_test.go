package store

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"iag-warehouse/backend/migrations"
)

// Receipts and issues carry readable numbers (migration 039). These tests run
// against a real Postgres (WAREHOUSE_TEST_DATABASE_URL), because what they check
// is the counter row lock and the backfill SQL, neither of which a stub reaches.

func docSeq(t *testing.T, no *string, prefix string) int {
	t.Helper()
	if no == nil {
		t.Fatalf("no %s number minted", prefix)
	}
	re := regexp.MustCompile(fmt.Sprintf(`^%s-%d-(\d{6,})$`, prefix, time.Now().UTC().Year()))
	m := re.FindStringSubmatch(*no)
	if m == nil {
		t.Fatalf("number %q is not %s-YEAR-000001 style", *no, prefix)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func TestReceiptAndIssueNumbersAreMintedInSequence(t *testing.T) {
	s, ctx := testPool(t)
	f := newFixture(t, s, ctx)

	mkReceipt := func() int {
		r, err := s.CreateReceipt(ctx, CreateReceiptInput{
			ReceiptType: "standard",
			Lines:       []ReceiptLineInput{{ItemID: f.item.ID, Qty: 10, UOM: "kg", BinCode: f.bulkBin.Code, UnitCost: 1}},
		})
		if err != nil {
			t.Fatalf("receipt: %v", err)
		}
		got, err := s.GetReceipt(ctx, r.ID)
		if err != nil || got.ReceiptNo == nil || *got.ReceiptNo != *r.ReceiptNo {
			t.Fatalf("detail read lost the number: %v %v", err, got.ReceiptNo)
		}
		if _, err := s.PostReceipt(ctx, r.ID, nil); err != nil {
			t.Fatalf("post receipt: %v", err)
		}
		return docSeq(t, r.ReceiptNo, "GR")
	}
	r1, r2 := mkReceipt(), mkReceipt()
	if r2 != r1+1 {
		t.Fatalf("receipt numbers not consecutive: %d then %d", r1, r2)
	}

	cc := "CC-" + f.suffix
	mkIssue := func() int {
		iss, err := s.CreateIssue(ctx, CreateIssueInput{
			CostCenter: &cc,
			Lines:      []IssueLineInput{{ItemID: f.item.ID, Qty: 1, UOM: "kg", BinCode: f.bulkBin.Code}},
		})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		list, err := s.ListIssues(ctx, "", 200)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		found := false
		for _, it := range list {
			if it.ID == iss.ID {
				found = it.IssueNo != nil && *it.IssueNo == *iss.IssueNo
			}
		}
		if !found {
			t.Fatalf("list read lost the issue number")
		}
		return docSeq(t, iss.IssueNo, "IS")
	}
	i1, i2 := mkIssue(), mkIssue()
	if i2 != i1+1 {
		t.Fatalf("issue numbers not consecutive: %d then %d", i1, i2)
	}
}

// TestReceiptIssueBackfill inserts rows the way they existed before 039 (no
// number), re-runs the migration body, and checks the rows are numbered in
// creation order and the counter continues after them.
func TestReceiptIssueBackfill(t *testing.T) {
	s, ctx := testPool(t)

	// A year nothing else in the suite writes, so the expectation is exact even
	// on a reused scratch database: clear it first.
	const year = 2003
	for _, q := range []string{
		`DELETE FROM wh_receipts WHERE receipt_no LIKE 'GR-2003-%'`,
		`DELETE FROM wh_issues WHERE issue_no LIKE 'IS-2003-%'`,
		`DELETE FROM wh_document_counters WHERE scope IN ('receipt:2003', 'issue:2003')`,
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}

	base := time.Date(year, 3, 1, 8, 0, 0, 0, time.UTC)
	var rIDs, iIDs []string
	// Inserted newest first, so creation order and insert order disagree.
	for k := 2; k >= 0; k-- {
		var id string
		if err := s.pool.QueryRow(ctx, `
			INSERT INTO wh_receipts (receipt_type, created_at, updated_at) VALUES ('standard', $1, $1)
			RETURNING id::text`, base.Add(time.Duration(k)*time.Hour)).Scan(&id); err != nil {
			t.Fatalf("old receipt: %v", err)
		}
		rIDs = append([]string{id}, rIDs...)
		if err := s.pool.QueryRow(ctx, `
			INSERT INTO wh_issues (cost_center, created_at, updated_at) VALUES ('CC-OLD', $1, $1)
			RETURNING id::text`, base.Add(time.Duration(k)*time.Hour)).Scan(&id); err != nil {
			t.Fatalf("old issue: %v", err)
		}
		iIDs = append([]string{id}, iIDs...)
	}

	body, err := migrations.FS.ReadFile("039_receipt_issue_numbers.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	for _, stmt := range strings.Split(string(body), ";\n\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("backfill: %v\n%s", err, stmt)
		}
	}

	check := func(table, col, prefix string, ids []string, scope string) {
		for k, id := range ids {
			var no *string
			if err := s.pool.QueryRow(ctx, `SELECT `+col+` FROM `+table+` WHERE id = $1`, id).Scan(&no); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			want := fmt.Sprintf("%s-%d-%06d", prefix, year, k+1)
			if no == nil || *no != want {
				t.Fatalf("%s row %d: got %v, want %s", table, k, no, want)
			}
		}
		var next int64
		if err := s.pool.QueryRow(ctx, `SELECT next_value FROM wh_document_counters WHERE scope = $1`, scope).Scan(&next); err != nil {
			t.Fatalf("counter %s: %v", scope, err)
		}
		if next != int64(len(ids)+1) {
			t.Fatalf("counter %s = %d, want %d", scope, next, len(ids)+1)
		}
	}
	check("wh_receipts", "receipt_no", "GR", rIDs, "receipt:2003")
	check("wh_issues", "issue_no", "IS", iIDs, "issue:2003")
}
