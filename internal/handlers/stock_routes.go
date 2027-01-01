package handlers

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// Stock routes: named paths stock takes through a warehouse. Kept by the
// warehouse so a route saved in the Inventory app survives a reload. Routes are
// set inactive, never deleted.

type stockRouteBody struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Steps        string `json:"steps"`
	FacilityCode string `json:"facility_code"`
	Status       string `json:"status"`
	Notes        string `json:"notes"`
}

func (b stockRouteBody) input() store.StockRouteInput {
	return store.StockRouteInput{
		Name: b.Name, Kind: b.Kind, Steps: b.Steps, FacilityCode: b.FacilityCode, Status: b.Status, Notes: b.Notes,
	}
}

func (a *API) ListStockRoutes(c *gin.Context) {
	routes, err := a.Store.ListStockRoutes(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": routes})
}

func (a *API) CreateStockRoute(c *gin.Context) {
	var body stockRouteBody
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	in := body.input()
	if uid, okUID := middleware.UserID(c); okUID {
		in.CreatedBy = &uid
	}
	route, err := a.Store.CreateStockRoute(c.Request.Context(), in)
	if err != nil {
		storeErr(c, err)
		return
	}
	created(c, route)
}

func (a *API) UpdateStockRoute(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		badRequest(c, "invalid id")
		return
	}
	var body stockRouteBody
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "invalid JSON")
		return
	}
	route, err := a.Store.UpdateStockRoute(c.Request.Context(), id, body.input())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, route)
}
