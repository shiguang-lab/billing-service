package worker

import (
	"context"
	"log"
	"time"

	"github.com/shiguanglab/billing-service/internal/domain"
	"github.com/shiguanglab/billing-service/internal/store"
)

// CleanupConfig configures periodic expiration and cleanup intervals.
type CleanupConfig struct {
	SweepInterval   time.Duration // subscription & pending-order sweep interval (default 1m)
	DeviceInterval  time.Duration // stale device seat cleanup interval (default 1h)
	DeviceStaleDays int           // days of inactivity before a device seat is pruned (default 30)
	BatchSize       int           // max rows per sweep iteration (default 200)
	OnExpired       func(ctx context.Context, subs []domain.Subscription)
}

// CleanupWorker runs scheduled expiration and cleanup loops using Go tickers.
type CleanupWorker struct {
	store store.Store
	cfg   CleanupConfig
	now   func() time.Time
}

// NewCleanupWorker constructs a CleanupWorker with safe defaults.
func NewCleanupWorker(st store.Store, cfg CleanupConfig) *CleanupWorker {
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = time.Minute
	}
	if cfg.DeviceInterval <= 0 {
		cfg.DeviceInterval = time.Hour
	}
	if cfg.DeviceStaleDays <= 0 {
		cfg.DeviceStaleDays = 30
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 200
	}
	return &CleanupWorker{store: st, cfg: cfg, now: time.Now}
}

// Run blocks until ctx is canceled, periodically sweeping expired subscriptions, pending orders, and stale devices.
func (w *CleanupWorker) Run(ctx context.Context) {
	sweepTicker := time.NewTicker(w.cfg.SweepInterval)
	deviceTicker := time.NewTicker(w.cfg.DeviceInterval)
	defer sweepTicker.Stop()
	defer deviceTicker.Stop()

	w.RunOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweepTicker.C:
			w.sweepSubscriptionsAndOrders(ctx)
		case <-deviceTicker.C:
			w.pruneDevices(ctx)
		}
	}
}

// RunOnce executes all three cleanup passes synchronously (useful for startup and tests).
func (w *CleanupWorker) RunOnce(ctx context.Context) {
	w.sweepSubscriptionsAndOrders(ctx)
	w.pruneDevices(ctx)
}

func (w *CleanupWorker) sweepSubscriptionsAndOrders(ctx context.Context) {
	now := w.now().UTC()
	if expired, err := w.store.ExpireSubscriptions(ctx, now, w.cfg.BatchSize); err != nil {
		log.Printf("billing cleanup: expire subscriptions error: %v", err)
	} else if len(expired) > 0 {
		log.Printf("billing cleanup: expired %d subscriptions", len(expired))
		if w.cfg.OnExpired != nil {
			w.cfg.OnExpired(ctx, expired)
		}
	}
	if closed, err := w.store.CloseExpiredPendingOrders(ctx, now, w.cfg.BatchSize); err != nil {
		log.Printf("billing cleanup: close pending orders error: %v", err)
	} else if closed > 0 {
		log.Printf("billing cleanup: closed %d expired pending orders", closed)
	}
	if expired, err := w.store.ExpireTrials(ctx, now, w.cfg.BatchSize); err != nil {
		log.Printf("billing cleanup: expire trials error: %v", err)
	} else if expired > 0 {
		log.Printf("billing cleanup: expired %d trials", expired)
	}
}

func (w *CleanupWorker) pruneDevices(ctx context.Context) {
	cutoff := w.now().UTC().AddDate(0, 0, -w.cfg.DeviceStaleDays)
	if pruned, err := w.store.PruneStaleDeviceSeats(ctx, cutoff, w.cfg.BatchSize); err != nil {
		log.Printf("billing cleanup: prune stale devices error: %v", err)
	} else if pruned > 0 {
		log.Printf("billing cleanup: pruned %d stale device seats", pruned)
	}
}
