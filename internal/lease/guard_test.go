package lease_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
		if !errors.Is(err, lease.ErrNotLeader) {
			t.Fatalf("err: %v", err)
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
		if err == nil || !errors.Is(err, lease.ErrNotLeader) {
			t.Fatalf("the read gave: %v", err)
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

// A body read to its end, and a failed round trip, must give back what they hold:
// the term keeps no hook and the body still works with a live term.
func TestTransportFinishedRequestsLeaveNothingBehind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	ctx := lease.With(context.Background(), term)
	client := newClient()
	for range 50 {
		resp, err := get(ctx, client, srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(resp.Body); err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	srv.Close()
	if _, err := get(ctx, client, srv.URL); err == nil {
		t.Fatal("a closed server answered")
	}
	if err := term.Err(); err != nil {
		t.Fatalf("the term was hurt by finished requests: %v", err)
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
