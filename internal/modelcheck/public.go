package modelcheck

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrPort means a team maintainer's test goes to a port other than 80 or 443.
var ErrPort = errors.New("a team maintainer can test only ports 80 and 443")

// errNotPublic is what the public-only dialer returns for an address that is
// not public. Run answers it with reasonNotPublic and no error text.
var errNotPublic = errors.New("not a public address")

// errNotPort is what the public-only dialer returns for a port other than 80
// or 443. CheckPort refuses such a URL first; this check is behind it. Run
// answers it with reasonNotPort and no error text.
var errNotPort = errors.New("not port 80 or 443")

const (
	reasonNotPublic = "not a public address"
	reasonNotPort   = "not port 80 or 443"
)

// CheckPort returns ErrPort unless req goes to port 80 or 443. A URL with no
// port uses its scheme's: 80 for http, 443 for https.
func CheckPort(req *http.Request) error {
	port := req.URL.Port()
	if port == "" {
		switch req.URL.Scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	if port == "80" || port == "443" {
		return nil
	}
	return ErrPort
}

// notPublic lists the ranges that IsPublic refuses beyond what netip names:
// "this network", shared address space (CGNAT), IETF protocol assignments,
// benchmarking, reserved (with the broadcast address), IPv4-compatible IPv6,
// NAT64, 6to4 and the old IPv6 site-local range. IPv4-compatible, NAT64 and
// 6to4 carry an IPv4 address that may be private.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// IsPublic reports whether addr is a public unicast address. An IPv4-mapped
// IPv6 address is judged by its IPv4 address.
func IsPublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// publicControl is the Control of the public-only dialer. It runs after the
// name is resolved, once for each address the dialer tries, so a name that
// resolves to a private address (or changes to one) is refused too. It also
// refuses a port other than 80 or 443, behind CheckPort.
func publicControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublic(ap.Addr()) {
		return errNotPublic
	}
	if p := ap.Port(); p != 80 && p != 443 {
		return errNotPort
	}
	return nil
}

// PublicOnly is Client(base) that connects only to public addresses. Its
// transport is a copy of base's (http.DefaultTransport when base has none of
// type *http.Transport) that never uses a proxy: a proxy would connect for
// it, and the address check would see only the proxy.
func PublicOnly(base *http.Client) *http.Client {
	c := Client(base)
	tr, ok := base.Transport.(*http.Transport)
	if !ok {
		tr = http.DefaultTransport.(*http.Transport)
	}
	tr = tr.Clone()
	// A TLSNextProto map set up by x/net/http2 holds that package's
	// connection pool, which base's transport shares; with nil this transport
	// sets up HTTP/2 with a pool of its own.
	tr.TLSNextProto = nil
	tr.Proxy = nil
	tr.OnProxyConnectResponse = nil
	tr.GetProxyConnectHeader = nil
	// A dial function of base's would skip the address check.
	tr.Dial, tr.DialTLS, tr.DialTLSContext = nil, nil, nil
	tr.DialContext = (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: publicControl}).DialContext
	c.Transport = tr
	return c
}
