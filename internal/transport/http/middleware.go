package http

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"

	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/platform/logger"
)

type principalKey struct{}

func principal(r *http.Request) application.Principal {
	p, _ := r.Context().Value(principalKey{}).(application.Principal)
	p.RequestID = logger.RequestID(r.Context())
	return p
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{8,64}$`)

// requestContext assigns a request ID. A well-formed client value is kept so
// that callers can correlate their own logs.
func (s *server) requestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !requestIDPattern.MatchString(id) {
			id = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(logger.WithRequestID(r.Context(), id)))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// observe records one span, one duration sample and one log line per request.
// Bodies, query strings and credentials are never logged.
func (s *server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := telemetry.WithTraceparent(r.Context(), r.Header.Get("traceparent"))
		ctx, span := telemetry.Tracer().Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		rec := &statusRecorder{ResponseWriter: w}
		r = r.WithContext(ctx)
		next.ServeHTTP(rec, r)

		route := chi.RouteContext(ctx).RoutePattern()
		if route == "" {
			route = "unmatched"
		}
		elapsed := time.Since(start)
		span.SetName(r.Method + " " + route)
		span.SetAttributes(attribute.String("http.route", route), attribute.Int("http.response.status_code", rec.status),
			attribute.String("eventforge.request_id", logger.RequestID(ctx)))
		if rec.status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(rec.status))
		}
		s.Metrics.HTTPDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(
			attribute.String("method", r.Method), attribute.String("route", route), attribute.Int("status", rec.status)))
		if strings.HasPrefix(route, "/health/") {
			return
		}
		s.Log.InfoContext(ctx, "request", "method", r.Method, "route", route, "status", rec.status, "duration_ms", elapsed.Milliseconds())
	})
}

func (s *server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.Log.ErrorContext(r.Context(), "panic", "value", v, "stack", string(debug.Stack()))
				s.writeError(w, r, http.StatusInternalServerError, "internal", "an unexpected error occurred", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Cross-Origin-Resource-Policy", "same-site")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// cors answers for explicitly configured origins only.
func (s *server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && slices.Contains(s.AllowedOrigins, origin)
		w.Header().Add("Vary", "Origin")
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id, Retry-After")
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			if allowed {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key, X-Request-Id")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitRequest bounds body size and total processing time.
func (s *server) limitRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, s.MaxBodyBytes)
		ctx, cancel := context.WithTimeout(r.Context(), s.RequestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// trustedOrigin implements CSRF protection for cookie-authenticated writes.
// Browsers always attach Origin to such requests and scripts cannot forge it.
func (s *server) trustedOrigin(r *http.Request) bool {
	return slices.Contains(s.AllowedOrigins, r.Header.Get("Origin"))
}

func (s *server) requireTrustedOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.trustedOrigin(r) {
			s.writeError(w, r, http.StatusForbidden, "origin_not_allowed", "the Origin header is missing or not allowed", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate resolves a bearer API key or a session cookie. A request that
// presents a bearer token is never downgraded to cookie authentication.
func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p application.Principal
		if h := r.Header.Get("Authorization"); h != "" {
			scheme, token, _ := strings.Cut(h, " ")
			if !strings.EqualFold(scheme, "Bearer") {
				s.fail(w, r, domain.ErrUnauthenticated)
				return
			}
			key, err := s.Auth.APIKey(r.Context(), strings.TrimSpace(token))
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if !s.limiter.allow(key.ID.String()) {
				s.fail(w, r, domain.ErrRateLimited)
				return
			}
			p.Key = &key
		} else {
			token := s.sessionToken(r)
			if token == "" {
				s.fail(w, r, domain.ErrUnauthenticated)
				return
			}
			session, err := s.Auth.Session(r.Context(), token)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.trustedOrigin(r) {
				s.writeError(w, r, http.StatusForbidden, "origin_not_allowed", "the Origin header is missing or not allowed", nil)
				return
			}
			if !s.limiter.allow(session.ID.String()) {
				s.fail(w, r, domain.ErrRateLimited)
				return
			}
			p.Session = &session
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// clientIP returns the peer address, or the last address in X-Forwarded-For
// that was not added by a trusted proxy.
func (s *server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	trusted := func(a netip.Addr) bool {
		return slices.ContainsFunc(s.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	ip = ip.Unmap()
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && trusted(ip); i-- {
		next, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = next.Unmap()
	}
	return ip.String()
}

// RateLimit configures the per-credential token bucket.
type RateLimit struct {
	PerSecond int
	Burst     int
}

// keyedLimiter holds one token bucket per credential, in memory. Limits apply
// per API replica; only authenticated credentials get a bucket, so the map
// cannot be inflated by anonymous traffic.
type keyedLimiter struct {
	cfg       RateLimit
	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	limiter *rate.Limiter
	seen    time.Time
}

func newKeyedLimiter(cfg RateLimit) *keyedLimiter {
	return &keyedLimiter{cfg: cfg, buckets: make(map[string]*bucket), lastSweep: time.Now()}
}

func (l *keyedLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{limiter: rate.NewLimiter(rate.Limit(l.cfg.PerSecond), l.cfg.Burst)}
		l.buckets[key] = b
	}
	b.seen = now
	return b.limiter.AllowN(now, 1)
}
