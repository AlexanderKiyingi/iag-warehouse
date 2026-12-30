package handlers

import (
	"context"

	"iag-warehouse/backend/internal/auditlog"
	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/store"
)

type API struct {
	Cfg   *config.Config
	Store *store.Store
	Audit *auditlog.Store
	Bus   *events.Bus
	// FinanceAssets checks asset tags with Finance; nil when not connected.
	FinanceAssets AssetTags
}

// AssetTags says whether Finance already has an asset with a tag.
type AssetTags interface {
	Taken(ctx context.Context, tag string) (bool, error)
}
