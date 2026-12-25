package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/ci"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/forge/githubforge"
	"github.com/gopaytech/pergent.sh/internal/forge/gitlabforge"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// These need no database: the CI wait's store calls go to memCI and its
// platform calls to ciForge.

// ciNow is the unit tests' clock; ciCreated is when their run was queued.
var (
	ciNow     = time.Date(2026, time.November, 18, 12, 0, 0, 0, time.UTC)
	ciCreated = ciNow.Add(-5 * time.Minute)
)

// ciJobsSet is a repository's choice: test (its log, blocking) and
// cycode-scan (its status), waiting 30 minutes.
var ciJobsSet = store.CIJobs{WaitSeconds: 1800, Jobs: []store.CIJob{
	{Name: "test", Read: "log", BlocksApproval: true},
	{Name: "cycode-scan", Read: "status"},
}}

// memCI records the CI wait's store calls.
type memCI struct {
	mu        sync.Mutex
	calls     []string
	deadline  time.Time
	held      bool // what HoldForCI answers
	released  bool // what ReleaseCI answers
	republish bool // what RepublishNewest answers
	setErr    error
	republErr error
	stored    []store.CIJobResult
	setCalled bool

	republishedHead, republishedTarget string
}

var _ ciStore = (*memCI)(nil)

func (m *memCI) note(s string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, s)
}

func (m *memCI) HoldForCI(_ context.Context, _ string, deadline time.Time) (bool, error) {
	m.note("hold")
	m.deadline = deadline
	return m.held, nil
}

func (m *memCI) ReleaseCI(context.Context, string) (bool, error) {
	m.note("release")
	return m.released, nil
}

func (m *memCI) MarkCIChecked(context.Context, string) error {
	m.note("checked")
	return nil
}

func (m *memCI) SetRunCI(_ context.Context, _ string, jobs []store.CIJobResult) error {
	m.note("set")
	m.setCalled = true
	m.stored = jobs
	return m.setErr
}

func (m *memCI) Republish(_ context.Context, _ store.MRKey, head, target string) (bool, error) {
	m.note("republish")
	m.republishedHead, m.republishedTarget = head, target
	return m.republish, m.republErr
}

func (m *memCI) Calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

// ciForge is a platform that reads CI: snap, or err. The embedded Forge is
// nil: only SetStatus and the CIReader methods are called.
type ciForge struct {
	forge.Forge
	snap     ci.Snapshot
	err      error
	reads    []bool // withText of each ReadCI
	targets  []forge.CITarget
	statuses []string
	// slow makes a read take that long, or until its context ends. It fails with
	// cutErr then, or with the error of the context when that is nil.
	slow   time.Duration
	cutErr error
}

var _ forge.CIReader = (*ciForge)(nil)

func (f *ciForge) ReadCI(ctx context.Context, t forge.CITarget, _ []store.CIJob, withText bool) (ci.Snapshot, error) {
	f.reads = append(f.reads, withText)
	f.targets = append(f.targets, t)
	if f.slow > 0 {
		select {
		case <-ctx.Done():
			return ci.Snapshot{}, cmp.Or(f.cutErr, ctx.Err())
		case <-time.After(f.slow):
		}
	}
	return f.snap, f.err
}

// shortDispatchBudget makes ciDispatchBudget d for the test.
func shortDispatchBudget(t *testing.T, d time.Duration) {
	old := ciDispatchBudget
	ciDispatchBudget = d
	t.Cleanup(func() { ciDispatchBudget = old })
}

// shortApproveBudget makes ciApproveBudget d for the test.
func shortApproveBudget(t *testing.T, d time.Duration) {
	old := ciApproveBudget
	ciApproveBudget = d
	t.Cleanup(func() { ciApproveBudget = old })
}

func (f *ciForge) RecentCINames(context.Context, forge.CITarget) ([]string, error) { return nil, nil }

func (f *ciForge) SetStatus(_ context.Context, _ int64, _ string, s forge.StatusState, description string) error {
	f.statuses = append(f.statuses, string(s)+": "+description)
	return nil
}

// noCIForge is a platform that can't read CI.
type noCIForge struct {
	forge.Forge
	statuses []string
}

func (f *noCIForge) SetStatus(_ context.Context, _ int64, _ string, s forge.StatusState, description string) error {
	f.statuses = append(f.statuses, string(s)+": "+description)
	return nil
}

// ciRun is a merge request's push run of head 'a', queued at ciCreated.
func ciRun() store.Run {
	return store.Run{
		ID: "11111111-1111-1111-1111-111111111111", MR: store.MRKey{Instance: testInstance, ProjectID: testProjectID, IID: 3},
		ProjectPath: testProjectPath, HeadSHA: sha('a'), TargetBranch: "main", State: store.Running,
		Trigger: store.TriggerPush, Kind: store.KindMR, CreatedAt: ciCreated,
	}
}

// ciDispatcher is a dispatcher of run on an engine with the unit clock and
// a log the test reads, its CI store calls going to st.
func ciDispatcher(run store.Run, st ciStore) (*dispatcher, *bytes.Buffer) {
	var logs bytes.Buffer
	e := &Engine{
		Config: testConfig("https://gitlab.example.com"),
		Now:    func() time.Time { return ciNow },
		Log:    slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	return &dispatcher{e: e, run: run, log: e.log(), cis: st}, &logs
}

func ciRepo() settings.Effective { return settings.Effective{CIJobs: ciJobsSet} }

// snapshot is the chosen jobs read with results: test then cycode-scan.
func snapshot(finished bool, test, scan ci.Job) ci.Snapshot {
	test.Name, test.Read, test.Blocks = "test", "log", true
	scan.Name, scan.Read = "cycode-scan", "status"
	return ci.Snapshot{Head: sha('a'), Finished: finished, Jobs: []ci.Job{test, scan}}
}

func TestWaitingText(t *testing.T) {
	if got, want := waitingText(ciJobsSet.Jobs), "Waiting for CI: test, cycode-scan"; got != want {
		t.Errorf("waitingText = %q, want %q", got, want)
	}
	if got, want := waitingText([]store.CIJob{{Name: "lint"}}), "Waiting for CI: lint"; got != want {
		t.Errorf("waitingText = %q, want %q", got, want)
	}
}

// The pending status fits GitHub's 140 characters: whole names are left out
// first, then the first name is cut.
func TestWaitingTextCapped(t *testing.T) {
	jobs := func(names ...string) []store.CIJob {
		out := make([]store.CIJob, len(names))
		for i, n := range names {
			out[i] = store.CIJob{Name: n}
		}
		return out
	}
	long := strings.Repeat("x", 50)
	for _, tc := range []struct {
		name string
		jobs []store.CIJob
		want string
	}{
		{"fits", jobs(long, "b"), "Waiting for CI: " + long + ", b"},
		{"names left out", jobs(long, long, long, "d"), "Waiting for CI: " + long + ", " + long + ", +2 more"},
		{"first name cut", jobs(strings.Repeat("é", 200), "b"), "Waiting for CI: " + strings.Repeat("é", 140-len("Waiting for CI: ")-len(", +1 more")-1) + "…, +1 more"},
		{"one long name", jobs(strings.Repeat("y", 200)), "Waiting for CI: " + strings.Repeat("y", 140-len("Waiting for CI: ")-1) + "…"},
	} {
		got := waitingText(tc.jobs)
		if got != tc.want {
			t.Errorf("%s: waitingText = %q, want %q", tc.name, got, tc.want)
		}
		if n := len([]rune(got)); n > 140 {
			t.Errorf("%s: %d characters", tc.name, n)
		}
	}
}

func TestCITarget(t *testing.T) {
	got := ciTarget(ciRun(), Platform{})
	want := forge.CITarget{ProjectID: testProjectID, Project: testProjectPath, Change: 3, Head: sha('a')}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ciTarget = %+v, want %+v", got, want)
	}
}

func TestGateCI(t *testing.T) {
	ended := snapshot(true, ci.Job{Result: ci.Failed, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})
	running := snapshot(false, ci.Job{Result: ci.Running}, ci.Job{Result: ci.Passed, Ended: true})

	t.Run("all ended", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: ended}
		d, _ := ciDispatcher(ciRun(), st)
		held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo())
		if held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held", held, err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"checked"}) {
			t.Errorf("store calls = %v, want [checked]", got)
		}
		if !reflect.DeepEqual(f.reads, []bool{false}) {
			t.Errorf("reads (withText) = %v, want one status-only read", f.reads)
		}
		if len(f.statuses) != 0 {
			t.Errorf("statuses = %v, want none", f.statuses)
		}
	})

	t.Run("missing on a finished head", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: snapshot(true, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Passed, Ended: true})}
		d, _ := ciDispatcher(ciRun(), st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held", held, err)
		}
	})

	t.Run("a job running", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: running}
		d, _ := ciDispatcher(ciRun(), st)
		held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo())
		if !held || err != nil {
			t.Fatalf("gateCI = %v, %v; want held", held, err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"hold"}) {
			t.Errorf("store calls = %v, want [hold]", got)
		}
		if want := ciCreated.Add(30 * time.Minute); !st.deadline.Equal(want) {
			t.Errorf("deadline = %v, want created + wait = %v", st.deadline, want)
		}
		if want := []string{"pending: Waiting for CI: test, cycode-scan"}; !reflect.DeepEqual(f.statuses, want) {
			t.Errorf("statuses = %v, want %v", f.statuses, want)
		}
	})

	t.Run("missing on a head still running CI", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: snapshot(false, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Passed, Ended: true})}
		d, _ := ciDispatcher(ciRun(), st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); !held || err != nil {
			t.Fatalf("gateCI = %v, %v; want held", held, err)
		}
	})

	allMissing := snapshot(true, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Missing})

	t.Run("no pipeline yet, within the grace", func(t *testing.T) {
		// GitLab creates the pipeline after the merge request's hook: a head
		// with none of the jobs yet waits a little for it.
		st := &memCI{held: true}
		f := &ciForge{snap: allMissing}
		run := ciRun()
		run.CreatedAt = ciNow.Add(-time.Minute)
		d, _ := ciDispatcher(run, st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); !held || err != nil {
			t.Fatalf("gateCI = %v, %v; want held", held, err)
		}
		if want := run.CreatedAt.Add(30 * time.Minute); !st.deadline.Equal(want) {
			t.Errorf("deadline = %v, want %v", st.deadline, want)
		}
	})

	t.Run("no pipeline after the grace", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: allMissing}
		run := ciRun()
		run.CreatedAt = ciNow.Add(-ciNoPipelineGrace)
		d, _ := ciDispatcher(run, st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held", held, err)
		}
	})

	t.Run("one job found within the grace", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{snap: snapshot(true, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Passed, Ended: true})}
		run := ciRun()
		run.CreatedAt = ciNow.Add(-time.Minute)
		d, _ := ciDispatcher(run, st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held (the head's CI is finished)", held, err)
		}
	})

	t.Run("a reader error holds", func(t *testing.T) {
		st := &memCI{held: true}
		f := &ciForge{err: errors.New("gitlab: 502 from " + testLLMKey)}
		d, logs := ciDispatcher(ciRun(), st)
		d.secrets = []string{testLLMKey}
		held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo())
		if !held || err != nil {
			t.Fatalf("gateCI = %v, %v; want held, not failed", held, err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"hold"}) {
			t.Errorf("store calls = %v, want [hold]", got)
		}
		if strings.Contains(logs.String(), testLLMKey) {
			t.Errorf("the log holds a secret:\n%s", logs.String())
		}
	})

	t.Run("a read past the budget holds", func(t *testing.T) {
		// A slow platform can't hold the engine loop: the read stops at
		// ciDispatchBudget and counts as failed, so the run waits.
		shortDispatchBudget(t, 20*time.Millisecond)
		st := &memCI{held: true}
		f := &ciForge{snap: ended, slow: 5 * time.Second}
		d, _ := ciDispatcher(ciRun(), st)
		start := time.Now()
		held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo())
		if !held || err != nil {
			t.Fatalf("gateCI = %v, %v; want held, not failed", held, err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("gateCI took %v, want about the budget", took)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"hold"}) {
			t.Errorf("store calls = %v, want [hold]", got)
		}
	})

	t.Run("the deadline already past", func(t *testing.T) {
		// A run started long after it was queued (an untrusted author's):
		// the wait is over, so CI isn't read and nothing holds it.
		st := &memCI{held: true}
		f := &ciForge{snap: running}
		run := ciRun()
		run.CreatedAt = ciNow.Add(-31 * time.Minute)
		d, _ := ciDispatcher(run, st)
		if held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo()); held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held", held, err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"checked"}) {
			t.Errorf("store calls = %v, want [checked]", got)
		}
		if len(f.reads) != 0 {
			t.Errorf("CI was read %d times, want none", len(f.reads))
		}
	})

	t.Run("a forge without a CI reader", func(t *testing.T) {
		st := &memCI{held: true}
		f := &noCIForge{}
		d, _ := ciDispatcher(ciRun(), st)
		held, err := d.gateCI(context.Background(), Platform{Forge: f}, ciRepo())
		if held || err != nil {
			t.Fatalf("gateCI = %v, %v; want not held", held, err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"checked"}) {
			t.Errorf("store calls = %v, want [checked]", got)
		}
		// At dispatch every job reads unreadable (error), and the file is
		// still written.
		in := &inputs.Inputs{}
		if err := d.addCIResults(context.Background(), Platform{Forge: f}, ciRepo(), in); err != nil {
			t.Fatal(err)
		}
		for _, j := range st.stored {
			if j.Result != string(ci.Unreadable) || j.Reason != "error" {
				t.Errorf("job %s = %s (%s), want unreadable (error)", j.Name, j.Result, j.Reason)
			}
		}
		if len(st.stored) != 2 {
			t.Errorf("stored %d jobs, want 2", len(st.stored))
		}
		if !strings.Contains(string(in.CIResults), "## test: unreadable (error) (blocks approval)") {
			t.Errorf("ci-results.md = %q", in.CIResults)
		}
	})
}

// An API review is never gated and gets no CI file: dispatch() only gates
// and reads CI for a merge request's run. ciApplies says so.
func TestCIAppliesNotToAPIReviews(t *testing.T) {
	run := ciRun()
	if !ciApplies(run, ciRepo()) {
		t.Errorf("a merge request's run with jobs chosen: ciApplies = false")
	}
	run.Kind = store.KindAPI
	if ciApplies(run, ciRepo()) {
		t.Errorf("an API review: ciApplies = true")
	}
	if ciApplies(ciRun(), settings.Effective{}) {
		t.Errorf("no jobs chosen: ciApplies = true")
	}
}

func TestAddCIResults(t *testing.T) {
	// otherKey is an LLM key the registry knows that isn't this run's.
	const otherKey = "other-llm-key-example"
	t.Setenv("OPENCODE_API_KEY", otherKey)
	snap := snapshot(true,
		ci.Job{Result: ci.Failed, Ended: true, Log: "FAIL TestX\n" + testLLMKey + " " + otherKey + "\n", Cut: true},
		ci.Job{Result: ci.Passed, Ended: true})

	t.Run("read with text", func(t *testing.T) {
		st := &memCI{}
		f := &ciForge{snap: snap}
		d, logs := ciDispatcher(ciRun(), st)
		d.secrets = []string{testLLMKey}
		in := &inputs.Inputs{}
		if err := d.addCIResults(context.Background(), Platform{Forge: f}, ciRepo(), in); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(f.reads, []bool{true}) {
			t.Errorf("reads (withText) = %v, want one read with text", f.reads)
		}
		if want := (forge.CITarget{ProjectID: testProjectID, Project: testProjectPath, Change: 3, Head: sha('a')}); !reflect.DeepEqual(f.targets[0], want) {
			t.Errorf("target = %+v, want %+v", f.targets[0], want)
		}
		want := strings.NewReplacer(testLLMKey, "***", otherKey, "***").Replace(string(ci.Build(snap)))
		if string(in.CIResults) != want {
			t.Errorf("ci-results.md =\n%s\nwant\n%s", in.CIResults, want)
		}
		if s := string(in.CIResults); strings.Contains(s, testLLMKey) || strings.Contains(s, otherKey) {
			t.Errorf("ci-results.md holds an LLM key")
		}
		if !reflect.DeepEqual(st.stored, snap.Results()) {
			t.Errorf("SetRunCI got %+v, want %+v", st.stored, snap.Results())
		}
		if strings.Contains(logs.String(), "FAIL TestX") {
			t.Errorf("CI text reached the log:\n%s", logs.String())
		}
	})

	t.Run("a reader error", func(t *testing.T) {
		st := &memCI{}
		f := &ciForge{err: errors.New("gitlab: 502")}
		d, _ := ciDispatcher(ciRun(), st)
		in := &inputs.Inputs{}
		if err := d.addCIResults(context.Background(), Platform{Forge: f}, ciRepo(), in); err != nil {
			t.Fatal(err)
		}
		if len(st.stored) != 2 {
			t.Fatalf("stored %+v, want both jobs", st.stored)
		}
		for _, j := range st.stored {
			if j.Result != string(ci.Unreadable) || j.Reason != "error" || j.Size != 0 {
				t.Errorf("job %+v, want unreadable (error) with no text", j)
			}
		}
		if s := string(in.CIResults); !strings.Contains(s, "## test: unreadable (error) (blocks approval)") ||
			!strings.Contains(s, "## cycode-scan: unreadable (error)") {
			t.Errorf("ci-results.md = %q", s)
		}
	})

	t.Run("the run is gone", func(t *testing.T) {
		st := &memCI{setErr: store.ErrRunGone}
		f := &ciForge{snap: snap}
		d, _ := ciDispatcher(ciRun(), st)
		in := &inputs.Inputs{}
		if err := d.addCIResults(context.Background(), Platform{Forge: f}, ciRepo(), in); !errors.Is(err, store.ErrRunGone) {
			t.Fatalf("addCIResults = %v, want ErrRunGone", err)
		}
		if in.CIResults != nil {
			t.Errorf("a gone run's inputs got the file")
		}
	})

	t.Run("a read past the budget", func(t *testing.T) {
		// The jobs left unread are unreadable (error), and a job whose text
		// was asked for counts its text read as failed: fail closed.
		shortDispatchBudget(t, 20*time.Millisecond)
		st := &memCI{}
		f := &ciForge{snap: snap, slow: 5 * time.Second}
		d, _ := ciDispatcher(ciRun(), st)
		in := &inputs.Inputs{}
		start := time.Now()
		if err := d.addCIResults(context.Background(), Platform{Forge: f}, ciRepo(), in); err != nil {
			t.Fatalf("addCIResults = %v, want the review to go on", err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("addCIResults took %v, want about the budget", took)
		}
		want := []store.CIJobResult{
			{Name: "test", Result: "unreadable", Reason: "error", Read: "log", Blocks: true, TextFailed: true},
			{Name: "cycode-scan", Result: "unreadable", Reason: "error", Read: "status"},
		}
		if !reflect.DeepEqual(st.stored, want) {
			t.Errorf("stored %+v, want %+v", st.stored, want)
		}
		if s := string(in.CIResults); !strings.Contains(s, "## test: unreadable (error) (blocks approval)") {
			t.Errorf("ci-results.md = %q", s)
		}
	})

	t.Run("a cancelled read", func(t *testing.T) {
		st := &memCI{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		f := &ciForge{err: context.Canceled}
		d, _ := ciDispatcher(ciRun(), st)
		if err := d.addCIResults(ctx, Platform{Forge: f}, ciRepo(), &inputs.Inputs{}); err == nil {
			t.Fatal("addCIResults = nil, want an error that sends the run back to the queue")
		}
		if st.setCalled {
			t.Errorf("a cancelled read stored a snapshot of unreadable jobs")
		}
	})
}

// ciEngine is an engine with the unit clock.
func ciEngine() (*Engine, *bytes.Buffer) {
	var logs bytes.Buffer
	return &Engine{
		Config: testConfig("https://gitlab.example.com"),
		Now:    func() time.Time { return ciNow },
		Log:    slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, &logs
}

// pendingRun is a run waiting for CI until deadline.
func pendingRun(deadline time.Time) store.Run {
	r := ciRun()
	r.State, r.SkipReason, r.CIDeadline = store.Waiting, store.WaitCIPending, &deadline
	return r
}

func engineWoken(e *Engine) bool {
	select {
	case <-e.wakeCh():
		return true
	default:
		return false
	}
}

func TestCheckCIReleasesPending(t *testing.T) {
	running := snapshot(false, ci.Job{Result: ci.Running}, ci.Job{Result: ci.Passed, Ended: true})
	ended := snapshot(true, ci.Job{Result: ci.Failed, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})
	allMissing := snapshot(true, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Missing})
	later := ciNow.Add(10 * time.Minute)
	for _, tc := range []struct {
		name        string
		run         store.Run
		jobs        []store.CIJob
		reader      bool
		snap        ci.Snapshot
		err         error
		wantRelease bool
		wantReads   int
		wantErr     bool
	}{
		{name: "still running", run: pendingRun(later), jobs: ciJobsSet.Jobs, reader: true, snap: running, wantReads: 1},
		{name: "every job ended", run: pendingRun(later), jobs: ciJobsSet.Jobs, reader: true, snap: ended, wantRelease: true, wantReads: 1},
		{name: "deadline passed", run: pendingRun(ciNow), jobs: ciJobsSet.Jobs, reader: true, snap: running, wantRelease: true},
		{name: "no deadline recorded", run: func() store.Run { r := pendingRun(later); r.CIDeadline = nil; return r }(), jobs: ciJobsSet.Jobs, reader: true, snap: running, wantRelease: true},
		{name: "jobs emptied", run: pendingRun(later), reader: true, snap: running, wantRelease: true},
		{name: "a read error waits", run: pendingRun(later), jobs: ciJobsSet.Jobs, reader: true, err: errors.New("gitlab: 502"), wantReads: 1, wantErr: true},
		{name: "not connected waits for the deadline", run: pendingRun(later), jobs: ciJobsSet.Jobs},
		{name: "not connected past the deadline", run: pendingRun(ciNow.Add(-time.Second)), jobs: ciJobsSet.Jobs, wantRelease: true},
		{name: "no pipeline yet, within the grace", run: func() store.Run { r := pendingRun(later); r.CreatedAt = ciNow.Add(-time.Minute); return r }(),
			jobs: ciJobsSet.Jobs, reader: true, snap: allMissing, wantReads: 1},
		{name: "no pipeline after the grace", run: pendingRun(later), jobs: ciJobsSet.Jobs, reader: true, snap: allMissing, wantRelease: true, wantReads: 1},
		{name: "one job found within the grace", run: func() store.Run { r := pendingRun(later); r.CreatedAt = ciNow.Add(-time.Minute); return r }(),
			jobs: ciJobsSet.Jobs, reader: true, snap: snapshot(true, ci.Job{Result: ci.Missing}, ci.Job{Result: ci.Passed, Ended: true}), wantRelease: true, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := ciEngine()
			st := &memCI{released: true}
			var reader forge.CIReader
			f := &ciForge{snap: tc.snap, err: tc.err}
			if tc.reader {
				reader = f
			}
			err := e.checkCI(context.Background(), st, reader, Platform{}, tc.run, tc.jobs)
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkCI = %v, want error %v", err, tc.wantErr)
			}
			released := reflect.DeepEqual(st.Calls(), []string{"release"})
			if released != tc.wantRelease || (!tc.wantRelease && len(st.Calls()) != 0) {
				t.Errorf("store calls = %v, want release %v", st.Calls(), tc.wantRelease)
			}
			if engineWoken(e) != tc.wantRelease {
				t.Errorf("dispatcher woken = %v, want %v", !tc.wantRelease, tc.wantRelease)
			}
			if len(f.reads) != tc.wantReads {
				t.Errorf("%d reads, want %d", len(f.reads), tc.wantReads)
			}
			for _, w := range f.reads {
				if w {
					t.Errorf("a sweep read CI text")
				}
			}
		})
	}
}

// publishedRun is a published review whose snapshot is stored.
func publishedRun(stored ...store.CIJobResult) store.Run {
	r := ciRun()
	r.State, r.CIJobs = store.Published, stored
	return r
}

func TestCheckCIRedecidesPublished(t *testing.T) {
	testFailed := store.CIJobResult{Name: "test", Result: "failed", Read: "log", Size: 120, Cut: true, Blocks: true}
	scanRunning := store.CIJobResult{Name: "cycode-scan", Result: "running", Read: "status"}
	read := snapshot(true, ci.Job{Result: ci.Passed, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})

	t.Run("a result changed", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republish: true}
		f := &ciForge{snap: read}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if got := st.Calls(); !reflect.DeepEqual(got, []string{"republish", "set"}) {
			t.Fatalf("store calls = %v, want republish then set", got)
		}
		if st.republishedHead != sha('a') || st.republishedTarget != "main" {
			t.Errorf("republished %s onto %s, want this run's head and target", st.republishedHead, st.republishedTarget)
		}
		// What the review was given (read, size, cut, blocks) stays; the
		// result is the new one.
		want := []store.CIJobResult{
			{Name: "test", Result: "passed", Read: "log", Size: 120, Cut: true, Blocks: true},
			{Name: "cycode-scan", Result: "passed", Read: "status"},
		}
		if !reflect.DeepEqual(st.stored, want) {
			t.Errorf("stored %+v, want %+v", st.stored, want)
		}
		if !reflect.DeepEqual(f.reads, []bool{false}) {
			t.Errorf("reads (withText) = %v, want one status-only read", f.reads)
		}
		if !engineWoken(e) {
			t.Errorf("the publisher wasn't woken")
		}
	})

	t.Run("nothing changed", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republish: true}
		f := &ciForge{snap: snapshot(true, ci.Job{Result: ci.Failed, Ended: true}, ci.Job{Result: ci.Running})}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if got := st.Calls(); len(got) != 0 {
			t.Errorf("store calls = %v, want none", got)
		}
	})

	t.Run("a failed text read is kept", func(t *testing.T) {
		// The log couldn't be read at dispatch: a status-only read says
		// nothing about that, so the job stays unreadable.
		textFailed := store.CIJobResult{Name: "test", Result: "unreadable", Reason: "error", Read: "log", Blocks: true, TextFailed: true}
		e, _ := ciEngine()
		st := &memCI{republish: true}
		f := &ciForge{snap: snapshot(true, ci.Job{Result: ci.Failed, Ended: true}, ci.Job{Result: ci.Running})}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(textFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if got := st.Calls(); len(got) != 0 {
			t.Errorf("store calls = %v, want none", got)
		}

		// When another job changes, the kept entry is written as it was.
		st = &memCI{republish: true}
		f = &ciForge{snap: snapshot(true, ci.Job{Result: ci.Running}, ci.Job{Result: ci.Passed, Ended: true})}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(textFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		want := []store.CIJobResult{textFailed, {Name: "cycode-scan", Result: "passed", Read: "status"}}
		if !reflect.DeepEqual(st.stored, want) {
			t.Errorf("stored %+v, want %+v", st.stored, want)
		}

		// A log job read as passed turns passed: a passed job's log is never
		// read, so nothing the review lacked is lost.
		st = &memCI{republish: true}
		f = &ciForge{snap: snapshot(true, ci.Job{Result: ci.Passed, Ended: true}, ci.Job{Result: ci.Running})}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(textFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		want = []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Blocks: true}, scanRunning}
		if !reflect.DeepEqual(st.stored, want) {
			t.Errorf("stored %+v, want %+v", st.stored, want)
		}
	})

	t.Run("a failed republish stores nothing", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republErr: errors.New("db down")}
		f := &ciForge{snap: read}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err == nil {
			t.Fatal("checkCI = nil, want the store error")
		}
		if st.setCalled {
			t.Errorf("the snapshot was stored although the review wasn't decided again")
		}
	})

	t.Run("not the newest review any more", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republish: false}
		f := &ciForge{snap: read}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if st.setCalled {
			t.Errorf("the snapshot was stored on a review that isn't re-decided")
		}
	})

	t.Run("superseded meanwhile", func(t *testing.T) {
		e, logs := ciEngine()
		st := &memCI{republish: true, setErr: store.ErrRunGone}
		f := &ciForge{snap: read}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err != nil {
			t.Fatalf("checkCI = %v, want a gone run skipped quietly", err)
		}
		if strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("a gone run was logged as trouble:\n%s", logs.String())
		}
	})

	t.Run("the repository chooses no jobs any more", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republish: true}
		f := &ciForge{snap: read}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), nil); err != nil {
			t.Fatal(err)
		}
		if len(f.reads) != 0 || len(st.Calls()) != 0 {
			t.Errorf("reads %d, store calls %v; want none", len(f.reads), st.Calls())
		}
	})

	t.Run("a read error", func(t *testing.T) {
		e, _ := ciEngine()
		st := &memCI{republish: true}
		f := &ciForge{err: errors.New("gitlab: 502")}
		if err := e.checkCI(context.Background(), st, f, Platform{}, publishedRun(testFailed, scanRunning), ciJobsSet.Jobs); err == nil {
			t.Fatal("checkCI = nil, want the read error")
		}
		if len(st.Calls()) != 0 {
			t.Errorf("store calls = %v, want none", st.Calls())
		}
	})
}

// A review that waits to be published is decided again like a published one: a
// CI event can come before the publish that the last one asked for.
func TestCheckCIRedecidesReported(t *testing.T) {
	stored := store.CIJobResult{Name: "test", Result: "passed", Read: "log", Blocks: true}
	run := publishedRun(stored)
	run.State = store.Reported
	for _, tc := range []struct {
		name  string
		read  ci.Result
		calls []string
	}{
		{"a result changed", ci.Failed, []string{"republish", "set"}},
		{"nothing changed", ci.Passed, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := ciEngine()
			st := &memCI{republish: true}
			f := &ciForge{snap: snapshot(true, ci.Job{Result: tc.read, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})}
			if err := e.checkCI(context.Background(), st, f, Platform{}, run, ciJobsSet.Jobs); err != nil {
				t.Fatal(err)
			}
			if got := st.Calls(); !reflect.DeepEqual(got, tc.calls) {
				t.Fatalf("store calls = %v, want %v", got, tc.calls)
			}
			if tc.calls != nil && (len(st.stored) != 1 || st.stored[0].Result != string(tc.read)) {
				t.Errorf("stored %+v, want the job %s", st.stored, tc.read)
			}
			if len(f.reads) != 1 {
				t.Errorf("%d reads, want 1", len(f.reads))
			}
		})
	}
	// An API review has no CI.
	run.Kind = store.KindAPI
	e, _ := ciEngine()
	st, f := &memCI{republish: true}, &ciForge{}
	if err := e.checkCI(context.Background(), st, f, Platform{}, run, ciJobsSet.Jobs); err != nil || len(st.Calls()) != 0 || len(f.reads) != 0 {
		t.Errorf("an API review: %v, store calls %v, %d reads; want none", err, st.Calls(), len(f.reads))
	}
}

// A review that is not done yet takes a job's new result into its snapshot, which
// its publish decides with. It is not put back to be published: it has no result.
func TestCheckCIUpdatesAReviewUnderWay(t *testing.T) {
	stored := store.CIJobResult{Name: "test", Result: "passed", Read: "log", Size: 30, Cut: true, Blocks: true}
	failed := stored
	failed.Result = "failed"
	states := map[string]func(*store.Run){
		"running":                   func(r *store.Run) { r.State = store.Running },
		"queued again":              func(r *store.Run) { r.State = store.Queued },
		"waiting for its reviewers": func(r *store.Run) { r.State, r.SkipReason = store.Waiting, store.WaitReviewers },
	}
	for state, set := range states {
		run := ciRun()
		run.CIJobs = []store.CIJobResult{stored}
		set(&run)
		for _, tc := range []struct {
			name   string
			read   ci.Result
			setErr error
			calls  []string
			fails  bool
		}{
			{name: "a job failed", read: ci.Failed, calls: []string{"set"}},
			{name: "nothing changed", read: ci.Passed},
			{name: "superseded meanwhile", read: ci.Failed, setErr: store.ErrRunGone, calls: []string{"set"}},
			{name: "the store fails", read: ci.Failed, setErr: errors.New("boom"), calls: []string{"set"}, fails: true},
		} {
			t.Run(state+", "+tc.name, func(t *testing.T) {
				e, _ := ciEngine()
				st := &memCI{republish: true, setErr: tc.setErr}
				f := &ciForge{snap: snapshot(true, ci.Job{Result: tc.read, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})}
				if err := e.checkCI(context.Background(), st, f, Platform{}, run, ciJobsSet.Jobs); (err != nil) != tc.fails {
					t.Fatalf("checkCI = %v, want an error: %v", err, tc.fails)
				}
				if got := st.Calls(); !reflect.DeepEqual(got, tc.calls) {
					t.Fatalf("store calls = %v, want %v", got, tc.calls)
				}
				if tc.calls != nil && !reflect.DeepEqual(st.stored, []store.CIJobResult{failed}) {
					t.Errorf("stored %+v, want %+v", st.stored, failed)
				}
				if !reflect.DeepEqual(f.reads, []bool{false}) {
					t.Errorf("reads (withText) = %v, want one status-only read", f.reads)
				}
			})
		}
	}

	// A read that fails is an error, so the event is checked again.
	run := ciRun()
	run.CIJobs = []store.CIJobResult{stored}
	e, _ := ciEngine()
	st := &memCI{}
	if err := e.checkCI(context.Background(), st, &ciForge{err: errors.New("down")}, Platform{}, run, ciJobsSet.Jobs); err == nil || len(st.Calls()) != 0 {
		t.Errorf("a failed read: %v, store calls %v; want an error and no call", err, st.Calls())
	}
}

// The CI jobs are read once more just before an approval, status only, and the
// run takes a result that changed. Only a blocking job is worth the read.
func TestConfirmCI(t *testing.T) {
	passed := store.CIJobResult{Name: "test", Result: "passed", Read: "log", Size: 30, Cut: true, Blocks: true}
	failed, running, advisory := passed, passed, passed
	failed.Result, running.Result, advisory.Blocks = "failed", "running", false
	unreadable, noText := passed, passed
	unreadable.Result, unreadable.Reason = "unreadable", "error"
	noText.Name, noText.Result, noText.Reason, noText.TextFailed = "scan", "unreadable", "error", true
	const last = store.MaxPublishAttempts - 1
	read := func(r ci.Result) *ciForge {
		return &ciForge{snap: snapshot(true, ci.Job{Result: r, Ended: r != ci.Running}, ci.Job{Result: ci.Passed, Ended: true})}
	}
	shortApproveBudget(t, 50*time.Millisecond)

	for _, tc := range []struct {
		name   string
		stored []store.CIJobResult
		jobs   []store.CIJob
		forge  *ciForge
		setErr error
		tries  int                 // failed publishes before this one
		want   []store.CIJobResult // of the returned run; nil on an error
		reads  int
		sets   int
		fails  bool
	}{
		{name: "still passed", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: read(ci.Passed), want: []store.CIJobResult{passed}, reads: 1},
		{name: "failed meanwhile", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: read(ci.Failed), want: []store.CIJobResult{failed}, reads: 1, sets: 1},
		{name: "runs again", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: read(ci.Running), want: []store.CIJobResult{running}, reads: 1, sets: 1},
		{name: "the read fails", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: &ciForge{err: errors.New("down")}, reads: 1, fails: true},
		{name: "the read is too slow", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: &ciForge{slow: time.Minute}, reads: 1, fails: true},
		{name: "the read fails before the last try", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: &ciForge{err: errors.New("down")}, tries: last - 1, reads: 1, fails: true},
		{name: "the read fails on the last try", stored: []store.CIJobResult{passed, noText}, jobs: ciJobsSet.Jobs, forge: &ciForge{err: errors.New("down")}, tries: last, want: []store.CIJobResult{unreadable, noText}, reads: 1, sets: 1},
		{name: "too slow on the last try", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: &ciForge{slow: time.Minute}, tries: last, want: []store.CIJobResult{unreadable}, reads: 1, sets: 1},
		{name: "the store fails", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: read(ci.Failed), setErr: errors.New("boom"), reads: 1, sets: 1, fails: true},
		{name: "superseded meanwhile", stored: []store.CIJobResult{passed}, jobs: ciJobsSet.Jobs, forge: read(ci.Failed), setErr: store.ErrRunGone, reads: 1, sets: 1, fails: true},
		{name: "no blocking job", stored: []store.CIJobResult{advisory}, jobs: ciJobsSet.Jobs, forge: read(ci.Failed), want: []store.CIJobResult{advisory}},
		{name: "no snapshot", jobs: ciJobsSet.Jobs, forge: read(ci.Failed)},
		{name: "no jobs chosen any more", stored: []store.CIJobResult{passed}, forge: read(ci.Failed), want: []store.CIJobResult{passed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := ciEngine()
			st := &memCI{setErr: tc.setErr}
			run := ciRun()
			run.State, run.CIJobs, run.Attempts = store.Reported, tc.stored, tc.tries
			got, err := e.confirmCI(context.Background(), st, Platform{Forge: tc.forge}, run, tc.jobs)
			if (err != nil) != tc.fails {
				t.Fatalf("confirmCI = %v, want an error: %v", err, tc.fails)
			}
			if !tc.fails && !reflect.DeepEqual(got.CIJobs, tc.want) {
				t.Errorf("CI jobs = %+v, want %+v", got.CIJobs, tc.want)
			}
			if len(tc.forge.reads) != tc.reads || slices.Contains(tc.forge.reads, true) {
				t.Errorf("reads (withText) = %v, want %d status-only", tc.forge.reads, tc.reads)
			}
			if n := len(st.Calls()); n != tc.sets {
				t.Errorf("store calls = %v, want %d", st.Calls(), tc.sets)
			}
			if tc.sets == 1 && tc.setErr == nil && !reflect.DeepEqual(st.stored, tc.want) {
				t.Errorf("stored %+v, want %+v", st.stored, tc.want)
			}
		})
	}

	// A shutdown during the last try is no failed read: the run stays as it is.
	gone, stop := context.WithCancel(context.Background())
	stop()
	e, _ := ciEngine()
	run := ciRun()
	run.CIJobs, run.Attempts = []store.CIJobResult{passed}, last
	st := &memCI{}
	if _, err := e.confirmCI(gone, st, Platform{Forge: &ciForge{slow: time.Minute}}, run, ciJobsSet.Jobs); err == nil || len(st.Calls()) != 0 {
		t.Errorf("a shutdown on the last try: %v, store calls %v; want an error and no call", err, st.Calls())
	}

	// A platform whose CI can't be read has nothing to ask.
	if got, err := e.confirmCI(context.Background(), &memCI{}, Platform{Forge: &noCIForge{}}, run, ciJobsSet.Jobs); err != nil || !reflect.DeepEqual(got, run) {
		t.Errorf("a platform with no CI: %+v, %v; want the run as it was", got, err)
	}
}

// The reads before the approvals of one instance share their time in a publish
// pass. When it is used up, no request is sent, and the other instances don't
// notice. A run that did not get the full time for itself has errNoCITime, which
// counts no try.
func TestConfirmCISharesItsTime(t *testing.T) {
	const last = store.MaxPublishAttempts - 1
	passed := store.CIJobResult{Name: "test", Result: "passed", Read: "log", Blocks: true}
	advisory, unreadable := passed, passed
	advisory.Blocks = false
	unreadable.Result, unreadable.Reason = "unreadable", "error"
	works := func() *ciForge {
		return &ciForge{snap: snapshot(true, ci.Job{Result: ci.Passed, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})}
	}
	runOf := func(instance string, tries int, job store.CIJobResult) store.Run {
		run := ciRun()
		run.State, run.MR.Instance, run.Attempts, run.CIJobs = store.Reported, instance, tries, []store.CIJobResult{job}
		return run
	}
	ctx := context.Background()

	t.Run("a slow instance", func(t *testing.T) {
		shortApproveBudget(t, 50*time.Millisecond)
		e, _ := ciEngine()
		st, slow, other := &memCI{}, &ciForge{slow: time.Minute}, works()
		main := Platform{Forge: slow}

		begin := time.Now()
		_, err := e.confirmCI(ctx, st, main, runOf("main", 0, passed), ciJobsSet.Jobs)
		if took := time.Since(begin); err == nil || errors.Is(err, errNoCITime) || took < ciApproveBudget || took > slow.slow/2 {
			t.Errorf("the first read: %v after %v, want an error that counts after about %v", err, took, ciApproveBudget)
		}
		// Also on the last try: the jobs don't get unreadable.
		for _, tries := range []int{0, last} {
			if _, err := e.confirmCI(ctx, st, main, runOf("main", tries, passed), ciJobsSet.Jobs); !errors.Is(err, errNoCITime) {
				t.Errorf("a run with no time left, after %d tries: %v, want %v", tries, err, errNoCITime)
			}
		}
		if len(slow.reads) != 1 || len(st.Calls()) != 0 {
			t.Errorf("%d reads, store calls %v; want 1 read and no call", len(slow.reads), st.Calls())
		}
		if _, err := e.confirmCI(ctx, st, Platform{Forge: other}, runOf("other", 0, passed), ciJobsSet.Jobs); err != nil || len(other.reads) != 1 {
			t.Errorf("the other instance: %v after %d reads, want no error after 1", err, len(other.reads))
		}

		// What needs no read needs no time.
		spent := e.ciSpent["main"]
		for name, tc := range map[string]struct {
			plat Platform
			job  store.CIJobResult
			jobs []store.CIJob
		}{
			"no blocking job":         {main, advisory, ciJobsSet.Jobs},
			"no jobs chosen any more": {main, passed, nil},
			"no reader":               {Platform{Forge: &noCIForge{}}, passed, ciJobsSet.Jobs},
		} {
			if _, err := e.confirmCI(ctx, st, tc.plat, runOf("main", 0, tc.job), tc.jobs); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if e.ciSpent["main"] != spent {
			t.Errorf("runs that read nothing took %v", e.ciSpent["main"]-spent)
		}

		// A shutdown is no failed read, also with no time left.
		gone, stop := context.WithCancel(ctx)
		stop()
		if _, err := e.confirmCI(gone, st, main, runOf("main", last, passed), ciJobsSet.Jobs); err == nil || len(st.Calls()) != 0 {
			t.Errorf("a shutdown on the last try: %v, store calls %v; want an error and no call", err, st.Calls())
		}
		if len(slow.reads) != 1 {
			t.Errorf("%d reads, want 1", len(slow.reads))
		}

		// The next pass: the first run has the full time again, so this is its
		// last try.
		e.ciSpent = nil
		got, err := e.confirmCI(ctx, st, main, runOf("main", last, passed), ciJobsSet.Jobs)
		if want := []store.CIJobResult{unreadable}; err != nil || !reflect.DeepEqual(got.CIJobs, want) || !reflect.DeepEqual(st.stored, want) {
			t.Errorf("the last try: %+v, %v, stored %+v; want %+v", got.CIJobs, err, st.stored, want)
		}
		if len(slow.reads) != 2 {
			t.Errorf("%d reads after the next pass, want 2", len(slow.reads))
		}
	})

	t.Run("a read gets what is left", func(t *testing.T) {
		shortApproveBudget(t, time.Hour)
		e, _ := ciEngine()
		works := works()
		works.slow = 10 * time.Millisecond
		if _, err := e.confirmCI(ctx, &memCI{}, Platform{Forge: works}, runOf("main", 0, passed), ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if e.ciSpent["main"] < works.slow {
			t.Errorf("a read of %v that worked counts for %v", works.slow, e.ciSpent["main"])
		}

		for _, tries := range []int{0, last} {
			e.ciSpent["main"] = ciApproveBudget - 50*time.Millisecond
			st, slow := &memCI{}, &ciForge{slow: time.Minute}
			if _, err := e.confirmCI(ctx, st, Platform{Forge: slow}, runOf("main", tries, passed), ciJobsSet.Jobs); !errors.Is(err, errNoCITime) || len(slow.reads) != 1 || len(st.Calls()) != 0 {
				t.Errorf("a read with little time left, after %d tries: %v after %d reads, store calls %v; want it cut off, and no call", tries, err, len(slow.reads), st.Calls())
			}
			if e.ciSpent["main"] < ciApproveBudget {
				t.Errorf("a read that was cut off left %v", ciApproveBudget-e.ciSpent["main"])
			}
		}
	})

	// Less than the full time excuses only a read that this time cut off.
	t.Run("a read that fails for another reason", func(t *testing.T) {
		shortApproveBudget(t, time.Hour)
		for name, tc := range map[string]struct {
			forge *ciForge
			left  time.Duration
		}{
			"a 403":               {&ciForge{err: &gitlab.APIError{Status: http.StatusForbidden}}, time.Minute},
			"a 404":               {&ciForge{err: forge.ErrNotFound}, time.Minute},
			"its own limit":       {&ciForge{err: context.DeadlineExceeded}, time.Minute},
			"a 5xx, tried again":  {&ciForge{slow: time.Minute, cutErr: &gitlab.APIError{Status: http.StatusBadGateway}}, 50 * time.Millisecond},
			"a 5xx for the token": {&ciForge{slow: time.Minute, cutErr: &github.InstallationError{Status: http.StatusBadGateway}}, 50 * time.Millisecond},
		} {
			e, _ := ciEngine()
			e.ciSpent = map[string]time.Duration{"main": ciApproveBudget - tc.left}
			if _, err := e.confirmCI(ctx, &memCI{}, Platform{Forge: tc.forge}, runOf("main", 0, passed), ciJobsSet.Jobs); err == nil || errors.Is(err, errNoCITime) {
				t.Errorf("%s: %v, want an error that counts", name, err)
			}
			e.ciSpent["main"] = ciApproveBudget - tc.left
			st := &memCI{}
			if _, err := e.confirmCI(ctx, st, Platform{Forge: tc.forge}, runOf("main", last, passed), ciJobsSet.Jobs); err != nil || !reflect.DeepEqual(st.stored, []store.CIJobResult{unreadable}) {
				t.Errorf("%s on the last try: %v, stored %+v; want the job unreadable", name, err, st.stored)
			}
		}
		// The engine stops: that is not our limit, whatever the client says.
		gone, stop := context.WithCancel(ctx)
		stop()
		e, _ := ciEngine()
		e.ciSpent = map[string]time.Duration{"main": time.Second}
		stopped := &ciForge{slow: time.Minute, cutErr: context.DeadlineExceeded}
		if _, err := e.confirmCI(gone, &memCI{}, Platform{Forge: stopped}, runOf("main", 0, passed), ciJobsSet.Jobs); err == nil || errors.Is(err, errNoCITime) {
			t.Errorf("a shutdown: %v, want the error of the read", err)
		}
	})

	// The clients say in their own ways that no answer came in time.
	t.Run("the real clients", func(t *testing.T) {
		shortApproveBudget(t, time.Hour)
		hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
		gl, suites, mint := newFakeGitLab(t), newFakeGitHub(t), newFakeGitHub(t)
		gl.Handle(http.MethodGet, "/projects/7/pipelines", hang)
		suites.Handle(http.MethodGet, ghRepoAPI+"/commits/"+sha('a')+"/check-suites", hang)
		mint.Handle(http.MethodPost, "/app/installations/55/access_tokens", hang)
		gitHub := func(f *fakeGitHub) forge.Forge {
			return githubforge.NewForge(f.app(t, ghReviewApp), ghReviewBot, "pergent-review",
				githubforge.ReposFunc(func(context.Context, int64) (githubforge.Repo, error) {
					return githubforge.Repo{Owner: "acme", Name: "gadgets", InstallationID: ghInstallation}, nil
				}))
		}
		for name, f := range map[string]forge.Forge{
			"GitLab":              gitlabforge.NewForge(gl.Client(testReviewToken), gitlab.User{ID: 100, Username: "pergent-review"}),
			"GitHub":              gitHub(suites),
			"the token of GitHub": gitHub(mint),
		} {
			e, _ := ciEngine()
			e.ciSpent = map[string]time.Duration{"main": ciApproveBudget - 200*time.Millisecond}
			if _, err := e.confirmCI(ctx, &memCI{}, Platform{Forge: f}, runOf("main", last, passed), ciJobsSet.Jobs); !errors.Is(err, errNoCITime) {
				t.Errorf("%s: %v, want %v", name, err, errNoCITime)
			}
		}
	})
}

// A run in any other state is left alone.
func TestCheckCILeavesOtherRuns(t *testing.T) {
	for _, r := range []store.Run{
		func() store.Run { r := ciRun(); r.State, r.SkipReason = store.Waiting, store.WaitUntrusted; return r }(),
		func() store.Run { r := ciRun(); r.State = store.Superseded; return r }(),
		func() store.Run { r := ciRun(); r.State = store.Queued; return r }(),
	} {
		e, _ := ciEngine()
		st := &memCI{released: true, republish: true}
		f := &ciForge{snap: snapshot(true, ci.Job{Result: ci.Passed, Ended: true}, ci.Job{Result: ci.Passed, Ended: true})}
		if err := e.checkCI(context.Background(), st, f, Platform{}, r, ciJobsSet.Jobs); err != nil {
			t.Fatal(err)
		}
		if len(st.Calls()) != 0 || len(f.reads) != 0 {
			t.Errorf("%s/%s: store calls %v, reads %d; want none", r.State, r.SkipReason, st.Calls(), len(f.reads))
		}
	}
}

// The published reviews are checked again on every ciRecheckEvery-th sweep,
// the first (at start) included.
func TestCISweepRechecksEveryFifth(t *testing.T) {
	e, _ := ciEngine()
	var got []bool
	for range 11 {
		got = append(got, e.ciSweepRechecks())
	}
	want := []bool{true, false, false, false, false, true, false, false, false, false, true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rechecks = %v, want %v", got, want)
	}
}

// A sweep stops at its budget: the run being checked is cut off, the rest is
// left for the next sweep, and running out of time is no error.
func TestCISweepStopsAtBudget(t *testing.T) {
	old := ciSweepBudget
	ciSweepBudget = 50 * time.Millisecond
	t.Cleanup(func() { ciSweepBudget = old })
	e, logs := ciEngine()
	runs := []store.Run{ciRun(), ciRun(), ciRun()}
	runs[1].ID, runs[2].ID = "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	var checked []string
	all := e.sweepCIRuns(context.Background(), runs, func(ctx context.Context, r store.Run) error {
		checked = append(checked, r.ID)
		<-ctx.Done() // a platform call that hangs until the budget ends
		return ctx.Err()
	})
	if all {
		t.Error("a sweep out of time says that it checked all runs")
	}
	if len(checked) != 1 {
		t.Errorf("checked %v, want only the first run", checked)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a sweep out of time was logged as an error:\n%s", logs.String())
	}
}

// A run's failure is logged as an error and the sweep goes on; a shutdown
// stops it quietly.
func TestCISweepLogsFailuresAndStopsOnShutdown(t *testing.T) {
	e, logs := ciEngine()
	runs := []store.Run{ciRun(), ciRun()}
	var n int
	all := e.sweepCIRuns(context.Background(), runs, func(context.Context, store.Run) error {
		n++
		if n == 1 {
			return errors.New("gitlab: 502")
		}
		return nil
	})
	if all {
		t.Error("a sweep with a failed check says that it checked all runs")
	}
	if n != 2 || !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("checked %d runs, logs:\n%s; want both checked and the failures logged", n, logs.String())
	}

	e, logs = ciEngine()
	ctx, cancel := context.WithCancel(context.Background())
	n = 0
	e.sweepCIRuns(ctx, runs, func(context.Context, store.Run) error {
		n++
		cancel()
		return context.Canceled
	})
	if n != 1 || strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("checked %d runs, logs:\n%s; want one, quietly", n, logs.String())
	}
}

// Only a sweep that checked every run says so, also when there was none.
func TestCISweepSaysThatItCheckedAll(t *testing.T) {
	e, _ := ciEngine()
	for _, runs := range [][]store.Run{nil, {ciRun(), ciRun()}} {
		if !e.sweepCIRuns(context.Background(), runs, func(context.Context, store.Run) error { return nil }) {
			t.Errorf("a sweep of %d runs says that it did not check them all", len(runs))
		}
	}
}

// The sweep checks a published review again only when a job that didn't pass
// may still change: one whose report read failed is kept as it is, and one
// whose log read failed can still turn passed.
func TestCISweepWorth(t *testing.T) {
	textFailed := store.CIJobResult{Name: "scan", Result: "unreadable", Reason: "error", Read: "report", Blocks: true, TextFailed: true}
	logFailed := store.CIJobResult{Name: "test", Result: "unreadable", Reason: "error", Read: "log", Blocks: true, TextFailed: true}
	passed := store.CIJobResult{Name: "cycode-scan", Result: "passed", Read: "status"}
	failed := store.CIJobResult{Name: "lint", Result: "failed", Read: "status"}
	for _, tc := range []struct {
		name string
		jobs []store.CIJobResult
		want bool
	}{
		{"only failed report reads left", []store.CIJobResult{textFailed, passed}, false},
		{"a failed log read", []store.CIJobResult{logFailed, passed}, true},
		{"a failed job too", []store.CIJobResult{textFailed, passed, failed}, true},
		{"a failed job", []store.CIJobResult{failed}, true},
		{"all passed", []store.CIJobResult{passed}, false},
	} {
		if got := ciSweepWorth(tc.jobs); got != tc.want {
			t.Errorf("%s: ciSweepWorth = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A failed text read is sticky, except a log job that a status-only read
// finds passed.
func TestMergeCITextFailed(t *testing.T) {
	logFailed := store.CIJobResult{Name: "test", Result: "unreadable", Reason: "error", Read: "log", Blocks: true, Size: 0, TextFailed: true}
	reportFailed := store.CIJobResult{Name: "scan", Result: "unreadable", Reason: "error", Read: "report", Blocks: true, TextFailed: true}
	for _, tc := range []struct {
		name   string
		stored store.CIJobResult
		read   string
		want   store.CIJobResult
		change bool
	}{
		{"log, passed", logFailed, "passed", store.CIJobResult{Name: "test", Result: "passed", Read: "log", Blocks: true}, true},
		{"log, failed", logFailed, "failed", logFailed, false},
		{"log, running", logFailed, "running", logFailed, false},
		{"report, passed", reportFailed, "passed", reportFailed, false},
	} {
		got, changed := mergeCI([]store.CIJobResult{tc.stored}, []store.CIJobResult{{Name: tc.stored.Name, Result: tc.read, Read: tc.stored.Read}})
		if changed != tc.change || !reflect.DeepEqual(got, []store.CIJobResult{tc.want}) {
			t.Errorf("%s: mergeCI = %+v, %v; want %+v, %v", tc.name, got, changed, tc.want, tc.change)
		}
	}
}
