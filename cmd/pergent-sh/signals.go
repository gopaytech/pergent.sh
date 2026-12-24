package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/dashboard"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// reloadEvery is the longest time between the end of a reload and the start
	// of the next one. A signal can get lost, and behind a pooler in transaction
	// mode none comes, so this is about how old the things that a pod keeps in
	// memory can be. A lost request to a loop is not made up for here: it waits
	// for the leader's own timers. staleUnreachable needs it to be well under 3
	// minutes.
	reloadEvery = time.Minute
	// listenRetry is how long the listener waits after a failure.
	listenRetry = 2 * time.Second

	// reloadReadLimit is the time each read of the database gets in a reload.
	// Registry.Load holds a lock that a write of the dashboard needs too, so a
	// database that hangs must not hold up that write for long.
	reloadReadLimit = 10 * time.Second
	// reloadConnectLimit is the time that connector.Sync gets in a reload. Each
	// instance has connectTimeout in it, and its other calls to the database have
	// no limit of their own.
	reloadConnectLimit = time.Minute
)

// podSync keeps this pod in step with the other pods. It hears their signals,
// and it reloads what this pod keeps in memory. It runs on every pod.
type podSync struct {
	listen  func(ctx context.Context, ready func(), hear func(store.Signal)) error // store.Listen
	hear    func(store.Signal)                                                     // every signal but config; it must not block
	wakeAll func()                                                                 // for the signals that were missed; it must not block
	reload  func(context.Context)
	// every is the time between two reloads that nobody asked for, and retry the
	// time until listen is called again.
	every, retry time.Duration
	log          *slog.Logger
}

// run listens and reloads until ctx is done. Each has a goroutine of its own, so
// a platform that is slow to connect holds up no wake-up, and the reloads go on
// when no signal comes. It returns when both have ended.
func (p *podSync) run(ctx context.Context) {
	// Room for one: a request that waits already covers the next ones, and one
	// that comes during a reload makes one more.
	asked := make(chan struct{}, 1)
	ask := func() {
		select {
		case asked <- struct{}{}:
		default:
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p.listenOn(ctx, ask)
	}()
	go func() {
		defer wg.Done()
		p.reloadOn(ctx, asked)
	}()
	wg.Wait()
}

// listenOn listens until ctx is done, and starts again after each failure. An
// outage lasts from the first failure to the next ready. It is one warning,
// however often the listener fails in it.
func (p *podSync) listenOn(ctx context.Context, ask func()) {
	out := false
	for {
		err := p.listen(ctx, func() {
			if out {
				out = false
				p.log.Info("this pod hears the other pods again")
			}
			// What was sent before this is lost.
			ask()
			p.wakeAll()
		}, func(sig store.Signal) {
			if sig.Kind == store.SignalConfig {
				ask()
				return
			}
			p.hear(sig)
		})
		if ctx.Err() != nil {
			return
		}
		if !out {
			out = true
			p.log.Warn("this pod doesn't hear the other pods; until it does, it learns of their changes and requests later than usual",
				"error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.retry):
		}
	}
}

// reloadOn reloads on each request, and when none came for p.every, until ctx is
// done.
func (p *podSync) reloadOn(ctx context.Context, asked <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-asked:
		case <-time.After(p.every):
		}
		if ctx.Err() != nil {
			return
		}
		p.reload(ctx)
	}
}

// reloadStep is one part of a reload. what says in the log what it does, after
// "couldn't".
type reloadStep struct {
	what    string
	limit   time.Duration
	do      func(context.Context) error
	failing bool // the last try failed
}

// reloader reads again what a pod keeps in memory of the database.
type reloader struct {
	steps  []reloadStep
	redact func(string) string // cleans an error for the log
	log    *slog.Logger
}

// newReloader is the reload of a pod. dash is nil when the dashboard is off.
func newReloader(reg *instances.Registry, dash *dashboard.Dashboard, conn *connector, log *slog.Logger) *reloader {
	steps := []reloadStep{
		{what: "reload the instances", limit: reloadReadLimit, do: reg.Load},
		{what: "reload the models", limit: reloadReadLimit, do: reg.LoadLLM},
	}
	if dash != nil {
		steps = append(steps, reloadStep{what: "forget the kept skills and instructions", limit: reloadReadLimit,
			do: func(context.Context) error { dash.ForgetInputs(); return nil }})
	}
	steps = append(steps, reloadStep{what: "connect the changed instances", limit: reloadConnectLimit, do: conn.Sync})
	return &reloader{steps: steps, redact: reg.Redact, log: log}
}

// run does every step, also after one that failed or hit its limit: the pod then
// goes on with what it has of that step. A step can fail for days, so it is
// logged at Error when it starts to fail, and at Debug until it works again. The
// text of the error does not count: that of a network error can hold a local
// port, which differs at every try. When ctx ends the pod stops, and nothing
// failed. It must not run twice at the same time.
func (r *reloader) run(ctx context.Context) {
	for i := range r.steps {
		s := &r.steps[i]
		stepCtx, cancel := context.WithTimeout(ctx, s.limit)
		err := s.do(stepCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			s.failing = false
			continue
		}
		logf := r.log.Error
		if s.failing {
			logf = r.log.Debug
		}
		s.failing = true
		logf("couldn't "+s.what+"; this pod goes on with what it has and tries again within about a minute",
			"error", r.redact(err.Error()))
	}
}
