package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

// Stock categories (migration 042): the editable list of stock types every
// department's items fall into. There is no DELETE; a category is deactivated.

func (a *API) ListStockCategories(c *gin.Context) {
	includeInactive := strings.EqualFold(strings.TrimSpace(c.Query("include_inactive")), "true")
	items, err := a.Store.ListStockCategories(c.Request.Context(), includeInactive)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateStockCategory(c *gin.Context) {
	var body struct {
		Code          string `json:"code"`
		Name          string `json:"name"`
		MaterialClass string `json:"material_class"`
		TrackingMode  string `json:"tracking_mode"`
		Department    string `json:"department"`
		SortOrder     int    `json:"sort_order"`

		FixedAsset        bool    `json:"fixed_asset"`
		FixedAssetMinCost float64 `json:"fixed_asset_min_cost"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	in, msg := newStockCategory(body.Code, body.Name, body.MaterialClass, body.TrackingMode, body.Department, body.SortOrder)
	if msg != "" {
		badRequest(c, msg)
		return
	}
	in.FixedAsset, in.FixedAssetMinCost = body.FixedAsset, body.FixedAssetMinCost
	a.withIdempotency(c, func() (int, any) {
		cat, err := a.Store.CreateStockCategory(c.Request.Context(), in)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, cat
	})
}

// newStockCategory checks a create body and builds the row, making the code
// from the name when none was sent. It returns a message for a 400, or "".
func newStockCategory(code, name, materialClass, trackingMode, department string, sortOrder int) (models.StockCategory, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return models.StockCategory{}, "name is required"
	}
	if !validMaterialClass(materialClass) {
		return models.StockCategory{}, "material_class must be one of: " + strings.Join(models.MaterialClasses, ", ")
	}
	if !validTrackingMode(trackingMode) {
		return models.StockCategory{}, "tracking_mode must be one of: " + strings.Join(models.TrackingModes, ", ")
	}
	if strings.TrimSpace(code) == "" {
		code = models.CategoryCodeFromName(name)
		if code == "" {
			return models.StockCategory{}, "name must contain a letter or digit to build a code from, or send a code"
		}
	} else {
		var good bool
		if code, good = models.NormalizeCategoryCode(code); !good {
			return models.StockCategory{}, "code must be letters, digits, - or _, at most 40 characters"
		}
	}
	return models.StockCategory{
		Code:          code,
		Name:          name,
		MaterialClass: materialClass,
		TrackingMode:  trackingMode,
		Department:    strings.TrimSpace(department),
		SortOrder:     sortOrder,
	}, ""
}

func (a *API) PatchStockCategory(c *gin.Context) {
	var body struct {
		Name          *string `json:"name"`
		MaterialClass *string `json:"material_class"`
		TrackingMode  *string `json:"tracking_mode"`
		Department    *string `json:"department"`
		Active        *bool   `json:"active"`
		SortOrder     *int    `json:"sort_order"`

		FixedAsset        *bool    `json:"fixed_asset"`
		FixedAssetMinCost *float64 `json:"fixed_asset_min_cost"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	if body.Name != nil && strings.TrimSpace(*body.Name) == "" {
		badRequest(c, "name cannot be empty")
		return
	}
	if body.MaterialClass != nil && !validMaterialClass(*body.MaterialClass) {
		badRequest(c, "material_class must be one of: "+strings.Join(models.MaterialClasses, ", "))
		return
	}
	if body.TrackingMode != nil && !validTrackingMode(*body.TrackingMode) {
		badRequest(c, "tracking_mode must be one of: "+strings.Join(models.TrackingModes, ", "))
		return
	}
	cat, err := a.Store.UpdateStockCategory(c.Request.Context(), c.Param("code"), store.StockCategoryPatch{
		Name:          body.Name,
		MaterialClass: body.MaterialClass,
		TrackingMode:  body.TrackingMode,
		Department:    body.Department,
		Active:        body.Active,
		SortOrder:     body.SortOrder,

		FixedAsset:        body.FixedAsset,
		FixedAssetMinCost: body.FixedAssetMinCost,
	})
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, cat)
}

// Racks: site -> zone -> rack -> bin (migration 042). No DELETE; retire.

func (a *API) ListRacks(c *gin.Context) {
	items, err := a.Store.ListRacksByZone(c.Request.Context(), c.Param("code"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateRack(c *gin.Context) {
	var body struct {
		Code  string         `json:"code"`
		Name  string         `json:"name"`
		Attrs map[string]any `json:"attrs"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	body.Code = strings.TrimSpace(body.Code)
	if body.Code == "" {
		badRequest(c, "code is required")
		return
	}
	a.withIdempotency(c, func() (int, any) {
		r, err := a.Store.CreateRack(c.Request.Context(), c.Param("code"), body.Code, body.Name, body.Attrs)
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, r
	})
}

func (a *API) PatchRack(c *gin.Context) {
	var body struct {
		Name   *string        `json:"name"`
		Status *string        `json:"status"`
		Attrs  map[string]any `json:"attrs"`
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	r, err := a.Store.UpdateRack(c.Request.Context(), c.Param("code"), body.Name, body.Status, body.Attrs)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, r)
}

func (a *API) ListRackBins(c *gin.Context) {
	items, err := a.Store.ListBinsByRack(c.Request.Context(), c.Param("code"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}
