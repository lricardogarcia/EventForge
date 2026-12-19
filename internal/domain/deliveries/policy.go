package deliveries

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrorClass is a bounded vocabulary describing why an attempt failed.
type ErrorClass string

// Error classes. Keep in sync with docs/delivery-semantics.md.
const (
	ErrorNone             ErrorClass = ""
	ErrorHTTPStatus       ErrorClass = "http_status"
	ErrorTimeout          ErrorClass = "timeout"
	ErrorDNS              ErrorClass = "dns"
	ErrorConnection       ErrorClass = "connection"
	ErrorTLS              ErrorClass = "tls"
	ErrorBlockedTarget    ErrorClass = "blocked_target"
	ErrorRedirect         ErrorClass = "redirect_refused"
	ErrorEndpointInactive ErrorClass = "endpoint_inactive"
	ErrorInternal         ErrorClass = "internal"
	ErrorLeaseExpired     ErrorClass = "lease_expired"
)

// Result is what one attempt observed.
type Result struct {
	HTTPStatus          int // 0 when no response was received
	ErrorClass          ErrorClass
	ErrorMessage        string // sanitised, bounded
	RetryAfter          time.Duration
	Duration            time.Duration
	ResponseContentType string
	ResponseBytes       int64
}

// Succeeded reports a 2xx response.
func (r Result) Succeeded() bool {
	return r.ErrorClass == ErrorNone && r.HTTPStatus >= 200 && r.HTTPStatus <= 299
}

// Retryable reports whether another attempt could plausibly succeed.
func (r Result) Retryable() bool {
	switch r.ErrorClass {
	case ErrorTimeout, ErrorDNS, ErrorConnection, ErrorTLS, ErrorInternal, ErrorLeaseExpired:
		return true
	case ErrorHTTPStatus:
		return r.HTTPStatus == http.StatusRequestTimeout || r.HTTPStatus == http.StatusTooManyRequests || r.HTTPStatus >= 500
	}
	return false
}

// RetryPolicy computes capped exponential backoff with full jitter.
type RetryPolicy struct {
	MinDelay      time.Duration // lower bound, prevents hot loops
	BaseDelay     time.Duration // ceiling of the first retry's jitter window
	MaxDelay      time.Duration // ceiling of every jitter window
	MaxRetryAfter time.Duration // cap applied to a receiver's Retry-After
	MaxAge        time.Duration // 0 disables the age limit
}

// Validate rejects contradictory settings.
func (p RetryPolicy) Validate() error {
	if p.MinDelay <= 0 || p.BaseDelay < p.MinDelay || p.MaxDelay < p.BaseDelay || p.MaxRetryAfter < 0 || p.MaxAge < 0 {
		return errors.New("retry policy requires 0 < min <= base <= max and non-negative limits")
	}
	return nil
}

// Backoff returns the delay after the given failed attempt (1-based). random
// must return a value in [0,1).
func (p RetryPolicy) Backoff(attempt int, random func() float64) time.Duration {
	ceiling := float64(p.BaseDelay) * math.Pow(2, float64(max(attempt, 1)-1))
	ceiling = math.Min(ceiling, float64(p.MaxDelay))
	return max(p.MinDelay, time.Duration(random()*ceiling))
}

// Decision is the next state of a delivery after an attempt.
type Decision struct {
	Status Status
	Delay  time.Duration // only for StatusRetryScheduled
}

// Decide maps an attempt outcome onto the state machine.
func (p RetryPolicy) Decide(r Result, attempt, maxAttempts int, age time.Duration, random func() float64) Decision {
	switch {
	case r.Succeeded():
		return Decision{Status: StatusSucceeded}
	case !r.Retryable():
		return Decision{Status: StatusFailedTerminal}
	case attempt >= maxAttempts:
		return Decision{Status: StatusDeadLettered}
	}
	delay := p.Backoff(attempt, random)
	if r.RetryAfter > 0 {
		delay = max(delay, min(r.RetryAfter, p.MaxRetryAfter))
	}
	if p.MaxAge > 0 && age+delay > p.MaxAge {
		return Decision{Status: StatusDeadLettered}
	}
	return Decision{Status: StatusRetryScheduled, Delay: delay}
}

// ParseRetryAfter understands both forms allowed by RFC 9110. Invalid or past
// values yield zero.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		if secs > int64(math.MaxInt64/time.Second) {
			return math.MaxInt64
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
