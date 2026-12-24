package modelcheck

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"sync"
)

// runKey is the context key of the context that a Run lives in. The transport
// dials with a context that does not end with the request, but keeps its values.
type runKey struct{}

// ownConnection changes tr, a copy that no one else uses, so that each test has
// a connection of its own:
//
//   - The connection is closed after the answer, and nothing is read before the
//     request. net/http writes what a server sends on a connection that waits
//     for no answer to the standard logger, and a server can repeat the key there.
//   - It speaks HTTP/1.1 only. HTTP/2 connections are shared, also with the
//     transport that tr is a copy of.
//   - The TCP connection is closed when the Run ends. The close of a TLS
//     connection waits for a blocked write, so a server that reads nothing could
//     hold a test past its time limit.
//
// One case is left: behind a proxy, an https server can still send bytes just
// before the request. net/http does the TLS handshake there itself.
func ownConnection(tr *http.Transport) {
	tr.DisableKeepAlives = true
	var http1 http.Protocols
	http1.SetHTTP1(true)
	tr.Protocols = &http1
	// A TLSNextProto map set up by x/net/http2 holds that package's
	// connection pool, which the transport that tr is a copy of shares.
	tr.TLSNextProto = nil
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	// The copy may still offer HTTP/2, and Protocols does not change that.
	tr.TLSClientConfig.NextProtos = nil

	dial := tr.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	open := func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if run, ok := ctx.Value(runKey{}).(context.Context); ok {
			context.AfterFunc(run, func() { c.Close() })
		}
		return c, nil
	}
	tr.Dial, tr.DialTLS = nil, nil
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := open(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return newWriteFirst(c), nil
	}
	config := tr.TLSClientConfig
	tr.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := open(ctx, network, address)
		if err != nil {
			return nil, err
		}
		config := config.Clone()
		if config.ServerName == "" {
			if config.ServerName, _, err = net.SplitHostPort(address); err != nil {
				c.Close()
				return nil, err
			}
		}
		tc := tls.Client(c, config)
		if err := tc.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, err
		}
		return newWriteFirst(tc), nil
	}
}

// writeFirst is a connection that gives nothing to read before the first write.
type writeFirst struct {
	net.Conn
	once  sync.Once
	wrote chan struct{}
}

func newWriteFirst(c net.Conn) *writeFirst {
	return &writeFirst{Conn: c, wrote: make(chan struct{})}
}

func (c *writeFirst) start() { c.once.Do(func() { close(c.wrote) }) }

func (c *writeFirst) Read(b []byte) (int, error) {
	<-c.wrote
	return c.Conn.Read(b)
}

func (c *writeFirst) Write(b []byte) (int, error) {
	c.start()
	return c.Conn.Write(b)
}

func (c *writeFirst) Close() error {
	c.start()
	return c.Conn.Close()
}
