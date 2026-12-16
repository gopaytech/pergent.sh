package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// watchGrace is how long a finished or vanished Job's result may still be
	// on its way before the run is reported as failed.
	watchGrace = 60 * time.Second
	// unlaunchedAfter is how old a claim without a Job must be before the
	// watcher puts the run back in the queue. StartTerm does that first, with
	// no wait; this is for what it couldn't put back. The dispatcher runs in
	// the same goroutine as the watcher, so no claim it holds is ever seen. A
	// claim can be of the leader before, so the margin covers the difference
	// between the clocks of two pods.
	unlaunchedAfter = 5 * time.Minute

	reasonDisappeared    = "the review job disappeared before sending a result"
	reasonFinishedNoSend = "the review job finished without sending a result"
	// reasonRunnerGone is for a row whose runner this build can't use (for
	// example after a rollback), once its result token has expired.
	reasonRunnerGone = "the runner that started this review is not available"
)

// WatchOnce looks at the Job of every running run and turns a Job that can no
// longer send a result into the run's failure reason, so the publisher posts
// it instead of the merge request hearing nothing:
//   - a Job stuck on an unrecoverable start error has what it left kept, is
//     deleted, then reported;
//   - a Job gone for 60 s after dispatch is reported;
//   - a Job finished for 60 s without a result is reported, with why it
//     failed when the cluster says.
//
// Each report names the step the Job failed at. Along the way it keeps the
// log of each finished Job once, and the diagnostics of a failed one (see
// captureLog), whether its run is still running or already reported.
//
// The Jobs of a multi review's running reviewers are watched the same way
// (watchMember): such a Job fails its member, never the run.
//
// It also records the checkout time a Job measured, the Job's pod and how far
// its checkout got, deletes an API review's files once its checkout is done
// (or its Job is reported), and requeues runs claimed
// over 5 minutes ago that never got a Job, and members the same. On Substrate it
// also deletes the actor of each run and member that is over, once its log is
// kept, and sweeps what is left every 5 minutes; a stuck actor is reported
// first and then deleted. A result that wins the race with a
// report is kept. One Job the cluster can't be asked about is logged and
// skipped; the returned error joins store failures.
func (e *Engine) WatchOnce(ctx context.Context) error {
	now := e.now()
	var errs []error
	wake := false

	if n, err := e.Store.RecoverUnlaunched(ctx, now.Add(-unlaunchedAfter)); err != nil {
		errs = append(errs, fmt.Errorf("watch: requeue stranded runs: %w", err))
	} else if n > 0 {
		e.log().Warn("requeued runs stranded before their job started", "runs", n)
		wake = true
	}

	if n, err := e.Store.RecoverUnlaunchedReviewMembers(ctx, now.Add(-unlaunchedAfter)); err != nil {
		errs = append(errs, fmt.Errorf("watch: requeue stranded reviewers: %w", err))
	} else if n > 0 {
		e.log().Warn("requeued reviewers stranded before their job started", "members", n)
		wake = true
	}

	runs, err := e.Store.RunningRuns(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("watch: list running runs: %w", err))
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			break
		}
		if run.JobName == "" {
			continue
		}
		reported, err := e.watch(ctx, run, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("watch run %s: %w", run.ID, err))
		}
		wake = wake || reported
	}
	reported, err := e.watchMembers(ctx, now)
	if err != nil {
		errs = append(errs, err)
	}
	wake = wake || reported
	if err := e.captureReportedLogs(ctx, now); err != nil && ctx.Err() == nil {
		// The log is a convenience: a failure here is logged, never returned.
		e.log().Info("couldn't list the runs whose log is to be kept", "error", e.redact(err.Error()))
	}
	// After the reports and the logs of this pass: both need the actor.
	e.freeReviewActors(ctx, now)
	e.sweepActors(ctx, now)
	if wake {
		e.Wake()
	}
	return errors.Join(errs...)
}

// watch handles one running run. It reports whether it reported the run.
func (e *Engine) watch(ctx context.Context, run store.Run, now time.Time) (bool, error) {
	log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath,
		"mr", run.MR.IID, "head", run.HeadSHA, "job", run.JobName)
	runner, err := e.agentRunner(run.Runner)
	if err != nil {
		if !tokenExpired(run.TokenExpiresAt, now) {
			log.Warn("couldn't inspect the review job; will look again", "runner", run.Runner, "error", e.redact(err.Error()))
			return false, nil
		}
		// No result can come any more: end the run, never as a pass.
		log.Warn("the review job's runner can't be used and its token expired", "runner", run.Runner, "error", e.redact(err.Error()))
		return e.reportLostRun(ctx, run, kube.Failure{Step: kube.StepUnknown, Reason: reasonRunnerGone}, now, log)
	}
	obs, err := runner.Inspect(ctx, run.JobName, now)
	if err != nil {
		log.Warn("couldn't inspect the review job; will look again", "error", e.redact(err.Error()))
		return false, nil
	}

	// The pod and how far its checkout got, for the review page and for the
	// step a deadline hit (the deadline takes the pod with it).
	if obs.PodName != "" && obs.PodName != run.PodName {
		if err := e.Store.SetRunPod(ctx, run.ID, obs.PodName); err != nil {
			log.Info("couldn't record the review job's pod", "error", e.redact(err.Error()))
		}
	}
	seen := max(run.CheckoutSeen, obs.Checkout)
	if seen > run.CheckoutSeen {
		if err := e.Store.AdvanceCheckoutSeen(ctx, run.ID, seen); err != nil {
			log.Info("couldn't record how far the checkout got", "error", e.redact(err.Error()))
		}
	}
	// An API review's files are read by its checkout alone: they go once it
	// is done.
	isAPI := run.Kind == store.KindAPI
	if isAPI && run.CheckoutSeen < 2 && seen >= 2 {
		e.deleteFiles(ctx, run.Runner, run.JobName, log)
	}
	if obs.Failure.Deadline {
		if obs.Failure.Step == kube.StepClone {
			// The deadline killed the checkout.
			seen = max(seen, 1)
		}
		obs.Failure = kube.DeadlineFailure(seen)
	}

	if obs.Exists && obs.Finished {
		// The Job is deleted an hour after it finishes: keep its log now.
		e.captureLog(ctx, run, obs, log)
	}

	// The checkout container also clones the linked repositories of a run that
	// has them: that time is not the repository's, and would lengthen the
	// deadline of a later review that clones nothing else. An API review
	// clones nothing and has no repository.
	if obs.Clone > 0 && len(run.LinkedRepos) == 0 && !isAPI {
		seconds := int((obs.Clone + time.Second - 1) / time.Second)
		if err := e.Store.SetCloneSeconds(ctx, run.MR.Instance, run.MR.ProjectID, seconds); err != nil {
			log.Warn("couldn't record the checkout time", "error", e.redact(err.Error()))
		}
	}

	var f kube.Failure
	switch {
	case obs.Stuck.Reason != "":
		// Its pod, events and Secret go with the Job: keep what it left, and
		// redact the detail, first.
		e.captureLog(ctx, run, obs, log)
		f = obs.Stuck
		f.Detail = e.redactDetail(ctx, run.Runner, run.JobName, f.Detail, log)
		if err := deleteStuck(ctx, runner, run.Runner, run.JobName); err != nil {
			log.Warn("couldn't delete the stuck review job; will try again", "reason", f.Reason, "error", e.redact(err.Error()))
			return false, nil
		}
	case !obs.Exists:
		if now.Sub(run.DispatchedAt) < watchGrace {
			return false, nil
		}
		f = kube.Failure{Step: kube.StepUnknown, Reason: reasonDisappeared}
	case obs.Finished:
		if now.Sub(obs.FinishedAt) < watchGrace {
			return false, nil
		}
		f = obs.Failure
		if f.Reason == "" {
			f = kube.Failure{Step: kube.StepDelivery, Reason: reasonFinishedNoSend}
		}
		f.Detail = e.redactDetail(ctx, run.Runner, run.JobName, f.Detail, log)
	default:
		return false, nil
	}

	return e.reportLostRun(ctx, run, f, now, log)
}

// tokenExpired reports whether a result token with expiry exp has expired.
// A zero exp (no token recorded) has not.
func tokenExpired(exp, now time.Time) bool { return !exp.IsZero() && now.After(exp) }

// reportLostRun reports run, whose Job can send no result, as failed with f,
// and does what follows a failed run. It reports whether it reported the run.
func (e *Engine) reportLostRun(ctx context.Context, run store.Run, f kube.Failure, now time.Time, log *slog.Logger) (bool, error) {
	isAPI := run.Kind == store.KindAPI
	if isAPI {
		// The Job can't read them any more; its deletion would remove them
		// only later.
		e.deleteFiles(ctx, run.Runner, run.JobName, log)
	}
	changed, err := e.Store.ReportFailure(ctx, run.ID, store.Failure{Reason: f.Reason, Step: f.Step, Detail: f.Detail}, now)
	if err != nil {
		return false, fmt.Errorf("report failure: %w", err)
	}
	if !changed {
		log.Info("the run got its result meanwhile; not reporting the job", "reason", f.Reason)
		return false, nil
	}
	log.Warn("review job ended without a result; run reported as failed", "reason", f.Reason, "step", f.Step)
	if isAPI {
		// No repository to raise a "Needs attention" item on.
		return true, nil
	}
	if strings.Contains(f.Reason, "OOMKilled") {
		e.refreshOutOfMemory(ctx, run.MR.Instance, run.ProjectPath)
	}
	if f.Step == kube.StepClone {
		e.refreshCloneFailing(ctx, run.MR.Instance, run.ProjectPath)
	}
	return true, nil
}

// watchMembers watches the Job of every running reviewer whose run still
// waits for it. A member whose run is gone is left to the sweep
// (CleanupOnce). It reports whether it reported a member.
func (e *Engine) watchMembers(ctx context.Context, now time.Time) (bool, error) {
	ms, err := e.Store.RunningReviewMembers(ctx)
	if err != nil {
		return false, fmt.Errorf("watch: list running reviewers: %w", err)
	}
	var errs []error
	reported := false
	runs := map[string]*store.Run{}
	for _, m := range ms {
		if ctx.Err() != nil {
			break
		}
		if m.JobName == "" {
			continue
		}
		run, seen := runs[m.RunID]
		if !seen {
			r, found, err := e.Store.MultiReviewRun(ctx, m.RunID)
			if err != nil {
				errs = append(errs, fmt.Errorf("watch member %s: load the multi review's run: %w", m.ID, err))
				continue
			}
			if found {
				run = &r
			}
			runs[m.RunID] = run
		}
		if run == nil {
			continue
		}
		r, err := e.watchMember(ctx, m, *run, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("watch member %s: %w", m.ID, err))
		}
		reported = reported || r
	}
	return reported, errors.Join(errs...)
}

// watchMember is watch for the Job of the running reviewer m, whose run
// waits for it: it records the pod and how far the checkout got, keeps the
// log of a finished Job, deletes a stuck Job, and fails the member when its
// Job is stuck, gone or finished without a result past watchGrace. It sets
// no checkout time and raises no "Needs attention" item, and it never
// touches the run. An API review never runs multi review, so no member Job
// has files to delete. It reports whether it reported the member.
func (e *Engine) watchMember(ctx context.Context, m store.ReviewMember, run store.Run, now time.Time) (bool, error) {
	log := e.log().With("run", run.ID, "member", m.ID, "reviewer", m.Reviewer, "instance", run.MR.Instance,
		"project", run.ProjectPath, "mr", run.MR.IID, "head", run.HeadSHA, "job", m.JobName)
	runner, err := e.agentRunner(m.Runner)
	if err != nil {
		if !tokenExpired(m.TokenExpiresAt, now) {
			log.Warn("couldn't inspect the member's job; will look again", "runner", m.Runner, "error", e.redact(err.Error()))
			return false, nil
		}
		// No result can come any more: end the member, never as a pass.
		log.Warn("the member job's runner can't be used and its token expired", "runner", m.Runner, "error", e.redact(err.Error()))
		return e.reportLostMember(ctx, m, kube.Failure{Step: kube.StepUnknown, Reason: reasonRunnerGone}, now, log)
	}
	obs, err := runner.Inspect(ctx, m.JobName, now)
	if err != nil {
		log.Warn("couldn't inspect the member's job; will look again", "error", e.redact(err.Error()))
		return false, nil
	}
	if obs.PodName != "" && obs.PodName != m.PodName {
		if err := e.Store.SetReviewMemberPod(ctx, m.ID, obs.PodName); err != nil {
			log.Info("couldn't record the member job's pod", "error", e.redact(err.Error()))
		}
	}
	seen := max(m.CheckoutSeen, obs.Checkout)
	if seen > m.CheckoutSeen {
		if err := e.Store.AdvanceReviewMemberCheckoutSeen(ctx, m.ID, seen); err != nil {
			log.Info("couldn't record how far the member's checkout got", "error", e.redact(err.Error()))
		}
	}
	if obs.Failure.Deadline {
		if obs.Failure.Step == kube.StepClone {
			seen = max(seen, 1)
		}
		obs.Failure = kube.DeadlineFailure(seen)
	}
	job := e.memberJob(m, len(run.LinkedRepos) > 0)
	if obs.Exists && obs.Finished {
		e.captureJobLog(ctx, job, obs, log, logTimeout)
	}

	var f kube.Failure
	switch {
	case obs.Stuck.Reason != "":
		e.captureJobLog(ctx, job, obs, log, logTimeout)
		f = obs.Stuck
		f.Detail = e.redactDetail(ctx, m.Runner, m.JobName, f.Detail, log)
		if err := deleteStuck(ctx, runner, m.Runner, m.JobName); err != nil {
			log.Warn("couldn't delete the member's stuck job; will try again", "reason", f.Reason, "error", e.redact(err.Error()))
			return false, nil
		}
	case !obs.Exists:
		if now.Sub(m.DispatchedAt) < watchGrace {
			return false, nil
		}
		f = kube.Failure{Step: kube.StepUnknown, Reason: reasonDisappeared}
	case obs.Finished:
		if now.Sub(obs.FinishedAt) < watchGrace {
			return false, nil
		}
		f = obs.Failure
		if f.Reason == "" {
			f = kube.Failure{Step: kube.StepDelivery, Reason: reasonFinishedNoSend}
		}
		f.Detail = e.redactDetail(ctx, m.Runner, m.JobName, f.Detail, log)
	default:
		return false, nil
	}

	return e.reportLostMember(ctx, m, f, now, log)
}

// reportLostMember reports member m, whose Job can send no result, as failed
// with f. It reports whether it reported the member.
func (e *Engine) reportLostMember(ctx context.Context, m store.ReviewMember, f kube.Failure, now time.Time, log *slog.Logger) (bool, error) {
	changed, err := e.Store.ReportReviewMemberFailure(ctx, m.ID, store.Failure{Reason: f.Reason, Step: f.Step, Detail: f.Detail}, now)
	if err != nil {
		return false, fmt.Errorf("report member failure: %w", err)
	}
	if !changed {
		log.Info("the member got its result meanwhile; not reporting the job", "reason", f.Reason)
		return false, nil
	}
	log.Warn("member job ended without a result; member reported as failed", "reason", f.Reason, "step", f.Step)
	return true, nil
}
