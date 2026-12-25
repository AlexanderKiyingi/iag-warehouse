package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainhttp"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"

	appmw "iag-warehouse/backend/internal/middleware"
)

const (
	// manageApprovalChains edits the disposal bands. Separate from signing them.
	manageApprovalChains = "warehouse.manage_approval_chains"
	// confirmMoneyApprovalChains confirms a change someone else drafted to a
	// chain that moves money.
	confirmMoneyApprovalChains = "finance.confirm_money_approval_chains"
)

// mountApprovalChains serves the stored disposal chain (APPROVAL_CHAINS_FROM_DB):
// read routes for anyone who can see assets, and the shared admin API behind
// warehouse.manage_approval_chains.
func mountApprovalChains(v1 *gin.RouterGroup, st *chainstore.Store) {
	h := &chainhttp.Handlers{
		Store:   st,
		ActorID: func(c *gin.Context) string { return appmw.ActorEmail(c) },
		// Confirming is held to the permission itself: being staff is not
		// enough, unlike the coarse gates elsewhere in this service.
		MayConfirmMoney: func(c *gin.Context) bool {
			claims, ok := appmw.PlatformClaims(c)
			return ok && claims != nil && claims.HasPermission(confirmMoneyApprovalChains)
		},
	}
	h.MountRead(v1.Group("", appmw.RequirePermission("warehouse.view_asset")))
	h.MountAdmin(v1.Group("", appmw.RequirePermission(manageApprovalChains), tierDraftOnly()))
}

// tierDraftOnly keeps a draft to what warehouse reads from a chain: each
// desk's amount band and required permission. A draft that names groups or
// role patterns, a scope, a measure or "requester may act" would be saved and
// then ignored, so it is refused. A desk with no role patterns gets the open
// pattern (the permission is what holds it).
func tierDraftOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPut {
			c.Next()
			return
		}
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "The chain could not be read."})
			return
		}
		body := map[string]any{}
		if err := json.Unmarshal(raw, &body); err != nil {
			// Let the shared handler report a malformed body.
			c.Request.Body = io.NopCloser(bytes.NewReader(raw))
			c.Next()
			return
		}
		desks, _ := body["desks"].([]any)
		for _, d := range desks {
			desk, _ := d.(map[string]any)
			label, _ := desk["label"].(string)
			if label == "" {
				label, _ = desk["key"].(string)
			}
			bad := func(msg string) {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Tier %q: %s", label, msg)})
			}
			if g, _ := desk["groups"].([]any); len(g) > 0 {
				bad("approvers are chosen by permission, not by group. Remove the groups.")
				return
			}
			for _, k := range []string{"scopeBy", "measure"} {
				if v, _ := desk[k].(string); strings.TrimSpace(v) != "" && !(k == "measure" && v == "amount") {
					bad("disposal tiers are judged on the disposal value only. Remove " + k + ".")
					return
				}
			}
			for _, k := range []string{"allowRequester", "skippable"} {
				if v, _ := desk[k].(bool); v {
					bad("this setting does not apply to disposal tiers.")
					return
				}
			}
			if v, _ := desk["requiredPerm"].(string); strings.TrimSpace(v) == "" {
				bad("name the permission that signs this tier.")
				return
			}
			patterns, _ := desk["rolePatterns"].([]any)
			switch {
			case len(patterns) == 0:
				desk["rolePatterns"] = []string{".+"}
			case len(patterns) == 1 && patterns[0] == ".+":
			default:
				bad("approvers are chosen by permission, not by role. Remove the role patterns.")
				return
			}
		}
		out, _ := json.Marshal(body)
		c.Request.Body = io.NopCloser(bytes.NewReader(out))
		c.Request.ContentLength = int64(len(out))
		c.Next()
	}
}
