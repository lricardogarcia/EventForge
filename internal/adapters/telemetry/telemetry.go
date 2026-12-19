// Package telemetry configures OpenTelemetry and owns every metric instrument.
// Without an OTLP endpoint all instruments are no-ops.
package telemetry

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/lricardogarcia/EventForge"

// Setup installs global providers. The returned function flushes them.
func Setup(ctx context.Context, service, instance, endpoint string) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	res := resource.NewSchemaless(
		attribute.String("service.namespace", "eventforge"),
		attribute.String("service.name", "eventforge-"+service),
		attribute.String("service.instance.id", instance),
	)
	// Exporters connect lazily, so a missing collector never blocks startup.
	traces, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint+"/v1/traces"))
	if err != nil {
		return nil, err
	}
	metrics, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(endpoint+"/v1/metrics"))
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(traces), sdktrace.WithResource(res))
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics, sdkmetric.WithInterval(5*time.Second))),
		sdkmetric.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	return func(ctx context.Context) error { return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx)) }, nil
}

// Tracer returns the EventForge tracer.
func Tracer() trace.Tracer { return otel.Tracer(scope) }

// Traceparent serialises the active span context for storage in the database.
func Traceparent(ctx context.Context) string {
	c := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, c)
	return c["traceparent"]
}

// WithTraceparent restores a stored span context.
func WithTraceparent(ctx context.Context, tp string) context.Context {
	if tp == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": tp})
}

// Metrics holds every instrument used by EventForge.
type Metrics struct {
	HTTPDuration     metric.Float64Histogram
	EventsAccepted   metric.Int64Counter
	EventsDuplicate  metric.Int64Counter
	OutboxPublished  metric.Int64Counter
	PublishFailures  metric.Int64Counter
	PublishLag       metric.Float64Histogram
	Attempts         metric.Int64Counter
	AttemptDuration  metric.Float64Histogram
	QueueWait        metric.Float64Histogram
	DeliveryLatency  metric.Float64Histogram
	Outcomes         metric.Int64Counter
	WorkerInFlight   metric.Int64UpDownCounter
	StaleMessages    metric.Int64Counter
	RetriesQueued    metric.Int64Counter
	LeasesRecovered  metric.Int64Counter
	Redispatched     metric.Int64Counter
	DeliveriesByStat metric.Int64Gauge
	OutboxBacklog    metric.Int64Gauge
	OutboxOldest     metric.Float64Gauge
}

var latencyBuckets = metric.WithExplicitBucketBoundaries(.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300, 900, 3600)

// NewMetrics creates the instruments on the global meter provider.
func NewMetrics() (*Metrics, error) {
	m := otel.Meter(scope)
	var errs []error
	counter := func(name, desc string) metric.Int64Counter {
		c, err := m.Int64Counter(name, metric.WithDescription(desc))
		errs = append(errs, err)
		return c
	}
	seconds := func(name, desc string) metric.Float64Histogram {
		h, err := m.Float64Histogram(name, metric.WithDescription(desc), metric.WithUnit("s"), latencyBuckets)
		errs = append(errs, err)
		return h
	}
	gauge := func(name, desc string) metric.Int64Gauge {
		g, err := m.Int64Gauge(name, metric.WithDescription(desc))
		errs = append(errs, err)
		return g
	}
	inFlight, err := m.Int64UpDownCounter("eventforge.worker.in_flight", metric.WithDescription("Attempts currently holding a lease"))
	errs = append(errs, err)
	oldest, err := m.Float64Gauge("eventforge.outbox.oldest_age", metric.WithDescription("Age of the oldest unpublished outbox message"), metric.WithUnit("s"))
	errs = append(errs, err)
	out := &Metrics{
		HTTPDuration:     seconds("eventforge.http.request.duration", "API request duration"),
		EventsAccepted:   counter("eventforge.events.accepted", "Events durably accepted"),
		EventsDuplicate:  counter("eventforge.events.duplicate", "Idempotent repeats answered from the original event"),
		OutboxPublished:  counter("eventforge.outbox.published", "Outbox messages confirmed by JetStream"),
		PublishFailures:  counter("eventforge.outbox.publish_failures", "Outbox publications that were not confirmed"),
		PublishLag:       seconds("eventforge.outbox.publish_lag", "Time from commit to broker confirmation"),
		Attempts:         counter("eventforge.delivery.attempts", "Delivery attempts by result"),
		AttemptDuration:  seconds("eventforge.delivery.attempt.duration", "Outbound HTTP request duration"),
		QueueWait:        seconds("eventforge.delivery.queue_wait", "Time from queued to claimed"),
		DeliveryLatency:  seconds("eventforge.delivery.latency", "Time from acceptance to a successful delivery"),
		Outcomes:         counter("eventforge.delivery.outcomes", "State transitions out of processing"),
		WorkerInFlight:   inFlight,
		StaleMessages:    counter("eventforge.worker.stale_messages", "Notifications acknowledged without an HTTP call"),
		RetriesQueued:    counter("eventforge.scheduler.retries_dispatched", "Due retries moved back to the queue"),
		LeasesRecovered:  counter("eventforge.scheduler.leases_recovered", "Expired processing leases repaired"),
		Redispatched:     counter("eventforge.scheduler.redispatched", "Queued deliveries whose notification was re-sent"),
		DeliveriesByStat: gauge("eventforge.deliveries.current", "Non-terminal and dead-lettered deliveries by status"),
		OutboxBacklog:    gauge("eventforge.outbox.backlog", "Unpublished outbox messages"),
		OutboxOldest:     oldest,
	}
	return out, errors.Join(errs...)
}
