package deliveries

import (
	"errors"
	"math"
	"net/http"
	"testing"
	"time"
)

func TestTransitionsAreExhaustive(t *testing.T) {
	allowed := map[[2]Status]bool{
		{StatusQueued, StatusProcessing}:         true,
		{StatusProcessing, StatusSucceeded}:      true,
		{StatusProcessing, StatusRetryScheduled}: true,
		{StatusProcessing, StatusFailedTerminal}: true,
		{StatusProcessing, StatusDeadLettered}:   true,
		{StatusRetryScheduled, StatusQueued}:     true,
	}
	for _, from := range Statuses {
		for _, to := range Statuses {
			err := Transition(from, to)
			if allowed[[2]Status{from, to}] {
				if err != nil {
					t.Errorf("%s -> %s should be allowed: %v", from, to, err)
				}
				continue
			}
			var te *TransitionError
			if !errors.As(err, &te) || te.From != from || te.To != to {
				t.Errorf("%s -> %s should fail with a TransitionError, got %v", from, to, err)
			}
		}
	}
	for _, s := range []Status{StatusSucceeded, StatusFailedTerminal, StatusDeadLettered} {
		if !s.Terminal() {
			t.Errorf("%s must be terminal", s)
		}
	}
	if Status("bogus").Terminal() || Status("bogus").Valid() {
		t.Error("unknown states are neither valid nor terminal")
	}
}

var policy = RetryPolicy{MinDelay: time.Second, BaseDelay: 4 * time.Second, MaxDelay: time.Minute, MaxRetryAfter: 10 * time.Minute}

func TestBackoffIsCappedFullJitter(t *testing.T) {
	high := func() float64 { return math.Nextafter(1, 0) }
	low := func() float64 { return 0 }
	half := func() float64 { return 0.5 }
	for attempt, ceiling := range map[int]time.Duration{1: 4 * time.Second, 2: 8 * time.Second, 3: 16 * time.Second, 5: time.Minute, 500: time.Minute} {
		if d := policy.Backoff(attempt, high); d > ceiling || d < ceiling-time.Microsecond {
			t.Errorf("attempt %d: ceiling %v, got %v", attempt, ceiling, d)
		}
		if d := policy.Backoff(attempt, low); d != policy.MinDelay {
			t.Errorf("attempt %d: expected the lower bound, got %v", attempt, d)
		}
		if d := policy.Backoff(attempt, half); d != ceiling/2 {
			t.Errorf("attempt %d: expected %v, got %v", attempt, ceiling/2, d)
		}
	}
}

func TestDecide(t *testing.T) {
	zero := func() float64 { return 0 }
	status := func(code int) Result {
		r := Result{HTTPStatus: code}
		if code < 200 || code > 299 {
			r.ErrorClass = ErrorHTTPStatus
		}
		return r
	}
	withAfter := func(r Result, d time.Duration) Result { r.RetryAfter = d; return r }
	aged := policy
	aged.MaxAge = time.Hour

	for name, tc := range map[string]struct {
		policy       RetryPolicy
		result       Result
		attempt, max int
		age          time.Duration
		want         Decision
	}{
		"200":                  {policy, status(200), 1, 3, 0, Decision{Status: StatusSucceeded}},
		"204 on last attempt":  {policy, status(204), 3, 3, 0, Decision{Status: StatusSucceeded}},
		"400":                  {policy, status(400), 1, 3, 0, Decision{Status: StatusFailedTerminal}},
		"404":                  {policy, status(404), 1, 3, 0, Decision{Status: StatusFailedTerminal}},
		"408":                  {policy, status(408), 1, 3, 0, Decision{StatusRetryScheduled, time.Second}},
		"429":                  {policy, status(429), 1, 3, 0, Decision{StatusRetryScheduled, time.Second}},
		"500":                  {policy, status(500), 2, 3, 0, Decision{StatusRetryScheduled, time.Second}},
		"503 exhausted":        {policy, status(503), 3, 3, 0, Decision{Status: StatusDeadLettered}},
		"timeout":              {policy, Result{ErrorClass: ErrorTimeout}, 1, 3, 0, Decision{StatusRetryScheduled, time.Second}},
		"dns":                  {policy, Result{ErrorClass: ErrorDNS}, 1, 3, 0, Decision{StatusRetryScheduled, time.Second}},
		"lease expired":        {policy, Result{ErrorClass: ErrorLeaseExpired}, 3, 3, 0, Decision{Status: StatusDeadLettered}},
		"blocked target":       {policy, Result{ErrorClass: ErrorBlockedTarget}, 1, 3, 0, Decision{Status: StatusFailedTerminal}},
		"redirect":             {policy, Result{HTTPStatus: 302, ErrorClass: ErrorRedirect}, 1, 3, 0, Decision{Status: StatusFailedTerminal}},
		"endpoint inactive":    {policy, Result{ErrorClass: ErrorEndpointInactive}, 1, 3, 0, Decision{Status: StatusFailedTerminal}},
		"retry-after honoured": {policy, withAfter(status(429), 90*time.Second), 1, 3, 0, Decision{StatusRetryScheduled, 90 * time.Second}},
		"retry-after capped":   {policy, withAfter(status(503), 24*time.Hour), 1, 3, 0, Decision{StatusRetryScheduled, 10 * time.Minute}},
		"too old to retry":     {aged, status(503), 1, 3, time.Hour, Decision{Status: StatusDeadLettered}},
		"still young enough":   {aged, status(503), 1, 3, 30 * time.Minute, Decision{StatusRetryScheduled, time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.policy.Decide(tc.result, tc.attempt, tc.max, tc.age, zero); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"":    0,
		"120": 2 * time.Minute,
		"0":   0,
		"-1":  0,
		"1.5": 0,
		"abc": 0,
		now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second,
		now.Add(-time.Hour).Format(http.TimeFormat):       0,
		"9223372036854775807":                             math.MaxInt64,
		"99999999999999999999":                            0,
	} {
		if got := ParseRetryAfter(in, now); got != want {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

// FuzzDecide checks the invariants that keep every delivery moving towards a
// terminal state, whatever a receiver answers.
func FuzzDecide(f *testing.F) {
	f.Add(503, int64(0), 1, 8, 0.5)
	f.Add(200, int64(10), 8, 8, 0.0)
	f.Add(429, int64(math.MaxInt64), 3, 5, 0.99)
	f.Fuzz(func(t *testing.T, code int, retryAfter int64, attempt, maxAttempts int, random float64) {
		if attempt < 1 || maxAttempts < 1 || maxAttempts > 20 || attempt > maxAttempts || random < 0 || random >= 1 || code < 100 || code > 999 {
			t.Skip()
		}
		r := Result{HTTPStatus: code, RetryAfter: time.Duration(retryAfter)}
		if code < 200 || code > 299 {
			r.ErrorClass = ErrorHTTPStatus
		}
		d := policy.Decide(r, attempt, maxAttempts, 0, func() float64 { return random })
		if err := Transition(StatusProcessing, d.Status); err != nil {
			t.Fatal(err)
		}
		if d.Status == StatusRetryScheduled {
			if attempt >= maxAttempts {
				t.Fatal("retry scheduled beyond the budget")
			}
			if d.Delay < policy.MinDelay || d.Delay > max(policy.MaxDelay, policy.MaxRetryAfter) {
				t.Fatalf("delay %v out of bounds", d.Delay)
			}
		}
	})
}
