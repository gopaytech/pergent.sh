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
// scan. *kube.Launcher is the one backend today. A run, a reviewer and a scan
// each record the runner that started them (Run.Runner), so the engine asks
// that runner later, not the one now in use.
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

// errNoLauncher is why agentRunner has no runner: the engine has no cluster.
var errNoLauncher = errors.New("no Kubernetes launcher is set")

// agentRunner is the runner that started a Job, by the name its row holds.
// "" is a row from before the column, and it is Kubernetes. A name it can't
// build gives an error; the caller does what it does when a launch fails.
// With no Launcher the result is a nil interface, never a nil pointer inside
// one.
func (e *Engine) agentRunner(name string) (AgentRunner, error) {
	switch name {
	case "", store.RunnerKubernetes:
		if e.Launcher == nil {
			return nil, errNoLauncher
		}
		return e.Launcher, nil
	default:
		return nil, fmt.Errorf("unknown runner %q", name)
	}
}
