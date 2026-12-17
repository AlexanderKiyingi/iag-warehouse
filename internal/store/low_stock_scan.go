package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// LowStockScanSetting is the one row of wh_low_stock_scan.
type LowStockScanSetting struct {
	// EveryHours is nil when Settings never set it (the env default applies);
	// 0 means off.
	EveryHours *int
	LastRunAt  *time.Time
	LastItems  *int
	UpdatedAt  *time.Time
}

// MaxLowStockScanHours caps the interval at 30 days.
const MaxLowStockScanHours = 720

func (s *Store) GetLowStockScan(ctx context.Context) (LowStockScanSetting, error) {
	var out LowStockScanSetting
	err := s.pool.QueryRow(ctx, `
		SELECT every_hours, last_run_at, last_items, updated_at
		FROM wh_low_stock_scan WHERE id`).Scan(&out.EveryHours, &out.LastRunAt, &out.LastItems, &out.UpdatedAt)
	if err != nil {
		return out, fmt.Errorf("read low-stock scan setting: %w", err)
	}
	return out, nil
}

// SetLowStockScan saves the interval chosen in Settings (0 = off).
func (s *Store) SetLowStockScan(ctx context.Context, hours int, by *uuid.UUID) (LowStockScanSetting, error) {
	if hours < 0 || hours > MaxLowStockScanHours {
		return LowStockScanSetting{}, fmt.Errorf("%w: every_hours must be between 0 (off) and %d", ErrInvalidArgument, MaxLowStockScanHours)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO wh_low_stock_scan (id, every_hours, updated_at, updated_by)
		VALUES (TRUE, $1, now(), $2)
		ON CONFLICT (id) DO UPDATE SET every_hours = $1, updated_at = now(), updated_by = $2`, hours, by); err != nil {
		return LowStockScanSetting{}, fmt.Errorf("save low-stock scan setting: %w", err)
	}
	return s.GetLowStockScan(ctx)
}
