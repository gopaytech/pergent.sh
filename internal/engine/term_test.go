package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
		// These need a platform or the store to be set the usual way.
		note(len(e.blockRules) == 0, "block rule read")
		e.blockRules = map[blockKey]blockRule{blocked: {block: true, at: now}}
		note(len(e.blockUnread) == 0, "unread block rule logged")
		e.blockUnread = map[repoKey]bool{keyOf(testInstance, testProjectPath): true}
		note(!e.upgradeDone, "upgrade scans queued")
		e.upgradeDone = true
		note(len(e.pullETags) == 0, "pull request list read in full")
		e.pullETags = map[repoKey]string{keyOf(ghInstance, ghRepoPath): `"pulls-page-1"`}
		note(len(e.knowledgeReads.byReview) == 0, "docs looked up")
		e.knowledgeReads.add("run-1", "key", false, now, func() {})
		note(len(e.missedTried) == 0, "failed missed-push list remembered")
		e.missedTried = map[repoKey]time.Time{keyOf(testInstance, testProjectPath): now}
		return fresh
	}
	first := remember()
	if len(first) != 14 {
		t.Fatalf("a new engine did only %q", first)
	}
	if again := remember(); len(again) != 0 {
		t.Fatalf("did again in the same term: %q, so the test proves nothing about them", again)
	}

	e.reconciledAt = now
	e.forgetLastTerm()

	if got := remember(); !slices.Equal(got, first) {
		t.Errorf("the next term did %q; want everything again: %q", got, first)
	}
	if !e.reconciledAt.Equal(now) {
		t.Error("the engine forgot the last full reconcile: the reviews of the next term would wait for a new one")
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
		e.wakeCI()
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
	if len(e.ciCh()) != 1 {
		t.Error("the wake-up for the CI events is gone")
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
	for name, cut := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{Scans: true}
			ctx, term, cancel := testTerm(t)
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

// endings are the two ways a term ends for a loop: pergent.sh stops, or the
// lease is lost and the context is not cancelled yet.
var endings = map[string]func(*lease.Term, context.CancelFunc){
	"shutdown":       func(_ *lease.Term, cancel context.CancelFunc) { cancel() },
	"the lease went": func(term *lease.Term, _ context.CancelFunc) { term.End() },
}

// testTerm is a context with a term, with no database.
func testTerm(t *testing.T) (context.Context, *lease.Term, context.CancelFunc) {
	t.Helper()
	term := lease.NewTerm("test-pod", 1, time.Now(), time.Hour)
	ctx, cancel := context.WithCancel(lease.With(context.Background(), term))
	t.Cleanup(cancel)
	return ctx, term, cancel
}

// A CI event that the loop comes to just as the term ends is there for the next
// one: no sweep looks at a review whose jobs had all passed.
func TestCIEventOutlivesTheTerm(t *testing.T) {
	t.Parallel()
	for name, end := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			led, term := env.lead(t)
			ctx, cancel := context.WithCancel(led)
			defer cancel()
			ciChanged(t, env.Engine, sha('a'))
			end(term, cancel)

			ciTurn(t, ctx, env.Engine)

			wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, Head: sha('a'), Seq: 1})
		})
	}
}

// The same for a check that the end of the term cuts off in the middle, also
// when only Postgres knows that the lease is gone.
func TestCIEventCutInTheMiddle(t *testing.T) {
	t.Parallel()
	cuts := maps.Clone(endings)
	cuts["only Postgres knows"] = nil
	for name, end := range cuts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := ciEnv(t)
			head := sha('a')
			id := publishPassed(t, env, head)
			serveCI(env, head, "failed", "failed")
			led, term := env.lead(t)
			ctx, cancel := context.WithCancel(led)
			defer cancel()
			env.GitLab.Handle(http.MethodGet, "/projects/7/pipelines", func(w http.ResponseWriter, _ *http.Request) {
				if end != nil {
					end(term, cancel)
				} else if err := env.Store.ReleaseLease(env.ctx, term.Holder(), term.Generation()); err != nil {
					t.Errorf("ReleaseLease: %v", err)
				}
				fmt.Fprintf(w, `[{"id":1,"sha":%q,"ref":"feature","status":"failed"}]`, head)
			})
			if err := env.Engine.CIChangedMR(env.ctx, testInstance, testProjectPath, 3); err != nil {
				t.Fatal(err)
			}

			ciTurn(t, ctx, env.Engine)

			if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n == 0 {
				t.Fatalf("the check did not begin, so the test proves nothing:\n%s", env.Logs())
			}
			if r := env.Run(id); r.State != store.Published {
				t.Errorf("run = %s, want published: the term was over", r.State)
			}
			wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, IID: 3, Seq: 1})
		})
	}
}

// The database is gone while the term goes on. The loop is not woken again
// before the next sweep: it would be busy for the whole outage. [no database]
func TestCIEventOutlivesAnOutage(t *testing.T) {
	t.Parallel()
	e, logs := ciEngine()
	e.Store = closedStore(t)
	ctx, term, _ := testTerm(t)

	if err := e.CIChanged(context.Background(), testInstance, testProjectPath, sha('a')); err == nil {
		t.Error("CIChanged = nil, want the error of the store")
	}
	if n := len(e.ciCh()); n != 0 {
		t.Errorf("%d wake-ups for an event that is not stored, want 0", n)
	}
	e.wakeCI()
	ciTurn(t, ctx, e)

	if n := len(e.ciCh()); n != 0 {
		t.Fatalf("%d wake-ups before the next sweep, want 0", n)
	}
	if !strings.Contains(logs.String(), "CI event: couldn't read the next one") {
		t.Errorf("the outage is not in the log:\n%s", logs)
	}
	e.sweepCI(ctx)
	if n := len(e.ciCh()); n != 1 {
		t.Errorf("%d wake-ups after the sweep, want 1", n)
	}
	if term.Err() != nil {
		t.Error("the term ended, so the test proves nothing")
	}
}

// refusedCIEnv is an environment with a published review of head, whose
// platform refuses each read of its CI.
func refusedCIEnv(t *testing.T, head string) *testEnv {
	t.Helper()
	env := ciEnv(t)
	publishPassed(t, env, head)
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines", http.StatusForbidden, `{"message":"403 Forbidden"}`)
	return env
}

// failCIChecks checks the one stored event until it is given up, at most limit
// times, and returns how many checks it took. It does not wait for the time
// between two of them.
func failCIChecks(t *testing.T, env *testEnv, limit int) int {
	t.Helper()
	checks := 0
	for ; checks < limit && len(storedCIEvents(t, env)) > 0; checks++ {
		makeCIEventsDue(t, env)
		env.Engine.wakeCI()
		ciTurn(t, env.ctx, env.Engine)
	}
	return checks
}

// An event whose check always fails is given up in the end, with a line in the
// log. Between two checks it waits.
func TestCIEventIsGivenUpAfterItsTries(t *testing.T) {
	t.Parallel()
	head := sha('a')
	env := refusedCIEnv(t, head)
	ciChanged(t, env.Engine, head)

	ciTurn(t, env.ctx, env.Engine)
	if ev, due, err := env.Store.NextCIEvent(env.ctx); err != nil || due {
		t.Fatalf("NextCIEvent after a failed check = %+v, %v, %v; want none due", ev, due, err)
	}
	if n := 1 + failCIChecks(t, env, 10*ciEventTries); n != ciEventTries {
		t.Errorf("%d checks, want %d", n, ciEventTries)
	}

	logs := env.Logs()
	if n := strings.Count(logs, "couldn't check a run's CI jobs"); n != ciEventTries {
		t.Errorf("%d checks failed on the platform, want %d\n%s", n, ciEventTries, logs)
	}
	if n := strings.Count(logs, "CI event given up"); n != 1 || !strings.Contains(logs, "head="+head) {
		t.Errorf("%d lines say that the event is given up; want 1, with the head\n%s", n, logs)
	}
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events left = %+v, want none", left)
	}
}

// An instance that is not connected can't be asked about its CI. The event waits
// for it, with all its tries, however long that takes: the review is approved,
// and no sweep looks at it again.
func TestCIEventWaitsForItsInstance(t *testing.T) {
	t.Parallel()
	head := sha('a')
	env := ciEnv(t)
	id := publishPassed(t, env, head)
	serveCI(env, head, "failed", "failed")
	plat, _ := env.Engine.Platforms.Get(testInstance)
	env.Engine.Platforms.Delete(testInstance)
	ciChanged(t, env.Engine, head)

	if n := failCIChecks(t, env, 2*ciEventTries); n != 2*ciEventTries {
		t.Fatalf("the event is gone after %d looks, and nothing checked it\n%s", n, env.Logs())
	}
	if _, due, err := env.Store.NextCIEvent(env.ctx); err != nil || due {
		t.Errorf("the event is due = %v, %v; want it to wait", due, err)
	}
	makeCIEventsDue(t, env)
	wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, Head: head, Seq: 1})

	env.Engine.Platforms.Set(testInstance, plat)
	env.Engine.wakeCI()
	ciTurn(t, env.ctx, env.Engine)

	r := env.Run(id)
	if r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Errorf("run = %s with CI jobs %+v; want it put back to be published, with the failed job\n%s", r.State, r.CIJobs, env.Logs())
	}
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events left = %+v, want none", left)
	}
}

// A webhook that reports the same head again is a new change of its CI, so it gets
// all its tries, also when an older event has used most of them.
func TestANewCIEventGetsAllItsTries(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"the old one waits", "the old one is due"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			head := sha('a')
			env := refusedCIEnv(t, head)
			ciChanged(t, env.Engine, head)
			if n := failCIChecks(t, env, ciEventTries-1); n != ciEventTries-1 {
				t.Fatalf("given up after %d checks", n)
			}
			if when == "the old one is due" {
				makeCIEventsDue(t, env)
			}

			ciChanged(t, env.Engine, head)

			wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, Head: head, Seq: 2})
			if n := failCIChecks(t, env, 10*ciEventTries); n != ciEventTries {
				t.Errorf("%d checks of the new event, want %d\n%s", n, ciEventTries, env.Logs())
			}
		})
	}
}

// A repository that the dashboard switched on or off stays asked for when the
// term ends before its reconcile, or during it, and the next term is woken for
// it. [no database]
func TestReconcileSoonOutlivesTheTerm(t *testing.T) {
	t.Parallel()
	for name, end := range endings {
		for _, when := range []string{"before", "during"} {
			if name == "shutdown" && when == "during" {
				continue // the store answers without a database only after a lost lease
			}
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				e, _ := ciEngine()
				e.Store = &store.Store{} // answers only that the term ended
				ctx, term, cancel := testTerm(t)
				reconciled := false
				e.Now = func() time.Time { // the reconcile asks for the time first
					if when == "during" && !reconciled {
						e.ReconcileSoon(testInstance, "acme/gadgets") // asked for meanwhile
						end(term, cancel)
					}
					reconciled = true
					return ciNow
				}
				e.ReconcileSoon(testInstance, testProjectPath)
				<-e.reconcileCh()
				want := 1
				if when == "before" {
					end(term, cancel)
				} else {
					want = 2
				}

				e.reconcileAsked(ctx)

				if reconciled != (when == "during") {
					t.Fatalf("reconciled = %v, so the test proves nothing", reconciled)
				}
				if len(e.soonKeys) != want || e.soonKeys[keyOf(testInstance, testProjectPath)] == (RepoKey{}) {
					t.Errorf("asked for now: %v; want %d, acme/widgets among them", e.soonKeys, want)
				}
				e.wakeLeftReconcile()
				if len(e.reconcileCh()) != 1 {
					t.Error("the next term is not woken")
				}
			})
		}
	}
	e := &Engine{}
	e.wakeLeftReconcile()
	if len(e.reconcileCh()) != 0 {
		t.Error("woken with nothing asked for")
	}
}

// A repository was switched off before it ever had a project row, and the term
// ended before its reconcile. The next Run drops its scan, which the full
// reconcile does not.
func TestRunDoesTheReconcileOfTheLastTerm(t *testing.T) {
	t.Parallel()
	env := newScanEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	// Only RunScans would start it, so it stays queued until it is dropped.
	sc := queueScan(t, env, testInstance, "acme/gadgets", "alice")
	env.Engine.ReconcileSoon(testInstance, "acme/gadgets")
	<-env.Engine.reconcileCh() // the last term took the wake-up
	gone := func() bool {
		return !slices.ContainsFunc(allScans(t, env), func(s store.ReadinessScan) bool { return s.ID == sc.ID })
	}
	if err := env.Engine.Reconcile(env.ctx); err != nil {
		t.Fatal(err)
	}
	if gone() {
		t.Fatal("the full reconcile dropped the scan, so the test proves nothing")
	}

	ctx, cancel := context.WithCancel(env.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.Engine.Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	for deadline := time.Now().Add(30 * time.Second); !gone(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the scan is still there:\n%s", env.Logs())
		}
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
