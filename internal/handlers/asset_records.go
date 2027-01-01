package handlers

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/store"
)

// financeClaimPermissions admit the people who say which fixed asset a thing
// is: the ones that register a fixed asset in Finance.
var financeClaimPermissions = []string{"finance.run_depreciation", "finance.change_ledger"}

func registerAssetRecordRoutes(g *gin.RouterGroup, a *API) {
	g.POST("/assets", middleware.RequirePermission("warehouse.add_asset"), a.CreateAsset)
	g.PATCH("/assets/:tag", middleware.RequirePermission("warehouse.add_asset"), a.UpdateAsset)
	g.POST("/assets/:tag/remove", middleware.RequirePermission("warehouse.add_asset"), a.RemoveAsset)
	g.POST("/assets/:tag/send-to-finance", middleware.RequirePermission("warehouse.add_asset"), a.SendAssetToFinance)
	claims := g.Group("/finance-claims", requireAnyPermission(financeClaimPermissions...))
	claims.GET("", a.FinanceClaims)
	claims.POST("/:tag/claim", a.ClaimAsset)
	claims.POST("/:tag/not-an-asset", a.RefuseAsset)
}

type assetDetailsBody struct {
	Name      *string `json:"name"`
	Category  *string `json:"category"`
	Maker     *string `json:"maker"`
	Model     *string `json:"model"`
	SerialNo  *string `json:"serial_no"`
	Condition *string `json:"condition"`
	Place     *string `json:"place"`
	Supplier  *string `json:"supplier"`
	BoughtOn  *string `json:"bought_on"`
	Cost      *string `json:"cost"`
	Currency  *string `json:"currency"`
	Notes     *string `json:"notes"`
}

func (b assetDetailsBody) details() store.AssetDetails { return store.AssetDetails(b) }

// answerAsset writes an asset, or the refusal in words.
func answerAsset(okStatus int, asset store.AssetRecord, err error) (int, any) {
	if err != nil {
		status := statusForStoreErr(err)
		if status == http.StatusInternalServerError {
			slog.Error("asset not saved", "err", err)
			return status, gin.H{"error": "the asset could not be saved"}
		}
		return status, gin.H{"error": plainRefusal(messageForStoreErr(err))}
	}
	return okStatus, asset
}

// CreateAsset — POST /assets. A name, or item_id for a unit of a stock item. A
// blank asset_tag gets the next number. bin_code for one in a store, department
// for one a department uses already.
func (a *API) CreateAsset(c *gin.Context) {
	var body struct {
		AssetTag   string         `json:"asset_tag"`
		ItemID     string         `json:"item_id"`
		BinCode    string         `json:"bin_code"`
		Department string         `json:"department"`
		Attrs      map[string]any `json:"attrs"`
		assetDetailsBody
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "the asset could not be read")
		return
	}
	in := store.NewAsset{
		Tag: body.AssetTag, BinCode: body.BinCode, Department: body.Department, Attrs: body.Attrs,
		Actor: middleware.ActorName(c), AssetDetails: body.details(),
	}
	if body.ItemID != "" {
		id, err := uuid.Parse(body.ItemID)
		if err != nil {
			badRequest(c, "invalid item_id")
			return
		}
		in.ItemID = &id
	}
	if uid, ok := middleware.UserID(c); ok {
		in.ActorID = &uid
	}
	a.withIdempotency(c, func() (int, any) {
		asset, err := a.Store.AddAsset(c.Request.Context(), in)
		return answerAsset(http.StatusCreated, asset, err)
	})
}

// UpdateAsset — PATCH /assets/:tag with the details that change.
func (a *API) UpdateAsset(c *gin.Context) {
	var body assetDetailsBody
	if err := bindJSONCoerced(c, &body); err != nil {
		badRequest(c, "the changes could not be read")
		return
	}
	asset, err := a.Store.UpdateAsset(c.Request.Context(), c.Param("tag"), body.details())
	c.JSON(answerAsset(http.StatusOK, asset, err))
}

func reasonOf(c *gin.Context) string {
	var body struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&body) // no reason is refused below, in words
	return body.Reason
}

// RemoveAsset — POST /assets/:tag/remove {reason}.
func (a *API) RemoveAsset(c *gin.Context) {
	asset, err := a.Store.RemoveAsset(c.Request.Context(), c.Param("tag"), reasonOf(c), middleware.ActorName(c))
	c.JSON(answerAsset(http.StatusOK, asset, err))
}

// SendAssetToFinance — POST /assets/:tag/send-to-finance.
func (a *API) SendAssetToFinance(c *gin.Context) {
	asset, err := a.Store.SendAssetToFinance(c.Request.Context(), c.Param("tag"))
	c.JSON(answerAsset(http.StatusOK, asset, err))
}

// FinanceClaims — GET /finance-claims: the assets Finance has not claimed.
func (a *API) FinanceClaims(c *gin.Context) {
	items, err := a.Store.AssetsForFinance(c.Request.Context())
	if err != nil {
		storeErr(c, err)
		return
	}
	ok(c, gin.H{"items": items})
}

// ClaimAsset — POST /finance-claims/:tag/claim {asset_ref}. Finance is asked
// about the asset when it is connected, so a mistyped or disposed one is refused.
func (a *API) ClaimAsset(c *gin.Context) {
	var body struct {
		AssetRef string `json:"asset_ref"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.AssetRef) == "" {
		badRequest(c, "Say which fixed asset it is.")
		return
	}
	ref := strings.TrimSpace(body.AssetRef)
	if a.FinanceAssets != nil {
		status, err := a.FinanceAssets.Status(c.Request.Context(), ref)
		switch {
		case err != nil:
			slog.Error("fixed asset lookup in finance", "ref", ref, "err", err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "Finance could not be reached to check the asset. Nothing was linked. Try again in a moment."})
			return
		case status == "":
			badRequest(c, "Finance has no asset "+ref+". Pick one from the list.")
			return
		case status != "active" && status != "under_construction":
			conflict(c, "Asset "+ref+" is "+strings.ReplaceAll(status, "_", " ")+" in Finance, so nothing can be linked to it.")
			return
		}
	}
	asset, err := a.Store.ClaimAsset(c.Request.Context(), c.Param("tag"), ref, middleware.ActorName(c))
	c.JSON(answerAsset(http.StatusOK, asset, err))
}

// RefuseAsset — POST /finance-claims/:tag/not-an-asset {reason}.
func (a *API) RefuseAsset(c *gin.Context) {
	asset, err := a.Store.RefuseAsset(c.Request.Context(), c.Param("tag"), reasonOf(c), middleware.ActorName(c))
	c.JSON(answerAsset(http.StatusOK, asset, err))
}
