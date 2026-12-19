// Command eventforge is the single EventForge binary. The first argument picks
// the process role or administrative command.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/lricardogarcia/EventForge/internal/adapters/crypto"
	"github.com/lricardogarcia/EventForge/internal/adapters/httpout"
	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/application/commands"
	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/config"
	"github.com/lricardogarcia/EventForge/internal/jobs/publisher"
	"github.com/lricardogarcia/EventForge/internal/jobs/scheduler"
	"github.com/lricardogarcia/EventForge/internal/jobs/worker"
	"github.com/lricardogarcia/EventForge/internal/platform/clock"
	"github.com/lricardogarcia/EventForge/internal/platform/health"
	"github.com/lricardogarcia/EventForge/internal/platform/ids"
	"github.com/lricardogarcia/EventForge/internal/platform/logger"
	transport "github.com/lricardogarcia/EventForge/internal/transport/http"
)

const usage = `usage: eventforge <command>

processes:
  api | publisher | worker | scheduler

administration:
  migrate up|down|status
  bootstrap --email <address> --organization <name> [--password-stdin]
  member add --organization-id <uuid> --email <address> --role owner|admin|viewer [--password-stdin]
  member reset-password --email <address> [--password-stdin]
  keys reencrypt
  healthcheck [url]
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "eventforge:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "api", "publisher", "worker", "scheduler":
		return runProcess(ctx, config.Role(args[0]))
	case "migrate":
		return runMigrate(ctx, args[1:])
	case "bootstrap":
		return runBootstrap(ctx, args[1:])
	case "member":
		return runMember(ctx, args[1:])
	case "keys":
		return runKeys(ctx, args[1:])
	case "healthcheck":
		return runHealthcheck(ctx, args[1:])
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

func runProcess(ctx context.Context, role config.Role) error {
	cfg, err := config.Load(role, os.Getenv)
	if err != nil {
		return err
	}
	instance := ids.Instance()
	log := logger.New(os.Stdout, cfg.LogLevel, string(role)).With("instance", instance)
	slog.SetDefault(log)
	flush, err := telemetry.Setup(ctx, string(role), instance, cfg.OTLPEndpoint)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = flush(c)
	}()
	metrics, err := telemetry.NewMetrics()
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	store, err := postgres.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns, nats.DefaultSubject)
	if err != nil {
		return err
	}
	defer store.Close()

	log.Info("starting", "production", cfg.Production)
	defer log.Info("stopped")
	switch role {
	case config.RoleAPI:
		return serveAPI(ctx, cfg, store, metrics, log)
	case config.RoleScheduler:
		mon := health.New(time.Minute, map[string]health.Check{"database": store.Ping})
		if err := health.Serve(ctx, cfg.HealthAddr, mon.Handler(), log); err != nil {
			return err
		}
		(&scheduler.Scheduler{
			Store: store, Policy: cfg.Webhooks.Retry, Metrics: metrics, Log: log, BatchSize: cfg.Scheduler.BatchSize,
			PollInterval: cfg.Scheduler.PollInterval, QueuedStaleAfter: cfg.Scheduler.QueuedStaleAfter, CleanupInterval: cfg.Scheduler.CleanupInterval,
			Retention: postgres.Retention{Outbox: cfg.Scheduler.OutboxRetention, Sessions: cfg.Scheduler.SessionRetention, Throttles: cfg.Scheduler.LoginThrottleReset},
			Beat:      mon.Beat,
		}).Run(ctx)
		return nil
	}

	broker, err := nats.Connect(nats.Options{
		URL: cfg.NATS.URL, User: cfg.NATS.User, Password: cfg.NATS.Password, MaxAckPending: cfg.NATS.MaxAckPending,
		AckWait: cfg.NATS.AckWait, MaxBytes: cfg.NATS.MaxBytes, Name: instance,
	}, log)
	if err != nil {
		return err
	}
	defer broker.Close()
	mon := health.New(2*time.Minute, map[string]health.Check{"database": store.Ping, "broker": broker.Check})
	if err := health.Serve(ctx, cfg.HealthAddr, mon.Handler(), log); err != nil {
		return err
	}
	if role == config.RolePublisher {
		(&publisher.Publisher{
			Outbox: store, Broker: broker, Metrics: metrics, Log: log, BatchSize: cfg.Publisher.BatchSize,
			PollInterval: cfg.Publisher.PollInterval, Lease: cfg.Publisher.Lease, Beat: mon.Beat,
		}).Run(ctx)
		return nil
	}
	keyring, err := crypto.NewKeyring(cfg.Webhooks.MasterKeys, cfg.Webhooks.ActiveMasterKey)
	if err != nil {
		return err
	}
	(&worker.Worker{
		ID: instance, Store: store, Secrets: keyring, Broker: broker, Policy: cfg.Webhooks.Retry, Metrics: metrics, Log: log,
		Sender: httpout.New(httpout.Options{
			Policy: cfg.Webhooks.Targets, Timeout: cfg.Worker.HTTPTimeout, ConnectTimeout: cfg.Worker.ConnectTimeout, MaxResponseBytes: cfg.Worker.MaxResponseBytes,
		}),
		Concurrency: cfg.Worker.Concurrency, EndpointConcurrency: cfg.Worker.EndpointConcurrency, Lease: cfg.Worker.Lease,
		DrainTimeout: cfg.Worker.HTTPTimeout + 10*time.Second, Beat: mon.Beat,
	}).Run(ctx)
	return nil
}

func serveAPI(ctx context.Context, cfg config.Config, store *postgres.Store, metrics *telemetry.Metrics, log *slog.Logger) error {
	keyring, err := crypto.NewKeyring(cfg.Webhooks.MasterKeys, cfg.Webhooks.ActiveMasterKey)
	if err != nil {
		return err
	}
	now := clock.System{}.Now
	access := application.Access{Store: store}
	handler := transport.New(transport.Deps{
		Auth: commands.Auth{Store: store, Hasher: crypto.NewHasher(4), Now: now, SessionTTL: cfg.API.SessionTTL, IdleTTL: cfg.API.SessionIdleTTL},
		Management: commands.Management{
			Store: store, Access: access, Sealer: keyring, Targets: cfg.Webhooks.Targets, Now: now, RotationOverlap: cfg.API.RotationOverlap,
		},
		Events: commands.Events{
			Store: store, Access: access, IdempotencyTTL: cfg.API.IdempotencyTTL, MaxAttempts: cfg.Webhooks.MaxAttempts, Traceparent: telemetry.Traceparent,
		},
		Queries: queries.Queries{Store: store, Access: access},
		Ready:   store.Ping, Metrics: metrics, Log: log,
		AllowedOrigins: cfg.API.AllowedOrigins, TrustedProxies: cfg.API.TrustedProxies, CookieSecure: cfg.API.CookieSecure,
		MaxBodyBytes: cfg.API.MaxBodyBytes, RequestTimeout: 10 * time.Second,
		RateLimit: transport.RateLimit{PerSecond: cfg.API.RequestsPerSecond, Burst: cfg.API.RequestBurst},
	})
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.API.Addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	log.Info("listening", "addr", ln.Addr().String())
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// runHealthcheck lets the shell-less container image probe itself.
func runHealthcheck(ctx context.Context, args []string) error {
	url := "http://127.0.0.1:8081/health/ready"
	if len(args) > 0 {
		url = args[0]
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil) //nolint:gosec // the operator chooses the address
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // see above
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: status %d", resp.StatusCode)
	}
	return nil
}
