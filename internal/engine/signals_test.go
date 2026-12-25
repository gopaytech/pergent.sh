package engine

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/gopaytech/pergent.sh/internal/readiness"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// signalEngine is an engine of the pod name with scans and graphs on, the
// clock now and no store.
func signalEngine(t *testing.T, name string, now *time.Time) *Engine {
	t.Helper()
	e := actorEngine(&fakeRunner{}, now, &strings.Builder{})
	e.Pod, e.Scans = name, true
	e.GraphDir, e.GraphImage, e.ScanImage = t.TempDir(), "graph", "scan"
	return e
}

// startTerm starts a term of e with a database that is gone. StartTerm logs
// that and goes on.
func startTerm(t *testing.T, e *Engine) {
	t.Helper()
	was := e.Store
	e.Store = closedStore(t)
	e.StartTerm(context.Background())
	e.Store = was
}

// asked says what waits for the loops of e, sorted.
func asked(e *Engine) []string {
	var out []string
	for what, n := range map[string]int{
		"wake engine": len(e.wakeCh()), "wake scans": len(e.scanWakeCh()), "wake security": len(e.securityWakeCh()),
		"wake ci": len(e.ciCh()), "wake reconcile": len(e.reconcileCh()), "wake recheck": len(e.recheckCh()),
		"wake settle": len(e.settleCh()),
	} {
		if n > 0 {
			out = append(out, what)
		}
	}
	if n := len(e.graphWantCh()); n > 0 {
		out = append(out, fmt.Sprintf("graphs %d", n))
	}
	e.soonMu.Lock()
	for _, k := range e.soonKeys {
		out = append(out, "reconcile "+k.Instance+" "+k.Project)
	}
	e.soonMu.Unlock()
	e.recheckMu.Lock()
	for _, k := range e.rechecks {
		out = append(out, "recheck "+k.Instance+" "+k.Project)
	}
	for instance := range e.recheckDefaults {
		out = append(out, "recheck defaults of "+instance)
	}
	if e.recheckAll {
		out = append(out, "recheck all")
	}
	e.recheckMu.Unlock()
	slices.Sort(out)
	return out
}

// wantAsked fails the test unless exactly want waits for the loops of e.
func wantAsked(t *testing.T, e *Engine, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := asked(e); !slices.Equal(got, want) {
		t.Errorf("pod %s: asked for %q, want %q", e.Pod, got, want)
	}
}

// frontAsks are the requests of Front, each with the method of Engine that does
// the same in this process.
var frontAsks = []struct {
	name   string
	front  func(*Front)
	engine func(*Engine)
}{
	{"Wake", (*Front).Wake, (*Engine).Wake},
	{"ReconcileSoon",
		func(f *Front) { f.ReconcileSoon(testInstance, testProjectPath) },
		func(e *Engine) { e.ReconcileSoon(testInstance, testProjectPath) }},
	{"RecheckReadiness",
		func(f *Front) { f.RecheckReadiness(testInstance, testProjectPath) },
		func(e *Engine) { e.RecheckReadiness(testInstance, testProjectPath) }},
	{"RecheckReadiness of the default list",
		func(f *Front) { f.RecheckReadiness("", "") },
		func(e *Engine) { e.RecheckReadiness("", "") }},
	{"RecheckAllReadiness", (*Front).RecheckAllReadiness, (*Engine).RecheckAllReadiness},
	{"WantGraph",
		func(f *Front) { f.WantGraph(testInstance, testProjectPath) },
		func(e *Engine) { e.WantGraph(testInstance, testProjectPath) }},
}

// someRepos are the repositories of a request about more than one.
var someRepos = []store.RepoRef{{Instance: testInstance, Project: testProjectPath},
	{Instance: testInstance, Project: "acme/gadgets"}, {Instance: "other", Project: "acme/tools"}}

// frontBatches are the requests of Front about many repositories.
var frontBatches = []struct {
	name   string
	front  func(*Front, []store.RepoRef)
	engine func(*Engine, []store.RepoRef)
}{
	{"ReconcileReposSoon", (*Front).ReconcileReposSoon, (*Engine).ReconcileReposSoon},
	{"RecheckRepos", (*Front).RecheckRepos, (*Engine).RecheckRepos},
}

// The leader acts for every repository, a follower remembers every one, and no
// repository means no request. [no database]
func TestFrontForManyRepositories(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, c := range frontBatches {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			direct := signalEngine(t, "direct", &now)
			c.engine(direct, someRepos)
			want := asked(direct)
			if len(want) != len(someRepos)+1 {
				t.Fatalf("the engine was asked for %q, want a wake-up and %d repositories", want, len(someRepos))
			}
			leader, follower := signalEngine(t, "a", &now), signalEngine(t, "b", &now)
			startTerm(t, leader)

			for _, e := range []*Engine{leader, follower} {
				c.front(NewFront(context.Background(), e), nil)
				wantAsked(t, e)
				c.front(NewFront(context.Background(), e), someRepos)
			}

			wantAsked(t, leader, want...)
			wantAsked(t, follower)
			startTerm(t, follower)
			wantAsked(t, follower, want...)
		})
	}
}

// hangingStore is a store whose database takes each statement with arguments and
// never answers it. statements is how many came.
func hangingStore(t *testing.T) (st *store.Store, statements *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	statements = &atomic.Int32{}
	serve := func(conn net.Conn) {
		defer conn.Close()
		server := pgproto3.NewBackend(conn, conn)
		if msg, err := server.ReceiveStartupMessage(); err != nil {
			return
		} else if _, ok := msg.(*pgproto3.StartupMessage); !ok {
			return // it asks to cancel a statement
		}
		server.Send(&pgproto3.AuthenticationOk{})
		server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		for server.Flush() == nil {
			msg, err := server.Receive()
			if err != nil {
				return
			}
			switch msg.(type) {
			case *pgproto3.Query: // a ping
				server.Send(&pgproto3.EmptyQueryResponse{})
				server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			case *pgproto3.Parse:
				statements.Add(1)
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	st, err = store.Open(context.Background(), "postgres://test@"+ln.Addr().String()+"/test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st, statements
}

// The server cuts an answer off after a minute, so a request about many
// repositories must not wait for each of them. The leader has acted by then, and
// a follower remembers. Not parallel: it changes a package variable. [no database]
func TestManySignalsShareOneLimit(t *testing.T) {
	old := tellTimeout
	tellTimeout = 200 * time.Millisecond
	t.Cleanup(func() { tellTimeout = old })
	now := time.Now()
	var repos []store.RepoRef
	for i := range 40 {
		repos = append(repos, store.RepoRef{Instance: testInstance, Project: fmt.Sprintf("acme/p%d", i)})
	}
	for _, c := range frontBatches {
		for _, leads := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, leads %v", c.name, leads), func(t *testing.T) {
				var logs strings.Builder
				e := signalEngine(t, "a", &now)
				if leads {
					startTerm(t, e)
				}
				e.Log = actorEngine(nil, &now, &logs).Log
				st, statements := hangingStore(t)
				e.Store = st

				began := time.Now()
				c.front(NewFront(context.Background(), e), repos)
				took := time.Since(began)

				if took < tellTimeout || took > 10*tellTimeout {
					t.Errorf("the request took %v, want about one limit of %v", took, tellTimeout)
				}
				if n := statements.Load(); n != 1 {
					t.Errorf("%d statements for %d repositories, want 1", n, len(repos))
				}
				if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
					t.Errorf("%d warnings, want 1:\n%s", n, &logs)
				}
				if !leads {
					startTerm(t, e)
				}
				if n := len(asked(e)); n != len(repos)+1 {
					t.Errorf("asked for %d things, want a wake-up and %d repositories", n, len(repos))
				}
			})
		}
	}
}

// A request on the pod that leads needs no signal. [no database]
func TestFrontActsAtOnceOnTheLeader(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, c := range frontAsks {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			direct := signalEngine(t, "direct", &now)
			c.engine(direct)
			want := asked(direct)
			if len(want) == 0 {
				t.Fatal("the engine was asked for nothing, so the test proves nothing")
			}
			e := signalEngine(t, "a", &now)
			startTerm(t, e)

			c.front(NewFront(context.Background(), e))

			wantAsked(t, e, want...)
		})
	}
}

// allSignals has one signal of each kind and loop, one that comes here only by
// mistake, and one of a later release.
var allSignals = []store.Signal{
	{Kind: store.SignalWake, Loop: store.LoopEngine},
	{Kind: store.SignalWake, Loop: store.LoopScans},
	{Kind: store.SignalWake, Loop: store.LoopSecurity},
	{Kind: store.SignalCI},
	{Kind: store.SignalReconcileSoon, Instance: testInstance, Project: testProjectPath},
	{Kind: store.SignalRecheck, Instance: testInstance, Project: testProjectPath},
	{Kind: store.SignalRecheck, All: true},
	{Kind: store.SignalWantGraph, Instance: testInstance, Project: testProjectPath},
	{Kind: store.SignalConfig},
	{Kind: "later_release"},
	{Kind: store.SignalWake, Loop: "later_release"},
}

// No loop of a follower would ever empty its queues. [no database]
func TestAFollowerQueuesNothing(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	front := NewFront(context.Background(), e)
	for range 300 {
		for _, sig := range allSignals {
			e.Hear(sig)
		}
		for _, c := range frontAsks {
			c.front(front)
		}
		e.WakeAll()
	}
	wantAsked(t, e)
}

// Each kind reaches its loop, and only that one. [no database]
func TestALeaderDoesWhatItHears(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repo := testInstance + " " + testProjectPath
	want := [][]string{
		{"wake engine"}, {"wake scans"}, {"wake security"}, {"wake ci"},
		{"wake reconcile", "reconcile " + repo},
		{"wake recheck", "recheck " + repo},
		{"wake recheck", "recheck all"},
		{"graphs 1"},
		nil, nil, nil,
	}
	for i, sig := range allSignals {
		e := signalEngine(t, "a", &now)
		startTerm(t, e)
		e.Hear(sig)
		wantAsked(t, e, want[i]...)
	}
}

// The leader did what it asked for before it sent the signal. [no database]
func TestALeaderSkipsItsOwnSignal(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for from, skipped := range map[string]bool{"a": true, "b": false, "": false} {
		e := signalEngine(t, "a", &now)
		startTerm(t, e)
		e.Hear(store.Signal{Kind: store.SignalReconcileSoon, Instance: testInstance, Project: testProjectPath, From: from})
		if skipped {
			wantAsked(t, e)
		} else {
			wantAsked(t, e, "wake reconcile", "reconcile "+testInstance+" "+testProjectPath)
		}
	}
}

// For some seconds no pod leads. What is asked for then is done by the next
// leader, also when it was asked on that pod itself and its own signal comes
// back. [no database]
func TestTheNextLeaderDoesWhatWasAskedInBetween(t *testing.T) {
	t.Parallel()
	heard := func(e *Engine) {
		for _, sig := range allSignals {
			e.Hear(sig)
		}
	}
	asks := map[string]func(*Engine){
		"heard": heard,
		"asked here": func(e *Engine) {
			front := NewFront(context.Background(), e)
			for _, c := range frontAsks {
				if c.name != "RecheckReadiness of the default list" {
					c.front(front)
				}
			}
		},
	}
	asks["both"] = func(e *Engine) {
		asks["asked here"](e)
		heard(e)
	}
	repo := testInstance + " " + testProjectPath
	for name, ask := range asks {
		for after, want := range map[time.Duration][]string{
			59 * time.Second: {"wake reconcile", "reconcile " + repo, "wake recheck", "recheck " + repo, "recheck all", "graphs 1"},
			61 * time.Second: nil,
		} {
			t.Run(fmt.Sprintf("%s, %s later", name, after), func(t *testing.T) {
				t.Parallel()
				now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
				e := signalEngine(t, "a", &now)
				ask(e)
				now = now.Add(after)
				startTerm(t, e)
				wantAsked(t, e, want...)
			})
		}
	}
}

// What a pod did in one term it does not do again in the next, and between two
// terms it is a follower. [no database]
func TestAPodBetweenTwoTerms(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	graph := store.Signal{Kind: store.SignalWantGraph, Instance: testInstance, Project: testProjectPath}
	e.Hear(graph)
	startTerm(t, e)
	wantAsked(t, e, "graphs 1")
	<-e.graphWantCh()

	e.EndTerm()
	startTerm(t, e)
	wantAsked(t, e)

	e.EndTerm()
	e.Hear(graph)
	e.WakeAll()
	wantAsked(t, e)
	startTerm(t, e)
	wantAsked(t, e, "graphs 1")
}

// Leads is true from the start of a term to its end. [no database]
func TestLeads(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	want := func(when string, leads bool) {
		t.Helper()
		if got := e.Leads(); got != leads {
			t.Errorf("%s: Leads = %v, want %v", when, got, leads)
		}
	}
	want("before a term", false)
	startTerm(t, e)
	want("in a term", true)
	e.EndTerm()
	want("after the term", false)
	startTerm(t, e)
	want("in the next term", true)
}

// A pod that never leads must not grow. The oldest requests go first.
// [no database]
func TestAFollowerRemembersOnlySoMuch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	const over = 5
	for i := range maxHeard + over {
		e.Hear(store.Signal{Kind: store.SignalReconcileSoon, Instance: testInstance, Project: fmt.Sprintf("acme/p%d", i)})
	}
	if n := len(e.heard); n != maxHeard {
		t.Errorf("remembers %d requests, want %d", n, maxHeard)
	}
	startTerm(t, e)
	if n := len(e.soonKeys); n != maxHeard {
		t.Errorf("asked for %d repositories, want %d", n, maxHeard)
	}
	for i, want := range map[int]bool{0: false, over - 1: false, over: true, maxHeard + over - 1: true} {
		if _, ok := e.soonKeys[keyOf(testInstance, fmt.Sprintf("acme/p%d", i))]; ok != want {
			t.Errorf("request %d is there: %v, want %v", i, ok, want)
		}
	}
}

// A request that comes just as a term begins or ends is either done or
// remembered. [no database]
func TestNoRequestIsLostWhenATermBeginsOrEnds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	e.Store = closedStore(t)
	front := NewFront(context.Background(), e)
	const askers, each = 4, 200
	var wg sync.WaitGroup
	for a := range askers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				project := fmt.Sprintf("acme/p%d-%d", a, i)
				if a%2 == 0 {
					front.ReconcileSoon(testInstance, project)
				} else {
					e.Hear(store.Signal{Kind: store.SignalReconcileSoon, Instance: testInstance, Project: project, From: "b"})
				}
			}
		}()
	}
	for range 50 {
		e.StartTerm(context.Background())
		e.WakeAll()
		e.EndTerm()
	}
	wg.Wait()
	e.StartTerm(context.Background())

	if n := len(e.soonKeys); n != askers*each {
		t.Errorf("%d requests are left, want %d", n, askers*each)
	}
}

// A signal that can't be sent costs a line in the log, with no name of a
// repository, and only one a minute. The leader still acts. [no database]
func TestASignalThatFails(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var logs strings.Builder
	e := signalEngine(t, "a", &now)
	e.Log = actorEngine(nil, &now, &logs).Log
	e.Store = closedStore(t)
	e.StartTerm(context.Background())
	logs.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	front := NewFront(ctx, e)

	front.ReconcileSoon(testInstance, testProjectPath)
	front.ReconcileSoon(testInstance, testProjectPath)

	wantAsked(t, e, "wake reconcile", "reconcile "+testInstance+" "+testProjectPath)
	got := logs.String()
	if n := strings.Count(got, "\n"); n != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "kind="+store.SignalReconcileSoon) {
		t.Errorf("want one warning with the kind, got:\n%s", got)
	}
	if strings.Contains(got, testProjectPath) {
		t.Errorf("the payload is in the log:\n%s", got)
	}
	if strings.Contains(got, context.Canceled.Error()) {
		t.Errorf("the signal was given up because the caller is gone:\n%s", got)
	}
}

// After a lost connection the leader looks at everything. [no database]
func TestWakeAll(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := signalEngine(t, "a", &now)
	startTerm(t, e)
	e.WakeAll()
	wantAsked(t, e, "wake engine", "wake scans", "wake security", "wake ci", "wake settle")
}

// hearing makes e hear the signals until the test ends. It returns once the
// listener is ready. The test ends only after the listener stopped: an open one
// would block the reset of the database. caughtUp waits until e heard every signal
// that was sent before the call.
func hearing(t *testing.T, env *testEnv, e *Engine) (caughtUp func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(env.ctx)
	ready, ended := make(chan struct{}), make(chan error, 1)
	done := make(chan struct{})
	mark := store.Signal{Kind: "test_mark", From: e.Pod}
	marks := make(chan struct{}, 16)
	go func() {
		defer close(done)
		ended <- env.Store.Listen(ctx, func() { close(ready) }, func(sig store.Signal) {
			e.Hear(sig)
			if sig == mark {
				marks <- struct{}{}
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("Listen ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen was not ready in time")
	}
	return func() {
		t.Helper()
		// Signals come in the order they were sent.
		if err := env.Store.Notify(env.ctx, mark); err != nil {
			t.Fatal(err)
		}
		select {
		case <-marks:
		case <-time.After(5 * time.Second):
			t.Fatalf("pod %s did not hear the signals within 5 s", e.Pod)
		}
	}
}

// signalPods makes the engine of env pod a, and a second one pod b, which
// leads. Both hear the signals.
func signalPods(t *testing.T, env *testEnv) (a, b *Engine, heardA, heardB func()) {
	t.Helper()
	a = env.Engine
	b = env.newEngine(a.Config, a.Launcher)
	a.Pod, b.Pod = "a", "b"
	for _, e := range []*Engine{a, b} {
		e.Scans, e.ScanImage = true, testScanImage
		e.GraphDir, e.GraphImage = t.TempDir(), "graph"
	}
	ctx, _ := env.lead(t)
	b.StartTerm(ctx)
	return a, b, hearing(t, env, a), hearing(t, env, b)
}

// The dashboard and the webhooks can be on any pod.
func TestFrontOfAFollowerWakesTheLeader(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, b, heardA, heardB := signalPods(t, env)
	front := NewFront(env.ctx, a)
	now := env.Now()
	direct := signalEngine(t, "direct", &now)
	for _, c := range frontAsks {
		c.front(front)
		c.engine(direct)

		heardB()
		wantAsked(t, b, asked(direct)...)
	}
	for _, c := range frontBatches {
		c.front(front, someRepos)
		c.engine(direct, someRepos)

		heardB()
		wantAsked(t, b, asked(direct)...)
	}
	heardA()
	wantAsked(t, a)
}

// A pod that lost the lease can think for some seconds that it leads. The
// requests it gets then must still reach the real leader.
func TestFrontOfAnOldLeaderReachesTheNewOne(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, b, _, heardB := signalPods(t, env)
	startTerm(t, a)

	NewFront(env.ctx, a).ReconcileSoon(testInstance, testProjectPath)

	heardB()
	for _, e := range []*Engine{a, b} {
		wantAsked(t, e, "wake reconcile", "reconcile "+testInstance+" "+testProjectPath)
	}
}

// The Jobs post to any pod, and a person starts or cancels a scan on any pod.
// Each of these can make room for the next scan or queue one.
func TestAResultOnAFollowerWakesTheLeader(t *testing.T) {
	t.Parallel()
	// Each case prepares its scan and returns the request.
	for name, c := range map[string]struct {
		wake    string
		prepare func(t *testing.T, env *testEnv) func() error
	}{
		"RequestScan": {"wake scans", func(_ *testing.T, env *testEnv) func() error {
			return func() error {
				_, err := env.Engine.RequestScan(env.ctx, testInstance, testProjectPath, "alice")
				return err
			}
		}},
		"CompleteScan": {"wake scans", func(t *testing.T, env *testEnv) func() error {
			id, token := launchedScan(t, env)
			return func() error {
				out, err := env.Engine.CompleteScan(env.ctx, id, token, body(t, cleanResult(sha('c'))))
				if err == nil && out != readiness.ScanStored {
					err = fmt.Errorf("outcome %v", out)
				}
				return err
			}
		}},
		"ScanTooLarge": {"wake scans", func(t *testing.T, env *testEnv) func() error {
			id, token := launchedScan(t, env)
			return func() error { return env.Engine.ScanTooLarge(env.ctx, id, token) }
		}},
		"RequestSecurityScan": {"wake security", func(_ *testing.T, env *testEnv) func() error {
			return func() error {
				_, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath))
				return err
			}
		}},
		"CompleteSecurityScan": {"wake security", func(t *testing.T, env *testEnv) func() error {
			sc, token := secRunning(t, env)
			return func() error {
				out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), nil))
				if err == nil && out != security.Stored {
					err = fmt.Errorf("outcome %v", out)
				}
				return err
			}
		}},
		"SecurityTooLarge": {"wake security", func(t *testing.T, env *testEnv) func() error {
			sc, token := secRunning(t, env)
			return func() error { return env.Engine.SecurityTooLarge(env.ctx, sc.ID, token) }
		}},
		// Only the leader ends the scan of an actor, so the request wakes it.
		"CancelSecurityScan": {"wake security", func(t *testing.T, env *testEnv) func() error {
			substrateOn(t, env)
			sc := secQueue(t, env, testProjectPath, testProjectID, 0)
			secLaunch(env)
			return func() error {
				got, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID)
				if err == nil && got.State != store.SecurityRunning {
					err = fmt.Errorf("the scan is %s", got.State)
				}
				return err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newScanEnv(t)
			secOn(env)
			a, b, heardA, heardB := signalPods(t, env)
			request := c.prepare(t, env)
			wantAsked(t, b)

			if err := request(); err != nil {
				t.Fatalf("%v\n%s", err, env.Logs())
			}

			heardB()
			wantAsked(t, b, c.wake)
			heardA()
			wantAsked(t, a)
		})
	}
}

// launchedScan starts a readiness scan of acme/widgets and returns its id and
// token.
func launchedScan(t *testing.T, env *testEnv) (id, token string) {
	t.Helper()
	sc := queueScan(t, env, testInstance, testProjectPath, "alice")
	env.Engine.launchScans(env.ctx)
	return sc.ID, scanToken(t, env, sc.ID)
}
