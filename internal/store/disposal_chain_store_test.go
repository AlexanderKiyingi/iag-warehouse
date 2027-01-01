package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

// APPROVAL_CHAINS_FROM_DB: the disposal bands served from platform-go
// chainstore. Requires WAREHOUSE_TEST_DB / WAREHOUSE_TEST_DATABASE_URL.

func withDisposalChain(t *testing.T, s *Store, ctx context.Context) *chainstore.Store {
	t.Helper()
	clean := func() {
		for _, tbl := range []string{"approval_chain_changes", "approval_chain_desks", "approval_chains"} {
			_, _ = s.pool.Exec(ctx, "DELETE FROM "+tbl+" WHERE service = 'warehouse'")
		}
	}
	if err := s.UseChainStore(ctx); err != nil { // creates the schema on a fresh database
		t.Fatal(err)
	}
	s.DisableChainStore()
	clean()
	if err := s.UseChainStore(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DisableChainStore(); clean() })
	return s.ChainStore()
}

func editableDef(d chainstore.Definition) chainstore.Definition {
	// ActiveOne returns the store's cached slice; copy before editing.
	d.Desks = append([]chainstore.DeskDef(nil), d.Desks...)
	return d
}

func perms(codes ...string) func(string) bool {
	return func(p string) bool {
		for _, c := range codes {
			if c == p {
				return true
			}
		}
		return false
	}
}

// requestDisposal opens a pending disposal of the given value on a new asset.
func requestDisposal(t *testing.T, s *Store, ctx context.Context, proceeds float64, requester string) string {
	t.Helper()
	sfx := uuid.NewString()[:8]
	item, err := s.CreateItem(ctx, "DSP-"+sfx, "Disposal probe "+sfx, "equipment", "serial", "ea", 0, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	tag := strings.ToUpper("DSP-T-" + sfx)
	if _, err := s.CreateAsset(ctx, tag, nil, item.ID, nil, "good", nil); err != nil {
		t.Fatal(err)
	}
	d, err := s.DisposeAsset(ctx, DisposeAssetInput{AssetTag: tag, Method: "scrap", Reason: "probe", Proceeds: proceeds, RequestedBy: requester}, true)
	if err != nil {
		t.Fatal(err)
	}
	return d.ID.String() + "|" + d.ChainKey
}

func split(s string) (uuid.UUID, string) {
	id := uuid.MustParse(s[:36])
	return id, s[37:]
}

func TestDisposalChainSeedsFromTiersAndDecidesAtBandEdges(t *testing.T) {
	s, ctx := testPool(t)
	table, err := s.ListDisposalApprovalTiers(ctx) // switch off: the table
	if err != nil || len(table) == 0 {
		t.Fatalf("tier table: %v %v", table, err)
	}
	st := withDisposalChain(t, s, ctx)
	def, err := st.ActiveOne(ctx, DisposalChainKey)
	if err != nil || def.Version != 1 || !def.MovesMoney || len(def.Desks) != len(table) {
		t.Fatalf("seeded %+v %v", def, err)
	}
	stored, err := s.ListDisposalApprovalTiers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range table {
		got := stored[i]
		if got.Tier != want.Tier || got.Label != want.Label || got.MinAmount != want.MinAmount || got.RequiredPerm != want.RequiredPerm {
			t.Errorf("tier %d: stored %+v, table %+v", i+1, got, want)
		}
		if (got.MaxAmount == nil) != (want.MaxAmount == nil) || (got.MaxAmount != nil && *got.MaxAmount != *want.MaxAmount) {
			t.Errorf("tier %d: ceiling %v, table %v", i+1, got.MaxAmount, want.MaxAmount)
		}
	}

	pin, err := s.disposalPin(ctx)
	if err != nil || pin != "disposal@1" {
		t.Fatalf("pin %q %v", pin, err)
	}
	onChain, err := s.disposalTiersFor(ctx, pin)
	if err != nil {
		t.Fatal(err)
	}
	values := []float64{0, 0.004, 0.005, 0.01, 1}
	for _, tier := range table {
		for _, d := range []float64{-0.01, -0.005, 0, 0.004, 0.005, 0.006, 0.01} {
			values = append(values, tier.MinAmount+d)
		}
	}
	values = append(values, 1e9)
	for _, v := range values {
		want := requiredDisposalTiers(table, v)
		got := requiredDisposalTiers(onChain, v)
		if len(got) != len(want) {
			t.Errorf("value %v: stored needs %d tiers, table %d", v, len(got), len(want))
			continue
		}
		for i := range want {
			if got[i].Tier != want[i].Tier || got[i].RequiredPerm != want[i].RequiredPerm {
				t.Errorf("value %v: tier %d stored %+v, table %+v", v, i, got[i], want[i])
			}
		}
	}
}

// The signing rules are the same with the switch off and on.
func TestDisposalSigningRulesSameOnTableAndChain(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("chains=%v", on), func(t *testing.T) {
			s, ctx := testPool(t)
			if on {
				withDisposalChain(t, s, ctx)
			}
			t1, t2 := "warehouse.approve_disposal_tier1", "warehouse.approve_disposal_tier2"
			// 6,000,000: above the first two bands.
			id, key := split(requestDisposal(t, s, ctx, 6_000_000, "req@iag"))
			if (key != "") != on {
				t.Fatalf("pin %q with chains=%v", key, on)
			}
			if _, _, err := s.ApproveDisposal(ctx, id, "req@iag", perms(t1, t2), ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("requester approving: %v", err)
			}
			if _, _, err := s.ApproveDisposal(ctx, id, "alice@iag", perms(t2), ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("tier-2 holder signing tier 1: %v", err)
			}
			if _, p, err := s.ApproveDisposal(ctx, id, "alice@iag", perms(t1), ""); err != nil || p.Complete || p.NextTier == nil || *p.NextTier != 2 {
				t.Fatalf("tier 1: %+v %v", p, err)
			}
			if _, _, err := s.ApproveDisposal(ctx, id, "Alice@iag", perms(t1, t2), ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("alice twice: %v", err)
			}
			if _, _, err := s.ApproveDisposal(ctx, id, "bob@iag", perms(t1), ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("tier-1 holder signing tier 2: %v", err)
			}
			d, p, err := s.ApproveDisposal(ctx, id, "carol@iag", perms(t2), "")
			if err != nil || !p.Complete || d.Status != "executed" {
				t.Fatalf("final: %+v %+v %v", d, p, err)
			}

			id2, _ := split(requestDisposal(t, s, ctx, 6_000_000, "req@iag"))
			if _, _, err := s.RejectDisposal(ctx, id2, "bob@iag", perms(), ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("reject without a tier permission: %v", err)
			}
			if d, _, err := s.RejectDisposal(ctx, id2, "bob@iag", perms(t2), "no"); err != nil || d.Status != "rejected" {
				t.Fatalf("reject: %+v %v", d, err)
			}
		})
	}
}

// A disposal keeps the bands it started on after a confirmed change, and one
// that started on the table keeps reading the table.
func TestDisposalPinSurvivesConfirmedChange(t *testing.T) {
	s, ctx := testPool(t)
	tableID, tableKey := split(requestDisposal(t, s, ctx, 3_000_000, "req@iag"))
	if tableKey != "" {
		t.Fatalf("started on the table but pinned %q", tableKey)
	}
	st := withDisposalChain(t, s, ctx)
	oldID, oldKey := split(requestDisposal(t, s, ctx, 3_000_000, "req@iag"))
	if oldKey != "disposal@1" {
		t.Fatalf("pin %q", oldKey)
	}

	// Add a third signature from 2,000,000 up: tier 2 now starts there.
	def, err := st.ActiveOne(ctx, DisposalChainKey)
	if err != nil {
		t.Fatal(err)
	}
	def = editableDef(def)
	def.Desks[1].MinValue = 2_000_000
	if _, err := st.Draft(ctx, DisposalChainKey, def, "drafter@iag", "tier 2 from 2M"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Confirm(ctx, DisposalChainKey, "drafter@iag", "", true); !errors.Is(err, chainstore.ErrSameConfirmer) {
		t.Fatalf("self-confirm: %v", err)
	}
	if _, err := st.Confirm(ctx, DisposalChainKey, "other@iag", "", false); !errors.Is(err, chainstore.ErrMayNotConfirm) {
		t.Fatalf("confirm without permission: %v", err)
	}
	if tiers, _ := s.ListDisposalApprovalTiers(ctx); tiers[1].MinAmount != 5_000_000 {
		t.Fatalf("a draft changed the live bands: %+v", tiers[1])
	}
	if _, err := st.Confirm(ctx, DisposalChainKey, "other@iag", "", true); err != nil {
		t.Fatal(err)
	}
	if tiers, _ := s.ListDisposalApprovalTiers(ctx); tiers[1].MinAmount != 2_000_000 {
		t.Fatalf("live bands after confirm: %+v", tiers[1])
	}

	t1 := "warehouse.approve_disposal_tier1"
	// New 3M request: version 2, needs tier 2 as well.
	newID, newKey := split(requestDisposal(t, s, ctx, 3_000_000, "req@iag"))
	if newKey != "disposal@2" {
		t.Fatalf("new pin %q", newKey)
	}
	if d, p, err := s.ApproveDisposal(ctx, newID, "a@iag", perms(t1), ""); err != nil || p.Complete || d.Status == "executed" {
		t.Fatalf("v2 after tier 1: %+v %+v %v", d, p, err)
	}
	// The old one (version 1) finishes on tier 1 alone; the table one too.
	for _, id := range []uuid.UUID{oldID, tableID} {
		if d, p, err := s.ApproveDisposal(ctx, id, "a@iag", perms(t1), ""); err != nil || !p.Complete || d.Status != "executed" {
			t.Fatalf("old request: %+v %+v %v", d, p, err)
		}
	}
}
