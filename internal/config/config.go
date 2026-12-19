// Package config loads and validates process configuration from the
// environment. Every variable also accepts a NAME_FILE form pointing at a file,
// which is how Docker and Kubernetes secrets are mounted. Validation errors name
// the offending variable but never echo a secret value.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// Role is the process role being started.
type Role string

// Process roles.
const (
	RoleAPI       Role = "api"
	RolePublisher Role = "publisher"
	RoleWorker    Role = "worker"
	RoleScheduler Role = "scheduler"
	RoleCLI       Role = "cli" // migrate, bootstrap, member
)

// Config is the fully validated configuration.
type Config struct {
	Role         Role
	Production   bool
	LogLevel     slog.Level
	OTLPEndpoint string
	HealthAddr   string
	DatabaseURL  string
	DBMaxConns   int

	NATS      NATS
	API       API
	Webhooks  Webhooks
	Publisher Publisher
	Worker    Worker
	Scheduler Scheduler
}

// NATS holds broker settings.
type NATS struct {
	URL           string
	User          string
	Password      string
	MaxAckPending int
	AckWait       time.Duration
	MaxBytes      int64
}

// API holds HTTP server settings.
type API struct {
	Addr              string
	CookieSecure      bool
	AllowedOrigins    []string
	TrustedProxies    []netip.Prefix
	SessionTTL        time.Duration
	SessionIdleTTL    time.Duration
	MaxBodyBytes      int64
	RequestsPerSecond int // per API key
	RequestBurst      int
	IdempotencyTTL    time.Duration
	RotationOverlap   time.Duration
}

// Webhooks holds delivery settings shared by the API, worker and scheduler.
type Webhooks struct {
	MasterKeys      map[int][]byte
	ActiveMasterKey int
	Targets         webhooks.TargetPolicy
	MaxAttempts     int
	Retry           deliveries.RetryPolicy
}

// Publisher holds outbox publisher settings.
type Publisher struct {
	BatchSize    int
	PollInterval time.Duration
	Lease        time.Duration
}

// Worker holds delivery worker settings.
type Worker struct {
	Concurrency         int
	EndpointConcurrency int // 0 disables the per-endpoint cap
	Lease               time.Duration
	HTTPTimeout         time.Duration
	ConnectTimeout      time.Duration
	MaxResponseBytes    int64
}

// Scheduler holds reconciler settings.
type Scheduler struct {
	BatchSize          int
	PollInterval       time.Duration
	QueuedStaleAfter   time.Duration
	CleanupInterval    time.Duration
	OutboxRetention    time.Duration
	SessionRetention   time.Duration
	LoginThrottleReset time.Duration
}

// Load reads the configuration for one role.
func Load(role Role, getenv func(string) string) (Config, error) {
	l := &loader{getenv: getenv}
	c := Config{
		Role:         role,
		OTLPEndpoint: l.str("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
		HealthAddr:   l.str("HEALTH_ADDR", ":8081"),
		DatabaseURL:  l.required("DATABASE_URL"),
		DBMaxConns:   l.integer("DB_MAX_CONNS", 20, 2, 500),
	}
	switch env := l.required("APP_ENV"); env {
	case "production":
		c.Production = true
	case "development", "":
	default:
		l.fail("APP_ENV", "must be development or production")
	}
	if err := c.LogLevel.UnmarshalText([]byte(l.str("LOG_LEVEL", "info"))); err != nil {
		l.fail("LOG_LEVEL", "must be debug, info, warn or error")
	}

	if role == RolePublisher || role == RoleWorker {
		c.NATS = NATS{
			URL:           l.required("NATS_URL"),
			User:          l.str("NATS_USER", ""),
			Password:      l.str("NATS_PASSWORD", ""),
			MaxAckPending: l.integer("NATS_MAX_ACK_PENDING", 1000, 1, 100000),
			AckWait:       l.duration("NATS_ACK_WAIT", 90*time.Second),
			MaxBytes:      int64(l.integer("NATS_STREAM_MAX_BYTES", 1<<30, 1<<20, 1<<40)),
		}
	}
	if role == RoleAPI {
		c.API = l.api(c.Production)
	}
	if role != RolePublisher && role != RoleCLI {
		c.Webhooks = l.webhooks(role, c.Production)
	}
	c.Publisher = Publisher{
		BatchSize: l.integer("PUBLISHER_BATCH_SIZE", 200, 1, 1000),
		// Shorter intervals lower latency at low rates, but spread out commits and
		// saturate the disk sooner. docs/benchmarks.md has the measurements.
		PollInterval: l.duration("PUBLISHER_POLL_INTERVAL", 100*time.Millisecond),
		Lease:        l.duration("PUBLISHER_LEASE", 30*time.Second),
	}
	c.Worker = Worker{
		Concurrency:         l.integer("WORKER_CONCURRENCY", 32, 1, 1000),
		EndpointConcurrency: l.integer("WORKER_ENDPOINT_CONCURRENCY", 16, 0, 1000),
		Lease:               l.duration("WORKER_LEASE", 60*time.Second),
		HTTPTimeout:         l.duration("WORKER_HTTP_TIMEOUT", 10*time.Second),
		ConnectTimeout:      l.duration("WORKER_CONNECT_TIMEOUT", 5*time.Second),
		MaxResponseBytes:    int64(l.integer("WORKER_MAX_RESPONSE_BYTES", 64<<10, 0, 10<<20)),
	}
	c.Scheduler = Scheduler{
		BatchSize:          l.integer("SCHEDULER_BATCH_SIZE", 200, 1, 1000),
		PollInterval:       l.duration("SCHEDULER_POLL_INTERVAL", 500*time.Millisecond),
		QueuedStaleAfter:   l.duration("SCHEDULER_QUEUED_STALE_AFTER", 5*time.Minute),
		CleanupInterval:    l.duration("SCHEDULER_CLEANUP_INTERVAL", 10*time.Minute),
		OutboxRetention:    l.duration("OUTBOX_RETENTION", 72*time.Hour),
		SessionRetention:   l.duration("SESSION_RETENTION", 7*24*time.Hour),
		LoginThrottleReset: 24 * time.Hour,
	}
	if role == RoleWorker {
		// A lease must outlive the slowest possible request plus the time
		// spent persisting its outcome, or healthy work would be reclaimed.
		if c.Worker.Lease < c.Worker.HTTPTimeout+10*time.Second {
			l.fail("WORKER_LEASE", "must exceed WORKER_HTTP_TIMEOUT by at least 10s")
		}
		if c.NATS.AckWait < c.Worker.Lease {
			l.fail("NATS_ACK_WAIT", "must not be shorter than WORKER_LEASE")
		}
	}
	return c, l.err()
}

func (l *loader) api(production bool) API {
	a := API{
		Addr:              l.str("HTTP_ADDR", ":4811"),
		CookieSecure:      l.boolean("COOKIE_SECURE", production),
		SessionTTL:        l.duration("SESSION_TTL", 12*time.Hour),
		SessionIdleTTL:    l.duration("SESSION_IDLE_TTL", 2*time.Hour),
		MaxBodyBytes:      int64(l.integer("MAX_BODY_BYTES", 256<<10, 1<<10, 4<<20)),
		RequestsPerSecond: l.integer("API_RATE_LIMIT_RPS", 500, 1, 1000000),
		RequestBurst:      l.integer("API_RATE_LIMIT_BURST", 1000, 1, 1000000),
		IdempotencyTTL:    l.duration("IDEMPOTENCY_TTL", 24*time.Hour),
		RotationOverlap:   l.duration("SECRET_ROTATION_OVERLAP", 24*time.Hour),
	}
	for _, o := range l.list("ALLOWED_ORIGINS", "") {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
			l.fail("ALLOWED_ORIGINS", "must be a comma separated list of scheme://host[:port]")
			continue
		}
		if production && u.Scheme != "https" {
			l.fail("ALLOWED_ORIGINS", "must use https in production")
		}
		a.AllowedOrigins = append(a.AllowedOrigins, o)
	}
	if len(a.AllowedOrigins) == 0 {
		l.fail("ALLOWED_ORIGINS", "is required")
	}
	if production && !a.CookieSecure {
		l.fail("COOKIE_SECURE", "must not be disabled in production")
	}
	for _, s := range l.list("TRUSTED_PROXY_CIDRS", "") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			l.fail("TRUSTED_PROXY_CIDRS", "must be a comma separated list of CIDR prefixes")
			continue
		}
		a.TrustedProxies = append(a.TrustedProxies, p)
	}
	return a
}

func (l *loader) webhooks(role Role, production bool) Webhooks {
	w := Webhooks{
		MaxAttempts: l.integer("DELIVERY_MAX_ATTEMPTS", 8, 1, 20),
		Retry: deliveries.RetryPolicy{
			MinDelay:      l.duration("RETRY_MIN_DELAY", time.Second),
			BaseDelay:     l.duration("RETRY_BASE_DELAY", 5*time.Second),
			MaxDelay:      l.duration("RETRY_MAX_DELAY", 15*time.Minute),
			MaxRetryAfter: l.duration("RETRY_AFTER_MAX", time.Hour),
			MaxAge:        l.durationOrZero("DELIVERY_MAX_AGE", 72*time.Hour),
		},
	}
	if err := w.Retry.Validate(); err != nil {
		l.fail("RETRY_*", err.Error())
	}
	if role == RoleScheduler { // needs the retry policy only
		return w
	}
	for _, s := range l.list("WEBHOOK_ALLOWED_PORTS", "443,8443") {
		p, err := strconv.Atoi(s)
		if err != nil || p < 1 || p > 65535 {
			l.fail("WEBHOOK_ALLOWED_PORTS", "must be a comma separated list of ports")
			continue
		}
		w.Targets.AllowedPorts = append(w.Targets.AllowedPorts, p)
	}
	for _, hp := range l.list("DEV_WEBHOOK_ALLOWLIST", "") {
		host, port, ok := strings.Cut(hp, ":")
		n, err := strconv.Atoi(port)
		_, ipErr := netip.ParseAddr(host)
		switch {
		case production:
			l.fail("DEV_WEBHOOK_ALLOWLIST", "must not be set unless APP_ENV=development")
		case !ok || host == "" || err != nil || n < 1 || n > 65535 || strings.ContainsAny(host, "*/@") || ipErr == nil:
			l.fail("DEV_WEBHOOK_ALLOWLIST", "must contain exact name:port pairs; wildcards and IP addresses are refused")
		default:
			w.Targets.DevAllowlist = append(w.Targets.DevAllowlist, strings.ToLower(hp))
		}
	}
	w.MasterKeys = make(map[int][]byte)
	for _, item := range strings.Split(l.required("EVENTFORGE_MASTER_KEYS"), ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		v, enc, _ := strings.Cut(item, ":")
		version, err := strconv.Atoi(v)
		key, decErr := base64.StdEncoding.DecodeString(enc)
		if err != nil || version < 1 || decErr != nil || len(key) != 32 {
			l.fail("EVENTFORGE_MASTER_KEYS", "must be a comma separated list of <version>:<base64 of 32 bytes>")
			continue
		}
		if _, dup := w.MasterKeys[version]; dup {
			l.fail("EVENTFORGE_MASTER_KEYS", "contains a duplicate version")
		}
		w.MasterKeys[version] = key
		w.ActiveMasterKey = max(w.ActiveMasterKey, version)
	}
	return w
}

type loader struct {
	getenv func(string) string
	errs   []error
}

func (l *loader) fail(name, msg string) { l.errs = append(l.errs, fmt.Errorf("%s %s", name, msg)) }

func (l *loader) err() error {
	if len(l.errs) == 0 {
		return nil
	}
	return fmt.Errorf("invalid configuration: %w", errors.Join(l.errs...))
}

func (l *loader) str(name, def string) string {
	if v := strings.TrimSpace(l.getenv(name)); v != "" {
		return v
	}
	if path := l.getenv(name + "_FILE"); path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // operator-supplied path
		if err != nil {
			l.fail(name+"_FILE", "cannot be read")
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return def
}

func (l *loader) required(name string) string {
	v := l.str(name, "")
	if v == "" {
		l.fail(name, "is required")
	} else if strings.Contains(v, "CHANGE_ME") {
		l.fail(name, "still contains the CHANGE_ME placeholder; run the setup script")
	}
	return v
}

func (l *loader) list(name, def string) []string {
	var out []string
	for s := range strings.SplitSeq(l.str(name, def), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (l *loader) integer(name string, def, lo, hi int) int {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		l.fail(name, fmt.Sprintf("must be an integer between %d and %d", lo, hi))
	}
	return n
}

func (l *loader) boolean(name string, def bool) bool {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail(name, "must be true or false")
	}
	return b
}

func (l *loader) duration(name string, def time.Duration) time.Duration {
	d := l.durationOrZero(name, def)
	if d <= 0 {
		l.fail(name, "must be a positive duration such as 30s")
	}
	return d
}

func (l *loader) durationOrZero(name string, def time.Duration) time.Duration {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		l.fail(name, "must be a duration such as 30s")
		return def
	}
	return d
}
