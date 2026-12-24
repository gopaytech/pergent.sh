package mcp

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"syscall"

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
// Each request has a connection of its own (a conn), and it speaks HTTP/1.1
// only. Over HTTP/2, a server that sends pings and reads nothing can block the
// client's own writes, under a lock that no context ends.
func transport(scheme string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	var http1 http.Protocols
	http1.SetHTTP1(true)
	tr.Protocols = &http1
	tr.TLSNextProto = nil
	tr.Proxy = nil
	tr.OnProxyConnectResponse = nil
	tr.GetProxyConnectHeader = nil
	// A dial function of the default transport would skip the address check.
	tr.Dial, tr.DialTLS = nil, nil
	dialer := &net.Dialer{
		Timeout: requestTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkAddress(scheme, address)
		},
	}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		raw, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return newConn(raw, raw), nil
	}
	// The handshake is done here and not by net/http, so that conn is above TLS.
	tr.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		raw, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		cfg := &tls.Config{}
		if tr.TLSClientConfig != nil {
			cfg = tr.TLSClientConfig.Clone()
		}
		cfg.NextProtos = nil // the copy of the default transport offers HTTP/2
		cfg.ServerName, _, _ = net.SplitHostPort(address)
		secure := tls.Client(raw, cfg)
		// The context of a dial has no time limit.
		ctx, cancel := context.WithTimeout(ctx, tr.TLSHandshakeTimeout)
		defer cancel()
		if err := secure.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		return newConn(secure, raw), nil
	}
	tr.MaxResponseHeaderBytes = maxHeader
	return tr
}

// conn is the connection of one request, and all that net/http reads, writes
// and closes of it.
//
// Close closes the network connection itself, also under TLS. net/http calls it
// when the context of the request ends, and when the answer is done. A TLS
// close would first wait for a write that is in progress, and a server that
// asks for new TLS keys and reads nothing makes that write endless.
//
// Nothing is read before the first write. net/http writes what a server says
// before it is asked into the process log, and a server can say the header
// value of an earlier request.
type conn struct {
	net.Conn               // raw, or TLS over it
	raw      net.Conn      // the network connection
	asked    chan struct{} // closed by the first Write or Close
	ask      func()
}

func newConn(over, raw net.Conn) *conn {
	asked := make(chan struct{})
	return &conn{Conn: over, raw: raw, asked: asked, ask: sync.OnceFunc(func() { close(asked) })}
}

func (c *conn) Read(b []byte) (int, error) {
	<-c.asked
	return c.Conn.Read(b)
}

func (c *conn) Write(b []byte) (int, error) {
	c.ask()
	return c.Conn.Write(b)
}

func (c *conn) Close() error {
	c.ask()
	return c.raw.Close()
}
