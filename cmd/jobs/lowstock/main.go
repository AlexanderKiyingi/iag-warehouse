package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/joho/godotenv"

	"iag-warehouse/backend/internal/config"
	"iag-warehouse/backend/internal/db"
	"iag-warehouse/backend/internal/events"
	"iag-warehouse/backend/internal/lowstock"
	"iag-warehouse/backend/internal/outbox"
	"iag-warehouse/backend/internal/store"
)

func main() {
	_ = godotenv.Load()
	ctx := context.Background()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()

	st := store.New(pool)
	outboxStore := outbox.NewStore(pool)
	bus := events.New(events.Config{
		Brokers: cfg.KafkaBrokers,
		Enabled: cfg.EventBusEnabled && len(cfg.KafkaBrokers) > 0,
	})
	bus.SetOutbox(outboxStore)
	st.SetEventBus(bus)
	defer bus.Close()

	n, err := lowstock.Scan(ctx, st, bus, outboxStore)
	if err != nil {
		log.Fatalf("%v", err)
	}

	if bus.Enabled() {
		pub := outbox.NewPublisher(outboxStore, bus)
		drainCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := pub.DrainOnce(drainCtx); err != nil {
			log.Printf("outbox drain: %v", err)
		}
	}

	log.Printf("low stock job complete: %d items", n)
	os.Exit(0)
}
