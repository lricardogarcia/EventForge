// Package publisher moves committed outbox intents into JetStream.
package publisher

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
)

// Outbox is the persistence port.
type Outbox interface {
	ClaimOutbox(ctx context.Context, token uuid.UUID, lease time.Duration, limit int) ([]postgres.OutboxMessage, error)
	MarkPublished(ctx context.Context, token uuid.UUID, ids []uuid.UUID, sequences []int64) ([]time.Duration, error)
	ReleaseOutbox(ctx context.Context, token uuid.UUID, ids []uuid.UUID) error
}

// Broker is the messaging port.
type Broker interface {
	Check(ctx context.Context) error
	EnsureStream(ctx context.Context) error
	PublishBatch(ctx context.Context, msgs []nats.Message) []nats.Ack
}

// Publisher runs the outbox loop. Any number of replicas may run concurrently.
type Publisher struct {
	Outbox       Outbox
	Broker       Broker
	Metrics      *telemetry.Metrics
	Log          *slog.Logger
	BatchSize    int
	PollInterval time.Duration
	Lease        time.Duration
	Beat         func()
}

const maxBackoff = 5 * time.Second

// Run loops until ctx is cancelled.
func (p *Publisher) Run(ctx context.Context) {
	ready, backoff := false, p.PollInterval
	for ctx.Err() == nil {
		p.Beat()
		n, err := 0, p.Broker.Check(ctx)
		if err == nil && !ready {
			if err = p.ensure(ctx); err == nil {
				ready = true
			}
		}
		if err == nil {
			n, err = p.Step(ctx)
		}
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			// Re-check the stream after any failure: the broker may have come
			// back with an empty volume.
			ready = false
			p.Log.WarnContext(ctx, "publishing paused", "error", err, "retry_in", backoff)
			sleep(ctx, backoff)
			backoff = min(backoff*2, maxBackoff)
		case n == p.BatchSize: // probably more waiting
			backoff = p.PollInterval
		default:
			backoff = p.PollInterval
			sleep(ctx, p.PollInterval)
		}
	}
}

func (p *Publisher) ensure(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return p.Broker.EnsureStream(ctx)
}

// Step claims, publishes and confirms one batch. It returns the number of
// messages confirmed by the broker.
func (p *Publisher) Step(ctx context.Context) (int, error) {
	token := uuid.New()
	batch, err := p.Outbox.ClaimOutbox(ctx, token, p.Lease, p.BatchSize)
	if err != nil || len(batch) == 0 {
		return 0, err
	}
	msgs := make([]nats.Message, len(batch))
	spans := make([]trace.Span, len(batch))
	for i, m := range batch {
		// Each message continues the trace of the request that created it.
		var msgCtx context.Context
		msgCtx, spans[i] = telemetry.Tracer().Start(telemetry.WithTraceparent(ctx, m.Traceparent), "outbox.publish", trace.WithSpanKind(trace.SpanKindProducer))
		msgs[i] = nats.Message{ID: m.ID.String(), Payload: m.Payload, Traceparent: telemetry.Traceparent(msgCtx)}
	}
	// Give up well before the lease ends, so that this process never confirms
	// rows that another publisher may already have taken over.
	pubCtx, cancel := context.WithTimeout(ctx, p.Lease/2)
	acks := p.Broker.PublishBatch(pubCtx, msgs)
	cancel()
	defer func() {
		for _, s := range spans {
			s.End()
		}
	}()

	var (
		confirmed, failed []uuid.UUID
		sequences         []int64
		firstErr          error
	)
	for i, a := range acks {
		if a.Err != nil {
			spans[i].SetStatus(codes.Error, "not confirmed by the broker")
			failed = append(failed, batch[i].ID)
			if firstErr == nil {
				firstErr = a.Err
			}
			continue
		}
		confirmed = append(confirmed, batch[i].ID)
		sequences = append(sequences, int64(a.Sequence)) //nolint:gosec // stream sequences stay far below 2^63
	}
	// The broker has already answered: record it even during shutdown.
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if len(confirmed) > 0 {
		lags, err := p.Outbox.MarkPublished(dbCtx, token, confirmed, sequences)
		if err != nil {
			// The lease will expire and these rows will be published again.
			// Duplicates are harmless.
			return 0, err
		}
		for _, l := range lags {
			p.Metrics.PublishLag.Record(ctx, l.Seconds())
		}
		p.Metrics.OutboxPublished.Add(ctx, int64(len(lags)))
	}
	if len(failed) > 0 {
		p.Metrics.PublishFailures.Add(ctx, int64(len(failed)))
		if err := p.Outbox.ReleaseOutbox(dbCtx, token, failed); err != nil {
			p.Log.WarnContext(ctx, "outbox lease left to expire", "error", err, "messages", len(failed))
		}
	}
	return len(confirmed), firstErr
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
