package lease_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
	"google.golang.org/grpc"
)

func newClient() *http.Client {
	return &http.Client{Transport: lease.Transport(&http.Transport{})}
}

func get(ctx context.Context, c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

func TestTransportSendsNothingAfterTheTerm(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count.Add(1) }))
	defer srv.Close()

	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	term.End()
	_, err := get(lease.With(context.Background(), term), newClient(), srv.URL)
	if !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err: %v", err)
	}
	if count.Load() != 0 {
		t.Fatalf("%d requests left after the term", count.Load())
	}
}

func TestTransportStopsARequestUnderWay(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	errc := make(chan error, 1)
	go func() {
		_, err := get(lease.With(context.Background(), term), newClient(), srv.URL)
		errc <- err
	}()
	<-started
	term.End()
	select {
	case err := <-errc:
		if !errors.Is(err, lease.ErrNotLeader) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err must wrap both ErrNotLeader and the original error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the request was not stopped")
	}
}

func TestTransportStopsAReadUnderWay(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	resp, err := get(lease.With(context.Background(), term), newClient(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-started
	errc := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	term.End()
	select {
	case err := <-errc:
		if !errors.Is(err, lease.ErrNotLeader) || !errors.Is(err, context.Canceled) {
			t.Fatalf("the read must wrap both ErrNotLeader and the original error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the read was not stopped")
	}
}

func TestTransportWithNoTermIsUntouched(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		_, _ = io.WriteString(w, "hello")
	}))
	defer srv.Close()

	resp, err := get(context.Background(), newClient(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "hello" {
		t.Fatalf("body %q, err %v", b, err)
	}
	if count.Load() != 1 {
		t.Fatalf("count %d", count.Load())
	}
}

func TestInterceptorSendsNothingAfterTheTerm(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	term.End()
	called := false
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		called = true
		return nil
	}
	err := lease.UnaryInterceptor(lease.With(context.Background(), term), "/x/Y", nil, nil, nil, invoker)
	if !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err: %v", err)
	}
	if called {
		t.Fatal("the invoker was called")
	}
}

func TestInterceptorStopsACallUnderWay(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	started := make(chan struct{})
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	errc := make(chan error, 1)
	go func() {
		errc <- lease.UnaryInterceptor(lease.With(context.Background(), term), "/x/Y", nil, nil, nil, invoker)
	}()
	<-started
	term.End()
	select {
	case err := <-errc:
		if !errors.Is(err, lease.ErrNotLeader) {
			t.Fatalf("err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the call was not stopped")
	}
}

func TestInterceptorWithNoTermIsUntouched(t *testing.T) {
	called := false
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		called = true
		return nil
	}
	if err := lease.UnaryInterceptor(context.Background(), "/x/Y", nil, nil, nil, invoker); err != nil || !called {
		t.Fatalf("err %v, called %v", err, called)
	}
}

func TestDoSendsNothingAfterTheTerm(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count.Add(1) }))
	defer srv.Close()

	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	hc := &http.Client{}
	req, err := http.NewRequestWithContext(lease.With(context.Background(), term), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := lease.Do(hc, req)
	if err != nil {
		t.Fatalf("a live term must send: %v", err)
	}
	_ = resp.Body.Close()
	if hc.Transport != nil {
		t.Fatal("Do changed the client of its caller")
	}
	term.End()
	if _, err := lease.Do(hc, req); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err: %v", err)
	}
	if count.Load() != 1 {
		t.Fatalf("%d requests; want only the one before the end", count.Load())
	}
}

// http.Client knows a plain *http.Transport and gives other timeout errors for
// any other round tripper, so with no term the client must be used as it is.
func TestDoWithNoTermUsesTheClientAsItIs(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	hc := &http.Client{Timeout: 50 * time.Millisecond}
	// The error of a wrapped transport depends on a race, so once proves little.
	for range 20 {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = lease.Do(hc, req)
		if err == nil || !strings.Contains(err.Error(), "(Client.Timeout exceeded while awaiting headers)") || strings.Contains(err.Error(), "request canceled") {
			t.Fatalf("err = %v; want the timeout error of a plain client", err)
		}
	}
}

// lateEnd ends the term when a request fails, or the read of its body does, and
// not before the timeout of the http.Client has passed: the client closes
// Cancel right after it noted that.
type lateEnd struct {
	base http.RoundTripper
	end  func()
}

func (l lateEnd) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := l.base.RoundTrip(r)
	if err != nil {
		<-r.Cancel
		l.end()
		return nil, err
	}
	res.Body = lateEndBody{res.Body, r.Cancel, l.end}
	return res, nil
}

type lateEndBody struct {
	io.ReadCloser
	timedOut <-chan struct{}
	end      func()
}

func (b lateEndBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		<-b.timedOut
		b.end()
	}
	return n, err
}

// hangingServer never finishes its answer. For /body it sends the headers and
// the start of the body first.
func hangingServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" {
			_, _ = io.WriteString(w, "start")
			w.(http.Flusher).Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

// doUnderTerm sends one request under a new term, which ends only after the
// client's timeout has passed.
func doUnderTerm(t *testing.T, url string, timeout time.Duration) (*http.Response, error) {
	t.Helper()
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	hc := &http.Client{Timeout: timeout, Transport: lateEnd{&http.Transport{}, term.End}}
	req, err := http.NewRequestWithContext(lease.With(context.Background(), term), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lease.Do(hc, req)
}

// A pod that was frozen wakes up with both the client's timeout and its term
// over. http.Client then makes a new error out of the text of the old one.
func TestDoNamesTheTermAfterTheClientTimeout(t *testing.T) {
	_, err := doUnderTerm(t, hangingServer(t).URL, 50*time.Millisecond)
	if !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err = %v; want ErrNotLeader", err)
	}
	if !strings.Contains(err.Error(), "Client.Timeout") {
		t.Fatalf("err = %v; the client did not time out, so the test proves nothing", err)
	}
}

func TestDoNamesTheTermAfterTheClientTimeoutInTheBody(t *testing.T) {
	srv := hangingServer(t)
	// On a slow machine the timeout can pass before the headers come. Then the
	// body was never read, and a longer timeout is tried.
	for timeout := 100 * time.Millisecond; ; timeout *= 2 {
		resp, err := doUnderTerm(t, srv.URL+"/body", timeout)
		if err != nil {
			if timeout > 30*time.Second {
				t.Fatalf("no headers: %v", err)
			}
			continue
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !errors.Is(err, lease.ErrNotLeader) || string(b) != "start" {
			t.Fatalf("read %q, %v; want the start and ErrNotLeader", b, err)
		}
		if !strings.Contains(err.Error(), "Client.Timeout") {
			t.Fatalf("err = %v; the client did not time out, so the test proves nothing", err)
		}
		return
	}
}

// The end of a body is the plain io.EOF, as callers compare it with ==.
func TestDoKeepsTheEndOfTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") }))
	defer srv.Close()
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	req, err := http.NewRequestWithContext(lease.With(context.Background(), term), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := lease.Do(&http.Client{}, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "x" {
		t.Fatalf("read %q, %v", b, err)
	}
	term.End()
	if _, err := resp.Body.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("err = %v; want io.EOF itself, also after the term", err)
	}
}
