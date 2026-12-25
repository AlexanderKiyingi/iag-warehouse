package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

// The disposal approval tiers move onto platform-go's chainstore when
// APPROVAL_CHAINS_FROM_DB is on. What that adds over wh_disposal_approval_tiers:
//
//   - the bands and who signs them are edited through the shared admin API
//     (draft, then confirm by a second person: disposals write off assets and
//     take proceeds, so the chain moves money), with a change log;
//   - a disposal pins the version it was requested on ("disposal@2") and is
//     judged on those bands until it closes.
//
// The signing rules do not change and are still applied by ApproveDisposal and
// RejectDisposal: every band the disposal value is above signs, lowest first,
// by someone holding the band's permission (a desk here is a band held by
// permission, not by role or group); one person cannot sign two bands; the
// requester cannot sign; a holder of any required band's permission may
// reject. The stored chain is therefore read for its bands, and the engine is
// not used to walk it.
//
// The first start with the switch on seeds the chain from the current
// wh_disposal_approval_tiers rows, so nothing changes until someone edits it.
// Turning the switch off goes back to the rows, without edits made since.

const (
	// DisposalChainKey is the one chain warehouse stores.
	DisposalChainKey = "disposal"
	// chainStoreService is the service name chainstore rows carry.
	chainStoreService = "warehouse"
	// holderPattern lets any role reach the desk; the permission decides.
	holderPattern = ".+"
)

// UseChainStore switches the tier matrix to chainstore. Call once at startup,
// before serving.
func (s *Store) UseChainStore(ctx context.Context) error {
	tiers, err := s.tierTableRows(ctx)
	if err != nil {
		return fmt.Errorf("read the tier table for the chainstore seed: %w", err)
	}
	if len(tiers) == 0 {
		return errors.New("wh_disposal_approval_tiers has no rows to seed the disposal chain from")
	}
	st, err := chainstore.New(s.pool, chainStoreService, []chainstore.Default{{
		Chain:      disposalChainFromTiers(tiers),
		MovesMoney: true,
	}})
	if err != nil {
		return err
	}
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := st.Seed(ctx); err != nil {
		return err
	}
	s.chains = st
	return nil
}

// DisableChainStore goes back to the tier table. Tests only.
func (s *Store) DisableChainStore() { s.chains = nil }

// ChainStore is the store when APPROVAL_CHAINS_FROM_DB is on, else nil.
func (s *Store) ChainStore() *chainstore.Store { return s.chains }

// disposalPin is the key a new disposal stores: the active version, pinned,
// when chainstore is on; blank otherwise.
func (s *Store) disposalPin(ctx context.Context) (string, error) {
	if s.chains == nil {
		return "", nil
	}
	return s.chains.Pin(ctx, DisposalChainKey)
}

// disposalTiersFor is the bands a disposal pinned to pin is judged on. A blank
// pin (a disposal that started on the table, or any while the switch is off)
// reads the table.
func (s *Store) disposalTiersFor(ctx context.Context, pin string) ([]DisposalApprovalTier, error) {
	if s.chains == nil || strings.TrimSpace(pin) == "" {
		return s.tierTableRows(ctx)
	}
	key, version := chainstore.SplitKey(pin)
	def, err := s.chains.Version(ctx, key, version)
	if err != nil {
		return nil, fmt.Errorf("disposal chain %s: %w", pin, err)
	}
	return disposalTiersFromChain(def), nil
}

func disposalChainFromTiers(tiers []DisposalApprovalTier) approvalchain.Chain {
	c := approvalchain.Chain{
		Key:           DisposalChainKey,
		Label:         "Asset disposal approval tiers",
		TerminalLabel: "Approved",
		// A disposal valued at nothing needs no signature.
		AllowAutoApprove: true,
		NoRepeatApprover: true,
	}
	for _, t := range tiers {
		label := strings.TrimSpace(t.Label)
		if label == "" {
			label = fmt.Sprintf("Tier %d", t.Tier)
		}
		c.Desks = append(c.Desks, approvalchain.Desk{
			Key:          approvalchain.DeskKey(fmt.Sprintf("tier%d", t.Tier)),
			Label:        label,
			RolePatterns: []string{holderPattern},
			MinAmount:    t.MinAmount,
			RequiredPerm: strings.TrimSpace(t.RequiredPerm),
		})
	}
	return c
}

// disposalTiersFromChain reads a stored version back as bands. A band's number
// is its place in the chain, stable because a pinned version never changes. A
// band's ceiling is where the next one starts (shown, never judged).
func disposalTiersFromChain(def chainstore.Definition) []DisposalApprovalTier {
	out := make([]DisposalApprovalTier, 0, len(def.Desks))
	for i, d := range def.Desks {
		t := DisposalApprovalTier{Tier: i + 1, Label: d.Label, MinAmount: d.MinValue, RequiredPerm: d.RequiredPerm}
		if i+1 < len(def.Desks) && def.Desks[i+1].MinValue > d.MinValue {
			m := def.Desks[i+1].MinValue
			t.MaxAmount = &m
		}
		out = append(out, t)
	}
	return out
}
