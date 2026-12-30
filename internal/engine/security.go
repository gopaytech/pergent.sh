package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/quota"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/skillfetch"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// A security scan is started by a person (RequestSecurityScan): the default
// branch and its newest commit are read then, so the scan runs on that
// commit. RunSecurityScans, in its own goroutine, claims queued scans while
// fewer than security.max_running run, picks the entry of the scan chain and
// the token budget, and starts a Job that downloads the source from
// pergent.sh (OpenSecuritySource) and posts its result
// (CompleteSecurityScan). A scan never falls back to
// another entry: a failed scan is started again by a person. The sweep ends
// the scans whose Job failed, went or ran too long, and the cancelled ones
// that never posted. A scan that ends with no result keeps its last update
// (UpdateSecurityScan); with none it records no tokens.

const (
	// securityCancelGrace is how long a scan whose Job got SIGTERM (a cancel,
	// or the Job's deadline) is given to post what it has, partial.
	securityCancelGrace = 2 * time.Minute
	// securityDeadlineGrace is the Job's time beyond the scan's timeout: the
	// source download before the scan and the post after it.
	securityDeadlineGrace = 10 * time.Minute
	// securityLaunchTimeout bounds the launch of a scan, as a Job or on
	// Substrate, where it takes longer.
	securityLaunchTimeout = time.Minute
)

// Loop intervals of RunSecurityScans. They are variables so tests can
// shorten them.
var (
	// securityPassInterval is how often queued scans are looked for without
	// a wake-up.
	securityPassInterval = 10 * time.Second
	// securitySweepInterval is how often running scans are checked on.
	securitySweepInterval = time.Minute
)

// Why a security scan failed, as the dashboard shows it. The Job's failures
// are kube.SecurityFailure's.
const (
	msgSecurityNoImage  = "security scans need a scan image (jobs.security_image)"
	msgSecurityStart    = "couldn't start the scan Job; see the pergent.sh log"
	msgSecurityRead     = "couldn't read the repository's scan settings; see the pergent.sh log"
	msgSecurityLost     = "the scan stopped before its Job started; start it again"
	msgSecurityTimedOut = "the scan took longer than its timeout"
	// msgSecurityContinueLost: the base scan of a Continue lost its state
	// between Start and the launch.
	msgSecurityContinueLost = "the scan to continue from no longer keeps its state; start the scan again"
	// msgSecurityIgnoredCategories: the envelope's categories are not the
	// scan's. msgSecurityUnaskedCategories: a full scan got a scoped one.
	msgSecurityIgnoredCategories = "the scan image ignored the categories"
	msgSecurityUnaskedCategories = "the scan image ran a scoped scan, but this scan is a full one"
	// msgSecuritySwitchRead: the admin switch could not be read.
	msgSecuritySwitchRead = "could not read the security scan switch"
	// reasonSecurityCancelled is the reason of a cancelled scan.
	reasonSecurityCancelled = "cancelled"
)

// StartOff is why Start scan is off for every repository, "" when it is on.
// The admin switch comes first: it is the reason to show while it is off,
// whatever the egress is. A read error is returned, never swallowed.
func (e *Engine) StartOff(ctx context.Context) (string, error) {
	on, err := e.Store.SecurityScansEnabled(ctx)
	if err != nil {
		return "", err
	}
	if !on {
		return security.ErrDisabled.Error(), nil
	}
	if !e.SecurityEgress {
		return security.ErrOff.Error(), nil
	}
	return "", nil
}

// ScopeOff is why scan categories and Continue are off, "" when they are on:
// the scan image must run a pergent that reads them.
func (e *Engine) ScopeOff() string {
	if ok, reason := config.SecurityScopeImage(e.SecurityImage); !ok {
		return "Categories and Continue are off: " + reason
	}
	return ""
}

// scoped reports whether a scan has a scope: categories, or Continue.
func scoped(categories []string, mode string) bool {
	return len(categories) > 0 || mode == store.SecurityModeContinue
}

// RequestSecurityScan queues a scan of a repository for s.Actor and wakes the
// scan loop. It refuses, in this order: a scope security.CheckScope refuses
// (a *security.RefusedError); security.ErrDisabled while an admin has the
// security scans switched off; security.ErrOff while the scan Jobs have no way
// out; security.ErrNotOn and security.ErrPaused; security.ErrBusy, with the
// repository's queued or running scan; a scope with a scan image that ignores
// it (a *security.RefusedError with ScopeOff); a Continue with no scan to
// continue from (security.ErrNoContinue) or from a scan that is not that one
// now (security.ErrContinueGone); the quota rules of a review's start
// (securityQuota); and a *security.RefusedError when the platform does not
// give the default branch or its newest commit. The scan is queued with that
// branch and commit, the repository's ID, its scan settings and the scope.
func (e *Engine) RequestSecurityScan(ctx context.Context, s security.Start) (store.SecurityScan, error) {
	categories, mode, err := security.CheckScope(s.Categories, s.Mode, s.ContinueFrom)
	if err != nil {
		return store.SecurityScan{}, &security.RefusedError{Reason: err.Error()}
	}
	on, err := e.Store.SecurityScansEnabled(ctx)
	if err != nil {
		return store.SecurityScan{}, err
	}
	if !on {
		return store.SecurityScan{}, security.ErrDisabled
	}
	if !e.SecurityEgress {
		return store.SecurityScan{}, security.ErrOff
	}
	repo, ok, err := e.settings().GetAny(ctx, s.Instance, s.Project)
	switch {
	case err != nil:
		return store.SecurityScan{}, err
	case !ok:
		return store.SecurityScan{}, security.ErrNotOn
	case repo.Paused:
		return store.SecurityScan{}, security.ErrPaused
	}
	active, err := e.Store.ActiveSecurityScan(ctx, repo.Instance, repo.Project)
	if err != nil {
		return store.SecurityScan{}, err
	}
	if active != nil {
		return *active, security.ErrBusy
	}
	if scoped(categories, mode) {
		if off := e.ScopeOff(); off != "" {
			return store.SecurityScan{}, &security.RefusedError{Reason: off}
		}
	}
	continuedFrom := ""
	if mode == store.SecurityModeContinue {
		base, err := e.Store.ContinueBase(ctx, repo.Instance, repo.Project)
		switch {
		case err != nil:
			return store.SecurityScan{}, err
		case base == nil:
			return store.SecurityScan{}, security.ErrNoContinue
		case !strings.EqualFold(base.ID, s.ContinueFrom):
			return store.SecurityScan{}, security.ErrContinueGone
		}
		continuedFrom = base.ID
	}
	// The repository's real ID: the quotas are counted by it.
	p, found, err := e.Store.ProjectByPath(ctx, repo.Instance, repo.Project)
	if err != nil {
		return store.SecurityScan{}, err
	}
	if !found {
		return store.SecurityScan{}, &security.RefusedError{Reason: errNotSetUp.Error()}
	}
	now := e.now()
	pastQuota, err := e.securityQuota(ctx, now, repo, p.ProjectID, s.Admin)
	if err != nil {
		return store.SecurityScan{}, err
	}
	t, err := e.graphTarget(ctx, repo.Instance, repo.Project, false)
	if err != nil {
		return store.SecurityScan{}, &security.RefusedError{Reason: err.Error()}
	}
	set, err := e.Store.SecurityScanSettingsOf(ctx, repo.Instance, repo.Project)
	if err != nil {
		return store.SecurityScan{}, err
	}
	timeout := int(security.DefaultTimeout / time.Second)
	if set.TimeoutSeconds != nil {
		timeout = *set.TimeoutSeconds
	}
	sc, err := e.Store.QueueSecurityScan(ctx, store.SecurityScanRequest{
		Instance: repo.Instance, Project: repo.Project, ProjectID: p.ProjectID, Branch: t.Branch, Commit: t.Commit,
		StartedBy: s.Actor, PastQuota: pastQuota, MaxSteps: set.MaxSteps, SubagentMaxSteps: set.SubagentMaxSteps,
		TimeoutSeconds: timeout, Categories: categories, Mode: mode, ContinuedFrom: continuedFrom,
	}, now)
	if errors.Is(err, store.ErrSecurityScanBusy) {
		return sc, security.ErrBusy
	}
	if err != nil {
		return store.SecurityScan{}, err
	}
	e.log().Info("security scan: queued", "scan", sc.ID, "number", sc.Number, "instance", sc.Instance,
		"project", sc.Project, "commit", sc.Commit, "by", s.Actor, "past_quota", pastQuota,
		"categories", strings.Join(sc.Categories, ","), "mode", sc.Mode, "continued_from", sc.ContinuedFrom)
	e.tell(ctx, store.Signal{Kind: store.SignalWake, Loop: store.LoopSecurity})
	return sc, nil
}

// securityQuota applies a review start's quota rules (actions.refusal and
// adminRefusal) to a scan start: the repository's quota counts every token;
// then the scan chain is resolved with the instance quota and the limits. A
// person who is not an admin is refused with security.ErrQuota when the
// repository's quota is used up, when only quotas and limits stop every
// entry, or when the instance's quota is used up and no entry is left. An
// admin goes past them and the admin limits, but not a team's own limit: a
// hold left after that is a *security.TeamLimitError. pastQuota is admin, as
// a review's StartRequest.PastQuota is: an admin's scan that waits in the
// queue while the quota fills still runs.
func (e *Engine) securityQuota(ctx context.Context, now time.Time, repo settings.Effective, projectID int64, admin bool) (pastQuota bool, err error) {
	repoUsed, instanceUsed, err := quota.Check(ctx, e.Store, now, repo.Instance, projectID, repo)
	if err != nil {
		return false, err
	}
	in, err := chain.LoadScan(ctx, e.Store, e.registry(), now, repo)
	if err != nil {
		return false, err
	}
	in.InstanceQuotaUsedUp = instanceUsed
	dec := chain.Resolve(in)
	if !repoUsed && !dec.Hold && !(instanceUsed && !dec.Runs()) {
		return admin, nil
	}
	if !admin {
		return false, security.ErrQuota
	}
	in.PastAdminLimits()
	if !chain.Resolve(in).Hold {
		return true, nil
	}
	t, found, err := e.Store.Team(ctx, in.OwnerTeam)
	if err != nil {
		return false, err
	}
	if !found {
		// Deleted in a race: no team to name.
		return false, security.ErrQuota
	}
	return false, &security.TeamLimitError{Team: t.Name}
}

// CancelSecurityScan asks scan id of a repository to stop. A queued scan ends
// at once as partial, cancelled. A running one records when the cancel was
// asked for; its log is taken and its Job deleted, so pergent gets SIGTERM
// and posts what it has (partial); the sweep ends it when no post comes. One on
// Substrate is left to the loop of the leader (stopCancelledScans): only the
// runner of that pod knows which actors it is starting. A scan that has ended
// comes back with security.ErrEnded; one that is not of the repository is
// store.ErrSecurityScanNotFound. The dashboard checks the person is a
// maintainer or an admin.
func (e *Engine) CancelSecurityScan(ctx context.Context, instance, project, id string) (store.SecurityScan, error) {
	sc, err := e.Store.SecurityScan(ctx, id)
	if err != nil {
		return store.SecurityScan{}, err
	}
	if sc.Instance != instance || !strings.EqualFold(sc.Project, project) {
		return store.SecurityScan{}, store.ErrSecurityScanNotFound
	}
	sc, ok, err := e.Store.RequestSecurityCancel(ctx, id, e.now())
	if err != nil {
		return store.SecurityScan{}, err
	}
	if !ok {
		return sc, security.ErrEnded
	}
	e.log().Info("security scan: cancel asked for", "scan", sc.ID, "instance", sc.Instance, "project", sc.Project,
		"state", sc.State)
	switch {
	case sc.State != store.SecurityRunning:
	case onActor(sc), sc.JobName == "":
		// With no Job name yet, the launch may still pick Substrate.
		e.tell(ctx, store.Signal{Kind: store.SignalWake, Loop: store.LoopSecurity})
	default:
		_ = e.stopSecurityJob(ctx, sc) // it logs its error
	}
	return sc, nil
}

// cancelSecurityScanOf cancels a repository's queued or running scan, best
// effort: a repository switched off keeps its scans and findings, but nothing
// runs for it.
func (e *Engine) cancelSecurityScanOf(ctx context.Context, instance, project string) {
	log := e.log().With("instance", instance, "project", project)
	active, err := e.Store.ActiveSecurityScan(ctx, instance, project)
	if err != nil {
		log.Info("security scan: couldn't read the scan of a repository switched off", "error", e.redact(err.Error()))
		return
	}
	if active == nil {
		return
	}
	sc, ok, err := e.Store.RequestSecurityCancel(ctx, active.ID, e.now())
	if err != nil {
		log.Info("security scan: couldn't cancel the scan of a repository switched off", "scan", active.ID,
			"error", e.redact(err.Error()))
		return
	}
	if ok {
		log.Info("security scan: cancelled, the repository is switched off", "scan", sc.ID)
		if sc.State == store.SecurityRunning {
			e.stopCancelledScan(ctx, sc)
		}
	}
}

// onActor says whether the scan sc has an actor, or had one: its Job is on
// Substrate.
func onActor(sc store.SecurityScan) bool {
	return sc.Runner == store.RunnerSubstrate && sc.JobName != ""
}

// stopCancelledScans stops the scans on Substrate that someone cancelled
// (stopCancelledScan). The loop of the leader calls it, because only the runner
// of that pod knows which actors it is starting.
func (e *Engine) stopCancelledScans(ctx context.Context) {
	scans, err := e.Store.RunningSecurityScans(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log().Error("security scan: listing the running scans failed", "error", e.redact(err.Error()))
		}
		return
	}
	for _, sc := range scans {
		if ctx.Err() != nil {
			return
		}
		if sc.CancelRequestedAt != nil && onActor(sc) {
			e.stopCancelledScan(ctx, sc)
		}
	}
}

// stopCancelledScan stops the Job of a scan someone cancelled (stopSecurityJob)
// and says whether that ended the scan. A Job still posts what it has, so its
// scan goes on until then. An actor is gone at once and posts nothing: its scan
// ends as partial, cancelled, and frees its slot of security.max_running. When
// the delete fails the scan goes on, and the leader's loop tries again.
func (e *Engine) stopCancelledScan(ctx context.Context, sc store.SecurityScan) bool {
	if err := e.stopSecurityJob(ctx, sc); err != nil || !onActor(sc) {
		return false
	}
	e.endSecurityScan(ctx, sc, store.SecurityPartial, reasonSecurityCancelled)
	return true
}

// stopSecurityJob takes the log of a running scan's Job, then deletes the
// Job: its pod gets SIGTERM and pergent posts what it has. A delete that fails
// is logged and returned.
func (e *Engine) stopSecurityJob(ctx context.Context, sc store.SecurityScan) error {
	if sc.JobName == "" || e.noCluster(sc.Runner) {
		return nil
	}
	log := e.log().With("scan", sc.ID, "job", sc.JobName)
	e.captureJobLog(ctx, e.securityJob(sc), kube.Observation{}, log, logTimeout)
	err := e.DeleteAgentJob(ctx, sc.Runner, sc.JobName)
	if err != nil {
		log.Info("security scan: couldn't delete the Job", "error", e.redact(err.Error()))
	}
	return err
}

// securityJob is the jobLog of a scan's Job: its log and diagnostics go to
// the scan's hidden run.
func (e *Engine) securityJob(sc store.SecurityScan) jobLog {
	return jobLog{
		key: sc.ID, jobName: sc.JobName, runner: sc.Runner,
		putLog: func(ctx context.Context, text string) error { return e.Store.PutRunLog(ctx, sc.RunID, text) },
		putDiag: func(ctx context.Context, d store.Diagnostics) error {
			return e.Store.PutRunDiagnostics(ctx, sc.RunID, d)
		},
	}
}

// RunSecurityScans runs the security scans until ctx is done: it claims and
// launches queued scans on a wake-up and every 10 s, after it stopped the
// cancelled ones on Substrate, and checks on running ones every minute. It runs
// in its own goroutine; the review loop never waits on it. Without the
// dashboard (Scans) it returns at once.
func (e *Engine) RunSecurityScans(ctx context.Context) {
	if !e.Scans {
		return
	}
	e.sweepSecurityScans(ctx)
	e.launchSecurityScans(ctx)

	pass := time.NewTicker(securityPassInterval)
	defer pass.Stop()
	sweep := time.NewTicker(securitySweepInterval)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.securityWakeCh():
			// First, so that a cancelled scan frees its slot for a queued one.
			e.stopCancelledScans(ctx)
			e.launchSecurityScans(ctx)
		case <-pass.C:
			// Again here: the signal of a cancel can get lost.
			e.stopCancelledScans(ctx)
			e.launchSecurityScans(ctx)
		case <-sweep.C:
			e.sweepSecurityScans(ctx)
			e.launchSecurityScans(ctx)
		}
	}
}

// wakeSecurity asks the security scan loop for an early pass. It never
// blocks.
func (e *Engine) wakeSecurity() {
	select {
	case e.securityWakeCh() <- struct{}{}:
	default:
	}
}

func (e *Engine) securityWakeCh() chan struct{} {
	e.securityWakeOnce.Do(func() { e.securityWake = make(chan struct{}, 1) })
	return e.securityWake
}

// launchSecurityScans claims queued scans and starts them, one after
// another, while fewer than securityMaxRunning run. A claimed scan has
// until its Job exists to get one, or the sweep fails it. A scan that found no
// free Substrate worker, or a Substrate that does not answer, is held back for
// a while (holdSecurityScan), so the scans behind it start.
func (e *Engine) launchSecurityScans(ctx context.Context) {
	for ctx.Err() == nil {
		limit, err := e.securityMaxRunning(ctx)
		if err != nil {
			if ctx.Err() == nil {
				e.log().Error("security scan: reading how many scans may run failed", "error", e.redact(err.Error()))
			}
			return
		}
		now := e.now()
		sc, ok, err := e.Store.ClaimSecurityScan(ctx, limit, now,
			now.Add(securityLaunchTimeout+time.Minute), e.heldSecurityScans(now)...)
		if err != nil {
			if ctx.Err() == nil {
				e.log().Error("security scan: claiming a scan failed", "error", e.redact(err.Error()))
			}
			return
		}
		if !ok {
			return
		}
		e.startSecurityScan(ctx, sc)
	}
}

// securityMaxRunning is how many scans may run at the same time: the number an
// admin set, else security.max_running.
func (e *Engine) securityMaxRunning(ctx context.Context) (int, error) {
	n, err := e.Store.SecurityMaxRunning(ctx)
	if err != nil || n > 0 {
		return n, err
	}
	return e.Config.Security.MaxRunning, nil
}

// holdSecurityScan keeps the scan id from being claimed before until.
func (e *Engine) holdSecurityScan(id string, until time.Time) {
	if e.securityHeld == nil {
		e.securityHeld = map[string]time.Time{}
	}
	e.securityHeld[id] = until
}

// heldSecurityScans are the ids held back at now, in order. It forgets those
// whose time passed.
func (e *Engine) heldSecurityScans(now time.Time) []string {
	for id, until := range e.securityHeld {
		if !now.Before(until) {
			delete(e.securityHeld, id)
		}
	}
	return slices.Sorted(maps.Keys(e.securityHeld))
}

// requeueSecurityScan puts a claimed scan whose launch left nothing behind back
// in the queue, and holds it back until then. A scan that someone cancelled
// during the launch ends instead. When the store fails the scan stays running
// with no Job, and the sweep ends it.
func (e *Engine) requeueSecurityScan(ctx context.Context, sc store.SecurityScan, until time.Time, log *slog.Logger) {
	e.holdSecurityScan(sc.ID, until)
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := e.Store.UnclaimSecurityScan(sctx, sc.ID); err != nil {
		log.Error("security scan: putting the scan back in the queue failed", "error", e.redact(err.Error()))
		return
	}
	e.endCancelledLaunch(sctx, sc, log)
}

// endCancelledLaunch ends a scan whose launch failed, if someone asked to cancel
// it meanwhile, and says whether it is over. On Substrate the cancel of a
// repository switched off (cancelSecurityScanOf) stops the launch, so its error
// is not why the scan ended. That cancel may have ended the scan itself.
func (e *Engine) endCancelledLaunch(ctx context.Context, sc store.SecurityScan, log *slog.Logger) bool {
	again, err := e.Store.SecurityScan(ctx, sc.ID)
	if err != nil || again.CancelRequestedAt == nil {
		return false
	}
	if again.State != store.SecurityRunning {
		return true
	}
	log.Info("security scan: cancelled while it was launched")
	e.endSecurityScan(ctx, again, store.SecurityPartial, reasonSecurityCancelled)
	return true
}

// startSecurityScan starts a claimed scan's Job. The repository is read
// again (gone or paused fails it), then the entry and the budget; the Job's
// name, token hash, deadline, entry and note are stored (on the hidden run
// too, so the model and team limits count its tokens) before the Job is
// created, so a fast Job never posts before its token is known. Any stop
// fails the scan with its reason: a scope with a scan image that ignores it
// fails with ScopeOff, so it never runs as a full scan. Only a launch that
// found no free Substrate worker, got no answer there and left nothing behind,
// or found what an earlier one left behind, puts the scan back in the
// queue, and so does a pause of the launches on Substrate (launchPause). The
// commit was read at Start; a Continue asks the platform only for the files
// changed since its base (changedSince).
func (e *Engine) startSecurityScan(ctx context.Context, sc store.SecurityScan) {
	log := e.log().With("scan", sc.ID, "instance", sc.Instance, "project", sc.Project)
	// A scan queued before an admin switched scans off is never launched.
	on, err := e.Store.SecurityScansEnabled(ctx)
	switch {
	case err != nil:
		log.Error("security scan: reading the security scan switch failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecuritySwitchRead)
		return
	case !on:
		e.failSecurityScan(ctx, sc, security.ErrDisabled.Error())
		return
	case !e.SecurityEgress:
		e.failSecurityScan(ctx, sc, security.ErrOff.Error())
		return
	case e.SecurityImage == "" || (e.Launcher == nil && e.Substrate == nil):
		e.failSecurityScan(ctx, sc, msgSecurityNoImage)
		return
	}
	if scoped(sc.Categories, sc.Mode) {
		// The image may have changed since Start.
		if off := e.ScopeOff(); off != "" {
			e.failSecurityScan(ctx, sc, off)
			return
		}
	}
	// LaunchSecurity does not check these: an out-of-range value never
	// reaches a Job.
	timeout := time.Duration(sc.TimeoutSeconds) * time.Second
	if err := security.CheckLimits(sc.MaxSteps, sc.SubagentMaxSteps, timeout); err != nil {
		e.failSecurityScan(ctx, sc, err.Error())
		return
	}
	repo, ok, err := e.settings().GetAny(ctx, sc.Instance, sc.Project)
	switch {
	case err != nil:
		log.Error("security scan: reading the repository failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecurityRead)
		return
	case !ok:
		e.failSecurityScan(ctx, sc, security.ErrNotOn.Error())
		return
	case repo.Paused:
		e.failSecurityScan(ctx, sc, security.ErrPaused.Error())
		return
	}
	runnerName, err := e.launchRunner(ctx, repo.RunBackend)
	if err != nil {
		log.Error("security scan: choosing where to run failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecurityRead)
		return
	}
	if until, paused := e.launchPause(runnerName); paused {
		e.requeueSecurityScan(ctx, sc, until, log)
		return
	}
	dec, ownerTeam, stop, err := e.securityEntry(ctx, sc, repo)
	if err == nil && stop == "" {
		var limited bool
		var left int64
		left, limited, err = quota.ScanBudget(ctx, e.Store, e.now(), repo, sc.ProjectID, dec.Ref, ownerTeam, sc.PastQuota)
		switch {
		case err == nil && limited && left <= 0:
			stop = security.ErrQuota.Error()
		case err == nil && limited:
			sc.TokenBudget = &left
		}
	}
	switch {
	case err != nil:
		log.Error("security scan: reading the chain or the quotas failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecurityRead)
		return
	case stop != "":
		log.Info("security scan: stopped before the Job", "reason", stop)
		e.failSecurityScan(ctx, sc, stop)
		return
	}
	prior, note, err := e.securityPrior(ctx, sc)
	switch {
	case errors.Is(err, errContinueLost):
		log.Info("security scan: the scan to continue from keeps no state", "continued_from", sc.ContinuedFrom)
		e.failSecurityScan(ctx, sc, msgSecurityContinueLost)
		return
	case err != nil:
		log.Error("security scan: building the prior file failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecurityRead)
		return
	}

	token, hash, err := mintToken()
	if err != nil {
		log.Error("security scan: minting the token failed", "error", err.Error())
		e.failSecurityScan(ctx, sc, msgSecurityStart)
		return
	}
	name := kube.SecurityJobName(sc.ID)
	// The Job's deadline covers the timeout, the download and the post; the
	// scan waits a little longer, for the post a SIGTERM at that deadline
	// makes.
	jobDeadline := timeout + securityDeadlineGrace
	err = e.Store.StartSecurityJob(ctx, sc.ID, store.SecurityJobStart{
		Runner:  runnerName,
		JobName: name, TokenHash: hash, Deadline: e.now().Add(jobDeadline + securityCancelGrace),
		Entry: runEntry(dec), Provider: dec.Entry.LLM.Provider, Model: dec.Entry.LLM.Model, TokenBudget: sc.TokenBudget,
		ContinueNote: note,
	})
	switch {
	case errors.Is(err, store.ErrSecurityScanNotFound):
		// Ended, or cancelled since the claim: a cancelled scan gets no Job.
		// An admin may also have switched scans off since the check above.
		if again, err := e.Store.SecurityScan(ctx, sc.ID); err == nil && again.State == store.SecurityRunning {
			if again.CancelRequestedAt != nil {
				log.Info("security scan: cancelled before its Job started")
				e.endSecurityScan(ctx, again, store.SecurityPartial, reasonSecurityCancelled)
				return
			}
			if on, err := e.Store.SecurityScansEnabled(ctx); err == nil && !on {
				log.Info("security scan: switched off before its Job started")
				e.failSecurityScan(ctx, sc, security.ErrDisabled.Error())
				return
			}
		}
		log.Info("security scan: the scan ended before its Job started")
		return
	case err != nil:
		log.Error("security scan: recording the Job failed", "error", e.redact(err.Error()))
		e.failSecurityScan(ctx, sc, msgSecurityStart)
		return
	}
	// As stored: when the launch fails, the tokens of an update count on them.
	sc.Provider, sc.Model = dec.Entry.LLM.Provider, dec.Entry.LLM.Model
	base := strings.TrimRight(e.Config.CallbackURL, "/") + "/security-scans/" + sc.ID
	p := kube.SecurityJobParams{
		Name: name, ScanID: sc.ID, Image: e.SecurityImage, Commit: sc.Commit,
		SourceURL: base + "/source", ResultURL: base + "/result", UpdateURL: base + "/update",
		LLM: dec.Entry.LLM, Timeout: timeout, Deadline: jobDeadline,
		MaxSteps: sc.MaxSteps, SubagentMaxSteps: sc.SubagentMaxSteps, TokenBudget: sc.TokenBudget,
		Proxy: e.Config.Security.Proxy, Prior: prior,
		Resources: e.Config.Jobs.Resources, WorkSize: e.Config.Jobs.WorkSize, Categories: sc.Categories,
	}
	lctx, cancel := context.WithTimeout(ctx, securityLaunchTimeout)
	var runner AgentRunner
	runner, err = e.agentRunner(runnerName)
	if err == nil {
		err = runner.LaunchSecurity(lctx, p, dec.Entry.Key, token)
	}
	cancel()
	e.noteLaunch(ctx, runnerName, err)
	outcome := afterLaunch(err)
	if outcome.retryDelay() > 0 && (runnerName != store.RunnerSubstrate || ctx.Err() != nil || e.actorLeft(ctx, name)) {
		outcome = launchFailed
	}
	switch outcome {
	case launchNoCapacity:
		log.Info("security scan: no Substrate worker is free; the scan waits for one", "job", name, "delay", waitDelay)
		e.requeueSecurityScan(ctx, sc, e.now().Add(waitDelay), log)
		return
	case launchNoAnswer, launchWorkerDown:
		log.Info("security scan: the launch on Substrate got no answer; the scan waits", "job", name,
			"delay", outcome.retryDelay(), "error", e.redact(err.Error()))
		e.requeueSecurityScan(ctx, sc, e.now().Add(outcome.retryDelay()), log)
		return
	case launchLeftover:
		// Of an earlier launch of this scan: its token is not the scan's any
		// more, so no result can come from it.
		log.Warn("security scan: an earlier launch left something behind; deleting it and trying again", "job", name,
			"error", e.redact(err.Error()))
		if err := e.DeleteAgentJob(ctx, runnerName, name); err != nil {
			log.Warn("security scan: couldn't delete what an earlier launch left", "job", name, "error", e.redact(err.Error()))
		}
		e.requeueSecurityScan(ctx, sc, e.now().Add(waitDelay), log)
		return
	case launchFailed:
		log.Error("security scan: starting the Job failed", "job", name, "error", e.redact(err.Error()))
		if runnerName == store.RunnerSubstrate && e.endCancelledLaunch(ctx, sc, log) {
			return
		}
		e.failSecurityScan(ctx, sc, msgSecurityStart)
		return
	}
	log.Info("security scan: Job started", "job", name, "commit", sc.Commit, "entry", dec.Entry.Name,
		"budget", sc.TokenBudget != nil, "mode", sc.Mode, "note", note)
	// A cancel asked for while the Job was being created found no Job to
	// delete: stop it now, so pergent gets SIGTERM and posts partial.
	again, err := e.Store.SecurityScan(ctx, sc.ID)
	if err != nil {
		log.Info("security scan: couldn't read the scan again after its Job started", "error", e.redact(err.Error()))
		return
	}
	// On Substrate the cancel of a repository switched off (cancelSecurityScanOf)
	// may have ended the scan already, before there was an actor to delete.
	if again.CancelRequestedAt != nil && (again.State == store.SecurityRunning || onActor(again)) {
		log.Info("security scan: cancelled while its Job was being created")
		e.stopCancelledScan(ctx, again)
	}
}

// securityEntry picks the entry a claimed scan runs on, with the owner team
// the budget counts for, or the reason it can't run (stop). A scan an admin
// started past the quotas (PastQuota) is resolved as an admin's start is
// (pastAdmin); any other is stopped by a used-up repository quota and held
// by the instance quota and the limits, which stops it too: a scan never
// waits. A scan never falls back: a failed scan is not tried on the next
// entry.
func (e *Engine) securityEntry(ctx context.Context, sc store.SecurityScan, repo settings.Effective) (dec chain.Decision, ownerTeam int64, stop string, err error) {
	now := e.now()
	instanceUsed := false
	if !sc.PastQuota {
		var repoUsed bool
		repoUsed, instanceUsed, err = quota.Check(ctx, e.Store, now, repo.Instance, sc.ProjectID, repo)
		if err != nil {
			return chain.Decision{}, 0, "", err
		}
		if repoUsed {
			return chain.Decision{}, 0, security.ErrQuota.Error(), nil
		}
	}
	in, err := chain.LoadScan(ctx, e.Store, e.registry(), now, repo)
	if err != nil {
		return chain.Decision{}, 0, "", err
	}
	in.InstanceQuotaUsedUp = instanceUsed
	dec = chain.Resolve(in)
	if dec.Hold {
		if !sc.PastQuota {
			return dec, 0, security.ErrQuota.Error(), nil
		}
		dec = pastAdmin(in)
	}
	if !dec.Runs() {
		name := ""
		if in.ScanLevel == chain.ScanLevelTeam {
			t, found, err := e.Store.Team(ctx, in.OwnerTeam)
			if err != nil {
				return chain.Decision{}, 0, "", err
			}
			if found {
				name = t.Name
			}
		}
		return dec, 0, security.NoModelMessage(in.ScanLevel, name), nil
	}
	return dec, in.OwnerTeam, "", nil
}

// errContinueLost: the base scan of a Continue is gone or keeps no state.
var errContinueLost = errors.New("the scan to continue from keeps no state")

// securityPrior is the prior file of a scan and its note ("" for none). A
// Fresh scan's is the last complete scan's state, with the findings of the
// last complete full scan added (security.FreshState), and the dismissed
// findings (security.BuildPrior); nil when there are neither. A Continue's is
// security.BuildContinuePrior's, from the base scan's state and skill commit,
// the states of the scans before the base (earlierSecurityStates), of the last
// complete scan and of the last complete full scan, the dismissed findings and
// the files changed since the base's commit; a base that is gone or keeps no
// state is errContinueLost.
func (e *Engine) securityPrior(ctx context.Context, sc store.SecurityScan) (prior []byte, note string, err error) {
	last, _, err := e.Store.LastCompleteSecurityState(ctx, sc.Instance, sc.Project)
	if err != nil {
		return nil, "", err
	}
	lastFull, err := e.Store.LastCompleteFullSecurityState(ctx, sc.Instance, sc.Project)
	if err != nil {
		return nil, "", err
	}
	dismissed, err := e.Store.DismissedSecurityFindings(ctx, sc.Instance, sc.Project)
	if err != nil {
		return nil, "", err
	}
	if sc.Mode != store.SecurityModeContinue {
		state, ok := security.FreshState(last, lastFull)
		if !ok {
			e.log().Info("security scan: the earlier findings are not a list: the prior has the last complete scan's state only",
				"scan", sc.ID, "instance", sc.Instance, "project", sc.Project)
		}
		if len(state) == 0 && len(dismissed) == 0 {
			return nil, "", nil
		}
		prior, err = security.BuildPrior(state, dismissed)
		return prior, "", err
	}
	if sc.ContinuedFrom == "" {
		// The base scan was deleted since Start.
		return nil, "", errContinueLost
	}
	base, err := e.Store.SecurityScan(ctx, sc.ContinuedFrom)
	switch {
	case errors.Is(err, store.ErrSecurityScanNotFound):
		return nil, "", errContinueLost
	case err != nil:
		return nil, "", err
	}
	state, found, err := e.Store.SecurityScanState(ctx, base.ID)
	switch {
	case err != nil:
		return nil, "", err
	case !found:
		return nil, "", errContinueLost
	}
	earlier, err := e.earlierSecurityStates(ctx, base)
	if err != nil {
		return nil, "", err
	}
	return security.BuildContinuePrior(security.ContinueInput{
		Base: state, Earlier: earlier, LastComplete: last, LastFull: lastFull, SkillCommit: base.SkillCommit,
		Changed: e.changedSince(ctx, sc, base.Commit), Dismissed: dismissed,
	})
}

// earlierSecurityStates are the states of the scans that sc continued from,
// nearest first: a scan that died with its last update, or a scoped one, may
// not list what they found. It stops at a complete full scan, and before one
// that is gone or keeps no state. A complete scoped scan does not stop it: it
// leaves the findings of other categories open. A complete full sc has none.
func (e *Engine) earlierSecurityStates(ctx context.Context, sc store.SecurityScan) ([]map[string]string, error) {
	var states []map[string]string
	for sc.ContinuedFrom != "" && (sc.State != store.SecurityComplete || len(sc.Categories) > 0) {
		from, err := e.Store.SecurityScan(ctx, sc.ContinuedFrom)
		switch {
		case errors.Is(err, store.ErrSecurityScanNotFound):
			return states, nil
		case err != nil:
			return nil, err
		}
		state, found, err := e.Store.SecurityScanState(ctx, from.ID)
		switch {
		case err != nil:
			return nil, err
		case !found:
			return states, nil
		}
		states, sc = append(states, state), from
	}
	return states, nil
}

// changedSince lists the files changed from commit from to the scan's commit,
// both sides of a rename. The same commit is an empty list, and the platform
// is not asked. nil means unknown: a platform that can't compare commits, or
// any error of the compare (it failed, the list may be partial, or from is not
// an ancestor). It is never an empty list then: an empty list makes the scan
// skip every covered unit.
func (e *Engine) changedSince(ctx context.Context, sc store.SecurityScan, from string) []string {
	if strings.EqualFold(from, sc.Commit) {
		return []string{}
	}
	log := e.log().With("scan", sc.ID, "instance", sc.Instance, "project", sc.Project)
	plat, ok := e.Platforms.Get(sc.Instance)
	if !ok {
		log.Info("security scan: the changed files are unknown: no platform for the instance")
		return nil
	}
	inline, ok := plat.Forge.(forge.Inline)
	if !ok {
		log.Info("security scan: the changed files are unknown: the platform can't compare commits")
		return nil
	}
	changed, err := inline.ChangedSince(ctx, sc.ProjectID, from, sc.Commit)
	if err != nil {
		log.Info("security scan: the changed files are unknown", "from", from, "to", sc.Commit,
			"error", e.redact(err.Error()))
		return nil
	}
	if changed == nil {
		// A complete compare that lists no file: nothing changed.
		return []string{}
	}
	return changed
}

// failSecurityScan ends a running scan as failed with reason, from the
// pergent.sh side. With an update it is partial (endSecurityScan).
func (e *Engine) failSecurityScan(ctx context.Context, sc store.SecurityScan, reason string) {
	e.endSecurityScan(ctx, sc, store.SecurityFailed, reason)
}

// endSecurityScan ends a running scan that sent no result. With an update
// (lastSecurityUpdate) the scan is partial and keeps what the update has, and
// the reason says so, unless it is reasonSecurityCancelled. Without one it ends
// with status and reason: no finding, no state, and no tokens recorded. An end
// with the update that fails is tried once more, and then the scan ends without
// it, whatever the error was. When the update can't be read, or that last end
// fails too, the scan still runs, and the sweep tries again.
func (e *Engine) endSecurityScan(ctx context.Context, sc store.SecurityScan, status, reason string) {
	log := e.log().With("scan", sc.ID)
	res, updated, err := e.lastSecurityUpdate(ctx, sc)
	if err != nil {
		log.Error("security scan: reading the last update failed", "error", e.redact(err.Error()))
		return
	}
	plain := store.SecurityResult{Status: status, Reason: reason, Commit: sc.Commit}
	switch {
	case !updated:
		res = plain
	case reason == reasonSecurityCancelled:
		res.Reason = reason
	default:
		res.Reason = reason + "; " + reasonSecurityUpdate
	}
	// Each try has its own time: a big update can use all of it.
	finish := func(res store.SecurityResult) (bool, error) {
		sctx, cancel := settleCtx(ctx)
		defer cancel()
		return e.Store.FinishSecurityScan(sctx, sc.ID, nil, res, e.now())
	}
	ok, err := finish(res)
	for try := 1; updated && err != nil; try++ {
		// Only the code is logged: the text of the error can quote the update.
		log.Warn("security scan: ending the scan with its last update failed", "try", try, "sqlstate", store.SQLState(err))
		if try == 2 {
			res, updated = plain, false
		}
		ok, err = finish(res)
	}
	if err != nil {
		log.Error("security scan: recording the end failed", "error", e.redact(err.Error()))
		return
	}
	if ok {
		log.Info("security scan: ended", "state", res.Status, "reason", res.Reason, "update", updated)
		e.wakeSecurity()
	}
}

// sweepSecurityScans checks on the running scans (sweepSecurityScan), then
// takes the log of the scans that ended lately, and on Substrate deletes the
// actor of each one whose log is taken.
func (e *Engine) sweepSecurityScans(ctx context.Context) {
	scans, err := e.Store.RunningSecurityScans(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log().Error("security scan: listing the running scans failed", "error", e.redact(err.Error()))
		}
		return
	}
	now := e.now()
	for _, sc := range scans {
		if ctx.Err() != nil {
			return
		}
		e.sweepSecurityScan(ctx, sc, now)
	}
	e.captureSecurityLogs(ctx, now)
	e.freeSecurityActors(ctx, now)
}

// sweepSecurityScan checks on one running scan. A cancelled scan that has not
// posted within securityCancelGrace ends partial, cancelled; one on Substrate
// as soon as its actor is deleted, which stopCancelledScans mostly did already.
// A scan with no Job past its deadline (pergent.sh stopped before the Job)
// fails. A Job that failed or is gone fails the scan with
// kube.SecurityFailure's reason, once the Job has had securityCancelGrace to
// post after its SIGTERM (a missing Job counts as gone only once the launch had
// time to create it); a scan past its deadline with no post fails as too slow.
// A scan that would fail is partial when it sent an update (endSecurityScan).
// The Job of a scan ended past its deadline, or after a cancel, is deleted after
// its log is taken. Lost scans are not started again: a person starts a new one.
func (e *Engine) sweepSecurityScan(ctx context.Context, sc store.SecurityScan, now time.Time) {
	log := e.log().With("scan", sc.ID, "job", sc.JobName)
	if sc.CancelRequestedAt != nil {
		// A delete that failed, or a cancel the loop did not see yet: try it.
		if (onActor(sc) && e.stopCancelledScan(ctx, sc)) || now.Sub(*sc.CancelRequestedAt) <= securityCancelGrace {
			return
		}
		e.endSecurityScan(ctx, sc, store.SecurityPartial, reasonSecurityCancelled)
		if !onActor(sc) {
			_ = e.stopSecurityJob(ctx, sc) // it logs its error
		}
		return
	}
	late := sc.Deadline != nil && now.After(*sc.Deadline)
	if sc.JobName == "" || e.noCluster(sc.Runner) {
		if late {
			e.failSecurityScan(ctx, sc, msgSecurityLost)
		}
		return
	}
	runner, err := e.agentRunner(sc.Runner)
	if err != nil {
		log.Info("security scan: couldn't read the Job", "runner", sc.Runner, "error", e.redact(err.Error()))
		// No Job can be read, so no result comes after the deadline.
		if late {
			e.failSecurityScan(ctx, sc, msgSecurityLost)
		}
		return
	}
	obs, err := runner.Inspect(ctx, sc.JobName, now)
	if err != nil {
		log.Info("security scan: couldn't read the Job", "error", e.redact(err.Error()))
		return
	}
	// The name is stored before the Job is created: a Job that is missing
	// may be one that is still being created.
	if !obs.Exists && !late && sc.StartedAt != nil && !now.After(sc.StartedAt.Add(securityLaunchTimeout+time.Minute)) {
		return
	}
	reason, err := runner.SecurityFailure(ctx, sc.JobName)
	if err != nil {
		log.Info("security scan: couldn't read the Job", "error", e.redact(err.Error()))
		return
	}
	// A Job at its deadline gave pergent SIGTERM: it may still post.
	if reason != "" && !late && obs.Exists && obs.Finished && now.Sub(obs.FinishedAt) < securityCancelGrace {
		return
	}
	if reason == "" && late {
		reason = msgSecurityTimedOut
	}
	if reason == "" {
		return
	}
	e.failSecurityScan(ctx, sc, reason)
	if late {
		// Its log first: the Job of a scan that took too long has the most
		// useful one.
		_ = e.stopSecurityJob(ctx, sc) // it logs its error
	}
}

// captureSecurityLogs takes, once, the log of every scan that ended within
// logWindow and whose Job has finished, into its hidden run's log. A Job that
// is gone has no log to take.
func (e *Engine) captureSecurityLogs(ctx context.Context, now time.Time) {
	if e.Launcher == nil && e.Substrate == nil {
		return
	}
	scans, err := e.Store.SecurityScansToLog(ctx, now.Add(-logWindow))
	if err != nil {
		if ctx.Err() == nil {
			e.log().Info("security scan: listing the scans to log failed", "error", e.redact(err.Error()))
		}
		return
	}
	for _, sc := range scans {
		if ctx.Err() != nil {
			return
		}
		if e.logTriedAlready(sc.ID) {
			continue
		}
		log := e.log().With("scan", sc.ID, "job", sc.JobName)
		runner, err := e.agentRunner(sc.Runner)
		if err != nil {
			log.Debug("security scan: couldn't inspect the Job for its log", "runner", sc.Runner, "error", e.redact(err.Error()))
			continue
		}
		obs, err := runner.Inspect(ctx, sc.JobName, now)
		if err != nil {
			log.Info("security scan: couldn't inspect the Job for its log", "error", e.redact(err.Error()))
			continue
		}
		switch {
		case !obs.Exists:
			e.firstLogTry(sc.ID)
		case obs.Finished:
			e.captureJobLog(ctx, e.securityJob(sc), obs, log, logTimeout)
		}
	}
}

// Why a scan ended, from its Job's calls back.
const (
	// msgSecurityUnusable starts the reason of a result pergent.sh can't use.
	msgSecurityUnusable    = "pergent sent a result pergent.sh couldn't use: "
	msgSecurityBadFinding  = "a status or a finding pergent.sh can't store"
	msgSecurityBodyLarge   = "the scan Job sent a result over 12 MiB"
	msgSecuritySourceLarge = "the source is over the size limit"
	reasonSecurityCapped   = "more than 5000 findings: the first 5000 are kept"
)

// securityCaller is the running scan id whose token is token: a scan that
// does not exist, or holds another token (a review's included), is
// security.Unauthorized; one that is not running, security.Conflict.
func (e *Engine) securityCaller(ctx context.Context, id, token string) (store.SecurityScan, security.Outcome, error) {
	sc, err := e.Store.SecurityScan(ctx, id)
	switch {
	case errors.Is(err, store.ErrSecurityScanNotFound):
		return store.SecurityScan{}, security.Unauthorized, nil
	case err != nil:
		return store.SecurityScan{}, 0, err
	case sc.State != store.SecurityRunning:
		return sc, security.Conflict, nil
	}
	match, err := e.Store.SecurityTokenIs(ctx, id, hashToken(token))
	switch {
	case err != nil:
		return store.SecurityScan{}, 0, err
	case !match:
		return store.SecurityScan{}, security.Unauthorized, nil
	}
	return sc, security.Stored, nil
}

// CompleteSecurityScan takes the envelope a scan Job posted, once
// (securityCaller says who may). Every text that holds a secret pergent.sh
// holds, the deploy token or the scan's own token is withheld first
// (withholdSecurity), then securityResultOf reads what is kept. A result
// pergent.sh can't use is still taken (security.Stored): the scan fails, so
// pergent never posts it again and the scan does not wait for the sweep.
// The usage is stored with it, and then the scan loop is woken.
func (e *Engine) CompleteSecurityScan(ctx context.Context, id, token string, body []byte) (security.Outcome, error) {
	sc, outcome, err := e.securityCaller(ctx, id, token)
	if err != nil || outcome != security.Stored {
		return outcome, err
	}
	log := e.log().With("scan", sc.ID, "instance", sc.Instance, "project", sc.Project)
	secrets, err := e.repoSecrets(ctx, sc.Instance, sc.Project)
	if err != nil {
		return 0, err
	}
	secrets = append(secrets, token)
	res, usage, in := securityResultOf(sc, body, secrets)
	if in.unusable != "" {
		log.Warn("security scan: the Job sent a result pergent.sh can't use", "why", res.Reason)
	}
	if in.withheld > 0 {
		log.Warn("security scan: texts that held a secret were withheld", "count", in.withheld)
	}
	if in.stateDropped > 0 {
		log.Info("security scan: state files over 512 KiB were not kept", "files", in.stateDropped)
	}

	// The usage is stored with the result, in one transaction: an error
	// keeps the scan running, so pergent posts again on the 5xx.
	res.Usage = usage
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	ok, err := e.Store.FinishSecurityScan(sctx, id, hashToken(token), res, e.now())
	if err != nil {
		return 0, err
	}
	if !ok {
		// Ended since it was read.
		if again, err := e.Store.SecurityScan(sctx, id); err == nil && again.State != store.SecurityRunning {
			return security.Conflict, nil
		}
		return security.Unauthorized, nil
	}
	log.Info("security scan: result taken", "status", res.Status, "findings", len(res.Findings),
		"usage_rows", len(usage))
	e.tell(ctx, store.Signal{Kind: store.SignalWake, Loop: store.LoopSecurity})
	return security.Stored, nil
}

// SecurityTokenOK reports whether token is the running scan id's. It spends
// nothing: the callback asks it before it reads the body, so a caller without
// the token never learns whether the scan is running. CompleteSecurityScan
// checks again.
func (e *Engine) SecurityTokenOK(ctx context.Context, id, token string) (bool, error) {
	return e.Store.SecurityTokenIs(ctx, id, hashToken(token))
}

// SecurityTooLarge fails the running scan whose Job posted a body over
// security.MaxBodyBytes, when token is the scan's.
func (e *Engine) SecurityTooLarge(ctx context.Context, id, token string) error {
	return e.failSecurityCaller(ctx, id, token, msgSecurityBodyLarge, false)
}

// SecuritySourceTooLarge fails the running scan whose source is over
// security.max_source_bytes, when token is the scan's, and deletes its Job
// (its log is taken first). An actor has no log until it exits, so it stays
// until then (freeSecurityActors).
func (e *Engine) SecuritySourceTooLarge(ctx context.Context, id, token string) error {
	return e.failSecurityCaller(ctx, id, token, msgSecuritySourceLarge, true)
}

func (e *Engine) failSecurityCaller(ctx context.Context, id, token, reason string, stopJob bool) error {
	sc, outcome, err := e.securityCaller(ctx, id, token)
	if err != nil || outcome != security.Stored {
		return err
	}
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	ok, err := e.Store.FinishSecurityScan(sctx, id, hashToken(token),
		store.SecurityResult{Status: store.SecurityFailed, Reason: reason, Commit: sc.Commit}, e.now())
	if err != nil || !ok {
		return err
	}
	e.log().Info("security scan: ended", "scan", sc.ID, "state", store.SecurityFailed, "reason", reason)
	e.tell(ctx, store.Signal{Kind: store.SignalWake, Loop: store.LoopSecurity})
	if stopJob && !onActor(sc) {
		// Its own time: the log is taken first, within logTimeout.
		_ = e.stopSecurityJob(context.WithoutCancel(ctx), sc) // it logs its error
	}
	return nil
}

// OpenSecuritySource opens the platform's archive of a running scan's
// commit, for its Job (securityCaller says who may). A scan with a cancel
// asked for is security.Conflict: its Job is being stopped. One download of
// a scan runs at a time, and a scan gets securitySourceTries of them, done or
// failed, on all pods together: another one is security.Busy, and the platform
// is not asked. When the database can't tell, that is an error, and the platform
// is not asked either. A platform that does not give it is security.ErrNoSource,
// wrapping the platform's error (forge.ErrSourceNotFound for one the review bot
// or App can't read). The caller closes the archive, which ends the download.
// The download is also cut off when this pod learns that it lost its hold. While
// the database is away it does not learn that, and 2 can run (holdSource).
func (e *Engine) OpenSecuritySource(ctx context.Context, id, token string) (io.ReadCloser, security.Outcome, error) {
	sc, outcome, err := e.securityCaller(ctx, id, token)
	if err != nil || outcome != security.Stored {
		return nil, outcome, err
	}
	if sc.CancelRequestedAt != nil {
		return nil, security.Conflict, nil
	}
	log := e.log().With("scan", sc.ID, "instance", sc.Instance, "project", sc.Project)
	var r forge.ArchiveReader
	ok := false
	if e.Archives != nil {
		r, ok = e.Archives(sc.Instance)
	}
	if !ok {
		log.Warn("security scan: no reader of the instance's repositories for the source")
		return nil, 0, security.ErrNoSource
	}
	holder, err := sourceHolder()
	if err != nil {
		return nil, 0, err
	}
	hold := sourceHold
	keep := func(ctx context.Context) (bool, error) { return e.Store.KeepSecuritySource(ctx, sc.ID, holder, hold) }
	end := func(ctx context.Context) error { return e.Store.EndSecuritySource(ctx, sc.ID, holder) }
	ok, err = e.takeSource(ctx, log, func(ctx context.Context) (bool, error) {
		return e.Store.TakeSecuritySource(ctx, sc.ID, holder, securitySourceTries, hold)
	}, end)
	if err != nil {
		return nil, 0, fmt.Errorf("take the source download: %w", err)
	}
	if !ok {
		log.Warn("security scan: a source download refused: one runs, or the scan used all its tries",
			"tries", securitySourceTries)
		return nil, security.Busy, nil
	}
	rc, err := e.openHeld(ctx, log, keep, end, func(ctx context.Context) (io.ReadCloser, error) {
		return r.Archive(ctx, sc.Project, sc.Commit)
	})
	if err != nil {
		log.Warn("security scan: the platform did not give the source", "error", e.redact(err.Error()))
		return nil, 0, fmt.Errorf("%w: %w", security.ErrNoSource, err)
	}
	log.Info("security scan: serving the source", "commit", sc.Commit)
	return rc, security.Stored, nil
}

// securitySourceTries is how many source downloads one scan gets: pergent
// tries at most 3 times, one after another. Each one is a big, long platform
// request with the review bot or App, so a Job can't start many.
const securitySourceTries = 3

// The times of the hold of a source download. They are variables only so that a
// test can shorten them.
var (
	// sourceHold is how long a download counts as running after the last time
	// its pod said so. A pod that dies blocks the next try for that long.
	sourceHold = time.Minute
	// sourceKeepEvery is how often its pod says so.
	sourceKeepEvery = 20 * time.Second
)

// sourceKeepTimeout bounds one try to keep the hold, so that a database that
// does not answer leaves time for the next one.
const sourceKeepTimeout = 10 * time.Second

// sourceHolder is a new random name for the holder of a source download.
func sourceHolder() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("name the source download: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// takeSource takes the hold of a source download with take. After an error, it
// also ends the hold: Postgres may have stored it and only the answer was lost.
// Then nobody would keep it or end it, and the next try of the Job would get a
// 409, which is final for the Job.
func (e *Engine) takeSource(ctx context.Context, log *slog.Logger, take func(context.Context) (bool, error),
	end func(context.Context) error) (bool, error) {
	ok, err := take(ctx)
	if err != nil {
		e.endSource(ctx, log, end)
		return false, err
	}
	return ok, nil
}

// endSource ends the hold of a source download with end, also when ctx is over.
// An error is only logged: the hold ends by itself after sourceHold.
func (e *Engine) endSource(ctx context.Context, log *slog.Logger, end func(context.Context) error) {
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := end(sctx); err != nil {
		log.Warn("security scan: couldn't end the hold of the source download, so the next one may have to wait",
			"error", e.redact(err.Error()))
	}
}

// openHeld opens an archive with open and keeps the hold of its download until
// the archive is closed (holdSource). The hold is kept from before open, because
// the platform can need longer than one hold for a big archive. When open gives no
// archive, the hold ends here, also when it panics: net/http recovers the panic,
// and nothing else would stop the goroutine.
func (e *Engine) openHeld(ctx context.Context, log *slog.Logger, keep func(context.Context) (bool, error),
	end func(context.Context) error, open func(context.Context) (io.ReadCloser, error)) (io.ReadCloser, error) {
	dctx, done := e.holdSource(ctx, log, keep, end)
	handed := false
	defer func() {
		if !handed {
			done()
		}
	}()
	rc, err := open(dctx)
	if err != nil {
		return nil, err
	}
	handed = true
	return &gatedSource{ReadCloser: rc, done: done}, nil
}

// holdSource keeps the hold of a source download with keep, every
// sourceKeepEvery, until done is called. download is the context for the archive:
// it follows ctx, and it ends too when keep says that the hold is lost, because
// another download may run then. An error of keep does not end it, even when the
// database is away for longer than one hold and another pod could start a
// download too. The Job does not try a cut download again, so a cut would fail a
// healthy scan, and a scan gets no more than securitySourceTries in any case.
//
// done stops this, waits for it, and ends the hold with end. It must be called
// once, also when ctx is over: the hold is kept until then.
func (e *Engine) holdSource(ctx context.Context, log *slog.Logger, keep func(context.Context) (bool, error),
	end func(context.Context) error) (download context.Context, done func()) {
	download, cut := context.WithCancel(ctx)
	kctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	tick := time.NewTicker(sourceKeepEvery)
	go func() {
		defer close(stopped)
		defer tick.Stop()
		for {
			select {
			case <-kctx.Done():
				return
			case <-tick.C:
			}
			tctx, cancel := context.WithTimeout(kctx, sourceKeepTimeout)
			ok, err := keep(tctx)
			cancel()
			switch {
			case kctx.Err() != nil:
				return // done cut the try off
			case err != nil:
				log.Warn("security scan: couldn't keep the hold of the source download", "error", e.redact(err.Error()))
			case !ok:
				log.Warn("security scan: the source download lost its hold and is cut off")
				cut()
				return
			}
		}
	}()
	return download, func() {
		stop()
		<-stopped
		cut()
		e.endSource(ctx, log, end)
	}
}

// gatedSource is a source archive whose first Close also ends the hold of its
// download. A second one does nothing.
type gatedSource struct {
	io.ReadCloser
	done func()
	once sync.Once
}

func (s *gatedSource) Close() (err error) {
	s.once.Do(func() {
		defer s.done() // also when the Close of the archive panics
		err = s.ReadCloser.Close()
	})
	return err
}

// securityIntake is what securityResultOf noted for the log: why the result
// can't be used ("" when it can), how many texts it withheld and how many
// state files were too big.
type securityIntake struct {
	unusable               string
	withheld, stateDropped int
}

// securityResultOf reads the body a running scan's Job posted into what
// FinishSecurityScan stores and the usage rows to record, with secrets
// withheld (withholdSecurity). The reason is one line of at most 500 bytes.
// An envelope that can't be read is failed, unusable, and records no usage;
// a SARIF that can't be read (over 8 MiB included), or a result the store
// would refuse, is failed, unusable, with no findings, SARIF or state, but
// its usage. Otherwise more than 5000 findings make a complete scan
// partial, and a cancel asked for makes the reason cancelled and the status
// partial, unless it failed. A complete or partial envelope whose categories
// are not the scan's is failed (msgSecurityIgnoredCategories,
// msgSecurityUnaskedCategories), with its usage but no findings, SARIF or
// state. A continue_ignored text becomes the result's ContinueNote. Every
// envelope that could be read keeps its compaction, as it keeps its usage.
func securityResultOf(sc store.SecurityScan, body []byte, secrets []string) (store.SecurityResult, []store.ScanModelUsage, securityIntake) {
	var in securityIntake
	unusable := func(why, commit, usageSource string) store.SecurityResult {
		in.unusable = why
		reason := skillfetch.JobText(msgSecurityUnusable + why)
		if holdsSecret(reason, secrets) {
			reason = msgSecurityUnusable + security.Withheld
		}
		return store.SecurityResult{Status: store.SecurityFailed, Reason: reason, Commit: commit, UsageSource: usageSource}
	}
	env, err := security.ParseEnvelope(body)
	if err != nil {
		return unusable(err.Error(), sc.Commit, ""), nil, in
	}
	in.stateDropped = env.StateDropped
	in.withheld = withholdSecurity(&env, secrets)
	usage := env.Usage.Rows(sc.Provider, sc.Model)
	var note string
	if env.ContinueIgnored != "" {
		note = "continue ignored: " + securityReason(env.ContinueIgnored, secrets)
	}
	compacted := func(res store.SecurityResult) store.SecurityResult {
		if c := env.Compaction; c != nil {
			res.Compactions, res.CompactionUnread = &c.Count, c.Unread
		}
		return res
	}
	// Only a complete or partial envelope is checked: a failed one keeps its
	// own reason (pergent sends no categories on an early input error).
	if env.Status != store.SecurityFailed {
		why := ""
		switch {
		case len(sc.Categories) > 0 && !sameSet(sc.Categories, env.Categories):
			why = msgSecurityIgnoredCategories
		case len(sc.Categories) == 0 && len(env.Categories) > 0:
			why = msgSecurityUnaskedCategories
		}
		if why != "" {
			return compacted(store.SecurityResult{Status: store.SecurityFailed, Reason: why, Commit: env.Commit,
				UsageSource: env.Usage.Source, ContinueNote: note}), usage, in
		}
	}

	p, err := security.ReadSARIF(env.SARIF)
	if err != nil {
		return compacted(unusable(err.Error(), env.Commit, env.Usage.Source)), usage, in
	}
	res := store.SecurityResult{
		Status: env.Status, Reason: securityReason(env.Reason, secrets), Commit: env.Commit,
		UsageSource: env.Usage.Source, State: env.State, Findings: p.Findings, ContinueNote: note,
	}
	if c := env.Coverage; c != nil {
		done, planned := c.Done, c.Planned
		res.CoverageDone, res.CoveragePlanned = &done, &planned
	}
	if t := bytes.TrimSpace(env.SARIF); len(t) > 0 && string(t) != "null" {
		res.SARIF = env.SARIF
	}
	res.SkillName, res.SkillCommit = security.SkillOf(env, p)
	if p.Capped && res.Status == store.SecurityComplete {
		res.Status, res.Reason = store.SecurityPartial, reasonSecurityCapped
	}
	if sc.CancelRequestedAt != nil {
		res.Reason = reasonSecurityCancelled
		if res.Status != store.SecurityFailed {
			res.Status = store.SecurityPartial
		}
	}
	if err := store.CheckSecurityResult(res); err != nil {
		return compacted(unusable(msgSecurityBadFinding, env.Commit, env.Usage.Source)), usage, in
	}
	return compacted(res), usage, in
}

// sameSet reports whether a and b hold the same keys, in any order.
func sameSet(a, b []string) bool {
	in := make(map[string]bool, len(a))
	for _, k := range a {
		in[k] = true
	}
	seen := make(map[string]bool, len(b))
	for _, k := range b {
		if !in[k] {
			return false
		}
		seen[k] = true
	}
	return len(seen) == len(in)
}

// securityReason is s as one line of at most 500 bytes, or security.Withheld
// when that holds a secret.
func securityReason(s string, secrets []string) string {
	t := skillfetch.JobText(s)
	if holdsSecret(t, secrets) {
		return security.Withheld
	}
	return t
}

// withholdSecurity replaces with security.Withheld every text of env that
// holds a secret (holdsSecret): the reason, the skill, the usage's provider
// and model names, and anywhere in the SARIF, keys and values, which is then
// encoded again (a key that becomes one already there is dropped). A state
// file whose name or text holds one is dropped. A SARIF over
// security.MaxSARIFBytes is left: it is refused whole. It returns how many
// texts and files it withheld; with none, env is as it was, but for a SARIF
// in which an object repeats a key. That one is encoded again too: only the
// last value of the key was checked, and the bytes have the others.
func withholdSecurity(env *security.Envelope, secrets []string) int {
	n := 0
	text := func(s string) string {
		if holdsSecret(s, secrets) {
			n++
			return security.Withheld
		}
		return s
	}
	env.Reason = text(env.Reason)
	if env.Skill != nil {
		env.Skill.Name, env.Skill.Commit = text(env.Skill.Name), text(env.Skill.Commit)
	}
	for i, m := range env.Usage.Models {
		env.Usage.Models[i].Provider, env.Usage.Models[i].Model = text(m.Provider), text(m.Model)
	}
	for k, v := range env.State {
		if holdsSecret(k, secrets) || holdsSecret(v, secrets) {
			delete(env.State, k)
			n++
		}
	}
	if len(env.SARIF) == 0 || len(env.SARIF) > security.MaxSARIFBytes {
		return n
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(env.SARIF))
	dec.UseNumber()
	if dec.Decode(&doc) != nil {
		// Not JSON: ReadSARIF refuses it, and none of it is kept.
		return n
	}
	before := n
	doc = withholdJSON(doc, text)
	if n == before && countMembers(doc) == countKeys(env.SARIF) {
		return n
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		// It was just decoded: this does not happen. Keep nothing of it.
		env.SARIF = json.RawMessage(`{}`)
		return n
	}
	env.SARIF = bytes.TrimRight(out.Bytes(), "\n")
	return n
}

// countKeys counts the keys of all objects in raw, which is valid JSON, a
// repeated one each time: outside a string, a colon only follows a key.
func countKeys(raw []byte) int {
	n, inString := 0, false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '"':
			inString = !inString
		case c == '\\' && inString:
			i++ // the escaped character may be a quote
		case c == ':' && !inString:
			n++
		}
	}
	return n
}

// countMembers counts the keys of all objects in a decoded JSON value. It is
// less than countKeys of the bytes when an object there repeats a key.
func countMembers(v any) int {
	n := 0
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			n += countMembers(e)
		}
	case map[string]any:
		n = len(x)
		for _, e := range x {
			n += countMembers(e)
		}
	}
	return n
}

// withholdJSON applies text to every string of a decoded JSON value, the
// keys of its objects too, in sorted key order.
func withholdJSON(v any, text func(string) string) any {
	switch x := v.(type) {
	case string:
		return text(x)
	case []any:
		for i := range x {
			x[i] = withholdJSON(x[i], text)
		}
		return x
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(x))
		for _, k := range keys {
			nk := text(k)
			if _, dup := out[nk]; dup {
				continue
			}
			out[nk] = withholdJSON(x[k], text)
		}
		return out
	}
	return v
}
