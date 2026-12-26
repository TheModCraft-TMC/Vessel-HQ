package ssrf

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrDestinationRefused is returned when a public-only transport is asked to
// connect to a loopback, private, link-local or otherwise non-public address.
var ErrDestinationRefused = errors.New("ssrf: destination is not a public address")

// nonPublicPrefixes are special-purpose ranges that netip does not classify as
// private, loopback or link-local but that must never be reached either:
// shared address space (which holds some cloud metadata services), benchmark,
// documentation and reserved ranges, and IPv6 transition prefixes that embed an
// IPv4 address.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("168.63.129.16/32"), // Azure host endpoint (metadata, DNS, health)
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),           // IPv4-compatible
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), // NOSONAR S1313: SSRF blocklist entry, never dialed; see SECURITY_REVIEWS.md #378.
	netip.MustParsePrefix("100::/64"),       // NOSONAR S1313: SSRF blocklist entry, never dialed; see SECURITY_REVIEWS.md #379.
	netip.MustParsePrefix("2001::/32"),      // NOSONAR S1313: SSRF blocklist entry, never dialed; see SECURITY_REVIEWS.md #380.
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // NOSONAR S1313: SSRF blocklist entry, never dialed; see SECURITY_REVIEWS.md #381.
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fec0::/10"), // NOSONAR S1313: SSRF blocklist entry, never dialed; see SECURITY_REVIEWS.md #382.
}

// IsPublicAddr reports whether addr is a globally routable unicast address.
// Loopback, private, link-local (including 169.254.169.254), unspecified,
// multicast, special-purpose and zoned addresses are not public.
func IsPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}

	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}

	return true
}

// NewPublicTransport creates a transport for user-supplied destinations that
// must only ever be public internet hosts, such as notification webhooks.
//
// Unlike NewTransport it refuses non-public addresses regardless of the
// allowlist mode, which defaults to off. The check runs on the address each
// connection is actually made to, so DNS rebinding cannot bypass it. When the
// allowlist is active it applies in addition. Proxies are not used: a proxy
// would hide the real destination from the check.
func NewPublicTransport() *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil

	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: publicOnlyControl}
	dial := dialer.DialContext
	if d := globalDialer.Load(); d != nil {
		dial = (&safeDialer{service: d.service, base: dial}).DialContext
	}
	base.DialContext = dial

	return base
}

func publicOnlyControl(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublicAddr(addrPort.Addr()) {
		return ErrDestinationRefused
	}

	return nil
}
