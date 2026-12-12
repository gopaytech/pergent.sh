package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// "" (a row from before the column) and "kubernetes" both give the Launcher.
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
