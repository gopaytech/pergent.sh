package engine

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// StartTerm puts back a run stranded between claim and dispatch by an earlier
// stop. Run then dispatches it, and returns once its context is done.
func TestRunRecoversStrandedRunAndStops(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	head := sha('a')
	id := env.Enqueue(1, head)
	if _, err := env.Store.ClaimQueued(env.ctx, 10, env.Now()); err != nil {
		t.Fatal(err)
	}
	env.GitLab.SetMR(openMR(1, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
	// The clock runs ahead of the database's now(), which the recovered run is
	// due at.
	env.SetNow(env.Now().Add(time.Minute))

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	env.Engine.StartTerm(ctx)
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for env.Job(id) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the stranded run was not dispatched; run = %+v\n%s", env.Run(id), env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}

// Run reconciles once at start, from its own goroutine.
func TestRunReconcilesAtStart(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for len(env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("Run didn't reconcile at start:\n%s", env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if p, _ := project(t, env, testProjectID); p.HookID != newHookID {
		t.Errorf("hook id = %d, want %d", p.HookID, newHookID)
	}
}

// Run sweeps the approvals once at start, so a push missed while pergent.sh
// was down withdraws the approval without waiting for the watch tick.
func TestRunSweepsApprovalsAtStart(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	approved(t, env, 1, sha('a'))
	env.GitLab.SetMR(openMR(1, sha('c')))
	env.GitLab.Reply(http.MethodPost, unapprovePath(1), http.StatusCreated, `{}`)

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for len(env.GitLab.Requests(http.MethodPost, unapprovePath(1))) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("Run didn't sweep the approvals at start:\n%s", env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// Run sweeps the fates once at start: a merge missed while pergent.sh was
// down is asked for without waiting for the hourly tick.
func TestRunSweepsFatesAtStart(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.reviewOf(t, 1, sha('a'), fateFinding(fpFirst, "blocking", 12))
	serveChange(env, 1, sha('a'), "merged", 55)
	env.GitLab.Reply(http.MethodGet, userPath(55), http.StatusOK, map[string]any{"bot": false})

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for !fateJobOf(t, env, 1).Found {
		if time.Now().After(deadline) {
			t.Fatalf("Run didn't sweep the fates at start:\n%s", env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// runFor runs the engine for d, then stops it.
func runFor(t *testing.T, env *testEnv, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(env.ctx)
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()
	time.Sleep(d)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}

// setIntervals shortens Run's loop intervals for one test.
func setIntervals(t *testing.T, watch, sweep time.Duration) {
	t.Helper()
	oldWatch, oldSweep := watchInterval, sweepInterval
	watchInterval, sweepInterval = watch, sweep
	t.Cleanup(func() { watchInterval, sweepInterval = oldWatch, oldSweep })
}

// The approval sweep reads every approved MR, so it runs on its own interval
// (5 minutes) and not on the 15 s watch tick: about 20 approved PRs would
// otherwise use up GitHub's rate limit.
func TestRunSweepsOnItsOwnInterval(t *testing.T) {
	if sweepInterval != 5*time.Minute {
		t.Errorf("sweepInterval = %v, want 5m", sweepInterval)
	}

	t.Run("not on the watch tick", func(t *testing.T) {
		env := newTestEnv(t)
		approved(t, env, 1, sha('a'))
		env.GitLab.SetMR(openMR(1, sha('a')))
		setIntervals(t, 10*time.Millisecond, time.Hour)

		runFor(t, env, 300*time.Millisecond)

		// The one at startup only.
		if n := len(env.GitLab.Requests(http.MethodGet, mrPath(1))); n != 1 {
			t.Errorf("swept %d times in ~30 watch ticks, want 1 (at startup)", n)
		}
	})

	t.Run("on its own ticker", func(t *testing.T) {
		env := newTestEnv(t)
		approved(t, env, 1, sha('a'))
		env.GitLab.SetMR(openMR(1, sha('a')))
		setIntervals(t, time.Hour, 20*time.Millisecond)

		runFor(t, env, 300*time.Millisecond)

		if n := len(env.GitLab.Requests(http.MethodGet, mrPath(1))); n < 3 {
			t.Errorf("swept %d times in ~15 sweep intervals, want several", n)
		}
	})
}

// ReconcileSoon never blocks, however often it is called with no loop
// draining it.
func TestReconcileSoonNeverBlocks(t *testing.T) {
	e := &Engine{}
	done := make(chan struct{})
	go func() {
		for range 100 {
			e.ReconcileSoon(testInstance, testProjectPath)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ReconcileSoon blocked")
	}
}

// ReconcileSoon makes the running loop reconcile on its next select, long
// before the hourly tick: a repository switched on in the dashboard gets its
// webhook within seconds.
func TestRunReconcilesSoonOnRequest(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, 9, "acme/gadgets")

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s:\n%s", what, env.Logs())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// The startup reconcile has stored acme/widgets: it is done with the
	// list of repositories.
	waitFor("Run didn't reconcile at start", func() bool {
		p, ok := project(t, env, testProjectID)
		return ok && p.HookID == newHookID
	})

	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	time.Sleep(100 * time.Millisecond)
	if n := len(env.GitLab.Requests(http.MethodPost, "/projects/9/hooks")); n != 0 {
		t.Fatalf("acme/gadgets got a webhook before ReconcileSoon")
	}
	widgets := len(env.GitLab.Requests(http.MethodGet, "/projects/acme%2Fwidgets"))
	env.Engine.ReconcileSoon(testInstance, "acme/gadgets")
	waitFor("ReconcileSoon didn't reconcile acme/gadgets", func() bool {
		return len(env.GitLab.Requests(http.MethodPost, "/projects/9/hooks")) > 0
	})
	cancel()
	<-done
	// Only the repository asked for: acme/widgets isn't looked at again.
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/acme%2Fwidgets")); n != widgets {
		t.Errorf("acme/widgets was read %d more times by a reconcile of acme/gadgets", n-widgets)
	}
}

// ReconcileSoon requests are coalesced: one reconciles at once, those that
// follow within the gap (10 s) make one more reconcile when it ends, so
// rapid on/off toggles in the dashboard reconcile once, not once each.
func TestReconcileSoonIsDebounced(t *testing.T) {
	if reconcileSoonGap != 10*time.Second {
		t.Errorf("reconcileSoonGap = %v, want 10s", reconcileSoonGap)
	}
	old := reconcileSoonGap
	reconcileSoonGap = 600 * time.Millisecond
	t.Cleanup(func() { reconcileSoonGap = old })

	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	passes := func() int { return len(env.GitLab.Requests(http.MethodGet, "/projects/acme%2Fwidgets")) }

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s (passes %d):\n%s", what, passes(), env.Logs())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("no startup reconcile", func() bool { return passes() == 1 })

	// The first request reconciles at once.
	env.Engine.ReconcileSoon(testInstance, testProjectPath)
	waitFor("ReconcileSoon didn't reconcile", func() bool { return passes() == 2 })

	// Rapid toggles within the gap: one more reconcile, after the gap.
	for range 10 {
		env.Engine.ReconcileSoon(testInstance, "ACME/Widgets")
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if n := passes(); n != 2 {
		t.Errorf("reconciled %d times within the gap, want 2", n)
	}
	waitFor("the coalesced request never reconciled", func() bool { return passes() == 3 })
	time.Sleep(time.Second)
	if n := passes(); n != 3 {
		t.Errorf("reconciled %d times, want 3: the toggles must make one reconcile", n)
	}
	cancel()
	<-done
}

// untilReconcile decides whether a new term skips the full reconcile (above 0)
// and when the next one comes. [no database]
func TestUntilReconcile(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		last, now time.Time
		want      time.Duration
	}{
		"none yet":                  {time.Time{}, last, 0},
		"just now":                  {last, last, time.Hour},
		"10 minutes ago":            {last, last.Add(10 * time.Minute), 50 * time.Minute},
		"almost an hour ago":        {last, last.Add(time.Hour - time.Second), time.Second},
		"an hour ago":               {last, last.Add(time.Hour), 0},
		"days ago":                  {last, last.Add(72 * time.Hour), 0},
		"the clock went back":       {last, last.Add(-time.Second), 0},
		"the clock went back a lot": {last, last.Add(-72 * time.Hour), 0},
	} {
		if got := untilReconcile(tc.last, tc.now); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A full reconcile that did not come to every repository leaves the time of the
// one before. [no database]
func TestAReconcileThatWasCutOffDoesNotCount(t *testing.T) {
	t.Parallel()
	e, _ := ciEngine()
	e.Store = &store.Store{} // answers only that the term ended
	before := ciNow.Add(-2 * time.Hour)
	e.reconciledAt = before
	ctx, term, _ := testTerm(t)
	term.End()

	if err := e.Reconcile(ctx); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("Reconcile = %v, want ErrNotLeader", err)
	}

	if !e.reconciledAt.Equal(before) {
		t.Errorf("the last full reconcile is now at %v, want %v", e.reconciledAt, before)
	}
}

// projectLookup is the first request of a reconcile of acme/widgets. Nothing
// else in these tests sends it.
const projectLookup = "/projects/acme%2Fwidgets"

// runTerm leads for one term, as production does, until ok.
func runTerm(t *testing.T, env *testEnv, what string, ok func() bool) {
	t.Helper()
	tctx, term := env.lead(t)
	ctx, cancel := context.WithCancel(tctx)
	env.Engine.StartTerm(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.Engine.Run(ctx)
	}()
	defer func() {
		term.End()
		cancel()
		<-done
		env.Engine.EndTerm()
		if err := env.Store.ReleaseLease(env.ctx, term.Holder(), term.Generation()); err != nil {
			t.Errorf("ReleaseLease: %v", err)
		}
	}()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s:\n%s", what, env.Logs())
		}
	}
}

// queueReview queues a review that the next pass can start.
func queueReview(env *testEnv, iid int64, head string) string {
	env.GitLab.SetMR(openMR(iid, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
	id := env.Enqueue(iid, head)
	// The run is due at the time of the database.
	env.SetNow(env.Now().Add(time.Minute))
	return id
}

// A process that lost the lease and leads again starts the reviews at once. A
// GitLab that is slow with the repositories does not hold them up.
func TestASecondTermDoesNotWaitForTheReconcile(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	first := queueReview(env, 1, sha('a'))
	runTerm(t, env, "the first term started no review", func() bool { return env.Job(first) != nil })
	if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 1 {
		t.Fatalf("%d lookups of the project in the first term, want 1", n)
	}
	env.GitLab.Handle(http.MethodGet, projectLookup, func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // no answer
	})
	second := queueReview(env, 2, sha('c'))

	runTerm(t, env, "the second term started no review", func() bool { return env.Job(second) != nil })

	if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 1 {
		t.Errorf("%d lookups of the project, want only the one of the first term", n)
	}
}

// The term ended in the middle of the reconcile, so the next term does it again.
func TestTheNextTermDoesAReconcileThatWasCutOff(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	ctx, term := env.lead(t)
	env.GitLab.Handle(http.MethodGet, projectLookup, func(_ http.ResponseWriter, r *http.Request) {
		term.End()
		<-r.Context().Done()
	})
	if err := env.Engine.Reconcile(ctx); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("Reconcile = %v, want ErrNotLeader", err)
	}
	if err := env.Store.ReleaseLease(env.ctx, term.Holder(), term.Generation()); err != nil {
		t.Fatal(err)
	}
	serveProject(env, testProjectID, testProjectPath)

	runTerm(t, env, "the next term did not reconcile", func() bool {
		return len(env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")) > 0
	})
}

// A term that skips the reconcile does it when the hour since the last one is
// over, not an hour after its own start.
func TestATermReconcilesAtTheRestOfTheHour(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	reconcile(t, env)
	head := sha('a')
	queueReview(env, 1, head) // moves the clock by a minute
	env.SetNow(env.Now().Add(reconcileInterval - time.Minute - 200*time.Millisecond))

	runTerm(t, env, "no reconcile at the end of the hour", func() bool {
		return len(env.GitLab.Requests(http.MethodGet, projectLookup)) > 1
	})

	// The first pass comes before any tick of the loop.
	started, lookup := -1, -1
	for i, r := range env.GitLab.Requests("", "") {
		switch {
		case r.Method == http.MethodPost && r.Path == statusPath(head) && started < 0:
			started = i
		case r.Method == http.MethodGet && r.Path == projectLookup:
			lookup = i
		}
	}
	if started < 0 || lookup < started {
		t.Errorf("review started at request %d, reconcile at %d; want the review first", started, lookup)
	}
}
