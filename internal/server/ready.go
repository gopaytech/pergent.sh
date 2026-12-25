package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// readyTimeout is how long Deps.Ready may take.
const readyTimeout = 2 * time.Second

// readyHandler answers GET /readyz. It does not look at the lease: a pod that
// does not lead serves requests too.
type readyHandler struct {
	ready func(context.Context) error // nil: always ready
	log   *slog.Logger                // nil means slog.Default

	// mu guards failing, which is true from a failed check to the next good one.
	mu      sync.Mutex
	failing bool
}

func (h *readyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h.check(r.Context())
	h.note(err)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not ready")
		return
	}
	_, _ = io.WriteString(w, "ok")
}

// check asks ready, and gives up after readyTimeout also when ready does not
// follow its context.
func (h *readyHandler) check(ctx context.Context) error {
	if h.ready == nil {
		return nil
	}
	// Not the request's context: a query that is cancelled closes its
	// connection, and a client that goes away must not cause that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readyTimeout)
	defer cancel()
	answer := make(chan error, 1)
	go func() { answer <- h.ready(ctx) }()
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// note logs the first error of a row of failures, and the end of the row. A
// probe comes every few seconds.
func (h *readyHandler) note(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case err != nil && !h.failing:
		h.logger().Warn("this pod is not ready: the database does not answer", "error", err.Error())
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
