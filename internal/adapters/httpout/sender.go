// Package httpout sends webhook requests to untrusted, user-supplied URLs. It
// is the only place in EventForge that opens outbound HTTP connections, and it
// enforces the SSRF policy on the address that is actually dialled.
package httpout

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// Resolver looks up host addresses. net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DialFunc opens a TCP connection to an already approved ip:port.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Options configures a Sender. Resolver, Dial and TLS exist for tests.
type Options struct {
	Policy           webhooks.TargetPolicy
	Timeout          time.Duration // whole request, including reading the response
	ConnectTimeout   time.Duration // DNS plus TCP connect, and TLS handshake
	MaxResponseBytes int64
	Resolver         Resolver
	Dial             DialFunc
	TLS              *tls.Config
}

// Sender performs signed webhook requests.
type Sender struct {
	opts   Options
	client *http.Client
}

var (
	errBlocked = errors.New("target resolves to a private, loopback or reserved address")
	errDNS     = errors.New("name resolution failed")
)

type targetKey struct{}

// New builds a Sender.
func New(o Options) *Sender {
	if o.Resolver == nil {
		o.Resolver = net.DefaultResolver
	}
	if o.Dial == nil {
		o.Dial = (&net.Dialer{Timeout: o.ConnectTimeout, ControlContext: refuseNonTCP}).DialContext
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.TLS != nil {
		tlsConfig = o.TLS
	}
	s := &Sender{opts: o}
	s.client = &http.Client{
		// Redirects could lead anywhere, including inside the network.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                  nil, // never honour HTTP_PROXY: it would bypass the dial checks
			DialContext:            s.dial,
			TLSClientConfig:        tlsConfig,
			TLSHandshakeTimeout:    o.ConnectTimeout,
			MaxResponseHeaderBytes: 32 << 10,
			MaxIdleConnsPerHost:    4,
			MaxIdleConns:           100,
			IdleConnTimeout:        30 * time.Second,
			DisableCompression:     true, // keeps the response byte cap meaningful
			ForceAttemptHTTP2:      true,
		},
	}
	return s
}

func refuseNonTCP(_ context.Context, network, _ string, _ syscall.RawConn) error {
	if !strings.HasPrefix(network, "tcp") {
		return errBlocked
	}
	return nil
}

// dial resolves the host, validates every answer and connects to one of the
// validated addresses. The host name is never resolved a second time, so a DNS
// rebinding server has nothing to rebind. TLS still verifies the original name.
func (s *Sender) dial(ctx context.Context, network, address string) (net.Conn, error) {
	target, ok := ctx.Value(targetKey{}).(webhooks.Target)
	if !ok {
		return nil, errBlocked
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.ConnectTimeout)
	defer cancel()

	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(target.Host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = s.opts.Resolver.LookupNetIP(ctx, "ip", target.Host)
		if err != nil || len(addrs) == 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errDNS
		}
	}
	for i, ip := range addrs {
		// Go's resolver reports IPv4 answers in 4-in-6 form on some paths; that
		// is a representation detail. A mapped address in a AAAA record
		// unmaps to its IPv4 form and is judged as such.
		addrs[i] = ip.Unmap()
		if !target.Dev && !webhooks.PublicAddress(addrs[i]) {
			return nil, errBlocked // one bad answer condemns the whole name
		}
	}
	var lastErr error
	for _, ip := range addrs[:min(len(addrs), 4)] {
		conn, err := s.opts.Dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Request is one webhook call.
type Request struct {
	URL    string
	Header http.Header
	Body   []byte
}

// Send performs the request and classifies the outcome. It never returns an
// error: every failure is an attempt result.
func (s *Sender) Send(ctx context.Context, r Request) deliveries.Result {
	start := time.Now()
	res := s.send(ctx, r)
	res.Duration = time.Since(start)
	return res
}

func (s *Sender) send(ctx context.Context, r Request) deliveries.Result {
	// Re-validated on every attempt: policy may have changed since creation.
	target, err := s.opts.Policy.Parse(r.URL)
	if err != nil {
		return deliveries.Result{ErrorClass: deliveries.ErrorBlockedTarget, ErrorMessage: "target URL is not allowed by the outbound policy"}
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(context.WithValue(ctx, targetKey{}, target), http.MethodPost, target.URL.String(), bytes.NewReader(r.Body))
	if err != nil {
		return deliveries.Result{ErrorClass: deliveries.ErrorInternal, ErrorMessage: "request could not be built"}
	}
	req.Header = r.Header.Clone()
	req.Header.Set("User-Agent", "EventForge/1.0")

	resp, err := s.client.Do(req)
	if err != nil {
		return classify(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := ctx.Err(); err != nil {
		// net/http may return an answer that the receiver sent because the
		// connection was being closed. Servers commonly answer 200 when a
		// handler gives up that way, so it proves nothing: try again.
		return classify(err)
	}

	res := deliveries.Result{HTTPStatus: resp.StatusCode, ResponseContentType: printable(resp.Header.Get("Content-Type"), 200)}
	// The body is discarded, not stored: persisting it would turn EventForge
	// into a read primitive for whatever the URL points at. Receivers signal
	// success through the status line, so a truncated body is not an error.
	res.ResponseBytes, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, s.opts.MaxResponseBytes))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
	case resp.StatusCode >= 300 && resp.StatusCode <= 399:
		res.ErrorClass, res.ErrorMessage = deliveries.ErrorRedirect, fmt.Sprintf("receiver answered %d; redirects are never followed", resp.StatusCode)
	default:
		res.ErrorClass, res.ErrorMessage = deliveries.ErrorHTTPStatus, fmt.Sprintf("receiver answered %d", resp.StatusCode)
		res.RetryAfter = deliveries.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return res
}

// classify maps transport failures to a bounded vocabulary. Raw error strings
// are not persisted because they can contain internal addresses.
func classify(err error) deliveries.Result {
	var (
		certErr   *tls.CertificateVerificationError
		recordErr tls.RecordHeaderError
		alertErr  tls.AlertError
		netErr    net.Error
	)
	r := func(c deliveries.ErrorClass, msg string) deliveries.Result {
		return deliveries.Result{ErrorClass: c, ErrorMessage: msg}
	}
	switch {
	case errors.Is(err, errBlocked):
		return r(deliveries.ErrorBlockedTarget, errBlocked.Error())
	case errors.Is(err, errDNS):
		return r(deliveries.ErrorDNS, "host name could not be resolved")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return r(deliveries.ErrorTimeout, "request timed out")
	case errors.As(err, &certErr):
		return r(deliveries.ErrorTLS, "TLS certificate verification failed")
	case errors.As(err, &recordErr), errors.As(err, &alertErr), strings.Contains(err.Error(), "tls:"):
		return r(deliveries.ErrorTLS, "TLS handshake failed")
	case errors.Is(err, syscall.ECONNREFUSED):
		return r(deliveries.ErrorConnection, "connection refused")
	case errors.Is(err, context.Canceled):
		return r(deliveries.ErrorInternal, "attempt cancelled by worker shutdown")
	}
	return r(deliveries.ErrorConnection, "connection failed")
}

func printable(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
	return s[:min(len(s), limit)]
}
