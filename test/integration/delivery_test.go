//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

type M = map[string]any

func TestSignedDeliveryEndToEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Storefront")
	_, secret := p.endpoint("/ok")
	e.pipeline()

	eventID, deliveryID := p.accept(M{"order_id": "demo-123", "note": "<é & ünïcode>"})
	if d := p.settled(deliveryID); d.Status != "succeeded" || d.AttemptCount != 1 || *d.Attempts[0].HTTPStatus != 200 {
		t.Fatalf("got %+v", d)
	}
	got := e.receiver.got("/ok")
	if len(got) != 1 {
		t.Fatalf("got %d requests", len(got))
	}
	h := got[0].Header
	if h.Get(webhooks.HeaderEventID) != eventID || h.Get(webhooks.HeaderDeliveryID) != deliveryID || h.Get(webhooks.HeaderAttempt) != "1" {
		t.Fatalf("unexpected headers %v", h)
	}
	verify := func(secret string, body []byte, at time.Time) error {
		return webhooks.Verify(secret, h.Get(webhooks.HeaderTimestamp), h.Get(webhooks.HeaderSignature), body, at, 5*time.Minute)
	}
	if err := verify(secret, got[0].Body, time.Now()); err != nil {
		t.Errorf("genuine request rejected: %v", err)
	}
	if verify(secret, []byte(strings.Replace(string(got[0].Body), "demo-123", "demo-124", 1)), time.Now()) == nil {
		t.Error("altered body accepted")
	}
	if verify("whsec_wrong", got[0].Body, time.Now()) == nil {
		t.Error("wrong secret accepted")
	}
	if verify(secret, got[0].Body, time.Now().Add(time.Hour)) == nil {
		t.Error("replayed request accepted an hour later")
	}
	var body struct {
		ID      string `json:"event_id"`
		Type    string `json:"type"`
		Payload M      `json:"payload"`
	}
	if err := json.Unmarshal(got[0].Body, &body); err != nil || body.ID != eventID || body.Type != "order.created" || body.Payload["note"] != "<é & ünïcode>" {
		t.Errorf("unexpected body %s", got[0].Body)
	}
	for _, leak := range []string{secret, "demo-123", p.ingest.token, password} {
		if strings.Contains(e.logs.String(), leak) {
			t.Errorf("logs contain sensitive material")
		}
	}
}

func TestRetriesUntilSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Retry")
	p.endpoint("/flaky", answer{status: 503}, answer{status: 503}, answer{status: 200})
	e.pipeline()
	_, id := p.accept(M{})
	d := p.settled(id)
	if d.Status != "succeeded" || d.AttemptCount != 3 || len(d.Attempts) != 3 {
		t.Fatalf("got %+v", d)
	}
	for i, want := range []int{503, 503, 200} {
		if a := d.Attempts[i]; a.Number != i+1 || *a.HTTPStatus != want || a.FinishedAt == nil {
			t.Errorf("attempt %d: %+v", i+1, a)
		}
	}
	got := e.receiver.got("/flaky")
	for i, r := range got {
		if r.Header.Get(webhooks.HeaderAttempt) != strconv.Itoa(i+1) || r.Header.Get(webhooks.HeaderDeliveryID) != id {
			t.Errorf("request %d carries %v", i+1, r.Header)
		}
	}
}

func TestRetryAfterIsHonouredAndCapped(t *testing.T) {
	t.Parallel()
	e := newEnv(t) // caps Retry-After at 1.5s; plain backoff is at most 100ms
	p := e.project("Limits")
	p.endpoint("/limited", answer{status: 429, header: map[string]string{"Retry-After": "1"}}, answer{status: 503, header: map[string]string{"Retry-After": "86400"}}, answer{status: 200})
	e.pipeline()
	_, id := p.accept(M{})
	d := p.settled(id)
	if d.Status != "succeeded" || d.AttemptCount != 3 {
		t.Fatalf("got %+v", d)
	}
	if *d.Attempts[0].RetryAfterMS != 1000 || *d.Attempts[1].RetryAfterMS != 86_400_000 {
		t.Errorf("requested delays not recorded: %+v", d.Attempts)
	}
	if gap := d.Attempts[1].StartedAt.Sub(*d.Attempts[0].FinishedAt); gap < time.Second {
		t.Errorf("retried after %v, before the requested second", gap)
	}
	if gap := d.Attempts[2].StartedAt.Sub(*d.Attempts[1].FinishedAt); gap < 1500*time.Millisecond || gap > 10*time.Second {
		t.Errorf("a day-long Retry-After must be capped at 1.5s, waited %v", gap)
	}
}

func TestPermanentFailuresAreNotRetried(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Permanent")
	p.endpoint("/bad", answer{status: 400})
	p.endpoint("/redirect", answer{status: 302, header: map[string]string{"Location": "http://169.254.169.254/"}})
	e.pipeline()
	p.accept(M{})
	e.eventually("both deliveries to fail", func() bool {
		return e.sql("SELECT count(*) FROM deliveries WHERE status = 'failed_terminal' AND attempt_count = 1") == "2"
	})
	time.Sleep(300 * time.Millisecond) // several times the longest backoff
	if n := len(e.receiver.got("")); n != 2 {
		t.Fatalf("got %d requests, want 2", n)
	}
	if got := e.sql("SELECT string_agg(last_error_class, ' ' ORDER BY last_error_class) FROM deliveries"); got != "http_status redirect_refused" {
		t.Fatalf("got %s", got)
	}
}

func TestExhaustionDeadLettersAndReplayPreservesHistory(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.timeout = 150 * time.Millisecond; o.maxAttempts = 3 })
	p := e.project("Dead letters")
	p.endpoint("/slow", answer{status: 200, wait: 2 * time.Second})
	e.pipeline()
	_, id := p.accept(M{"n": 1})
	d := p.settled(id)
	if d.Status != "dead_lettered" || d.AttemptCount != 3 || *d.LastErrorClass != "timeout" || d.LastHTTPStatus != nil {
		t.Fatalf("got %+v", d)
	}
	before := e.sql("SELECT md5(d::text || (SELECT string_agg(a::text, '|' ORDER BY a.attempt_number) FROM delivery_attempts a WHERE a.delivery_id = d.id)) FROM deliveries d WHERE d.id = $1", id)

	e.receiver.script("/slow", answer{status: 200})
	replay := p.path + "/deliveries/" + id + "/replay"
	e.owner.want(400, "POST", replay, nil)
	first := e.owner.want(202, "POST", replay, nil, "Idempotency-Key", "again")
	again := e.owner.want(202, "POST", replay, nil, "Idempotency-Key", "again")
	newID := first.str("delivery_id")
	if again.str("delivery_id") != newID || first.str("duplicate") != "false" || again.str("duplicate") != "true" {
		t.Fatalf("replay is not idempotent: %s / %s", first.body, again.body)
	}
	r := p.settled(newID)
	if r.Status != "succeeded" || r.ReplayOfDeliveryID == nil || *r.ReplayOfDeliveryID != id || r.AttemptCount != 1 {
		t.Fatalf("got %+v", r)
	}
	if d := p.delivery(id); len(d.ReplayDeliveryIDs) != 1 || d.ReplayDeliveryIDs[0] != newID || d.Status != "dead_lettered" {
		t.Fatalf("original lost its lineage: %+v", d)
	}
	after := e.sql("SELECT md5(d::text || (SELECT string_agg(a::text, '|' ORDER BY a.attempt_number) FROM delivery_attempts a WHERE a.delivery_id = d.id)) FROM deliveries d WHERE d.id = $1", id)
	if before != after {
		t.Fatal("replaying changed the original record")
	}
	e.owner.want(409, "POST", p.path+"/deliveries/"+newID+"/replay", nil, "Idempotency-Key", "x") // it succeeded
	if got := e.sql("SELECT count(*)::text || (metadata->>'replay_delivery_id') FROM audit_logs WHERE action = 'delivery.replayed' AND resource_id = $1 GROUP BY metadata->>'replay_delivery_id'", id); got != "1"+newID {
		t.Fatalf("expected exactly one audit entry naming the replay, got %q", got)
	}
}

func TestConcurrentReplaysWithOneKeyCreateOneDelivery(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Race")
	p.endpoint("/bad", answer{status: 400})
	e.pipeline()
	_, id := p.accept(M{})
	p.settled(id)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { e.owner.want(202, "POST", p.path+"/deliveries/"+id+"/replay", nil, "Idempotency-Key", "k") })
	}
	wg.Wait()
	if n := e.sql("SELECT count(*) FROM deliveries WHERE replay_of_delivery_id = $1", id); n != "1" {
		t.Fatalf("got %s replays", n)
	}
}

func TestDisabledEndpointIsNotContactedAndCanBeReplayed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Disabled")
	ep, _ := p.endpoint("/ok")
	_, id := p.accept(M{}) // nothing is running yet
	e.owner.want(200, "PATCH", p.path+"/endpoints/"+ep, M{"status": "disabled"})
	e.pipeline()
	if d := p.settled(id); d.Status != "failed_terminal" || *d.LastErrorClass != "endpoint_inactive" || len(e.receiver.got("")) != 0 {
		t.Fatalf("got %+v", d)
	}
	replay := p.path + "/deliveries/" + id + "/replay"
	e.owner.want(409, "POST", replay, nil, "Idempotency-Key", "a")
	if r := p.send(uuid.NewString(), M{}); r.status != 202 || r.str("delivery_count") != "0" {
		t.Fatalf("events without active endpoints are still accepted: %s", r.body)
	}
	e.owner.want(200, "PATCH", p.path+"/endpoints/"+ep, M{"status": "active"})
	if d := p.settled(e.owner.want(202, "POST", replay, nil, "Idempotency-Key", "b").str("delivery_id")); d.Status != "succeeded" {
		t.Fatalf("got %+v", d)
	}
}

func notification(e *env, id string) deliveries.Notification {
	v := must(strconv.Atoi(e.sql("SELECT dispatch_version FROM deliveries WHERE id = $1", id)))
	return deliveries.Notification{DeliveryID: uuid.MustParse(id), EndpointID: uuid.MustParse(e.sql("SELECT endpoint_id::text FROM deliveries WHERE id = $1", id)), DispatchVersion: v}
}

func TestOnlyOneWorkerClaimsADelivery(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Claims")
	p.endpoint("/ok")
	_, id := p.accept(M{})
	n := notification(e, id)
	var mu sync.Mutex
	claims := 0
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			_, ok, err := e.store.ClaimDelivery(context.Background(), n, time.Minute, fmt.Sprint("w", i))
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				claims++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if claims != 1 || e.sql("SELECT count(*) FROM delivery_attempts") != "1" {
		t.Fatalf("%d workers obtained the delivery", claims)
	}
}

func TestFencingRejectsAWorkerThatLostItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Fencing")
	p.endpoint("/ok")
	_, id := p.accept(M{})
	first := notification(e, id)
	zombie, ok, err := e.store.ClaimDelivery(ctx, first, 50*time.Millisecond, "zombie")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if started := e.sql("SELECT status FROM delivery_attempts"); started != "started" {
		t.Fatalf("the attempt must be recorded before any HTTP call, got %q", started)
	}
	time.Sleep(80 * time.Millisecond)
	s := e.newScheduler()
	must(s.Step(ctx)) // marks the attempt unknown and schedules a retry
	if got := e.sql("SELECT status || ' ' || error_class FROM delivery_attempts"); got != "unknown lease_expired" {
		t.Fatalf("got %q", got)
	}
	finish := func(c deliveries.Claim) error {
		return e.store.FinishAttempt(ctx, c, deliveries.Result{HTTPStatus: 200}, deliveries.Decision{Status: deliveries.StatusSucceeded})
	}
	if err := finish(zombie); !errors.Is(err, postgres.ErrLeaseLost) {
		t.Fatalf("got %v", err)
	}
	e.eventually("the retry to be dispatched", func() bool {
		must(s.Step(ctx))
		return e.sql("SELECT status FROM deliveries") == "queued"
	})
	if _, ok, err := e.store.ClaimDelivery(ctx, first, time.Minute, "late"); ok || err != nil {
		t.Fatalf("a notification of an older dispatch was honoured: %v", err)
	}
	second, ok, err := e.store.ClaimDelivery(ctx, notification(e, id), time.Minute, "successor")
	if err != nil || !ok || second.AttemptNumber != 2 {
		t.Fatalf("got %+v, %v, %v", second, ok, err)
	}
	if err := finish(zombie); !errors.Is(err, postgres.ErrLeaseLost) {
		t.Fatalf("the zombie overwrote its successor: %v", err)
	}
	if err := finish(second); err != nil {
		t.Fatal(err)
	}
	if got := e.sql("SELECT string_agg(status, ' ' ORDER BY attempt_number) FROM delivery_attempts"); got != "unknown succeeded" {
		t.Fatalf("got %q", got)
	}
}

func TestLeaseExpiryOnTheLastAttemptDeadLetters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, func(o *options) { o.maxAttempts = 1 })
	p := e.project("Last attempt")
	p.endpoint("/ok")
	_, id := p.accept(M{})
	if _, ok, err := e.store.ClaimDelivery(ctx, notification(e, id), time.Millisecond, "dead"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	time.Sleep(20 * time.Millisecond)
	must(e.newScheduler().Step(ctx))
	if d := p.delivery(id); d.Status != "dead_lettered" || d.Attempts[0].Status != "unknown" {
		t.Fatalf("got %+v", d)
	}
}

func TestDuplicateAndMalformedNotificationsAreHarmless(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Duplicates")
	p.endpoint("/ok", answer{status: 200, wait: 100 * time.Millisecond})
	_, id := p.accept(M{})
	body := must(json.Marshal(notification(e, id)))
	if err := e.broker.EnsureStream(ctx); err != nil {
		t.Fatal(err)
	}
	var msgs []nats.Message
	for i := range 30 {
		msgs = append(msgs, nats.Message{ID: fmt.Sprint("dup-", i), Payload: body})
	}
	unknown := must(json.Marshal(deliveries.Notification{DeliveryID: uuid.New(), DispatchVersion: 1}))
	msgs = append(msgs, nats.Message{ID: "garbage", Payload: []byte("{")}, nats.Message{ID: "unknown", Payload: unknown})
	for _, a := range e.broker.PublishBatch(ctx, msgs) {
		if a.Err != nil {
			t.Fatal(a.Err)
		}
	}
	e.start(e.newWorker().Run, e.newWorker().Run, e.newWorker().Run)
	if d := p.settled(id); d.Status != "succeeded" || d.AttemptCount != 1 {
		t.Fatalf("got %+v", d)
	}
	e.eventually("the stream to drain", func() bool { return e.streamMessages() == 0 })
	if n := len(e.receiver.got("")); n != 1 || e.receiver.overlaps != 0 {
		t.Fatalf("got %d requests, %d overlapping", n, e.receiver.overlaps)
	}
}

func (e *env) streamMessages() uint64 {
	nc := must(natsgo.Connect(e.brokerO.URL))
	defer nc.Close()
	js := must(nc.JetStream())
	info, err := js.StreamInfo(e.brokerO.Stream)
	if err != nil {
		return 1 << 62
	}
	return info.State.Msgs
}

func TestPublisherCrashAfterPublishIsHarmless(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Ambiguity")
	p.endpoint("/ok")
	_, id := p.accept(M{})
	if err := e.broker.EnsureStream(ctx); err != nil {
		t.Fatal(err)
	}
	// This publisher dies after JetStream confirmed the message and before it
	// could record the confirmation.
	crashed, err := e.store.ClaimOutbox(ctx, uuid.New(), 50*time.Millisecond, 10)
	if err != nil || len(crashed) != 1 {
		t.Fatalf("got %v, %v", crashed, err)
	}
	if a := e.broker.PublishBatch(ctx, []nats.Message{{ID: "other-dedup-id", Payload: crashed[0].Payload}}); a[0].Err != nil {
		t.Fatal(a[0].Err)
	}
	e.pipeline()
	if d := p.settled(id); d.Status != "succeeded" || d.AttemptCount != 1 {
		t.Fatalf("got %+v", d)
	}
	e.eventually("the outbox row to be published by a successor", func() bool {
		return e.sql("SELECT state || publish_attempts FROM outbox_messages") == "published2"
	})
	e.eventually("the stream to drain", func() bool { return e.streamMessages() == 0 })
	if n := len(e.receiver.got("")); n != 1 {
		t.Fatalf("got %d requests", n)
	}
}

func TestExpiredPublisherCannotConfirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	p := e.project("Outbox lease")
	p.endpoint("/ok")
	p.accept(M{})
	old, successor := uuid.New(), uuid.New()
	a := must(e.store.ClaimOutbox(ctx, old, time.Millisecond, 10))
	if held := must(e.store.ClaimOutbox(ctx, uuid.New(), time.Minute, 0)); len(held) != 0 {
		t.Fatal("limit ignored")
	}
	time.Sleep(20 * time.Millisecond)
	if b := must(e.store.ClaimOutbox(ctx, successor, time.Minute, 10)); len(b) != 1 || b[0].ID != a[0].ID {
		t.Fatalf("got %v", b)
	}
	if lags := must(e.store.MarkPublished(ctx, old, []uuid.UUID{a[0].ID}, []int64{1})); len(lags) != 0 {
		t.Fatal("a publisher confirmed a row it no longer holds")
	}
	if c := must(e.store.ClaimOutbox(ctx, uuid.New(), time.Minute, 10)); len(c) != 0 {
		t.Fatal("a leased row was handed out twice")
	}
	if lags := must(e.store.MarkPublished(ctx, successor, []uuid.UUID{a[0].ID}, []int64{1})); len(lags) != 1 {
		t.Fatal("the current holder could not confirm")
	}
}

func TestLostStreamIsRepairedByRedispatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, func(o *options) { o.stale = 100 * time.Millisecond })
	p := e.project("Lost stream")
	p.endpoint("/ok")
	_, id := p.accept(M{})
	if err := e.broker.EnsureStream(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := e.newPublisher().Step(ctx); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	e.deleteStream()
	s := e.newScheduler()
	time.Sleep(150 * time.Millisecond)
	if err := s.Redispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Redispatch(ctx); err != nil { // must not pile up while one is pending
		t.Fatal(err)
	}
	if n := e.sql("SELECT count(*) FROM outbox_messages"); n != "2" {
		t.Fatalf("got %s outbox rows", n)
	}
	e.start(e.newPublisher().Run, e.newWorker().Run)
	if d := p.settled(id); d.Status != "succeeded" || d.AttemptCount != 1 {
		t.Fatalf("got %+v", d)
	}
}

func TestManyReplicasNeverOverlap(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.endpointCap = 8 })
	p := e.project("Replicas")
	p.endpoint("/a", answer{status: 503}, answer{status: 200, wait: 5 * time.Millisecond})
	p.endpoint("/b", answer{status: 200, wait: 5 * time.Millisecond})
	var run []func(context.Context)
	for range 2 {
		run = append(run, e.newPublisher().Run, e.newWorker().Run, e.newScheduler().Run)
	}
	e.start(append(run, e.newWorker().Run)...)
	const n = 150
	var wg sync.WaitGroup
	for w := range 10 {
		wg.Go(func() {
			for i := range n / 10 {
				p.accept(M{"w": w, "i": i})
			}
		})
	}
	wg.Wait()
	e.eventually("everything to be delivered", func() bool {
		return e.sql("SELECT count(*) FROM deliveries WHERE status = 'succeeded'") == strconv.Itoa(2*n)
	})
	if e.receiver.overlaps != 0 {
		t.Errorf("%d requests overlapped for the same delivery", e.receiver.overlaps)
	}
	if n := len(e.receiver.got("")); n != 301 {
		t.Errorf("got %d requests, want 300 deliveries plus one retry", n)
	}
	if left := e.sql("SELECT count(*) FROM outbox_messages WHERE state <> 'published'"); left != "0" {
		t.Errorf("%s outbox rows left", left)
	}
}

func TestGracefulStopFinishesInFlightWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.project("Drain")
	p.endpoint("/slow", answer{status: 200, wait: 500 * time.Millisecond})
	e.start(e.newPublisher().Run)
	stop := e.start(e.newWorker().Run)
	_, id := p.accept(M{})
	e.eventually("the request to start", func() bool { return len(e.receiver.got("")) == 1 })
	stop()
	if d := p.delivery(id); d.Status != "succeeded" {
		t.Fatalf("the worker stopped without recording its outcome: %+v", d)
	}
}

func TestSecretRotationOverlap(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.overlap = 2 * time.Second })
	p := e.project("Rotation")
	ep, old := p.endpoint("/ok")
	e.pipeline()
	check := func(when string, want map[string]bool) {
		t.Helper()
		_, id := p.accept(M{"when": when})
		p.settled(id)
		all := e.receiver.got("")
		r := all[len(all)-1]
		for secret, valid := range want {
			err := webhooks.Verify(secret, r.Header.Get(webhooks.HeaderTimestamp), r.Header.Get(webhooks.HeaderSignature), r.Body, time.Now(), time.Minute)
			if (err == nil) != valid {
				t.Errorf("%s: valid=%v, got %v", when, valid, err)
			}
		}
	}
	check("before", map[string]bool{old: true})
	res := e.owner.want(200, "POST", p.path+"/endpoints/"+ep+"/rotate-secret", nil)
	current := res.str("signing_secret")
	if res.str("endpoint.secret_version") != "2" || current == old {
		t.Fatalf("got %s", res.body)
	}
	check("overlap", map[string]bool{old: true, current: true})
	time.Sleep(2100 * time.Millisecond)
	check("after", map[string]bool{old: false, current: true})
}

func TestBackpressureDoesNotStarveOtherEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *options) { o.endpointCap = 2 })
	slow, fast := e.project("Slow"), e.project("Fast")
	slow.endpoint("/slow", answer{status: 200, wait: 400 * time.Millisecond})
	fast.endpoint("/fast")
	for i := range 40 { // 40 x 400ms would occupy all 16 slots for a second
		slow.accept(M{"i": i})
	}
	e.pipeline()
	e.eventually("the slow endpoint to be busy", func() bool { return len(e.receiver.got("/slow")) >= 2 })
	start := time.Now()
	_, id := fast.accept(M{})
	if d := fast.settled(id); d.Status != "succeeded" {
		t.Fatalf("got %+v", d)
	}
	if took := time.Since(start); took > 3*time.Second || e.sql("SELECT count(*) > 10 FROM deliveries WHERE status = 'queued'") != "true" {
		t.Fatalf("the fast endpoint waited %v behind the slow one", took)
	}
}
