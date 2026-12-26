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
	"sync/atomic"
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

// long is how long a test waits for something that must happen.
const long = 30 * time.Second

// until waits for a condition.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(long); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// ask sends n requests at the same time. The answers come on the channel.
func ask(mux http.Handler, n int) <-chan *httptest.ResponseRecorder {
	answers := make(chan *httptest.ResponseRecorder, n)
	for range n {
		go func() { answers <- status(mux, http.MethodGet, "/readyz") }()
	}
	return answers
}

func wantAnswers(t *testing.T, answers <-chan *httptest.ResponseRecorder, n, code int, body string) {
	t.Helper()
	for i := range n {
		select {
		case rec := <-answers:
			wantAnswer(t, rec, code, body)
		case <-time.After(long):
			t.Fatalf("%d answers, want %d", i, n)
		}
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
			answers := ask(mux, 1)
			wantAnswer(t, status(mux, http.MethodGet, "/healthz"), http.StatusOK, "ok")
			wantAnswers(t, answers, 1, http.StatusServiceUnavailable, "not ready")
			// The timer of the check can start a moment before the request's.
			if took := time.Since(start); took < readyTimeout*9/10 {
				t.Errorf("answered after %v, want about %v for Ready", took, readyTimeout)
			}
			until(t, "the warning", func() bool { return strings.Count(logs.String(), "level=WARN") == 1 })
		})
	}
}

// Anyone can call /readyz, and Ready takes a connection that the whole pod
// shares. So requests that come during a check share it.
func TestReadyzSharesACheck(t *testing.T) {
	t.Parallel()
	const n = 50
	for name, tc := range map[string]struct {
		err  error
		code int
		body string
		logs int
	}{
		"ready":     {nil, http.StatusOK, "ok", 0},
		"not ready": {errors.New("the cause"), http.StatusServiceUnavailable, "not ready", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			block := make(chan struct{})
			ready := func(context.Context) error {
				calls.Add(1)
				<-block
				return tc.err
			}
			logs := &logBuffer{}
			h := &readyHandler{ready: ready, log: slog.New(slog.NewTextHandler(logs, nil))}
			// The requests join one after the other here, so that none can come
			// after the check ended.
			var joined []*readyCheck
			for range n {
				joined = append(joined, h.join())
			}
			close(block)
			for _, c := range joined {
				select {
				case <-c.done:
				case <-time.After(long):
					t.Fatal("the check did not end")
				}
				if c.err != tc.err {
					t.Errorf("the result = %v, want %v", c.err, tc.err)
				}
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("Ready was called %d times for %d requests, want 1", got, n)
			}
			// No result is kept.
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			wantAnswer(t, rec, tc.code, tc.body)
			if got := calls.Load(); got != 2 {
				t.Errorf("Ready was called %d times after one more request, want 2", got)
			}
			if got := strings.Count(logs.String(), "level="); got != tc.logs {
				t.Errorf("%d log lines, want %d: %s", got, tc.logs, logs.String())
			}
		})
	}
}

// Through the routes, with requests that really come at the same time: never two
// checks at once, and never more checks than requests.
func TestReadyzManyAtOnce(t *testing.T) {
	t.Parallel()
	const n = 50
	var calls, running atomic.Int32
	mux, logs := readyMux(func(context.Context) error {
		calls.Add(1)
		if running.Add(1) != 1 {
			t.Error("two checks run at once")
		}
		time.Sleep(time.Millisecond)
		running.Add(-1)
		return errors.New("the cause")
	})
	wantAnswers(t, ask(mux, n), n, http.StatusServiceUnavailable, "not ready")
	if got := calls.Load(); got < 1 || got > n {
		t.Errorf("Ready was called %d times", got)
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
		t.Errorf("%d warnings, want 1", got)
	}
}

// A Ready that ignores its context is not called again while it hangs. It is one
// failure, however many requests wait for it.
func TestReadyzStartsNoSecondCheckWhileOneHangs(t *testing.T) {
	t.Parallel()
	const n = 10
	var calls atomic.Int32
	block := make(chan struct{})
	mux, logs := readyMux(func(context.Context) error {
		if calls.Add(1) == 1 {
			<-block
		}
		return nil
	})
	wantAnswers(t, ask(mux, n), n, http.StatusServiceUnavailable, "not ready")
	until(t, "the warning", func() bool { return strings.Count(logs.String(), "level=WARN") == 1 })
	// The time of the check is over, and it still runs.
	wantAnswers(t, ask(mux, n), n, http.StatusServiceUnavailable, "not ready")
	if got := calls.Load(); got != 1 {
		t.Errorf("Ready was called %d times while it hangs, want 1", got)
	}
	if got := strings.Count(logs.String(), "level="); got != 1 {
		t.Errorf("%d log lines, want 1: %s", got, logs.String())
	}
	close(block)
	// A request can still get the result of the check that hung.
	until(t, "the pod is ready again", func() bool { return status(mux, http.MethodGet, "/readyz").Code == http.StatusOK })
	if got := calls.Load(); got != 2 {
		t.Errorf("Ready was called %d times, want 2", got)
	}
	text := logs.String()
	if w, i := strings.Count(text, "level=WARN"), strings.Count(text, "level=INFO"); w != 1 || i != 1 {
		t.Errorf("%d warnings and %d infos, want 1 and 1: %s", w, i, text)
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
	probe := func(cause error, n int) {
		err = cause
		for range n {
			status(mux, http.MethodGet, "/readyz")
		}
	}
	probe(nil, 2)
	want("ready from the start", 0, 0)
	probe(errors.New("the cause"), 3)
	want("3 failures", 1, 0)
	if !strings.Contains(logs.String(), "the cause") {
		t.Errorf("the warning does not say why: %s", logs.String())
	}
	probe(nil, 2)
	want("ready again", 1, 1)
	probe(errors.New("the cause"), 2)
	want("the second outage", 2, 1)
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
