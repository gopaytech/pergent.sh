package engine

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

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

	// Wait for the saved hook id, not only for the hook request: the engine
	// saves the id after GitLab answers, so stopping it at the request can
	// stop it before the save.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if p, _ := project(t, env, testProjectID); p.HookID == newHookID {
			break
		}
		if time.Now().After(deadline) {
			p, _ := project(t, env, testProjectID)
			t.Fatalf("Run didn't reconcile at start: hook id = %d, want %d\n%s", p.HookID, newHookID, env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if len(env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")) == 0 {
		t.Error("Run didn't create the hook")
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
	for name, tc := range map[string]struct {
		ago  time.Duration
		ok   bool
		want time.Duration
	}{
		// Also when the clock of Postgres went back (TestReconciledAgo).
		"none that counts":   {0, false, 0},
		"just now":           {0, true, time.Hour},
		"10 minutes ago":     {10 * time.Minute, true, 50 * time.Minute},
		"almost an hour ago": {time.Hour - time.Second, true, time.Second},
		"an hour ago":        {time.Hour, true, 0},
		"days ago":           {72 * time.Hour, true, 0},
	} {
		if got := untilReconcile(tc.ago, tc.ok); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A full reconcile that did not come to every repository does not try to store
// its time. [no database]
func TestAReconcileThatWasCutOffDoesNotCount(t *testing.T) {
	t.Parallel()
	e, logs := ciEngine()
	e.Store = &store.Store{} // answers only that the term ended
	ctx, term, _ := testTerm(t)
	term.End()

	if err := e.Reconcile(ctx); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("Reconcile = %v, want ErrNotLeader", err)
	}

	// The store refuses the write after the term, and that would be in the log.
	if strings.Contains(logs.String(), "couldn't store the time of the full reconcile") {
		t.Errorf("the engine tried to store the time:\n%s", logs)
	}
}

// projectLookup is the first request of a reconcile of acme/widgets. Nothing
// else in these tests sends it.
const projectLookup = "/projects/acme%2Fwidgets"

// runTerm leads for one term, as production does, until ok.
func runTerm(t *testing.T, env *testEnv, what string, ok func() bool) {
	t.Helper()
	runTermWithin(t, env, 30*time.Second, what, ok)
}

// runTermWithin is runTerm for an ok that can take up to limit.
func runTermWithin(t *testing.T, env *testEnv, limit time.Duration, what string, ok func() bool) {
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
	for deadline := time.Now().Add(limit); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s:\n%s", what, env.Logs())
		}
	}
}

// firstPost is the place of the first POST to path among all requests, or -1.
func firstPost(env *testEnv, path string) int {
	return slices.IndexFunc(env.GitLab.Requests("", ""), func(r gitlabRequest) bool {
		return r.Method == http.MethodPost && r.Path == path
	})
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
// GitLab that is slow with the repositories does not hold them up. Right after
// that it withdraws the approval of a commit whose next push it never heard of.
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
	approved(t, env, 3, sha('e'))
	env.GitLab.SetMR(openMR(3, sha('f')))
	env.GitLab.Reply(http.MethodPost, unapprovePath(3), http.StatusCreated, `{}`)
	head := sha('c')
	second := queueReview(env, 2, head)

	runTerm(t, env, "the second term started no review or withdrew no approval", func() bool {
		return env.Job(second) != nil && len(env.GitLab.Requests(http.MethodPost, unapprovePath(3))) > 0
	})

	started, withdrew := firstPost(env, statusPath(head)), firstPost(env, unapprovePath(3))
	if started < 0 || withdrew < started {
		t.Errorf("review started at request %d, approval withdrawn at %d; want the review first", started, withdrew)
	}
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
	queueReview(env, 1, head)
	// The term must start within this time, also on a machine that runs many
	// database tests at once.
	const rest = 20 * time.Second
	reconciledBefore(t, env, reconcileInterval-rest)

	runTermWithin(t, env, rest+30*time.Second, "no reconcile at the end of the hour", func() bool {
		return len(env.GitLab.Requests(http.MethodGet, projectLookup)) > 1
	})

	// The first pass comes before any tick of the loop.
	started, lookup := firstPost(env, statusPath(head)), -1
	for i, r := range env.GitLab.Requests("", "") {
		if r.Method == http.MethodGet && r.Path == projectLookup {
			lookup = i
		}
	}
	if started < 0 || lookup < started {
		t.Errorf("review started at request %d, reconcile at %d; want the review first", started, lookup)
	}
}

// reconciledBefore moves the time of the last full reconcile to ago before now.
func reconciledBefore(t *testing.T, env *testEnv, ago time.Duration) {
	t.Helper()
	fateDB(t, env, func(conn *pgx.Conn) {
		tag, err := conn.Exec(env.ctx, `UPDATE last_reconcile
			SET finished_at = clock_timestamp() - $1::float8 * interval '1 second'`, ago.Seconds())
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the last reconcile: %v, %d rows", err, tag.RowsAffected())
		}
	})
}

// databaseNow is the clock of the database, as main reads it for Started.
func databaseNow(t *testing.T, env *testEnv) time.Time {
	t.Helper()
	now, err := env.Store.Now(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// Pod a reconciled a moment ago and lost the lease. Pod b, which ran all the
// time, leads for the first time and starts the reviews at once.
func TestATermSkipsTheReconcileOfAnotherPod(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	a, b := env.Engine, env.newEngine(env.Engine.Config, env.Engine.Launcher)
	a.Setup, b.Setup = "setup", "setup"
	a.Started = databaseNow(t, env)
	b.Started = a.Started
	reconcile(t, env)
	if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 1 {
		t.Fatalf("%d lookups of the project by a, want 1", n)
	}
	id := queueReview(env, 1, sha('a'))

	env.Engine = b
	runTerm(t, env, "b started no review", func() bool { return env.Job(id) != nil })

	if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 1 {
		t.Errorf("%d lookups of the project, want only the one of a", n)
	}
}

// The reconcile of pod a does not count for a pod with another config file or
// image, or for one that started after it: its environment can be new.
func TestATermReconcilesAfterAnotherSetup(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, env *testEnv, b *Engine){
		"another setup": func(_ *testing.T, _ *testEnv, b *Engine) { b.Setup = "another setup" },
		"a later start": func(t *testing.T, env *testEnv, b *Engine) { b.Started = databaseNow(t, env) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			serveProject(env, testProjectID, testProjectPath)
			a, b := env.Engine, env.newEngine(env.Engine.Config, env.Engine.Launcher)
			a.Setup, b.Setup = "setup", "setup"
			a.Started = databaseNow(t, env)
			b.Started = a.Started
			reconcile(t, env)
			if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 1 {
				t.Fatalf("%d lookups of the project by a, want 1", n)
			}
			change(t, env, b)

			env.Engine = b
			runTerm(t, env, "b did not reconcile", func() bool {
				return len(env.GitLab.Requests(http.MethodGet, projectLookup)) > 1
			})
		})
	}
}

// closedStore is a store whose database is gone: each statement fails at once. It
// opens on a server that only says hello.
func closedStore(t *testing.T) *store.Store {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		server := pgproto3.NewBackend(conn, conn)
		if _, err := server.ReceiveStartupMessage(); err != nil {
			return
		}
		server.Send(&pgproto3.AuthenticationOk{})
		server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		for server.Flush() == nil {
			if _, err := server.Receive(); err != nil {
				return
			}
			server.Send(&pgproto3.EmptyQueryResponse{})
			server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		}
	}()
	st, err := store.Open(context.Background(), "postgres://test@"+ln.Addr().String()+"/test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	return st
}

// The database is gone while the term goes on. A repository that was switched on
// or off stays asked for, and the loop tries it again, but only after the gap.
// Not parallel: it changes a package variable. [no database]
func TestReconcileSoonOutlivesAnOutage(t *testing.T) {
	old := reconcileSoonGap
	reconcileSoonGap = 100 * time.Millisecond
	t.Cleanup(func() { reconcileSoonGap = old })
	e, _ := ciEngine()
	logs := &lockedWriter{}
	e.Log = slog.New(slog.NewTextHandler(logs, nil))
	e.Store = closedStore(t)
	ctx, term, cancel := testTerm(t)
	e.ReconcileSoon(testInstance, testProjectPath)

	began := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
	tries := func() int { return strings.Count(logs.String(), `msg="reconcile failed"`) }
	for deadline := time.Now().Add(30 * time.Second); tries() < 5 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(3 * reconcileSoonGap)
	cancel()
	<-done
	took := time.Since(began)

	// Each try logs two lines: the failure, and the sum of the failures. The full
	// reconcile at the start of the term logs one: its sum has another message.
	n := tries()
	if n < 5 {
		t.Errorf("%d lines about a failed reconcile; want more tries\n%s", n, logs.String())
	}
	if most := 2*(int(took/reconcileSoonGap)+1) + 1; n > most {
		t.Errorf("%d lines about a failed reconcile in %v, want at most %d: the loop does not wait for the gap", n, took, most)
	}
	if e.soonKeys[keyOf(testInstance, testProjectPath)] == (RepoKey{}) {
		t.Error("the repository is not asked for any more")
	}
	if term.Err() != nil {
		t.Error("the term ended, so the test proves nothing")
	}
}
