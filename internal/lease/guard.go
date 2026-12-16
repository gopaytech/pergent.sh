package lease

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"

	"google.golang.org/grpc"
)

// wrap says that the call failed because the term ended, and keeps the
// original error too, so that errors.Is finds both.
func wrap(t *Term, err error) error {
	if err == nil || t.Err() == nil {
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
	ctx, cancel := context.WithCancelCause(req.Context())
	stop := term.afterEnd(func() { cancel(ErrNotLeader) })
	resp, err := g.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		stop()
		cancel(nil)
		return nil, wrap(term, err)
	}
	// The context must live as long as the body: the body is read after
	// RoundTrip returns, and the term must be able to stop that read.
	body := &guardedBody{ReadCloser: resp.Body, term: term, stop: stop, cancel: func() { cancel(nil) }}
	if w, ok := resp.Body.(io.Writer); ok {
		// A protocol upgrade gives a body that is also written to.
		resp.Body = &guardedWriteBody{guardedBody: body, w: w}
	} else {
		resp.Body = body
	}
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

type guardedWriteBody struct {
	*guardedBody
	w io.Writer
}

func (b *guardedWriteBody) Write(p []byte) (int, error) {
	n, err := b.w.Write(p)
	return n, wrap(b.term, err)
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
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := term.afterEnd(func() { cancel(ErrNotLeader) })
	defer stop()
	return wrap(term, invoker(ctx, method, req, reply, cc, opts...))
}
