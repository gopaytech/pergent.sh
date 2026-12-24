package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/dashboard"
	"github.com/gopaytech/pergent.sh/internal/engine"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/forge/githubforge"
	"github.com/gopaytech/pergent.sh/internal/forge/gitlabforge"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

// attInstanceUnreachable is the kind of the instance-wide "Needs attention"
// item recorded for an instance of the dashboard that couldn't be connected, by
// Sync or when it was saved; a connection clears it.
const attInstanceUnreachable = dashboard.AttInstanceUnreachable

// connector puts instances in use and takes them out again, while pergent.sh
// runs: it connects to the platform with the instance's credentials and sets
// the result in the maps the engine, the webhooks and the dashboard read. The
// dashboard calls it for a change made in this process, and Sync (sync.go)
// follows what is stored, so the changes made in other pods.
type connector struct {
	reg   *instances.Registry
	store *store.Store
	hc    *http.Client // the platforms' HTTP client; nil means the default
	log   *slog.Logger

	platforms   *syncmap.Map[engine.Platform]
	gitlabHooks *syncmap.Map[string] // webhook secret by GitLab instance
	githubHooks *syncmap.Map[string] // webhook secret by GitHub instance
	// sources and catalogs are the dashboard's readers of repositories, by
	// instance; nil without the dashboard.
	sources  *syncmap.Map[dashboard.RepoSource]
	catalogs *syncmap.Map[dashboard.RepoCatalog]
	// githubRepos resolves a GitHub instance's repository IDs.
	githubRepos func(instance string) githubforge.Repos

	// data replaces the database in a test; nil: store and reg.
	data connectorData

	// mu guards conns and lastAttempt, and is held by every change of the maps
	// above, so that an old attempt never writes after a newer one. It is never
	// held while a platform or the database is asked.
	mu    sync.Mutex
	conns map[string]*connection
	// lastAttempt is the number of the last attempt to connect any instance.
	lastAttempt int64
}

var _ dashboard.Connector = (*connector)(nil)

// Check tries the credentials of inst: the platform must accept them. It
// changes nothing. An error names the instance and what failed, never a
// secret.
func (c *connector) Check(ctx context.Context, inst instances.Instance, s instances.Secrets) error {
	_, err := c.build(ctx, inst, s)
	return err
}

// Connect checks inst, then puts it in use: its platform and its webhook
// secret. Connecting again replaces what was connected. The webhook secret is
// taken first, whether the platform can be reached or not: an instance
// registered in the dashboard accepts its webhooks and queues the events, and
// its runs wait until it is connected. A connection clears the instance's
// "unreachable" item. When a newer Connect, Sync or Disconnect of the instance
// came meanwhile, that one counts: this one changes nothing more and returns
// nil.
func (c *connector) Connect(ctx context.Context, inst instances.Instance, s instances.Secrets) error {
	n := c.begin(inst.Name)
	installed, err := c.attempt(ctx, n, inst, s, nil)
	if err != nil {
		if newest, _ := c.failed(inst.Name, n, failure{target: targetOf(inst)}); !newest {
			return nil
		}
		return err
	}
	if installed {
		c.clearUnreachable(ctx, inst.Name)
	}
	return nil
}

// tracksTokenExpiry reports whether the approver of inst is a bot user's
// token, the only approver whose expiry the dashboard is told about.
func tracksTokenExpiry(inst *config.GitHubInstance) bool {
	return inst != nil && inst.Approver() == config.ApproverToken
}

// setHook makes the webhook secret in s the one the instance's webhooks are
// checked against. An empty secret (not set, or one that can't be opened)
// leaves the instance's webhooks refused. c.mu is held.
func (c *connector) setHook(inst instances.Instance, s instances.Secrets) {
	hooks := c.gitlabHooks
	if inst.Platform == config.PlatformGitHub {
		hooks = c.githubHooks
	}
	if s.WebhookSecret == "" {
		hooks.Delete(inst.Name)
		return
	}
	hooks.Set(inst.Name, s.WebhookSecret)
}

// Disconnect takes the instance called name out of use, and an attempt to
// connect it that is under way changes nothing any more. It is not an error for
// it not to be connected.
func (c *connector) Disconnect(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.takeOut(name)
	delete(c.conns, name)
}

// sourceReader is the reader of instance's repositories that skills are
// installed from: the dashboard's reader of the instance, its review bot or
// review App. An instance not connected, or without the dashboard, has none.
func (c *connector) sourceReader(instance string) (forge.SourceReader, bool) {
	if c.sources == nil {
		return nil, false
	}
	s, ok := c.sources.Get(instance)
	if !ok {
		return nil, false
	}
	r, ok := s.(forge.SourceReader)
	return r, ok
}

// archiveReader is the reader of instance's repository archives that a
// security scan's source is served from: the same reader as sourceReader,
// its review bot or review App. An instance not connected, or without the
// dashboard, has none.
func (c *connector) archiveReader(instance string) (forge.ArchiveReader, bool) {
	if c.sources == nil {
		return nil, false
	}
	s, ok := c.sources.Get(instance)
	if !ok {
		return nil, false
	}
	r, ok := s.(forge.ArchiveReader)
	return r, ok
}

// serveDashboard gives the dashboard the Forge of plat as the reader of the
// instance's repositories and the lister of what can be switched on. A
// platform whose Forge can't do either is named in a warning, with its
// platform.
func (c *connector) serveDashboard(name string, plat engine.Platform) {
	if c.sources == nil || c.catalogs == nil {
		return
	}
	var missing []string
	if s, ok := plat.Forge.(dashboard.RepoSource); ok {
		c.sources.Set(name, s)
	} else {
		missing = append(missing, "Skills & instructions")
	}
	if cat, ok := plat.Forge.(dashboard.RepoCatalog); ok {
		c.catalogs.Set(name, cat)
	} else {
		missing = append(missing, "the add-repository picker")
	}
	if len(missing) > 0 {
		c.log.Warn("dashboard: the instance's review side can't serve "+strings.Join(missing, " or ")+"; they answer 502 there",
			"instance", name, "platform", plat.Kind)
	}
}

// build connects to the platform with the credentials in s and returns the
// instance's platform, changing nothing.
func (c *connector) build(ctx context.Context, inst instances.Instance, s instances.Secrets) (engine.Platform, error) {
	switch {
	case inst.GitLab != nil:
		return c.buildGitLab(ctx, inst.GitLab, s)
	case inst.GitHub != nil:
		return c.buildGitHub(ctx, inst.GitHub, s)
	}
	return engine.Platform{}, fmt.Errorf("instance %q has no platform", inst.Name)
}

// inEnv says where a secret of a config instance comes from: " (VAR)", or
// nothing for an instance of the dashboard, which has no variable.
func inEnv(env string) string {
	if env == "" {
		return ""
	}
	return " (" + env + ")"
}

// missing is an error for the first of the named secrets that is empty;
// secrets are the label and value of each.
func missing(kind, name string, secrets ...[2]string) error {
	for _, s := range secrets {
		if s[1] == "" {
			return fmt.Errorf("%s instance %q: the %s is not set", kind, name, s[0])
		}
	}
	return nil
}

// buildGitLab builds the review and approve clients and checks each token by
// asking who it belongs to; the two must be different users, unless the
// instance approves with the review bot and has no approve token.
func (c *connector) buildGitLab(ctx context.Context, inst *config.Instance, s instances.Secrets) (engine.Platform, error) {
	required := [][2]string{{"review token", s.ReviewToken}}
	if !inst.ApproveWithReviewBot {
		required = append(required, [2]string{"approve token", s.ApproveToken})
	}
	required = append(required, [2]string{"webhook secret", s.WebhookSecret})
	if err := missing("gitlab", inst.Name, required...); err != nil {
		return engine.Platform{}, err
	}
	review := gitlab.New(inst.URL, s.ReviewToken, nil)
	reviewUser, err := review.CurrentUser(ctx)
	if err != nil {
		return engine.Platform{}, fmt.Errorf("gitlab instance %q: the review token%s doesn't work: %w", inst.Name, inEnv(inst.ReviewTokenEnv), err)
	}
	if reviewUser.Username == "" {
		// People address the review bot as @username.
		return engine.Platform{}, fmt.Errorf("gitlab instance %q: the review token%s belongs to a user without a username, so the bot can't be mentioned in commands",
			inst.Name, inEnv(inst.ReviewTokenEnv))
	}
	approve, approveUser := review, reviewUser
	if !inst.ApproveWithReviewBot {
		approve = gitlab.New(inst.URL, s.ApproveToken, nil)
		approveUser, err = approve.CurrentUser(ctx)
		if err != nil {
			return engine.Platform{}, fmt.Errorf("gitlab instance %q: the approve token%s doesn't work: %w", inst.Name, inEnv(inst.ApproveTokenEnv), err)
		}
		if reviewUser.ID == approveUser.ID {
			// One user would approve the reviews it posts itself, which
			// is what approving with the review bot says out loud.
			return engine.Platform{}, fmt.Errorf("gitlab instance %q: the review token%s and the approve token%s belong to the same user; the approve bot must be a separate user, or the instance must approve with the review bot",
				inst.Name, inEnv(inst.ReviewTokenEnv), inEnv(inst.ApproveTokenEnv))
		}
	}
	return engine.Platform{
		Kind:     config.PlatformGitLab,
		Forge:    gitlabforge.NewForge(review, reviewUser),
		Approver: gitlabforge.NewApprover(approve, approveUser),
		GitLab:   review,
	}, nil
}

// buildGitHub builds the review App and the approve side (the review App
// itself, a second App, or a bot user's token) and looks up their bot users
// once: the review App's comments and the approve side's reviews are found by
// them. A key, App or
// token that doesn't work is an error naming the instance and what failed,
// never the secret.
func (c *connector) buildGitHub(ctx context.Context, inst *config.GitHubInstance, s instances.Secrets) (engine.Platform, error) {
	required := [][2]string{{"review App private key", s.ReviewAppKey}}
	switch inst.Approver() {
	case config.ApproverApp:
		required = append(required, [2]string{"approve App private key", s.ApproveAppKey})
	case config.ApproverToken:
		required = append(required, [2]string{"approve token", s.ApproveToken})
	}
	required = append(required, [2]string{"webhook secret", s.WebhookSecret})
	if err := missing("github", inst.Name, required...); err != nil {
		return engine.Platform{}, err
	}
	reviewApp, reviewSlug, reviewBot, err := connectApp(ctx, inst.APIURL, inst.ReviewApp.AppID, s.ReviewAppKey, c.hc)
	if err != nil {
		return engine.Platform{}, fmt.Errorf("github instance %q: the review App (app_id %d) doesn't work: %w",
			inst.Name, inst.ReviewApp.AppID, err)
	}
	instRepos := c.githubRepos(inst.Name)

	var approver *githubforge.Approver
	var ownApps []int64 // Apps whose check runs are never read as CI
	switch inst.Approver() {
	case config.ApproverReviewApp:
		approver = githubforge.NewAppApprover(reviewApp, reviewBot, reviewSlug, instRepos)
	case config.ApproverApp:
		approveApp, approveSlug, approveBot, err := connectApp(ctx, inst.APIURL, inst.ApproveApp.AppID, s.ApproveAppKey, c.hc)
		if err != nil {
			return engine.Platform{}, fmt.Errorf("github instance %q: the approve App (app_id %d) doesn't work: %w",
				inst.Name, inst.ApproveApp.AppID, err)
		}
		approver = githubforge.NewAppApprover(approveApp, approveBot, approveSlug, instRepos)
		ownApps = append(ownApps, inst.ApproveApp.AppID)
	default:
		client := github.NewTokenClient(inst.APIURL, s.ApproveToken, c.hc)
		user, err := client.CurrentUser(ctx)
		if err != nil {
			return engine.Platform{}, fmt.Errorf("github instance %q: the approve token%s doesn't work: %w",
				inst.Name, inEnv(inst.ApproveTokenEnv), err)
		}
		approver = githubforge.NewTokenApprover(client, user.ID, user.Login, instRepos, c.log.With("instance", inst.Name))
	}
	return engine.Platform{
		Kind:     config.PlatformGitHub,
		Forge:    githubforge.NewForge(reviewApp, reviewBot, reviewSlug, instRepos).IgnoreApps(ownApps...),
		Approver: approver,
		GitHub:   &engine.GitHub{App: reviewApp, Approve: approver},
	}, nil
}

// connectApp builds the GitHub App appID and looks up its slug and its bot
// user's ID, which also proves the key belongs to the App. The slug is what
// people mention, kept here so no comment has to ask GitHub for it.
func connectApp(ctx context.Context, apiURL string, appID int64, key string, hc *http.Client) (*github.App, string, int64, error) {
	app, err := github.NewApp(apiURL, appID, key, hc)
	if err != nil {
		return nil, "", 0, err
	}
	slug, bot, err := app.Bot(ctx)
	if err != nil {
		return nil, "", 0, err
	}
	return app, slug, bot, nil
}

// connectAll connects every instance at startup. The config's come first
// and one that can't be connected stops startup. Then the dashboard's are
// loaded: a name that is also in the config stops startup. Sync connects those,
// all at the same time. One that can't be connected is logged and recorded and
// never stops startup, so a platform that is down doesn't take the dashboard
// with it, which is where the instance is fixed.
func (c *connector) connectAll(ctx context.Context) error {
	for _, inst := range c.reg.All() {
		if inst.Source != instances.SourceConfig {
			continue
		}
		s, _, err := c.reg.Secrets(ctx, inst.Name)
		if err != nil {
			return err
		}
		if err := c.Connect(ctx, inst, s); err != nil {
			return err
		}
	}
	if err := c.reg.Load(ctx); err != nil {
		return err
	}
	return c.Sync(ctx)
}

// redactSecrets replaces every secret of s found in text with [REDACTED].
func redactSecrets(text string, s instances.Secrets) string {
	for _, v := range s.Fields() {
		text = strings.ReplaceAll(text, v, "[REDACTED]")
	}
	return text
}
