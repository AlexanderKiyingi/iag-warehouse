package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	platformotel "github.com/alvor-technologies/iag-platform-go/otel"

	"iag-warehouse/backend/internal/auditlog"
	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/consumer"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/finassets"
	"iag-warehouse/backend/internal/handlers"
	"iag-warehouse/backend/internal/hrdept"
	"iag-warehouse/backend/internal/lowstock"
	"iag-warehouse/backend/internal/middleware"
	"iag-warehouse/backend/internal/migrate"
	"iag-warehouse/backend/internal/outbox"
	"iag-warehouse/backend/internal/store"
)

func main() {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	// OpenTelemetry → otel-collector:4317 (non-blocking dial).
	if tp, err := platformotel.Init(ctx, platformotel.Config{
		ServiceName: cfg.ServiceName,
		Environment: cfg.Environment,
	}); err != nil {
		log.Printf("otel disabled: %v", err)
	} else {
		defer func() {
			sc, c := context.WithTimeout(context.Background(), 5*time.Second)
			defer c()
			_ = tp.Shutdown(sc)
		}()
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()

	if cfg.AutoMigrate {
		if err := migrate.Up(ctx, pool); err != nil {
			log.Fatalf("migrate: %v", err)
		}
	}

	st := store.New(pool)
	if cfg.ApprovalChainsFromDB {
		// A chainstore that cannot start would leave disposals on a table
		// nobody is editing any more; refuse to start instead.
		if err := st.UseChainStore(ctx); err != nil {
			log.Fatalf("approval chains: %v", err)
		}
		log.Printf("approval chains: stored chain on (APPROVAL_CHAINS_FROM_DB)")
	}
	startUnitsRefresher(ctx, cfg)
	auditStore := auditlog.NewStore(pool)
	outboxStore := outbox.NewStore(pool)

	bus := events.New(events.Config{
		Brokers: cfg.KafkaBrokers,
		Enabled: cfg.EventBusEnabled && len(cfg.KafkaBrokers) > 0,
	})
	bus.SetOutbox(outboxStore)
	st.SetEventBus(bus)
	st.SetCosting(cfg.InventoryCostingEnabled, cfg.BaseCurrency)
	st.SetReceiptAssets(cfg.ReceiptsCreateAssets)
	st.SetLowStockGeneralDepartment(cfg.LowStockGeneralDepartment)
	st.SetItemLifecycle(cfg.ItemLifecycleEnforced)
	st.SetUOMStrict(cfg.UOMStrict)
	defer bus.Close()

	if bus.Enabled() {
		pub := outbox.NewPublisher(outboxStore, bus)
		go pub.Run(ctx)
	}

	// Always running: the interval can be switched on from Settings at any
	// time. LOW_STOCK_SCAN_EVERY is only the default until Settings sets one.
	go lowstock.Run(ctx, pool, cfg.LowStockScanEvery, func(c context.Context) (int, error) {
		return lowstock.Scan(c, st, bus, outboxStore)
	})

	// HR's departments: pulled at boot and every HR_DEPARTMENT_SYNC_EVERY,
	// on top of the erp.department.* events the consumer applies.
	go hrdept.Run(ctx, hrdept.NewClient(cfg.UpstreamERP, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret),
		st, cfg.HRDepartmentSyncEvery)

	var verifier *authclient.Verifier
	if cfg.AuthMode == "jwt" {
		verifier = authclient.NewVerifier(authclient.Options{
			JWKSURL:  cfg.JWKSURL,
			Issuer:   cfg.JWTIssuer,
			Audience: cfg.Audience,
		})
		// Never crash-loop the whole service on a transient JWKS hiccup at boot:
		// retry briefly, then degrade to the background refresh loop below. Until
		// keys load, tokens fail closed (401) — far better than a 503 outage.
		if err := refreshJWKSWithRetry(ctx, verifier); err != nil {
			log.Printf("warning: initial jwks refresh failed after retries; continuing with background refresh: %v", err)
		}
		go jwksRefreshLoop(verifier)
	}

	platformAuth := middleware.NewPlatformAuth(middleware.PlatformAuthOptions{
		Mode:     cfg.AuthMode,
		Verifier: verifier,
	})

	if cfg.AuthMode == "jwt" && cfg.ServiceClientSecret != "" {
		go registerPermissionsLoop(ctx, cfg)
	} else if cfg.AuthMode == "jwt" {
		log.Printf("warehouse: SERVICE_CLIENT_SECRET unset — skipping permissions registration")
	}

	if len(cfg.KafkaBrokers) > 0 {
		kc := consumer.New(consumer.Config{
			Brokers:               cfg.KafkaBrokers,
			GroupID:               cfg.KafkaConsumerGroup,
			CommercialTopic:       cfg.KafkaCommercialTopic,
			ProductionTopic:       cfg.KafkaProductionTopic,
			QualityTopic:          cfg.KafkaQualityTopic,
			OperationsTopic:       cfg.KafkaOperationsTopic,
			SupplyChainTopic:      cfg.KafkaSupplyChainTopic,
			HRTopic:               cfg.KafkaHRTopic,
			DLQTopic:              cfg.KafkaDLQTopic,
			AutoMESProductionPost: cfg.AutoMESProductionPost,
			FinanceTopic:          cfg.KafkaFinanceTopic,
			ItemsFollowFinance:    cfg.ItemsFollowFinance,
			Alerts:                bus,
			AlertRecipient:        events.DefaultNotifyRecipient(),
		}, st)
		go func() {
			if err := kc.Run(ctx); err != nil {
				log.Printf("kafka consumer stopped: %v", err)
			}
		}()
	}

	api := &handlers.API{Cfg: cfg, Store: st, Audit: auditStore, Bus: bus}
	if fa := finassets.New(cfg.UpstreamFinance, financeToken(cfg)); fa != nil {
		api.FinanceAssets = fa
	}
	router := handlers.NewRouter(handlers.RouterDeps{
		API:          api,
		Audit:        auditStore,
		PlatformAuth: platformAuth,
		CORSOrigins:  cfg.CORSOrigins,
		StrictRBAC:   cfg.StrictRBAC(),
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("warehouse listening on :%s (aud=%s)", cfg.Port, cfg.Audience)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	// 30s matches the gateway's own drain window. A shorter one cuts connections
	// the gateway is still holding on a rolling deploy, and the user sees a 502
	// from a deploy that reported success.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	// After the server drains (no more requests to audit), before the
	// deferred pool.Close.
	_ = auditStore.Close(shutdownCtx)
}

// refreshJWKSWithRetry does a bounded set of boot-time refresh attempts with a
// short linear backoff. On persistent failure it returns the last error so the
// caller can degrade to the background refresh loop instead of exiting.
func refreshJWKSWithRetry(ctx context.Context, v *authclient.Verifier) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = v.Refresh(c)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt+1) * 2 * time.Second):
		}
	}
	return err
}

func jwksRefreshLoop(v *authclient.Verifier) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := v.Refresh(ctx); err != nil {
			log.Printf("jwks refresh: %v", err)
		}
		cancel()
	}
}
