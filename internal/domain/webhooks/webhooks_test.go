package webhooks

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var production = TargetPolicy{AllowedPorts: []int{443, 8443}}

func TestParseRejectsUnsafeTargets(t *testing.T) {
	for _, raw := range []string{
		"", "not a url", "/relative", "//host.com/x", "https://", "https:///x", "https:opaque",
		"http://hooks.example-shop.com/", "ftp://hooks.example-shop.com/", "file:///etc/passwd", "gopher://hooks.example-shop.com/", "javascript:alert(1)",
		"https://user@hooks.example-shop.com/", "https://user:pass@hooks.example-shop.com/", "https://hooks.example-shop.com@127.0.0.1/",
		"https://hooks.example-shop.com/#frag", "https://hooks.example-shop.com:22/", "https://hooks.example-shop.com:80/", "https://hooks.example-shop.com:/", "https://hooks.example-shop.com:99999/",
		"https://127.0.0.1/", "https://127.1/", "https://2130706433/", "https://0x7f.0.0.1/", "https://0x7f000001/", "https://0177.0.0.1/", "https://127.0.0.1./",
		"https://0.0.0.0/", "https://10.0.0.1/", "https://172.16.0.1/", "https://192.168.1.1/", "https://100.64.0.1/", "https://169.254.169.254/latest/meta-data/",
		"https://224.0.0.1/", "https://255.255.255.255/", "https://198.18.0.1/", "https://192.0.2.1/",
		"https://[::1]/", "https://[::]/", "https://[fe80::1]/", "https://[fe80::1%25eth0]/", "https://[fc00::1]/", "https://[fd00:ec2::254]/",
		"https://[::ffff:127.0.0.1]/", "https://[::ffff:8.8.8.8]/", "https://[64:ff9b::7f00:1]/", "https://[2002:7f00:1::]/", "https://[2001:db8::1]/", "https://[ff02::1]/",
		"https://localhost/", "https://LOCALHOST/", "https://foo.localhost/", "https://receiver/", "https://postgres:443/", "https://db.internal/", "https://printer.local/", "https://router.lan/",
		"https://hooks.example-shop.com./", "https://-bad.com/", "https://bad-.com/", "https://a..com/", "https://under_score.com/",
		"https://hooks.example-shop.com/\\@127.0.0.1/", "https://hooks.example-shop.com/a b", "https://hooks.example-shop.com/\r\nHost: x", "https://ｌｏｃａｌｈｏｓｔ/", "https://127。0。0。1/",
		"http://receiver:8090/", "https://" + strings.Repeat("a", 2048) + ".com/",
	} {
		if got, err := production.Parse(raw); err == nil {
			t.Errorf("accepted %q as %s", raw, got.HostPort())
		}
	}
}

func TestParseAcceptsPublicHTTPS(t *testing.T) {
	for raw, want := range map[string]string{
		"https://hooks.example-shop.com/path?q=1":  "hooks.example-shop.com:443",
		"https://HOOKS.Example-Shop.com:8443/":     "hooks.example-shop.com:8443",
		"https://xn--bcher-kva.com/":               "xn--bcher-kva.com:443",
		"https://93.184.216.34/":                   "93.184.216.34:443",
		"https://[2606:2800:220:1:248:1893::]/":    "[2606:2800:220:1:248:1893::]:443",
		"https://hooks.example-shop.com/%2e%2e/ok": "hooks.example-shop.com:443",
	} {
		got, err := production.Parse(raw)
		if err != nil || got.HostPort() != want || got.Dev {
			t.Errorf("%s: got %q, %v", raw, got.HostPort(), err)
		}
	}
}

func TestDevelopmentAllowlistIsExact(t *testing.T) {
	dev := TargetPolicy{AllowedPorts: []int{443}, DevAllowlist: []string{"receiver:8090"}}
	if got, err := dev.Parse("http://receiver:8090/ok"); err != nil || !got.Dev {
		t.Fatalf("allowlisted target refused: %v", err)
	}
	for _, raw := range []string{
		"http://receiver/", "http://receiver:8091/", "http://receiver:80/", "http://receiver.evil.com:8090/", "http://evil-receiver:8090/",
		"https://receiver:8090/", "http://user@receiver:8090/", "http://postgres:5432/", "http://127.0.0.1:8090/", "http://localhost:8090/", "https://10.0.0.1/",
	} {
		if _, err := dev.Parse(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

// FuzzParse checks the property everything else relies on: no accepted literal
// address is private, and production never accepts anything but https.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"https://a.com/", "https://127.0.0.1/", "https://[::ffff:10.0.0.1]/", "https://0x7f.1/", "http://a.com"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got, err := production.Parse(raw)
		if err != nil {
			t.Skip()
		}
		if got.URL.Scheme != "https" || got.URL.User != nil || got.Dev {
			t.Fatalf("unsafe target accepted: %q", raw)
		}
		if ip, err := netip.ParseAddr(got.Host); err == nil && !PublicAddress(ip) {
			t.Fatalf("private address accepted: %q", raw)
		}
	})
}

const (
	vectorSecret = "whsec_test_vector"
	vectorBody   = `{"hello":"world"}`
	vectorTime   = int64(1766145600)
	// printf '1766145600.{"hello":"world"}' | openssl dgst -sha256 -hmac whsec_test_vector
	vectorSignature = "a68a3584849bdfd522163699535eb09a16cf69a4f23cc0a04b5f9579dd479574"
)

func TestSignMatchesOpenSSL(t *testing.T) {
	if got := Sign(vectorTime, []byte(vectorBody), vectorSecret); got != "v1="+vectorSignature {
		t.Fatalf("got %s", got)
	}
}

func TestVerify(t *testing.T) {
	now := time.Unix(vectorTime, 0)
	good := "v1=" + vectorSignature
	check := func(secret, ts, sig, body string, at time.Time) error {
		return Verify(secret, ts, sig, []byte(body), at, 5*time.Minute)
	}
	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"valid":            {check(vectorSecret, "1766145600", good, vectorBody, now), nil},
		"within tolerance": {check(vectorSecret, "1766145600", good, vectorBody, now.Add(5*time.Minute)), nil},
		"stale":            {check(vectorSecret, "1766145600", good, vectorBody, now.Add(5*time.Minute+time.Second)), ErrTimestampStale},
		"from the future":  {check(vectorSecret, "1766145600", good, vectorBody, now.Add(-6*time.Minute)), ErrTimestampStale},
		"altered time":     {check(vectorSecret, "1766145601", good, vectorBody, now), ErrSignatureMismatch},
		"altered body":     {check(vectorSecret, "1766145600", good, vectorBody+" ", now), ErrSignatureMismatch},
		"wrong secret":     {check("whsec_other", "1766145600", good, vectorBody, now), ErrSignatureMismatch},
		"no timestamp":     {check(vectorSecret, "", good, vectorBody, now), ErrTimestampInvalid},
		"no signature":     {check(vectorSecret, "1766145600", "", vectorBody, now), ErrSignatureMismatch},
		"unknown scheme":   {check(vectorSecret, "1766145600", "v0="+vectorSignature, vectorBody, now), ErrSignatureMismatch},
		"truncated":        {check(vectorSecret, "1766145600", good[:20], vectorBody, now), ErrSignatureMismatch},
	} {
		if !errors.Is(tc.err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, tc.err, tc.want)
		}
	}
}

func TestRotationOverlapVerifiesWithEitherSecret(t *testing.T) {
	now := time.Unix(vectorTime, 0)
	header := Sign(vectorTime, []byte(vectorBody), "new", "old")
	if strings.Count(header, "v1=") != 2 {
		t.Fatalf("expected two signatures in %q", header)
	}
	for _, secret := range []string{"new", "old"} {
		if err := Verify(secret, "1766145600", header, []byte(vectorBody), now, time.Minute); err != nil {
			t.Errorf("%s: %v", secret, err)
		}
	}
	if err := Verify("other", "1766145600", header, []byte(vectorBody), now, time.Minute); err == nil {
		t.Error("an unrelated secret must not verify")
	}
}
