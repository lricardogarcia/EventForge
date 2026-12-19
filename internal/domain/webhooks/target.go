package webhooks

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// TargetPolicy decides which webhook URLs and addresses may be contacted.
type TargetPolicy struct {
	AllowedPorts []int
	// DevAllowlist holds exact host:port pairs reachable over plain HTTP on
	// private addresses. Configuration guarantees it is empty in production.
	DevAllowlist []string
}

// Target is a validated destination.
type Target struct {
	URL  *url.URL
	Host string // without port
	Port int
	Dev  bool // matched the development allowlist
}

// HostPort formats the target for dialing.
func (t Target) HostPort() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

// blockedSuffixes are names that only resolve inside private networks or are
// reserved by RFC 6761 and friends.
var blockedSuffixes = []string{"localhost", "local", "internal", "intranet", "lan", "home.arpa", "localdomain", "test", "example", "invalid", "onion"}

// Parse applies every check that needs no name resolution. The outbound dialer
// repeats the address checks on the addresses it actually connects to.
func (p TargetPolicy) Parse(raw string) (Target, error) {
	if len(raw) == 0 || len(raw) > 2048 {
		return Target{}, domain.Invalid("url", "must be 1-2048 characters")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r >= 0x7f || r == '\\' }) {
		return Target{}, domain.Invalid("url", "must contain only visible ASCII characters; use punycode for international names")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return Target{}, domain.Invalid("url", "must be an absolute URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Target{}, domain.Invalid("url", "must use https")
	}
	if u.User != nil {
		return Target{}, domain.Invalid("url", "must not contain credentials")
	}
	if strings.Contains(raw, "#") {
		return Target{}, domain.Invalid("url", "must not contain a fragment")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" {
		if slices.Contains(p.DevAllowlist, strings.ToLower(u.Host)) {
			port, _ := strconv.Atoi(u.Port())
			return Target{URL: u, Host: host, Port: port, Dev: true}, nil
		}
		return Target{}, domain.Invalid("url", "must use https")
	}
	port := 443
	if ps := u.Port(); ps != "" {
		if port, err = strconv.Atoi(ps); err != nil {
			return Target{}, domain.Invalid("url", "has an invalid port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return Target{}, domain.Invalid("url", "has an empty port")
	}
	if !slices.Contains(p.AllowedPorts, port) {
		return Target{}, domain.Invalid("url", "port %d is not allowed", port)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !PublicAddress(ip) {
			return Target{}, domain.Invalid("url", "must not point to a private, loopback or reserved address")
		}
		return Target{URL: u, Host: host, Port: port}, nil
	}
	if err := validateHostname(host); err != nil {
		return Target{}, err
	}
	return Target{URL: u, Host: host, Port: port}, nil
}

func validateHostname(host string) error {
	if len(host) > 253 || !strings.Contains(host, ".") || strings.HasSuffix(host, ".") {
		return domain.Invalid("url", "must use a fully qualified public host name")
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' ||
			strings.ContainsFunc(l, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' }) {
			return domain.Invalid("url", "has an invalid host name")
		}
	}
	// Rejects the decimal, octal and hexadecimal IPv4 spellings that some
	// resolvers accept (127.1, 0x7f.1, 0177.0.0.1): no public TLD is numeric.
	if last := labels[len(labels)-1]; last[0] >= '0' && last[0] <= '9' {
		return domain.Invalid("url", "has an invalid host name")
	}
	for _, s := range blockedSuffixes {
		if strings.HasSuffix(host, "."+s) {
			return domain.Invalid("url", "must use a public host name")
		}
	}
	return nil
}

// blockedPrefixes lists the ranges that are not globally routable unicast, per
// the IANA special-purpose registries, plus the translation prefixes that can
// smuggle a private IPv4 address inside an IPv6 one.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.31.196.0/24", "192.52.193.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"192.175.48.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
)

// globalUnicastV6 is the only IPv6 block delegated for public use. Requiring it
// excludes ::1, fc00::/7, fe80::/10, ff00::/8 and 64:ff9b::/96 (NAT64).
var globalUnicastV6 = netip.MustParsePrefix("2000::/3")

// PublicAddress reports whether ip is globally routable unicast. IPv4-mapped
// IPv6 and zone-scoped addresses are always refused.
func PublicAddress(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() {
		return false
	}
	if ip.Is6() && !globalUnicastV6.Contains(ip) {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func mustPrefixes(in ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(in))
	for i, s := range in {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}
