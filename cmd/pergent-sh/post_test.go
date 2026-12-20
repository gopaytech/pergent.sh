package main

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
)

// shrinkPostDelays makes the retry timing milliseconds for one test.
func shrinkPostDelays(t *testing.T) {
	t.Helper()
	first, max, window := postFirstDelay, postMaxDelay, postRetryWindow
	postFirstDelay, postMaxDelay, postRetryWindow = time.Millisecond, 5*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { postFirstDelay, postMaxDelay, postRetryWindow = first, max, window })
}

// answerServer answers with the given statuses in order, repeating the last.
func answerServer(t *testing.T, statuses ...int) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := min(int(atomic.AddInt32(&n, 1))-1, len(statuses)-1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(statuses[i])
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestPostDelaySchedule(t *testing.T) {
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	for n, w := range want {
		if got := postDelay(n); got != w {
			t.Errorf("postDelay(%d) = %s, want %s", n, got, w)
		}
	}
	for _, n := range []int{63, 64, 100} {
		if got := postDelay(n); got != 30*time.Second {
			t.Errorf("postDelay(%d) = %s, want 30s", n, got)
		}
	}
	if postRetryWindow != 5*time.Minute {
		t.Errorf("postRetryWindow = %s, want 5m", postRetryWindow)
	}
}

// Five failures, then 200: the old 3-try limit lost this result.
func TestPostResultRecoversAfterManyFailures(t *testing.T) {
	shrinkPostDelays(t)
	srv, n := answerServer(t, 503, 503, 503, 503, 503, 200)
	if err := postResult(t.Context(), srv.Client(), srv.URL, "tok", []byte("{}"), io.Discard); err != nil {
		t.Fatalf("postResult: %v", err)
	}
	if got := atomic.LoadInt32(n); got != 6 {
		t.Errorf("requests = %d, want 6", got)
	}
}

func TestPostResultRetries429(t *testing.T) {
	shrinkPostDelays(t)
	srv, n := answerServer(t, 429, 200)
	if err := postResult(t.Context(), srv.Client(), srv.URL, "tok", []byte("{}"), io.Discard); err != nil {
		t.Fatalf("postResult: %v", err)
	}
	if got := atomic.LoadInt32(n); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestPostResultStopsAtWindow(t *testing.T) {
	shrinkPostDelays(t)
	srv, n := answerServer(t, 503)
	start := time.Now()
	err := postResult(t.Context(), srv.Client(), srv.URL, "tok", []byte("{}"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v, want one naming 503", err)
	}
	if got := atomic.LoadInt32(n); got <= 3 {
		t.Errorf("requests = %d, want more than 3", got)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %s, the window did not stop the retries", took)
	}
}

// An expired or wrong token is not tried again for 5 minutes.
func TestPostResultRefusalIsFinal(t *testing.T) {
	shrinkPostDelays(t)
	srv, n := answerServer(t, 403)
	err := postResult(t.Context(), srv.Client(), srv.URL, "tok", []byte("{}"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if got := atomic.LoadInt32(n); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

// SIGTERM cancels the context: a wait between tries ends at once.
func TestPostResultStopsOnCancel(t *testing.T) {
	shrinkPostDelays(t)
	postFirstDelay, postMaxDelay = 5*time.Second, 5*time.Second
	srv, _ := answerServer(t, 503)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := postResult(ctx, srv.Client(), srv.URL, "tok", []byte("{}"), io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the context error", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %s, the cancel was ignored", took)
	}
}
