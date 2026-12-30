package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-warehouse/backend/internal/ctxkeys"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/store"
)

// A key remembers work that was done, not a refusal: production retries a
// stock posting under one key, and a posting refused while stock was short has
// to go through once it arrives. Requires WAREHOUSE_TEST_DB.
func TestIdempotencyRemembersOnlySuccess(t *testing.T) {
	url := os.Getenv("WAREHOUSE_TEST_DB")
	if url == "" {
		t.Skip("WAREHOUSE_TEST_DB not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	a := &API{Store: store.New(pool)}

	gin.SetMode(gin.TestMode)
	user, key := uuid.New(), "k-"+uuid.NewString()
	calls, status := 0, http.StatusUnprocessableEntity
	var hangUp context.CancelFunc
	r := gin.New()
	r.POST("/x", func(c *gin.Context) {
		c.Set(ctxkeys.UserID, user)
		a.withIdempotency(c, func() (int, any) {
			calls++
			if hangUp != nil {
				hangUp() // the caller stops waiting once the work is done
			}
			return status, gin.H{"call": calls}
		})
	})
	post := func(ctx context.Context) int {
		req := httptest.NewRequest(http.MethodPost, "/x", nil).WithContext(ctx)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	if got := post(ctx); got != 422 || calls != 1 {
		t.Fatalf("refusal: status=%d calls=%d", got, calls)
	}
	// The refusal is not replayed. This attempt works, but its answer is lost.
	status = http.StatusOK
	reqCtx, cancel := context.WithCancel(ctx)
	hangUp = cancel
	if post(reqCtx); calls != 2 {
		t.Fatalf("retry after a refusal was not run: calls=%d", calls)
	}
	hangUp = nil
	if got := post(ctx); got != 200 || calls != 2 {
		t.Fatalf("work applied twice: status=%d calls=%d", got, calls)
	}
}
