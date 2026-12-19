// Package scheduler advances deliveries that no worker is responsible for: due
// retries, expired leases and notifications lost by the broker. It is safe to
// run several replicas; they split the work through SKIP LOCKED.
package scheduler

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
)

// Store is the persistence port.
type Store interface {
	DispatchDueRetries(ctx context.Context, limit int) (int, error)
	RecoverExpiredLeases(ctx context.Context, limit int, decide func(attempt, maxAttempts int, age time.Duration) deliveries.Decision) ([]postgres.Recovered, error)
	RedispatchStale(ctx context.Context, staleAfter time.Duration, limit int) (int, error)
	Cleanup(ctx context.Context, r postgres.Retention) (int64, error)
	PipelineStats(ctx context.Context) (postgres.PipelineStats, error)
}

// Scheduler runs the reconciliation loop.
type Scheduler struct {
	Store            Store
	Policy           deliveries.RetryPolicy
	Metrics          *telemetry.Metrics
	Log              *slog.Logger
	BatchSize        int
	PollInterval     time.Duration
	QueuedStaleAfter time.Duration
	CleanupInterval  time.Duration
	Retention        postgres.Retention
	Beat             func()
	Random           func() float64
}

const (
	statsInterval      = 5 * time.Second
	redispatchInterval = 10 * time.Second
	maxBackoff         = 5 * time.Second
)

// Run loops until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	if s.Random == nil {
		s.Random = rand.Float64
	}
	var lastStats, lastRedispatch, lastCleanup time.Time
	backoff := s.PollInterval
	due := func(last *time.Time, every time.Duration) bool {
		if time.Since(*last) < every {
			return false
		}
		*last = time.Now()
		return true
	}
	for ctx.Err() == nil {
		s.Beat()
		busy, err := s.Step(ctx)
		if err == nil && due(&lastRedispatch, redispatchInterval) {
			err = s.Redispatch(ctx)
		}
		if err == nil && due(&lastStats, statsInterval) {
			err = s.stats(ctx)
		}
		if err == nil && due(&lastCleanup, s.CleanupInterval) {
			err = s.cleanup(ctx)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.Log.WarnContext(ctx, "scheduling paused", "error", err, "retry_in", backoff)
			sleep(ctx, backoff)
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = s.PollInterval
		if !busy {
			sleep(ctx, s.PollInterval)
		}
	}
}

// Step recovers expired leases and dispatches due retries once. It reports
// whether a full batch was found, meaning more work is probably waiting.
func (s *Scheduler) Step(ctx context.Context) (bool, error) {
	recovered, err := s.Store.RecoverExpiredLeases(ctx, s.BatchSize, func(attempt, maxAttempts int, age time.Duration) deliveries.Decision {
		return s.Policy.Decide(deliveries.Result{ErrorClass: deliveries.ErrorLeaseExpired}, attempt, maxAttempts, age, s.Random)
	})
	if err != nil {
		return false, err
	}
	for _, r := range recovered {
		s.Log.WarnContext(ctx, "expired lease recovered", "delivery_id", r.DeliveryID, "status", r.Status)
		s.Metrics.LeasesRecovered.Add(ctx, 1)
		s.Metrics.Outcomes.Add(ctx, 1, metric.WithAttributes(attribute.String("status", string(r.Status))))
	}
	n, err := s.Store.DispatchDueRetries(ctx, s.BatchSize)
	if err != nil {
		return false, err
	}
	if n > 0 {
		s.Metrics.RetriesQueued.Add(ctx, int64(n))
		s.Log.InfoContext(ctx, "due retries dispatched", "count", n)
	}
	return n == s.BatchSize || len(recovered) == s.BatchSize, nil
}

// Redispatch re-sends notifications the broker appears to have lost.
func (s *Scheduler) Redispatch(ctx context.Context) error {
	n, err := s.Store.RedispatchStale(ctx, s.QueuedStaleAfter, s.BatchSize)
	if n > 0 {
		s.Metrics.Redispatched.Add(ctx, int64(n))
		s.Log.WarnContext(ctx, "stale queued deliveries notified again", "count", n)
	}
	return err
}

func (s *Scheduler) stats(ctx context.Context) error {
	st, err := s.Store.PipelineStats(ctx)
	if err != nil {
		return err
	}
	for status, n := range st.ByStatus {
		s.Metrics.DeliveriesByStat.Record(ctx, n, metric.WithAttributes(attribute.String("status", string(status))))
	}
	s.Metrics.OutboxBacklog.Record(ctx, st.Outbox)
	s.Metrics.OutboxOldest.Record(ctx, st.OutboxOldest.Seconds())
	return nil
}

func (s *Scheduler) cleanup(ctx context.Context) error {
	n, err := s.Store.Cleanup(ctx, s.Retention)
	if n > 0 {
		s.Log.InfoContext(ctx, "expired rows removed", "count", n)
	}
	return err
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
