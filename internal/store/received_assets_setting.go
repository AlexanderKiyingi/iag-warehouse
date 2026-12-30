package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ReceivedAssetsSetting is the switch for receiving machines as assets.
type ReceivedAssetsSetting struct {
	Enabled bool
	// Saved is false while RECEIPTS_CREATE_ASSETS still applies.
	Saved     bool
	UpdatedBy string
	UpdatedAt *time.Time
}

func (s *Store) receivedAssetsSetting(ctx context.Context, q deptQuerier) (ReceivedAssetsSetting, error) {
	var (
		out     ReceivedAssetsSetting
		enabled *bool
	)
	if err := q.QueryRow(ctx, `SELECT enabled, updated_by, updated_at FROM wh_received_assets_setting WHERE id`).
		Scan(&enabled, &out.UpdatedBy, &out.UpdatedAt); err != nil {
		return out, fmt.Errorf("read received assets setting: %w", err)
	}
	out.Enabled = s.receiptAssets
	if enabled != nil {
		out.Enabled, out.Saved = *enabled, true
	}
	return out, nil
}

// GetReceivedAssetsSetting reads the switch.
func (s *Store) GetReceivedAssetsSetting(ctx context.Context) (ReceivedAssetsSetting, error) {
	return s.receivedAssetsSetting(ctx, s.pool)
}

// SetReceivedAssetsSetting saves the switch. Receipts already posted are not
// affected; a draft follows the switch as it is when the draft is posted.
func (s *Store) SetReceivedAssetsSetting(ctx context.Context, enabled bool, by string) (ReceivedAssetsSetting, error) {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO wh_received_assets_setting (id, enabled, updated_by, updated_at) VALUES (TRUE, $1, $2, NOW())
		ON CONFLICT (id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
		enabled, strings.TrimSpace(by)); err != nil {
		return ReceivedAssetsSetting{}, fmt.Errorf("save received assets setting: %w", err)
	}
	return s.GetReceivedAssetsSetting(ctx)
}
