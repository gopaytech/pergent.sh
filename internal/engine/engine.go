// Package engine runs pergent.sh's background work: it dispatches queued runs
// as review Jobs, publishes their results, cleans up superseded Jobs and
// watches running ones. Anything that stops a review becomes a failure reason
// the publisher posts, never silence.
package engine

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

// Platform is one configured instance as the engine reaches it. Kind is
// config.PlatformGitLab or config.PlatformGitHub. Forge is the review bot and
// Approver the approve bot; their tokens can comment, set statuses and
// approve, so they never reach a Job. GitLab is the review bot's own client on
// a GitLab instance, for reconcile's webhooks and deploy tokens; GitHub is a
// GitHub instance's review App and approve side, for reconcile and the
// per-Job clone tokens. The missed-push check lists the open changes through
// GitLab or the review App. Reviewing, publishing, cleaning up and the approval
// sweep go through Forge and Approver alone.
type Platform struct {
	Kind     string
	Forge    forge.Forge
	Approver forge.Approver
	GitLab   *gitlab.Client
	GitHub   *GitHub
}

// GitHub is what a GitHub instance needs beyond Forge and Approver.
type GitHub struct {
	// App is the review App: it finds its installation on a repository,
	// reads the repository and mints each Job's clone token.
	App *github.App
	// Approve tells whether the approve side reaches a repository.
	Approve ApproveReach
}

// ApproveReach is the approve side's reachability check
// (githubforge.Approver.CanReach).
type ApproveReach interface {
	CanReach(ctx context.Context, owner, name string) (bool, error)
}

// isGitHub reports whether the platform is a GitHub instance.
func (p Platform) isGitHub() bool { return p.Kind == config.PlatformGitHub }

// Engine holds what the loops share. Platforms is keyed by instance name; it
// and WebhookSecrets change while the engine runs, as instances are
// connected and disconnected.
type Engine struct {
	// Pod is the name of this process, the same as the holder of its lease. A
	// signal with this name is one the engine sent and did itself (tell).
	Pod string
	// Started is when this process started, by the clock of the database
	// (store.Now). A term skips the full reconcile only when one finished after
	// it: before that, a secret in the environment may have been another one.
	// Zero, as in most tests, means that any time is after it.
	Started time.Time
	// Setup names the config file and the image of this pod. A full reconcile
	// of a pod with another setup does not count for this one.
	Setup string
	// Store may be nil in a unit test: then no signal is sent.
	Store  *store.Store
	Config *config.Config
	// Instances tells which instances exist (the config's and the
	// dashboard's) and their platform; nil means the config's alone.
	Instances *instances.Registry
	Platforms *syncmap.Map[Platform]
	// WebhookSecrets maps an instance name to the secret its project hooks
	// are created with.
	WebhookSecrets *syncmap.Map[string]
	Launcher       *kube.Launcher
	// Substrate runs the reviews and security scans of the repositories and
	// API clients set to it (substrate.Runner). Nil, as in most tests: such a
	// run can't start, and one that is there already waits for its token to
	// expire.
	Substrate AgentRunner
	Box       *secretbox.Box
	// OnInstanceRemoved is called, after the engine deleted an instance of
	// the dashboard that was being removed, to take it out of use (the
	// connector's Disconnect). May be nil.
	OnInstanceRemoved func(name string)
	// Scans turns the readiness scans on: the dashboard is on. Without it
	// nothing queues, runs or rechecks a scan.
	Scans bool
	// ScanImage is pergent.sh's own image (PERGENT_SH_IMAGE, set by the
	// chart), which a scan Job runs scan-repo in.
	ScanImage string
	// GraphDir is the graphs volume (PERGENT_SH_GRAPHS_DIR) and GraphImage
	// the graph build image (PERGENT_SH_GRAPH_IMAGE), both set by the chart
	// with graphs.enabled. Either empty turns code graphs off (GraphsOn).
	GraphDir, GraphImage string
	// SecurityEgress is PERGENT_SH_SECURITY_EGRESS: the chart set
	// securityJobEgress.cidrs, so scan Jobs can reach the network. It is
	// set only when the dashboard is on; without it no security scan starts.
	SecurityEgress bool
	// SecurityImage is the image the security scan Jobs run
	// (jobs.security_image).
	SecurityImage string
	// Archives gives the reader of an instance's repository archives (its
	// review bot or App), which a security scan's source is served from. Nil,
	// or an instance it has no reader for, serves no source.
	Archives func(instance string) (forge.ArchiveReader, bool)
	// CallbackClient sends the API reviews' callbacks; nil means one with a
	// 10 s timeout. Whatever it is, a redirect is never followed.
	CallbackClient *http.Client
	// Knowledge returns what finds the docs that a change refers to
	// (knowledge.Lookup), for one review. redact removes the secrets of that
	// review, and the lookup must use it on every answer before the model gets
	// it (Lookup.Redact). Nil, as in most tests: reviews get no docs.
	Knowledge func(redact func(string) string) KnowledgeLookup
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Log may be nil.
	Log *slog.Logger

	registryOnce sync.Once

	// Below is what the engine keeps in memory between passes. A new field that
	// holds what a term did or decided must be emptied in forgetLastTerm.

	// signalMu guards leads and heard. leads says whether this pod is in a term,
	// from StartTerm to EndTerm. heard holds what was asked for while it was not
	// (doOrRemember). The locks of the wake-ups below are taken under it, never
	// the other way round.
	signalMu sync.Mutex
	leads    bool
	heard    []heardSignal

	wakeOnce sync.Once
	wake     chan struct{}

	// ciSweeps counts the CI sweeps (sweepCI), so every ciRecheckEvery-th
	// checks the published reviews too. Only the engine loop touches it.
	ciSweeps int

	// ciSpent is the time that the CI reads just before an approval took in this
	// publish pass, by instance (confirmCI, ciApproveBudget). A run that has less
	// than the full time because of it loses no try for that (errNoCITime).
	// PublishOnce empties it before each pass, so a new term has nothing to forget.
	// Only the publish loop touches it, so it needs no lock.
	ciSpent map[string]time.Duration

	// ciWake says that a CI event may be due (wakeCI). The events are in
	// Postgres, so a restart or another pod loses none.
	ciOnce sync.Once
	ciWake chan struct{}

	// pullETags holds, per GitHub repository, the ETag of the first page of
	// its open pull requests when the missed-push check last handled every
	// change on the list (sweepGitHubPushes). Only the engine loop touches
	// it. It is not in the database: a new term or a restart costs one full
	// read.
	pullETags map[repoKey]string
	// missedTried holds, per repository, when a list of its open changes
	// last failed (not at the end of a term). The missed-push check orders
	// the repositories by the later of this time and pushes_checked_at, so a
	// repository that failed waits one round and then comes first again
	// (missedOrder). A list that works removes the entry. Only the engine
	// loop touches it. A new term empties it (forgetLastTerm).
	missedTried map[repoKey]time.Time

	reconcileOnce sync.Once
	reconcileReq  chan struct{}
	// soonMu guards soonKeys, the repositories ReconcileSoon asked for that
	// the loop hasn't reconciled yet.
	soonMu   sync.Mutex
	soonKeys map[repoKey]RepoKey

	// settleReq says that requests may be lost (askSettle).
	settleOnce sync.Once
	settleReq  chan struct{}
	// settleTried holds when settle last asked for each repository. Only the
	// engine loop touches it. A new term empties it (forgetLastTerm).
	settleTried map[repoKey]time.Time

	// unchecked holds the repositories whose required approvals couldn't
	// be read, so that is logged once (see checkRequiredApprovals).
	uncheckedMu sync.Mutex
	unchecked   map[repoKey]bool

	// blockRules caches whether open threads block merging, per instance,
	// project and target branch (see threadsBlockMerge); blockUnread holds the
	// repositories whose rule couldn't be read, so that is logged once.
	blockMu     sync.Mutex
	blockRules  map[blockKey]blockRule
	blockUnread map[repoKey]bool

	// knowledgeReads holds the docs that reviews wait for or got a moment ago.
	// EndTerm waits for its goroutines and a new term empties it.
	// knowledgeLimit is the time for one lookup, knowledgeReadLimit when zero;
	// tests shorten it.
	knowledgeReads knowledgeReads
	knowledgeLimit time.Duration

	// warned holds when each repeated warning was last logged (warnEvery).
	warnMu sync.Mutex
	warned map[string]time.Time

	// logTried holds the runs whose Job log was taken or tried (see
	// captureLog), with when, so each is tried once.
	logMu    sync.Mutex
	logTried map[string]time.Time

	// actorMu guards actorFailed: when the last delete of an actor failed, by
	// name (see noteActorDelete). It guards launchPaused too: no launch calls
	// Substrate before it (see noteLaunch). Zero means no pause.
	actorMu      sync.Mutex
	actorFailed  map[string]time.Time
	launchPaused time.Time
	// actorSwept is when the last sweep of the actors began. Only the engine
	// loop touches it.
	actorSwept time.Time

	// upgradeDone is set once the after-upgrade scans are queued
	// (upgradeScans); upgradeMu makes the Run and RunScans calls one.
	upgradeMu   sync.Mutex
	upgradeDone bool

	// graphWant holds the head checks WantGraph asked for.
	graphOnce sync.Once
	graphWant chan RepoKey

	scanWakeOnce sync.Once
	scanWake     chan struct{}

	securityWakeOnce sync.Once
	securityWake     chan struct{}
	// securityHeld holds the queued scans that are not claimed before a time
	// (holdSecurityScan). Only the security scan loop touches it; a new term
	// forgets it.
	securityHeld map[string]time.Time

	// rechecks holds the repositories RecheckReadiness asked for that the
	// scan loop hasn't rechecked yet, recheckDefaults the instances whose
	// repositories on the default list it asked for ("" is every instance),
	// and recheckAll whether RecheckAllReadiness asked for every repository.
	recheckOnce     sync.Once
	recheckReq      chan struct{}
	recheckMu       sync.Mutex
	rechecks        map[repoKey]RepoKey
	recheckDefaults map[string]bool
	recheckAll      bool
}

// registry is Instances, set to the config's instances alone when it was nil.
func (e *Engine) registry() *instances.Registry {
	e.registryOnce.Do(func() {
		if e.Instances == nil {
			e.Instances = instances.New(e.Config, nil, nil)
		}
	})
	return e.Instances
}

// Wake asks the loops for an early pass. It never blocks; wake-ups that
// arrive while one is pending are merged into it.
func (e *Engine) Wake() {
	select {
	case e.wakeCh() <- struct{}{}:
	default:
	}
}

// wakeCh is the wake-up channel, created on first use with room for one.
func (e *Engine) wakeCh() chan struct{} {
	e.wakeOnce.Do(func() { e.wake = make(chan struct{}, 1) })
	return e.wake
}

// ReconcileSoon asks the loop to reconcile the repository project on
// instance ahead of the hourly Reconcile, because it was switched on or off. It
// acts in this process only: the dashboard goes through Front, which reaches the
// leader. Only that repository is reconciled (ReconcileRepos), never all of
// them. It never blocks; requests that arrive while one is pending are merged
// into it, their repositories together. The loop starts such a reconcile at most
// once every 10 s (reconcileSoonGap): one asked for sooner waits for the gap to
// pass.
func (e *Engine) ReconcileSoon(instance, project string) {
	e.soonMu.Lock()
	if e.soonKeys == nil {
		e.soonKeys = map[repoKey]RepoKey{}
	}
	e.soonKeys[keyOf(instance, project)] = RepoKey{Instance: instance, Project: project}
	e.soonMu.Unlock()
	e.wakeReconcile()
}

// ReconcileReposSoon is ReconcileSoon for each of repos.
func (e *Engine) ReconcileReposSoon(repos []store.RepoRef) {
	for _, r := range repos {
		e.ReconcileSoon(r.Instance, r.Project)
	}
}

// wakeReconcile asks the loop to look at soonKeys. It never blocks.
func (e *Engine) wakeReconcile() {
	select {
	case e.reconcileCh() <- struct{}{}:
	default:
	}
}

// wakeLeftReconcile wakes the loop when soonKeys holds repositories that the
// last term did not come to. Their own wake-up is used up, and a full Reconcile
// does not do all of it: it knows nothing of a repository that was switched off
// before it had a project row.
func (e *Engine) wakeLeftReconcile() {
	e.soonMu.Lock()
	left := len(e.soonKeys) > 0
	e.soonMu.Unlock()
	if left {
		e.wakeReconcile()
	}
}

// reconcileAsked reconciles the repositories ReconcileSoon asked for. What it
// does not come to is asked for again (ReconcileRepos).
func (e *Engine) reconcileAsked(ctx context.Context) {
	if termOver(ctx) {
		return
	}
	keys := e.takeSoonKeys()
	if len(keys) == 0 {
		return
	}
	if err := e.ReconcileRepos(ctx, keys); err != nil && ctx.Err() == nil {
		e.log().Error("reconcile failed", "error", e.redact(err.Error()))
	}
}

// keepSoonKeys puts back what takeSoonKeys took, and wakes the loop for it. The
// loop starts no such reconcile within reconcileSoonGap of the last one, so it
// does not try all the time while the database is down. When the term is over, the
// next one does it (wakeLeftReconcile).
func (e *Engine) keepSoonKeys(keys []RepoKey) {
	e.soonMu.Lock()
	defer e.soonMu.Unlock()
	if e.soonKeys == nil {
		e.soonKeys = map[repoKey]RepoKey{}
	}
	for _, k := range keys {
		e.soonKeys[keyOf(k.Instance, k.Project)] = k
	}
	e.wakeReconcile()
}

// askedSoon says whether k waits in soonKeys for its reconcile.
func (e *Engine) askedSoon(k repoKey) bool {
	e.soonMu.Lock()
	defer e.soonMu.Unlock()
	_, ok := e.soonKeys[k]
	return ok
}

// takeSoonKeys returns the repositories ReconcileSoon asked for since the
// last call, and forgets them.
func (e *Engine) takeSoonKeys() []RepoKey {
	e.soonMu.Lock()
	defer e.soonMu.Unlock()
	keys := make([]RepoKey, 0, len(e.soonKeys))
	for _, k := range e.soonKeys {
		keys = append(keys, k)
	}
	e.soonKeys = nil
	return keys
}

// reconcileCh is the reconcile request channel, created on first use with
// room for one.
func (e *Engine) reconcileCh() chan struct{} {
	e.reconcileOnce.Do(func() { e.reconcileReq = make(chan struct{}, 1) })
	return e.reconcileReq
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// warnEvery logs msg at Warn unless a warning under key was logged within
// the last minute, so a condition that lasts is not logged every pass.
func (e *Engine) warnEvery(key, msg string, args ...any) {
	e.warnMu.Lock()
	now := e.now()
	if last, ok := e.warned[key]; ok && now.Sub(last) < warnGap && !now.Before(last) {
		e.warnMu.Unlock()
		return
	}
	if e.warned == nil {
		e.warned = map[string]time.Time{}
	}
	e.warned[key] = now
	e.warnMu.Unlock()
	e.log().Warn(msg, args...)
}

// warnGap is the least time between two warnings under one key (warnEvery).
const warnGap = time.Minute

// Loop intervals of Run. They are variables so tests can shorten them.
var (
	passInterval  = 2 * time.Second
	watchInterval = 15 * time.Second
	// sweepInterval is the approval sweep's. The sweep reads every approved
	// change from its platform, so it doesn't run on the watch tick: about
	// 20 approved pull requests would use up GitHub's rate limit.
	sweepInterval     = 5 * time.Minute
	reconcileInterval = time.Hour
	// fateInterval is how often the changes that merged or closed get their
	// findings' fates worked out (workFates).
	fateInterval = time.Minute
	// ciInterval is the CI sweep's (sweepCI): a lost CI event only delays a
	// run waiting for CI, or a published review's gate, this long.
	ciInterval = 2 * time.Minute
	// reconcileSoonGap is the least time between two reconciles
	// ReconcileSoon starts; requests in between are merged into one.
	reconcileSoonGap = 10 * time.Second
	// settleInterval is how often the loop looks for lost requests (settle).
	settleInterval = 5 * time.Minute
)

// Run runs the loops until ctx is done: release the reviews whose docs are
// read, dispatch, publish, cleanup and comment commands every 2 s or on
// Wake, watch every 15 s, sweep the
// approvals every 5 minutes, look for pushes that no webhook reported every 10
// minutes (sweepMissedPushes), check the runs waiting for CI and the published
// reviews whose CI jobs didn't pass every 2 minutes (sweepCI), check the CI
// events that webhooks stored, one at a time (checkNextCIEvent), work out the
// fates of the findings of changes that merged or closed every minute
// (workFates, for at most 30 s a pass), and reconcile every hour (when it also prunes the review logs older than
// 30 days, sweeps for changes whose merge or close no webhook recorded and
// prunes fates older than a year), and reconcile the repositories
// ReconcileSoon names (at most
// once every 10 s: requests within that gap of the last such reconcile make
// one more when it ends, of all their repositories), and every 5 minutes, or when
// WakeAll asks for it, look for such requests that were lost (settle). They all run in
// this one goroutine, one after another, so no two of them ever overlap (a
// publish and a cleanup of the same merge request least of all). Errors are
// logged and never stop the loop. Before the first pass, the readiness scans
// after the upgrade are queued (upgradeScans, with scans on; RunScans runs
// them), then Reconcile, SweepApprovals and the CI sweep run once, so a run
// whose CI deadline passed while pergent.sh was down is released by the first
// pass. When a full Reconcile finished less than an hour ago, on any pod with the
// same Setup and after this process Started, a new term goes to the first pass
// without Reconcile, the pruning and the sweep of the fates: the reviews must not
// wait for them after each lost lease. Right after that pass it looks for lost
// requests (settle) and does SweepApprovals. The next Reconcile then comes when
// that hour is over. Every term looks
// for missed pushes once after its first pass.
// Run does not put back the runs that an earlier stop stranded between
// claim and dispatch: call StartTerm before it.
// Only the pod that holds the lease calls Run, once per term and next to the
// HTTP server, so a slow GitLab or a wait for the lease delays only the loops.
func (e *Engine) Run(ctx context.Context) {
	log := e.log()
	// Before the reconcile, which queues a switch-on scan for a repository
	// with none: the repositories never scanned go first, oldest first. Each term
	// does it, also one that skips the full reconcile: ReconcileSoon queues such
	// scans too, and this asks only the database, with a few short queries.
	e.upgradeScans(ctx)
	ago, ok, err := e.Store.ReconciledAgo(ctx, e.Setup, e.Started)
	if err != nil && ctx.Err() == nil {
		log.Warn("couldn't read the time of the last full reconcile", "error", e.redact(err.Error()))
	}
	nextReconcile := untilReconcile(ago, ok)
	full := nextReconcile == 0
	if full {
		nextReconcile = reconcileInterval
		if err := e.Reconcile(ctx); err != nil && ctx.Err() == nil {
			// Each failure is logged already; the hourly pass tries again.
			log.Error("startup reconcile failed", "error", e.redact(err.Error()))
		}
		e.sweepApprovals(ctx)
	}
	e.sweepCI(ctx)
	if full {
		e.pruneRunLogs(ctx)
	}

	pass := time.NewTicker(passInterval)
	defer pass.Stop()
	watch := time.NewTicker(watchInterval)
	defer watch.Stop()
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	missed := time.NewTicker(missedInterval)
	defer missed.Stop()
	ciSweep := time.NewTicker(ciInterval)
	defer ciSweep.Stop()
	fate := time.NewTicker(fateInterval)
	defer fate.Stop()
	reconcile := time.NewTicker(nextReconcile)
	defer reconcile.Stop()
	settle := time.NewTicker(settleInterval)
	defer settle.Stop()

	// Dashboard requests (ReconcileSoon): the last one's start and, while
	// one waits for the gap to pass, its timer.
	var (
		lastSoon  time.Time
		soonTimer *time.Timer
		soon      <-chan time.Time
	)
	defer func() {
		if soonTimer != nil {
			soonTimer.Stop()
		}
	}()
	e.wakeLeftReconcile()

	e.pass(ctx)
	if full {
		// A restart and a Postgres outage are when webhooks are lost, and the
		// ticker is 10 minutes off. After the first pass, so that the reviews
		// do not wait for it, and before the fates, which can take long.
		e.sweepMissedPushes(ctx)
		// A rollout is when webhooks are missed, and the hourly tick is an hour
		// off. After the first pass, which it would only delay.
		e.sweepFates(ctx)
	} else {
		// With terms that end every few minutes, the ticker of settle never comes,
		// and WakeAll asks for one only after the listener broke. It asks only the
		// database. The loop below then reconciles what it finds. An instance that
		// is not connected yet waits for the ticker.
		e.settle(ctx)
		// With a term that ends every few minutes, the ticker of the sweep never
		// comes. A push whose webhook was lost in such an outage would keep an
		// approval of the old commit for hours. After the pass, so that the
		// reviews do not wait for it.
		e.sweepApprovals(ctx)
		// The same holds for the missed-push check and its 10-minute ticker.
		e.sweepMissedPushes(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-pass.C:
			e.pass(ctx)
		case <-e.wakeCh():
			e.pass(ctx)
		case <-watch.C:
			if err := e.WatchOnce(ctx); err != nil && ctx.Err() == nil {
				log.Error("watch failed", "error", e.redact(err.Error()))
			}
		case <-sweep.C:
			e.sweepApprovals(ctx)
		case <-missed.C:
			e.sweepMissedPushes(ctx)
		case <-ciSweep.C:
			e.sweepCI(ctx)
		case <-e.ciCh():
			e.checkNextCIEvent(ctx)
		case <-fate.C:
			e.workFates(ctx)
		case <-reconcile.C:
			// The first tick of a term can come early.
			reconcile.Reset(reconcileInterval)
			if err := e.Reconcile(ctx); err != nil && ctx.Err() == nil {
				log.Error("reconcile failed", "error", e.redact(err.Error()))
			}
			e.pruneRunLogs(ctx)
			e.sweepFates(ctx)
			e.pruneFates(ctx)
		case <-e.reconcileCh():
			// Within the gap of the last one, wait for its end; requests
			// arriving meanwhile are merged into that one.
			if wait := reconcileSoonGap - time.Since(lastSoon); !lastSoon.IsZero() && wait > 0 {
				if soonTimer == nil {
					soonTimer = time.NewTimer(wait)
					soon = soonTimer.C
				}
				continue
			}
			lastSoon = time.Now()
			e.reconcileAsked(ctx)
		case <-soon:
			soonTimer, soon = nil, nil
			lastSoon = time.Now()
			e.reconcileAsked(ctx)
		case <-settle.C:
			e.settle(ctx)
		case <-e.settleCh():
			e.settle(ctx)
		}
	}
}

// untilReconcile is how long the next full reconcile can wait, when the last one
// that counts finished ago (ok false: none does). 0 means that it is due.
func untilReconcile(ago time.Duration, ok bool) time.Duration {
	if !ok {
		return 0
	}
	return max(reconcileInterval-ago, 0)
}

// sweepApprovals runs SweepApprovals, logging a failure.
func (e *Engine) sweepApprovals(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if err := e.SweepApprovals(ctx); err != nil && ctx.Err() == nil {
		e.log().Error("approval sweep failed", "error", e.redact(err.Error()))
	}
}

// pass releases the reviews whose docs are read, dispatches, publishes,
// cleans up, drops the API reviews' stored files no Job needs and answers comment
// commands once, logging failures.
func (e *Engine) pass(ctx context.Context) {
	for _, step := range []struct {
		name string
		fn   func(context.Context) error
	}{
		// Before the dispatch, which then starts them.
		{"knowledge", e.releaseKnowledge},
		{"dispatch", e.DispatchOnce},
		{"publish", e.PublishOnce},
		{"cleanup", e.CleanupOnce},
		{"api inputs", e.dropSpentAPIInputs},
		// Last, and bounded (commandsBudget), so a slow platform call of a
		// command never holds up a review.
		{"commands", e.CommandsOnce},
	} {
		if ctx.Err() != nil {
			return
		}
		if err := step.fn(ctx); err != nil && ctx.Err() == nil {
			e.log().Error(step.name+" failed", "error", e.redact(err.Error()))
		}
	}
}
