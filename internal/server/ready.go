package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// readyTimeout is how long Deps.Ready may take, and how long a request waits for
// it.
const readyTimeout = 2 * time.Second

// readyHandler answers GET /readyz. It does not look at the lease: a pod that
// does not lead serves requests too.
//
// Anyone can call it, and Ready takes a connection of the pool that the whole
// pod uses. So at most one check runs at a time, and the requests that come
// meanwhile share it.
type readyHandler struct {
	ready func(context.Context) error // nil: always ready
	log   *slog.Logger                // nil means slog.Default

	// mu guards running, the check that has not ended yet, or nil.
	mu      sync.Mutex
	running *readyCheck

	// failing is true from a failed check to the next good one. Only the
	// goroutine of the running check uses it.
	failing bool
}

// readyCheck is one call of Ready. err is its result, set before done is closed.
type readyCheck struct {
	done chan struct{}
	err  error
}

func (h *readyHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !h.isReady() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not ready")
		return
	}
	_, _ = io.WriteString(w, "ok")
}

// isReady waits for the result of a check, for readyTimeout at most: a Ready
// that does not follow its context can hang for longer.
func (h *readyHandler) isReady() bool {
	if h.ready == nil {
		return true
	}
	c := h.join()
	timer := time.NewTimer(readyTimeout)
	defer timer.Stop()
	select {
	case <-c.done:
		return c.err == nil
	case <-timer.C:
		return false
	}
}

// join returns the running check, or starts one.
func (h *readyHandler) join() *readyCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running == nil {
		h.running = &readyCheck{done: make(chan struct{})}
		go h.run(h.running)
	}
	return h.running
}

// run is the goroutine of c. It ends when Ready has returned, so that no second
// check starts while one hangs.
func (h *readyHandler) run(c *readyCheck) {
	// Not the context of a request: the check is for all of them. A query that is
	// cancelled also closes its connection, and a client that goes away must not
	// cause that.
	ctx, cancel := context.WithTimeout(context.Background(), readyTimeout)
	defer cancel()
	answer := make(chan error, 1)
	go func() { answer <- h.ready(ctx) }()
	select {
	case c.err = <-answer:
		h.note(c.err)
	case <-ctx.Done():
		c.err = ctx.Err()
		h.note(c.err)
		<-answer // too late to count
	}
	h.mu.Lock()
	h.running = nil
	h.mu.Unlock()
	close(c.done)
}

// note logs the first error of a row of failures, and the end of the row. A
// probe comes every few seconds.
func (h *readyHandler) note(err error) {
	switch {
	case err != nil && !h.failing:
		h.logger().Warn("this pod is not ready: the database does not answer, or no connection to it was free", "error", err.Error())
	case err == nil && h.failing:
		h.logger().Info("this pod is ready again")
	}
	h.failing = err != nil
}

func (h *readyHandler) logger() *slog.Logger {
	if h.log != nil {
		return h.log
	}
	return slog.Default()
}
