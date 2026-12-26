package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/dashboard"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
	"github.com/gopaytech/pergent.sh/internal/server"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// debugLog is a logger that keeps every level, and what it wrote.
func debugLog() (*slog.Logger, *lockedLog) {
	out := &lockedLog{}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})), out
}

// wantLines checks how many lines of level the log has.
func wantLines(t *testing.T, logs *lockedLog, level string, want int) {
	t.Helper()
	if n := strings.Count(logs.String(), "level="+level); n != want {
		t.Errorf("%d %s lines, want %d:\n%s", n, level, want, logs)
	}
}

// startPodSync runs p until the test ends or stop is called. stop returns when
// run has.
func startPodSync(t *testing.T, p *podSync) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		waitFor(t, done, "podSync.run returns after its context ended")
	})
	t.Cleanup(stop)
	return stop
}

// listenTo is a listen that hears what the test sends on signals. It never calls
// ready. When a send is taken, the signal before it was dealt with.
func listenTo(signals <-chan store.Signal) func(context.Context, func(), func(store.Signal)) error {
	return func(ctx context.Context, _ func(), hear func(store.Signal)) error {
		for {
			select {
			case sig := <-signals:
				hear(sig)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// listenNever is a listen that hears nothing and never fails.
func listenNever(ctx context.Context, _ func(), _ func(store.Signal)) error {
	<-ctx.Done()
	return ctx.Err()
}

// connectNothing is a connect with nothing to do.
func connectNothing(context.Context) {}

func send(t *testing.T, signals chan<- store.Signal, sig store.Signal) {
	t.Helper()
	select {
	case signals <- sig:
	case <-time.After(waitLong):
		t.Fatalf("nobody listens for %+v", sig)
	}
}

func TestPodSyncReloadsOnConfigAndRoutesTheRest(t *testing.T) {
	signals := make(chan store.Signal)
	heard, reloads := make(chan store.Signal, 16), make(chan struct{}, 16)
	log, _ := debugLog()
	startPodSync(t, &podSync{
		listen: listenTo(signals), hear: func(sig store.Signal) { heard <- sig }, wakeAll: func() {},
		reload: func(context.Context) { reloads <- struct{}{} }, connect: connectNothing,
		every: time.Hour, retry: time.Hour, log: log,
	})

	for _, want := range []store.Signal{
		{Kind: store.SignalWake, Loop: store.LoopEngine},
		{Kind: store.SignalCI},
		{Kind: store.SignalReconcileSoon, Instance: "main", Project: "acme/widgets"},
		{Kind: "later_release"},
	} {
		send(t, signals, want)
		select {
		case got := <-heard:
			if got != want {
				t.Errorf("heard %+v, want %+v", got, want)
			}
		case <-time.After(waitLong):
			t.Fatalf("%+v was not passed on", want)
		}
	}
	select {
	case <-reloads:
		t.Error("a signal that is not config made a reload")
	case <-time.After(waitShort):
	}

	send(t, signals, store.Signal{Kind: store.SignalConfig})
	waitFor(t, reloads, "a config signal makes a reload")
	select {
	case <-reloads:
		t.Error("one config signal made two reloads")
	case got := <-heard:
		t.Errorf("%+v was passed on", got)
	case <-time.After(waitShort):
	}
}

func TestPodSyncMergesReloads(t *testing.T) {
	signals := make(chan store.Signal)
	heard := make(chan struct{}, 16)
	started, release := make(chan struct{}, 200), make(chan struct{})
	log, _ := debugLog()
	startPodSync(t, &podSync{
		listen: listenTo(signals), hear: func(store.Signal) { heard <- struct{}{} }, wakeAll: func() {},
		reload: func(ctx context.Context) {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
		connect: connectNothing, every: time.Hour, retry: time.Hour, log: log,
	})

	send(t, signals, store.Signal{Kind: store.SignalConfig})
	waitFor(t, started, "the first reload starts")
	for range 100 {
		send(t, signals, store.Signal{Kind: store.SignalConfig})
	}
	// The reload still runs, and it holds up no wake-up.
	send(t, signals, store.Signal{Kind: store.SignalWake, Loop: store.LoopEngine})
	waitFor(t, heard, "a wake-up is heard while a reload runs")

	release <- struct{}{}
	waitFor(t, started, "one more reload follows")
	release <- struct{}{}
	select {
	case <-started:
		t.Error("100 signals during one reload made more than one reload after it")
	case <-time.After(waitShort):
	}
}

// An instance that hangs holds up its own connect, and no reload. What was asked
// for meanwhile is one more connect.
func TestAHangingConnectHoldsUpNoReload(t *testing.T) {
	signals := make(chan store.Signal)
	reloads, connects, release := make(chan struct{}, 16), make(chan struct{}, 16), make(chan struct{})
	var started, running atomic.Int32
	log, _ := debugLog()
	startPodSync(t, &podSync{
		listen: listenTo(signals), hear: func(store.Signal) {}, wakeAll: func() {},
		reload: func(ctx context.Context) {
			n := started.Add(1)
			reloads <- struct{}{}
			if n == 4 {
				// While this one runs, those before it have asked for their
				// connect, and no other request comes.
				<-ctx.Done()
			}
		},
		connect: func(ctx context.Context) {
			if running.Add(1) > 1 {
				t.Error("two connects at the same time")
			}
			defer running.Add(-1)
			connects <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
		every: time.Hour, retry: time.Hour, log: log,
	})

	send(t, signals, store.Signal{Kind: store.SignalConfig})
	waitFor(t, reloads, "the first reload")
	waitFor(t, connects, "the first connect starts")
	for range 3 {
		send(t, signals, store.Signal{Kind: store.SignalConfig})
		waitFor(t, reloads, "a reload while a connect hangs")
	}
	select {
	case <-connects:
		t.Error("a connect started while another one ran")
	case <-time.After(waitShort):
	}

	for _, want := range []bool{true, false} {
		select {
		case release <- struct{}{}:
		case <-time.After(waitLong):
			t.Fatal("no connect waits for its release")
		}
		if want {
			waitFor(t, connects, "one more connect follows")
			continue
		}
		select {
		case <-connects:
			t.Error("the reloads during one connect made more than one connect after it")
		case <-time.After(waitShort):
		}
	}
}

// A connect needs what the reload read, so it starts after the end of the reload
// that asked for it, also when a step of that reload failed.
func TestConnectComesAfterAReload(t *testing.T) {
	signals := make(chan store.Signal)
	reloading, release, seen := make(chan struct{}, 16), make(chan struct{}), make(chan int32, 16)
	var ended atomic.Int32
	log, _ := debugLog()
	r := &reloader{log: log, redact: func(s string) string { return s }, steps: []reloadStep{
		{what: "fail", limit: time.Hour, do: func(context.Context) error { return errors.New("away") }},
		{what: "wait", limit: time.Hour, do: func(ctx context.Context) error {
			reloading <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		}},
	}}
	startPodSync(t, &podSync{
		listen: listenTo(signals), hear: func(store.Signal) {}, wakeAll: func() {},
		reload:  func(ctx context.Context) { r.run(ctx); ended.Add(1) },
		connect: func(context.Context) { seen <- ended.Load() },
		every:   time.Hour, retry: time.Hour, log: log,
	})

	for want := int32(1); want <= 3; want++ {
		send(t, signals, store.Signal{Kind: store.SignalConfig})
		waitFor(t, reloading, "a config signal makes a reload")
		select {
		case <-seen:
			t.Error("a connect started before the end of the reload")
		case <-time.After(waitShort):
		}
		release <- struct{}{}
		select {
		case got := <-seen:
			if got != want {
				t.Errorf("connect %d came after %d reloads", want, got)
			}
		case <-time.After(waitLong):
			t.Fatal("no connect after the reload")
		}
	}
}

func TestPodSyncAfterAReconnect(t *testing.T) {
	var calls, wakes, reloads atomic.Int32
	reloaded := make(chan struct{}, 16)
	threeOver, back := make(chan [2]int32, 1), make(chan struct{})
	log, logs := debugLog()
	stop := startPodSync(t, &podSync{
		listen: func(ctx context.Context, ready func(), _ func(store.Signal)) error {
			lost := func() error { return errors.New("connection lost") }
			n := calls.Add(1)
			switch {
			case n == 4:
				threeOver <- [2]int32{reloads.Load(), wakes.Load()}
				return lost() // still the third outage
			case n == 5:
				return lost()
			}
			ready()
			select {
			case <-reloaded:
			case <-ctx.Done():
				return ctx.Err()
			}
			if n <= 3 {
				return lost()
			}
			close(back)
			<-ctx.Done()
			return ctx.Err()
		},
		hear: func(store.Signal) {}, wakeAll: func() { wakes.Add(1) },
		reload:  func(context.Context) { reloads.Add(1); reloaded <- struct{}{} },
		connect: connectNothing, every: time.Hour, retry: time.Millisecond, log: log,
	})

	select {
	case got := <-threeOver:
		if got != [2]int32{3, 3} {
			t.Errorf("reloads and wakeAll after 3 connections = %v, want 3 of each", got)
		}
	case <-time.After(waitLong):
		t.Fatal("it did not listen again after 3 lost connections")
	}
	waitFor(t, back, "it hears again after the third outage")
	stop()
	if got := [2]int32{reloads.Load(), wakes.Load()}; got != [2]int32{4, 4} {
		t.Errorf("reloads and wakeAll in the end = %v, want 4 of each", got)
	}
	wantLines(t, logs, "WARN", 3)
	wantLines(t, logs, "INFO", 3)
	wantLines(t, logs, "ERROR", 0)
}

// The reloads go on whether the listener fails again and again, or hangs, and the
// connects with them.
func TestPodSyncReloadsWithoutSignals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listen func(context.Context, func(), func(store.Signal)) error
		warns  int
	}{
		{"it fails", func(context.Context, func(), func(store.Signal)) error { return errors.New("no route") }, 1},
		{"it hangs", listenNever, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reloads, connects := make(chan struct{}), make(chan struct{})
			log, logs := debugLog()
			stop := startPodSync(t, &podSync{
				listen: tc.listen, hear: func(store.Signal) {}, wakeAll: func() { t.Error("wakeAll with no connection") },
				reload: func(ctx context.Context) {
					select {
					case reloads <- struct{}{}:
					case <-ctx.Done():
					}
				},
				connect: func(ctx context.Context) {
					select {
					case connects <- struct{}{}:
					case <-ctx.Done():
					}
				},
				every: 50 * time.Millisecond, retry: time.Millisecond, log: log,
			})
			for range 5 {
				waitFor(t, reloads, "the next reload")
				waitFor(t, connects, "the next connect")
			}
			stop()
			wantLines(t, logs, "WARN", tc.warns)
		})
	}
}

// The pod stops while a reload and a connect run: both are cut off, run waits for
// all its goroutines, and nothing is logged as a failure.
func TestPodSyncStops(t *testing.T) {
	log, logs := debugLog()
	reloading, connecting := make(chan struct{}), make(chan struct{})
	var reloads atomic.Int32
	var listenEnded, reloadEnded, connectEnded atomic.Bool
	hang := func(started chan struct{}) *reloader {
		return &reloader{log: log, redact: func(s string) string { return s }, steps: []reloadStep{
			{what: "hang", limit: time.Hour, do: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}},
			{what: "never start", limit: time.Hour, do: func(context.Context) error {
				t.Error("the next step ran after the pod stopped")
				return nil
			}},
		}}
	}
	reload, connect := hang(reloading), hang(connecting)
	stop := startPodSync(t, &podSync{
		listen: func(ctx context.Context, ready func(), hear func(store.Signal)) error {
			defer listenEnded.Store(true)
			ready()
			select {
			case <-connecting:
				hear(store.Signal{Kind: store.SignalConfig})
			case <-ctx.Done():
			}
			return listenNever(ctx, ready, hear)
		},
		hear: func(store.Signal) {}, wakeAll: func() {},
		reload: func(ctx context.Context) {
			if reloads.Add(1) == 1 {
				return // it asks for the connect
			}
			defer reloadEnded.Store(true)
			reload.run(ctx)
		},
		connect: func(ctx context.Context) { defer connectEnded.Store(true); connect.run(ctx) },
		every:   time.Hour, retry: time.Hour, log: log,
	})
	waitFor(t, connecting, "the connect runs")
	waitFor(t, reloading, "the reload runs")
	stop()
	if !listenEnded.Load() || !reloadEnded.Load() || !connectEnded.Load() {
		t.Errorf("run returned before its goroutines: listener ended %v, reload ended %v, connect ended %v",
			listenEnded.Load(), reloadEnded.Load(), connectEnded.Load())
	}
	if out := logs.String(); out != "" {
		t.Errorf("a pod that stops logged:\n%s", out)
	}
}

// A step that fails, or hits its limit, is logged, and the next one still runs.
func TestReloadGoesOnAfterAFailedStep(t *testing.T) {
	log, logs := debugLog()
	var ran []string
	step := func(what string, limit time.Duration, do func(context.Context) error) reloadStep {
		return reloadStep{what: what, limit: limit, do: func(ctx context.Context) error {
			ran = append(ran, what)
			return do(ctx)
		}}
	}
	r := &reloader{log: log, redact: func(s string) string { return strings.ReplaceAll(s, "sk-example", "***") }, steps: []reloadStep{
		step("reload the first", time.Hour, func(context.Context) error { return errors.New("refused with sk-example") }),
		step("reload the second", 10*time.Millisecond, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }),
		step("reload the third", time.Hour, func(ctx context.Context) error { return ctx.Err() }),
	}}
	r.run(context.Background())
	if want := []string{"reload the first", "reload the second", "reload the third"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	wantLines(t, logs, "ERROR", 2)
	out := logs.String()
	for _, want := range []string{"couldn't reload the first", "refused with ***", "couldn't reload the second", "deadline exceeded"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not say %q:\n%s", want, out)
		}
	}
}

// A step can fail for days. It is one Error line until it works again, whatever
// the text of the error is, and each step counts for itself.
func TestReloadLogsAFailureOnce(t *testing.T) {
	log, logs := debugLog()
	var first, second error
	r := &reloader{log: log, redact: func(s string) string { return s }, steps: []reloadStep{
		{what: "reload the first", limit: time.Hour, do: func(context.Context) error { return first }},
		{what: "reload the second", limit: time.Hour, do: func(context.Context) error { return second }},
	}}
	for port := range 5 {
		first = fmt.Errorf("read 127.0.0.1:%d: connection reset", 40000+port)
		r.run(context.Background())
	}
	wantLines(t, logs, "ERROR", 1)
	wantLines(t, logs, "DEBUG", 4)

	second = errors.New("away")
	r.run(context.Background())
	wantLines(t, logs, "ERROR", 2)

	first = nil
	r.run(context.Background())
	first = errors.New("away again")
	r.run(context.Background())
	wantLines(t, logs, "ERROR", 3)
}

// What a pod reloads, in this order, with and without the dashboard, and what it
// connects after that. An instance that is new in the registry is in use only
// after the connect, and an LLM key never reaches the log.
func TestReloaderOfAPod(t *testing.T) {
	const key = "sk-llm-key-example"
	t.Setenv("RELOAD_LLM_KEY", key)
	for _, url := range []string{"", "https://pergent.example.com"} {
		cfg := &config.Config{Dashboard: config.Dashboard{URL: url},
			LLM: config.LLM{Provider: "anthropic", Model: "m", APIKeyEnv: "RELOAD_LLM_KEY"}}
		gl := newFakeGitLab(t)
		c, d, logs := syncConnector(t, cfg)
		c.reg.Put(dashboardGitLab("lab", gl.URL))
		d.put("lab", oldSecrets, "v1")
		dash, err := newDashboard(dashboard.Options{Config: cfg, Instances: c.reg, SecretKey: testSecretKey})
		if err != nil {
			t.Fatal(err)
		}
		r, conn := newReloader(c.reg, dash, c.log), newConnecter(c.reg, c, c.log)
		names := func(r *reloader) (out []string) {
			for _, s := range r.steps {
				out = append(out, s.what)
			}
			return out
		}
		got, want := names(r), []string{"reload the instances", "reload the models", "forget the kept skills and instructions"}
		if url == "" {
			want = want[:2]
		}
		if !slices.Equal(got, want) {
			t.Errorf("dashboard %q: steps %q, want %q", url, got, want)
		}
		if got, want := names(conn), []string{"connect the changed instances"}; !slices.Equal(got, want) {
			t.Errorf("dashboard %q: steps of the connect %q, want %q", url, got, want)
		}

		r.run(context.Background())
		notInUse(t, c, "lab")
		conn.run(context.Background())
		inUse(t, c, "lab", oldHook)
		wantLines(t, logs, "ERROR", 0)

		d.err = errors.New("refused with " + key)
		conn.run(context.Background())
		wantLines(t, logs, "ERROR", 1)
		if out := logs.String(); strings.Contains(out, key) {
			t.Errorf("the log holds the LLM key:\n%s", out)
		}
	}
}

// ---------------------------------------------------------------------------
// Two pods on one database

// testPod is what a pod has of the instances, and its routes.
type testPod struct {
	conn      *connector
	routes    http.Handler
	connected chan struct{} // the end of each connect, when there is room
}

// startPod starts a pod on st that listens with listen.
func startPod(t *testing.T, st *store.Store, listen func(context.Context, func(), func(store.Signal)) error, every time.Duration) *testPod {
	t.Helper()
	cfg := &config.Config{}
	p := &testPod{conn: newConnector(t, cfg, nil, st), connected: make(chan struct{}, 1)}
	if err := p.conn.connectAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.routes = server.Routes(server.Deps{Config: cfg, Instances: p.conn.reg, WebhookSecrets: p.conn.gitlabHooks,
		GitHubWebhookSecrets: p.conn.githubHooks, Store: st, Log: discard()})
	connect := newConnecter(p.conn.reg, p.conn, discard()).run
	startPodSync(t, &podSync{
		listen: listen, hear: func(store.Signal) {}, wakeAll: func() {},
		reload: newReloader(p.conn.reg, nil, discard()).run,
		connect: func(ctx context.Context) {
			connect(ctx)
			select {
			case p.connected <- struct{}{}:
			default:
			}
		},
		every: every, retry: 10 * time.Millisecond, log: discard(),
	})
	return p
}

// webhook is the answer of p to a webhook of lab with that secret.
func (p *testPod) webhook(secret string) int {
	req := httptest.NewRequest("POST", "/webhooks/gitlab/lab", strings.NewReader(`{}`))
	req.Header.Set("X-Gitlab-Token", secret)
	req.Header.Set("X-Gitlab-Event", "Push Hook")
	rec := httptest.NewRecorder()
	p.routes.ServeHTTP(rec, req)
	return rec.Code
}

// eventually asks again until ok. It allows for a slow machine and a whole pod
// that starts.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// The webhook secret changes on one pod, and the other one follows: at once when
// it hears the signal, and else at its next reload.
func TestAChangedWebhookSecretReachesTheOtherPod(t *testing.T) {
	for _, tc := range []struct {
		name    string
		signals bool
		every   time.Duration
	}{
		{"through NOTIFY", true, time.Hour},
		{"without signals", false, 100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbURL, stA := testDatabaseURL(t)
			ctx := context.Background()
			stB, err := store.Open(ctx, dbURL)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stB.Close)
			gl := newFakeGitLab(t)
			addInstance(t, stA, "lab", gl.URL, oldSecrets.Fields())
			var pods []*testPod
			for _, st := range []*store.Store{stA, stB} {
				listen := listenNever
				if tc.signals {
					listen = st.Listen
				}
				pods = append(pods, startPod(t, st, listen, tc.every))
			}
			a, b := pods[0], pods[1]
			for i, p := range pods {
				if code := p.webhook(oldHook); code != http.StatusOK {
					t.Fatalf("pod %d: the old secret = %d before the change, want 200", i, code)
				}
				// With signals, this is the connect after the reload that ready asks
				// for. After it, only a signal can bring the change within the hour.
				waitFor(t, p.connected, "the first connect")
			}

			// The dashboard of a stores the new secrets and connects with them.
			box, err := secretbox.New(testSecretKey)
			if err != nil {
				t.Fatal(err)
			}
			sealed := map[string][]byte{}
			for field, v := range newSecrets.Fields() {
				sealed[field] = box.Seal([]byte(v))
			}
			if found, err := stA.UpdateInstance(ctx, "lab", nil, sealed, time.Now()); err != nil || !found {
				t.Fatalf("UpdateInstance = %v, %v", found, err)
			}
			if err := a.conn.Connect(ctx, dashboardGitLab("lab", gl.URL), newSecrets); err != nil {
				t.Fatal(err)
			}

			eventually(t, "the other pod takes the new secret", func() bool { return b.webhook(newHook) == http.StatusOK })
			for i, p := range pods {
				if code := p.webhook(oldHook); code != http.StatusUnauthorized {
					t.Errorf("pod %d: the old secret = %d after the change, want 401", i, code)
				}
				if code := p.webhook(newHook); code != http.StatusOK {
					t.Errorf("pod %d: the new secret = %d after the change, want 200", i, code)
				}
			}
		})
	}
}

// serveEnv sets the environment of serve, with a cluster that nothing answers
// for, and returns the path of a config file that has only the dashboard.
func serveEnv(t *testing.T, listen, dbURL string) (configPath string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("DATABASE_URL", dbURL)
	t.Setenv("PERGENT_SH_SECRET_KEY", testSecretKey)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBECONFIG", write("kubeconfig", `apiVersion: v1
kind: Config
clusters: [{name: none, cluster: {server: "http://127.0.0.1:1"}}]
contexts: [{name: none, context: {cluster: none, user: none}}]
users: [{name: none, user: {}}]
current-context: none
`))
	return write("config.yaml", `listen: "`+listen+`"
public_url: https://pergent.example.com
dashboard: {url: "https://pergent.example.com"}
jobs: {namespace: pergent}
`)
}

// The files of serveEnv are good, so the test below can fail only for what it
// tests.
func TestServeEnv(t *testing.T) {
	cfg, err := config.Load(serveEnv(t, "127.0.0.1:8080", "postgres://127.0.0.1:1/none"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DashboardEnabled() || cfg.HasLLM() || len(cfg.GitLab)+len(cfg.GitHub) != 0 {
		t.Errorf("config = %+v, want the dashboard alone", cfg)
	}
	restCfg, err := kubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := kubeClients(restCfg); err != nil {
		t.Error(err)
	}
}

// A whole pod, as main starts it, while another pod leads. It takes the webhooks
// of an instance that the other pod stored, and the run it queues wakes the
// other pod.
func TestServeFollowsAndWakesTheLeader(t *testing.T) {
	dbURL, st := testDatabaseURL(t)
	if _, ok, err := st.AcquireLease(context.Background(), "pod-a", time.Hour); err != nil || !ok {
		t.Fatalf("AcquireLease = %v, %v", ok, err)
	}
	gl := newFakeGitLab(t)

	// The leader is a listener here: what it hears is what its loops get.
	heard := make(chan store.Signal, 256)
	listening := make(chan struct{}, 1)
	startPodSync(t, &podSync{
		listen: st.Listen, hear: func(sig store.Signal) { heard <- sig },
		wakeAll: func() {
			select {
			case listening <- struct{}{}:
			default:
			}
		},
		reload: func(context.Context) {}, connect: connectNothing, every: time.Hour, retry: 10 * time.Millisecond, log: discard(),
	})
	waitFor(t, listening, "the leader listens")

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	configPath := serveEnv(t, addr, dbURL)
	_ = free.Close()
	ctx, cancel := context.WithCancel(context.Background())
	served, done := error(nil), make(chan struct{})
	go func() {
		defer close(done)
		served = serve(ctx, configPath, discard())
	}()
	t.Cleanup(func() {
		cancel()
		<-done // before the database goes
	})
	client := &http.Client{Timeout: waitLong}
	eventually(t, "the pod serves", func() bool {
		select {
		case <-done:
			t.Fatalf("serve = %v", served)
		default:
		}
		resp, err := client.Get("http://" + addr + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	// Another pod leads, and this one is ready too.
	eventually(t, "the pod is ready", func() bool {
		resp, err := client.Get("http://" + addr + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	if err := st.UpsertDashboardRepo(context.Background(), store.DashboardRepo{Instance: "lab", Project: "acme/gadgets",
		CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	addInstance(t, st, "lab", gl.URL, oldSecrets.Fields())
	eventually(t, "the pod takes the webhooks of an instance that another pod stored", func() bool {
		req, err := http.NewRequest("POST", "http://"+addr+"/webhooks/gitlab/lab", strings.NewReader(
			`{"object_kind":"merge_request","project":{"id":4,"path_with_namespace":"acme/gadgets"},`+
				`"object_attributes":{"iid":3,"action":"open","target_branch":"main","last_commit":{"id":"`+strings.Repeat("a", 40)+`"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Gitlab-Token", oldHook)
		req.Header.Set("X-Gitlab-Event", "Merge Request Hook")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	want := store.Signal{Kind: store.SignalWake, Loop: store.LoopEngine}
	for end := time.After(waitLong); ; {
		select {
		case got := <-heard:
			if got == want {
				cancel()
				waitFor(t, done, "serve returns after its context ended")
				if served != nil {
					t.Errorf("serve = %v, want nil", served)
				}
				return
			}
		case <-end:
			t.Fatal("the queued run did not wake the leader")
		}
	}
}
