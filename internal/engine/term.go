package engine

import (
	"context"
	"time"

	"github.com/gopaytech/pergent.sh/internal/kube"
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
// From then on this pod does what the other pods ask for, first of all what they
// asked for in the last minute (startLeading).
// Then every run and every reviewer that was claimed and has no Job goes back to
// the queue (requeueUnlaunched), with no attempt counted. This term claimed
// nothing yet and the leader before it can't write any more, so each of them is
// left over. Their claim time is not looked at: it is from the clock of another
// pod. An error of the database or of the cluster is logged and the term goes on,
// because WatchOnce puts them back too, 5 minutes after their claim.
func (e *Engine) StartTerm(ctx context.Context) {
	e.forgetLastTerm()
	e.startLeading()
	for _, k := range e.unlaunchedKinds() {
		if _, err := e.requeueUnlaunched(ctx, k, time.Time{}, true); err != nil {
			e.log().Error("couldn't requeue "+k.name+" stranded before their job started", "error", e.redact(err.Error()))
		}
	}
}

// unlaunchedKind is what requeueUnlaunched needs to know about the runs or the
// reviewers. The two functions are of the store.
type unlaunchedKind struct {
	name, attr string
	list       func(ctx context.Context, olderThan time.Time) ([]string, error)
	requeue    func(ctx context.Context, olderThan time.Time, except ...string) (int, error)
}

func (e *Engine) unlaunchedKinds() []unlaunchedKind {
	return []unlaunchedKind{
		{"runs", "runs", e.Store.UnlaunchedRuns, e.Store.RecoverUnlaunched},
		{"reviewers", "members", e.Store.UnlaunchedReviewMembers, e.Store.RecoverUnlaunchedReviewMembers},
	}
}

// requeueUnlaunched puts the rows of k that were claimed before olderThan and
// have no Job back in the queue, and returns how many. Their launch may have left
// a Job that nothing else would delete: the next attempt can fail before its
// launch, or go to Substrate. So that Job is deleted first. With keep, a row whose
// Job can't be deleted stays as it is, for WatchOnce. WatchOnce itself puts it back
// either way: a review must not wait for ever on a cluster that refuses.
func (e *Engine) requeueUnlaunched(ctx context.Context, k unlaunchedKind, olderThan time.Time, keep bool) (int, error) {
	ids, err := k.list(ctx, olderThan)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	failed := e.deleteLostJobs(ctx, ids)
	if !keep {
		failed = nil
	}
	n, err := k.requeue(ctx, olderThan, failed...)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		e.log().Warn("requeued "+k.name+" stranded before their job started", k.attr, n)
	}
	return n, nil
}

// deleteLostJobs deletes the Jobs that lost launches may have left for the runs
// or the reviewers ids, and returns those it couldn't delete one for. One time
// limit covers all of them, so a cluster that does not answer delays the engine
// only once.
func (e *Engine) deleteLostJobs(ctx context.Context, ids []string) (failed []string) {
	dctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	for _, id := range ids {
		if err := e.deleteUnrecorded(dctx, id, true); err != nil {
			e.log().Warn("couldn't delete the job that a lost launch may have left", "job", kube.JobName(id), "error", e.redact(err.Error()))
			failed = append(failed, id)
		}
	}
	return failed
}

// EndTerm ends what the loops of a term left running. Call it after all of them
// returned, also when the lease was lost. At a clean shutdown it comes before the
// lease is released. A start on Substrate goes on
// after its launch returned, and it must not go on next to another leader. The
// goroutines that look up docs end with the context of the term, and EndTerm
// waits for them. They end while the loops do: closing their sessions can take 2
// seconds, and storing their tokens 5 more when the database does not answer.
// So all of it fits in the 60 seconds that the pod gets to stop.
//
// First of all this pod stops doing what is asked for: no loop is left to do it.
func (e *Engine) EndTerm() {
	e.stopLeading()
	if r, ok := e.Substrate.(startStopper); ok {
		r.StopStarts()
	}
	e.knowledgeReads.running.Wait()
}

// termOver says whether the work on ctx is cut off: pergent.sh stops, or the
// lease is lost. The context of the loops ends a moment after a lost lease.
func termOver(ctx context.Context) bool { return ctx.Err() != nil || lease.Check(ctx) != nil }

// forgetLastTerm empties what the engine remembers about the work of a term:
// what it did, tried, logged or puts off.
//
// What was asked for stays, because the last term may not have come to it: the
// wake-ups, soonKeys, the rechecks and graphWant. Another leader may have done it
// since, and to do it twice changes nothing. The CI events are in
// Postgres, with their failed checks. securitySources stays too: it holds the
// downloads that run now and how many each scan started, which is limited
// (securitySourceTries).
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

	// The runs that wait for a lookup are due at its deadline, and then start over.
	e.knowledgeReads.forget()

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
	e.ciSweeps, e.actorSwept, e.securityHeld, e.pullETags, e.missedTried = 0, time.Time{}, nil, nil, nil

	if r, ok := e.Substrate.(termForgetter); ok {
		r.ForgetLastTerm()
	}
}
