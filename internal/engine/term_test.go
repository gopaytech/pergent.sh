package engine

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate"
)

// The engine finds these by a type assertion, which is silent when a name is
// wrong.
var (
	_ startStopper  = (*substrate.Runner)(nil)
	_ termForgetter = (*substrate.Runner)(nil)
)

// termFake is a fakeRunner that notes the calls of the start and the end of a
// term.
type termFake struct{ fakeRunner }

func (f *termFake) ForgetLastTerm() { f.note("forget") }
func (f *termFake) StopStarts()     { f.note("stop starts") }

// claimAhead claims everything queued, with a claim an hour ahead of the clock
// of env: the pod that claimed it has another time.
func claimAhead(t *testing.T, env *testEnv) {
	t.Helper()
	if _, err := env.Store.ClaimQueued(env.ctx, 10, env.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// What an earlier leader claimed and never launched is queued again, whatever
// time it was claimed at.
func TestStartTermPutsBackAClaimedRun(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	id := env.Enqueue(1, sha('a'))
	claimAhead(t, env)
	wantRunning(t, env, id)
	ctx, _ := env.lead(t)

	env.Engine.StartTerm(ctx)

	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
		t.Errorf("claimed run = %s with %d attempts; want queued with 0\n%s", r.State, r.Attempts, env.Logs())
	}
	if !strings.Contains(env.Logs(), "requeued runs stranded before their job started") {
		t.Errorf("the recovery is not in the log:\n%s", env.Logs())
	}
}

// The same for a reviewer of a multi review. Its run still waits.
func TestStartTermPutsBackAClaimedReviewer(t *testing.T) {
	e := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-b"})
	env := e.env
	id := splitReview(t, env, 1, sha('a'))
	if ms, err := env.Store.ClaimQueuedReviewMembers(env.ctx, 10, env.Now().Add(time.Hour)); err != nil || len(ms) != 2 {
		t.Fatalf("ClaimQueuedReviewMembers = %d, %v; want 2", len(ms), err)
	}
	ctx, _ := env.lead(t)

	env.Engine.StartTerm(ctx)

	for _, n := range []int{1, 2} {
		if m := memberOf(t, env, id, n); m.State != store.MemberQueued || m.Attempts != 0 {
			t.Errorf("reviewer %d = %s with %d attempts; want queued with 0\n%s", n, m.State, m.Attempts, env.Logs())
		}
	}
	wantWaiting(t, env, id)
}

// A run with a Job is the watcher's, however old its claim is.
func TestStartTermLeavesALaunchedRun(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	id := env.Dispatched(1, sha('a'))
	before := env.Run(id)
	ctx, _ := env.lead(t)

	env.Engine.StartTerm(ctx)

	if r := env.Run(id); r.State != store.Running || r.JobName != before.JobName || r.JobName == "" || r.Attempts != before.Attempts {
		t.Errorf("launched run = %s, Job %q, %d attempts; want it as it was: %s, %q, %d", r.State, r.JobName, r.Attempts,
			before.State, before.JobName, before.Attempts)
	}
}

// A database that answers with an error is logged, and the term goes on: the
// watcher puts the rows back later.
func TestStartTermLogsADatabaseError(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	id := env.Enqueue(1, sha('a'))
	claimAhead(t, env)
	ctx, term := env.lead(t)
	term.End() // the store refuses everything now
	env.Engine.firstLogTry("run-1")

	env.Engine.StartTerm(ctx)

	for _, want := range []string{"couldn't requeue runs stranded", "couldn't requeue reviewers stranded", lease.ErrNotLeader.Error()} {
		if !strings.Contains(env.Logs(), want) {
			t.Errorf("the log has no %q:\n%s", want, env.Logs())
		}
	}
	if env.Engine.logTriedAlready("run-1") {
		t.Error("the engine still remembers the term before")
	}
	wantRunning(t, env, id)
}

// StartTerm makes the engine forget what it knew in the term before.
func TestStartTermForgetsTheLastTerm(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	e := env.Engine
	e.noteLaunch(env.ctx, store.RunnerSubstrate, status.Error(codes.Unavailable, "no answer"))
	e.firstLogTry("run-1")
	if _, paused := e.launchPause(store.RunnerSubstrate); !paused || !e.logTriedAlready("run-1") {
		t.Fatal("nothing to forget, so the test proves nothing")
	}
	ctx, _ := env.lead(t)

	e.StartTerm(ctx)

	if until, paused := e.launchPause(store.RunnerSubstrate); paused {
		t.Errorf("launches still wait until %s", until)
	}
	if e.logTriedAlready("run-1") {
		t.Error("the log of run-1 still counts as tried")
	}
}

// Everything the engine remembers about the work of a term is gone in the next
// one, each by what it makes the engine do. [no database]
func TestForgetLastTerm(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	f := &termFake{fakeRunner{deleteErr: map[string]error{"a": errors.New("unavailable")}}}
	var logs strings.Builder
	e := actorEngine(f, &now, &logs)
	ctx := context.Background()
	blocked := blockKey{testInstance, testProjectID, "main"}

	// remember does what a term does, and says what the engine did for the
	// first time: each line is there only when it did not remember.
	remember := func() (fresh []string) {
		note := func(ok bool, what string) {
			if ok {
				fresh = append(fresh, what)
			}
		}
		logged := func(text string, do func()) bool {
			logs.Reset()
			do()
			return strings.Contains(logs.String(), text)
		}
		note(e.ciSweepRechecks(), "published reviews checked by the CI sweep")
		note(logged("couldn't check how many approvals", func() {
			e.checkRequiredApprovals(ctx, testInstance, testProjectPath, "main", 0, errors.New("refused"))
		}), "unread approvals logged")
		note(logged("still waiting", func() { e.warnEvery("key", "still waiting") }), "warning logged")
		note(e.firstLogTry("run-1"), "job log tried")
		note(!e.actorDeleteWaits(store.RunnerSubstrate, "a"), "actor delete tried")
		_ = e.DeleteAgentJob(ctx, store.RunnerSubstrate, "a")
		_, paused := e.launchPause(store.RunnerSubstrate)
		note(!paused, "launch tried")
		e.noteLaunch(ctx, store.RunnerSubstrate, status.Error(codes.Unavailable, "no answer"))
		sweeps := len(f.Events("sweep"))
		e.sweepActors(ctx, now)
		note(len(f.Events("sweep")) > sweeps, "actors swept")
		note(len(e.heldSecurityScans(now)) == 0, "security scan not held")
		e.holdSecurityScan("scan-1", now.Add(time.Hour))
		// These three need a platform or the store to be set the usual way.
		note(len(e.blockRules) == 0, "block rule read")
		e.blockRules = map[blockKey]blockRule{blocked: {block: true, at: now}}
		note(len(e.blockUnread) == 0, "unread block rule logged")
		e.blockUnread = map[repoKey]bool{keyOf(testInstance, testProjectPath): true}
		note(!e.upgradeDone, "upgrade scans queued")
		e.upgradeDone = true
		return fresh
	}
	first := remember()
	if len(first) != 11 {
		t.Fatalf("a new engine did only %q", first)
	}
	if again := remember(); len(again) != 0 {
		t.Fatalf("did again in the same term: %q, so the test proves nothing about them", again)
	}

	e.forgetLastTerm()

	if got := remember(); !slices.Equal(got, first) {
		t.Errorf("the next term did %q; want everything again: %q", got, first)
	}
	if got := f.Events("forget"); len(got) != 1 {
		t.Errorf("the runner was told %d times to forget, want once", len(got))
	}
	// A runner with nothing to forget, and none at all.
	(&Engine{Substrate: &fakeRunner{}}).forgetLastTerm()
	(&Engine{}).forgetLastTerm()
}

// What HTTP asked for just before a term is still there for the loops, and the
// handlers may run while the engine forgets. [no database]
func TestForgetLastTermKeepsWhatHTTPAskedFor(t *testing.T) {
	t.Parallel()
	f := &termFake{}
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	e := actorEngine(f, &now, &strings.Builder{})
	e.Log = slog.New(slog.DiscardHandler)
	e.Scans = true
	e.GraphDir, e.GraphImage, e.ScanImage = t.TempDir(), "graph", "scan"
	done, ok := e.securitySources.take("scan-1")
	if !ok {
		t.Fatal("no source download")
	}
	defer done()

	ask := func() {
		e.Wake()
		e.wakeScans()
		e.wakeSecurity()
		e.ReconcileSoon(testInstance, testProjectPath)
		e.CIChanged(testInstance, testProjectPath, sha('a'))
		e.RecheckReadiness(testInstance, testProjectPath)
		e.RecheckReadiness(testInstance, "")
		e.RecheckAllReadiness()
	}
	ask()
	e.WantGraph(testInstance, testProjectPath)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				ask()
				e.warnEvery("key", "a warning")
				e.firstLogTry("run-1")
				_ = e.DeleteAgentJob(context.Background(), store.RunnerSubstrate, "a")
			}
		}()
	}
	for range 50 {
		e.forgetLastTerm()
	}
	wg.Wait()
	e.forgetLastTerm()

	if !woken(&testEnv{Engine: e}) || len(e.scanWakeCh()) != 1 || len(e.securityWakeCh()) != 1 {
		t.Error("a wake-up is gone")
	}
	want := keyOf(testInstance, testProjectPath)
	if len(e.reconcileCh()) != 1 || e.soonKeys[want] == (RepoKey{}) {
		t.Errorf("the reconcile is gone: %d asked, keys %v", len(e.reconcileCh()), e.soonKeys)
	}
	if len(e.ciCh()) != 1 || len(e.ciPending) != 1 {
		t.Errorf("CI events = %d queued, %d pending; want 1 and 1", len(e.ciCh()), len(e.ciPending))
	}
	if len(e.recheckCh()) != 1 || e.rechecks[want] == (RepoKey{}) || !e.recheckDefaults[testInstance] || !e.recheckAll {
		t.Errorf("the recheck is gone: %d asked, %v, %v, %v", len(e.recheckCh()), e.rechecks, e.recheckDefaults, e.recheckAll)
	}
	if len(e.graphWantCh()) != 1 {
		t.Errorf("%d graph checks, want 1", len(e.graphWantCh()))
	}
	if _, ok := e.securitySources.take("scan-1"); ok {
		t.Error("a second download of the same source began while one runs")
	}
}

// A recheck that the end of a term cuts off is still asked for in the next one.
// [no database]
func TestRecheckOutlivesTheTerm(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]func(*lease.Term, context.CancelFunc){
		"shutdown":       func(_ *lease.Term, cancel context.CancelFunc) { cancel() },
		"the lease went": func(term *lease.Term, _ context.CancelFunc) { term.End() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{Scans: true}
			term := lease.NewTerm("test-pod", 1, time.Now(), time.Hour)
			ctx, cancel := context.WithCancel(lease.With(context.Background(), term))
			defer cancel()
			e.RecheckReadiness(testInstance, testProjectPath)
			e.RecheckReadiness(testInstance, "")
			e.RecheckAllReadiness()
			cut(term, cancel)

			e.runRechecks(ctx) // no store: it must not come that far

			if e.rechecks[keyOf(testInstance, testProjectPath)] == (RepoKey{}) || !e.recheckDefaults[testInstance] || !e.recheckAll {
				t.Errorf("left of the request: %v, %v, %v; want all of it", e.rechecks, e.recheckDefaults, e.recheckAll)
			}
		})
	}
}

// The scan loop of the next term does that recheck with no new wake-up.
func TestRunScansDoesTheRecheckOfTheLastTerm(t *testing.T) {
	t.Parallel()
	env := newScanEnv(t)
	useLibrary(env, "ruby")
	serveScanRepo(env, 9, "acme/gadgets", sha('d'))
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", Skills: []string{"ruby"}, CreatedBy: "alice"})
	scanWith(t, env, testInstance, "acme/gadgets", cleanResult(sha('d')))
	uncovered := func() bool { _, ok := items(t, env, "acme/gadgets")[attNoSkillCoverage]; return ok }
	if !uncovered() {
		t.Fatal("acme/gadgets has no no_skill_coverage item")
	}
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", Skills: []string{"go"}, CreatedBy: "alice"})
	// RunScans asks for a recheck of the config's repositories itself. With
	// none there is no wake-up.
	env.Engine.Config.Repositories = nil
	env.Engine.RecheckReadiness(testInstance, "acme/gadgets")
	<-env.Engine.recheckCh()
	over, cancel := context.WithCancel(env.ctx)
	cancel()
	env.Engine.runRechecks(over)

	runScansUntil(t, env, func() bool { return !uncovered() })
}

// EndTerm stops what the runner still starts. A runner with no such starts, and
// no runner, are fine. [no database]
func TestEndTermStopsTheStarts(t *testing.T) {
	t.Parallel()
	f := &termFake{}
	(&Engine{Substrate: f}).EndTerm()
	if got := f.Events("stop"); len(got) != 1 {
		t.Errorf("the starts were stopped %d times, want once", len(got))
	}
	(&Engine{Substrate: &fakeRunner{}}).EndTerm()
	(&Engine{}).EndTerm()
}

// A second term on the same engine dispatches what the first one only claimed.
func TestTwoTermsOnOneEngine(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	head := sha('a')
	id := env.Enqueue(1, head)
	env.GitLab.SetMR(openMR(1, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
	ctx, term := env.lead(t)
	env.Engine.StartTerm(ctx)
	claimAhead(t, env) // and then the term ends
	term.End()
	env.Engine.EndTerm()
	if err := env.Store.ReleaseLease(env.ctx, term.Holder(), term.Generation()); err != nil {
		t.Fatal(err)
	}

	ctx, _ = env.lead(t)
	env.Engine.StartTerm(ctx)
	// The run is due at the time of the database.
	env.SetNow(env.Now().Add(time.Minute))
	if err := env.Engine.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}

	if r := env.Run(id); r.State != store.Running || r.JobName == "" || env.Job(id) == nil {
		t.Errorf("run = %s with Job %q; want it dispatched\n%s", r.State, r.JobName, env.Logs())
	}
}
