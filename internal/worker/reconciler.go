package worker

import (
	"context"
	"log/slog"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
)

// DefaultHoldBatchSize is how many expired holds one sweep handles.
const DefaultHoldBatchSize = 100

type HoldStore interface {
	ExpiredOrderHolds(ctx context.Context, now time.Time, limit int) ([]uuid.UUID, error)
	ExpireHold(ctx context.Context, orderID uuid.UUID, now time.Time) (domain.HoldExpiry, error)
}

// Metrics is what the sweepers report. observability.Metrics satisfies it.
type Metrics interface {
	ObserveSweep(worker string, ok bool, took time.Duration)
	AddSweepItems(worker, outcome string, n int)
}

type nopMetrics struct{}

func (nopMetrics) ObserveSweep(string, bool, time.Duration) {}
func (nopMetrics) AddSweepItems(string, string, int)        {}

// SweepStats summarises one sweep.
type SweepStats struct {
	Expired  int
	Released int64
	Skipped  int // locked by another transaction or already handled; retried next sweep if still expired
	Failed   int
}

// Reconciler is the safety net for holds whose order OMS has abandoned. OMS decides
// which holds can expire by setting expires_at, and a hold with none is never swept.
type Reconciler struct {
	store     HoldStore
	interval  time.Duration
	batchSize int
	logger    *slog.Logger
	metrics   Metrics
}

func NewReconciler(store HoldStore, interval time.Duration, batchSize int, logger *slog.Logger) *Reconciler {
	return &Reconciler{store: store, interval: interval, batchSize: batchSize, logger: logger, metrics: nopMetrics{}}
}

// SetMetrics is optional, so existing callers and tests keep working.
func (r *Reconciler) SetMetrics(m Metrics) { r.metrics = m }

// Run sweeps immediately and then on every interval until ctx is cancelled.
func (r *Reconciler) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		started := time.Now()
		stats := r.SweepExpiredHolds(ctx)
		if ctx.Err() == nil { // a sweep cut short by shutdown is not a failure
			r.metrics.ObserveSweep("hold", stats.Failed == 0, time.Since(started))
			r.metrics.AddSweepItems("hold", "expired", stats.Expired)
			r.metrics.AddSweepItems("hold", "skipped", stats.Skipped)
			r.metrics.AddSweepItems("hold", "failed", stats.Failed)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// SweepExpiredHolds handles one batch, each hold in its own transaction, so one
// failure cannot block the rest. Replicas can sweep at the same time.
func (r *Reconciler) SweepExpiredHolds(ctx context.Context) SweepStats {
	var stats SweepStats
	now := time.Now()

	orderIDs, err := r.store.ExpiredOrderHolds(ctx, now, r.batchSize)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.Error("failed to list expired holds", "error", err)
			stats.Failed++
		}
		return stats
	}

	for _, orderID := range orderIDs {
		if ctx.Err() != nil {
			break
		}

		expiry, err := r.store.ExpireHold(ctx, orderID, now)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				r.logger.Error("failed to expire hold", "order_id", orderID, "error", err)
				stats.Failed++
			}
		case expiry.Expired:
			stats.Expired++
			stats.Released += expiry.Released
			r.logger.Info("expired hold", "order_id", orderID, "released", expiry.Released)
		default:
			stats.Skipped++
		}
	}

	return stats
}
