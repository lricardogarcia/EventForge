//go:build integration

// Package integration exercises the real API, publisher, worker and scheduler
// against real PostgreSQL and NATS servers. Each test owns a database and a
// stream, so tests run in parallel without sharing state.
//
// Required: TEST_DATABASE_URL (a role that may create databases), TEST_NATS_URL.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/adapters/crypto"
	"github.com/lricardogarcia/EventForge/internal/adapters/httpout"
	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/application/commands"
	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
	"github.com/lricardogarcia/EventForge/internal/jobs/publisher"
	"github.com/lricardogarcia/EventForge/internal/jobs/scheduler"
	"github.com/lricardogarcia/EventForge/internal/jobs/worker"
	transport "github.com/lricardogarcia/EventForge/internal/transport/http"
)

const (
	origin   = "http://localhost:4810"
	password = "integration-test-passphrase"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		panic(name + " is required; see docs/testing.md")
	}
	return v
}

func withDatabase(name string) string {
	u := must(url.Parse(requireEnv("TEST_DATABASE_URL")))
	u.Path = "/" + name
	return u.String()
}

func adminExec(sql string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := must(pgx.Connect(ctx, requireEnv("TEST_DATABASE_URL")))
	defer func() { _ = c.Close(ctx) }()
	must(c.Exec(ctx, sql))
}

// template is migrated once and cloned for every test.
var template = sync.OnceValue(func() string {
	name := "ef_template_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	adminExec("CREATE DATABASE " + name)
	m := must(postgres.NewMigrator(withDatabase(name)))
	must(m.Up(context.Background()))
	if err := m.Close(); err != nil {
		panic(err)
	}
	templateCreated = name
	return name
})

var (
	templateCreated string
	cloneMu         sync.Mutex // PostgreSQL clones a template one at a time
	passwordHash    = sync.OnceValue(func() string {
		return must(crypto.NewHasher(1).Hash(context.Background(), password))
	})
)

func dropTemplate() {
	if templateCreated != "" {
		adminExec("DROP DATABASE IF EXISTS " + templateCreated + " WITH (FORCE)")
	}
}

type options struct {
	policy      deliveries.RetryPolicy
	lease       time.Duration
	timeout     time.Duration
	maxAttempts int
	rate        transport.RateLimit
	trusted     []netip.Prefix
	secure      bool
	overlap     time.Duration
	idemTTL     time.Duration
	stale       time.Duration
	endpointCap int
}

type env struct {
	testing.TB
	opts     options
	dbURL    string
	store    *postgres.Store
	keyring  *crypto.Keyring
	metrics  *telemetry.Metrics
	log      *slog.Logger
	logs     *syncBuffer
	handler  http.Handler
	apiURL   string
	receiver *receiver
	broker   *nats.Broker
	brokerO  nats.Options
	owner    *client
	orgID    uuid.UUID
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func newEnv(t testing.TB, configure ...func(*options)) *env {
	t.Helper()
	ctx := context.Background()
	o := options{
		policy: deliveries.RetryPolicy{MinDelay: 10 * time.Millisecond, BaseDelay: 20 * time.Millisecond, MaxDelay: 100 * time.Millisecond, MaxRetryAfter: 1500 * time.Millisecond},
		lease:  30 * time.Second, timeout: 5 * time.Second, maxAttempts: 4, rate: transport.RateLimit{PerSecond: 10000, Burst: 10000},
		overlap: time.Hour, idemTTL: time.Hour, stale: time.Hour,
	}
	for _, f := range configure {
		f(&o)
	}

	tpl, db := template(), "ef_test_"+strings.ReplaceAll(uuid.NewString(), "-", "")
	cloneMu.Lock()
	adminExec("CREATE DATABASE " + db + " TEMPLATE " + tpl)
	cloneMu.Unlock()
	t.Cleanup(func() { adminExec("DROP DATABASE IF EXISTS " + db + " WITH (FORCE)") })

	e := &env{TB: t, opts: o, dbURL: withDatabase(db), logs: &syncBuffer{}}
	e.log = slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.brokerO = nats.Options{
		URL: requireEnv("TEST_NATS_URL"), Stream: "T_" + db, Subject: "t." + db, Consumer: "workers",
		MaxAckPending: 1000, AckWait: o.lease + 10*time.Second, MaxBytes: 16 << 20, Name: db,
	}
	e.store = must(postgres.Open(ctx, e.dbURL, 10, e.brokerO.Subject))
	t.Cleanup(e.store.Close)
	e.keyring = must(crypto.NewKeyring(map[int][]byte{1: bytes.Repeat([]byte{7}, 32)}, 1))
	e.metrics = must(telemetry.NewMetrics())
	e.receiver = newReceiver(t)
	e.broker = must(nats.Connect(e.brokerO, e.log))
	t.Cleanup(e.broker.Close)
	t.Cleanup(e.deleteStream)

	access := application.Access{Store: e.store}
	e.handler = transport.New(transport.Deps{
		Auth:       commands.Auth{Store: e.store, Hasher: crypto.NewHasher(4), Now: time.Now, SessionTTL: time.Hour, IdleTTL: 30 * time.Minute},
		Management: commands.Management{Store: e.store, Access: access, Sealer: e.keyring, Targets: e.targets(), Now: time.Now, RotationOverlap: o.overlap},
		Events:     commands.Events{Store: e.store, Access: access, IdempotencyTTL: o.idemTTL, MaxAttempts: o.maxAttempts, Traceparent: telemetry.Traceparent},
		Queries:    queries.Queries{Store: e.store, Access: access},
		Ready:      e.store.Ping, Metrics: e.metrics, Log: e.log,
		AllowedOrigins: []string{origin}, TrustedProxies: o.trusted, CookieSecure: o.secure,
		MaxBodyBytes: 256 << 10, RequestTimeout: 10 * time.Second, RateLimit: o.rate,
	})
	srv := httptest.NewServer(e.handler)
	t.Cleanup(srv.Close)
	e.apiURL = srv.URL

	org := organizations.Organization{ID: must(uuid.NewV7()), Name: "Acme"}
	must(e.store.Bootstrap(ctx, "owner@example.com", passwordHash(), org))
	e.orgID = org.ID
	e.owner = e.login("owner@example.com")
	return e
}

func (e *env) targets() webhooks.TargetPolicy {
	return webhooks.TargetPolicy{AllowedPorts: []int{443}, DevAllowlist: []string{"receiver:8090"}}
}

func (e *env) deleteStream() {
	b, err := nats.Connect(e.brokerO, e.log)
	if err != nil {
		return
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e.eventually("broker connection", func() bool { return b.Check(ctx) == nil })
	_ = b.DeleteStream(ctx)
}

// sql runs a statement, returning its first column as text.
func (e *env) sql(q string, args ...any) string {
	e.Helper()
	rows, err := e.store.Pool().Query(context.Background(), q, args...)
	if err != nil {
		e.Fatalf("%s: %v", q, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		v, err := r.Values()
		if err != nil || len(v) == 0 {
			return "", err
		}
		return fmt.Sprint(v[0]), nil
	})
	if err != nil {
		e.Fatalf("%s: %v", q, err)
	}
	return strings.Join(out, ",")
}

// sqlError runs a statement that the database must refuse.
func (e *env) sqlError(q string, args ...any) error {
	_, err := e.store.Pool().Exec(context.Background(), q, args...)
	return err
}

func (e *env) eventually(what string, ok func() bool) {
	e.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			e.Fatalf("timed out waiting for %s\n%s", what, e.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---- Pipeline processes

func (e *env) newPublisher() *publisher.Publisher {
	return &publisher.Publisher{Outbox: e.store, Broker: e.broker, Metrics: e.metrics, Log: e.log, BatchSize: 50, PollInterval: 10 * time.Millisecond, Lease: 2 * time.Second, Beat: func() {}}
}

func (e *env) newScheduler() *scheduler.Scheduler {
	return &scheduler.Scheduler{
		Store: e.store, Policy: e.opts.policy, Metrics: e.metrics, Log: e.log, BatchSize: 50, PollInterval: 10 * time.Millisecond,
		QueuedStaleAfter: e.opts.stale, CleanupInterval: time.Hour, Retention: postgres.Retention{Outbox: time.Hour, Sessions: time.Hour, Throttles: time.Hour}, Beat: func() {},
		Random: func() float64 { return 0.5 },
	}
}

func (e *env) newWorker() *worker.Worker {
	return &worker.Worker{
		ID: "w-" + uuid.NewString()[:8], Store: e.store, Secrets: e.keyring, Broker: e.broker, Policy: e.opts.policy, Metrics: e.metrics, Log: e.log,
		Sender: httpout.New(httpout.Options{
			Policy: e.targets(), Timeout: e.opts.timeout, ConnectTimeout: 2 * time.Second, MaxResponseBytes: 4096,
			Resolver: staticResolver{}, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, e.receiver.addr)
			},
		}),
		Concurrency: 16, EndpointConcurrency: e.opts.endpointCap, Lease: e.opts.lease, DrainTimeout: 5 * time.Second, Beat: func() {},
		Now: time.Now, Random: func() float64 { return 0.5 },
	}
}

type staticResolver struct{}

func (staticResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

// start runs processes until the test ends or the returned function is called.
func (e *env) start(run ...func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, f := range run {
		wg.Go(func() { f(ctx) })
	}
	stop = sync.OnceFunc(func() { cancel(); wg.Wait() })
	e.Cleanup(stop)
	return stop
}

// pipeline starts one replica of every background process.
func (e *env) pipeline() func() {
	return e.start(e.newPublisher().Run, e.newWorker().Run, e.newScheduler().Run)
}

// ---- Receiver

type received struct {
	Path   string
	Header http.Header
	Body   []byte
}

type answer struct {
	status int
	header map[string]string
	wait   time.Duration
}

// receiver plays scripted answers per path; the last answer repeats.
type receiver struct {
	addr     string
	mu       sync.Mutex
	scripts  map[string][]answer
	requests []received
	active   map[string]int
	overlaps int
}

func newReceiver(t testing.TB) *receiver {
	r := &receiver{scripts: map[string][]answer{}, active: map[string]int{}}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	r.addr = srv.Listener.Addr().String()
	return r
}

func (r *receiver) script(path string, a ...answer) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scripts[path] = a
	return "http://receiver:8090" + path
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	id := req.Header.Get(webhooks.HeaderDeliveryID)
	r.mu.Lock()
	r.requests = append(r.requests, received{req.URL.Path, req.Header.Clone(), body})
	if r.active[id]++; r.active[id] > 1 {
		r.overlaps++
	}
	a := answer{status: 200}
	if s := r.scripts[req.URL.Path]; len(s) > 0 {
		a = s[0]
		if len(s) > 1 {
			r.scripts[req.URL.Path] = s[1:]
		}
	}
	r.mu.Unlock()
	if a.wait > 0 {
		select {
		case <-time.After(a.wait):
		case <-req.Context().Done():
		}
	}
	r.mu.Lock()
	r.active[id]--
	r.mu.Unlock()
	for k, v := range a.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(a.status)
}

func (r *receiver) got(path string) (out []received) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.requests {
		if path == "" || q.Path == path {
			out = append(out, q)
		}
	}
	return out
}

// ---- API client

type client struct {
	e      *env
	http   *http.Client
	token  string // bearer token; empty for a session
	origin string
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (r response) json(v any) {
	if err := json.Unmarshal(r.body, v); err != nil {
		panic(fmt.Sprintf("%v: %s", err, r.body))
	}
}

func (r response) str(path string) string {
	var v any
	r.json(&v)
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func (e *env) anonymous() *client {
	return &client{e: e, http: &http.Client{Jar: must(cookiejar.New(nil)), Timeout: 20 * time.Second}, origin: origin}
}

func (e *env) bearer(token string) *client {
	c := e.anonymous()
	c.token, c.origin = token, ""
	return c
}

// login opens a session. Tests that need throttling call the endpoint directly.
func (e *env) login(email string) *client {
	e.Helper()
	c := e.anonymous()
	c.want(200, "POST", "/auth/login", map[string]any{"email": email, "password": password})
	return c
}

// do sends a request, validating the answer against the OpenAPI document.
func (c *client) do(method, path string, body any, header ...string) response {
	c.e.Helper()
	var rd io.Reader
	if raw, ok := body.(string); ok {
		rd = strings.NewReader(raw)
	} else if body != nil {
		rd = bytes.NewReader(must(json.Marshal(body)))
	}
	full := path
	if !strings.HasPrefix(path, "/health") {
		full = "/api/v1" + path
	}
	req := must(http.NewRequestWithContext(context.Background(), method, c.e.apiURL+full, rd))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.e.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b := must(io.ReadAll(res.Body))
	spec().check(c.e, method, req.URL.Path, res.StatusCode, res.Header, b)
	return response{res.StatusCode, res.Header, b}
}

// want is do plus an expected status.
func (c *client) want(status int, method, path string, body any, header ...string) response {
	c.e.Helper()
	r := c.do(method, path, body, header...)
	if r.status != status {
		c.e.Fatalf("%s %s: got %d, want %d: %s", method, path, r.status, status, r.body)
	}
	return r
}

// member adds an account to an organization, as the CLI does, and signs it in.
func (e *env) member(orgID uuid.UUID, email string, role auth.Role) *client {
	e.Helper()
	must(e.store.AddMember(context.Background(), orgID, email, passwordHash(), role))
	return e.login(email)
}

// project is a project with one write key.
type project struct {
	e      *env
	id     string
	path   string
	keyID  string
	ingest *client
}

func (e *env) project(name string) *project {
	e.Helper()
	p := &project{e: e, id: e.owner.want(201, "POST", "/organizations/"+e.orgID.String()+"/projects", map[string]any{"name": name}).str("id")}
	p.path = "/projects/" + p.id
	k := e.owner.want(201, "POST", p.path+"/api-keys", map[string]any{"name": "writer", "scopes": []string{"events:write"}})
	p.keyID, p.ingest = k.str("api_key.id"), e.bearer(k.str("token"))
	return p
}

// endpoint registers a scripted receiver path and returns its ID and secret.
func (p *project) endpoint(path string, a ...answer) (id, secret string) {
	p.e.Helper()
	r := p.e.owner.want(201, "POST", p.path+"/endpoints", map[string]any{"name": "receiver " + path, "url": p.e.receiver.script(path, a...)})
	return r.str("endpoint.id"), r.str("signing_secret")
}

func (p *project) send(key string, payload any) response {
	p.e.Helper()
	return p.ingest.do("POST", p.path+"/events", map[string]any{"type": "order.created", "payload": payload}, "Idempotency-Key", key)
}

// accept ingests one event and returns its first delivery's ID.
func (p *project) accept(payload any) (eventID, deliveryID string) {
	p.e.Helper()
	r := p.send(uuid.NewString(), payload)
	if r.status != 202 {
		p.e.Fatalf("got %d: %s", r.status, r.body)
	}
	eventID = r.str("event_id")
	return eventID, p.e.sql("SELECT id::text FROM deliveries WHERE event_id = $1 ORDER BY id LIMIT 1", eventID)
}

type delivery struct {
	ID                 string     `json:"id"`
	Status             string     `json:"status"`
	AttemptCount       int        `json:"attempt_count"`
	LastErrorClass     *string    `json:"last_error_class"`
	LastHTTPStatus     *int       `json:"last_http_status"`
	ReplayOfDeliveryID *string    `json:"replay_of_delivery_id"`
	ReplayDeliveryIDs  []string   `json:"replay_delivery_ids"`
	CompletedAt        *time.Time `json:"completed_at"`
	Attempts           []struct {
		Number       int        `json:"number"`
		Status       string     `json:"status"`
		HTTPStatus   *int       `json:"http_status"`
		ErrorClass   *string    `json:"error_class"`
		RetryAfterMS *int64     `json:"retry_after_ms"`
		StartedAt    time.Time  `json:"started_at"`
		FinishedAt   *time.Time `json:"finished_at"`
	} `json:"attempts"`
}

func (p *project) delivery(id string) (d delivery) {
	p.e.Helper()
	p.e.owner.want(200, "GET", p.path+"/deliveries/"+id, nil).json(&d)
	return d
}

// settled waits for a terminal state.
func (p *project) settled(id string) delivery {
	p.e.Helper()
	p.e.eventually("delivery "+id+" to settle", func() bool {
		return p.e.sql("SELECT completed_at IS NOT NULL FROM deliveries WHERE id = $1", id) == "true"
	})
	return p.delivery(id)
}
