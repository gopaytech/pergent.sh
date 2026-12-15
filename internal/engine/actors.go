package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// What the engine does for runs on Substrate only. A Job that ends frees its
// node, and Kubernetes deletes it an hour later. An actor holds its worker until
// it is deleted, so the engine deletes it once its run is over and its log is
// taken, and sweeps what is left.

const (
	// actorLaunchTimeout bounds the launch of a review on Substrate: the loop
	// that launches it watches and publishes every other review too. A launch
	// waits at most 10 seconds for the actor to start, and the few calls before
	// that take a moment each.
	actorLaunchTimeout = 30 * time.Second
	// launchPauseTime is how long no launch calls Substrate after one that got
	// no answer (noteLaunch).
	launchPauseTime = time.Minute
	// actorExitGrace is how long after its run ended an actor may take to
	// exit. It sends its log when it exits, a moment after the result.
	actorExitGrace = time.Minute
	// actorFreeTime is when one pass stops to start more deletes. One that gets
	// no answer takes about that long.
	actorFreeTime = 5 * time.Second
	// actorDeleteWait is how long the cleanup of superseded reviews, which runs
	// every 2 seconds, leaves an actor whose delete failed.
	actorDeleteWait = time.Minute
	// actorSweepEvery is the least time between two sweeps.
	actorSweepEvery = 5 * time.Minute
)

// actorSweeper is a runner that deletes what no delete reached
// (substrate.Runner). It bounds its own time.
type actorSweeper interface {
	Sweep(ctx context.Context, now time.Time) error
}

// launchOutcome is what the engine does after a launch.
type launchOutcome int

const (
	// launchStarted: no error.
	launchStarted launchOutcome = iota
	// launchNoCapacity: no worker is free. Nothing is left of the launch, and
	// the same one is tried later. It is not a failed attempt.
	launchNoCapacity
	// launchLeftover: something of that name is there from an earlier launch.
	// This launch changed nothing.
	launchLeftover
	// launchNoAnswer: Substrate did not answer, or not in time. The launch may
	// have left something behind (actorLeft).
	launchNoAnswer
	// launchWorkerDown: Substrate answered, but the worker it picked did not.
	// The launch may have left something behind too. Other launches go on.
	launchWorkerDown
	// launchFailed: any other error.
	launchFailed
)

// afterLaunch reads the error of a launch.
func afterLaunch(err error) launchOutcome {
	switch {
	case err == nil:
		return launchStarted
	case errors.Is(err, kube.ErrNoCapacity):
		return launchNoCapacity
	case errors.Is(err, kube.ErrAlreadyExists):
		return launchLeftover
	case errors.Is(err, kube.ErrWorkerDown):
		return launchWorkerDown
	case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded, status.Code(err) == codes.Unavailable:
		return launchNoAnswer
	}
	return launchFailed
}

// retryDelay is how long a run waits after a launch that got no answer and left
// nothing behind. It is 0 for any other outcome.
func (o launchOutcome) retryDelay() time.Duration {
	switch o {
	case launchNoAnswer:
		return launchPauseTime
	case launchWorkerDown:
		return waitDelay
	}
	return 0
}

// pausedError is why a launch was not tried: an earlier one got no answer from
// Substrate, and no launch calls it before until.
type pausedError struct{ until time.Time }

func (p pausedError) Error() string {
	return "Substrate does not answer; no launch before " + p.until.UTC().Format(time.RFC3339)
}

// pausedUntil is the end of the pause that err, the error of a launch, is about.
// ok is false for any other error.
func pausedUntil(err error) (until time.Time, ok bool) {
	var p pausedError
	ok = errors.As(err, &p)
	return p.until, ok
}

// launchPause says whether a launch on runner has to wait, and until when. A Job
// never does. A launch that gets no answer holds the loop it runs in for up to
// its time limit, and the reviews on Kubernetes wait behind it. Once the pause is
// over the next launch tries again.
func (e *Engine) launchPause(runner string) (until time.Time, paused bool) {
	if runner != store.RunnerSubstrate {
		return time.Time{}, false
	}
	now := e.now()
	e.actorMu.Lock()
	defer e.actorMu.Unlock()
	if e.launchPaused.IsZero() {
		return time.Time{}, false
	}
	if now.Before(e.launchPaused) {
		return e.launchPaused, true
	}
	e.launchPaused = time.Time{}
	e.log().Info("the pause is over; launching on Substrate again")
	return time.Time{}, false
}

// noteLaunch starts a pause when err, the error of a launch on runner, says that
// Substrate did not answer. One worker that is down starts none. ctx is the
// context of the caller: when it ended, pergent.sh stops, and that says nothing
// about Substrate. The review loop and the scan loop share the pause.
func (e *Engine) noteLaunch(ctx context.Context, runner string, err error) {
	if runner != store.RunnerSubstrate || ctx.Err() != nil || afterLaunch(err) != launchNoAnswer {
		return
	}
	now := e.now()
	e.actorMu.Lock()
	defer e.actorMu.Unlock()
	started := !now.Before(e.launchPaused)
	e.launchPaused = now.Add(launchPauseTime)
	if started {
		e.log().Warn("Substrate does not answer; no review and no scan is launched there for a while", "pause", launchPauseTime,
			"error", e.redact(err.Error()))
	}
}

// actorLeft says whether a launch of name that failed may have left an actor
// behind. The runner closes the actor run only when everything is gone. When
// that can't be read, the answer is yes.
func (e *Engine) actorLeft(ctx context.Context, name string) bool {
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	a, found, err := e.Store.ActorRun(sctx, name)
	return err != nil || (found && !a.Closed)
}

// endedActor is an actor that is not deleted yet and whose run, reviewer or
// scan is over since ended.
type endedActor struct {
	job   jobLog
	ended time.Time
	log   *slog.Logger
}

// actorDue says whether the actor of a run that is over since ended can go:
// its log was taken (or there is none to take), or it had its time to exit. The
// log pass takes the log of one that exits in that time.
func actorDue(logDone bool, ended, now time.Time) bool {
	return logDone || now.Sub(ended) >= actorExitGrace
}

// cleanupDue says whether the cleanup of a superseded run or reviewer can take
// its log and delete its Job. One that gave its result (reported) before it was
// superseded, as when the next model entry takes over, has no log yet: its actor
// sends it when it exits. So that actor stays until obs shows its exit, or until
// it had its time (actorDue). An actor that was superseded while it ran goes at
// once, and so does any Job.
func cleanupDue(runner string, reported time.Time, logDone bool, obs kube.Observation, now time.Time) bool {
	return runner != store.RunnerSubstrate || reported.IsZero() || !obs.Exists || obs.Finished || actorDue(logDone, reported, now)
}

// awaitExit looks at the Job j of a superseded row for its cleanup. wait says
// that its actor still has to exit (cleanupDue): the cleanup leaves the row, and
// the one try to take its log, for a later pass. obs is what it saw, the zero
// value when it did not have to look.
func (e *Engine) awaitExit(ctx context.Context, j jobLog, reported time.Time) (obs kube.Observation, wait bool) {
	now := e.now()
	logDone := e.logTriedAlready(j.key)
	if cleanupDue(j.runner, reported, logDone, kube.Observation{Exists: true}, now) {
		return kube.Observation{}, false
	}
	runner, err := e.agentRunner(j.runner)
	if err != nil {
		return kube.Observation{}, false // the delete says so
	}
	obs, err = runner.Inspect(ctx, j.jobName, now)
	if err != nil {
		// The cleanup comes back every 2 seconds.
		e.warnEvery("await-exit", "couldn't inspect a superseded job for its log; will try again", "job", j.jobName,
			"error", e.redact(err.Error()))
		return kube.Observation{}, true
	}
	return obs, !cleanupDue(j.runner, reported, logDone, obs, now)
}

// freeActors deletes the actors in list that are due, each after its log: the
// secrets to hide in it go with the actor. A delete that fails is tried again
// on the next pass, after the others. The sweep is the last to try.
func (e *Engine) freeActors(ctx context.Context, list []endedActor, now time.Time) {
	start := time.Now()
	for _, a := range e.failedLast(list) {
		if ctx.Err() != nil || time.Since(start) >= actorFreeTime {
			return
		}
		if a.job.runner != store.RunnerSubstrate || !actorDue(e.logTriedAlready(a.job.key), a.ended, now) {
			continue
		}
		// Nothing when the log was taken already.
		e.captureJobLog(ctx, a.job, kube.Observation{}, a.log, supersededLogTimeout)
		if err := e.DeleteAgentJob(ctx, a.job.runner, a.job.jobName); err != nil {
			a.log.Warn("couldn't delete the actor of a run that is over; will try again", "error", e.redact(err.Error()))
			continue
		}
		a.log.Info("deleted the actor of a run that is over")
	}
}

// failedLast is list with the actors whose delete failed at the end, the one
// that waits the longest first.
func (e *Engine) failedLast(list []endedActor) []endedActor {
	e.actorMu.Lock()
	defer e.actorMu.Unlock()
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b endedActor) int {
		return e.actorFailed[a.job.jobName].Compare(e.actorFailed[b.job.jobName])
	})
	return list
}

// noteActorDelete remembers when the delete of the actor name failed, and
// forgets it when err is nil. The names that are old go too.
func (e *Engine) noteActorDelete(name string, err error) {
	now := e.now()
	e.actorMu.Lock()
	defer e.actorMu.Unlock()
	for n, at := range e.actorFailed {
		if now.Sub(at) > logWindow {
			delete(e.actorFailed, n)
		}
	}
	if err == nil {
		delete(e.actorFailed, name)
		return
	}
	if e.actorFailed == nil {
		e.actorFailed = map[string]time.Time{}
	}
	e.actorFailed[name] = now
}

// actorDeleteWaits says whether the delete of the Job name failed a moment ago,
// on Substrate. A Job never waits.
func (e *Engine) actorDeleteWaits(runner, name string) bool {
	if runner != store.RunnerSubstrate {
		return false
	}
	e.actorMu.Lock()
	defer e.actorMu.Unlock()
	at, failed := e.actorFailed[name]
	return failed && e.now().Sub(at) < actorDeleteWait
}

// freeReviewActors is freeActors for the runs and the reviewers that are over.
// It reads the store only when there is a Substrate runner. A failure is
// logged, never returned.
func (e *Engine) freeReviewActors(ctx context.Context, now time.Time) {
	if e.Substrate == nil || ctx.Err() != nil {
		return
	}
	var list []endedActor
	runs, err := e.Store.EndedRunsWithActor(ctx)
	if err != nil {
		e.log().Warn("couldn't list the actors of the reviews that are over; will try again", "error", e.redact(err.Error()))
	}
	for _, run := range runs {
		list = append(list, endedActor{job: e.runJob(run), ended: run.ReportedAt, log: e.log().With("run", run.ID, "job", run.JobName)})
	}
	ms, err := e.Store.EndedReviewMembersWithActor(ctx)
	if err != nil {
		e.log().Warn("couldn't list the actors of the reviewers that are over; will try again", "error", e.redact(err.Error()))
	}
	for _, m := range ms {
		list = append(list, endedActor{job: e.memberJob(m, false), ended: m.ReportedAt,
			log: e.log().With("run", m.RunID, "member", m.ID, "reviewer", m.Reviewer, "job", m.JobName)})
	}
	e.freeActors(ctx, list, now)
}

// freeSecurityActors is freeActors for the security scans that are over.
func (e *Engine) freeSecurityActors(ctx context.Context, now time.Time) {
	if e.Substrate == nil || ctx.Err() != nil {
		return
	}
	scans, err := e.Store.EndedSecurityScansWithActor(ctx)
	if err != nil {
		e.log().Warn("security scan: couldn't list the actors of the scans that are over; will try again", "error", e.redact(err.Error()))
		return
	}
	var list []endedActor
	for _, sc := range scans {
		var at time.Time
		if sc.FinishedAt != nil {
			at = *sc.FinishedAt
		}
		list = append(list, endedActor{job: e.securityJob(sc), ended: at, log: e.log().With("scan", sc.ID, "job", sc.JobName)})
	}
	e.freeActors(ctx, list, now)
}

// sweepActors asks the Substrate runner to delete what no delete reached, at
// most every actorSweepEvery. An error is logged: the next sweep tries again.
// Only the engine's loop calls it.
func (e *Engine) sweepActors(ctx context.Context, now time.Time) {
	s, ok := e.Substrate.(actorSweeper)
	if !ok || ctx.Err() != nil || (!e.actorSwept.IsZero() && now.Sub(e.actorSwept) < actorSweepEvery) {
		return
	}
	e.actorSwept = now
	if err := s.Sweep(ctx, now); err != nil && ctx.Err() == nil {
		e.log().Warn("the sweep of the Substrate actors failed; the next one tries again", "error", e.redact(err.Error()))
	}
}

// deleteStuck deletes a stuck Job before its run is reported. An actor stays
// until after the report (freeReviewActors): without it the next look at a run
// that could not be reported would give the wrong reason.
func deleteStuck(ctx context.Context, runner AgentRunner, runnerName, jobName string) error {
	if runnerName == store.RunnerSubstrate {
		return nil
	}
	return runner.Delete(ctx, jobName)
}

// launchJob starts the Job p of the dispatch on its runner. Substrate gets a
// time limit, and is not called during a pause (pausedError).
func (d *dispatcher) launchJob(ctx context.Context, p kube.JobParams, s kube.Secrets) error {
	runner, err := d.e.agentRunner(d.runner)
	if err != nil {
		return err
	}
	if until, paused := d.e.launchPause(d.runner); paused {
		return pausedError{until}
	}
	lctx := ctx
	if d.runner == store.RunnerSubstrate {
		var cancel context.CancelFunc
		lctx, cancel = context.WithTimeout(ctx, actorLaunchTimeout)
		defer cancel()
	}
	err = runner.Launch(lctx, p, s)
	d.e.noteLaunch(ctx, d.runner, err)
	return err
}

// afterFailedLaunch decides what follows err, the error of the launch of the Job
// name. With no free worker the run waits, and no attempt is counted. The same
// goes for a Substrate or a worker that does not answer, unless something may be
// left of the launch. Anything else is a failed attempt. A Job left over from an
// earlier attempt of this run that never got recorded is removed first, so the
// next attempt can start afresh.
func (d *dispatcher) afterFailedLaunch(ctx context.Context, name string, err error) error {
	if until, paused := pausedUntil(err); paused {
		return d.postpone(ctx, until)
	}
	outcome := afterLaunch(err)
	switch outcome {
	case launchNoCapacity:
		d.log.Info("no Substrate worker is free; the review waits for one", "delay", waitDelay)
		return d.postpone(ctx, d.e.now().Add(waitDelay))
	case launchLeftover:
		if d.runner == store.RunnerSubstrate {
			live, oerr := d.liveActor(ctx, name)
			if oerr != nil {
				return d.retryLaunch(ctx, fmt.Errorf("launch job: %w (reading its run failed too: %v)", err, oerr))
			}
			if live {
				d.log.Warn("not starting the review again: its actor runs already", "job", name)
				return nil
			}
		}
		d.deleteJob(ctx, d.runner, name)
	case launchNoAnswer, launchWorkerDown:
		if d.runner == store.RunnerSubstrate && ctx.Err() == nil && !d.e.actorLeft(ctx, name) {
			d.log.Info("the launch on Substrate got no answer; the review waits", "delay", outcome.retryDelay(),
				"error", d.redact(err.Error()))
			return d.postpone(ctx, d.e.now().Add(outcome.retryDelay()))
		}
	}
	return d.retryLaunch(ctx, fmt.Errorf("launch job: %w", err))
}

// retryLaunch is retry for err, the error of a launch.
func (d *dispatcher) retryLaunch(ctx context.Context, err error) error {
	return d.retryAs(ctx, err, launchFailure(d.runner, d.api, err))
}

// launchFailure is what a run ends with when the last launch it gets failed with
// err. On Substrate err can name the actor, the atespace, the registry and
// addresses of the cluster, and the reason is on the merge request. So the reason
// is a fixed one and err goes in the detail, which only admins see. An error in
// pergent.sh's own words (kube.Refused) is the reason itself, except for an API
// review: its caller gets a fixed one always. A Job has no detail, as before.
func launchFailure(runner string, api bool, err error) store.Failure {
	f := startFailure(api, err)
	if runner != store.RunnerSubstrate || (!api && kube.IsRefused(err)) {
		return f
	}
	if !api {
		f.Reason = reasonCouldntStartSubstrate
	}
	f.Detail = err.Error()
	return f
}

// liveActor says whether the actor name is recorded on a run that runs. This
// dispatch recorded none yet, so it is of another pergent.sh that claimed the
// run before it, as during a rollout. It is watched by its row.
func (d *dispatcher) liveActor(ctx context.Context, name string) (bool, error) {
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	owner, err := d.e.Store.ActorOwner(sctx, name)
	return owner.Running, err
}
