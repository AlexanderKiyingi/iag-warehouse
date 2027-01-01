package handlers

import (
	"net/http"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/middleware"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"

	"iag-warehouse/backend/internal/auditlog"
	appmw "iag-warehouse/backend/internal/middleware"
)

type RouterDeps struct {
	API          *API
	Audit        *auditlog.Store
	PlatformAuth *appmw.PlatformAuth
	CORSOrigins  []string
	StrictRBAC   bool
}

func NewRouter(deps RouterDeps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(otelgin.Middleware(deps.API.Cfg.ServiceName))
	r.Use(gin.Recovery())
	r.Use(middleware.RequestID())
	r.Use(securityHeaders())
	r.Use(corsMiddleware(deps.CORSOrigins))

	api := deps.API
	if deps.PlatformAuth != nil {
		r.Use(deps.PlatformAuth.AttachPrincipal())
	}
	r.Use(appmw.RequestAudit(deps.Audit))

	r.GET("/health", api.Health)
	r.GET("/healthz", api.Health)
	r.GET("/ready", api.Ready)

	v1 := r.Group("/api/v1")
	if deps.PlatformAuth != nil {
		v1.Use(deps.PlatformAuth.RequireAuth())
	}
	if deps.StrictRBAC {
		v1.Use(appmw.StrictRBAC())
	}
	// The Inventory app's own settings, form drafts and activity log
	// (migration 054). Registered before departmentNames on purpose: a draft
	// must come back exactly as it was saved, not with department names added.
	v1.GET("/app-settings", api.ListAppSettings)
	v1.GET("/app-settings/:name", api.GetAppSetting)
	v1.PUT("/app-settings/:name", appmw.RequirePermission("warehouse.change_threshold"), api.PutAppSetting)
	v1.GET("/me/form-drafts", api.ListMyFormDrafts)
	v1.PUT("/me/form-drafts", api.SaveMyFormDraft)
	v1.DELETE("/me/form-drafts/:id", api.DeleteMyFormDraft)
	v1.GET("/activity", api.ListAppActivity)
	v1.POST("/activity", api.RecordAppActivity)

	// Every department code in a response gets its HR name beside it.
	v1.Use(api.departmentNames())
	{
		v1.GET("/platform/status", appmw.RequireStaff(), api.PlatformStatus)
		v1.GET("/bootstrap", appmw.RequirePermission("warehouse.view_overview"), api.Bootstrap)

		v1.GET("/facilities", appmw.RequirePermission("warehouse.view_location"), api.ListFacilities)
		v1.POST("/facilities", appmw.RequirePermission("warehouse.add_location"), api.CreateFacility)
		v1.GET("/facilities/:code", appmw.RequirePermission("warehouse.view_location"), api.GetFacility)
		v1.PATCH("/facilities/:code", appmw.RequirePermission("warehouse.change_location"), api.PatchFacility)
		v1.GET("/facilities/:code/zones", appmw.RequirePermission("warehouse.view_location"), api.ListZones)
		v1.POST("/facilities/:code/zones", appmw.RequirePermission("warehouse.add_location"), api.CreateZone)
		v1.PATCH("/zones/:code", appmw.RequirePermission("warehouse.change_location"), api.PatchZone)
		v1.GET("/zones/:code/bins", appmw.RequirePermission("warehouse.view_location"), api.ListBins)
		v1.POST("/zones/:code/bins", appmw.RequirePermission("warehouse.add_location"), api.CreateBin)
		v1.PATCH("/bins/:code", appmw.RequirePermission("warehouse.change_location"), api.PatchBin)
		v1.GET("/zones/:code/racks", appmw.RequirePermission("warehouse.view_location"), api.ListRacks)
		v1.POST("/zones/:code/racks", appmw.RequirePermission("warehouse.add_location"), api.CreateRack)
		v1.PATCH("/racks/:code", appmw.RequirePermission("warehouse.change_location"), api.PatchRack)
		v1.GET("/racks/:code/bins", appmw.RequirePermission("warehouse.view_location"), api.ListRackBins)
		v1.GET("/bins/:code/stock", appmw.RequirePermission("warehouse.view_stock"), api.BinStock)

		// view_item / view_stock and issue_consumable are reachable by peer
		// services (iag-fleet queries availability and issues parts on WO
		// completion), so they use RequireServiceOrPermission.
		v1.GET("/items", appmw.RequireServiceOrPermission("warehouse.view_item"), api.ListItems)
		v1.POST("/items", appmw.RequirePermission("warehouse.add_item"), api.CreateItem)
		v1.GET("/items/:id", appmw.RequireServiceOrPermission("warehouse.view_item"), api.GetItem)
		v1.PATCH("/items/:id", appmw.RequirePermission("warehouse.change_item"), api.PatchItem)
		// The local copy of HR's departments (migration 044), for pickers:
		// send a department's code (or exact name) wherever one is asked for.
		v1.GET("/departments", appmw.RequireServiceOrPermission("warehouse.view_item"), api.ListDepartments)
		v1.GET("/stock-categories", appmw.RequirePermission("warehouse.view_item"), api.ListStockCategories)
		v1.POST("/stock-categories", appmw.RequirePermission("warehouse.change_item"), api.CreateStockCategory)
		v1.PATCH("/stock-categories/:code", appmw.RequirePermission("warehouse.change_item"), api.PatchStockCategory)
		// Retiring or blocking a part is a different decision from editing its
		// description, so it is a different permission on a different route.
		v1.PATCH("/items/:id/status", appmw.RequirePermission("warehouse.change_item_status"), api.SetItemStatus)
		v1.GET("/items/:id/balances", appmw.RequireServiceOrPermission("warehouse.view_stock"), api.ItemBalances)
		// Bulk companion to the per-item balances above: one row per item, so a
		// list screen can show quantity on hand without a call per row.
		v1.GET("/stock/summary", appmw.RequireServiceOrPermission("warehouse.view_stock"), api.ItemStockSummary)

		v1.GET("/receipts", appmw.RequirePermission("warehouse.view_receipt"), api.ListReceipts)
		v1.GET("/receipts/:id", appmw.RequirePermission("warehouse.view_receipt"), api.GetReceipt)
		v1.POST("/receipts", appmw.RequirePermission("warehouse.add_receipt"), api.CreateReceipt)
		v1.POST("/receipts/from-grn", appmw.RequirePermission("warehouse.add_receipt"), api.CreateReceiptFromGRN)
		v1.POST("/receipts/:id/post", appmw.RequirePermission("warehouse.post_receipt"), api.PostReceipt)
		v1.GET("/supplier-returns", appmw.RequirePermission("warehouse.view_receipt"), api.ListSupplierReturns)
		v1.POST("/supplier-returns/:id/resolve", appmw.RequirePermission("warehouse.post_receipt"), api.ResolveSupplierReturn)

		v1.GET("/issues", appmw.RequirePermission("warehouse.view_issue"), api.ListIssues)
		// What maintenance work orders consumed, with cost (iag-maintenance job costing).
		v1.GET("/consumption/work-orders", appmw.RequirePermission("warehouse.view_issue"), api.ListWorkOrderConsumption)
		v1.GET("/issues/:id", appmw.RequirePermission("warehouse.view_issue"), api.GetIssue)
		v1.POST("/issues", appmw.RequirePermission("warehouse.add_issue"), api.CreateIssue)
		v1.POST("/issues/:id/post", appmw.RequirePermission("warehouse.post_issue"), api.PostIssue)
		v1.POST("/issues/for-department", appmw.RequireServiceOrPermission("warehouse.issue_consumable"), api.IssueForDepartment)

		// Reachable by peer services (iag-mes posts BOM backflush + finished-goods
		// output on run completion), so these use RequireServiceOrPermission.
		v1.POST("/production/consume", appmw.RequireServiceOrPermission("warehouse.production_consume"), api.ProductionConsume)
		v1.POST("/production/output", appmw.RequireServiceOrPermission("warehouse.production_output"), api.ProductionOutput)

		v1.GET("/transfers", appmw.RequirePermission("warehouse.view_transfer"), api.ListTransfers)
		v1.GET("/transfers/:id", appmw.RequirePermission("warehouse.view_transfer"), api.GetTransfer)
		v1.POST("/transfers", appmw.RequirePermission("warehouse.add_transfer"), api.CreateTransfer)
		// Stock handed from one department to another in the same bin
		// (migration 043). A transfer, so the transfer permissions.
		v1.GET("/department-transfers", appmw.RequirePermission("warehouse.view_transfer"), api.ListDepartmentTransfers)
		v1.POST("/department-transfers", appmw.RequirePermission("warehouse.add_transfer"), api.CreateDepartmentTransfer)
		v1.GET("/adjustments", appmw.RequirePermission("warehouse.view_stock"), api.ListAdjustments)
		v1.POST("/adjustments", appmw.RequirePermission("warehouse.adjust_stock"), api.CreateAdjustment)
		v1.GET("/cycle-counts", appmw.RequirePermission("warehouse.view_stock"), api.ListCycleCounts)
		v1.POST("/cycle-counts", appmw.RequirePermission("warehouse.cycle_count"), api.CreateCycleCount)

		v1.GET("/assets", appmw.RequirePermission("warehouse.view_asset"), api.ListAssets)
		v1.GET("/assets/checked-out", appmw.RequirePermission("warehouse.view_asset"), api.ListAssetsOut)
		// Adding and editing assets, and what Finance says about them.
		registerAssetRecordRoutes(v1, api)
		v1.POST("/assets/:tag/check-in", appmw.RequireServiceOrPermission("warehouse.checkin_asset"), api.CheckInAsset)
		v1.POST("/assets/:tag/check-out", appmw.RequireServiceOrPermission("warehouse.checkout_asset"), api.CheckOutAsset)
		// Issuing to a person: HR's "Issue items" (iag-erp staff items).
		v1.GET("/staff-issue/catalogue", appmw.RequireServiceOrPermission("warehouse.view_asset"), api.StaffCatalogue)
		v1.POST("/staff-issue", appmw.RequireServiceOrPermission("warehouse.checkout_asset"), api.IssueToStaff)
		v1.POST("/assets/:tag/dispose", appmw.RequirePermission("warehouse.dispose_asset"), api.DisposeAsset)
		v1.GET("/asset-disposals", appmw.RequirePermission("warehouse.view_asset"), api.ListDisposals)
		v1.GET("/asset-disposals/approval-tiers", appmw.RequirePermission("warehouse.view_asset"), api.ListDisposalApprovalTiers)
		// Approval routes use a low coarse gate (view_asset); the real authority is
		// the per-tier permission checked inside, so a tier approver who is not a
		// disposer can still sign (segregation of duties).
		v1.POST("/asset-disposals/:id/approve", appmw.RequirePermission("warehouse.view_asset"), api.ApproveDisposal)
		v1.POST("/asset-disposals/:id/reject", appmw.RequirePermission("warehouse.view_asset"), api.RejectDisposal)
		if st := api.Store.ChainStore(); st != nil {
			// APPROVAL_CHAINS_FROM_DB: the shared admin API every service serves
			// to the iag-admin Approval chains screen.
			mountApprovalChains(v1, st)
		}
		v1.GET("/spare-parts/low-stock", appmw.RequireServiceOrPermission("warehouse.view_stock"), api.LowStock)
		v1.GET("/spare-parts/by-asset/:asset_tag", appmw.RequireServiceOrPermission("warehouse.view_item"), api.SparePartsByAsset)
		v1.GET("/spare-compat", appmw.RequirePermission("warehouse.view_item"), api.ListSpareCompat)
		v1.POST("/spare-compat", appmw.RequirePermission("warehouse.change_item"), api.CreateSpareCompat)
		v1.DELETE("/spare-compat/:id", appmw.RequirePermission("warehouse.change_item"), api.DeleteSpareCompat)

		// Flat stores-domain records (migration 010): alerts, returns, gate
		// passes, warranties, event requests — backing the storesiag views.
		v1.GET("/stock-thresholds", appmw.RequirePermission("warehouse.view_threshold"), api.ListThresholds)
		v1.POST("/stock-thresholds", appmw.RequirePermission("warehouse.add_threshold"), api.CreateThreshold)
		v1.PATCH("/stock-thresholds/:id", appmw.RequirePermission("warehouse.change_threshold"), api.UpdateThreshold)
		v1.POST("/stock-thresholds/:id/reactivate", appmw.RequirePermission("warehouse.change_threshold"), api.ReactivateThreshold)
		// DELETE deactivates (status Inactive, who/when kept); nothing is removed.
		v1.DELETE("/stock-thresholds/:id", appmw.RequirePermission("warehouse.change_threshold"), api.DeleteThreshold)
		// How often low stock is reported to procurement (Inventory → Settings).
		v1.GET("/settings/low-stock-scan", appmw.RequirePermission("warehouse.view_threshold"), api.GetLowStockScan)
		v1.PUT("/settings/low-stock-scan", appmw.RequirePermission("warehouse.change_threshold"), api.SetLowStockScan)
		registerReceivedAssetsRoutes(v1, api)

		v1.GET("/returns", appmw.RequirePermission("warehouse.view_return"), api.ListReturns)
		v1.POST("/returns", appmw.RequirePermission("warehouse.add_return"), api.CreateReturn)
		v1.PATCH("/returns/:id", appmw.RequirePermission("warehouse.change_return"), api.UpdateReturn)
		v1.POST("/returns/:id/cancel", appmw.RequirePermission("warehouse.change_return"), api.CancelReturn)
		// DELETE only removes a Pending return nobody has acted on; else 409 -> cancel.
		v1.DELETE("/returns/:id", appmw.RequirePermission("warehouse.change_return"), api.DeleteReturn)

		v1.GET("/gate-passes", appmw.RequirePermission("warehouse.view_gatepass"), api.ListGatePasses)
		v1.POST("/gate-passes", appmw.RequirePermission("warehouse.add_gatepass"), api.CreateGatePass)
		v1.PATCH("/gate-passes/:id", appmw.RequirePermission("warehouse.change_gatepass"), api.UpdateGatePass)
		v1.POST("/gate-passes/:id/return", appmw.RequirePermission("warehouse.change_gatepass"), api.ReturnGatePass)
		v1.DELETE("/gate-passes/:id", appmw.RequirePermission("warehouse.change_gatepass"), api.DeleteGatePass)

		v1.GET("/warranties", appmw.RequirePermission("warehouse.view_warranty"), api.ListWarranties)
		v1.POST("/warranties", appmw.RequirePermission("warehouse.add_warranty"), api.CreateWarranty)
		v1.PATCH("/warranties/:id", appmw.RequirePermission("warehouse.change_warranty"), api.UpdateWarranty)
		v1.DELETE("/warranties/:id", appmw.RequirePermission("warehouse.change_warranty"), api.DeleteWarranty)

		v1.GET("/event-requests", appmw.RequirePermission("warehouse.view_event"), api.ListEventRequests)
		v1.POST("/event-requests", appmw.RequirePermission("warehouse.add_event"), api.CreateEventRequest)
		v1.PATCH("/event-requests/:id", appmw.RequirePermission("warehouse.change_event"), api.UpdateEventRequest)
		v1.DELETE("/event-requests/:id", appmw.RequirePermission("warehouse.change_event"), api.DeleteEventRequest)

		v1.GET("/small-tools", appmw.RequirePermission("warehouse.view_tool"), api.ListSmallTools)
		v1.POST("/small-tools", appmw.RequirePermission("warehouse.add_tool"), api.CreateSmallTool)
		v1.PATCH("/small-tools/:id", appmw.RequirePermission("warehouse.change_tool"), api.UpdateSmallTool)
		v1.DELETE("/small-tools/:id", appmw.RequirePermission("warehouse.change_tool"), api.DeleteSmallTool)

		v1.GET("/movements", appmw.RequirePermission("warehouse.view_stock"), api.ListMovements)
		// Stock held by open picks. Gated on view_stock rather than a new
		// codename: it exposes nothing a caller who can read balances and pick
		// lists could not already assemble, and a fresh permission nobody
		// holds would make the route unreachable on day one.
		v1.GET("/reservations", appmw.RequirePermission("warehouse.view_stock"), api.ListReservations)
		v1.GET("/pick-lists", appmw.RequirePermission("warehouse.view_stock"), api.ListPickLists)
		v1.GET("/pick-lists/:id", appmw.RequirePermission("warehouse.view_stock"), api.GetPickList)
		v1.POST("/pick-lists", appmw.RequirePermission("warehouse.add_pick"), api.CreatePickList)
		v1.POST("/pick-lists/:id/confirm", appmw.RequirePermission("warehouse.confirm_pick"), api.ConfirmPickList)
		v1.POST("/pick-lists/:id/cancel", appmw.RequirePermission("warehouse.confirm_pick"), api.CancelPickList)
		v1.GET("/pack-sessions", appmw.RequirePermission("warehouse.view_pack"), api.ListPackSessions)
		v1.GET("/pack-sessions/:id", appmw.RequirePermission("warehouse.view_pack"), api.GetPackSession)
		v1.POST("/pack-sessions", appmw.RequirePermission("warehouse.add_pack"), api.CreatePackSession)
		v1.PATCH("/pack-sessions/:id", appmw.RequirePermission("warehouse.add_pack"), api.UpdatePackSession)

		// --- execution layer -------------------------------------------------
		// Unit-of-measure conversions. Reachable by peer services because a
		// caller posting a document line has to be able to ask what a unit means
		// before it sends a quantity in it.
		v1.GET("/items/:id/uoms", appmw.RequireServiceOrPermission("warehouse.view_uom"), api.ListItemUOMs)
		v1.POST("/items/:id/uoms", appmw.RequirePermission("warehouse.change_uom"), api.UpsertItemUOM)
		v1.POST("/items/:id/convert", appmw.RequireServiceOrPermission("warehouse.view_uom"), api.ConvertUOM)
		v1.DELETE("/item-uoms/:id", appmw.RequirePermission("warehouse.change_uom"), api.DeleteItemUOM)

		v1.GET("/putaway-rules", appmw.RequirePermission("warehouse.view_putaway"), api.ListPutawayRules)
		v1.POST("/putaway-rules", appmw.RequirePermission("warehouse.change_putaway"), api.CreatePutawayRule)
		v1.PATCH("/putaway-rules/:id", appmw.RequirePermission("warehouse.change_putaway"), api.UpdatePutawayRule)
		v1.DELETE("/putaway-rules/:id", appmw.RequirePermission("warehouse.change_putaway"), api.DeletePutawayRule)
		// Stock routes: read with the putaway rules, changed with them. No delete: a route is set inactive.
		v1.GET("/stock-routes", appmw.RequirePermission("warehouse.view_putaway"), api.ListStockRoutes)
		v1.POST("/stock-routes", appmw.RequirePermission("warehouse.change_putaway"), api.CreateStockRoute)
		v1.PATCH("/stock-routes/:id", appmw.RequirePermission("warehouse.change_putaway"), api.UpdateStockRoute)
		v1.POST("/putaway/resolve", appmw.RequirePermission("warehouse.view_putaway"), api.ResolvePutaway)

		v1.GET("/replenishment-levels", appmw.RequirePermission("warehouse.view_replen"), api.ListReplenLevels)
		v1.POST("/replenishment-levels", appmw.RequirePermission("warehouse.change_replen"), api.UpsertReplenLevel)
		v1.DELETE("/replenishment-levels/:id", appmw.RequirePermission("warehouse.change_replen"), api.DeleteReplenLevel)
		v1.GET("/replenishment-tasks", appmw.RequirePermission("warehouse.view_replen"), api.ListReplenTasks)
		v1.POST("/replenishment-tasks", appmw.RequirePermission("warehouse.add_replen_task"), api.CreateReplenTask)
		// The generator is reachable by a service caller so the scheduled job can
		// drive it with its own client credentials rather than a human's token.
		v1.POST("/replenishment-tasks/generate", appmw.RequireServiceOrPermission("warehouse.add_replen_task"), api.GenerateReplenTasks)
		v1.POST("/replenishment-tasks/:id/complete", appmw.RequirePermission("warehouse.complete_replen"), api.CompleteReplenTask)
		v1.POST("/replenishment-tasks/:id/cancel", appmw.RequirePermission("warehouse.complete_replen"), api.CancelReplenTask)

		v1.GET("/count-tasks", appmw.RequirePermission("warehouse.view_count"), api.ListCountTasks)
		v1.POST("/count-tasks", appmw.RequirePermission("warehouse.add_count"), api.CreateCountTask)
		v1.GET("/count-tasks/:id", appmw.RequirePermission("warehouse.view_count"), api.GetCountTask)
		v1.POST("/count-tasks/:id/lines", appmw.RequirePermission("warehouse.perform_count"), api.AddCountLine)
		v1.POST("/count-tasks/:id/lines/:lineId/count", appmw.RequirePermission("warehouse.perform_count"), api.RecordCount)
		v1.POST("/count-tasks/:id/submit", appmw.RequirePermission("warehouse.perform_count"), api.SubmitCountTask)
		// Reviewing a line is part of approving the sheet, so it takes the
		// approver's permission rather than the counter's.
		v1.POST("/count-tasks/:id/lines/:lineId/status", appmw.RequirePermission("warehouse.approve_count"), api.SetCountLineStatus)
		v1.POST("/count-tasks/:id/reopen", appmw.RequirePermission("warehouse.approve_count"), api.ReopenCountTask)
		v1.POST("/count-tasks/:id/approve", appmw.RequirePermission("warehouse.approve_count"), api.ApproveCountTask)
		v1.POST("/count-tasks/:id/cancel", appmw.RequirePermission("warehouse.add_count"), api.CancelCountTask)
		v1.POST("/abc-classification/run", appmw.RequireServiceOrPermission("warehouse.classify_abc"), api.RunABCClassification)

		v1.GET("/handling-units", appmw.RequirePermission("warehouse.view_hu"), api.ListHandlingUnits)
		v1.POST("/handling-units", appmw.RequirePermission("warehouse.add_hu"), api.CreateHandlingUnit)
		v1.GET("/handling-units/:lpn", appmw.RequirePermission("warehouse.view_hu"), api.GetHandlingUnit)
		v1.POST("/handling-units/:lpn/load", appmw.RequirePermission("warehouse.change_hu"), api.LoadHandlingUnit)
		v1.POST("/handling-units/:lpn/unload", appmw.RequirePermission("warehouse.change_hu"), api.UnloadHandlingUnit)
		v1.POST("/handling-units/:lpn/move", appmw.RequirePermission("warehouse.change_hu"), api.MoveHandlingUnit)
		v1.POST("/handling-units/:lpn/nest", appmw.RequirePermission("warehouse.change_hu"), api.NestHandlingUnit)
		v1.POST("/handling-units/:lpn/status", appmw.RequirePermission("warehouse.change_hu"), api.SetHandlingUnitStatus)

		v1.GET("/barcodes", appmw.RequirePermission("warehouse.view_barcode"), api.ListBarcodes)
		v1.POST("/barcodes", appmw.RequirePermission("warehouse.change_barcode"), api.CreateBarcode)
		v1.DELETE("/barcodes/:id", appmw.RequirePermission("warehouse.change_barcode"), api.DeleteBarcode)
		v1.GET("/scan/resolve", appmw.RequirePermission("warehouse.scan"), api.ScanResolve)
		v1.POST("/scan/move", appmw.RequirePermission("warehouse.scan"), api.ScanMove)
		v1.POST("/pick-lists/:id/lines/:lineId/pick", appmw.RequirePermission("warehouse.confirm_pick"), api.ScanPick)

		// Gate passes and handover slips. Authorising, verifying at the barrier
		// and releasing are three separate permissions on purpose: the storeman
		// who raises a pass, the manager who signs it and the guard who lets the
		// lorry out are three different people, and the control only holds if the
		// system agrees.
		v1.GET("/slips", appmw.RequirePermission("warehouse.view_slip"), api.ListSlips)
		v1.POST("/slips", appmw.RequirePermission("warehouse.add_slip"), api.CreateSlip)
		// Verify is registered before /slips/:id so a guard's scan of a token is
		// never swallowed by the id route.
		v1.GET("/slips/verify/:token", appmw.RequirePermission("warehouse.verify_slip"), api.VerifySlip)
		v1.GET("/slips/:id", appmw.RequirePermission("warehouse.view_slip"), api.GetSlip)
		v1.GET("/slips/:id/print", appmw.RequirePermission("warehouse.view_slip"), api.PrintSlip)
		v1.POST("/slips/:id/authorize", appmw.RequirePermission("warehouse.authorize_slip"), api.AuthorizeSlip)
		v1.POST("/slips/:id/reject", appmw.RequirePermission("warehouse.authorize_slip"), api.RejectSlip)
		v1.POST("/slips/:id/release", appmw.RequirePermission("warehouse.verify_slip"), api.ReleaseSlip)
		v1.POST("/slips/:id/return", appmw.RequirePermission("warehouse.change_slip"), api.ReturnSlip)
		v1.POST("/slips/:id/close", appmw.RequirePermission("warehouse.change_slip"), api.CloseSlip)
		v1.POST("/slips/:id/cancel", appmw.RequirePermission("warehouse.change_slip"), api.CancelSlip)

		admin := v1.Group("/admin")
		admin.Use(appmw.RequirePermission("warehouse.admin.read"))
		{
			admin.GET("/audit-logs", api.ListAPIAuditLogs)
			// Every setting, for IAG Admin's Warehouse page.
			admin.GET("/settings", gin.WrapF(SettingsRegistry(api.Cfg).Handler()))
			admin.GET("/monitoring/summary", api.AdminMonitoringSummary)
			admin.GET("/monitoring/activity", api.AdminMonitoringActivity)
			// The exception report: every time a control was bypassed, who did
			// it and why. Admin-scoped because that is who reviews it.
			admin.GET("/control-overrides", api.ListControlOverrides)
			// Whether the valuation half of "quantity and value move together"
			// is actually on, and what it has missed if it is not.
			admin.GET("/valuation-health", api.ValuationHealth)
			// Move department values written before HR codes (043's text
			// backfill, or anything written before the switch) onto HR
			// codes; POST takes manual mappings and dry_run. GET is the dry run. Applying rewrites whose
			// stock a balance is, and can merge balances, which is a stock
			// adjustment in all but name, so it also needs adjust_stock.
			admin.GET("/departments/remap", api.PlanDepartmentRemap)
			admin.POST("/departments/remap", appmw.RequirePermission("warehouse.adjust_stock"), api.ApplyDepartmentRemap)
			// The switch to HR codes: on after a finished remap (the remap
			// turns it on itself), off to go back to values as stored.
			admin.GET("/departments/enforce", api.GetDepartmentMode)
			admin.POST("/departments/enforce", appmw.RequirePermission("warehouse.adjust_stock"), api.SetDepartmentMode)
		}
		// Resend every item to the services that follow the item list. A
		// write (it queues events), so it needs item-change rights on top of
		// the admin group's read.
		v1.POST("/admin/items/republish", appmw.RequirePermission("warehouse.admin.read"),
			appmw.RequirePermission("warehouse.change_item"), api.RepublishItems)
	}

	return r
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

func corsMiddleware(allowed []string) gin.HandlerFunc {
	allowSet := map[string]bool{}
	for _, o := range allowed {
		if t := strings.TrimSpace(o); t != "" {
			allowSet[t] = true
		}
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && allowSet[origin] {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Request-ID, Idempotency-Key")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
