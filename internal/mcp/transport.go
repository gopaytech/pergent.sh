package mcp

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/gopaytech/pergent.sh/internal/modelcheck"
)

var (
	errLinkLocal  = errors.New("link-local and cloud metadata addresses are refused")
	errPublicHTTP = errors.New("http:// works only for internal addresses")
)

// metadata holds the addresses of cloud metadata services that are not
// link-local.
var metadata = []netip.Addr{
	netip.MustParseAddr("100.100.100.200"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("fd20:ce::254"),
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"),
}

// nat64 is the prefix of an address that stands for the IPv4 address in its
// last 4 bytes: a NAT64 gateway connects to that one.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// checkAddress is the address rule for one connection. address is the IP and
// port that is about to be connected to, after the name was resolved.
func checkAddress(scheme, address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errLinkLocal // not expected: refuse what can't be checked
	}
	// A mapped address is the IPv4 address it holds, and a zone would make an
	// address differ from the ones in the list.
	addr := ap.Addr().Unmap().WithZone("")
	if nat64.Contains(addr) {
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte(b[12:]))
	}
	if addr.IsLinkLocalUnicast() || slices.Contains(metadata, addr) {
		return errLinkLocal
	}
	if scheme == "http" && modelcheck.IsPublic(addr) {
		return errPublicHTTP
	}
	return nil
}

// transport is a copy of Go's default transport for one scheme. It connects
// only where checkAddress lets it, once for each address it tries. It uses no
// proxy: a proxy would connect for it, and the check would see only the proxy.
//
// It speaks HTTP/1.1 only. There the end of a request's context closes the
// connection. Over HTTP/2, a server that sends pings and reads nothing can
// block the client's own writes, under a lock that no context ends.
func transport(scheme string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	var http1 http.Protocols
	http1.SetHTTP1(true)
	tr.Protocols = &http1
	tr.TLSNextProto = nil
	// The copy still offers HTTP/2 to a server, as the default transport set it
	// up, and Protocols does not change that.
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig.NextProtos = nil
	}
	tr.Proxy = nil
	tr.OnProxyConnectResponse = nil
	tr.GetProxyConnectHeader = nil
	// A dial function of the default transport would skip the address check.
	tr.Dial, tr.DialTLS, tr.DialTLSContext = nil, nil, nil
	tr.DialContext = (&net.Dialer{
		Timeout:   requestTimeout,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkAddress(scheme, address)
		},
	}).DialContext
	tr.MaxResponseHeaderBytes = maxHeader
	return tr
}
