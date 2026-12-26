package engine

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// [CI] These need the test database, like every test that builds a testEnv.

// ciTestLog is the end of the test job's log.
const ciTestLog = "--- FAIL: TestWidget (0.01s)\nwidget_test.go:12: got 1, want 2\n"

// ciEnv is a GitLab environment whose repository waits up to 30 minutes for
// its job test (log read, blocking). Merge request 3 accepts statuses and
// notes.
func ciEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	env.Engine.Config.Repositories[0].CIJobs = &store.CIJobs{WaitSeconds: 1800, Jobs: []store.CIJob{
		{Name: "test", Read: "log", BlocksApproval: true},
	}}
	env.GitLab.Reply(http.MethodPost, notesPath(3), http.StatusCreated, `{"id": 900}`)
	return env
}

// serveCI serves one pipeline on head (pipeline status pipe) whose job test
// has status job, with ciTestLog as its log.
func serveCI(env *testEnv, head, pipe, job string) {
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines", http.StatusOK,
		fmt.Sprintf(`[{"id":1,"sha":%q,"ref":"feature","status":%q}]`, head, pipe))
	env.GitLab.Reply(http.MethodGet, mrPath(3)+"/pipelines", http.StatusOK, `[]`)
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines/1/jobs", http.StatusOK,
		fmt.Sprintf(`[{"id":5,"name":"test","status":%q}]`, job))
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines/1/bridges", http.StatusOK, `[]`)
	env.GitLab.Handle(http.MethodGet, "/projects/7/jobs/5/trace", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(ciTestLog))
	})
}

// publishPassed publishes a review of head on merge request 3 whose job test
// passed. No sweep looks at such a review again, only a CI event.
func publishPassed(t *testing.T, env *testEnv, head string) string {
	t.Helper()
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	return id
}

// ciChanged reports a CI change of head to e, as a webhook does.
func ciChanged(t *testing.T, e *Engine, head string) {
	t.Helper()
	if err := e.CIChanged(context.Background(), testInstance, testProjectPath, head); err != nil {
		t.Fatalf("CIChanged: %v", err)
	}
}

// ciTurn is one turn of the loop for a CI event. It fails when nothing woke
// the loop.
func ciTurn(t *testing.T, ctx context.Context, e *Engine) {
	t.Helper()
	select {
	case <-e.ciCh():
	default:
		t.Fatal("the loop is not woken for a CI event")
	}
	e.checkNextCIEvent(ctx)
}

// storedCIEvents are the CI events in the database, due or not.
func storedCIEvents(t *testing.T, env *testEnv) []store.CIEvent {
	t.Helper()
	var out []store.CIEvent
	fateDB(t, env, func(conn *pgx.Conn) {
		rows, err := conn.Query(env.ctx, `SELECT instance, project, head, mr_iid, seq, tries FROM ci_events ORDER BY mr_iid, head`)
		if err != nil {
			t.Fatal(err)
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ev store.CIEvent, err error) {
			err = row.Scan(&ev.Instance, &ev.Project, &ev.Head, &ev.IID, &ev.Seq, &ev.Tries)
			return ev, err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	return out
}

// makeCIEventsDue ends the wait of the events whose check failed.
func makeCIEventsDue(t *testing.T, env *testEnv) {
	t.Helper()
	fateDB(t, env, func(conn *pgx.Conn) {
		if _, err := conn.Exec(env.ctx, `UPDATE ci_events SET next_try = now()`); err != nil {
			t.Fatal(err)
		}
	})
}

// wantDueCIEvent fails unless want is the only event, and it is due.
func wantDueCIEvent(t *testing.T, env *testEnv, want store.CIEvent) {
	t.Helper()
	if got := storedCIEvents(t, env); len(got) != 1 || got[0] != want {
		t.Fatalf("stored CI events = %+v, want only %+v\n%s", got, want, env.Logs())
	}
	if _, due, err := env.Store.NextCIEvent(env.ctx); err != nil || !due {
		t.Fatalf("the event is due = %v, %v; want true", due, err)
	}
}

// wantCIHeld checks run id waits for CI, with no Job.
func wantCIHeld(t *testing.T, env *testEnv, id string) store.Run {
	t.Helper()
	r := env.Run(id)
	if r.State != store.Waiting || r.SkipReason != store.WaitCIPending {
		t.Fatalf("run = %s/%q, want waiting/%s; logs:\n%s", r.State, r.SkipReason, store.WaitCIPending, env.Logs())
	}
	if jobs := env.Jobs(); len(jobs) != 0 {
		t.Fatalf("%d jobs were created", len(jobs))
	}
	return r
}

// ciFile is the ci-results.md the Job of run id was given ("" when none).
func ciFile(env *testEnv, id string) string { return env.ConfigMap(id).Data["ci-results.md"] }

// A push waits while its chosen job runs: no Job, the CI pending status and
// the deadline. The sweep releases it once the job ended, and the review gets
// the job's result and log.
func TestCIWaitHoldsThenReleasesWhenDone(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)

	r := wantCIHeld(t, env, id)
	if want := r.CreatedAt.Add(30 * time.Minute); r.CIDeadline == nil || !r.CIDeadline.Equal(want) {
		t.Errorf("deadline = %v, want %v", r.CIDeadline, want)
	}
	if got := statusesOf(t, env, head); len(got) != 1 || got[0] != "pending: Waiting for CI: test" {
		t.Errorf("statuses = %v", got)
	}
	if n := len(notes(env, 3)); n != 0 {
		t.Errorf("%d notes, want none", n)
	}

	// Still running: the sweep leaves it.
	env.Engine.sweepCI(env.ctx)
	wantCIHeld(t, env, id)

	serveCI(env, head, "failed", "failed")
	env.Engine.sweepCI(env.ctx)
	r = env.Run(id)
	if r.State != store.Queued || !r.CIChecked {
		t.Fatalf("after the sweep run = %s (ci_checked %v), want queued and checked; logs:\n%s", r.State, r.CIChecked, env.Logs())
	}
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	file := ciFile(env, id)
	if !strings.Contains(file, "## test: failed (blocks approval)") || !strings.Contains(file, "got 1, want 2") {
		t.Errorf("ci-results.md = %q", file)
	}
	r = env.Run(id)
	if len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" || r.CIJobs[0].Size == 0 {
		t.Errorf("snapshot = %+v", r.CIJobs)
	}
	if strings.Contains(env.Logs(), "got 1, want 2") {
		t.Errorf("CI text reached the log:\n%s", env.Logs())
	}
}

// The deadline releases a run whose job never ends, and the review sees the
// job as running.
func TestCIDeadlineReleases(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)

	env.SetNow(env.Now().Add(31 * time.Minute))
	env.GitLab.Reset()
	env.Engine.sweepCI(env.ctx)
	if r := env.Run(id); r.State != store.Queued {
		t.Fatalf("run = %s, want queued; logs:\n%s", r.State, env.Logs())
	}
	// Past the deadline the sweep doesn't read CI.
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n != 0 {
		t.Errorf("the sweep read CI %d times past the deadline", n)
	}
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if file := ciFile(env, id); !strings.Contains(file, "## test: running (blocks approval)") {
		t.Errorf("ci-results.md = %q", file)
	}
}

// pergent.sh down past a run's deadline: the sweep at start releases it, and
// the first pass reviews it.
func TestCIDeadlinePassedWhileDownReleasesAtStart(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)
	env.SetNow(env.Now().Add(2 * time.Hour))

	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		env.Engine.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for env.Job(id) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the run past its deadline was not reviewed; run = %+v\n%s", env.Run(id), env.Logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// Emptying the repository's ci_jobs releases the runs that wait, and they
// review as without CI jobs.
func TestCIJobsEmptiedReleases(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)

	env.Engine.Config.Repositories[0].CIJobs = nil
	env.GitLab.Reset()
	env.Engine.sweepCI(env.ctx)
	if r := env.Run(id); r.State != store.Queued {
		t.Fatalf("run = %s, want queued; logs:\n%s", r.State, env.Logs())
	}
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if _, ok := env.ConfigMap(id).Data["ci-results.md"]; ok {
		t.Errorf("the Job got ci-results.md with no jobs chosen")
	}
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n != 0 {
		t.Errorf("CI was read %d times with no jobs chosen", n)
	}
}

// Start review skips the rest of the wait and uses the results there are.
func TestStartReviewSkipsCIWait(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)

	got, started, err := env.Store.StartRun(env.ctx, env.MRKey(3), testProjectPath, head, "main")
	if err != nil || !started || got != id {
		t.Fatalf("StartRun = %s, %v, %v", got, started, err)
	}
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if file := ciFile(env, id); !strings.Contains(file, "## test: running (blocks approval)") {
		t.Errorf("ci-results.md = %q", file)
	}
	if got := statusesOf(t, env, head); len(got) != 2 || got[0] != "pending: Waiting for CI: test" || got[1] != "running: "+runningDescription {
		t.Errorf("statuses = %v", got)
	}
}

// A new push supersedes a run waiting for CI, and the sweep never revives it.
func TestPushSupersedesCIPending(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)

	head2 := sha('c')
	servePush(env, head2)
	id2 := env.Enqueue(3, head2)
	if r := env.Run(id); r.State != store.Superseded {
		t.Fatalf("first head = %s, want superseded", r.State)
	}
	serveCI(env, head, "success", "success")
	env.Engine.sweepCI(env.ctx)
	if r := env.Run(id); r.State != store.Superseded {
		t.Errorf("after the sweep the first head = %s, want superseded", r.State)
	}
	if r := env.Run(id2); r.State != store.Queued {
		t.Errorf("second head = %s, want queued", r.State)
	}
}

// An untrusted author's run started by someone checks CI once: it waits for
// its jobs (not through postpone, again and again), and once released it is
// reviewed without another wait.
func TestStartedUntrustedRunChecksCIOnce(t *testing.T) {
	t.Parallel()
	head := sha('a')
	env := trustEnv(t, 3, head, 20)
	env.Engine.Config.Repositories[0].CIJobs = &store.CIJobs{WaitSeconds: 1800, Jobs: []store.CIJob{{Name: "test", Read: "status"}}}
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	if r := env.Run(id); r.State != store.Waiting || r.SkipReason != store.WaitUntrusted {
		t.Fatalf("run = %s/%q, want waiting for trust", r.State, r.SkipReason)
	}
	// The trust hold comes first: CI isn't read for a run nobody started.
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n != 0 {
		t.Errorf("CI was read %d times before the start", n)
	}

	if _, _, err := env.Store.StartRun(env.ctx, env.MRKey(3), testProjectPath, head, "main"); err != nil {
		t.Fatal(err)
	}
	dispatch(t, env)
	wantCIHeld(t, env, id)
	// Waiting, it is not claimed again.
	env.GitLab.Reset()
	dispatch(t, env)
	wantCIHeld(t, env, id)
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n != 0 {
		t.Errorf("a waiting run's CI was read %d times by the dispatcher", n)
	}

	serveCI(env, head, "success", "success")
	env.Engine.sweepCI(env.ctx)
	env.GitLab.Reset()
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if got := statusesOf(t, env, head); len(got) != 1 || got[0] != "running: "+runningDescription {
		t.Errorf("statuses after the release = %v, want only the running one", got)
	}
}

// With no jobs chosen a run is reviewed as before: no CI read, no CI file,
// no CI snapshot, the running status only.
func TestNoCIJobsUnchanged(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	head := sha('a')
	servePush(env, head)
	id := env.Enqueue(3, head)
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if _, ok := env.ConfigMap(id).Data["ci-results.md"]; ok {
		t.Errorf("the Job got ci-results.md")
	}
	for _, c := range env.Job(id).Spec.Template.Spec.Containers {
		for _, v := range c.Env {
			if v.Name == "PERGENT_CI_RESULTS" {
				t.Errorf("container %s has PERGENT_CI_RESULTS", c.Name)
			}
		}
	}
	for _, path := range []string{"/projects/7/pipelines", mrPath(3) + "/pipelines"} {
		if n := len(env.GitLab.Requests(http.MethodGet, path)); n != 0 {
			t.Errorf("GET %s %d times", path, n)
		}
	}
	r := env.Run(id)
	if r.CIJobs != nil || r.CIChecked {
		t.Errorf("run CI = %+v (checked %v), want none", r.CIJobs, r.CIChecked)
	}
	if got := statusesOf(t, env, head); len(got) != 1 || got[0] != "running: "+runningDescription {
		t.Errorf("statuses = %v", got)
	}
}

// When the inputs are too large for the CI results, the review goes on
// without them, with a warning; the snapshot is still recorded for the gate.
func TestCIResultsDroppedByFitWarns(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	// The skill leaves less room than the CI file needs.
	env.AddSkill("huge", string(bytes.Repeat([]byte("x"), inputs.ConfigMapLimit-40)))
	env.SetDefaultSkills("huge")
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "failed", "failed")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	if _, ok := env.ConfigMap(id).Data["ci-results.md"]; ok {
		t.Errorf("the Job got ci-results.md")
	}
	if !strings.Contains(env.Logs(), "reviewing without the CI job results") {
		t.Errorf("no warning; logs:\n%s", env.Logs())
	}
	if r := env.Run(id); len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Errorf("snapshot = %+v", r.CIJobs)
	}
}

// A published review whose blocking job failed is decided again when the job
// passes later: the run goes back to be published, with the new snapshot.
func TestCISweepRedecidesPublished(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "failed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "success", "success")
	env.Engine.sweepCI(env.ctx)
	r := env.Run(id)
	if r.State != store.Reported {
		t.Fatalf("run = %s, want reported to be decided again; logs:\n%s", r.State, env.Logs())
	}
	if want := []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}; len(r.CIJobs) != 1 || r.CIJobs[0] != want[0] {
		t.Errorf("snapshot = %+v, want %+v", r.CIJobs, want)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/jobs/5/trace")); n != 0 {
		t.Errorf("the re-check read the log %d times", n)
	}
}

// A published review whose only job that didn't pass failed its report read
// is not checked again by the sweep: a status-only read can't say the report
// could be read now.
func TestCISweepSkipsTextFailedOnly(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "unreadable", Reason: "error", Read: "report", Blocks: true, TextFailed: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "success", "success")
	env.Engine.sweepCI(env.ctx)
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines")); n != 0 {
		t.Errorf("CI was read %d times", n)
	}
	if r := env.Run(id); r.State != store.Published {
		t.Errorf("run = %s, want published", r.State)
	}
}

// A published review whose log job failed its log read is checked again by the
// sweep, and the job turns passed once it passes: a passed job's log is never
// read, so the review lacked nothing.
func TestCISweepFlipsTextFailedLog(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "unreadable", Reason: "error", Read: "log", Blocks: true, TextFailed: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "success", "success")
	env.Engine.sweepCI(env.ctx)
	r := env.Run(id)
	if r.State != store.Reported {
		t.Fatalf("run = %s, want reported to be decided again; logs:\n%s", r.State, env.Logs())
	}
	if len(r.CIJobs) != 1 || r.CIJobs[0].Result != "passed" || r.CIJobs[0].TextFailed {
		t.Errorf("snapshot = %+v, want passed with TextFailed cleared", r.CIJobs)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/jobs/5/trace")); n != 0 {
		t.Errorf("the re-check read the log %d times", n)
	}
}

// A CI event releases a waiting run at once, with no sweep.
func TestCIEventReleasesWaitingRun(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePush(env, head)
	serveCI(env, head, "running", "running")
	id := env.Enqueue(3, head)
	dispatch(t, env)
	wantCIHeld(t, env, id)

	serveCI(env, head, "success", "success")
	ciChanged(t, env.Engine, head)
	ciTurn(t, env.ctx, env.Engine)
	if r := env.Run(id); r.State != store.Queued || !r.CIChecked {
		t.Fatalf("run = %s (ci_checked %v), want queued and checked; logs:\n%s", r.State, r.CIChecked, env.Logs())
	}
}

// An all-passed published review is decided again by an event after a retried
// job fails: the sweep skips such a review, an event does not.
func TestCIEventRedecidesAllPassedPublished(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "failed", "failed")
	ciChanged(t, env.Engine, head)
	ciTurn(t, env.ctx, env.Engine)
	r := env.Run(id)
	if r.State != store.Reported {
		t.Fatalf("run = %s, want reported to be decided again; logs:\n%s", r.State, env.Logs())
	}
	if len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Errorf("snapshot = %+v, want failed", r.CIJobs)
	}
}

// A job of an all-passed review fails in a second run while the database is
// away. The approval must not stay: the event is checked again with the next
// sweep, which does not look at such a review by itself.
func TestCIEventRedecidesAfterAnOutage(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "failed", "failed")
	ciChanged(t, env.Engine, head)
	good := env.Engine.Store
	env.Engine.Store = closedStore(t)
	ciTurn(t, env.ctx, env.Engine)
	env.Engine.Store = good

	env.Engine.sweepCI(env.ctx)
	if r := env.Run(id); r.State != store.Published {
		t.Fatalf("run = %s after the sweep, want published: the sweep decided it, so the test proves nothing", r.State)
	}
	ciTurn(t, env.ctx, env.Engine)
	if r := env.Run(id); r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Fatalf("run = %s with CI %+v, want reported with the failed job; logs:\n%s", r.State, r.CIJobs, env.Logs())
	}
}

// A merged-results event names the merge request, whose head the run has.
func TestCIEventByMergeRequest(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	env.GitLab.SetMR(openMR(3, head))
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "failed", "failed")
	if err := env.Engine.CIChangedMR(env.ctx, "main", "acme/widgets", 3); err != nil {
		t.Fatal(err)
	}
	ciTurn(t, env.ctx, env.Engine)
	if r := env.Run(id); r.State != store.Reported {
		t.Fatalf("run = %s, want reported; logs:\n%s", r.State, env.Logs())
	}
}

// Events of one head, or of one merge request, are one row and one wake-up,
// and a webhook never waits for the loop.
func TestCIChangedCoalesces(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	e := env.Engine
	for range 20 {
		ciChanged(t, e, "abc")
	}
	if err := e.CIChanged(env.ctx, "main", "ACME/widgets", "abc"); err != nil { // the path's case doesn't matter
		t.Fatal(err)
	}
	for range 2 {
		if err := e.CIChangedMR(env.ctx, "main", "Acme/Widgets", 3); err != nil {
			t.Fatal(err)
		}
	}
	got := storedCIEvents(t, env)
	want := []store.CIEvent{
		{Instance: "main", Project: "acme/widgets", Head: "abc", Seq: 21},
		{Instance: "main", Project: "acme/widgets", IID: 3, Seq: 2},
	}
	if !slices.Equal(got, want) {
		t.Errorf("stored CI events = %+v, want %+v", got, want)
	}
	if n := len(e.ciCh()); n != 1 {
		t.Errorf("%d wake-ups, want 1", n)
	}
}

// An event that comes again while it is checked is checked once more, at once:
// the check may have read the jobs before they changed.
func TestCIEventThatComesDuringItsCheck(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	publishPassed(t, env, head)
	serveCI(env, head, "success", "success")
	var again sync.Once
	env.GitLab.Handle(http.MethodGet, "/projects/7/pipelines", func(w http.ResponseWriter, _ *http.Request) {
		again.Do(func() {
			if err := env.Engine.CIChanged(env.ctx, testInstance, testProjectPath, head); err != nil {
				t.Errorf("CIChanged: %v", err)
			}
		})
		fmt.Fprintf(w, `[{"id":1,"sha":%q,"ref":"feature","status":"success"}]`, head)
	})
	ciChanged(t, env.Engine, head)

	ciTurn(t, env.ctx, env.Engine)
	wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, Head: head, Seq: 2})

	ciTurn(t, env.ctx, env.Engine)
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events after the second check = %+v, want none\n%s", left, env.Logs())
	}
}

// wantNotApproved publishes the review id of merge request 3, which was flagged
// to be decided again, and checks that it is published once more and then no
// more, with one comment, a failed status and no approval.
func wantNotApproved(t *testing.T, env *testEnv, id, head string) {
	t.Helper()
	env.GitLab.Reply(http.MethodPut, notePath(3, createdNote), http.StatusOK, `{"id":555}`)
	publish(t, env)
	if r := env.Run(id); r.State != store.Reported || r.Attempts != 0 || !r.NotBefore.IsZero() {
		t.Fatalf("after the first publish: run = %s, %d attempts, not before %v; want reported, 0, due\n%s", r.State, r.Attempts, r.NotBefore, env.Logs())
	}
	publish(t, env)
	if r := env.Run(id); r.State != store.Published || r.Approved || r.Outcome != store.OutcomeCI {
		t.Errorf("after the second publish: run = %s, outcome %q, approved %v; want published, %q, not approved\n%s",
			r.State, r.Outcome, r.Approved, store.OutcomeCI, env.Logs())
	}
	createdComment(t, env, 3) // fails unless there is exactly one
	if n := len(env.GitLab.Requests(http.MethodPost, approvePath(3))); n != 0 {
		t.Errorf("approved %d times with a failed job", n)
	}
	reqs := env.GitLab.Requests(http.MethodPost, statusPath(head))
	if len(reqs) != 2 {
		t.Fatalf("%d statuses, want one for each of the two publishes", len(reqs))
	}
	if got := reqs[1].JSON(t)["state"]; got != string(gitlab.StatusFailed) {
		t.Errorf("last status = %v, want failed", got)
	}
}

// A job of a review passes in its second run and fails in its third, which ends
// during the check of the second. The loop comes to the third before a pass
// published the review: it must not be approved on the second.
func TestCIEventBeforeTheReviewIsPublishedAgain(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePublish(env, 3, head)
	id := env.Publish(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "failed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "success", "success")
	var reads atomic.Int32
	env.GitLab.Handle(http.MethodGet, "/projects/7/pipelines/1/jobs", func(w http.ResponseWriter, _ *http.Request) {
		job := "failed"
		if reads.Add(1) == 1 {
			job = "success"
			if err := env.Engine.CIChanged(env.ctx, testInstance, testProjectPath, head); err != nil {
				t.Errorf("CIChanged: %v", err)
			}
		}
		fmt.Fprintf(w, `[{"id":5,"name":"test","status":%q}]`, job)
	})
	ciChanged(t, env.Engine, head)

	ciTurn(t, env.ctx, env.Engine)
	if r := env.Run(id); r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "passed" {
		t.Fatalf("run = %s with CI %+v after the first check, want reported with the passed job\n%s", r.State, r.CIJobs, env.Logs())
	}
	ciTurn(t, env.ctx, env.Engine) // no pass in between

	if r := env.Run(id); r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Fatalf("run = %s with CI %+v after the second check, want reported with the failed job\n%s", r.State, r.CIJobs, env.Logs())
	}
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events left = %+v, want none", left)
	}
	wantNotApproved(t, env, id, head)
}

// A job fails before the first publish of a review, which waits after a failed
// try. The first publish decides with the new result, and the wait and the
// count of the tries stay.
func TestCIEventBeforeTheFirstPublish(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePublish(env, 3, head)
	id := env.Report(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	later := env.Now().Add(time.Hour)
	if _, err := env.Store.PublishRetry(env.ctx, id, "boom", later); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "failed", "failed")
	ciChanged(t, env.Engine, head)

	ciTurn(t, env.ctx, env.Engine)

	r := env.Run(id)
	if r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Fatalf("run = %s with CI %+v, want reported with the failed job\n%s", r.State, r.CIJobs, env.Logs())
	}
	if r.Attempts != 1 || !r.NotBefore.Equal(later) {
		t.Errorf("run has %d attempts and waits until %v, want 1 and %v", r.Attempts, r.NotBefore, later)
	}
	env.SetNow(later)
	wantNotApproved(t, env, id, head)
}

// A job that had passed is run again and fails while the review Job runs. The
// review ends clean and is not approved.
func TestCIEventWhileTheReviewRuns(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	servePublish(env, 3, head)
	id := env.Dispatched(3, head)
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	serveCI(env, head, "failed", "failed")
	ciChanged(t, env.Engine, head)

	ciTurn(t, env.ctx, env.Engine)

	if r := env.Run(id); r.State != store.Running || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Fatalf("run = %s with CI %+v, want running with the failed job\n%s", r.State, r.CIJobs, env.Logs())
	}
	result := resultFor(t, head, reviewed("no_blocking_issues", "a.go"))
	if out, err := env.Store.StoreResult(env.ctx, id, "seed-token", result, env.Now()); err != nil || out != store.ResultStored {
		t.Fatalf("StoreResult = %v, %v", out, err)
	}
	publish(t, env)
	if r := env.Run(id); r.State != store.Published || r.Approved || r.Outcome != store.OutcomeCI {
		t.Errorf("run = %s, outcome %q, approved %v; want published, %q, not approved\n%s",
			r.State, r.Outcome, r.Approved, store.OutcomeCI, env.Logs())
	}
	if n := len(env.GitLab.Requests(http.MethodPost, approvePath(3))); n != 0 {
		t.Errorf("approved %d times with a failed job", n)
	}
	if got := onlyStatus(t, env, head)["state"]; got != string(gitlab.StatusFailed) {
		t.Errorf("status = %v, want failed", got)
	}
}

// reportPassed is a clean review of head on merge request 3, ready to be
// published, whose blocking job test had passed when the review started.
func reportPassed(t *testing.T, env *testEnv, head string) string {
	t.Helper()
	servePublish(env, 3, head)
	id := env.Report(3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	return id
}

// ciReads is how many times the pipelines of a head were listed.
func ciReads(env *testEnv) int {
	return len(env.GitLab.Requests(http.MethodGet, "/projects/7/pipelines"))
}

// A job that had passed failed later, and no event told pergent.sh. The read
// just before the approval finds it: the first publish says so, and approves
// nothing.
func TestPublishReadsCIBeforeItApproves(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	id := reportPassed(t, env, head)
	serveCI(env, head, "failed", "failed")

	publish(t, env)

	r := env.Run(id)
	if r.State != store.Published || r.Approved || r.Outcome != store.OutcomeCI {
		t.Errorf("run = %s, outcome %q, approved %v; want published, %q, not approved\n%s",
			r.State, r.Outcome, r.Approved, store.OutcomeCI, env.Logs())
	}
	if len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Errorf("snapshot = %+v, want failed", r.CIJobs)
	}
	wantNoApproval(t, env, 3)
	wantStatus(t, env, head, gitlab.StatusFailed, "CI blocks approval: test failed")
	if body := createdComment(t, env, 3); !strings.Contains(body, "_CI: test failed (blocks approval)_") {
		t.Errorf("the comment lacks the new result:\n%s", body)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/jobs/5/trace")); n != 0 {
		t.Errorf("the log was read %d times, want a status-only read", n)
	}
}

// The job still passes: the review is approved, after one read.
func TestPublishApprovesWhenCIStillPasses(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	id := reportPassed(t, env, head)
	serveCI(env, head, "success", "success")

	publish(t, env)

	if r := env.Run(id); r.State != store.Published || !r.Approved {
		t.Errorf("run = %s, approved %v; want published and approved\n%s", r.State, r.Approved, env.Logs())
	}
	if n := ciReads(env); n != 1 {
		t.Errorf("CI was read %d times, want 1", n)
	}
}

// The time that the CI reads took in the last publish pass does not count in the
// next one.
func TestPublishStartsWithAllItsCITime(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	id := reportPassed(t, env, head)
	serveCI(env, head, "success", "success")
	env.Engine.ciSpent = map[string]time.Duration{testInstance: ciApproveBudget}

	publish(t, env)

	if r := env.Run(id); r.State != store.Published || !r.Approved {
		t.Errorf("run = %s, approved %v; want published and approved\n%s", r.State, r.Approved, env.Logs())
	}
	if n := ciReads(env); n != 1 {
		t.Errorf("CI was read %d times, want 1", n)
	}
}

// The CI read of the oldest review hangs in each pass and takes all the time of
// its instance. It loses its tries and backs off. The healthy reviews behind it
// lose none, and they are approved in a pass without it.
//
// Not parallel: it changes ciApproveBudget.
func TestPublishAHangingCIReadCostsTheOthersNoTry(t *testing.T) {
	env := ciEnv(t)
	shortApproveBudget(t, 3*time.Second)
	hangs := sha('a')
	serveCI(env, hangs, "success", "success")
	env.GitLab.Handle(http.MethodGet, "/projects/7/pipelines", func(w http.ResponseWriter, r *http.Request) {
		head := r.URL.Query().Get("sha")
		if head == hangs {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"id":1,"sha":%q,"ref":"feature","status":"success"}]`, head)
	})
	heads := []string{hangs, sha('c'), sha('d'), sha('e')} // the oldest first
	var ids []string
	for i, head := range heads {
		iid := int64(3 + i)
		servePublish(env, iid, head)
		env.GitLab.Reply(http.MethodGet, mrPath(iid)+"/pipelines", http.StatusOK, `[]`)
		id := env.Report(iid, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
		if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "passed", Read: "log", Size: 30, Blocks: true}}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		env.SetNow(env.Now().Add(time.Second))
	}

	left := 0
	for pass := range 10 {
		publish(t, env)
		left = 0
		for _, id := range ids[1:] {
			r := env.Run(id)
			if r.Attempts != 0 {
				t.Fatalf("pass %d: a healthy review lost %d tries\n%s", pass+1, r.Attempts, env.Logs())
			}
			if r.State == store.Published && r.Approved {
				continue
			}
			left++
			if r.State != store.Reported || !r.NotBefore.Equal(env.Now().Add(publishBackoffBase)) {
				t.Fatalf("pass %d: a healthy review is %s, approved %v, due %v; want approved, or reported and due in %v\n%s",
					pass+1, r.State, r.Approved, r.NotBefore, publishBackoffBase, env.Logs())
			}
		}
		if pass == 0 && left != 3 {
			t.Errorf("%d healthy reviews wait after the first pass, want 3: the read that hangs took no time from them", left)
		}
		if left == 0 {
			break
		}
		env.SetNow(env.Now().Add(publishBackoffBase))
	}
	if left != 0 {
		t.Errorf("%d healthy reviews still wait\n%s", left, env.Logs())
	}
	if r := env.Run(ids[0]); r.State != store.Reported || r.Attempts < 2 {
		t.Errorf("the review whose read hangs is %s after %d tries, want reported after at least 2", r.State, r.Attempts)
	}
	wantNoApproval(t, env, 3)
	if !strings.Contains(env.Logs(), errNoCITime.Error()) {
		t.Errorf("the log does not say why the others wait:\n%s", env.Logs())
	}
}

// CI can't be read just before the approval: nothing is posted, and the publish
// is tried again. It approves once the platform answers.
func TestPublishWaitsForCIItCannotRead(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	id := reportPassed(t, env, head)
	serveCI(env, head, "success", "success")
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines", http.StatusForbidden, `{"message":"403 Forbidden"}`)

	publish(t, env)

	r := env.Run(id)
	if r.State != store.Reported || r.Attempts != 1 {
		t.Fatalf("run = %s, %d attempts; want reported, 1\n%s", r.State, r.Attempts, env.Logs())
	}
	if n := len(env.GitLab.Requests(http.MethodPost, notesPath(3))) + len(env.GitLab.Requests(http.MethodPost, statusPath(head))); n != 0 {
		t.Errorf("posted %d comments or statuses before CI could be read", n)
	}
	wantNoApproval(t, env, 3)

	serveCI(env, head, "success", "success")
	env.SetNow(r.NotBefore)
	publish(t, env)
	if r := env.Run(id); r.State != store.Published || !r.Approved {
		t.Errorf("run = %s, approved %v; want published and approved\n%s", r.State, r.Approved, env.Logs())
	}
}

// CI can't be read on any try. The last one posts the review with the job
// unreadable: the status is failed, also with failure_status neutral, which
// GitLab shows as success. The sweep approves it once CI can be read again.
func TestPublishPostsWithUnreadableCIOnTheLastTry(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	env.Engine.Config.Repositories[0].FailureStatus = config.FailureStatusNeutral
	head := sha('a')
	id := reportPassed(t, env, head)
	serveCI(env, head, "success", "success")
	env.GitLab.Reply(http.MethodGet, "/projects/7/pipelines", http.StatusForbidden, `{"message":"403 Forbidden"}`)

	for range store.MaxPublishAttempts {
		if r := env.Run(id); r.State != store.Reported {
			t.Fatalf("run = %s after %d failed tries, want reported\n%s", r.State, r.Attempts, env.Logs())
		}
		publish(t, env)
		env.SetNow(env.Now().Add(11 * time.Minute))
	}

	r := env.Run(id)
	if r.State != store.Published || r.Approved || r.Outcome != store.OutcomeCI {
		t.Fatalf("run = %s, outcome %q, approved %v; want published, %q, not approved\n%s",
			r.State, r.Outcome, r.Approved, store.OutcomeCI, env.Logs())
	}
	if len(r.CIJobs) != 1 || r.CIJobs[0].Result != "unreadable" || r.CIJobs[0].TextFailed {
		t.Errorf("snapshot = %+v, want test unreadable, which a later check can change", r.CIJobs)
	}
	wantNoApproval(t, env, 3)
	createdComment(t, env, 3)
	if got := onlyStatus(t, env, head)["state"]; got != string(gitlab.StatusFailed) {
		t.Errorf("status = %v, want failed", got)
	}

	serveCI(env, head, "success", "success")
	env.GitLab.Reply(http.MethodPut, notePath(3, createdNote), http.StatusOK, `{"id":555}`)
	env.Engine.sweepCI(env.ctx)
	publish(t, env)
	if r := env.Run(id); r.State != store.Published || !r.Approved {
		t.Errorf("run = %s, approved %v after CI could be read again; want published and approved\n%s", r.State, r.Approved, env.Logs())
	}
}

// A review that is not approved anyway reads no CI.
func TestPublishReadsNoCIWithoutAnApproval(t *testing.T) {
	t.Parallel()
	head := sha('a')
	for name, set := range map[string]func(*testEnv){
		"a draft": func(env *testEnv) {
			mr := openMR(3, head)
			mr.Draft = true
			env.GitLab.SetMR(mr)
		},
		"approval off": func(env *testEnv) { env.Engine.Config.Repositories[0].Approve = new(bool) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := ciEnv(t)
			id := reportPassed(t, env, head)
			serveCI(env, head, "failed", "failed")
			set(env)

			publish(t, env)

			wantPublished(t, env, id)
			wantNoApproval(t, env, 3)
			if n := ciReads(env); n != 0 {
				t.Errorf("CI was read %d times, want none", n)
			}
		})
	}
}

// Two events are due. One call checks one of them and wakes the loop for the
// next, so a burst can't keep the passes waiting.
func TestOneCIEventPerTurn(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	ciChanged(t, env.Engine, sha('a'))
	ciChanged(t, env.Engine, sha('b'))

	ciTurn(t, env.ctx, env.Engine)
	wantDueCIEvent(t, env, store.CIEvent{Instance: testInstance, Project: testProjectPath, Head: sha('b'), Seq: 1})

	ciTurn(t, env.ctx, env.Engine)
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events after two turns = %+v, want none", left)
	}

	// The last turn finds nothing, and the loop is quiet again.
	ciTurn(t, env.ctx, env.Engine)
	if n := len(env.Engine.ciCh()); n != 0 {
		t.Errorf("the loop is woken again with no event left")
	}
}

// A second engine on the same database checks the event that a webhook gave the
// first. Its sweep finds it, as at the start of a term.
func TestCIEventOfAnotherPod(t *testing.T) {
	t.Parallel()
	env := ciEnv(t)
	head := sha('a')
	id := publishPassed(t, env, head)
	serveCI(env, head, "failed", "failed")
	other := env.newEngine(env.Engine.Config, env.Engine.Launcher)
	ciChanged(t, env.Engine, head)

	other.sweepCI(env.ctx)
	if r := env.Run(id); r.State != store.Published {
		t.Fatalf("run = %s after the sweep, want published: the sweep decided it, so the test proves nothing", r.State)
	}
	ciTurn(t, env.ctx, other)

	if r := env.Run(id); r.State != store.Reported || len(r.CIJobs) != 1 || r.CIJobs[0].Result != "failed" {
		t.Fatalf("run = %s with CI %+v, want reported with the failed job; logs:\n%s", r.State, r.CIJobs, env.Logs())
	}
	if left := storedCIEvents(t, env); len(left) != 0 {
		t.Errorf("events after the check = %+v, want none", left)
	}
}
