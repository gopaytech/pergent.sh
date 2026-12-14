package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// "" (a zero-value row) and "kubernetes" both give the Launcher.
func TestAgentRunnerKubernetes(t *testing.T) {
	t.Parallel()
	l := &kube.Launcher{Namespace: "reviews"}
	e := &Engine{Launcher: l}
	for _, name := range []string{"", store.RunnerKubernetes} {
		r, err := e.agentRunner(name)
		if err != nil {
			t.Fatalf("agentRunner(%q): %v", name, err)
		}
		if got, ok := r.(*kube.Launcher); !ok || got != l {
			t.Errorf("agentRunner(%q) = %v; want the engine's Launcher", name, r)
		}
	}
}

func TestAgentRunnerUnknown(t *testing.T) {
	t.Parallel()
	e := &Engine{Launcher: &kube.Launcher{}}
	r, err := e.agentRunner("docker")
	if r != nil {
		t.Errorf("runner = %v; want nil", r)
	}
	if err == nil || !strings.Contains(err.Error(), `unknown runner "docker"`) {
		t.Errorf("err = %v; want it to say the runner is unknown", err)
	}
}

// "substrate" gives the engine's Substrate runner, also with no Launcher, and
// an untyped nil with its own error when there is none.
func TestAgentRunnerSubstrate(t *testing.T) {
	t.Parallel()
	f := &fakeRunner{}
	if r, err := (&Engine{Substrate: f}).agentRunner(store.RunnerSubstrate); err != nil || r != AgentRunner(f) {
		t.Errorf("agentRunner = %v, %v; want the Substrate runner", r, err)
	}
	if r, err := (&Engine{Launcher: &kube.Launcher{}}).agentRunner(store.RunnerSubstrate); r != nil || !errors.Is(err, errNoSubstrate) {
		t.Errorf("with no Substrate: agentRunner = %#v, %v; want nil, errNoSubstrate", r, err)
	}
}

// With no Launcher the runner is a nil interface, not an interface holding a
// nil *kube.Launcher, so a caller's nil check works.
func TestAgentRunnerNoLauncher(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	r, err := e.agentRunner("")
	if r != nil {
		t.Errorf("runner = %#v; want an untyped nil", r)
	}
	if !errors.Is(err, errNoLauncher) {
		t.Errorf("err = %v; want errNoLauncher", err)
	}
}

// A run on Substrate, in an engine with no Substrate, is left as it is while its
// token is valid: the watcher warns and looks again, and never fails the run.
func TestWatchSubstrateNotConfiguredWaits(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	now := env.Now()
	id := env.Dispatched(1, sha('1'))
	putJob(t, env, id, now.Add(-time.Minute), nil, nil)
	rawExec(t, env, "UPDATE runs SET runner = 'substrate' WHERE id = '"+id+"'")

	reported, err := env.Engine.watch(env.ctx, env.Run(id), now)
	if reported || err != nil {
		t.Errorf("watch = %v, %v; want false, nil", reported, err)
	}
	wantRunning(t, env, id)
	if !strings.Contains(env.Logs(), "level=WARN") || !strings.Contains(env.Logs(), errNoSubstrate.Error()) {
		t.Errorf("no warning about the missing runner in the log: %s", env.Logs())
	}
}

// Once the result token of such a run has expired no result can come: the
// watcher fails the run (never a pass) with its own reason, at an unknown step.
func TestWatchSubstrateNotConfiguredExpired(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	now := env.Now()
	id := env.Dispatched(1, sha('1'))
	rawExec(t, env, "UPDATE runs SET runner = 'substrate' WHERE id = '"+id+"'")

	late := env.Run(id).TokenExpiresAt.Add(time.Second)
	if !late.After(now) {
		t.Fatalf("token expires at %s, not after now %s", late, now)
	}
	reported, err := env.Engine.watch(env.ctx, env.Run(id), late)
	if !reported || err != nil {
		t.Errorf("watch = %v, %v; want true, nil", reported, err)
	}
	wantFailure(t, env, id, reasonRunnerGone)
	if r := env.Run(id); r.FailureStep != kube.StepUnknown {
		t.Errorf("failure step = %q; want %q", r.FailureStep, kube.StepUnknown)
	}
}

// A reviewer whose runner is not there waits until its token expires, then
// fails with the reason; its run keeps waiting for its other reviewers.
// Not parallel: newThreeReviewers writes a package global.
func TestWatchMemberSubstrateNotConfigured(t *testing.T) {
	e := newThreeReviewers(t)
	env := e.env
	id, ms := startReviewers(t, e, sha('a'))
	rawExec(t, env, "UPDATE review_members SET runner = 'substrate' WHERE id = '"+ms[0].ID+"'")

	watch(t, env)
	if got := memberOf(t, env, id, 1); got.State != store.MemberRunning {
		t.Errorf("reviewer 1 = %s before its token expires; want running", got.State)
	}
	if !strings.Contains(env.Logs(), errNoSubstrate.Error()) {
		t.Errorf("no warning about the missing runner in the log: %s", env.Logs())
	}

	env.SetNow(memberOf(t, env, id, 1).TokenExpiresAt.Add(time.Second))
	watch(t, env)
	wantMemberFailure(t, env, id, ms[0], reasonRunnerGone, kube.StepUnknown)
}

// DeleteAgentJob goes through the runner the row names: Kubernetes deletes
// the Job, and an unknown runner is an error, not a silent skip.
func TestDeleteAgentJob(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	if err := e.DeleteAgentJob(context.Background(), "", "job-1"); !errors.Is(err, errNoLauncher) {
		t.Errorf("no Launcher: err = %v; want errNoLauncher", err)
	}
	e = &Engine{Launcher: &kube.Launcher{}}
	err := e.DeleteAgentJob(context.Background(), "docker", "job-1")
	if err == nil || !strings.Contains(err.Error(), `unknown runner "docker"`) {
		t.Errorf("unknown runner: err = %v; want it to say the runner is unknown", err)
	}
	if err := e.DeleteAgentJob(context.Background(), store.RunnerSubstrate, "job-1"); !errors.Is(err, errNoSubstrate) {
		t.Errorf("no Substrate: err = %v; want errNoSubstrate", err)
	}
	f := &fakeRunner{}
	e.Substrate = f
	if err := e.DeleteAgentJob(context.Background(), store.RunnerSubstrate, "job-1"); err != nil || len(f.Events("delete job-1")) != 1 {
		t.Errorf("Substrate: err = %v, events = %q; want the actor deleted", err, f.events)
	}
}

// A log read for a runner the engine can't build does not use up the one log
// try, and it logs at Debug, not at Info, on every pass.
func TestCaptureJobLogUnknownRunnerKeepsTry(t *testing.T) {
	t.Parallel()
	e := &Engine{Launcher: &kube.Launcher{}, Config: &config.Config{}}
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	j := jobLog{key: "run-1", jobName: "job-1", runner: "substrate"}
	e.captureJobLog(context.Background(), j, kube.Observation{Exists: true, Finished: true}, log, time.Second)
	if e.logTriedAlready("run-1") {
		t.Error("the log try was used up with no runner")
	}
	if buf.Len() != 0 {
		t.Errorf("logged at Info or above: %s", buf.String())
	}
}

// The actor of a run that has its result goes once it is done and its log is
// kept, never before. One that never says it is done goes after the grace.
func TestWatchFreesActor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		next func(env *testEnv, f *fakeRunner, job string)
	}{
		"done": {func(env *testEnv, f *fakeRunner, job string) {
			f.set(job, kube.Observation{Exists: true, Finished: true, FinishedAt: env.Now()})
		}},
		"never done": {func(env *testEnv, _ *fakeRunner, _ string) { env.SetNow(env.Now().Add(actorExitGrace)) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			f := substrateOn(t, env)
			id, job := dispatchedActor(t, env, sha('a'))
			watch(t, env)
			if out, err := env.Store.StoreResult(env.ctx, id, f.tokens[job], clean(t, sha('a')), env.Now()); err != nil || out != store.ResultStored {
				t.Fatalf("StoreResult = %v, %v", out, err)
			}
			watch(t, env)
			if got := f.Events("delete"); len(got) != 0 {
				t.Fatalf("deletes = %q; want none yet", got)
			}
			tc.next(env, f, job)
			watch(t, env)
			watch(t, env)
			if got := append(f.Events("log"), f.Events("delete")...); !slices.Equal(got, []string{"log " + job, "delete " + job}) {
				t.Errorf("events = %q; want the log once and the delete once\n%s", got, env.Logs())
			}
			if text, found := storedLog(t, env, id); !found || strings.Contains(text, "actor-secret") {
				t.Errorf("log = %q, %v; want it kept with its secret hidden", text, found)
			}
			if a, found, err := env.Store.ActorRun(env.ctx, job); err != nil || !found || !a.Closed {
				t.Errorf("actor run = %+v, %v, %v; want it closed", a, found, err)
			}
		})
	}
}

// A stuck actor is deleted after its run is reported, with its own reason.
func TestWatchStuckActorReportedFirst(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	f := substrateOn(t, env)
	id, job := dispatchedActor(t, env, sha('a'))
	f.set(job, kube.Observation{Exists: true, Stuck: kube.Failure{Step: kube.StepStarting, Reason: "it never started"}})
	reported, err := env.Engine.watch(env.ctx, env.Run(id), env.Now())
	if !reported || err != nil {
		t.Fatalf("watch = %v, %v; want the run reported", reported, err)
	}
	if got := f.Events("delete"); len(got) != 0 {
		t.Errorf("deletes = %q; want none before the report is done", got)
	}
	wantFailure(t, env, id, "it never started")
	watch(t, env)
	if got := f.Events("delete"); !slices.Equal(got, []string{"delete " + job}) {
		t.Errorf("deletes = %q; want the actor's", got)
	}
}

// The actor of a superseded review goes with its cleanup, through the runner
// that started it, also when the switch is off now. A delete that fails is tried
// again after a while, not on every pass.
func TestCleanupDeletesActor(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	f := substrateOn(t, env)
	id, job := dispatchedActor(t, env, sha('a'))
	substrateSwitch(t, env, false)
	if err := env.Store.Supersede(env.ctx, id); err != nil {
		t.Fatal(err)
	}
	f.deleteErr = map[string]error{job: errors.New("unavailable")}
	cleanup(t, env)
	f.deleteErr = nil
	cleanup(t, env)
	if n := len(f.Events("delete")); n != 1 {
		t.Errorf("%d deletes; want 1 until the wait is over", n)
	}
	env.SetNow(env.Now().Add(actorDeleteWait))
	cleanup(t, env)
	cleanup(t, env)
	if n := len(f.Events("delete")); n != 2 {
		t.Errorf("%d deletes; want one more\n%s", n, env.Logs())
	}
}

// Every reviewer and the judge of a multi review on Substrate run there, also
// when the switch is turned off after the review was split.
// Not parallel: newThreeReviewers writes a package global.
func TestJudgeUsesRunRunner(t *testing.T) {
	e := newThreeReviewers(t)
	env := e.env
	f := substrateOn(t, env)
	head := sha('a')
	id := splitReview(t, env, 1, head)
	if r := env.Run(id); r.Runner != store.RunnerSubstrate {
		t.Fatalf("the split run is on %q; want substrate", r.Runner)
	}
	substrateSwitch(t, env, false)
	dispatch(t, env)
	ms := reviewMembers(t, env, id)
	for _, m := range ms {
		job := kube.JobName(m.ID)
		if m.State != store.MemberRunning || m.Runner != store.RunnerSubstrate || m.JobName != job {
			t.Fatalf("reviewer %d = %s on %q; want it running on Substrate\n%s", m.Reviewer, m.State, m.Runner, env.Logs())
		}
		if out, err := env.Store.StoreReviewMemberResult(env.ctx, m.RunID, m.ID, f.tokens[job], clean(t, head), env.Now()); err != nil || out != store.ResultStored {
			t.Fatalf("reviewer %d's result = %v, %v", m.Reviewer, out, err)
		}
		f.set(job, kube.Observation{Exists: true, Finished: true, FinishedAt: env.Now()})
	}
	publish(t, env)  // settles the reviewers and releases the run
	dispatch(t, env) // starts the judge
	r := env.Run(id)
	if r.State != store.Running || r.Runner != store.RunnerSubstrate || len(f.Events("launch")) != len(ms)+1 {
		t.Fatalf("the judge's run = %s on %q, launches %q; want it on Substrate\n%s", r.State, r.Runner, f.Events("launch"), env.Logs())
	}
	if p := f.reviews[len(f.reviews)-1]; p.Judge == nil || p.Name != kube.JobName(id) {
		t.Errorf("last launch = %s, judge %v; want the judge", p.Name, p.Judge)
	}
	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d Jobs; want none", n)
	}
	watch(t, env)
	if got := f.Events("delete"); len(got) != len(ms) || slices.Contains(got, "delete "+kube.JobName(id)) {
		t.Errorf("deletes = %q; want the reviewers' actors, not the judge's", got)
	}
}

// Reviewers whose last launch fails on Substrate give a fixed reason, and so does
// the review that has no other. Their rows keep the text.
// Not parallel: newThreeReviewers writes a package global.
func TestReviewersFailOnSubstrate(t *testing.T) {
	e := newThreeReviewers(t)
	env := e.env
	f := substrateOn(t, env)
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.PermissionDenied, "atespace reviews at 10.0.0.9"))
	id := splitReview(t, env, 1, sha('a'))
	for range maxDispatchAttempts {
		dispatch(t, env)
		env.SetNow(env.Now().Add(time.Hour))
	}
	for _, m := range reviewMembers(t, env, id) {
		if m.State != store.MemberReported || m.FailureReason != reasonCouldntStartSubstrate || !strings.Contains(m.FailureDetail, "10.0.0.9") {
			t.Errorf("reviewer %d = %s, reason %q, detail %q", m.Reviewer, m.State, m.FailureReason, m.FailureDetail)
		}
	}
	publish(t, env)
	if r := env.Run(id); !strings.Contains(r.FailureReason, reasonCouldntStartSubstrate) || strings.Contains(r.FailureReason, "10.0.0.9") {
		t.Errorf("the review's reason = %q; want the fixed one", r.FailureReason)
	}
}

// A judge is a run: its last failed launch gives the fixed reason too.
// Not parallel: newThreeReviewers writes a package global.
func TestJudgeFailsOnSubstrate(t *testing.T) {
	e := newThreeReviewers(t)
	env := e.env
	f := substrateOn(t, env)
	head := sha('a')
	id := splitReview(t, env, 1, head)
	dispatch(t, env)
	for _, m := range reviewMembers(t, env, id) {
		if out, err := env.Store.StoreReviewMemberResult(env.ctx, m.RunID, m.ID, f.tokens[kube.JobName(m.ID)], clean(t, head), env.Now()); err != nil || out != store.ResultStored {
			t.Fatalf("reviewer %d's result = %v, %v", m.Reviewer, out, err)
		}
	}
	publish(t, env) // settles the reviewers and releases the run
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.PermissionDenied, "atespace reviews at 10.0.0.9"))
	for range maxDispatchAttempts {
		dispatch(t, env)
		env.SetNow(env.Now().Add(time.Hour))
	}
	if r := env.Run(id); r.State != store.Reported || r.FailureReason != reasonCouldntStartSubstrate || !strings.Contains(r.FailureDetail, "10.0.0.9") {
		t.Errorf("run = %s, reason %q, detail %q; want the fixed reason\n%s", r.State, r.FailureReason, r.FailureDetail, env.Logs())
	}
}

// The caller of an API review gets the reason it always gets. The detail is for
// admins.
func TestAPIReviewFailsOnSubstrate(t *testing.T) {
	t.Parallel()
	a := newAPIE2E(t)
	env := a.env
	f := substrateOn(t, env)
	if _, found, err := env.Store.UpdateAPIClient(env.ctx, a.client.Name, func(c *store.APIClient) { c.RunBackend = store.RunnerSubstrate }); err != nil || !found {
		t.Fatalf("UpdateAPIClient = %v, %v", found, err)
	}
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.PermissionDenied, "atespace reviews at 10.0.0.9"))
	id := a.ask(t, "route-1", twoFiles())
	for range maxDispatchAttempts {
		dispatch(t, env)
		env.SetNow(env.Now().Add(time.Hour))
	}
	if r := env.Run(id); r.State != store.Reported || r.FailureReason != reasonAPICouldntStart || !strings.Contains(r.FailureDetail, "10.0.0.9") {
		t.Fatalf("run = %s, reason %q, detail %q\n%s", r.State, r.FailureReason, r.FailureDetail, env.Logs())
	}
	publish(t, env)
	if body := string(a.rawReview(t, id)); !strings.Contains(body, reasonAPICouldntStart) || strings.Contains(body, "10.0.0.9") {
		t.Errorf("answer = %s; want the fixed reason only", body)
	}
}

// An API review runs where its client is set to.
func TestAPIReviewOnSubstrate(t *testing.T) {
	t.Parallel()
	a := newAPIE2E(t)
	env := a.env
	f := substrateOn(t, env)
	if _, found, err := env.Store.UpdateAPIClient(env.ctx, a.client.Name, func(c *store.APIClient) { c.RunBackend = store.RunnerSubstrate }); err != nil || !found {
		t.Fatalf("UpdateAPIClient = %v, %v", found, err)
	}
	f.launchErr = kube.ErrNoCapacity
	id := a.ask(t, "route-1", twoFiles())
	dispatch(t, env)
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
		t.Fatalf("run = %s, %d attempts; want it to wait for a worker\n%s", r.State, r.Attempts, env.Logs())
	}
	f.launchErr = nil
	env.SetNow(env.Now().Add(waitDelay))
	dispatch(t, env)
	if r := env.Run(id); r.State != store.Running || r.Runner != store.RunnerSubstrate || len(env.Jobs()) != 0 {
		t.Errorf("run = %s on %q; want it on Substrate\n%s", r.State, r.Runner, env.Logs())
	}
	if p := f.reviews[len(f.reviews)-1]; len(p.Import) == 0 {
		t.Error("the launch has no files")
	}
}

// A review that falls back to the next model entry is superseded before its
// actor exits. The cleanup waits for the exit, or for its time to exit, and then
// keeps the log and deletes the actor.
func TestCleanupWaitsForExit(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]func(env *testEnv, f *fakeRunner, job string){
		"exits": func(env *testEnv, f *fakeRunner, job string) {
			f.set(job, kube.Observation{Exists: true, Finished: true, FinishedAt: env.Now()})
		},
		"never exits": func(env *testEnv, _ *fakeRunner, _ string) { env.SetNow(env.Now().Add(actorExitGrace)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := newFallbackE2E(t, "team-a", "team-b")
			env := e.env
			f := substrateOn(t, env)
			head := sha('a')
			first, job := dispatchedActor(t, env, head)
			if out, err := env.Store.StoreResult(env.ctx, first, f.tokens[job], failedOn(t, head, "quota"), env.Now()); err != nil || out != store.ResultStored {
				t.Fatalf("StoreResult = %v, %v", out, err)
			}
			publish(t, env)
			wantFellBack(t, env, first, store.ClassQuota)
			cleanup(t, env)
			if got := append(f.Events("log"), f.Events("delete")...); len(got) != 0 || env.Engine.logTriedAlready(first) {
				t.Fatalf("events = %q; want the actor left until it exits\n%s", got, env.Logs())
			}
			dispatch(t, env)
			if n := len(f.Events("launch")); n != 2 {
				t.Fatalf("%d launches; want the next entry's too\n%s", n, env.Logs())
			}
			next(env, f, job)
			cleanup(t, env)
			cleanup(t, env)
			if got := append(f.Events("log"), f.Events("delete")...); !slices.Equal(got, []string{"log " + job, "delete " + job}) {
				t.Errorf("events = %q; want the log once and the delete once\n%s", got, env.Logs())
			}
			if text, found := storedLog(t, env, first); !found || strings.Contains(text, "actor-secret") {
				t.Errorf("log = %q, %v; want it kept with its secret hidden", text, found)
			}
		})
	}
}
