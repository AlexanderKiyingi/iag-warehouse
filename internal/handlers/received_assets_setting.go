package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

// Receiving machines as assets: the switch, and which stock categories count
// as fixed assets. Both the Inventory and the Finance app show it. Stores turns
// it on; which categories are fixed assets, and from what cost, is Finance's to
// say, so Finance's people may set that without rights over the item list.

// Permissions of Finance that may read or set the categories.
var (
	financeAssetReaders  = []string{"finance.view_ledger", "finance.run_depreciation", "finance.manage_settings", "finance.change_ledger"}
	financeAssetDeciders = []string{"finance.run_depreciation", "finance.manage_settings", "finance.change_ledger"}
)

func requireAnyPermission(codes ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		for _, code := range codes {
			if middleware.HasPerm(c, code) {
				c.Next()
				return
			}
		}
		middleware.RequirePermission(codes[0])(c)
	}
}

func registerReceivedAssetsRoutes(g *gin.RouterGroup, a *API) {
	g.GET("/settings/received-assets", requireAnyPermission(append([]string{"warehouse.view_item"}, financeAssetReaders...)...), a.GetReceivedAssets)
	g.PUT("/settings/received-assets", middleware.RequirePermission("warehouse.change_item"), a.SetReceivedAssets)
	g.PATCH("/settings/received-assets/categories/:code", requireAnyPermission(append([]string{"warehouse.change_item"}, financeAssetDeciders...)...), a.SetFixedAssetCategory)
}

type fixedAssetCategory struct {
	Code              string  `json:"code"`
	Name              string  `json:"name"`
	FixedAsset        bool    `json:"fixed_asset"`
	FixedAssetMinCost float64 `json:"fixed_asset_min_cost"`
}

type receivedAssetsView struct {
	Enabled    bool                 `json:"enabled"`
	Source     string               `json:"source"` // "settings" or "default"
	UpdatedBy  string               `json:"updated_by"`
	UpdatedAt  *time.Time           `json:"updated_at"`
	Currency   string               `json:"currency"`
	Categories []fixedAssetCategory `json:"categories"`
}

func (a *API) receivedAssetsView(ctx context.Context, s store.ReceivedAssetsSetting) (receivedAssetsView, error) {
	v := receivedAssetsView{Enabled: s.Enabled, Source: "default", UpdatedBy: s.UpdatedBy, UpdatedAt: s.UpdatedAt,
		Currency: a.Cfg.BaseCurrency, Categories: []fixedAssetCategory{}}
	if s.Saved {
		v.Source = "settings"
	}
	cats, err := a.Store.ListStockCategories(ctx, false)
	if err != nil {
		return v, err
	}
	for _, c := range cats {
		// Only equipment is tagged one by one (store.CheckFixedAssetCategory).
		if c.MaterialClass == models.MaterialEquipment {
			v.Categories = append(v.Categories, fixedAssetCategory{c.Code, c.Name, c.FixedAsset, c.FixedAssetMinCost})
		}
	}
	return v, nil
}

func (a *API) answerReceivedAssets(c *gin.Context) {
	s, err := a.Store.GetReceivedAssetsSetting(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	v, err := a.receivedAssetsView(c.Request.Context(), s)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, v)
}

// GetReceivedAssets — GET /settings/received-assets.
func (a *API) GetReceivedAssets(c *gin.Context) { a.answerReceivedAssets(c) }

// SetReceivedAssets — PUT /settings/received-assets {"enabled": true}. It is
// turned on only when Finance can take the assets: otherwise machines would be
// received that nobody could put in service.
func (a *API) SetReceivedAssets(c *gin.Context) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Enabled == nil {
		badRequest(c, "say whether machines are received as assets (enabled)")
		return
	}
	if *body.Enabled {
		if code, msg := a.financeTakesAssets(c.Request.Context()); msg != "" {
			c.JSON(code, gin.H{"error": msg})
			return
		}
	}
	if _, err := a.Store.SetReceivedAssetsSetting(c.Request.Context(), *body.Enabled, middleware.ActorEmail(c)); err != nil {
		storeErr(c, err)
		return
	}
	a.answerReceivedAssets(c)
}

// financeTakesAssets says what still stops Finance from taking received
// assets, or "".
func (a *API) financeTakesAssets(ctx context.Context) (int, string) {
	if a.FinanceAssets == nil || a.Bus == nil || !a.Bus.Enabled() {
		return http.StatusConflict, "Stores is not connected to Finance, so Finance would not hear about the assets. Ask the administrator to connect them."
	}
	on, err := a.FinanceAssets.UnderConstructionOn(ctx)
	if err != nil {
		slog.Error("read Finance's assets under construction switch", "err", err)
		return http.StatusBadGateway, "Finance could not be reached to check that it is ready. Try again in a moment."
	}
	if !on {
		return http.StatusConflict, "Turn on assets under construction in the Finance app's settings first. Finance puts the machines in service from there."
	}
	return 0, ""
}

// SetFixedAssetCategory — PATCH /settings/received-assets/categories/:code
// {"fixed_asset": true, "fixed_asset_min_cost": 1000000}.
func (a *API) SetFixedAssetCategory(c *gin.Context) {
	var body struct {
		FixedAsset        *bool    `json:"fixed_asset"`
		FixedAssetMinCost *float64 `json:"fixed_asset_min_cost"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || (body.FixedAsset == nil && body.FixedAssetMinCost == nil) {
		badRequest(c, "send fixed_asset, fixed_asset_min_cost or both")
		return
	}
	if _, err := a.Store.UpdateStockCategory(c.Request.Context(), c.Param("code"),
		store.StockCategoryPatch{FixedAsset: body.FixedAsset, FixedAssetMinCost: body.FixedAssetMinCost}); err != nil {
		storeErr(c, err)
		return
	}
	a.answerReceivedAssets(c)
}
