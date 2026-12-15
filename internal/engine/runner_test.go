package engine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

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

// A run whose row names a runner the engine can't build is left as it is: the
// watcher warns and looks again, and never fails the run.
func TestWatchUnknownRunnerWaits(t *testing.T) {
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
	if !strings.Contains(env.Logs(), "level=WARN") || !strings.Contains(env.Logs(), `unknown runner`) {
		t.Errorf("no warning about the unknown runner in the log: %s", env.Logs())
	}
}

// Once the result token of such a run has expired no result can come: the
// watcher fails the run (never a pass) with its own reason, at an unknown step.
func TestWatchUnknownRunnerExpired(t *testing.T) {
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

// A reviewer whose runner is unknown waits until its token expires, then
// fails with the reason; its run keeps waiting for its other reviewers.
// Not parallel: newThreeReviewers writes a package global.
func TestWatchMemberUnknownRunner(t *testing.T) {
	e := newThreeReviewers(t)
	env := e.env
	id, ms := startReviewers(t, e, sha('a'))
	rawExec(t, env, "UPDATE review_members SET runner = 'substrate' WHERE id = '"+ms[0].ID+"'")

	watch(t, env)
	if got := memberOf(t, env, id, 1); got.State != store.MemberRunning {
		t.Errorf("reviewer 1 = %s before its token expires; want running", got.State)
	}
	if !strings.Contains(env.Logs(), `unknown runner`) {
		t.Errorf("no warning about the unknown runner in the log: %s", env.Logs())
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
