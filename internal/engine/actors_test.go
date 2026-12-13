package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// fakeRunner is a Substrate runner for tests. It keeps what it was asked, in
// order. Its actors run until a test sets what Inspect says.
type fakeRunner struct {
	mu sync.Mutex
	// events are "launch <name>", "log <name>", "delete <name>" and "sweep".
	events  []string
	reviews []kube.JobParams
	scans   []kube.SecurityJobParams
	tokens  map[string]string // the result token of each launch, by name
	obs     map[string]kube.Observation

	launchErr error            // what each launch returns
	deleteErr map[string]error // what Delete of a name returns
	sweepErr  error
	reason    string // what SecurityFailure says
	// during, when set, runs in each launch, before it answers.
	during func(name string)
	// store, when set, gets the actor runs, as the real runner writes them.
	store *store.Store
}

func (f *fakeRunner) note(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, fmt.Sprintf(format, args...))
}

// Events are the events so far that start with prefix.
func (f *fakeRunner) Events(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, ev := range f.events {
		if strings.HasPrefix(ev, prefix) {
			out = append(out, ev)
		}
	}
	return out
}

func (f *fakeRunner) launched(name, token string) error {
	if f.during != nil {
		f.during(name)
	}
	f.note("launch %s", name)
	if f.launchErr != nil {
		return f.launchErr
	}
	if f.store != nil {
		a := store.ActorRun{Name: name, Kind: "review", Address: "api.example.com:443", Atespace: "reviews", TokenHash: hashToken(token)}
		if err := f.store.OpenActor(context.Background(), a, time.Now()); err != nil {
			return err
		}
	}
	f.set(name, kube.Observation{Exists: true})
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokens == nil {
		f.tokens = map[string]string{}
	}
	f.tokens[name] = token
	return nil
}

func (f *fakeRunner) Launch(_ context.Context, p kube.JobParams, s kube.Secrets) error {
	f.mu.Lock()
	f.reviews = append(f.reviews, p)
	f.mu.Unlock()
	return f.launched(p.Name, s.ResultToken)
}

func (f *fakeRunner) LaunchSecurity(_ context.Context, p kube.SecurityJobParams, _, resultToken string) error {
	f.mu.Lock()
	f.scans = append(f.scans, p)
	f.mu.Unlock()
	return f.launched(p.Name, resultToken)
}

func (f *fakeRunner) set(name string, obs kube.Observation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.obs == nil {
		f.obs = map[string]kube.Observation{}
	}
	f.obs[name] = obs
}

func (f *fakeRunner) Inspect(_ context.Context, name string, _ time.Time) (kube.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.obs[name], nil
}

func (f *fakeRunner) Delete(_ context.Context, name string) error {
	f.note("delete %s", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.deleteErr[name]; err != nil {
		return err
	}
	delete(f.obs, name)
	if f.store != nil {
		return f.store.CloseActor(context.Background(), name, time.Now())
	}
	return nil
}

func (f *fakeRunner) DeleteFiles(context.Context, string) error { return nil }

func (f *fakeRunner) Logs(_ context.Context, name string, _ int) (string, error) {
	f.note("log %s", name)
	return "log of " + name + " with actor-secret\n", nil
}

func (f *fakeRunner) CheckoutLog(context.Context, string, int) (string, error) { return "", nil }

func (f *fakeRunner) PodState(context.Context, string) (string, bool, error) {
	return "actor running", false, nil
}

func (f *fakeRunner) JobSecrets(context.Context, string) (kube.Secrets, error) {
	return kube.Secrets{ResultToken: "actor-secret"}, nil
}

func (f *fakeRunner) LinkedClones(context.Context, string) ([]kube.LinkedClone, error) {
	return nil, nil
}

func (f *fakeRunner) CheckoutRepoURL(context.Context, string) (string, error) { return "", nil }

func (f *fakeRunner) SecurityFailure(context.Context, string) (string, error) { return f.reason, nil }

func (f *fakeRunner) Sweep(context.Context, time.Time) error {
	f.note("sweep")
	return f.sweepErr
}

var (
	_ AgentRunner  = (*fakeRunner)(nil)
	_ actorSweeper = (*fakeRunner)(nil)
)

func TestResolveRunner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		on    bool
		want  string
	}{
		{"substrate", true, store.RunnerSubstrate},
		{"substrate", false, store.RunnerKubernetes},
		{"", true, store.RunnerKubernetes},
		{"kubernetes", true, store.RunnerKubernetes},
		{"docker", true, store.RunnerKubernetes},
	} {
		if got := resolveRunner(tc.value, tc.on); got != tc.want {
			t.Errorf("resolveRunner(%q, %v) = %q; want %q", tc.value, tc.on, got, tc.want)
		}
	}
}

// The switch is read for a run set to Substrate only, and a failed read gives
// no runner: never the other backend.
func TestPickRunner(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		value     string
		dashboard bool
		on        bool
		err       error
		want      string
		reads     int
	}{
		"on":                      {value: "substrate", dashboard: true, on: true, want: "substrate", reads: 1},
		"off":                     {value: "substrate", dashboard: true, want: "kubernetes", reads: 1},
		"unreadable":              {value: "substrate", dashboard: true, on: true, err: boom, want: "", reads: 1},
		"no dashboard, no switch": {value: "substrate", on: true, want: "kubernetes"},
		"jobs":                    {value: "kubernetes", dashboard: true, on: true, err: boom, want: "kubernetes"},
		"not set":                 {dashboard: true, on: true, err: boom, want: "kubernetes"},
	} {
		reads := 0
		got, err := pickRunner(tc.value, tc.dashboard, func() (bool, error) { reads++; return tc.on, tc.err })
		if got != tc.want || reads != tc.reads || (err != nil) != (tc.want == "") || (err != nil && !errors.Is(err, boom)) {
			t.Errorf("%s: pickRunner = %q, %v after %d reads; want %q after %d", name, got, err, reads, tc.want, tc.reads)
		}
	}
}

func TestAfterLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want launchOutcome
	}{
		"started":     {nil, launchStarted},
		"no capacity": {fmt.Errorf("start actor x: %w: %w", kube.ErrNoCapacity, errors.New("rpc")), launchNoCapacity},
		"no capacity, cleanup failed": {fmt.Errorf("%w (the cleanup failed too: %v)",
			fmt.Errorf("start: %w", kube.ErrNoCapacity), errors.New("x")), launchNoCapacity},
		"leftover": {fmt.Errorf("record actor x: %w", kube.ErrAlreadyExists), launchLeftover},
		"other":    {errors.New("permission denied"), launchFailed},
	} {
		if got := afterLaunch(tc.err); got != tc.want {
			t.Errorf("%s: afterLaunch = %v; want %v", name, got, tc.want)
		}
	}
}

func TestActorDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		logDone bool
		ended   time.Time
		want    bool
	}{
		"ended now, log taken":         {true, now, true},
		"ended now, the actor runs on": {false, now, false},
		"in the grace":                 {false, now.Add(-actorExitGrace + time.Second), false},
		"past the grace, no exit seen": {false, now.Add(-actorExitGrace), true},
		"no time known":                {false, time.Time{}, true},
	} {
		if got := actorDue(tc.logDone, tc.ended, now); got != tc.want {
			t.Errorf("%s: actorDue = %v; want %v", name, got, tc.want)
		}
	}
}

// actorEngine is an engine with the fake runner f and no store.
func actorEngine(f AgentRunner, now *time.Time, logs *strings.Builder) *Engine {
	return &Engine{Config: &config.Config{}, Launcher: &kube.Launcher{}, Substrate: f, Now: func() time.Time { return *now },
		Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))}
}

// ended is the actor name whose run ended at, keeping its log in logs.
func ended(name string, at time.Time, logs map[string]string) endedActor {
	return endedActor{ended: at, log: slog.New(slog.DiscardHandler), job: jobLog{
		key: "key-" + name, jobName: name, runner: store.RunnerSubstrate,
		putLog:  func(_ context.Context, text string) error { logs[name] = text; return nil },
		putDiag: func(context.Context, store.Diagnostics) error { return nil },
	}}
}

// An actor is deleted once its log is taken. One that did not exit in time has
// the log it has taken first, with its secrets hidden. Any other waits.
func TestFreeActors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	f, logs := &fakeRunner{}, map[string]string{}
	e := actorEngine(f, &now, &strings.Builder{})
	e.firstLogTry("key-taken")
	e.freeActors(context.Background(), []endedActor{
		ended("taken", now, logs), ended("young", now.Add(-10*time.Second), logs), ended("silent", now.Add(-time.Hour), logs),
	}, now)
	if want := []string{"delete taken", "log silent", "delete silent"}; !slices.Equal(f.events, want) {
		t.Errorf("events = %q; want %q", f.events, want)
	}
	if got := logs["silent"]; got != "log of silent with [REDACTED]\n" {
		t.Errorf("stored log = %q; want it with its secret hidden", got)
	}
}

// A delete that failed is tried again on the next pass, after the others: an
// address that does not answer must not keep the workers of the rest.
func TestFreeActorsRetries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	f := &fakeRunner{deleteErr: map[string]error{"a": errors.New("unavailable")}}
	var buf strings.Builder
	e := actorEngine(f, &now, &buf)
	list := []endedActor{ended("a", now.Add(-time.Hour), map[string]string{}), ended("b", now.Add(-time.Hour), map[string]string{})}
	e.freeActors(context.Background(), list, now)
	now = now.Add(watchInterval)
	f.deleteErr = nil
	e.freeActors(context.Background(), list, now)
	if got, want := f.Events("delete"), []string{"delete a", "delete b", "delete b", "delete a"}; !slices.Equal(got, want) {
		t.Errorf("deletes = %q; want %q", got, want)
	}
	if got := f.Events("log"); len(got) != 2 {
		t.Errorf("logs read = %q; want each once", got)
	}
}

// A Job is never deleted by this step.
func TestFreeActorsLeavesJobs(t *testing.T) {
	t.Parallel()
	now := time.Now()
	f := &fakeRunner{}
	e := actorEngine(f, &now, &strings.Builder{})
	job := ended("job", now.Add(-time.Hour), map[string]string{})
	job.job.runner = store.RunnerKubernetes
	e.Launcher = nil
	e.freeActors(context.Background(), []endedActor{job}, now)
	if len(f.events) != 0 {
		t.Errorf("events = %q; want none", f.events)
	}
}

// A delete that failed is not asked again by the cleanup for a while, and a Job
// never waits.
func TestActorDeleteWaits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	f := &fakeRunner{deleteErr: map[string]error{"a": errors.New("unavailable")}}
	e := actorEngine(f, &now, &strings.Builder{})
	if e.actorDeleteWaits(store.RunnerSubstrate, "a") {
		t.Error("waits before any delete")
	}
	if err := e.DeleteAgentJob(context.Background(), store.RunnerSubstrate, "a"); err == nil {
		t.Fatal("DeleteAgentJob = nil; want the runner's error")
	}
	if !e.actorDeleteWaits(store.RunnerSubstrate, "a") || e.actorDeleteWaits(store.RunnerKubernetes, "a") || e.actorDeleteWaits(store.RunnerSubstrate, "b") {
		t.Error("only the actor whose delete failed must wait")
	}
	now = now.Add(actorDeleteWait)
	if e.actorDeleteWaits(store.RunnerSubstrate, "a") {
		t.Error("still waits after actorDeleteWait")
	}
	f.deleteErr = nil
	if err := e.DeleteAgentJob(context.Background(), store.RunnerSubstrate, "a"); err != nil || len(e.actorFailed) != 0 {
		t.Errorf("after a good delete: err = %v, failed = %v; want it forgotten", err, e.actorFailed)
	}
}

// The sweep runs at most every 5 minutes, also after one that failed, and a
// failure is only logged.
func TestSweepActors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	f := &fakeRunner{sweepErr: errors.New("no answer")}
	var buf strings.Builder
	e := actorEngine(f, &now, &buf)
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {watchInterval, 1}, {actorSweepEvery - watchInterval - time.Second, 1}, {time.Second, 2}} {
		now = now.Add(step.after)
		e.sweepActors(context.Background(), now)
		if got := len(f.events); got != step.want {
			t.Fatalf("%d sweeps after %s more; want %d", got, step.after, step.want)
		}
	}
	if !strings.Contains(buf.String(), "no answer") {
		t.Errorf("log = %q; want the sweep's error", buf.String())
	}
	// With no Substrate there is nothing to sweep.
	(&Engine{}).sweepActors(context.Background(), now)
}

func TestHeldSecurityScans(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	e := &Engine{}
	if got := e.heldSecurityScans(now); len(got) != 0 {
		t.Errorf("held = %q; want none", got)
	}
	e.holdSecurityScan("a", now.Add(waitDelay))
	e.holdSecurityScan("b", now.Add(2*waitDelay))
	if got := e.heldSecurityScans(now.Add(waitDelay - time.Second)); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("held = %q; want a and b", got)
	}
	if got := e.heldSecurityScans(now.Add(waitDelay)); !slices.Equal(got, []string{"b"}) || len(e.securityHeld) != 1 {
		t.Errorf("held = %q, kept %v; want b alone", got, e.securityHeld)
	}
}

// noCluster is for a Kubernetes row with no Launcher only: a Substrate row
// works without one.
func TestNoCluster(t *testing.T) {
	t.Parallel()
	f := &fakeRunner{}
	for name, tc := range map[string]struct {
		e      *Engine
		runner string
		want   bool
	}{
		"job, no launcher":        {&Engine{Substrate: f}, store.RunnerKubernetes, true},
		"job, launcher":           {&Engine{Launcher: &kube.Launcher{}}, store.RunnerKubernetes, false},
		"actor, no launcher":      {&Engine{Substrate: f}, store.RunnerSubstrate, false},
		"actor, nothing to reach": {&Engine{}, store.RunnerSubstrate, false},
	} {
		if got := tc.e.noCluster(tc.runner); got != tc.want {
			t.Errorf("%s: noCluster = %v; want %v", name, got, tc.want)
		}
	}
}
