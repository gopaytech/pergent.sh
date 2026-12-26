package engine

import (
	"context"
	"slices"
	"time"

	"github.com/gopaytech/pergent.sh/internal/store"
)

// Any pod serves HTTP, and only the leader runs the loops. So what a request
// asks of a loop is sent to every pod (tell), and the leader does it (Hear). A
// request on the leader itself does not wait for that: it works as fast as
// before when signals do not come through.

const (
	// heardFor is how long a pod that does not lead remembers a request. After a
	// leader dies, no pod leads for up to 17 s.
	heardFor = time.Minute
	// maxHeard is how many requests such a pod remembers at most.
	maxHeard = 1000
)

// tellTimeout is how long a request waits at most until its signals are sent,
// all of them together. It is a variable only so that a test can shorten it.
var tellTimeout = 3 * time.Second

// heardSignal is a request that came at a time when this pod did not lead.
type heardSignal struct {
	sig store.Signal
	at  time.Time
}

// Hear does what sig asks for when this pod leads. Otherwise it remembers it for
// the next minute, because this pod can be the next leader. It never blocks. The
// listener calls it for every kind but config, which it ignores, like a kind of
// a later release.
func (e *Engine) Hear(sig store.Signal) {
	if sig.From != "" && sig.From == e.Pod {
		return // done before it was sent (tell)
	}
	e.doOrRemember(sig)
}

// WakeAll wakes the engine, scan, security and CI loops when this pod leads: the
// signals sent while it did not listen are lost. The engine loop also looks for
// the reconciles that were asked for meanwhile (settle). The first passes of a new
// leader look at everything, so a pod that does not lead needs none of it.
func (e *Engine) WakeAll() {
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	if !e.leads {
		return
	}
	e.Wake()
	e.wakeScans()
	e.wakeSecurity()
	e.wakeCI()
	e.askSettle()
}

// tell does what sigs ask for at once when this pod leads, and sends them to the
// other pods in any case: a pod that lost the lease can think for up to 10 s that
// it leads. Signals that can't be sent never fail the request. The loops look
// for most work themselves, only later.
//
// A request about many repositories is one call, with sigs of one kind: they
// share one statement and one tellTimeout, so it never waits for each of them.
func (e *Engine) tell(ctx context.Context, sigs ...store.Signal) {
	if len(sigs) == 0 {
		return
	}
	if e.doOrRemember(sigs...) {
		for i := range sigs {
			sigs[i].From = e.Pod
		}
	}
	if e.Store == nil {
		return
	}
	// The one who asked can be gone already, and the work is still there.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tellTimeout)
	defer cancel()
	if err := e.Store.Notify(ctx, sigs...); err != nil {
		e.warnEvery("signal/"+sigs[0].Kind, "couldn't tell the other pods about a request; if another pod leads, it can do it later than usual",
			"kind", sigs[0].Kind, "error", e.redact(err.Error()))
	}
}

// doOrRemember does sigs when this pod leads, and says so. Otherwise it remembers
// them. Both are under signalMu, as are the start and the end of a term, so that
// no request falls in between.
func (e *Engine) doOrRemember(sigs ...store.Signal) (done bool) {
	now := e.now()
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	for _, sig := range sigs {
		if e.leads {
			e.do(sig)
		} else {
			e.remember(sig, now)
		}
	}
	return e.leads
}

// remember keeps sig for the next minute. The caller holds signalMu.
func (e *Engine) remember(sig store.Signal, now time.Time) {
	switch sig.Kind {
	case store.SignalReconcileSoon, store.SignalRecheck, store.SignalWantGraph:
	default:
		// The first passes of a new leader do what a wake-up asks for.
		return
	}
	// A request made here comes back as a signal. It is one request, not two.
	e.heard = slices.DeleteFunc(e.heard, func(h heardSignal) bool { return h.sig == sig || now.Sub(h.at) > heardFor })
	if n := len(e.heard); n >= maxHeard {
		e.heard = slices.Delete(e.heard, 0, n-maxHeard+1)
	}
	e.heard = append(e.heard, heardSignal{sig, now})
}

// startLeading makes this pod do what it hears from now on, and what it heard in
// the last minute.
func (e *Engine) startLeading() {
	now := e.now()
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	e.leads = true
	for _, h := range e.heard {
		if now.Sub(h.at) <= heardFor {
			e.do(h.sig)
		}
	}
	e.heard = nil
}

// stopLeading makes this pod remember what it hears from now on.
func (e *Engine) stopLeading() {
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	e.leads = false
}

// Leads says whether this pod is in a term, from StartTerm to EndTerm. A pod that
// lost the lease says so until its work has ended, so two pods can say it at the
// same time. It never waits for long, because nothing blocks under signalMu.
func (e *Engine) Leads() bool {
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	return e.leads
}

// do hands sig to its loop in this process. The caller holds signalMu, so nothing
// here may block.
func (e *Engine) do(sig store.Signal) {
	switch sig.Kind {
	case store.SignalWake:
		switch sig.Loop {
		case store.LoopEngine:
			e.Wake()
		case store.LoopScans:
			e.wakeScans()
		case store.LoopSecurity:
			e.wakeSecurity()
		}
	case store.SignalCI:
		e.wakeCI()
	case store.SignalReconcileSoon:
		e.ReconcileSoon(sig.Instance, sig.Project)
	case store.SignalRecheck:
		if sig.All {
			e.RecheckAllReadiness()
		} else {
			e.RecheckReadiness(sig.Instance, sig.Project)
		}
	case store.SignalWantGraph:
		e.WantGraph(sig.Instance, sig.Project)
	}
}

// signalsFor makes a signal of kind for each of repos.
func signalsFor(kind string, repos []store.RepoRef) []store.Signal {
	sigs := make([]store.Signal, len(repos))
	for i, r := range repos {
		sigs[i] = store.Signal{Kind: kind, Instance: r.Instance, Project: r.Project}
	}
	return sigs
}

// Front is the engine as the HTTP handlers see it. Its own methods have the names
// of methods of Engine that act in this process only, and make them reach the
// leader. The loops go on with those of Engine.
//
// Each of them waits until its signals are sent, for tellTimeout at most.
type Front struct {
	*Engine
	// ctx is for the signals: the handlers call these methods without one.
	ctx context.Context
}

// NewFront is the Front of e. Its signals are sent also after ctx ended, because
// the last requests are served then.
func NewFront(ctx context.Context, e *Engine) *Front { return &Front{Engine: e, ctx: ctx} }

// Wake is Engine.Wake on the leader.
func (f *Front) Wake() {
	f.tell(f.ctx, store.Signal{Kind: store.SignalWake, Loop: store.LoopEngine})
}

// ReconcileSoon is Engine.ReconcileSoon on the leader.
func (f *Front) ReconcileSoon(instance, project string) {
	f.tell(f.ctx, store.Signal{Kind: store.SignalReconcileSoon, Instance: instance, Project: project})
}

// ReconcileReposSoon is Engine.ReconcileReposSoon on the leader. It is one
// request, however many repos there are.
func (f *Front) ReconcileReposSoon(repos []store.RepoRef) {
	f.tell(f.ctx, signalsFor(store.SignalReconcileSoon, repos)...)
}

// RecheckReadiness is Engine.RecheckReadiness on the leader.
func (f *Front) RecheckReadiness(instance, project string) {
	f.tell(f.ctx, store.Signal{Kind: store.SignalRecheck, Instance: instance, Project: project})
}

// RecheckRepos is Engine.RecheckRepos on the leader. It is one request, however
// many repos there are.
func (f *Front) RecheckRepos(repos []store.RepoRef) {
	f.tell(f.ctx, signalsFor(store.SignalRecheck, repos)...)
}

// RecheckAllReadiness is Engine.RecheckAllReadiness on the leader.
func (f *Front) RecheckAllReadiness() {
	f.tell(f.ctx, store.Signal{Kind: store.SignalRecheck, All: true})
}

// WantGraph is Engine.WantGraph on the leader.
func (f *Front) WantGraph(instance, project string) {
	f.tell(f.ctx, store.Signal{Kind: store.SignalWantGraph, Instance: instance, Project: project})
}
