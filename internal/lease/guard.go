package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"google.golang.org/grpc"
)

// wrap says that the call failed because the term ended, and keeps the
// original error too, so that errors.Is finds both.
func wrap(t *Term, err error) error {
	if err == nil || t.Err() == nil || errors.Is(err, ErrNotLeader) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNotLeader, err)
}

// Transport makes a round tripper that sends nothing once the term of the
// request has ended, and cancels a request under way when the term ends. A
// request with no term goes through untouched. A nil base is the default.
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return guardedTransport{base: base}
}

type guardedTransport struct{ base http.RoundTripper }

func (g guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	term := From(req.Context())
	if term == nil {
		return g.base.RoundTrip(req)
	}
	if err := term.Err(); err != nil {
		// A round tripper must close the body even when it fails.
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	// A plain cancel, so the error of the base keeps its own cause
	// (context.Canceled) and wrap can add ErrNotLeader next to it.
	ctx, cancel := context.WithCancel(req.Context())
	stop := term.afterEnd(cancel)
	resp, err := g.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		stop()
		cancel()
		return nil, wrap(term, err)
	}
	// The context must live as long as the body: the body is read after
	// RoundTrip returns, and the term must be able to stop that read.
	// The body is not an io.Writer, even after a protocol upgrade (101). Once
	// the context is cancelled the upgraded connection stays open, and a write
	// would send bytes after the term ended. A caller that needs an upgrade
	// fails loudly here, which is the safe side.
	resp.Body = &guardedBody{ReadCloser: resp.Body, term: term, stop: stop, cancel: cancel}
	return resp, nil
}

type guardedBody struct {
	io.ReadCloser
	term   *Term
	stop   func()
	cancel func()
	once   sync.Once
}

func (b *guardedBody) release() {
	b.once.Do(func() {
		b.stop()
		b.cancel()
	})
}

func (b *guardedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		if err != io.EOF {
			err = wrap(b.term, err)
		}
		// The body is at its end or broken: nothing is left to guard.
		b.release()
	}
	return n, err
}

func (b *guardedBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// Do sends req with hc, guarded by Transport when the request carries a term.
// With no term hc is used as it is: http.Client handles its timeout in another
// way when its transport is not a plain *http.Transport, and the error of a
// timeout would then change.
func Do(hc *http.Client, req *http.Request) (*http.Response, error) {
	term := From(req.Context())
	if term == nil {
		return hc.Do(req)
	}
	guarded := *hc
	guarded.Transport = Transport(hc.Transport)
	resp, err := guarded.Do(req)
	if err != nil {
		// Once its timeout has passed, http.Client makes a new error out of
		// the text of the old one, and the ErrNotLeader of the transport is
		// lost. A pod that was frozen finds both over, so it is added again
		// here, and to the body below.
		return resp, wrap(term, err)
	}
	resp.Body = &namedBody{ReadCloser: resp.Body, term: term}
	return resp, nil
}

// namedBody adds ErrNotLeader to a read that failed after the end of the term.
type namedBody struct {
	io.ReadCloser
	term *Term
}

func (b *namedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != io.EOF {
		err = wrap(b.term, err)
	}
	return n, err
}

// UnaryInterceptor is the same guard for a gRPC call: nothing is sent once the
// term has ended, and a call under way is cancelled when it ends.
func UnaryInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	term := From(ctx)
	if term == nil {
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	if err := term.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := term.afterEnd(cancel)
	defer stop()
	return wrap(term, invoker(ctx, method, req, reply, cc, opts...))
}
