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
	// FinanceAssets asks Finance about assets; nil when not connected.
	FinanceAssets AssetTags
}

// AssetTags is what Stores asks Finance about assets.
type AssetTags interface {
	Taken(ctx context.Context, tag string) (bool, error)
	// Status is the state of Finance's asset with this number, "" when it has none.
	Status(ctx context.Context, ref string) (string, error)
	// UnderConstructionOn says whether Finance takes assets not yet in service.
	UnderConstructionOn(ctx context.Context) (bool, error)
}
