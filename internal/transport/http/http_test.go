package http

import (
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application/queries"
)

func TestClientIPTrustsOnlyConfiguredProxies(t *testing.T) {
	s := &server{Deps: Deps{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}
	for name, tc := range map[string]struct{ peer, forwarded, want string }{
		"direct":                {"198.51.100.7:1234", "", "198.51.100.7"},
		"spoofed by a client":   {"198.51.100.7:1234", "1.1.1.1", "198.51.100.7"},
		"behind a proxy":        {"10.0.0.2:1234", "198.51.100.7", "198.51.100.7"},
		"client adds an entry":  {"10.0.0.2:1234", "1.1.1.1, 198.51.100.7", "198.51.100.7"},
		"two trusted proxies":   {"10.0.0.2:1234", "198.51.100.7, 10.0.0.3", "198.51.100.7"},
		"garbage from a client": {"10.0.0.2:1234", "nonsense", "10.0.0.2"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		r.RemoteAddr = tc.peer
		if tc.forwarded != "" {
			r.Header.Set("X-Forwarded-For", tc.forwarded)
		}
		if got := s.clientIP(r); got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestLimiterIsPerCredential(t *testing.T) {
	l := newKeyedLimiter(RateLimit{PerSecond: 1, Burst: 2})
	if first, second, third := l.allow("a"), l.allow("a"), l.allow("a"); !first || !second || third {
		t.Fatal("burst not enforced")
	}
	if !l.allow("b") {
		t.Fatal("credentials must not share a bucket")
	}
}

func TestCursorRoundTrip(t *testing.T) {
	c := queries.Cursor{At: time.Date(2026, 12, 19, 1, 2, 3, 456789000, time.UTC), ID: uuid.New()}
	got, err := queries.DecodeCursor(c.Encode())
	if err != nil || !got.At.Equal(c.At) || got.ID != c.ID {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"x", "AAAA", c.Encode() + "AA", "____________________________________"} {
		if _, err := queries.DecodeCursor(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
