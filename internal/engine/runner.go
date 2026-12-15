package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// AgentRunner starts, watches and cleans up the Job of a review or a security
// scan. *kube.Launcher runs it as a Kubernetes Job, and *substrate.Runner as a
// Substrate actor. A run, a reviewer and a scan each record the runner that
// started them (Run.Runner), so the engine asks that runner later, not the one
// now in use.
type AgentRunner interface {
	Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error
	LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error
	Inspect(ctx context.Context, name string, now time.Time) (kube.Observation, error)
	Delete(ctx context.Context, name string) error
	DeleteFiles(ctx context.Context, name string) error
	Logs(ctx context.Context, name string, keepBytes int) (string, error)
	CheckoutLog(ctx context.Context, name string, keepBytes int) (string, error)
	PodState(ctx context.Context, name string) (text string, eventsForbidden bool, err error)
	JobSecrets(ctx context.Context, name string) (kube.Secrets, error)
	LinkedClones(ctx context.Context, name string) ([]kube.LinkedClone, error)
	CheckoutRepoURL(ctx context.Context, name string) (string, error)
	SecurityFailure(ctx context.Context, name string) (string, error)
}

var _ AgentRunner = (*kube.Launcher)(nil)

var (
	// errNoLauncher is why agentRunner has no runner: the engine has no
	// cluster.
	errNoLauncher = errors.New("no Kubernetes launcher is set")
	// errNoSubstrate is the same for a run on Substrate.
	errNoSubstrate = kube.Refused(errors.New("no Substrate runner is set"))
)

// agentRunner is the runner that started a Job, by the name its row holds.
// "" is Kubernetes too: no stored row has it (the column is NOT NULL with a
// default), but a zero-value row built in a test or in code before dispatch
// does. A name it can't build gives an error; the caller does what it does
// when a launch fails.
// With no Launcher the result is a nil interface, never a nil pointer inside
// one.
func (e *Engine) agentRunner(name string) (AgentRunner, error) {
	switch name {
	case "", store.RunnerKubernetes:
		if e.Launcher == nil {
			return nil, errNoLauncher
		}
		return e.Launcher, nil
	case store.RunnerSubstrate:
		if e.Substrate == nil {
			return nil, errNoSubstrate
		}
		return e.Substrate, nil
	default:
		return nil, fmt.Errorf("unknown runner %q", name)
	}
}

// noCluster says that a row of runner is a Job and the engine has no cluster to
// ask for it. A row on Substrate never is: it has its own runner.
func (e *Engine) noCluster(runner string) bool {
	_, err := e.agentRunner(runner)
	return errors.Is(err, errNoLauncher)
}

// resolveRunner is the runner of a new run: value is what its repository or API
// client is set to, and switchOn the admin's Substrate switch.
func resolveRunner(value string, switchOn bool) string {
	if value == store.RunnerSubstrate && switchOn {
		return store.RunnerSubstrate
	}
	return store.RunnerKubernetes
}

// pickRunner is resolveRunner with the switch read by switchOn, and only when
// value asks for Substrate. With the dashboard off there is no switch, so the
// run is a Job. An error says that the switch can't be read: nothing may start
// then, on either backend.
func pickRunner(value string, dashboard bool, switchOn func() (bool, error)) (string, error) {
	if !dashboard || resolveRunner(value, true) != store.RunnerSubstrate {
		return store.RunnerKubernetes, nil
	}
	on, err := switchOn()
	if err != nil {
		return "", fmt.Errorf("read the Substrate switch: %w", err)
	}
	return resolveRunner(value, on), nil
}

// launchRunner is the runner that starts a new run whose repository or API
// client is set to value, as the switch is now. It is read once per launch.
func (e *Engine) launchRunner(ctx context.Context, value string) (string, error) {
	return pickRunner(value, e.Config.DashboardEnabled(), func() (bool, error) {
		set, err := e.Store.SubstrateSettings(ctx)
		return set.Enabled, err
	})
}

// DeleteAgentJob deletes the Job name of the runner that started it. An error
// is returned when the runner can't be built, so the Job is not forgotten
// silently. Callers outside the engine use it too, such as the removal of an
// API client.
func (e *Engine) DeleteAgentJob(ctx context.Context, runner, name string) error {
	r, err := e.agentRunner(runner)
	if err != nil {
		return err
	}
	err = r.Delete(ctx, name)
	if runner == store.RunnerSubstrate {
		e.noteActorDelete(name, err)
	}
	return err
}
