package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/ci"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// ciRecheckFor is how long after it was reported a published review is
	// checked again by the CI sweep, while its snapshot has a chosen job
	// that didn't pass: a lost CI event then only delays the gate.
	ciRecheckFor = 24 * time.Hour
	// ciRecheckEvery is how many sweeps apart the published reviews are
	// checked again (every 10 minutes): the runs waiting for CI are checked
	// on every sweep, and there are far more published reviews.
	ciRecheckEvery = 5
	// ciNoPipelineGrace is how long after a run was queued a head with none
	// of the chosen jobs still waits: GitLab creates a push's pipeline after
	// the merge request's hook, so the first look often finds nothing.
	ciNoPipelineGrace = 3 * time.Minute
	// ciEventTries is how many checks of one CI event may fail. The sweep that
	// finds the event again is two minutes apart, so a platform has about ten
	// minutes to come back, and a project that can't be read is not asked about
	// for ever.
	ciEventTries = 6
	// ciRetryAfter is how long a CI event waits at least after a failed check.
	// It is just under the time between two sweeps (ciInterval), so the next
	// sweep finds the event due. Other events wake the loop too, and with a
	// shorter wait they would use up its tries before those ten minutes.
	ciRetryAfter = 110 * time.Second
)

// ciSweepBudget bounds one CI sweep: it starts no check after it, and every
// platform call has it as its deadline, so a slow platform can't hold up the
// loop it shares with dispatch. A variable so tests can shorten it.
var ciSweepBudget = 30 * time.Second

// ciDispatchBudget bounds each CI read a dispatch makes (gateCI,
// addCIResults), so a slow platform can't hold up the engine loop. A variable
// so tests can shorten it.
var ciDispatchBudget = 60 * time.Second

// ciApproveBudget bounds the CI reads just before the approvals of one instance in
// one publish pass, all together (confirmCI). They run on the engine loop, so a
// slow platform can't hold it up for each approval again. A variable so tests can
// shorten it.
var ciApproveBudget = 30 * time.Second

// errNoCITime is why an approval waits for a later publish pass: its CI read did
// not get the full ciApproveBudget (rereadCIInTime). Nothing failed, so it counts
// no try (PublishOnce).
var errNoCITime = errors.New("other reviews of this instance used the time for CI reads in this pass")

// ciDroppedMsg is logged when the inputs have no room for ci-results.md.
const ciDroppedMsg = "reviewing without the CI job results: the inputs are too large for them"

// ciStore is what the CI wait needs from the store.
type ciStore interface {
	HoldForCI(ctx context.Context, id string, deadline time.Time) (bool, error)
	ReleaseCI(ctx context.Context, id string) (bool, error)
	MarkCIChecked(ctx context.Context, id string) error
	SetRunCI(ctx context.Context, id string, jobs []store.CIJobResult) error
	Republish(ctx context.Context, mr store.MRKey, headSHA, targetBranch string) (bool, error)
}

var _ ciStore = (*store.Store)(nil)

// ciStore is the store the dispatcher's CI calls go to: Store, unless a test
// set cis.
func (d *dispatcher) ciStore() ciStore {
	if d.cis != nil {
		return d.cis
	}
	return d.e.Store
}

// maxWaitingText is GitHub's limit for a status description (GitLab's is
// 255), in characters.
const maxWaitingText = 140

// waitingText is the pending status of a run waiting for CI, for example
// "Waiting for CI: test, cycode-scan". It names the jobs only, and fits
// maxWaitingText: the last names give way to ", +N more" first, then the
// first name is cut.
func waitingText(jobs []store.CIJob) string {
	const lead = "Waiting for CI: "
	names := make([]string, len(jobs))
	for i, j := range jobs {
		names[i] = j.Name
	}
	for k := len(names); k >= 1; k-- {
		d := lead + strings.Join(names[:k], ", ")
		if k < len(names) {
			d += fmt.Sprintf(", +%d more", len(names)-k)
		}
		if utf8.RuneCountInString(d) <= maxWaitingText {
			return d
		}
	}
	if len(names) == 0 {
		return lead
	}
	more := ""
	if n := len(names) - 1; n > 0 {
		more = fmt.Sprintf(", +%d more", n)
	}
	room := max(maxWaitingText-utf8.RuneCountInString(lead+more)-1, 0)
	name := []rune(names[0])
	return lead + string(name[:min(room, len(name))]) + "…" + more
}

// ciTarget is the head of run's change, as a CI read names it.
func ciTarget(run store.Run, _ Platform) forge.CITarget {
	return forge.CITarget{ProjectID: run.MR.ProjectID, Project: run.ProjectPath, Change: run.MR.IID, Head: run.HeadSHA}
}

// ciReader is the platform's CI reader; false when it can't read CI.
func ciReader(plat Platform) (forge.CIReader, bool) {
	if plat.Forge == nil {
		return nil, false
	}
	r, ok := plat.Forge.(forge.CIReader)
	return r, ok
}

// ciDone says whether the wait for snap's jobs is over at now: snap.Done(),
// except that within ciNoPipelineGrace of when run was queued a head with
// none of the jobs at all (every one missing) still waits for its pipeline.
func ciDone(snap ci.Snapshot, run store.Run, now time.Time) bool {
	if !snap.Done() {
		return false
	}
	if !now.Before(run.CreatedAt.Add(ciNoPipelineGrace)) {
		return true
	}
	for _, j := range snap.Jobs {
		if j.Result != ci.Missing {
			return true
		}
	}
	return len(snap.Jobs) == 0
}

// ciApplies says whether run waits for and reads CI jobs: the repository
// chose some, and it is a merge request's review. An API review has no
// pipeline.
func ciApplies(run store.Run, repo settings.Effective) bool {
	return len(repo.CIJobs.Jobs) > 0 && run.Kind != store.KindAPI
}

// gateCI checks the chosen CI jobs of the run's head once, status only, after
// the trust and quota gates. When every job has ended (or the head's CI is
// finished and the jobs not found are missing), or the run's deadline (when
// it was queued plus the wait) has passed, it is marked as checked and goes
// on: held is false. Within ciNoPipelineGrace of being queued, a head with
// none of the jobs yet is not over (ciDone). Otherwise it waits for CI (store.WaitCIPending) until
// the deadline, with the pending status waitingText and no Job; the CI sweep,
// a CI event or Start review queues it again. A read that fails, or is still
// going at ciDispatchBudget, holds it too: the deadline still releases it. A platform that can't read CI holds
// nothing, and at dispatch every job is unreadable. held is also true when
// the run went back to the queue; err is a store error only.
func (d *dispatcher) gateCI(ctx context.Context, plat Platform, repo settings.Effective) (held bool, err error) {
	e, run, st := d.e, d.run, d.ciStore()
	jobs := repo.CIJobs.Jobs
	deadline := run.CreatedAt.Add(repo.CIJobs.Wait())
	wait := false
	reader, canRead := ciReader(plat)
	switch {
	case !canRead:
		d.log.Info("not waiting for CI: pergent.sh can't read this platform's CI")
	case !e.now().Before(deadline):
		// Started long after it was queued: the wait is over already.
	default:
		bctx, bcancel := context.WithTimeout(ctx, ciDispatchBudget)
		snap, rerr := reader.ReadCI(bctx, ciTarget(run, plat), jobs, false)
		bcancel()
		switch {
		case rerr != nil && ctx.Err() != nil:
			return true, d.postpone(ctx, e.now())
		case rerr != nil:
			// A read past ciDispatchBudget is a failed read too.
			d.log.Warn("the CI jobs can't be read; the run waits for them until its deadline",
				"deadline", deadline, "error", d.redact(rerr.Error()))
			wait = true
		default:
			wait = !ciDone(snap, run, e.now())
		}
	}
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if !wait {
		if err := st.MarkCIChecked(sctx, run.ID); err != nil {
			// Unmarked, a later attempt of the run checks CI again, and
			// waits no longer than the deadline.
			d.log.Warn("couldn't record that CI was checked", "error", d.redact(err.Error()))
		}
		return false, nil
	}
	ok, err := st.HoldForCI(sctx, run.ID, deadline)
	if err != nil {
		return true, d.retry(ctx, fmt.Errorf("hold the run for CI: %w", err))
	}
	if !ok {
		// Superseded meanwhile: back to the queue, which a superseded run
		// doesn't go to.
		return true, d.postpone(ctx, e.now())
	}
	d.log.Info("run waits for its CI jobs", "reason", store.WaitCIPending, "deadline", deadline)
	d.announceHold(sctx, plat, waitingText(jobs), nil)
	return true, nil
}

// addCIResults reads the chosen jobs of the run's head once more, with the
// log or report each one asks for, and gives the review ci-results.md
// (ci.Build, then the run's own secrets and the LLM keys removed). The snapshot (no text) is
// recorded first, for the gate at publish: a lost write would decide the
// review without its CI jobs. A read that fails, or a platform that can't
// read CI, makes every job unreadable (error), and the file is still written;
// a read still going at ciDispatchBudget fails too, and then a job asking
// for its log or report also counts its text read as failed (TextFailed).
// The error is a store error (store.ErrRunGone for a run superseded
// meanwhile) or the read's when ctx ended.
func (d *dispatcher) addCIResults(ctx context.Context, plat Platform, repo settings.Effective, in *inputs.Inputs) error {
	jobs := repo.CIJobs.Jobs
	var snap ci.Snapshot
	reader, canRead := ciReader(plat)
	var rerr error
	overBudget := false
	if canRead {
		bctx, bcancel := context.WithTimeout(ctx, ciDispatchBudget)
		snap, rerr = reader.ReadCI(bctx, ciTarget(d.run, plat), jobs, true)
		overBudget = rerr != nil && bctx.Err() != nil
		bcancel()
		if rerr != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("read the CI jobs: %w", rerr)
			}
			d.log.Warn("the CI jobs can't be read; the review is told they are unreadable",
				"out_of_time", overBudget, "error", d.redact(rerr.Error()))
		}
	}
	if !canRead || rerr != nil {
		snap = unreadableCI(d.run.HeadSHA, jobs)
	}
	if overBudget {
		// Out of time with the text unread: a job that asks for text
		// counts its text read as failed, so a later status-only read
		// can't soften it (mergeCI). A status job has no text to lose.
		for i := range snap.Jobs {
			snap.Jobs[i].TextFailed = snap.Jobs[i].Read != "status"
		}
	}
	// A member's run recorded its snapshot when it was dispatched.
	if !d.isMember() {
		if err := d.ciStore().SetRunCI(ctx, d.run.ID, snap.Results()); err != nil {
			return err
		}
	}
	// ci.Build removes the known secret shapes. Every LLM key the registry
	// knows goes next, the longest first, then the run's own secrets.
	in.CIResults = []byte(d.redact(d.e.redact(string(ci.Build(snap)))))
	return nil
}

// unreadableCI is the snapshot of jobs on head when CI can't be read.
func unreadableCI(head string, jobs []store.CIJob) ci.Snapshot {
	s := ci.Snapshot{Head: head, Jobs: make([]ci.Job, 0, len(jobs))}
	for _, j := range jobs {
		s.Jobs = append(s.Jobs, ci.Job{
			Name: j.Name, Read: j.Read, Blocks: j.BlocksApproval,
			Result: ci.Unreadable, Ended: true, Reason: "error",
		})
	}
	return s
}

// sweepCI checks again (checkCIRun) every run waiting for CI and, on every
// ciRecheckEvery-th sweep (the first included), the newest published review
// of each change reported in the last ciRecheckFor whose snapshot has a job
// that didn't pass: a lost CI event only delays a run or its gate. The
// waiting runs go first, and the sweep stops at ciSweepBudget; what is left
// waits for the next one. One run's trouble is logged and left for the next
// sweep. It also wakes the loop for the stored CI events: those whose check
// failed, and those that a webhook gave another pod or an earlier term.
func (e *Engine) sweepCI(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	e.wakeCI()
	recheck := e.ciSweepRechecks()
	runs, err := e.Store.CIPendingRuns(ctx)
	if err != nil && ctx.Err() == nil {
		e.log().Error("CI sweep: couldn't list the runs waiting for CI", "error", e.redact(err.Error()))
	}
	if recheck {
		published, err := e.Store.CIRecheckRuns(ctx, e.now().Add(-ciRecheckFor))
		if err != nil && ctx.Err() == nil {
			e.log().Error("CI sweep: couldn't list the published reviews to check again", "error", e.redact(err.Error()))
		}
		for _, r := range published {
			if ciSweepWorth(r.CIJobs) {
				runs = append(runs, r)
			}
		}
	}
	e.sweepCIRuns(ctx, runs, e.checkCIRun)
}

// ciSweepRechecks counts a sweep and says whether it checks the published
// reviews too. Only the engine loop calls it.
func (e *Engine) ciSweepRechecks() bool {
	n := e.ciSweeps
	e.ciSweeps++
	return n%ciRecheckEvery == 0
}

// sweepCIRuns runs check on each of runs, in order, for at most
// ciSweepBudget. A shutdown (ctx) or the end of the budget stops it; neither
// is an error to log. It returns true when every run was checked with no error.
func (e *Engine) sweepCIRuns(ctx context.Context, runs []store.Run, check func(context.Context, store.Run) error) (all bool) {
	bctx, cancel := context.WithTimeout(ctx, ciSweepBudget)
	defer cancel()
	all = true
	for i, run := range runs {
		if ctx.Err() != nil {
			return false
		}
		if bctx.Err() != nil {
			e.log().Info("CI sweep: out of time; the next sweep checks the rest", "left", len(runs)-i)
			return false
		}
		err := check(bctx, run)
		if err == nil {
			continue
		}
		all = false
		if ctx.Err() != nil {
			continue
		}
		if bctx.Err() != nil {
			e.log().Info("CI sweep: out of time while checking a run; the next sweep tries again", "run", run.ID)
			continue
		}
		e.log().Error("CI sweep: couldn't check a run's CI jobs; the next sweep tries again",
			"run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath, "mr", run.MR.IID,
			"error", e.redact(err.Error()))
	}
	return all
}

// checkCIRun looks at run's CI jobs again, status only. A run waiting for CI
// is queued (and the dispatcher woken) once every chosen job has ended, at
// its deadline, or when its repository chooses no jobs any more or is gone.
// A published review, or one that waits to be published, is decided again, with
// no new review, when a chosen job's result changed. A review under way whose
// CI was read takes the new result into its snapshot, which its publish decides
// with. Any other run is left alone. Call it from the engine loop only: a
// re-decide puts the review back to be published, then writes the new snapshot,
// and that order is safe only because publish runs on the same goroutine, so it
// can't read the run in between. A dispatch, which writes the snapshot too, runs
// there as well.
func (e *Engine) checkCIRun(ctx context.Context, run store.Run) error {
	repo, ok, err := e.settings().Get(ctx, run.MR.Instance, run.ProjectPath)
	if err != nil {
		return fmt.Errorf("load repository settings: %w", err)
	}
	var jobs []store.CIJob
	if ok {
		jobs = repo.CIJobs.Jobs
	}
	plat, _ := e.Platforms.Get(run.MR.Instance)
	reader, canRead := ciReader(plat)
	if plat.Forge != nil && !canRead {
		// Connected, and its CI can't be read: there is nothing to wait for.
		jobs = nil
	}
	return e.checkCI(ctx, e.Store, reader, plat, run, jobs)
}

// checkCI is checkCIRun once the repository's chosen jobs and the platform's
// reader (nil: not connected) are known.
func (e *Engine) checkCI(ctx context.Context, st ciStore, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) error {
	switch {
	case run.State == store.Waiting && run.SkipReason == store.WaitCIPending:
		return e.releaseCI(ctx, st, reader, plat, run, jobs)
	case (run.State == store.Published || run.State == store.Reported) && run.Kind == store.KindMR:
		return e.redecideCI(ctx, st, reader, plat, run, jobs)
	case underWay(run) && run.Kind == store.KindMR:
		return e.updateCI(ctx, st, reader, plat, run, jobs)
	}
	return nil
}

// underWay says whether run is a review that has no result yet and is not held:
// queued, running, or a multi review whose reviewers run. Only one with a
// snapshot (Run.CIJobs) has CI jobs to update; a dispatch reads them for the
// others.
func underWay(run store.Run) bool {
	return run.State == store.Queued || run.State == store.Running ||
		run.State == store.Waiting && run.SkipReason == store.WaitReviewers
}

// releaseCI queues a run waiting for CI when its wait is over. A run with no
// deadline recorded is due: nothing would ever release it.
func (e *Engine) releaseCI(ctx context.Context, st ciStore, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) error {
	due := run.CIDeadline == nil || !e.now().Before(*run.CIDeadline)
	if len(jobs) > 0 && !due {
		if reader == nil {
			// Not connected: the deadline releases it.
			return nil
		}
		snap, err := reader.ReadCI(ctx, ciTarget(run, plat), jobs, false)
		if err != nil {
			return fmt.Errorf("read the CI jobs: %w", err)
		}
		if !ciDone(snap, run, e.now()) {
			return nil
		}
	}
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	ok, err := st.ReleaseCI(sctx, run.ID)
	if err != nil {
		return fmt.Errorf("queue the run waiting for CI: %w", err)
	}
	if ok {
		e.log().Info("run no longer waits for CI", "run", run.ID, "instance", run.MR.Instance,
			"project", run.ProjectPath, "mr", run.MR.IID, "deadline_passed", due)
		e.Wake()
	}
	return nil
}

// redecideCI decides a published or reported review again when a status-only
// read of the jobs it was decided with gives another result for one of them,
// while the repository still chooses CI jobs. The review is put back to be
// published first (Republish, of this run's head and target only); only then is
// the new snapshot written, so a failure leaves the old one, and the next check
// sees the change again. That order relies on publish running on the engine loop
// (see checkCIRun).
//
// A reported review keeps its backoff, and is published once more than needed:
// Republish can't know that no publish is under way.
func (e *Engine) redecideCI(ctx context.Context, st ciStore, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) error {
	next, changed, err := rereadCI(ctx, reader, plat, run, jobs)
	if err != nil || !changed {
		return err
	}
	log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath, "mr", run.MR.IID)
	// The pair is written whatever is left of the sweep's budget: a
	// republish with no new snapshot would only be decided the same again.
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	ok, err := st.Republish(sctx, run.MR, run.HeadSHA, run.TargetBranch)
	if err != nil {
		return fmt.Errorf("put the review back to be decided again: %w", err)
	}
	if !ok {
		log.Debug("a CI job's result changed, but the review isn't the change's newest any more, or of its head")
		return nil
	}
	if err := st.SetRunCI(sctx, run.ID, next); err != nil {
		if errors.Is(err, store.ErrRunGone) {
			log.Debug("a CI job's result changed, but the run was superseded meanwhile")
			return nil
		}
		return fmt.Errorf("record the CI jobs' new results: %w", err)
	}
	log.Info("a CI job's result changed; the review is decided again")
	e.Wake()
	return nil
}

// updateCI records the new results of the CI jobs of a review under way when a
// status-only read gives another one for one of them, while the repository still
// chooses CI jobs. The publish decides with them. The model doesn't see them: it
// has what the dispatch read.
//
// The Job can post its result meanwhile. The write still counts then: the publish
// runs on this goroutine, so it comes after.
func (e *Engine) updateCI(ctx context.Context, st ciStore, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) error {
	next, changed, err := rereadCI(ctx, reader, plat, run, jobs)
	if err != nil || !changed {
		return err
	}
	log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath, "mr", run.MR.IID)
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := st.SetRunCI(sctx, run.ID, next); err != nil {
		if errors.Is(err, store.ErrRunGone) {
			log.Debug("a CI job's result changed, but the run was superseded meanwhile")
			return nil
		}
		return fmt.Errorf("record the CI jobs' new results: %w", err)
	}
	log.Info("a CI job's result changed while the review runs; the review is decided with the new one")
	return nil
}

// confirmCI reads the CI jobs of run, which is about to be approved, once more,
// status only, and returns it with the results of now. They are stored first,
// so the run page and a later check have what the review was decided with. An
// event only says that something changed: it can be lost, or not be checked yet.
//
// It reads nothing for a run with no blocking job in its snapshot, when the
// repository chooses no jobs any more (jobs), or on a platform whose CI can't be
// read. Such a run needs none of the time below.
//
// The reads of one instance share ciApproveBudget in a publish pass. A run that
// finds nothing left, or whose read is cut off with less than the full time, gets
// errNoCITime: it waits for a later pass and loses no try, on the last one either.
//
// Any other read that fails, or takes the full time, is an error that counts as a
// try, and the approval waits for the next publish. On the last try every job is
// unreadable instead: the review is posted, not approved, and its status is
// failed. A give-up would post no comment, could set a neutral status, which is
// success on GitLab, and would be final. The sweep looks at an unreadable job
// again.
//
// A new result that can't be stored is an error too, as for a run that was
// superseded meanwhile (store.ErrRunGone), which has no next try.
func (e *Engine) confirmCI(ctx context.Context, st ciStore, plat Platform, run store.Run, jobs []store.CIJob) (store.Run, error) {
	reader, canRead := ciReader(plat)
	if !canRead || len(jobs) == 0 || !slices.ContainsFunc(run.CIJobs, func(j store.CIJobResult) bool { return j.Blocks }) {
		return run, nil
	}
	next, changed, err := e.rereadCIInTime(ctx, reader, plat, run, jobs)
	log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath, "mr", run.MR.IID)
	what := "a CI job's result changed just before the approval; the review is decided with the new one"
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errNoCITime) || run.Attempts+1 < store.MaxPublishAttempts {
			return run, fmt.Errorf("before the approval: %w", err)
		}
		log.Warn("the CI jobs can't be read before the approval, on the last try", "error", e.redact(err.Error()))
		next, changed = unreadableResults(run.CIJobs), true
		what = "the review is posted with its CI jobs unreadable, and not approved"
	}
	if !changed {
		return run, nil
	}
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := st.SetRunCI(sctx, run.ID, next); err != nil {
		return run, fmt.Errorf("record the CI jobs' new results: %w", err)
	}
	log.Info(what)
	run.CIJobs = next
	return run, nil
}

// rereadCIInTime is rereadCI with what is left of ciApproveBudget for the instance
// of run in this publish pass. It notes in ciSpent what the read took. With
// nothing left it reads nothing and fails with errNoCITime. So does a read that
// began with less than the full time, when that limit cut it off.
func (e *Engine) rereadCIInTime(ctx context.Context, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) (next []store.CIJobResult, changed bool, err error) {
	instance := run.MR.Instance
	left := ciApproveBudget - e.ciSpent[instance]
	if left <= 0 {
		return nil, false, errNoCITime
	}
	// The real clock, as for the deadline, and taken before it: a read that is cut
	// off leaves nothing.
	began := time.Now()
	rctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	next, changed, err = rereadCI(rctx, reader, plat, run, jobs)
	if e.ciSpent == nil {
		e.ciSpent = map[string]time.Duration{}
	}
	e.ciSpent[instance] += time.Since(began)
	if err != nil && left < ciApproveBudget && rctx.Err() != nil && ctx.Err() == nil && noAnswer(err) {
		err = errNoCITime
	}
	return next, changed, err
}

// noAnswer reports whether a read of a platform failed because no answer came: a
// limit cut it off, or the connection failed. An answer with an error status is
// not one of these, also when the time was over before the next try.
func noAnswer(err error) bool {
	var ie *github.InstallationError
	if errors.As(err, &ie) {
		return ie.Status == 0
	}
	return errors.Is(err, context.DeadlineExceeded) || gitlab.ConnectionFailed(err) || github.ConnectionFailed(err)
}

// unreadableResults is stored with every job unreadable, as after a read that
// failed. What the review was given stays, and so does an entry whose text read
// failed: it is unreadable already, and mergeCI has its own rule for it.
func unreadableResults(stored []store.CIJobResult) []store.CIJobResult {
	out := slices.Clone(stored)
	for i := range out {
		if !out[i].TextFailed {
			out[i].Result, out[i].Reason = string(ci.Unreadable), "error"
		}
	}
	return out
}

// rereadCI is the snapshot of run after a status-only read of the jobs it has,
// and whether a result changed (mergeCI). It reads nothing, and nothing changed,
// when run has no snapshot, the repository chooses no jobs any more or the
// platform is not connected (reader nil).
func rereadCI(ctx context.Context, reader forge.CIReader, plat Platform, run store.Run, jobs []store.CIJob) (next []store.CIJobResult, changed bool, err error) {
	if len(jobs) == 0 || reader == nil || len(run.CIJobs) == 0 {
		return nil, false, nil
	}
	// The run's own jobs, not the repository's later choice: the review keeps
	// what it was dispatched with.
	asked := make([]store.CIJob, len(run.CIJobs))
	for i, j := range run.CIJobs {
		asked[i] = store.CIJob{Name: j.Name, Read: j.Read, BlocksApproval: j.Blocks}
	}
	snap, err := reader.ReadCI(ctx, ciTarget(run, plat), asked, false)
	if err != nil {
		return nil, false, fmt.Errorf("read the CI jobs: %w", err)
	}
	next, changed = mergeCI(run.CIJobs, snap.Results())
	return next, changed, nil
}

// ciSweepWorth says whether the sweep checks a published review again: some
// job didn't pass and can still change (mergeCI). A job whose report read
// failed is kept as it is, so a review with no other job that didn't pass
// can only change on a job that passed, which a CI event reports.
func ciSweepWorth(stored []store.CIJobResult) bool {
	for _, j := range stored {
		if j.Result != string(ci.Passed) && (!j.TextFailed || j.Read == "log") {
			return true
		}
	}
	return false
}

// mergeCI is the snapshot to store after a status-only read of a review's
// jobs, and whether a job's result or reason changed. Each stored entry takes
// the read's result and reason, and keeps what the review was given (what was
// read, its size and cut) and whether it blocks. An entry whose text read
// failed (TextFailed) is kept as it is: a status-only read can't say the text
// could be read now. The one exception is a log job read as passed, which
// turns passed: a passed job's log is never read, so the review lacked
// nothing. A stored job the read lacks is kept as it is.
func mergeCI(stored, read []store.CIJobResult) ([]store.CIJobResult, bool) {
	byName := make(map[string]store.CIJobResult, len(read))
	for _, r := range read {
		byName[r.Name] = r
	}
	out := make([]store.CIJobResult, len(stored))
	changed := false
	for i, s := range stored {
		out[i] = s
		r, ok := byName[s.Name]
		if !ok {
			continue
		}
		if s.TextFailed {
			if s.Read == "log" && r.Result == string(ci.Passed) {
				out[i].Result, out[i].Reason, out[i].TextFailed = r.Result, r.Reason, false
				changed = true
			}
			continue
		}
		if r.Result != s.Result || r.Reason != s.Reason {
			out[i].Result, out[i].Reason = r.Result, r.Reason
			changed = true
		}
	}
	return out, changed
}

// ciCh is the wake-up channel for the stored CI events, created on first use
// with room for one.
func (e *Engine) ciCh() chan struct{} {
	e.ciOnce.Do(func() { e.ciWake = make(chan struct{}, 1) })
	return e.ciWake
}

// wakeCI asks the loop to look at the stored CI events. It never blocks;
// wake-ups that arrive while one is pending are merged into it.
func (e *Engine) wakeCI() {
	select {
	case e.ciCh() <- struct{}{}:
	default:
	}
}

// CIChanged tells the engine that a CI job or pipeline of head changed on
// project of instance. Checking a run is the loop's work (checkCIRun is safe on
// that goroutine only), so the event is stored for it. An event of a head that
// is stored already is merged into it, with all its tries again. With an error
// the event is lost.
func (e *Engine) CIChanged(ctx context.Context, instance, project, head string) error {
	return e.ciReported(ctx, store.CIEvent{Instance: instance, Project: project, Head: head})
}

// CIChangedMR is CIChanged for a merged-results pipeline, which has the merge
// commit's sha: it names merge request iid instead.
func (e *Engine) CIChangedMR(ctx context.Context, instance, project string, iid int64) error {
	return e.ciReported(ctx, store.CIEvent{Instance: instance, Project: project, IID: iid})
}

// ciReported stores ev, which a webhook has just reported, and wakes the loop.
func (e *Engine) ciReported(ctx context.Context, ev store.CIEvent) error {
	if err := e.Store.AddCIEvent(ctx, ev); err != nil {
		return err
	}
	e.wakeCI()
	return nil
}

// checkNextCIEvent checks the due CI event that waits the longest, and wakes the
// loop for the next one. It takes one event a turn, so a burst can't hold up the
// passes. No sweep looks at a review whose jobs had all passed, so the event
// stays stored until its check worked or ciEventTries checks failed.
//
// An instance that is not connected can't be asked: its events wait, and no try
// is counted. The sweep releases its waiting runs at their deadline.
//
// When the term ends before the check does, the event stays as it is for the
// next leader. When the database does not answer, the loop is not woken: it would
// be busy for the whole outage. The next sweep wakes it.
func (e *Engine) checkNextCIEvent(ctx context.Context) {
	if termOver(ctx) {
		return
	}
	ev, found, err := e.Store.NextCIEvent(ctx)
	if err != nil {
		if !termOver(ctx) {
			e.log().Error("CI event: couldn't read the next one; the next sweep tries again", "error", e.redact(err.Error()))
		}
		return
	}
	if !found {
		return
	}
	if plat, _ := e.Platforms.Get(ev.Instance); plat.Forge == nil {
		e.postponeCIEvents(ctx, ev.Instance)
		return
	}
	checked := e.checkCIEvent(ctx, ev)
	if termOver(ctx) {
		return
	}
	log := e.log().With("instance", ev.Instance, "project", ev.Project, "head", ev.Head, "mr", ev.IID)
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	givenUp := false
	if checked {
		err = e.Store.FinishCIEvent(sctx, ev)
	} else {
		givenUp, err = e.Store.RetryCIEvent(sctx, ev, ciRetryAfter, ciEventTries)
	}
	if err != nil {
		if !termOver(ctx) {
			log.Error("CI event: couldn't record its check; the next sweep checks it again", "error", e.redact(err.Error()))
		}
		return
	}
	if givenUp {
		log.Warn("CI event given up: each check failed; a waiting run is released by the sweep, any other review may keep the old result",
			"tries", ciEventTries)
	}
	e.wakeCI()
}

// postponeCIEvents makes the due CI events of instance, which is not connected,
// wait for a later sweep, and wakes the loop for those of the other instances.
func (e *Engine) postponeCIEvents(ctx context.Context, instance string) {
	log := e.log().With("instance", instance)
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := e.Store.PostponeCIEvents(sctx, instance, ciRetryAfter); err != nil {
		if !termOver(ctx) {
			log.Error("CI event: couldn't make it wait for its instance; the next sweep tries again", "error", e.redact(err.Error()))
		}
		return
	}
	log.Debug("CI events wait: the instance is not connected")
	e.wakeCI()
}

// checkCIEvent checks again the runs of ev's head (store.CIRunsForHead) or
// merge request (CIRunsForMR), with the sweep's budget, so an event with many
// runs can't hold the loop. It returns true when every run was checked with no
// error.
func (e *Engine) checkCIEvent(ctx context.Context, ev store.CIEvent) (checked bool) {
	var runs []store.Run
	var err error
	if ev.IID != 0 {
		runs, err = e.Store.CIRunsForMR(ctx, ev.Instance, ev.Project, ev.IID)
	} else {
		runs, err = e.Store.CIRunsForHead(ctx, ev.Instance, ev.Project, ev.Head)
	}
	if err != nil {
		if !termOver(ctx) {
			e.log().Error("CI event: couldn't list the runs of the head; it is checked again later",
				"instance", ev.Instance, "project", ev.Project, "error", e.redact(err.Error()))
		}
		return false
	}
	return e.sweepCIRuns(ctx, runs, e.checkCIRun)
}
