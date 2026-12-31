package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/models"
	"iag-warehouse/backend/internal/store"
)

func (a *API) ListFacilities(c *gin.Context) {
	items, err := a.Store.ListFacilities(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateFacility(c *gin.Context) {
	var body struct {
		// Code may be blank: the store gives the site the next one.
		Code     string `json:"code"`
		Name     string `json:"name"`
		SiteType string `json:"site_type"`
		Address  string `json:"address"`
		Status   string `json:"status"`
		// Department is the owning HR department code; blank = central store.
		Department string         `json:"department"`
		Attrs      map[string]any `json:"attrs"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Name == "" || body.SiteType == "" {
		badRequest(c, "name and site_type are required")
		return
	}
	if body.Status != "" && !models.ValidFacilityStatus(body.Status) {
		badRequest(c, "status must be one of: "+strings.Join(models.FacilityStatuses, ", "))
		return
	}
	if !models.ValidSiteType(body.SiteType) {
		badRequest(c, "site_type must be one of: "+strings.Join(models.SiteTypes, ", "))
		return
	}
	a.withIdempotency(c, func() (int, any) {
		f, err := a.Store.CreateFacility(c.Request.Context(), store.CreateFacilityInput{
			Code:       strings.TrimSpace(body.Code),
			Name:       body.Name,
			SiteType:   body.SiteType,
			Address:    body.Address,
			Status:     body.Status,
			Department: body.Department,
			Attrs:      body.Attrs,
		})
		if err != nil {
			return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
		}
		return http.StatusCreated, f
	})
}

func (a *API) GetFacility(c *gin.Context) {
	f, err := a.Store.GetFacilityByCode(c.Request.Context(), c.Param("code"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, f)
}

func (a *API) PatchFacility(c *gin.Context) {
	var body struct {
		Name     *string `json:"name"`
		SiteType *string `json:"site_type"`
		Address  *string `json:"address"`
		Status   *string `json:"status"`
		// Department: omit to keep, "" to make the site a central store site.
		Department *string        `json:"department"`
		Attrs      map[string]any `json:"attrs"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	if body.Status != nil && !models.ValidFacilityStatus(*body.Status) {
		badRequest(c, "status must be one of: "+strings.Join(models.FacilityStatuses, ", "))
		return
	}
	if body.SiteType != nil && !models.ValidSiteType(*body.SiteType) {
		badRequest(c, "site_type must be one of: "+strings.Join(models.SiteTypes, ", "))
		return
	}
	f, err := a.Store.UpdateFacility(c.Request.Context(), c.Param("code"), body.Name, body.SiteType, body.Address, body.Status, body.Department, body.Attrs)
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, f)
}

func (a *API) ListZones(c *gin.Context) {
	items, err := a.Store.ListZones(c.Request.Context(), c.Param("code"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateZone(c *gin.Context) {
	var body struct {
		Code     string         `json:"code"`
		Name     string         `json:"name"`
		ZoneType string         `json:"zone_type"`
		Attrs    map[string]any `json:"attrs"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Code == "" || body.ZoneType == "" {
		badRequest(c, "code and zone_type are required")
		return
	}
	a.withIdempotency(c, func() (int, any) {
		z, err := a.Store.CreateZone(c.Request.Context(), c.Param("code"), body.Code, body.Name, body.ZoneType, body.Attrs)
		if err != nil {
			return http.StatusInternalServerError, gin.H{"error": err.Error()}
		}
		return http.StatusCreated, z
	})
}

func (a *API) ListBins(c *gin.Context) {
	items, err := a.Store.ListBinsByZone(c.Request.Context(), c.Param("code"))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

func (a *API) CreateBin(c *gin.Context) {
	var body struct {
		Code            string         `json:"code"`
		CapacityKg      *float64       `json:"capacity_kg"`
		TemperatureBand *string        `json:"temperature_band"`
		RackCode        string         `json:"rack_code"` // optional; must be a rack in this zone
		Attrs           map[string]any `json:"attrs"`
	}
	if err := bindJSONCoerced(c, &body); err != nil || body.Code == "" {
		badRequest(c, "code is required")
		return
	}
	a.withIdempotency(c, func() (int, any) {
		b, err := a.Store.CreateBinInRack(c.Request.Context(), c.Param("code"), body.Code, body.RackCode, body.CapacityKg, body.TemperatureBand, body.Attrs)
		if err != nil {
			if errors.Is(err, store.ErrInvalidArgument) || errors.Is(err, store.ErrNotFound) {
				return statusForStoreErr(err), gin.H{"error": messageForStoreErr(err)}
			}
			return http.StatusInternalServerError, gin.H{"error": err.Error()}
		}
		return http.StatusCreated, b
	})
}

func (a *API) BinStock(c *gin.Context) {
	items, err := a.Store.ListBinStock(c.Request.Context(), c.Param("code"), a.departmentQuery(c))
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}
