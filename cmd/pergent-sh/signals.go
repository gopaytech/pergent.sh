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
	// reloadConnectLimit is the time that connector.Sync gets after a reload.
	// Each instance has connectTimeout in it, and its other calls to the database
	// have no limit of their own.
	reloadConnectLimit = time.Minute
)

// podSync keeps this pod in step with the other pods. It hears their signals, it
// reloads what this pod keeps in memory, and then it connects the instances that
// changed. It runs on every pod.
type podSync struct {
	listen  func(ctx context.Context, ready func(), hear func(store.Signal)) error // store.Listen
	hear    func(store.Signal)                                                     // every signal but config; it must not block
	wakeAll func()                                                                 // for the signals that were missed; it must not block
	reload  func(context.Context)
	// connect comes after a reload, also after one with a step that failed. It
	// can run next to a later reload, but never next to itself.
	connect func(context.Context)
	// every is the time between two reloads that nobody asked for, and retry the
	// time until listen is called again.
	every, retry time.Duration
	log          *slog.Logger
}

// run listens, reloads and connects until ctx is done. Each has a goroutine of its
// own, so a platform that is slow to connect holds up no wake-up and no reload,
// and the reloads go on when no signal comes. It returns when all three have
// ended.
func (p *podSync) run(ctx context.Context) {
	reloads, askReload := requests()
	connects, askConnect := requests()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		p.listenOn(ctx, askReload)
	}()
	go func() {
		defer wg.Done()
		p.reloadOn(ctx, reloads, askConnect)
	}()
	go func() {
		defer wg.Done()
		p.connectOn(ctx, connects)
	}()
	wg.Wait()
}

// requests is a channel of requests, and what asks for one without blocking. It
// has room for one: a request that waits already covers the next ones, and one
// that comes while the last one is dealt with makes one more.
func requests() (asked <-chan struct{}, ask func()) {
	c := make(chan struct{}, 1)
	return c, func() {
		select {
		case c <- struct{}{}:
		default:
		}
	}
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
// done. It asks for a connect after each reload.
func (p *podSync) reloadOn(ctx context.Context, asked <-chan struct{}, askConnect func()) {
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
		askConnect()
	}
}

// connectOn connects on each request until ctx is done. It has no timer of its
// own: the reload that comes after p.every asks for it.
func (p *podSync) connectOn(ctx context.Context, asked <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-asked:
		}
		if ctx.Err() != nil {
			return
		}
		p.connect(ctx)
	}
}

// reloadStep is one part of a reloader. what says in the log what it does, after
// "couldn't".
type reloadStep struct {
	what    string
	limit   time.Duration
	do      func(context.Context) error
	failing bool // the last try failed
}

// reloader brings a part of what a pod keeps in memory in line with the database,
// step by step.
type reloader struct {
	steps  []reloadStep
	redact func(string) string // cleans an error for the log
	log    *slog.Logger
}

// newReloader is the reload of a pod (podSync.reload): what it reads from the
// database. It asks no platform, so none can hold it up. dash is nil when the
// dashboard is off.
func newReloader(reg *instances.Registry, dash *dashboard.Dashboard, log *slog.Logger) *reloader {
	steps := []reloadStep{
		{what: "reload the instances", limit: reloadReadLimit, do: reg.Load},
		{what: "reload the models", limit: reloadReadLimit, do: reg.LoadLLM},
	}
	if dash != nil {
		steps = append(steps, reloadStep{what: "forget the kept skills and instructions", limit: reloadReadLimit,
			do: func(context.Context) error { dash.ForgetInputs(); return nil }})
	}
	return &reloader{steps: steps, redact: reg.Redact, log: log}
}

// newConnecter is what a pod does after a reload (podSync.connect): it connects
// the instances that changed in reg.
func newConnecter(reg *instances.Registry, conn *connector, log *slog.Logger) *reloader {
	return &reloader{steps: []reloadStep{
		{what: "connect the changed instances", limit: reloadConnectLimit, do: conn.Sync},
	}, redact: reg.Redact, log: log}
}

// run does every step, also after one that failed or hit its limit: the pod then
// goes on with what it has of that step. A step can fail for days, so it is
// logged at Error when it starts to fail, and at Debug until it works again. The
// text of the error does not count: that of a network error can hold a local
// port, which differs at every try. When ctx ends the pod stops, and nothing
// failed. One reloader must not run twice at the same time; the reload and the
// connect of a pod are two, and may run next to each other.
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
