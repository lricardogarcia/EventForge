// Package worker consumes notifications and performs webhook deliveries.
//
// The order of operations is the heart of EventForge's guarantees:
// claim and record the attempt, COMMIT, send the HTTP request outside any
// transaction, record the outcome, COMMIT, and only then acknowledge the
// notification.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/lricardogarcia/EventForge/internal/adapters/httpout"
	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// Deliveries is the persistence port.
type Deliveries interface {
	ClaimDelivery(ctx context.Context, n deliveries.Notification, lease time.Duration, workerID string) (deliveries.Claim, bool, error)
	FinishAttempt(ctx context.Context, c deliveries.Claim, r deliveries.Result, d deliveries.Decision) error
}

// Sender is the outbound HTTP port.
type Sender interface {
	Send(ctx context.Context, r httpout.Request) deliveries.Result
}

// SecretOpener decrypts signing secrets.
type SecretOpener interface {
	Open(endpointID uuid.UUID, s deliveries.SealedSecret) (string, error)
}

// Broker provisions the shared durable consumer.
type Broker interface {
	Check(ctx context.Context) error
	EnsureConsumer(ctx context.Context) (jetstream.Consumer, error)
}

// Worker processes deliveries with bounded concurrency.
type Worker struct {
	ID                  string
	Store               Deliveries
	Sender              Sender
	Secrets             SecretOpener
	Broker              Broker
	Policy              deliveries.RetryPolicy
	Metrics             *telemetry.Metrics
	Log                 *slog.Logger
	Concurrency         int
	EndpointConcurrency int
	Lease               time.Duration
	DrainTimeout        time.Duration
	Beat                func()
	Now                 func() time.Time
	Random              func() float64

	endpoints endpointLimiter
}

const maxBackoff = 5 * time.Second

// Run consumes until ctx is cancelled, then lets in-flight attempts finish.
func (w *Worker) Run(ctx context.Context) {
	if w.Now == nil {
		w.Now = time.Now
	}
	if w.Random == nil {
		w.Random = rand.Float64
	}
	// In-flight attempts outlive ctx: cancelling a request midway would only
	// turn a known outcome into an ambiguous one.
	work, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	var wg sync.WaitGroup
	slots := make(chan struct{}, w.Concurrency)

	backoff := time.Second
	for ctx.Err() == nil {
		w.Beat()
		started := time.Now()
		err := w.consume(ctx, work, &wg, slots)
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		w.Log.WarnContext(ctx, "consumption paused", "error", err, "retry_in", backoff)
		sleep(ctx, backoff)
		backoff = min(backoff*2, maxBackoff)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(w.DrainTimeout):
		w.Log.Warn("drain timeout reached; remaining leases will be recovered by the scheduler")
	}
}

// consume pulls messages until the connection or topology fails. Only as many
// messages as there are free slots are ever requested, so a busy worker leaves
// the backlog to its siblings.
func (w *Worker) consume(ctx, work context.Context, wg *sync.WaitGroup, slots chan struct{}) error {
	if err := w.Broker.Check(ctx); err != nil {
		return err
	}
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	consumer, err := w.Broker.EnsureConsumer(setup)
	if err != nil {
		return err
	}
	w.Log.InfoContext(ctx, "consuming notifications", "concurrency", w.Concurrency)
	for ctx.Err() == nil {
		w.Beat()
		select { // wait for at least one free slot
		case slots <- struct{}{}:
			<-slots
		case <-ctx.Done():
			return nil
		}
		free := max(1, cap(slots)-len(slots))
		batch, err := consumer.Fetch(free, jetstream.FetchMaxWait(2*time.Second))
		if err != nil {
			return err
		}
		for msg := range batch.Messages() {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				w.Handle(work, msg)
			})
		}
		if err := batch.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err := w.Broker.Check(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Handle processes one notification from claim to acknowledgment.
func (w *Worker) Handle(ctx context.Context, msg jetstream.Msg) {
	ctx = telemetry.WithTraceparent(ctx, nats.Traceparent(msg))
	ctx, span := telemetry.Tracer().Start(ctx, "delivery.process", trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()

	var n deliveries.Notification
	if err := json.Unmarshal(msg.Data(), &n); err != nil || n.DeliveryID == uuid.Nil {
		w.Log.ErrorContext(ctx, "malformed notification discarded")
		w.settle(ctx, msg.Term)
		return
	}
	log := w.Log.With("delivery_id", n.DeliveryID, "dispatch_version", n.DispatchVersion)
	span.SetAttributes(attribute.String("eventforge.delivery_id", n.DeliveryID.String()))

	// One slow receiver must not occupy every slot. Over the cap, hand the
	// notification back without claiming anything.
	if !w.endpoints.acquire(n.EndpointID, w.EndpointConcurrency) {
		w.settle(ctx, func() error { return msg.NakWithDelay(time.Duration(100+w.Random()*400) * time.Millisecond) })
		return
	}
	defer w.endpoints.release(n.EndpointID)

	claim, ok, err := w.Store.ClaimDelivery(ctx, n, w.Lease, w.ID)
	if err != nil {
		// Nothing was sent and nothing is known to be committed: keep the
		// notification alive until the database answers again.
		log.WarnContext(ctx, "claim failed; notification kept", "error", err)
		span.SetStatus(codes.Error, "claim failed")
		w.settle(ctx, func() error { return msg.NakWithDelay(2 * time.Second) })
		return
	}
	if !ok {
		w.Metrics.StaleMessages.Add(ctx, 1)
		log.DebugContext(ctx, "stale notification acknowledged without delivery")
		w.settle(ctx, msg.Ack)
		return
	}
	log = log.With("event_id", claim.EventID, "attempt", claim.AttemptNumber)
	w.Metrics.QueueWait.Record(ctx, claim.QueueWait.Seconds())
	w.Metrics.WorkerInFlight.Add(ctx, 1)
	defer w.Metrics.WorkerInFlight.Add(ctx, -1)

	result := w.attempt(ctx, claim)
	decision := w.Policy.Decide(result, claim.AttemptNumber, claim.MaxAttempts, claim.Age, w.Random)

	switch err := w.record(ctx, claim, result, decision); {
	case errors.Is(err, postgres.ErrLeaseLost):
		// Either the scheduler reclaimed the delivery, or our own commit went
		// through and only its confirmation was lost. Both are durable.
		log.WarnContext(ctx, "lease no longer held; outcome already settled elsewhere")
		w.settle(ctx, msg.Ack)
		return
	case err != nil:
		// The outcome is ambiguous. Do not acknowledge: the lease will expire,
		// the scheduler will mark the attempt unknown and retry.
		log.ErrorContext(ctx, "outcome could not be persisted; leaving recovery to the scheduler", "error", err)
		span.SetStatus(codes.Error, "outcome not persisted")
		w.settle(ctx, func() error { return msg.NakWithDelay(w.Lease) })
		return
	}
	w.settle(ctx, msg.Ack)
	w.observe(ctx, log, claim, result, decision)
}

// attempt signs and sends the request. It never touches the database.
func (w *Worker) attempt(ctx context.Context, c deliveries.Claim) deliveries.Result {
	if !c.EndpointActive {
		return deliveries.Result{ErrorClass: deliveries.ErrorEndpointInactive, ErrorMessage: "the endpoint was disabled or deleted before this attempt"}
	}
	internal := func(msg string, err error) deliveries.Result {
		w.Log.ErrorContext(ctx, msg, "delivery_id", c.DeliveryID, "error", err)
		return deliveries.Result{ErrorClass: deliveries.ErrorInternal, ErrorMessage: msg}
	}
	current, err := w.Secrets.Open(c.EndpointID, c.Secret)
	if err != nil {
		return internal("signing secret unavailable", err)
	}
	secrets := []string{current}
	if c.PreviousSecret != nil {
		previous, err := w.Secrets.Open(c.EndpointID, *c.PreviousSecret)
		if err != nil {
			return internal("previous signing secret unavailable", err)
		}
		secrets = append(secrets, previous)
	}
	body, err := c.Body()
	if err != nil {
		return internal("request body could not be rendered", err)
	}
	ts := w.Now().Unix()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(webhooks.HeaderEventID, c.EventID.String())
	h.Set(webhooks.HeaderDeliveryID, c.DeliveryID.String())
	h.Set(webhooks.HeaderAttempt, strconv.Itoa(c.AttemptNumber))
	h.Set(webhooks.HeaderTimestamp, strconv.FormatInt(ts, 10))
	h.Set(webhooks.HeaderSignature, webhooks.Sign(ts, body, secrets...))

	ctx, span := telemetry.Tracer().Start(ctx, "webhook.post", trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()
	res := w.Sender.Send(ctx, httpout.Request{URL: c.EndpointURL, Header: h, Body: body})
	span.SetAttributes(
		attribute.String("eventforge.event_id", c.EventID.String()),
		attribute.Int("eventforge.attempt", c.AttemptNumber),
		attribute.Int("http.response.status_code", res.HTTPStatus),
		attribute.String("error.type", string(res.ErrorClass)),
	)
	if !res.Succeeded() {
		span.SetStatus(codes.Error, res.ErrorMessage)
	}
	return res
}

// record persists the outcome, retrying through short database hiccups for as
// long as the lease is certainly still ours.
func (w *Worker) record(ctx context.Context, c deliveries.Claim, r deliveries.Result, d deliveries.Decision) error {
	ctx, cancel := context.WithTimeout(ctx, max(w.Lease-r.Duration-5*time.Second, 5*time.Second))
	defer cancel()
	delay := 100 * time.Millisecond
	for {
		err := w.Store.FinishAttempt(ctx, c, r, d)
		if err == nil || errors.Is(err, postgres.ErrLeaseLost) {
			return err
		}
		if sleep(ctx, delay); ctx.Err() != nil {
			return err
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func (w *Worker) observe(ctx context.Context, log *slog.Logger, c deliveries.Claim, r deliveries.Result, d deliveries.Decision) {
	class := string(r.ErrorClass)
	if class == "" {
		class = "none"
	}
	w.Metrics.Attempts.Add(ctx, 1, metric.WithAttributes(attribute.Bool("success", r.Succeeded()), attribute.String("error_class", class)))
	w.Metrics.AttemptDuration.Record(ctx, r.Duration.Seconds())
	w.Metrics.Outcomes.Add(ctx, 1, metric.WithAttributes(attribute.String("status", string(d.Status))))
	if d.Status == deliveries.StatusSucceeded {
		w.Metrics.DeliveryLatency.Record(ctx, (c.Age + r.Duration).Seconds())
	}
	log.InfoContext(ctx, "attempt finished", "status", d.Status, "http_status", r.HTTPStatus, "error_class", class,
		"duration_ms", r.Duration.Milliseconds(), "retry_in_ms", d.Delay.Milliseconds())
}

// settle tells the broker what to do with a notification. Failure is harmless:
// the message is redelivered and found to be stale.
func (w *Worker) settle(ctx context.Context, f func() error) {
	if err := f(); err != nil {
		w.Log.WarnContext(ctx, "broker acknowledgment failed; a duplicate notification will follow", "error", err)
	}
}

// endpointLimiter counts in-flight attempts per endpoint in this process.
type endpointLimiter struct {
	mu    sync.Mutex
	inUse map[uuid.UUID]int
}

func (l *endpointLimiter) acquire(id uuid.UUID, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit > 0 && l.inUse[id] >= limit {
		return false
	}
	if l.inUse == nil {
		l.inUse = make(map[uuid.UUID]int)
	}
	l.inUse[id]++
	return true
}

func (l *endpointLimiter) release(id uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inUse[id]--; l.inUse[id] <= 0 {
		delete(l.inUse, id)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
