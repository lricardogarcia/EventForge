//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/adapters/crypto"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	transport "github.com/lricardogarcia/EventForge/internal/transport/http"
)

func TestConcurrentIngestionWithOneKeyCreatesOneEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Idempotency")
	p.endpoint("/a")
	p.endpoint("/b")
	var (
		mu     sync.Mutex
		events = map[string]int{}
		fresh  int
		wg     sync.WaitGroup
	)
	for range 40 {
		wg.Go(func() {
			r := p.send("same-key", M{"a": 1, "b": []int{1, 2}})
			mu.Lock()
			defer mu.Unlock()
			if r.status != 202 || r.str("delivery_count") != "2" {
				t.Errorf("got %d %s", r.status, r.body)
			}
			events[r.str("event_id")]++
			if r.str("duplicate") == "false" {
				fresh++
			}
		})
	}
	wg.Wait()
	if len(events) != 1 || fresh != 1 {
		t.Fatalf("got %d events, %d reported as new", len(events), fresh)
	}
	if got := e.sql("SELECT (SELECT count(*) FROM events) || '/' || (SELECT count(*) FROM deliveries) || '/' || (SELECT count(*) FROM outbox_messages)"); got != "1/2/2" {
		t.Fatalf("got %s", got)
	}
}

func TestIdempotencyKeySemantics(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p, other := e.project("One"), e.project("Two")
	event := p.path + "/events"
	first := p.send("k", M{"a": 1})
	// Formatting is not content.
	same := p.ingest.want(202, "POST", event, "{\"payload\": {\n \"a\":1 }, \"type\":\"order.created\"}", "Idempotency-Key", "k")
	if same.str("event_id") != first.str("event_id") || same.str("received_at") != first.str("received_at") || same.str("duplicate") != "true" {
		t.Fatalf("got %s", same.body)
	}
	if r := p.send("k", M{"a": 2}); r.status != 409 || r.str("error.code") != "idempotency_conflict" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	if r := other.send("k", M{"a": 2}); r.status != 202 || r.str("duplicate") != "false" {
		t.Fatalf("keys must be scoped to a project: %s", r.body)
	}
	e.sql("UPDATE idempotency_records SET expires_at = now() - interval '1 second' WHERE project_id = $1", p.id)
	if r := p.send("k", M{"a": 2}); r.status != 202 || r.str("event_id") == first.str("event_id") {
		t.Fatalf("an expired key must be reusable: %d %s", r.status, r.body)
	}
}

func TestIngestionValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Validation")
	path := p.path + "/events"
	good := `{"type":"a.b","payload":{}}`
	for name, tc := range map[string]struct {
		status int
		body   any
		header []string
	}{
		"no key":           {400, good, nil},
		"bad key":          {422, good, []string{"Idempotency-Key", "tab\there"}},
		"long key":         {422, good, []string{"Idempotency-Key", strings.Repeat("k", 256)}},
		"truncated":        {400, `{"type":`, []string{"Idempotency-Key", "k"}},
		"trailing data":    {400, good + good, []string{"Idempotency-Key", "k"}},
		"unknown field":    {400, `{"type":"a","payload":{},"organization_id":"x"}`, []string{"Idempotency-Key", "k"}},
		"wrong type":       {400, `{"type":1,"payload":{}}`, []string{"Idempotency-Key", "k"}},
		"content type":     {400, good, []string{"Idempotency-Key", "k", "Content-Type", "text/plain"}},
		"array payload":    {422, `{"type":"a","payload":[]}`, []string{"Idempotency-Key", "k"}},
		"missing payload":  {422, `{"type":"a"}`, []string{"Idempotency-Key", "k"}},
		"bad event type":   {422, `{"type":"a b","payload":{}}`, []string{"Idempotency-Key", "k"}},
		"NUL":              {422, `{"type":"a","payload":{"x":"\u0000"}}`, []string{"Idempotency-Key", "k"}},
		"lone surrogate":   {422, `{"type":"a","payload":{"n":1e999999}}`, []string{"Idempotency-Key", "k"}},
		"too large":        {413, M{"type": "a", "payload": M{"x": strings.Repeat("a", 257<<10)}}, []string{"Idempotency-Key", "k"}},
		"deeply nested":    {422, `{"type":"a","payload":` + strings.Repeat(`{"a":`, 80) + `1` + strings.Repeat("}", 80) + `}`, []string{"Idempotency-Key", "k"}},
		"optional fields":  {202, `{"type":"a","payload":{},"external_id":"x","occurred_at":"2026-01-02T03:04:05+02:00"}`, []string{"Idempotency-Key", "ok"}},
		"unparseable time": {400, `{"type":"a","payload":{},"occurred_at":"yesterday"}`, []string{"Idempotency-Key", "k"}},
	} {
		t.Run(name, func(t *testing.T) {
			if r := p.ingest.do("POST", path, tc.body, tc.header...); r.status != tc.status {
				t.Fatalf("got %d, want %d: %.300s", r.status, tc.status, r.body)
			}
		})
	}
	if n := e.sql("SELECT count(*) FROM events"); n != "1" {
		t.Fatalf("rejected requests left %s events", n)
	}
	if got := e.sql("SELECT occurred_at = '2026-01-02T01:04:05Z' FROM events"); got != "true" {
		t.Fatal("occurred_at not stored in UTC")
	}
	e.owner.want(200, "PATCH", p.path, M{"status": "archived"})
	if r := p.send("z", M{}); r.status != 409 || r.str("error.code") != "project_archived" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestTenantIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Victim")
	ep, _ := p.endpoint("/bad", answer{status: 400})
	stop := e.pipeline()
	event, del := p.accept(M{"secret": "tenant data"})
	p.settled(del)
	stop()

	// The attacker owns another organization in the same installation.
	var evil organizations.Organization
	evil.ID = must(uuid.NewV7())
	evil.Name = "Evil"
	ownerID := uuid.MustParse(e.sql("SELECT id::text FROM users LIMIT 1"))
	must(e.store.CreateOrganization(ctx, evil, ownerID, organizations.AuditEntry{OrganizationID: evil.ID, ActorType: "cli", Action: "test", ResourceType: "organization"}))
	attacker := e.member(evil.ID, "attacker@example.com", auth.RoleOwner)
	evilProject := attacker.want(201, "POST", "/organizations/"+evil.ID.String()+"/projects", M{"name": "Evil"}).str("id")
	evilKey := e.bearer(attacker.want(201, "POST", "/projects/"+evilProject+"/api-keys", M{"name": "k", "scopes": []string{"events:read", "events:write"}}).str("token"))

	org := "/organizations/" + e.orgID.String()
	type call struct {
		method, path string
		body         any
	}
	suffixes := []call{
		{"GET", "", nil}, {"PATCH", "", M{"name": "pwned"}}, {"GET", "/metrics", nil},
		{"GET", "/endpoints", nil}, {"POST", "/endpoints", M{"name": "x", "url": "https://hooks.example-shop.com"}},
		{"GET", "/endpoints/" + ep, nil}, {"PATCH", "/endpoints/" + ep, M{"url": "https://evil.example-shop.com"}}, {"DELETE", "/endpoints/" + ep, nil}, {"POST", "/endpoints/" + ep + "/rotate-secret", nil},
		{"GET", "/api-keys", nil}, {"POST", "/api-keys", M{"name": "x", "scopes": []string{"events:read"}}}, {"POST", "/api-keys/" + p.keyID + "/revoke", nil},
		{"GET", "/events", nil}, {"GET", "/events/" + event, nil}, {"POST", "/events", M{"type": "a", "payload": M{}}},
		{"GET", "/deliveries", nil}, {"GET", "/deliveries/" + del, nil}, {"POST", "/deliveries/" + del + "/replay", nil},
	}
	var calls []call
	for _, s := range suffixes {
		calls = append(calls, call{s.method, p.path + s.path, s.body})
		// The second form hides the victim's identifier below an owned project.
		if strings.Count(s.path, "/") >= 2 {
			calls = append(calls, call{s.method, "/projects/" + evilProject + s.path, s.body})
		}
	}
	calls = append(calls, []call{
		{"PATCH", org, M{"name": "pwned"}}, {"GET", org + "/members", nil}, {"GET", org + "/projects", nil}, {"POST", org + "/projects", M{"name": "x"}}, {"GET", org + "/audit-logs", nil},
		{"PATCH", org + "/members/" + ownerID.String(), M{"role": "viewer"}}, {"DELETE", org + "/members/" + ownerID.String(), nil},
	}...)
	snapshot := func() string {
		return e.sql(`SELECT md5(string_agg(t, '|')) FROM (
			SELECT p::text t FROM projects p WHERE id = $1 UNION ALL SELECT w::text FROM webhook_endpoints w WHERE project_id = $1 UNION ALL
			SELECT id::text || coalesce(revoked_at::text, '') FROM api_keys WHERE project_id = $1 UNION ALL SELECT d::text FROM deliveries d WHERE project_id = $1 UNION ALL
			SELECT v::text FROM events v WHERE project_id = $1 UNION ALL SELECT m::text FROM memberships m WHERE organization_id = $2 ORDER BY 1) x`, p.id, e.orgID)
	}
	before := snapshot()
	for _, c := range calls {
		for who, cl := range map[string]*client{"owner of another organization": attacker, "key of another project": evilKey} {
			r := cl.do(c.method, c.path, c.body, "Idempotency-Key", "x")
			allowed := r.status == 404
			if who == "key of another project" { // keys are refused by scope on their own project
				allowed = allowed || (r.status == 403 && strings.HasPrefix(c.path, "/projects/"+evilProject))
			}
			if !allowed || bytes.Contains(r.body, []byte("tenant data")) {
				t.Errorf("%s: %s %s answered %d", who, c.method, c.path, r.status)
			}
		}
	}
	if snapshot() != before {
		t.Fatal("another tenant's data changed")
	}
	// Filters must not reach across projects either.
	if r := attacker.want(200, "GET", "/projects/"+evilProject+"/deliveries?event_id="+event, nil); r.str("data") != "[]" {
		t.Fatalf("got %s", r.body)
	}
	var orgs struct{ Data []struct{ ID string } }
	attacker.want(200, "GET", "/organizations", nil).json(&orgs)
	if len(orgs.Data) != 1 || orgs.Data[0].ID != evil.ID.String() {
		t.Fatalf("got %+v", orgs)
	}
	// The database refuses cross-tenant references even if the code did not.
	if err := e.sqlError(`INSERT INTO deliveries (organization_id, project_id, event_id, endpoint_id, max_attempts) VALUES ($1, $2, $3, $4, 1)`, evil.ID, evilProject, event, ep); err == nil {
		t.Fatal("the schema accepted a delivery across tenants")
	}
}

func TestRolesAndScopes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Roles")
	ep, _ := p.endpoint("/bad", answer{status: 400})
	e.pipeline()
	_, del := p.accept(M{})
	p.settled(del)
	viewer, admin := e.member(e.orgID, "viewer@example.com", auth.RoleViewer), e.member(e.orgID, "admin@example.com", auth.RoleAdmin)
	reader := e.bearer(e.owner.want(201, "POST", p.path+"/api-keys", M{"name": "reader", "scopes": []string{"events:read"}}).str("token"))
	org := "/organizations/" + e.orgID.String()

	for _, c := range []struct {
		method, path                         string
		body                                 any
		viewer, admin, readerKey, writingKey int
	}{
		{"GET", org + "/members", nil, 200, 200, 404, 404},
		{"GET", org + "/projects", nil, 200, 200, 404, 404},
		{"GET", org + "/audit-logs", nil, 403, 200, 404, 404},
		{"PATCH", org, M{"name": "Acme"}, 403, 403, 404, 404},
		{"POST", org + "/projects", M{"name": "New"}, 403, 201, 404, 404},
		{"GET", p.path, nil, 200, 200, 403, 403},
		{"PATCH", p.path, M{"name": "Roles"}, 403, 200, 403, 403},
		{"GET", p.path + "/metrics", nil, 200, 200, 403, 403},
		{"GET", p.path + "/endpoints", nil, 200, 200, 403, 403},
		{"GET", p.path + "/endpoints/" + ep, nil, 200, 200, 403, 403},
		{"POST", p.path + "/endpoints", M{"name": "x", "url": "https://hooks.example-shop.com"}, 403, 201, 403, 403},
		{"PATCH", p.path + "/endpoints/" + ep, M{"name": "x"}, 403, 200, 403, 403},
		{"POST", p.path + "/endpoints/" + ep + "/rotate-secret", nil, 403, 200, 403, 403},
		{"GET", p.path + "/api-keys", nil, 403, 200, 403, 403},
		{"POST", p.path + "/api-keys", M{"name": "x", "scopes": []string{"events:read"}}, 403, 201, 403, 403},
		{"GET", p.path + "/events", nil, 200, 200, 200, 403},
		{"GET", p.path + "/deliveries", nil, 200, 200, 200, 403},
		{"GET", p.path + "/deliveries/" + del, nil, 200, 200, 200, 403},
		{"POST", p.path + "/events", M{"type": "a", "payload": M{}}, 403, 403, 403, 202},
		{"POST", p.path + "/deliveries/" + del + "/replay", nil, 403, 202, 403, 403},
		{"DELETE", p.path + "/endpoints/" + ep, nil, 403, 204, 403, 403},
		{"GET", "/auth/me", nil, 200, 200, 403, 403},
	} {
		for _, who := range []struct {
			name string
			c    *client
			want int
		}{{"viewer", viewer, c.viewer}, {"read key", reader, c.readerKey}, {"write key", p.ingest, c.writingKey}, {"admin", admin, c.admin}, {"anonymous", e.anonymous(), 401}} {
			if r := who.c.do(c.method, c.path, c.body, "Idempotency-Key", strings.ReplaceAll("k-"+who.name, " ", "-")); r.status != who.want {
				t.Errorf("%s: %s %s got %d, want %d: %s", who.name, c.method, c.path, r.status, who.want, r.body)
			}
		}
	}
}

func TestMemberManagement(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.member(e.orgID, "admin@example.com", auth.RoleAdmin)
	org := "/organizations/" + e.orgID.String()
	id := func(email string) string { return e.sql("SELECT id::text FROM users WHERE email = $1", email) }
	admin.want(403, "PATCH", org+"/members/"+id("admin@example.com"), M{"role": "owner"}) // no self-promotion
	if r := e.owner.want(409, "PATCH", org+"/members/"+id("owner@example.com"), M{"role": "viewer"}); r.str("error.code") != "last_owner" {
		t.Errorf("got %s", r.body)
	}
	e.owner.want(409, "DELETE", org+"/members/"+id("owner@example.com"), nil)
	e.owner.want(422, "PATCH", org+"/members/"+id("admin@example.com"), M{"role": "root"})
	e.owner.want(204, "PATCH", org+"/members/"+id("admin@example.com"), M{"role": "viewer"})
	admin.want(403, "GET", org+"/audit-logs", nil) // effective immediately, on the live session
	e.owner.want(204, "DELETE", org+"/members/"+id("admin@example.com"), nil)
	admin.want(404, "GET", org+"/projects", nil)
	e.owner.want(404, "DELETE", org+"/members/"+id("admin@example.com"), nil)
	e.owner.want(204, "PATCH", org, M{"name": "Acme Renamed"})
	e.owner.want(201, "POST", "/organizations", M{"name": "Second"})
	admin.want(403, "POST", "/organizations", M{"name": "Not an owner"})
}

func TestAPIKeyLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Keys")
	if r := p.send("a", M{}); r.status != 202 {
		t.Fatal(r.status)
	}
	list := e.owner.want(200, "GET", p.path+"/api-keys", nil)
	if bytes.Contains(list.body, []byte(p.ingest.token)) || e.sql("SELECT count(*) FROM api_keys k WHERE k::text LIKE '%' || $1 || '%'", p.ingest.token[len(p.ingest.token)-43:]) != "0" {
		t.Fatal("the raw token is stored or listed")
	}
	revoked := e.owner.want(200, "POST", p.path+"/api-keys/"+p.keyID+"/revoke", nil)
	if r := p.send("b", M{}); r.status != 401 {
		t.Fatalf("revoked key accepted: %d", r.status)
	}
	if again := e.owner.want(200, "POST", p.path+"/api-keys/"+p.keyID+"/revoke", nil); again.str("revoked_at") != revoked.str("revoked_at") {
		t.Error("revoking twice changed the record")
	}
	e.owner.want(422, "POST", p.path+"/api-keys", M{"name": "x", "scopes": []string{"events:read"}, "expires_at": time.Now().Add(-time.Minute)})
	e.owner.want(422, "POST", p.path+"/api-keys", M{"name": "x", "scopes": []string{"admin"}})
	e.owner.want(422, "POST", p.path+"/api-keys", M{"name": "x", "scopes": []string{}})
	k := e.owner.want(201, "POST", p.path+"/api-keys", M{"name": "x", "scopes": []string{"events:write"}, "expires_at": time.Now().Add(time.Hour)})
	short := e.bearer(k.str("token"))
	short.want(202, "POST", p.path+"/events", M{"type": "a", "payload": M{}}, "Idempotency-Key", "c")
	e.sql("UPDATE api_keys SET expires_at = now() - interval '1 second' WHERE id = $1", k.str("api_key.id"))
	short.want(401, "POST", p.path+"/events", M{"type": "a", "payload": M{}}, "Idempotency-Key", "d")
	for _, bad := range []string{"nonsense", "ef_live_00000000_" + strings.Repeat("A", 43), p.ingest.token + "x"} {
		e.bearer(bad).want(401, "GET", p.path+"/events", nil)
	}
	// A bad bearer token is never downgraded to the session that came with it.
	e.owner.want(401, "GET", p.path+"/events", nil, "Authorization", "Bearer nonsense")
	e.owner.want(401, "GET", p.path+"/events", nil, "Authorization", "Basic b3duZXI6eA==")
}

func TestSessionSecurity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.anonymous()
	in := M{"email": "Owner@Example.com ", "password": password}
	c.want(401, "GET", "/auth/me", nil)
	for _, o := range []string{"", "null", "http://evil.example", "http://localhost:4810.evil.example"} {
		c.origin = o
		c.want(403, "POST", "/auth/login", in)
	}
	c.origin = origin
	res := c.want(200, "POST", "/auth/login", in)
	cookie := res.header.Get("Set-Cookie")
	if !strings.HasPrefix(cookie, "ef_session=") || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Lax") || !strings.Contains(cookie, "Path=/") {
		t.Errorf("got cookie attributes %q", cookie)
	}
	token := strings.TrimPrefix(strings.Split(cookie, ";")[0], "ef_session=")
	if bytes.Contains(res.body, []byte(token)) || e.sql("SELECT count(*) FROM sessions s WHERE s::text LIKE '%' || $1 || '%'", token) != "0" {
		t.Error("the session token leaked into the body or the database")
	}
	old := &client{e: e, http: &http.Client{}, origin: origin}
	withOld := []string{"Cookie", "ef_session=" + token}
	old.want(200, "GET", "/auth/me", nil, withOld...)
	// A cross-site form or script carries another Origin, or none.
	c.origin = "http://evil.example"
	c.want(403, "POST", "/organizations", M{"name": "csrf"})
	c.origin = ""
	c.want(403, "POST", "/organizations", M{"name": "csrf"})
	c.want(200, "GET", "/auth/me", nil)
	c.origin = origin
	// Signing in again replaces the presented session (no fixation).
	c.want(200, "POST", "/auth/login", in)
	old.want(401, "GET", "/auth/me", nil, withOld...)
	c.want(204, "POST", "/auth/logout", nil)
	c.want(401, "GET", "/auth/me", nil)

	c.want(200, "POST", "/auth/login", in)
	e.sql("UPDATE sessions SET last_used_at = now() - interval '31 minutes' WHERE revoked_at IS NULL")
	c.want(401, "GET", "/auth/me", nil)
	c.want(200, "POST", "/auth/login", in)
	e.sql("UPDATE sessions SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 second' WHERE revoked_at IS NULL")
	c.want(401, "GET", "/auth/me", nil)
	c.want(200, "POST", "/auth/login", in)
	if err := e.store.ResetPassword(context.Background(), "owner@example.com", must(crypto.NewHasher(1).Hash(context.Background(), "another long passphrase"))); err != nil {
		t.Fatal(err)
	}
	c.want(401, "GET", "/auth/me", nil)
	c.want(401, "POST", "/auth/login", in)
	if got := e.sql("SELECT string_agg(DISTINCT action, ' ' ORDER BY action) FROM audit_logs WHERE action LIKE 'auth.%' OR action LIKE 'user.%'"); got != "auth.login auth.login_failed auth.logout user.password_reset" {
		t.Errorf("audit trail: %s", got)
	}
}

func TestProductionCookieIsSecureAndHostLocked(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.secure = true })
	cookie := e.anonymous().want(200, "POST", "/auth/login", M{"email": "owner@example.com", "password": password}).header.Get("Set-Cookie")
	if !strings.HasPrefix(cookie, "__Host-ef_session=") || !strings.Contains(cookie, "; Secure") || strings.Contains(cookie, "Domain") {
		t.Fatalf("got %q", cookie)
	}
}

func TestLoginThrottling(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.trusted = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} })
	c := e.anonymous()
	attempt := func(email, pw, ip string) int {
		return c.do("POST", "/auth/login", M{"email": email, "password": pw}, "X-Forwarded-For", ip).status
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[int]int{}
	for range 20 { // in parallel, so that counting cannot be raced
		wg.Go(func() {
			s := attempt("owner@example.com", "wrong", "198.51.100.1")
			mu.Lock()
			got[s]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[401] != 5 || got[429] != 15 {
		t.Fatalf("got %v", got)
	}
	if s := attempt("owner@example.com", password, "198.51.100.1"); s != 429 {
		t.Fatalf("a blocked address signed in: %d", s)
	}
	if s := attempt("owner@example.com", password, "198.51.100.2"); s != 200 {
		t.Fatalf("an attacker locked the account out for everyone: %d", s)
	}
	// Unknown accounts are indistinguishable from wrong passwords.
	a := c.do("POST", "/auth/login", M{"email": "nobody@example.com", "password": "wrong"}, "X-Forwarded-For", "198.51.100.3")
	b := c.do("POST", "/auth/login", M{"email": "owner@example.com", "password": "wrong"}, "X-Forwarded-For", "198.51.100.3")
	if a.status != 401 || b.status != 401 || a.str("error.message") != b.str("error.message") {
		t.Fatalf("got %s / %s", a.body, b.body)
	}
	e.sql("UPDATE login_throttles SET window_started_at = now() - interval '16 minutes'")
	if s := attempt("owner@example.com", password, "198.51.100.1"); s != 200 {
		t.Fatalf("the block never ends: %d", s)
	}
}

func TestRateLimitPerCredential(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.rate = transport.RateLimit{PerSecond: 1, Burst: 12} })
	p := e.project("Rate")
	limited := 0
	for i := range 20 {
		if r := p.send(fmt.Sprint(i), M{}); r.status == 429 {
			limited++
		}
	}
	if limited < 5 || limited > 8 {
		t.Fatalf("%d of 20 requests limited", limited)
	}
	e.owner.want(200, "GET", p.path, nil) // another credential is unaffected
}

func TestEndpointURLPolicyOnTheAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("SSRF")
	ep, _ := p.endpoint("/ok")
	for _, u := range []string{"http://hooks.example-shop.com/", "https://127.0.0.1/", "https://169.254.169.254/latest/meta-data/", "https://[::1]/", "https://user:pw@hooks.example-shop.com/", "http://postgres:5432/", "ftp://hooks.example-shop.com/", "https://2130706433/"} {
		e.owner.want(422, "POST", p.path+"/endpoints", M{"name": "x", "url": u})
		e.owner.want(422, "PATCH", p.path+"/endpoints/"+ep, M{"url": u})
	}
	e.owner.want(422, "POST", p.path+"/endpoints", M{"name": "x", "url": "https://hooks.example-shop.com", "max_attempts": 21})
	e.owner.want(422, "POST", p.path+"/endpoints", M{"name": "", "url": "https://hooks.example-shop.com"})
	r := e.owner.want(200, "GET", p.path+"/endpoints", nil)
	if bytes.Contains(r.body, []byte("whsec_")) || strings.Contains(string(r.body), "ciphertext") {
		t.Fatal("secrets are listed")
	}
}

func TestPaginationVisitsEverythingOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Pages")
	p.endpoint("/ok")
	for i := range 23 {
		p.accept(M{"i": i})
	}
	// Identical timestamps are the hard case for keyset pagination.
	e.sql("UPDATE events SET received_at = date_trunc('hour', received_at)")
	for _, path := range []string{p.path + "/events?", p.path + "/deliveries?", "/organizations/" + e.orgID.String() + "/audit-logs?"} {
		seen, cursor, pages := map[string]bool{}, "", 0
		for {
			var page struct {
				Data       []struct{ ID string }
				NextCursor string `json:"next_cursor"`
			}
			e.owner.want(200, "GET", path+"limit=5&cursor="+cursor, nil).json(&page)
			for _, d := range page.Data {
				if seen[d.ID] {
					t.Errorf("%s: %s returned twice", path, d.ID)
				}
				seen[d.ID] = true
			}
			pages++
			if cursor = page.NextCursor; cursor == "" || pages > 20 {
				break
			}
			if len(page.Data) != 5 {
				t.Errorf("%s: short page of %d", path, len(page.Data))
			}
		}
		if !strings.Contains(path, "audit") && (len(seen) != 23 || pages != 5) {
			t.Errorf("%s: saw %d rows in %d pages", path, len(seen), pages)
		}
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=x", "cursor=%21", "cursor=AAAA"} {
		e.owner.want(422, "GET", p.path+"/events?"+q, nil)
	}
	e.owner.want(422, "GET", p.path+"/events?from=yesterday", nil)
	e.owner.want(422, "GET", p.path+"/deliveries?status=lost", nil)
	e.owner.want(422, "GET", p.path+"/deliveries?event_id=1", nil)
	if r := e.owner.want(200, "GET", p.path+"/events?type=other", nil); r.str("data") != "[]" {
		t.Errorf("type filter ignored: %s", r.body)
	}
	if r := e.owner.want(200, "GET", p.path+"/deliveries?status=queued&limit=100", nil); strings.Count(string(r.body), `"attempt_count"`) != 23 {
		t.Errorf("status filter: %s", r.body)
	}
	if r := e.owner.want(200, "GET", p.path+"/events?to=2020-01-01T00:00:00Z", nil); r.str("data") != "[]" {
		t.Errorf("time filter ignored: %s", r.body)
	}
}

func TestMetricsAndEventDetails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Metrics")
	p.endpoint("/ok")
	p.endpoint("/bad", answer{status: 400})
	e.pipeline()
	var last string
	for range 3 {
		last, _ = p.accept(M{"x": 1})
	}
	e.eventually("deliveries to settle", func() bool { return e.sql("SELECT count(*) FROM deliveries WHERE completed_at IS NOT NULL") == "6" })
	var m struct {
		EventsAccepted     int            `json:"events_accepted"`
		DeliveriesByStatus map[string]int `json:"deliveries_by_status"`
		AttemptLatency     struct {
			Count int
			P95   *float64 `json:"p95_ms"`
		} `json:"attempt_latency"`
		Hourly []struct{ Events, Succeeded, Failed int }
	}
	e.owner.want(200, "GET", p.path+"/metrics", nil).json(&m)
	sum := [3]int{}
	for _, h := range m.Hourly {
		sum[0], sum[1], sum[2] = sum[0]+h.Events, sum[1]+h.Succeeded, sum[2]+h.Failed
	}
	if m.EventsAccepted != 3 || m.DeliveriesByStatus["succeeded"] != 3 || m.DeliveriesByStatus["failed_terminal"] != 3 || m.AttemptLatency.Count != 6 || m.AttemptLatency.P95 == nil || sum != [3]int{3, 3, 3} {
		t.Fatalf("got %+v", m)
	}
	var ev struct {
		Payload    json.RawMessage
		Deliveries []struct{ Status string }
	}
	e.owner.want(200, "GET", p.path+"/events/"+last, nil).json(&ev)
	if len(ev.Deliveries) != 2 || !strings.Contains(string(ev.Payload), `"x"`) {
		t.Fatalf("got %+v", ev)
	}
	empty := e.project("Empty")
	e.owner.want(200, "GET", empty.path+"/metrics", nil)
}

func TestDatabaseOutageIsReportedHonestly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Outage")
	c := e.anonymous()
	c.want(200, "GET", "/health/ready", nil)
	e.store.Close()
	r := c.want(503, "GET", "/health/ready", nil)
	if strings.Contains(string(r.body), "postgres") {
		t.Errorf("readiness discloses internals: %s", r.body)
	}
	c.want(200, "GET", "/health/live", nil)
	if r := p.send("k", M{}); r.status != 503 || r.header.Get("Retry-After") == "" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

func TestMigrationsAreReversible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	schema := `SELECT md5(string_agg(d, '|' ORDER BY d)) FROM (
		SELECT table_name || column_name || data_type || is_nullable || coalesce(column_default, '') d FROM information_schema.columns WHERE table_schema = 'public' AND table_name <> 'goose_db_version'
		UNION ALL SELECT conname || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = 'public'::regnamespace AND conname NOT LIKE 'goose%'
		UNION ALL SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename <> 'goose_db_version'
		UNION ALL SELECT tgname FROM pg_trigger WHERE NOT tgisinternal) x`
	before := e.sql(schema)
	m := must(postgres.NewMigrator(e.dbURL))
	defer func() { _ = m.Close() }()
	if n := must(m.Up(ctx)); n != must2(m.Version(ctx)) {
		t.Fatalf("re-running migrations is not a no-op: %d", n)
	}
	for must2(m.Version(ctx)) > 0 {
		must(m.Down(ctx))
	}
	if left := e.sql("SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name <> 'goose_db_version'"); left != "0" {
		t.Fatalf("%s tables left after rolling back", left)
	}
	must(m.Up(ctx))
	if e.sql(schema) != before {
		t.Fatal("the schema differs after down and up")
	}
	for _, table := range []string{"users", "organizations", "memberships", "projects", "api_keys", "webhook_endpoints", "events", "idempotency_records", "deliveries", "delivery_attempts", "outbox_messages", "audit_logs", "sessions"} {
		if e.sql("SELECT to_regclass($1) IS NOT NULL", table) != "true" {
			t.Errorf("table %s is missing", table)
		}
	}
}

func must2(current, _ int64, err error) int64 { return must(current, err) }

func TestDatabaseEnforcesHistory(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Integrity")
	p.endpoint("/ok")
	e.pipeline()
	_, id := p.accept(M{})
	p.settled(id)
	for name, q := range map[string]string{
		"terminal delivery reopened": "UPDATE deliveries SET status = 'queued', completed_at = NULL",
		"terminal delivery edited":   "UPDATE deliveries SET last_http_status = 500",
		"attempt rewritten":          "UPDATE delivery_attempts SET http_status = 500",
		"attempt deleted":            "DELETE FROM delivery_attempts",
		"audit entry changed":        "UPDATE audit_logs SET action = 'nothing.happened'",
		"audit entry deleted":        "DELETE FROM audit_logs",
		"second original delivery":   "INSERT INTO deliveries (organization_id, project_id, event_id, endpoint_id, max_attempts) SELECT organization_id, project_id, event_id, endpoint_id, 1 FROM deliveries",
		"invalid status":             "INSERT INTO deliveries (organization_id, project_id, event_id, endpoint_id, max_attempts, status, replay_of_delivery_id, replay_key) SELECT organization_id, project_id, event_id, endpoint_id, 1, 'lost', id, 'k' FROM deliveries",
	} {
		if e.sqlError(q) == nil {
			t.Errorf("the database allowed: %s", name)
		}
	}
}

func TestMasterKeyRotation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Master key")
	ep, secret := p.endpoint("/ok")
	e.owner.want(200, "POST", p.path+"/endpoints/"+ep+"/rotate-secret", nil) // leaves two live secrets
	both := must(crypto.NewKeyring(map[int][]byte{1: bytes.Repeat([]byte{7}, 32), 2: bytes.Repeat([]byte{8}, 32)}, 2))
	reseal := func(id uuid.UUID, s deliveries.SealedSecret) (deliveries.SealedSecret, error) {
		plain, err := both.Open(id, s)
		if err != nil {
			return s, err
		}
		return both.Seal(id, plain)
	}
	if n, err := e.store.ReencryptSecrets(ctx, 2, reseal); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := e.store.ReencryptSecrets(ctx, 2, reseal); n != 0 || err != nil {
		t.Fatal("not idempotent", n, err)
	}
	// From now on the old key can be destroyed.
	e.keyring = must(crypto.NewKeyring(map[int][]byte{2: bytes.Repeat([]byte{8}, 32)}, 2))
	e.pipeline()
	_, id := p.accept(M{})
	if d := p.settled(id); d.Status != "succeeded" {
		t.Fatalf("got %+v", d)
	}
	var raw []byte
	if err := e.store.Pool().QueryRow(ctx, "SELECT previous_secret_ciphertext FROM webhook_endpoints").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if got, err := e.keyring.Open(uuid.MustParse(ep), deliveries.SealedSecret{Ciphertext: raw, KeyVersion: 2}); err != nil || got != secret {
		t.Fatalf("the previous secret was not preserved: %v", err)
	}
}

func TestCleanupKeepsHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Cleanup")
	p.endpoint("/ok")
	stop := e.pipeline()
	_, id := p.accept(M{})
	p.settled(id)
	e.eventually("publication", func() bool { return e.sql("SELECT state FROM outbox_messages") == "published" })
	stop()
	e.sql("UPDATE outbox_messages SET published_at = now() - interval '2 hours'")
	e.sql("UPDATE idempotency_records SET expires_at = now() - interval '1 hour'")
	must(e.store.Cleanup(ctx, postgres.Retention{Outbox: time.Hour, Sessions: time.Hour, Throttles: time.Hour}))
	if got := e.sql(`SELECT (SELECT count(*) FROM outbox_messages) || '/' || (SELECT count(*) FROM idempotency_records) || '/' || (SELECT count(*) FROM events) || '/' ||
		(SELECT count(*) FROM deliveries) || '/' || (SELECT count(*) FROM delivery_attempts)`); got != "0/0/1/1/1" {
		t.Fatalf("got %s", got)
	}
	e.owner.want(200, "GET", "/auth/me", nil)
}

func TestHTTPDetails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.owner
	r := c.want(200, "GET", "/organizations", nil, "X-Request-Id", "caller-supplied-1")
	for k, want := range map[string]string{"X-Request-Id": "caller-supplied-1", "X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Cache-Control": "no-store", "Access-Control-Allow-Origin": origin} {
		if got := r.header.Get(k); got != want {
			t.Errorf("%s: got %q, want %q", k, got, want)
		}
	}
	if got := c.do("GET", "/organizations", nil, "X-Request-Id", "bad id\"").header.Get("X-Request-Id"); len(got) != 36 {
		t.Errorf("a malformed request ID was echoed: %q", got)
	}
	foreign := c.do("GET", "/organizations", nil, "Origin", "http://evil.example")
	if foreign.header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS granted to an unknown origin")
	}
	if r := c.do("GET", "/nothing", nil); r.status != 404 || r.str("error.code") != "not_found" {
		t.Errorf("got %d %s", r.status, r.body)
	}
	if r := c.do("PUT", "/organizations", nil); r.status != 405 {
		t.Errorf("got %d", r.status)
	}
	c.want(404, "GET", "/projects/not-a-uuid", nil)
	c.want(400, "POST", "/organizations", "{")
	c.want(422, "POST", "/organizations", M{"name": strings.Repeat("x", 121)})
	path := "/organizations/" + e.orgID.String() + "/projects"
	c.want(201, "POST", path, M{"name": "Café Shop!"})
	if r := c.want(409, "POST", path, M{"name": "x", "slug": e.sql("SELECT slug FROM projects")}); !strings.HasSuffix(r.str("error.code"), "taken") {
		t.Errorf("got %s", r.body)
	}
	c.want(422, "POST", path, M{"name": "x", "slug": "Not Valid"})
}
