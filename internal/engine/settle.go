package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// settleAgain is the least time between two times that settle asks for the same
// repository. One that can't be set up would otherwise be tried at every settle.
const settleAgain = time.Hour

// registryLimit is the time that a read of the instances gets (loadInstances).
// The registry holds a lock during the read that a write of the dashboard needs
// too. It is a variable only so that a test can shorten it.
var registryLimit = 10 * time.Second

// loadInstances reads the instances of the dashboard again. Another pod can have
// added or removed one that this pod has not heard of yet. A registry without a
// store has nothing to read.
func (e *Engine) loadInstances(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, registryLimit)
	defer cancel()
	return e.registry().Load(ctx)
}

// askSettle asks the engine loop for an early settle. It never blocks.
func (e *Engine) askSettle() {
	select {
	case e.settleCh() <- struct{}{}:
	default:
	}
}

// settleCh is the channel of askSettle, created on first use with room for one.
func (e *Engine) settleCh() chan struct{} {
	e.settleOnce.Do(func() { e.settleReq = make(chan struct{}, 1) })
	return e.settleReq
}

// settle finds the requests to reconcile a repository that never reached this
// pod, because it did not listen when the signal was sent. It compares what is
// switched on, paused and being removed with the stored projects (unsettled), and
// asks for a reconcile of each repository that differs. It reads only the
// database, and never asks GitLab or GitHub anything.
//
// Three other requests can get lost too, and settle does not look for them. A lost
// recheck of the readiness waits for the next recheck, and a lost check of a code
// graph for the next review. A repository that was switched off before it had a
// project row can keep a queued scan, because no stored project shows it here (see
// wakeLeftReconcile); its graph goes with the next sweepGraphs. All three are about an extra, never about a review.
func (e *Engine) settle(ctx context.Context) {
	if termOver(ctx) {
		return
	}
	keys, err := e.findUnsettled(ctx)
	if err != nil {
		if !termOver(ctx) {
			e.log().Warn("couldn't look for lost requests; pergent.sh tries again in a few minutes", "error", e.redact(err.Error()))
		}
		return
	}
	e.askUnsettled(keys)
}

// findUnsettled reads the lists that unsettled compares. The instances come
// first, as in reconcile: a repository of an unknown one would look switched off.
func (e *Engine) findUnsettled(ctx context.Context) ([]RepoKey, error) {
	if err := e.loadInstances(ctx); err != nil {
		return nil, err
	}
	resolver := e.settings()
	on, paused, err := e.readRepos(ctx, resolver)
	if err != nil {
		return nil, err
	}
	stored, err := e.Store.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	var removing []string
	for _, inst := range e.registry().All() {
		if inst.Removing {
			removing = append(removing, inst.Name)
		}
	}
	return unsettled(on, paused, stored, removing), nil
}

// askUnsettled asks for a reconcile of each of keys that settle did not ask for
// in the last settleAgain. One that this pod can't reach yet is left for a later
// settle: its reconcile would fail, and use up the try of the next hour. One that
// already waits for its reconcile is left too. If that fails, a later settle asks.
func (e *Engine) askUnsettled(keys []RepoKey) {
	now := e.now()
	for k, at := range e.settleTried {
		if now.Sub(at) >= settleAgain || now.Before(at) {
			delete(e.settleTried, k)
		}
	}
	for _, key := range keys {
		k := keyOf(key.Instance, key.Project)
		if _, tried := e.settleTried[k]; tried || e.askedSoon(k) || !e.canReconcile(key) {
			continue
		}
		if e.settleTried == nil {
			e.settleTried = map[repoKey]time.Time{}
		}
		e.settleTried[k] = now
		e.ReconcileSoon(key.Instance, key.Project)
	}
}

// canReconcile reports whether a reconcile of key can work on this pod now. The
// instance must be connected, which can take a while after the registry knows it.
// An instance being removed (a key without a project) and one that is gone need no
// connection: the reconcile then only deletes the rows.
func (e *Engine) canReconcile(key RepoKey) bool {
	if key.Project == "" {
		return true
	}
	if _, known := e.registry().Get(key.Instance); !known {
		return true
	}
	_, connected := e.Platforms.Get(key.Instance)
	return connected
}

// unsettled returns the repositories that a reconcile has something to do for,
// each once, as far as the database shows it:
//   - one that is switched on and has no stored project, or whose missed-push
//     check is still paused (ReviewFrom nil), so its resume was lost;
//   - one on GitLab that is switched on and has no webhook or no deploy token: a
//     setup stores the project first, and a lost lease can cut it off there;
//   - one that is paused and whose missed-push check still runs;
//   - a stored project that is neither switched on nor paused.
//
// An instance in removing gives one key without a project, which stands for all
// its repositories.
func unsettled(on []settings.Effective, paused map[repoKey]bool, stored []store.Project, removing []string) []RepoKey {
	var out []RepoKey
	seen := map[repoKey]bool{}
	add := func(instance, project string) {
		if k := keyOf(instance, project); !seen[k] {
			seen[k] = true
			out = append(out, RepoKey{Instance: instance, Project: project})
		}
	}
	leaving := map[string]bool{}
	for _, name := range removing {
		leaving[name] = true
		add(name, "")
	}
	hasRow := map[repoKey]bool{}
	for _, p := range stored {
		hasRow[keyOf(p.Instance, p.Path)] = true
	}
	platforms := map[repoKey]string{} // of those switched on
	for _, repo := range on {
		k := keyOf(repo.Instance, repo.Project)
		platforms[k] = repo.Platform
		if !leaving[repo.Instance] && !hasRow[k] {
			add(repo.Instance, repo.Project)
		}
	}
	for _, p := range stored {
		if leaving[p.Instance] {
			continue
		}
		k := keyOf(p.Instance, p.Path)
		platform, wanted := platforms[k]
		settled := false
		switch {
		case wanted:
			halfDone := platform == config.PlatformGitLab && (p.HookID == 0 || p.DeployTokenID == 0)
			settled = p.ReviewFrom != nil && !halfDone
		case paused[k]:
			settled = p.ReviewFrom == nil
		}
		if !settled {
			add(p.Instance, p.Path)
		}
	}
	return out
}
