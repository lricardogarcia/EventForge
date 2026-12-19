package httpout

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// host is covered by httptest's built-in certificate (*.example.com is not, but
// example.com is), yet "example" is only blocked as a TLD, so it parses.
const host = "example.com"

type resolver struct {
	answers [][]string // one per lookup; the last one repeats
	calls   atomic.Int32
}

func (r *resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	i := int(r.calls.Add(1)) - 1
	ans := r.answers[min(i, len(r.answers)-1)]
	out := make([]netip.Addr, len(ans))
	for i, a := range ans {
		out[i] = netip.MustParseAddr(a)
	}
	return out, nil
}

// fixture sends to a local TLS server while pretending it lives at a public
// address: dialled records what the sender tried to connect to.
type fixture struct {
	sender  *Sender
	dialled []string
	hits    atomic.Int32
}

// lateTransport hands over a response after the deadline, as net/http can when
// the receiver reacts to the connection being closed.
type lateTransport struct{}

func (lateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

func newFixture(t *testing.T, r *resolver, h http.HandlerFunc) *fixture {
	t.Helper()
	f := &fixture{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.hits.Add(1); h(w, r) }))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	f.sender = New(Options{
		Policy: webhooks.TargetPolicy{AllowedPorts: []int{443}}, Timeout: 500 * time.Millisecond, ConnectTimeout: 300 * time.Millisecond, MaxResponseBytes: 1024,
		Resolver: r, TLS: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			f.dialled = append(f.dialled, address)
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	})
	return f
}

func (f *fixture) send(url string) deliveries.Result {
	return f.sender.Send(context.Background(), Request{URL: url, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{}`)})
}

func TestDialsTheValidatedAddressAndVerifiesTheName(t *testing.T) {
	var gotHost, gotSNI, gotBody string
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotHost, gotSNI, gotBody = r.Host, r.TLS.ServerName, string(b)
		w.WriteHeader(http.StatusNoContent)
	})
	res := f.send("https://" + host + "/hook")
	if !res.Succeeded() || res.HTTPStatus != 204 {
		t.Fatalf("got %+v", res)
	}
	if len(f.dialled) != 1 || f.dialled[0] != "93.184.216.34:443" {
		t.Fatalf("dialled %v", f.dialled)
	}
	if gotHost != host || gotSNI != host || gotBody != "{}" {
		t.Fatalf("host %q, SNI %q, body %q", gotHost, gotSNI, gotBody)
	}
}

func TestCertificateMustMatchTheName(t *testing.T) {
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(http.ResponseWriter, *http.Request) {})
	if res := f.send("https://not-in-the-certificate.com/"); res.ErrorClass != deliveries.ErrorTLS || f.hits.Load() != 0 {
		t.Fatalf("got %+v", res)
	}
}

func TestBlocksNamesResolvingInside(t *testing.T) {
	for name, answers := range map[string][]string{
		"loopback": {"127.0.0.1"}, "metadata": {"169.254.169.254"}, "rfc1918": {"10.0.0.1"}, "ipv6 loopback": {"::1"}, "ula": {"fd00:ec2::254"},
		"mapped": {"::ffff:127.0.0.1"}, "nat64": {"64:ff9b::a9fe:a9fe"}, "one bad among good": {"93.184.216.34", "10.0.0.1"}, "cgnat": {"100.64.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, &resolver{answers: [][]string{answers}}, func(http.ResponseWriter, *http.Request) {})
			res := f.send("https://" + host + "/")
			if res.ErrorClass != deliveries.ErrorBlockedTarget || len(f.dialled) != 0 || f.hits.Load() != 0 {
				t.Fatalf("got %+v, dialled %v", res, f.dialled)
			}
			if res.Retryable() || strings.Contains(res.ErrorMessage, answers[0]) {
				t.Fatalf("must be terminal and must not disclose the address: %+v", res)
			}
		})
	}
}

func TestRebindingHasNothingToRebind(t *testing.T) {
	// The second lookup would point inside; it must never be used.
	r := &resolver{answers: [][]string{{"93.184.216.34"}, {"127.0.0.1"}}}
	f := newFixture(t, r, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Connection", "close") })
	if res := f.send("https://" + host + "/"); !res.Succeeded() || r.calls.Load() != 1 || f.dialled[0] != "93.184.216.34:443" {
		t.Fatalf("got %+v after %d lookups, dialled %v", res, r.calls.Load(), f.dialled)
	}
	if res := f.send("https://" + host + "/"); res.ErrorClass != deliveries.ErrorBlockedTarget || len(f.dialled) != 1 {
		t.Fatalf("a later attempt must be re-validated: %+v, dialled %v", res, f.dialled)
	}
}

func TestRedirectsAreNeverFollowed(t *testing.T) {
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusTemporaryRedirect)
	})
	res := f.send("https://" + host + "/")
	if res.ErrorClass != deliveries.ErrorRedirect || res.HTTPStatus != 307 || res.Retryable() || f.hits.Load() != 1 || len(f.dialled) != 1 {
		t.Fatalf("got %+v, %d hits", res, f.hits.Load())
	}
}

func TestUnsafeURLsNeverReachTheNetwork(t *testing.T) {
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(http.ResponseWriter, *http.Request) {})
	for _, u := range []string{"http://example.com/", "https://127.0.0.1/", "https://[::1]/", "https://u:p@example.com/", "ftp://example.com/", "http://receiver:8090/"} {
		if res := f.send(u); res.ErrorClass != deliveries.ErrorBlockedTarget {
			t.Errorf("%s: got %+v", u, res)
		}
	}
	if len(f.dialled) != 0 {
		t.Fatalf("dialled %v", f.dialled)
	}
}

func TestProxyEnvironmentIsIgnored(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(http.ResponseWriter, *http.Request) {})
	if res := f.send("https://" + host + "/"); !res.Succeeded() {
		t.Fatalf("got %+v", res)
	}
}

func TestTimeoutsAndSizeLimits(t *testing.T) {
	public := &resolver{answers: [][]string{{"93.184.216.34"}}}
	t.Run("slow headers", func(t *testing.T) {
		f := newFixture(t, public, func(_ http.ResponseWriter, r *http.Request) {
			// The server only notices a closed connection once the body was read.
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		})
		if res := f.send("https://" + host + "/"); res.ErrorClass != deliveries.ErrorTimeout || res.Duration > 2*time.Second {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("answer provoked by the timeout", func(t *testing.T) {
		// A handler that gives up when its client leaves ends with an implicit
		// 200, although its work was not done.
		f := newFixture(t, public, func(http.ResponseWriter, *http.Request) {})
		f.sender.client.Transport = lateTransport{}
		if res := f.send("https://" + host + "/"); res.ErrorClass != deliveries.ErrorTimeout || !res.Retryable() {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("endless body", func(t *testing.T) {
		f := newFixture(t, public, func(w http.ResponseWriter, _ *http.Request) {
			for {
				if _, err := w.Write(make([]byte, 4096)); err != nil {
					return
				}
			}
		})
		if res := f.send("https://" + host + "/"); !res.Succeeded() || res.ResponseBytes != 1024 {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("huge headers", func(t *testing.T) {
		f := newFixture(t, public, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Big", strings.Repeat("a", 1<<20)) })
		if res := f.send("https://" + host + "/"); res.Succeeded() || !res.Retryable() {
			t.Fatalf("got %+v", res)
		}
	})
}

func TestRetryAfterIsReported(t *testing.T) {
	f := newFixture(t, &resolver{answers: [][]string{{"93.184.216.34"}}}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if res := f.send("https://" + host + "/"); res.RetryAfter != 7*time.Second || res.ErrorClass != deliveries.ErrorHTTPStatus || !res.Retryable() {
		t.Fatalf("got %+v", res)
	}
}
