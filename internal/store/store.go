package store

import (
	"context"
	"errors"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
	"github.com/alvor-technologies/iag-platform-go/uom"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-warehouse/backend/internal/deptnames"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/inventory"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("conflict")
var ErrInsufficientStock = errors.New("insufficient stock")
var ErrStockNotAvailable = errors.New("stock not available for issue")
var ErrForbidden = errors.New("forbidden")
var ErrInvalidArgument = errors.New("invalid argument")

type Store struct {
	// chains is the stored disposal approval chain when
	// APPROVAL_CHAINS_FROM_DB is on (see disposal_chain_store.go).
	chains    *chainstore.Store
	pool      *pgxpool.Pool
	bus       *events.Bus
	invBridge *inventory.Bridge
	// costingEnabled turns on weighted-average costing on valued movement paths
	// (receipt/issue/adjustment). Off → movements carry no cost and finance no-ops.
	costingEnabled bool
	baseCurrency   string
	// itemLifecycle gates receipts and issues on wh_items.status (migration 026).
	// Off → status is informational, which is how every release before it behaved.
	itemLifecycle bool
	// depts caches HR department names (migration 044) for responses and events.
	depts *deptNameCache
	// uomStrict refuses a unit label an item does not define; off keeps the
	// legacy 1:1 fallback for items with no listed units (UOM_STRICT).
	uomStrict bool
	uomCat    *uom.Catalogue
	// lowStockGeneralDept is the department charged for low General stock
	// (LOW_STOCK_GENERAL_DEPARTMENT); "" keeps the top-issuer guess.
	lowStockGeneralDept string
	// receiptAssets makes tagged assets of the lines of marked categories
	// (RECEIPTS_CREATE_ASSETS, migration 056).
	receiptAssets bool
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, baseCurrency: "UGX", depts: &deptNameCache{}}
}

// SetCosting enables weighted-average costing and sets the base currency stamped
// on valued movement events.
func (s *Store) SetCosting(enabled bool, baseCurrency string) {
	s.costingEnabled = enabled
	if baseCurrency != "" {
		s.baseCurrency = baseCurrency
	}
}

// SetLowStockGeneralDepartment names the department charged when the shared
// General pool is low (LOW_STOCK_GENERAL_DEPARTMENT). Empty restores the
// default: the item's top issuer of the last 90 days.
func (s *Store) SetLowStockGeneralDepartment(code string) {
	s.lowStockGeneralDept = strings.TrimSpace(code)
}

func (s *Store) SetEventBus(bus *events.Bus) {
	s.bus = bus
	if bus != nil {
		s.invBridge = inventory.NewBridge(bus)
		// Events carry each department's HR name beside its code.
		bus.SetDepartmentNames(func(ctx context.Context) deptnames.Namer {
			names := s.DepartmentNames(ctx)
			return func(code string) string { return DepartmentName(names, code) }
		})
	}
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func (s *Store) EventBus() *events.Bus { return s.bus }

// isUniqueViolation reports whether err is a Postgres unique-constraint breach
// (23505). Several write paths rely on a partial unique index as the arbiter of
// "one of these at a time" — an open replenishment task per pick face, one
// barcode per string — and need to turn that into a conflict rather than a 500.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *Store) InventoryBridge() *inventory.Bridge { return s.invBridge }
