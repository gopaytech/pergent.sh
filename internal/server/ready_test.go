package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// logBuffer is a log that several requests can write to.
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// readyMux is the routes with the dashboard on, so that a path no route owns
// would get the page of the web app.
func readyMux(ready func(context.Context) error) (*http.ServeMux, *logBuffer) {
	logs := &logBuffer{}
	d := dashboardDeps("https://pergent.example.com", http.NotFoundHandler())
	d.Ready, d.Log = ready, slog.New(slog.NewTextHandler(logs, nil))
	return Routes(d), logs
}

func wantAnswer(t *testing.T, rec *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if rec.Code != code || rec.Body.String() != body {
		t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body.String(), code, body)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
}

// A pod is ready while Ready gives no error. /healthz never asks it.
func TestReadyz(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ready func(context.Context) error
		code  int
		body  string
	}{
		"nil":      {nil, http.StatusOK, "ok"},
		"no error": {func(context.Context) error { return nil }, http.StatusOK, "ok"},
		"an error": {func(context.Context) error { return errors.New("the cause") }, http.StatusServiceUnavailable, "not ready"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, _ := readyMux(tc.ready)
			wantAnswer(t, status(mux, http.MethodGet, "/readyz"), tc.code, tc.body)
			wantAnswer(t, status(mux, http.MethodGet, "/healthz"), http.StatusOK, "ok")
		})
	}
}

// Ready gets 2 s. The answer comes then, also when Ready does not look at its
// context.
func TestReadyzDoesNotHang(t *testing.T) {
	t.Parallel()
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	for name, ready := range map[string]func(context.Context) error{
		"follows its context": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		"ignores its context": func(context.Context) error { <-block; return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, logs := readyMux(ready)
			start := time.Now()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- status(mux, http.MethodGet, "/readyz") }()
			wantAnswer(t, status(mux, http.MethodGet, "/healthz"), http.StatusOK, "ok")
			select {
			case rec := <-answered:
				wantAnswer(t, rec, http.StatusServiceUnavailable, "not ready")
			case <-time.After(30 * time.Second):
				t.Fatal("no answer")
			}
			if took := time.Since(start); took < readyTimeout {
				t.Errorf("answered after %v, want %v for Ready", took, readyTimeout)
			}
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
				t.Errorf("%d warnings, want 1: %s", n, logs.String())
			}
		})
	}
}

// An outage is one warning with the cause, and one line when it is over.
func TestReadyzLogsAnOutageOnce(t *testing.T) {
	t.Parallel()
	var err error
	mux, logs := readyMux(func(context.Context) error { return err })
	want := func(when string, warnings, infos int) {
		t.Helper()
		text := logs.String()
		if w, i := strings.Count(text, "level=WARN"), strings.Count(text, "level=INFO"); w != warnings || i != infos {
			t.Errorf("%s: %d warnings and %d infos, want %d and %d: %s", when, w, i, warnings, infos, text)
		}
	}
	ask := func(cause error, n int) {
		err = cause
		for range n {
			status(mux, http.MethodGet, "/readyz")
		}
	}
	ask(nil, 2)
	want("ready from the start", 0, 0)
	ask(errors.New("the cause"), 3)
	want("3 failures", 1, 0)
	if !strings.Contains(logs.String(), "the cause") {
		t.Errorf("the warning does not say why: %s", logs.String())
	}
	ask(nil, 2)
	want("ready again", 1, 1)
	ask(errors.New("the cause"), 2)
	want("the second outage", 2, 1)
}

// Probes can come at the same time.
func TestReadyzManyAtOnce(t *testing.T) {
	t.Parallel()
	mux, logs := readyMux(func(context.Context) error { return errors.New("the cause") })
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status(mux, http.MethodGet, "/readyz")
		}()
	}
	wg.Wait()
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings, want 1", n)
	}
}

// A client that goes away says nothing about the database: its request does not
// cancel the check.
func TestReadyzOfAClientThatIsGone(t *testing.T) {
	t.Parallel()
	mux, logs := readyMux(func(ctx context.Context) error { return ctx.Err() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", io.NopCloser(strings.NewReader(""))).WithContext(ctx))
	if logs.String() != "" {
		t.Errorf("logged %s", logs.String())
	}
}
