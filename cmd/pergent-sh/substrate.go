package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/engine"
	"github.com/gopaytech/pergent.sh/internal/server"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate"
)

var (
	_ engine.AgentRunner  = (*substrate.Runner)(nil)
	_ server.ActorBackend = (*substrate.Runner)(nil)
)

const (
	// podNamespaceFile holds the namespace pergent.sh runs in.
	podNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
	// resolvConfFile has the DNS search path of the pod, and in it the domain of
	// the cluster.
	resolvConfFile = "/etc/resolv.conf"
	// caReadTimeout is the time the read of the Substrate CA gets. The admin
	// waits for the answer, so a slow cluster must not hold the page.
	caReadTimeout = 5 * time.Second
)

// substrateChecker says what stops the Substrate switch from going on. The
// fields are the places it looks, so a test can point them at fakes.
type substrateChecker struct {
	jobsImage, securityImage, jobsNamespace string
	tokenFile, podNamespaceFile             string
	// readCA reads the Substrate CA from the cluster, in at most caTimeout.
	readCA    func(ctx context.Context) ([]byte, error)
	caTimeout time.Duration
	log       *slog.Logger
}

// newSubstrate makes what a running pergent.sh has for Substrate: the runner of
// the reviews and scans that go there, and the checker of its switch. Both use
// the same Jobs namespace, token file and CA, so the card never says that all is
// well while a launch can't work. The images come from cfg too: the engine gives
// the runner jobs.image and jobs.security_image at each launch. Nothing connects
// to Substrate here: the first call that needs it does.
func newSubstrate(cfg *config.Config, client kubernetes.Interface, dyn dynamic.Interface, st substrate.ActorStore, log *slog.Logger) (*substrate.Runner, substrateChecker) {
	checker := newSubstrateChecker(cfg, dyn, log)
	clients := &substrate.Clients{TokenFile: checker.tokenFile, CA: checker.readCA, Log: log}
	// With no such file the domain is the default one.
	resolvConf, _ := os.ReadFile(resolvConfFile)
	return &substrate.Runner{
		Clients: clients.For, Kube: client, Namespace: checker.jobsNamespace,
		OwnNamespace: checker.ownNamespace(), ClusterDomain: substrate.ClusterDomain(string(resolvConf)),
		CallbackURL: cfg.CallbackURL, Store: st, Log: log,
	}, checker
}

// newSubstrateChecker is the checker of a running pergent.sh. dyn reads the
// CA; it is built from the same rest config as the Kubernetes client.
func newSubstrateChecker(cfg *config.Config, dyn dynamic.Interface, log *slog.Logger) substrateChecker {
	return substrateChecker{
		jobsImage: cfg.Jobs.Image, securityImage: cfg.Jobs.SecurityImage, jobsNamespace: cfg.Jobs.Namespace,
		tokenFile: substrate.TokenFile, podNamespaceFile: podNamespaceFile,
		readCA: substrate.ClusterCA(dyn), caTimeout: caReadTimeout, log: log,
	}
}

// problems returns every reason the switch can't go on, each a short
// sentence the admin can act on, and nothing when it can. v must have its
// defaults filled in. The reasons never hold a cluster error: the error is
// logged.
func (c substrateChecker) problems(ctx context.Context, v store.SubstrateSettings) []string {
	reasons := v.Check()
	for _, img := range []struct{ key, image string }{
		{"jobs.image", c.jobsImage}, {"jobs.security_image", c.securityImage},
	} {
		if why := config.SubstrateImage(img.key, img.image); why != "" {
			reasons = append(reasons, why)
		}
	}
	if b, err := os.ReadFile(c.tokenFile); err != nil || len(strings.TrimSpace(string(b))) == 0 {
		reasons = append(reasons, "The Substrate token file is missing. Check that pergent.sh runs on the chart that mounts it.")
	}
	if why := c.caProblem(ctx); why != "" {
		reasons = append(reasons, why)
	}
	if why := substrate.SameNamespace(c.ownNamespace(), c.jobsNamespace); why != "" {
		reasons = append(reasons, why)
	}
	return reasons
}

// ownNamespace is the namespace pergent.sh runs in. The file is absent outside a
// cluster: then it is "", and there is nothing to compare.
func (c substrateChecker) ownNamespace() string {
	b, err := os.ReadFile(c.podNamespaceFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// caProblem reads the CA and says why it can't be had, or "" when it can.
// A failed read is not "not installed": only the answer that the cluster has
// no CA says that.
func (c substrateChecker) caProblem(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, c.caTimeout)
	defer cancel()
	_, err := c.readCA(ctx)
	switch {
	case err == nil:
		return ""
	case substrate.IsNoCA(err):
		return "The cluster has no Substrate CA. Install Substrate in this cluster first."
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		c.logCA(err)
		return "pergent.sh is not allowed to read the Substrate CA from the cluster. Allow it to read ClusterTrustBundles."
	case errors.Is(err, context.DeadlineExceeded):
		c.logCA(err)
		return fmt.Sprintf("Reading the Substrate CA from the cluster took more than %d seconds. Try again.", int(c.caTimeout/time.Second))
	default:
		c.logCA(err)
		return "pergent.sh could not read the Substrate CA from the cluster. The log has the error."
	}
}

func (c substrateChecker) logCA(err error) {
	if c.log != nil {
		c.log.Warn("reading the Substrate CA failed", "error", err.Error())
	}
}
