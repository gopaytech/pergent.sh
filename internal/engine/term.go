package engine

import (
	"context"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
)

// One process can lead, stop and lead again, with the same Engine. Another pod
// may have led in between, so what the engine remembered about its work can be
// wrong by then.

// startStopper is a runner that starts something in the background
// (substrate.Runner).
type startStopper interface {
	// StopStarts stops those starts and returns when none is left.
	StopStarts()
}

// termForgetter is a runner that remembers things from one pass to the next
// (substrate.Runner).
type termForgetter interface {
	ForgetLastTerm()
}

// StartTerm makes the engine ready to lead. Call it with the context of the
// term before the loops (Run, RunCallbacks, RunScans, RunSecurityScans and
// RunGraphs) start, and never while one of them runs. The HTTP handlers may run.
//
// The engine forgets what it remembered in an earlier term (forgetLastTerm).
// Then every run and every reviewer that was claimed and has no Job goes back to
// the queue, with no attempt counted. This term claimed nothing yet and the
// leader before it can't write any more, so each of them is left over. Their
// claim time is not looked at: it is from the clock of another pod. An error of
// the database is logged and the term goes on, because WatchOnce puts them back
// too, 5 minutes after their claim.
func (e *Engine) StartTerm(ctx context.Context) {
	e.forgetLastTerm()
	log := e.log()
	if n, err := e.Store.RecoverUnlaunched(ctx, time.Time{}); err != nil {
		log.Error("couldn't requeue runs stranded before their job started", "error", e.redact(err.Error()))
	} else if n > 0 {
		log.Warn("requeued runs stranded before their job started", "runs", n)
	}
	if n, err := e.Store.RecoverUnlaunchedReviewMembers(ctx, time.Time{}); err != nil {
		log.Error("couldn't requeue reviewers stranded before their job started", "error", e.redact(err.Error()))
	} else if n > 0 {
		log.Warn("requeued reviewers stranded before their job started", "members", n)
	}
}

// EndTerm ends what the loops of a term left running. Call it after all of them
// returned, also when the lease was lost. At a clean shutdown it comes before the
// lease is released. A start on Substrate goes on
// after its launch returned, and it must not go on next to another leader.
func (e *Engine) EndTerm() {
	if r, ok := e.Substrate.(startStopper); ok {
		r.StopStarts()
	}
}

// termOver says whether the work on ctx is cut off: pergent.sh stops, or the
// lease is lost. The context of the loops ends a moment after a lost lease.
func termOver(ctx context.Context) bool { return ctx.Err() != nil || lease.Check(ctx) != nil }

// forgetLastTerm empties what the engine remembers about the work of a term:
// what it did, tried, logged or puts off.
//
// What HTTP fills stays, because it is work that someone asked for a moment
// ago: the wake-ups, the CI events with ciPending and ciLater, soonKeys, the rechecks and
// graphWant. securitySources stays too: it holds the downloads that run now and
// how many each scan started, which is limited (securitySourceTries).
//
// reconciledAt stays, so that a new term starts reviews at once and not after a
// request to every repository (Run). What a full reconcile did is on the
// platforms and in the database, and a new term changes nothing there. This is
// right only with one replica: with several, another pod may have led since, and
// this process does not know what that one reconciled. The time must be in
// Postgres before several replicas are allowed.
func (e *Engine) forgetLastTerm() {
	e.uncheckedMu.Lock()
	e.unchecked = nil
	e.uncheckedMu.Unlock()

	e.blockMu.Lock()
	e.blockRules, e.blockUnread = nil, nil
	e.blockMu.Unlock()

	e.warnMu.Lock()
	e.warned = nil
	e.warnMu.Unlock()

	e.logMu.Lock()
	e.logTried = nil
	e.logMu.Unlock()

	e.actorMu.Lock()
	e.actorFailed, e.launchPaused = nil, time.Time{}
	e.actorMu.Unlock()

	e.upgradeMu.Lock()
	e.upgradeDone = false
	e.upgradeMu.Unlock()

	// These have no mutex: only a loop touches them, and no loop runs now.
	e.ciSweeps, e.actorSwept, e.securityHeld = 0, time.Time{}, nil

	if r, ok := e.Substrate.(termForgetter); ok {
		r.ForgetLastTerm()
	}
}
