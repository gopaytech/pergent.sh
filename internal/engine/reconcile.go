package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// deployTokenName is the name of the deploy tokens pergent.sh creates.
	deployTokenName = "pergent-sh"
	// deployTokenLife is how long a new deploy token is valid.
	deployTokenLife = 30 * 24 * time.Hour
	// deployTokenRenew is how close to expiry a deploy token is replaced.
	deployTokenRenew = 7 * 24 * time.Hour
)

// HookURL is where the webhook of instance's projects points.
func HookURL(publicURL, instance string) string {
	return config.WebhookURL(publicURL, config.PlatformGitLab, instance)
}

// Reconcile makes the platforms match the repositories switched on, in the
// config or the dashboard (settings.Resolver). First, a dashboard record of a
// repository the config lists is deleted: the config has taken it over. For
// each GitLab repository switched on it stores the project, makes sure its merge request webhook
// exists with the instance's secret, and creates a clone token when there is
// none, the one it has expires within 7 days, or the stored one can't be
// decrypted (the secret key changed). The new token is stored before the old
// one is revoked, so a dispatch never finds none. For each configured GitHub
// repository it stores the review App's installation, the repository ID and
// clone URL, and whether the approve side reaches it (see
// reconcileGitHubRepo). For each stored GitLab project no longer switched on
// it deletes the webhook and the deploy token, then the row; a GitHub
// repository has nothing to delete but its row. A dashboard repository that
// is paused keeps its row, with its dismissals, commands, inline threads and
// finding fates: only its webhook and deploy token go (pauseProject). Its
// review_from is emptied, so the missed-push check skips it, and a resume sets
// it to now (markResumed). Its readiness scans and setup problems go either
// way. A GitLab webhook that GitLab switched off is shown on the dashboard
// (checkWebhookState). One repository's failure is
// logged and the rest continue; the returned error joins them all. At the
// end, an instance being removed in the dashboard whose projects are all gone
// is deleted (finishRemovals). The instances are read again first, as another
// pod can have changed them. When they or the dashboard's repositories can't be
// read, nothing is removed. Tokens and keys are never logged.
// One that came to every repository stores its time (SetReconciled), also when
// some of them failed: the next try is an hour later. One that stopped early does
// not: the term ended on the way, or the database did not answer, and then the
// term often ends a moment later. The next term must do it again.
func (e *Engine) Reconcile(ctx context.Context) error {
	whole, err := e.reconcile(ctx, nil)
	if whole && !termOver(ctx) {
		if err := e.Store.SetReconciled(ctx, e.Setup); err != nil && ctx.Err() == nil {
			// The next term then reconciles once more.
			e.log().Warn("couldn't store the time of the full reconcile", "error", e.redact(err.Error()))
		}
	}
	return err
}

// RepoKey names a repository: its instance and its path (any case). Without a
// Project it stands for every repository of the instance, which is being removed.
type RepoKey struct{ Instance, Project string }

// ReconcileRepos is Reconcile for the repositories keys names alone: each
// one switched on is set up, and the stored project of each one no longer
// switched on is removed, as Reconcile does. No other repository's platform
// is asked anything. The dashboard's switches use it (ReconcileSoon). When it
// stopped early, because the term ended or the database did not answer, all of
// keys are asked for again: nobody else knows them, and the next full Reconcile
// can be an hour away.
func (e *Engine) ReconcileRepos(ctx context.Context, keys []RepoKey) error {
	only := make(map[repoKey]bool, len(keys))
	for _, k := range keys {
		only[keyOf(k.Instance, k.Project)] = true
	}
	whole, err := e.reconcile(ctx, only)
	if !whole || termOver(ctx) {
		e.keepSoonKeys(keys)
	}
	return err
}

// reconcile is Reconcile over every repository (only nil) or those in only.
// whole is false when it stopped before it came to all of them. At the end it
// finishes the removals of instances, unless the instances couldn't be read: an
// old registry can name one that was removed and added again since, and the
// removal deletes by name.
func (e *Engine) reconcile(ctx context.Context, only map[repoKey]bool) (whole bool, err error) {
	if err := e.loadInstances(ctx); err != nil {
		// Without a new instance its projects would look left over, and lose
		// their rows: remove nothing until the instances can be read.
		return false, fmt.Errorf("reconcile: %w", err)
	}
	defer e.finishRemovals(ctx)
	now := e.now()
	asked := func(instance, path string) bool {
		return only == nil || only[keyOf(instance, path)] || only[keyOf(instance, "")]
	}
	var errs []error
	fail := func(err error, args ...any) {
		e.log().Error("reconcile failed", append(args, "error", e.redact(err.Error()))...)
		errs = append(errs, err)
	}

	resolver := e.settings()
	if err := e.dropTakenOver(ctx, resolver); err != nil {
		fail(err)
	}
	repos, paused, err := e.readRepos(ctx, resolver)
	if err != nil {
		// Without the dashboard's repositories every one of them would look
		// removed, and lose its row: remove nothing until they can be read.
		return false, errors.Join(append(errs, fmt.Errorf("reconcile: %w", err))...)
	}

	// The project id each repository switched on resolved to on this pass.
	wanted := make(map[repoKey]bool, len(repos))
	resolved := map[repoKey]int64{}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return false, errors.Join(append(errs, ctx.Err())...)
		}
		if !asked(repo.Instance, repo.Project) {
			continue
		}
		wanted[keyOf(repo.Instance, repo.Project)] = true
		e.refreshOutOfMemory(ctx, repo.Instance, repo.Project)
		e.refreshCloneFailing(ctx, repo.Instance, repo.Project)
		var id int64
		if repo.Platform == config.PlatformGitHub {
			id, err = e.reconcileGitHubRepo(ctx, repo)
		} else {
			id, err = e.reconcileRepo(ctx, repo, now)
		}
		if err != nil {
			fail(fmt.Errorf("reconcile %s on %s: %w", repo.Project, repo.Instance, err),
				"instance", repo.Instance, "project", repo.Project)
			continue
		}
		resolved[keyOf(repo.Instance, repo.Project)] = id
		if err := e.markResumed(ctx, repo.Instance, repo.Project, id); err != nil {
			fail(fmt.Errorf("resume %s on %s: %w", repo.Project, repo.Instance, err),
				"instance", repo.Instance, "project", repo.Project, "project_id", id)
		}
		e.queueSwitchOnScan(ctx, repo.Instance, repo.Project)
	}

	stored, err := e.Store.Projects(ctx)
	if err != nil {
		return false, errors.Join(append(errs, fmt.Errorf("reconcile: list projects: %w", err))...)
	}
	for _, p := range stored {
		if ctx.Err() != nil {
			return false, errors.Join(append(errs, ctx.Err())...)
		}
		if !asked(p.Instance, p.Path) {
			continue
		}
		if keep(p, wanted, resolved) {
			continue
		}
		if paused[keyOf(p.Instance, p.Path)] {
			// The missed-push check skips it until a resume. This first, as
			// it only touches the database: a cleanup on the platform that
			// fails must not leave the check running.
			if err := e.Store.MarkSweepPaused(ctx, p.Instance, p.ProjectID); err != nil {
				fail(fmt.Errorf("pause the missed-push check of %s (project %d) on %s: %w", p.Path, p.ProjectID, p.Instance, err),
					"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
			}
			if err := e.pauseProject(ctx, p); err != nil {
				fail(fmt.Errorf("pause %s (project %d) on %s: %w", p.Path, p.ProjectID, p.Instance, err),
					"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
				continue
			}
			e.dropScans(ctx, p.Instance, p.Path)
			e.dropAttention(ctx, p.Instance, p.Path)
			continue
		}
		if err := e.removeProject(ctx, p); err != nil {
			fail(fmt.Errorf("remove %s (project %d) on %s: %w", p.Path, p.ProjectID, p.Instance, err),
				"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
			continue
		}
		// Switched off: its readiness scans and setup problems go too, the
		// scans first (see readinessItems). (A project row dropped because
		// its path now resolves to another project belongs to a repository
		// still wanted, whose scans and items stay.)
		if !wanted[keyOf(p.Instance, p.Path)] {
			e.dropScans(ctx, p.Instance, p.Path)
			e.dropAttention(ctx, p.Instance, p.Path)
			e.DropGraph(ctx, p.Instance, p.Path)
		}
	}
	// A repository switched off in the dashboard before reconcile ever set
	// it up has no project row, but may have a scan queued.
	for k := range only {
		if !wanted[k] {
			e.dropScans(ctx, k.instance, k.path)
			// A paused repository keeps its graph.
			if !paused[k] {
				e.DropGraph(ctx, k.instance, k.path)
			}
		}
	}
	return true, errors.Join(errs...)
}

// repoKey identifies a repository by instance and path; GitLab and GitHub
// paths are case-insensitive.
type repoKey struct{ instance, path string }

func keyOf(instance, path string) repoKey { return repoKey{instance, strings.ToLower(path)} }

// keep reports whether a stored project is still wanted: it is switched on,
// and its path didn't resolve to another project on this pass (one deleted
// and recreated under the same path). A project switched on whose lookup
// failed is kept.
func keep(p store.Project, wanted map[repoKey]bool, resolved map[repoKey]int64) bool {
	key := keyOf(p.Instance, p.Path)
	if !wanted[key] {
		return false
	}
	id, ok := resolved[key]
	return !ok || id == p.ProjectID
}

// readRepos returns the repositories that are switched on, and those that are
// paused. None is in both. A repository that is paused or resumed at this moment is
// always in one of them, or it would look removed, and reconcile would delete its
// row. So one statement reads both kinds (ListAll). It leaves out the repositories of
// an instance that is not registered; pausedRepos has their paused ones, which
// keep their rows. One that changes after its read is handled by its state before
// the change, and the dashboard asks for its reconcile after each change.
func (e *Engine) readRepos(ctx context.Context, resolver *settings.Resolver) (on []settings.Effective, paused map[repoKey]bool, err error) {
	all, err := resolver.ListAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	paused, err = e.pausedRepos(ctx, resolver)
	if err != nil {
		return nil, nil, err
	}
	return switchedOn(all, paused), paused, nil
}

// switchedOn returns the repositories of all that are switched on, and makes
// paused agree with all: it adds those that all shows as paused, and drops those
// that all shows as switched on.
func switchedOn(all []settings.Effective, paused map[repoKey]bool) []settings.Effective {
	on := make([]settings.Effective, 0, len(all))
	for _, repo := range all {
		if repo.Paused {
			paused[keyOf(repo.Instance, repo.Project)] = true
			continue
		}
		on = append(on, repo)
		delete(paused, keyOf(repo.Instance, repo.Project))
	}
	return on
}

// pausedRepos returns the dashboard repositories that are paused, which the
// config doesn't list (dropTakenOver deletes those).
func (e *Engine) pausedRepos(ctx context.Context, resolver *settings.Resolver) (map[repoKey]bool, error) {
	rows, err := e.Store.AllDashboardRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list dashboard repositories: %w", err)
	}
	out := map[repoKey]bool{}
	for _, row := range rows {
		if !row.Enabled && !resolver.InConfig(row.Instance, row.Project) {
			out[keyOf(row.Instance, row.Project)] = true
		}
	}
	return out, nil
}

// dropTakenOver deletes the dashboard record of every repository the config
// lists, paused or not: the config has taken it over, and the record would
// only mislead.
func (e *Engine) dropTakenOver(ctx context.Context, resolver *settings.Resolver) error {
	rows, err := e.Store.AllDashboardRepos(ctx)
	if err != nil {
		return fmt.Errorf("reconcile: list dashboard repositories: %w", err)
	}
	var errs []error
	for _, row := range rows {
		if !resolver.InConfig(row.Instance, row.Project) {
			continue
		}
		if err := e.Store.DeleteDashboardRepo(ctx, row.Instance, row.Project); err != nil {
			errs = append(errs, fmt.Errorf("delete the dashboard record of %s on %s: %w", row.Project, row.Instance, err))
			continue
		}
		e.log().Info("the config lists this repository: its dashboard record is deleted",
			"instance", row.Instance, "project", row.Project, "created_by", row.CreatedBy)
	}
	return errors.Join(errs...)
}

// reconcileRepo brings one GitLab repository switched on in line and returns
// its project id.
func (e *Engine) reconcileRepo(ctx context.Context, repo settings.Effective, now time.Time) (int64, error) {
	instance := repo.Instance
	gl := e.gitLab(instance)
	if gl == nil {
		return 0, fmt.Errorf("no bots for instance %q", instance)
	}
	secret, _ := e.WebhookSecrets.Get(instance)
	if secret == "" {
		return 0, fmt.Errorf("no webhook secret for instance %q", instance)
	}

	gp, err := gl.GetProject(ctx, repo.Project)
	if err != nil {
		return 0, fmt.Errorf("get project: %w", err)
	}
	p, _, err := e.Store.Project(ctx, instance, gp.ID)
	if err != nil {
		return 0, fmt.Errorf("load project: %w", err)
	}
	p.Instance, p.ProjectID, p.Path, p.HTTPURLToRepo = instance, gp.ID, repo.Project, gp.HTTPURLToRepo
	if err := e.Store.UpsertProject(ctx, p); err != nil {
		return 0, fmt.Errorf("store project: %w", err)
	}
	// The approve bot is a GitLab user that can always approve.
	n, err := gitLabRequiredApprovals(ctx, gl, gp.ID, gp.DefaultBranch)
	e.checkRequiredApprovals(ctx, instance, repo.Project, gp.DefaultBranch, n, err)

	hook, err := gl.EnsureHook(ctx, gp.ID, HookURL(e.Config.PublicURL, instance), secret)
	if err != nil {
		return 0, fmt.Errorf("ensure webhook: %w", err)
	}
	e.checkWebhookState(ctx, instance, repo.Project, hook, now)
	hookID := hook.ID
	if hookID != p.HookID {
		p.HookID = hookID
		if err := e.Store.UpsertProject(ctx, p); err != nil {
			return 0, fmt.Errorf("store webhook id: %w", err)
		}
	}

	if len(p.DeployTokenSealed) > 0 && p.DeployTokenID != 0 && p.DeployTokenExpiresAt.After(now.Add(deployTokenRenew)) {
		if _, err := e.Box.Open(p.DeployTokenSealed); err == nil {
			return gp.ID, nil
		}
		// Sealed with another key (PERGENT_SH_SECRET_KEY changed): the
		// dispatcher can't use it, so replace it now rather than at expiry.
		e.log().Warn("the stored deploy token can't be decrypted with the current secret key; replacing it",
			"instance", instance, "project", repo.Project, "deploy_token_id", p.DeployTokenID)
	}
	old := p.DeployTokenID
	dt, err := gl.CreateDeployToken(ctx, gp.ID, deployTokenName, now.Add(deployTokenLife))
	if err != nil {
		return 0, fmt.Errorf("create deploy token: %w", err)
	}
	if dt.Token == "" || dt.ID == 0 {
		return 0, errors.New("create deploy token: GitLab returned no token")
	}
	p.DeployTokenID, p.DeployTokenUsername = dt.ID, dt.Username
	p.DeployTokenSealed = e.Box.Seal([]byte(dt.Token))
	p.DeployTokenExpiresAt = dt.ExpiresAt
	if p.DeployTokenExpiresAt.IsZero() {
		p.DeployTokenExpiresAt = now.Add(deployTokenLife)
	}
	if err := e.Store.UpsertProject(ctx, p); err != nil {
		// The new token is unknown to the store: revoke it, keep the old.
		if derr := revokeUnknownToken(ctx, gl, gp.ID, dt.ID); derr != nil {
			e.log().Warn("couldn't revoke the deploy token that wasn't stored", "instance", instance,
				"project", repo.Project, "deploy_token_id", dt.ID, "error", e.redact(derr.Error()))
		}
		return 0, fmt.Errorf("store deploy token: %w", err)
	}
	e.log().Info("deploy token created", "instance", instance, "project", repo.Project,
		"deploy_token_id", dt.ID, "expires_at", p.DeployTokenExpiresAt, "replaced", old)
	if old != 0 && old != dt.ID {
		if err := revokeUnknownToken(ctx, gl, gp.ID, old); err != nil {
			return 0, fmt.Errorf("revoke the replaced deploy token %d: %w", old, err)
		}
	}
	return gp.ID, nil
}

// checkWebhookState records webhook_disabled when the hook list showed that
// GitLab switched the webhook off: a status other than executable, or a
// disabled_until still to come. It clears the item when the list showed the
// hook executable. An older GitLab sends neither field, and a hook just
// created has neither: the item stays as it was.
func (e *Engine) checkWebhookState(ctx context.Context, instance, project string, hook gitlab.Hook, now time.Time) {
	switch {
	case hook.AlertStatus != "" && hook.AlertStatus != "executable",
		hook.DisabledUntil != nil && hook.DisabledUntil.After(now):
		e.setAttention(ctx, instance, project, attWebhookDisabled, webhookDisabledNote)
	case hook.AlertStatus == "executable":
		e.clearAttention(ctx, instance, project, attWebhookDisabled)
	}
}

// markResumed starts the missed-push check again for a repository switched on
// whose check was paused, from the database's now: the check compares that
// time with times the database set. A push made during the pause is not
// reviewed, as no webhook came for it either. A repository whose check was
// not paused is left alone. On an error the next reconcile tries again.
func (e *Engine) markResumed(ctx context.Context, instance, project string, projectID int64) error {
	now, err := e.Store.Now(ctx)
	if err != nil {
		return fmt.Errorf("read the database's clock: %w", err)
	}
	resumed, err := e.Store.MarkSweepResumed(ctx, instance, projectID, now)
	if err != nil {
		return fmt.Errorf("start the missed-push check again: %w", err)
	}
	if resumed {
		e.log().Info("repository resumed: the missed-push check starts from now",
			"instance", instance, "project", project, "project_id", projectID)
	}
	return nil
}

// revokeUnknownToken revokes a deploy token that the store does not name: one it
// refused, or one it has just replaced. It also runs after the term has ended and
// in a shutdown. No other pod knows the token, so nobody would revoke it later,
// and it would stay valid until it expires.
func revokeUnknownToken(ctx context.Context, gl *gitlab.Client, projectID, tokenID int64) error {
	sctx, cancel := settleCtx(lease.Without(ctx))
	defer cancel()
	return gl.DeleteDeployToken(sctx, projectID, tokenID)
}

// removeProject deletes a project's webhook and deploy token from GitLab,
// then its row. The row stays when GitLab refuses, so the next pass retries.
// A project of a GitLab instance that is gone (from the config and the
// dashboard) can't be reached:
// its row is dropped with a warning, and its deploy token expires on its own
// within 30 days. A GitHub repository has no webhook or stored token of its
// own: only its row is deleted. Its security scan is cancelled first (its Job
// deleted); its scans and findings stay.
func (e *Engine) removeProject(ctx context.Context, p store.Project) error {
	e.cancelSecurityScanOf(ctx, p.Instance, p.Path)
	platform, configured := e.registry().Platform(p.Instance)
	if platform == config.PlatformGitHub || (!configured && p.InstallationID != 0) {
		if err := e.Store.DeleteProject(ctx, p.Instance, p.ProjectID); err != nil {
			return fmt.Errorf("delete project row: %w", err)
		}
		e.log().Info("repository switched off: its row is deleted",
			"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
		return nil
	}
	if !configured {
		if err := e.Store.DeleteProject(ctx, p.Instance, p.ProjectID); err != nil {
			return fmt.Errorf("delete project row: %w", err)
		}
		e.log().Warn("forgot a project of a GitLab instance no longer configured; its webhook stays and its deploy token expires on its own",
			"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID,
			"hook_id", p.HookID, "deploy_token_id", p.DeployTokenID, "deploy_token_expires_at", p.DeployTokenExpiresAt)
		return nil
	}
	gl := e.gitLab(p.Instance)
	if gl == nil {
		if inst, _ := e.registry().Get(p.Instance); inst.Removing {
			// An instance being removed that pergent.sh isn't connected to
			// (it never was, or pergent.sh restarted meanwhile): its
			// webhooks can't be reached, and the removal must not wait for
			// them for ever.
			if err := e.Store.DeleteProject(ctx, p.Instance, p.ProjectID); err != nil {
				return fmt.Errorf("delete project row: %w", err)
			}
			e.log().Warn("forgot a project of an instance being removed that isn't connected; its webhook stays and its deploy token expires on its own",
				"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID,
				"hook_id", p.HookID, "deploy_token_id", p.DeployTokenID, "deploy_token_expires_at", p.DeployTokenExpiresAt)
			return nil
		}
		return fmt.Errorf("no bots for instance %q", p.Instance)
	}
	if err := unhook(ctx, gl, p); err != nil {
		return err
	}
	if err := e.Store.DeleteProject(ctx, p.Instance, p.ProjectID); err != nil {
		return fmt.Errorf("delete project row: %w", err)
	}
	e.log().Info("repository switched off: webhook and deploy token removed",
		"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
	return nil
}

// unhook deletes the webhook and the deploy token of GitLab project p, each
// when it has one.
func unhook(ctx context.Context, gl *gitlab.Client, p store.Project) error {
	var errs []error
	if p.HookID != 0 {
		if err := gl.DeleteHook(ctx, p.ProjectID, p.HookID); err != nil {
			errs = append(errs, fmt.Errorf("delete webhook: %w", err))
		}
	}
	if p.DeployTokenID != 0 {
		if err := gl.DeleteDeployToken(ctx, p.ProjectID, p.DeployTokenID); err != nil {
			errs = append(errs, fmt.Errorf("revoke deploy token: %w", err))
		}
	}
	return errors.Join(errs...)
}

// pauseProject takes a paused repository's webhook and deploy token off
// GitLab and stores its row without them. The row stays, and with it the
// dismissals, commands, inline threads and finding fates of its merge
// requests, so a resume picks them up again; DeleteProject is never called.
// One with neither (paused before) asks GitLab nothing. A GitHub row, and
// one of an instance pergent.sh can't reach, are left as they are.
func (e *Engine) pauseProject(ctx context.Context, p store.Project) error {
	if p.HookID == 0 && p.DeployTokenID == 0 {
		return nil
	}
	gl := e.gitLab(p.Instance)
	if gl == nil {
		return nil
	}
	if err := unhook(ctx, gl, p); err != nil {
		return err
	}
	p.HookID, p.DeployTokenID, p.DeployTokenUsername = 0, 0, ""
	p.DeployTokenSealed, p.DeployTokenExpiresAt = nil, time.Time{}
	if err := e.Store.UpsertProject(ctx, p); err != nil {
		return fmt.Errorf("store project: %w", err)
	}
	e.log().Info("repository paused: webhook and deploy token removed, its row kept",
		"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
	return nil
}

// gitLab is the review bot's GitLab client of a configured GitLab instance,
// or nil. Reconcile's webhooks and deploy tokens are GitLab's alone.
func (e *Engine) gitLab(instance string) *gitlab.Client {
	if platform, _ := e.registry().Platform(instance); platform != config.PlatformGitLab {
		return nil
	}
	plat, _ := e.Platforms.Get(instance)
	return plat.GitLab
}

// reconcileGitHubRepo stores one GitHub repository switched on and returns its
// ID: the review App's installation on it (an App not installed there
// leaves any stored row without one, so its runs are reported as such), the
// repository ID and clone URL read through that installation, whether the
// review App may post inline threads there (its Pull requests permission is
// Read and write) and whether the approve side reaches it. An approve side
// that doesn't is a warning, not an error: reviews still run and are
// published without approval. When the
// approve side can't be asked, the stored answer is kept (a new repository
// is assumed reachable: a failed approval is retried, never recorded as
// made).
func (e *Engine) reconcileGitHubRepo(ctx context.Context, repo settings.Effective) (int64, error) {
	instance := repo.Instance
	plat, ok := e.Platforms.Get(instance)
	if platform, _ := e.registry().Platform(instance); platform != config.PlatformGitHub || !ok || !plat.isGitHub() ||
		plat.GitHub == nil || plat.GitHub.App == nil || plat.GitHub.Approve == nil {
		return 0, fmt.Errorf("no bots for instance %q", instance)
	}
	owner, name, _ := strings.Cut(repo.Project, "/")
	app := plat.GitHub.App

	info, err := app.InstallationInfo(ctx, owner, name)
	installation := info.ID
	if errors.Is(err, github.ErrNotFound) {
		if ferr := e.forgetInstallation(ctx, instance, repo.Project); ferr != nil {
			return 0, ferr
		}
		return 0, errors.New("the pergent review App isn't installed on the repository")
	}
	if err != nil {
		return 0, fmt.Errorf("find the review App's installation: %w", err)
	}
	gr, err := app.Client(installation).Repo(ctx, owner, name)
	if err != nil {
		return 0, fmt.Errorf("get repository: %w", err)
	}
	if gr.ID == 0 || gr.CloneURL == "" {
		return 0, errors.New("get repository: GitHub returned no id or clone URL")
	}
	p, found, err := e.Store.Project(ctx, instance, gr.ID)
	if err != nil {
		return 0, fmt.Errorf("load project: %w", err)
	}
	reach, reachErr := plat.GitHub.Approve.CanReach(ctx, owner, name)
	if reachErr != nil {
		reach = !found || p.ApproveAvailable
	}
	p.Instance, p.ProjectID, p.Path, p.HTTPURLToRepo = instance, gr.ID, repo.Project, gr.CloneURL
	p.InstallationID, p.ApproveAvailable = installation, reach
	// The same read that found the installation says whether the review App
	// may post inline threads; a read that failed already ended the pass
	// above, so the stored answer is only ever replaced by a fresh one.
	p.InlineAvailable = info.PullRequestsWrite()
	// And whether it may read classic branch protection (Administration:
	// Read); without it a "require conversation resolution" rule reads as off.
	p.ProtectionReadable = info.AdministrationRead()
	if err := e.Store.UpsertGitHubProject(ctx, p); err != nil {
		return 0, fmt.Errorf("store project: %w", err)
	}
	// What the CI results need: Actions: Read for logs and reports, and the
	// check_run event, which wakes a waiting run without the sweep.
	if err := e.Store.SetProjectCIAccess(ctx, instance, gr.ID, info.ActionsRead(), info.HasEvent("check_run")); err != nil {
		return 0, fmt.Errorf("store CI access: %w", err)
	}
	if reachErr != nil {
		return 0, fmt.Errorf("check whether the approve side reaches the repository: %w", reachErr)
	}
	if !reach {
		e.log().Warn("the approve side can't reach the repository: its reviews are published without approval",
			"instance", instance, "project", repo.Project, "project_id", gr.ID)
		e.setAttention(ctx, instance, repo.Project, attApproverUnreachable, e.approverUnreachableNote(instance))
		// Nothing is approved here, so how many approvals merging needs
		// can't matter: its item would only go stale.
		e.clearAttention(ctx, instance, repo.Project, attSingleApproval)
		return gr.ID, nil
	}
	e.clearAttention(ctx, instance, repo.Project, attApproverUnreachable)
	c := app.Client(installation)
	n, err := gitHubRequiredApprovals(ctx, c, owner, name, gr.DefaultBranch)
	if errors.Is(err, errClassicProtection) {
		// The classic rule can't be read. If the branch has no protection at
		// all, no approval is needed: that is known, and it is 0. Only this
		// case reads the branch, as only here the answer can change. If the
		// read fails, the first error stands.
		if b, berr := c.Branch(ctx, owner, name, gr.DefaultBranch); berr == nil && !b.Protected {
			n, err = 0, nil
		}
	}
	e.checkRequiredApprovals(ctx, instance, repo.Project, gr.DefaultBranch, n, err)
	return gr.ID, nil
}

// singleApproval is the warning for a repository whose default branch can be
// merged with one approval (or none).
const singleApproval = "one approval is enough to merge here, so pergent's approval alone can unlock it; add a rule requiring a human approval"

// checkRequiredApprovals logs what reading the approvals needed to merge a
// repository's default branch found: a warning when n is at most 1, as the
// approve bot's approval alone then unlocks the merge. The dashboard's
// single_approval item is recorded with that warning and cleared once n is 2
// or more. A read that failed (err) is logged at info, once per repository
// in a term, and leaves the item as it was: the check never fails
// reconcile.
func (e *Engine) checkRequiredApprovals(ctx context.Context, instance, path, branch string, n int, err error) {
	if err != nil {
		key := keyOf(instance, path)
		e.uncheckedMu.Lock()
		seen := e.unchecked[key]
		if e.unchecked == nil {
			e.unchecked = map[repoKey]bool{}
		}
		e.unchecked[key] = true
		e.uncheckedMu.Unlock()
		if !seen {
			e.log().Info("couldn't check how many approvals merging needs; make sure a human approval is required",
				"instance", instance, "project", path, "branch", branch, "error", e.redact(err.Error()))
		}
		return
	}
	if n <= 1 {
		e.log().Warn(path+": "+singleApproval,
			"instance", instance, "project", path, "branch", branch, "required_approvals", n)
		e.setAttention(ctx, instance, path, attSingleApproval, singleApprovalNote)
		return
	}
	e.clearAttention(ctx, instance, path, attSingleApproval)
}

// gitLabRequiredApprovals is the most approvals any approval rule that
// applies to branch requires (security report rules aside); with none, the
// project's own approvals_before_merge.
func gitLabRequiredApprovals(ctx context.Context, gl *gitlab.Client, projectID int64, branch string) (int, error) {
	rules, err := gl.ApprovalRules(ctx, projectID)
	if err != nil {
		return 0, fmt.Errorf("read the approval rules: %w", err)
	}
	n, found := 0, false
	for _, r := range rules {
		if r.RuleType == "report_approver" || !ruleApplies(r, branch) {
			continue
		}
		n, found = max(n, r.ApprovalsRequired), true
	}
	if found {
		return n, nil
	}
	n, err = gl.ApprovalsBeforeMerge(ctx, projectID)
	if err != nil {
		return 0, fmt.Errorf("read the project's approvals: %w", err)
	}
	return n, nil
}

// ruleApplies reports whether a GitLab approval rule applies to branch: one
// with no protected branches applies to all branches, one for all protected
// branches is taken to apply (a default branch is protected by default), and
// otherwise one of its protected branch names, "*" matching anything, has to
// match.
func ruleApplies(r gitlab.ApprovalRule, branch string) bool {
	if r.AppliesToAllProtectedBranches || len(r.ProtectedBranches) == 0 {
		return true
	}
	for _, pb := range r.ProtectedBranches {
		if wildcardMatch(pb.Name, branch) {
			return true
		}
	}
	return false
}

// wildcardMatch matches name against GitLab's protected branch pattern, in
// which "*" matches any run of characters ("/" included).
func wildcardMatch(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	name = name[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(name, mid)
		if i < 0 {
			return false
		}
		name = name[i+len(mid):]
	}
	return strings.HasSuffix(name, parts[len(parts)-1])
}

// gitHubRequiredApprovals is the most approving reviews branch needs: from
// the rulesets that apply to it and from its classic protection rule, which
// GitHub both enforces. The classic rule needs the Administration
// permission to read; when it can't be read, the rulesets' count stands, and
// with no ruleset count either, the check fails with errClassicProtection.
// The caller may then read the branch: one with no protection needs 0.
func gitHubRequiredApprovals(ctx context.Context, c *github.Client, owner, name, branch string) (int, error) {
	if branch == "" {
		return 0, errors.New("GitHub returned no default branch")
	}
	n, found, err := c.RulesetApprovals(ctx, owner, name, branch)
	if err != nil {
		return 0, fmt.Errorf("read the branch's rules: %w", err)
	}
	if found && n > 1 {
		return n, nil
	}
	classic, err := c.ProtectionApprovals(ctx, owner, name, branch)
	switch {
	case err == nil:
		return max(n, classic), nil
	case found:
		return n, nil
	default:
		return 0, fmt.Errorf("%w: %w", errClassicProtection, err)
	}
}

// errClassicProtection is gitHubRequiredApprovals' failure when no ruleset
// requires reviews and the classic protection rule can't be read (it needs
// the Administration permission).
var errClassicProtection = errors.New("no ruleset requires reviews, and the branch protection can't be read")

// forgetInstallation clears the stored installation of instance's repository
// path (the review App was uninstalled), so dispatch reports its runs instead
// of trying a token that no longer works.
func (e *Engine) forgetInstallation(ctx context.Context, instance, path string) error {
	stored, err := e.Store.Projects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	for _, p := range stored {
		if keyOf(p.Instance, p.Path) != keyOf(instance, path) || p.InstallationID == 0 {
			continue
		}
		p.InstallationID = 0
		if err := e.Store.UpsertGitHubProject(ctx, p); err != nil {
			return fmt.Errorf("store project: %w", err)
		}
	}
	return nil
}
