package handlers

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/lowstock"
	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// lowStockScanView is what Settings shows: the interval in force, whether it
// came from Settings or the service's default, and when the scan last ran.
type lowStockScanView struct {
	EveryHours   int        `json:"every_hours"`
	Source       string     `json:"source"` // "settings" or "default"
	DefaultHours int        `json:"default_hours"`
	LastRunAt    *time.Time `json:"last_run_at"`
	LastItems    *int       `json:"last_items"`
	UpdatedAt    *time.Time `json:"updated_at"`
}

func (a *API) lowStockScanView(s store.LowStockScanSetting) lowStockScanView {
	v := lowStockScanView{
		EveryHours:   int(lowstock.Interval(s.EveryHours, a.Cfg.LowStockScanEvery) / time.Hour),
		Source:       "default",
		DefaultHours: int(a.Cfg.LowStockScanEvery / time.Hour),
		LastRunAt:    s.LastRunAt,
		LastItems:    s.LastItems,
		UpdatedAt:    s.UpdatedAt,
	}
	if s.EveryHours != nil {
		v.Source = "settings"
	}
	return v
}

// GetLowStockScan — GET /settings/low-stock-scan.
func (a *API) GetLowStockScan(c *gin.Context) {
	s, err := a.Store.GetLowStockScan(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, a.lowStockScanView(s))
}

// SetLowStockScan — PUT /settings/low-stock-scan {"every_hours": 24}; 0 = off.
func (a *API) SetLowStockScan(c *gin.Context) {
	var body struct {
		EveryHours *int `json:"every_hours"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.EveryHours == nil {
		badRequest(c, "every_hours is required (0 turns the scan off)")
		return
	}
	var by *uuid.UUID
	if uid, okUID := middleware.UserID(c); okUID {
		by = &uid
	}
	s, err := a.Store.SetLowStockScan(c.Request.Context(), *body.EveryHours, by)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, a.lowStockScanView(s))
}
