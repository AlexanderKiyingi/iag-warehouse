package handlers

import (
	"github.com/alvor-technologies/iag-platform-go/settings"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/events"
)

// hiddenSettings are variables this service reads that IAG Admin does not
// list: secrets it must never show and platform plumbing (ports, audiences,
// topics, migrations) nobody should change from a settings page.
// settings_test.go fails when the code reads a variable that is in neither list.
var hiddenSettings = []string{
	"ENVIRONMENT", "SERVICE_NAME", "PORT", "LOG_LEVEL", "DATABASE_URL", "AUTO_MIGRATE",
	"AUTH_MODE", "JWT_ISSUER", "JWKS_URL", "AUDIENCE", "SERVICE_CLIENT_ID", "SERVICE_CLIENT_SECRET",
	"GATEWAY_API_PREFIX", "KAFKA_CLIENT_ID", "KAFKA_CONSUMER_GROUP", "KAFKA_OPERATIONS_TOPIC",
	"KAFKA_COMMERCIAL_TOPIC", "KAFKA_PRODUCTION_TOPIC", "KAFKA_QUALITY_TOPIC", "KAFKA_SUPPLY_CHAIN_TOPIC",
	"KAFKA_DLQ_TOPIC", "KAFKA_HR_TOPIC", "KAFKA_FINANCE_TOPIC", "WAREHOUSE_SERVICE_CALLERS",
	// Older names of CORS_ALLOWED_ORIGINS (declared below).
	"CORS_ALLOW_ORIGIN", "CORS_ORIGIN", "ALLOWED_ORIGINS", "CORS_ORIGINS",
}

// SettingsRegistry describes Warehouse's settings for IAG Admin
// (GET /api/v1/warehouse/admin/settings through the gateway).
func SettingsRegistry(c *config.Config) *settings.Registry {
	return settings.New("iag-warehouse",
		// Approvals
		settings.Setting{
			Key: "APPROVAL_CHAINS_FROM_DB", Group: "Approvals", Kind: settings.Bool, Default: "false",
			Label:       "Use the approval chains set in IAG Admin",
			Description: "Approvals follow the chains admins edit in IAG Admin (who approves, in what order, above which amounts), each record keeping the chain version it started on. Off: the built-in rules apply. Turn on one service at a time after a rehearsal.",
			Critical:    true,
			Current:     func() any { return c.ApprovalChainsFromDB },
		},

		// Items and Finance
		settings.Setting{
			Key: "ITEMS_FOLLOW_FINANCE", Group: "Items and Finance", Kind: settings.Bool, Default: "false",
			Label:       "Stock items follow Finance's item list",
			Description: "Create and update Warehouse items from Finance's stock items. Turn on before Finance's one-time import runs.",
			ConnectsTo:  "finance",
			Current:     func() any { return c.ItemsFollowFinance },
		},
		settings.Setting{
			Key: "ITEMS_CREATED_IN_FINANCE", Group: "Items and Finance", Kind: settings.Bool, Default: "false",
			Label:       "Items can only be created in Finance",
			Description: "On: Warehouse refuses new items and edits to an item's code, name, unit and category; only holds stay here.",
			ConnectsTo:  "finance",
			Needs: []settings.Need{
				{Tool: "warehouse", Key: "ITEMS_FOLLOW_FINANCE", Value: "true", Why: "the item list must already be linked to Finance's before Warehouse stops editing it"},
			},
			Current: func() any { return c.ItemsCreatedInFinance },
		},
		settings.Setting{
			Key: "RECEIPTS_CREATE_ASSETS", Group: "Items and Finance", Kind: settings.Bool, Default: "false",
			Label:       "Machines received on an order become assets",
			Description: "Posting a goods receipt asks for a tag for each unit in the categories marked as fixed assets, and Finance opens the asset with its cost. Mark the categories in the Finance or Inventory app's settings first. A value saved in the Inventory app's settings replaces it.",
			Critical:    true,
			ConnectsTo:  "finance",
			Needs: []settings.Need{
				{Tool: "warehouse", Key: "UPSTREAM_FINANCE", Why: "tags are checked against Finance's asset list"},
				{Tool: "warehouse", Key: "EVENT_BUS_ENABLED", Value: "true", Why: "Finance hears about the asset through events"},
				{Tool: "finance", Key: "ASSETS_UNDER_CONSTRUCTION_ENABLED", Value: "true", Why: "Finance puts the asset in service from there"},
			},
			Current: func() any { return c.ReceiptsCreateAssets },
		},
		settings.Setting{
			Key: "WAREHOUSE_ITEM_LIFECYCLE_ENFORCED", Group: "Items and Finance", Kind: settings.Bool, Default: "true",
			Label:       "Item status limits what can be done with an item",
			Description: "On: draft, restricted, obsolete and blocked items cannot be received or issued as their status says. Off: status is only a label.",
			Current:     func() any { return c.ItemLifecycleEnforced },
		},
		settings.Setting{
			Key: "BASE_CURRENCY", Group: "Items and Finance", Kind: settings.Text, Default: "UGX",
			Label:       "Currency stock values are reported in",
			Description: "Stamped on the value of every stock movement sent to Finance.",
			ConnectsTo:  "finance",
			Current:     func() any { return c.BaseCurrency },
		},

		// Stock value
		settings.Setting{
			Key: "INVENTORY_COSTING_ENABLED", Group: "Stock value", Kind: settings.Bool, Default: "false",
			Label:       "Work out the cost of stock and send values to Finance",
			Description: "On: priced receipts update each item's average cost and every movement carries its value so Finance can post the stock ledger. Off: movements carry no value.",
			Critical:    true,
			ConnectsTo:  "finance",
			Current:     func() any { return c.InventoryCostingEnabled },
		},
		settings.Setting{
			Key: "AUTO_MES_PRODUCTION_POST", Group: "Stock value", Kind: settings.Bool, Default: "true",
			Label:       "Post stock from production completions automatically",
			Description: "On: a completed production event books the materials used and goods made. Turn off when Production sends its own stock handoffs, or the same batch posts twice.",
			Critical:    true,
			ConnectsTo:  "production",
			Current:     func() any { return c.AutoMESProductionPost },
		},
		settings.Setting{
			Key: "UOM_STRICT", Group: "Units of measure", Kind: settings.Bool, Default: "false",
			Label:       "Refuse units an item does not list",
			Description: "On: a unit the item does not define is refused. Off: it is accepted at 1:1 and a warning is logged.",
			Current:     func() any { return c.UOMStrict },
		},
		settings.Setting{
			Key: "UNITS_REFRESH_INTERVAL", Group: "Units of measure", Kind: settings.Duration, Default: "15m",
			Label:       "Re-read Finance's units every",
			Description: "How often the unit list is refreshed from Finance.",
			ConnectsTo:  "finance",
			Current:     func() any { return c.UnitsRefresh },
		},

		// Controls
		settings.Setting{
			Key: "WAREHOUSE_COUNT_REQUIRE_SEPARATE_APPROVER", Group: "Controls", Kind: settings.Bool, Default: "true",
			Label:       "Stock counts need a different approver",
			Description: "On: whoever raised, submitted or counted a sheet cannot approve it.",
			Current:     func() any { return c.CountRequireSeparateApprover },
		},
		settings.Setting{
			Key: "WAREHOUSE_SLIP_REQUIRE_SEPARATE_AUTHORIZER", Group: "Controls", Kind: settings.Bool, Default: "true",
			Label:       "Gate passes and handover slips need a different authoriser",
			Description: "On: the person who wrote a slip cannot also authorise it.",
			Current:     func() any { return c.SlipRequireSeparateAuthorizer },
		},
		settings.Setting{
			Key: "WAREHOUSE_ISSUE_REQUIRE_REFERENCE", Group: "Controls", Kind: settings.Bool, Default: "true",
			Label:       "Every issue must name why stock left",
			Description: "On: an issue must name a cost centre, a production order or a work order. Off: anonymous issues are allowed.",
			Current:     func() any { return c.IssueRequireReference },
		},
		settings.Setting{
			Key: "WAREHOUSE_REQUIRE_DISPOSAL_APPROVAL", Group: "Controls", Kind: settings.Bool, Default: "false",
			Label:       "Asset disposals need approval",
			Description: "On: a disposal waits for its approval tiers before the asset is retired. Off: disposal is immediate.",
			Current:     func() any { return c.RequireDisposalApproval },
		},
		settings.Setting{
			Key: "WAREHOUSE_ORG_NAME", Group: "Controls", Kind: settings.Text, Default: "Inspire Africa Group",
			Label:       "Organisation name on slips",
			Description: "Printed at the top of gate passes and handover slips.",
			Current:     func() any { return c.OrgName },
		},

		// Low stock and alerts
		settings.Setting{
			Key: "LOW_STOCK_SCAN_EVERY", Group: "Alerts", Kind: settings.Duration, Default: "off",
			Label:       "Scan for low stock every",
			Description: "Each scan reports low items to Procurement and alerts the stores desk; at least 1h. Unset or 0: off. A value saved in the Inventory app's settings replaces it.",
			ConnectsTo:  "procurement",
			Current:     func() any { return c.LowStockScanEvery },
		},
		settings.Setting{
			Key: "LOW_STOCK_GENERAL_DEPARTMENT", Group: "Alerts", Kind: settings.Text,
			Label:       "Department that restocks shared (General) stock",
			Description: "HR department code, such as STORES. Low stock in the shared General pool is requested for this department. Unset: the department that issued the item most in the last 90 days.",
			ConnectsTo:  "procurement",
			Current:     func() any { return c.LowStockGeneralDepartment },
		},
		settings.Setting{
			Key: "NOTIFY_CHANNEL", Group: "Alerts", Kind: settings.Text, Default: "email",
			Label:   "Send stock alerts by",
			Current: func() any { return events.NotifyChannel() },
		},
		settings.Setting{
			Key: "NOTIFY_DEFAULT_RECIPIENT", Group: "Alerts", Kind: settings.Text,
			Label:       "Send stock alerts to",
			Description: "Used when an alert has no person to address. Unset: such alerts are dropped.",
			Current:     func() any { return events.DefaultNotifyRecipient() },
		},

		// HR
		settings.Setting{
			Key: "HR_DEPARTMENT_SYNC_EVERY", Group: "Departments", Kind: settings.Duration, Default: "1h",
			Label:       "Re-read HR's departments every",
			Description: "How often the full department list is pulled from HR after start-up; at least 1m. 0: only at start-up.",
			ConnectsTo:  "hr",
			Current:     func() any { return c.HRDepartmentSyncEvery },
		},

		// Integrations
		settings.Setting{
			Key: "EVENT_BUS_ENABLED", Group: "Integrations", Kind: settings.Bool, Default: "true",
			Label:       "Publish and follow events",
			Description: "Announce stock movements on the event bus and follow other tools' events.",
			Current:     func() any { return c.EventBusEnabled },
		},

		// Connections
		settings.Setting{Key: "UPSTREAM_FINANCE", Group: "Connections", Kind: settings.Address, ConnectsTo: "finance",
			Label: "Finance address", Description: "Item units are read from here. Unset: built-in units only.",
			Current: func() any { return c.UpstreamFinance }},
		settings.Setting{Key: "UPSTREAM_ERP", Group: "Connections", Kind: settings.Address, ConnectsTo: "hr",
			Label: "HR address", Description: "Departments are read from here. Unset: departments come from events only.",
			Current: func() any { return c.UpstreamERP }},
		settings.Setting{Key: "KAFKA_BROKERS", Group: "Connections", Kind: settings.Address,
			Label: "Event bus", Current: func() any { return c.KafkaBrokers }},
		settings.Setting{Key: "PUBLIC_API_URL", Group: "Connections", Kind: settings.Address,
			Label: "This service's public address", Current: func() any { return c.PublicAPIURL }},
		settings.Setting{Key: "CORS_ALLOWED_ORIGINS", Group: "Connections", Kind: settings.List,
			Label: "Web apps allowed to call Warehouse", Description: "Older names of this variable are also read.",
			Current: func() any { return c.CORSOrigins }},
	)
}
