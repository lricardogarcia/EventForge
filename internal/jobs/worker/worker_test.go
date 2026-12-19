package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lricardogarcia/EventForge/internal/adapters/httpout"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
)

// journal records the order of externally visible effects.
type journal struct{ steps []string }

func (j *journal) add(s string) { j.steps = append(j.steps, s) }

type fakeStore struct {
	*journal
	claim     deliveries.Claim
	claimed   bool
	claimErr  error
	finishErr []error // consumed one per call; nil once exhausted
}

func (s *fakeStore) ClaimDelivery(context.Context, deliveries.Notification, time.Duration, string) (deliveries.Claim, bool, error) {
	s.add("claim")
	return s.claim, s.claimed, s.claimErr
}

func (s *fakeStore) FinishAttempt(_ context.Context, _ deliveries.Claim, _ deliveries.Result, d deliveries.Decision) error {
	s.add("finish:" + string(d.Status))
	if len(s.finishErr) == 0 {
		return nil
	}
	err := s.finishErr[0]
	s.finishErr = s.finishErr[1:]
	return err
}

type fakeSender struct {
	*journal
	result deliveries.Result
}

func (s *fakeSender) Send(context.Context, httpout.Request) deliveries.Result {
	s.add("http")
	return s.result
}

type plainSecrets struct{}

func (plainSecrets) Open(uuid.UUID, deliveries.SealedSecret) (string, error) { return "secret", nil }

type fakeMsg struct {
	jetstream.Msg
	*journal
	data []byte
}

func (m *fakeMsg) Data() []byte                     { return m.data }
func (m *fakeMsg) Headers() natsgo.Header           { return nil }
func (m *fakeMsg) Ack() error                       { m.add("ack"); return nil }
func (m *fakeMsg) Term() error                      { m.add("term"); return nil }
func (m *fakeMsg) NakWithDelay(time.Duration) error { m.add("nak"); return nil }

func run(t *testing.T, s *fakeStore, res deliveries.Result, data []byte) []string {
	t.Helper()
	j := &journal{}
	s.journal = j
	metrics, err := telemetry.NewMetrics()
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{
		Store: s, Sender: &fakeSender{j, res}, Secrets: plainSecrets{}, Metrics: metrics, Log: slog.New(slog.DiscardHandler),
		Policy: deliveries.RetryPolicy{MinDelay: 1, BaseDelay: 1, MaxDelay: 1}, Lease: 5500 * time.Millisecond,
		Now: time.Now, Random: func() float64 { return 0 },
	}
	if data == nil {
		data, _ = json.Marshal(deliveries.Notification{DeliveryID: uuid.New(), DispatchVersion: 1})
	}
	w.Handle(context.Background(), &fakeMsg{journal: j, data: data})
	return j.steps
}

func TestOrderOfEffects(t *testing.T) {
	ok := deliveries.Result{HTTPStatus: 200}
	active := deliveries.Claim{AttemptNumber: 1, MaxAttempts: 3, EndpointActive: true, Payload: json.RawMessage(`{}`)}
	transient := errors.New("connection refused")
	for name, tc := range map[string]struct {
		store *fakeStore
		res   deliveries.Result
		data  []byte
		want  []string
	}{
		"success acknowledges only after commit": {&fakeStore{claim: active, claimed: true}, ok, nil, []string{"claim", "http", "finish:succeeded", "ack"}},
		"retry is persisted, not slept":          {&fakeStore{claim: active, claimed: true}, deliveries.Result{HTTPStatus: 503, ErrorClass: deliveries.ErrorHTTPStatus}, nil, []string{"claim", "http", "finish:retry_scheduled", "ack"}},
		"stale notification makes no request":    {&fakeStore{claim: active}, ok, nil, []string{"claim", "ack"}},
		"claim failure keeps the notification":   {&fakeStore{claimErr: transient}, ok, nil, []string{"claim", "nak"}},
		"short outage while finishing":           {&fakeStore{claim: active, claimed: true, finishErr: []error{transient, transient}}, ok, nil, []string{"claim", "http", "finish:succeeded", "finish:succeeded", "finish:succeeded", "ack"}},
		"lost lease never overwrites":            {&fakeStore{claim: active, claimed: true, finishErr: []error{postgres.ErrLeaseLost}}, ok, nil, []string{"claim", "http", "finish:succeeded", "ack"}},
		"inactive endpoint is not contacted":     {&fakeStore{claim: deliveries.Claim{AttemptNumber: 1, MaxAttempts: 3}, claimed: true}, ok, nil, []string{"claim", "finish:failed_terminal", "ack"}},
		"malformed message is discarded":         {&fakeStore{}, ok, []byte("nonsense"), []string{"term"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := run(t, tc.store, tc.res, tc.data); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLongOutageNeverAcknowledges(t *testing.T) {
	s := &fakeStore{claim: deliveries.Claim{AttemptNumber: 1, MaxAttempts: 3, EndpointActive: true, Payload: json.RawMessage(`{}`)}, claimed: true}
	s.finishErr = slices.Repeat([]error{errors.New("down")}, 1000)
	steps := run(t, s, deliveries.Result{HTTPStatus: 200}, nil)
	if slices.Contains(steps, "ack") || steps[len(steps)-1] != "nak" {
		t.Fatalf("got %v", steps)
	}
}

func TestEndpointLimiter(t *testing.T) {
	var l endpointLimiter
	a, b := uuid.New(), uuid.New()
	if first, second, third := l.acquire(a, 2), l.acquire(a, 2), l.acquire(a, 2); !first || !second || third {
		t.Fatal("cap not enforced")
	}
	if !l.acquire(b, 2) {
		t.Fatal("endpoints must not affect each other")
	}
	l.release(a)
	if !l.acquire(a, 2) {
		t.Fatal("slot not returned")
	}
	for range 100 {
		if !l.acquire(b, 0) {
			t.Fatal("zero means unlimited")
		}
	}
}
