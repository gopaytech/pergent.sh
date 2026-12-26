package engine

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/jackc/pgx/v5"
)

const (
	testHookURL      = "https://pergent.example.com/webhooks/gitlab/main"
	newDeployToken   = "new-deploy-token-example"
	newDeployTokenID = int64(42)
	newDeployUser    = "gitlab+deploy-token-42"
	newHookID        = int64(31)
)

func reconcile(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.Engine.Reconcile(env.ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

// serveProject routes what Reconcile needs for project id at path: the
// project lookup, an empty hook list, hook creation and deploy token creation.
func serveProject(env *testEnv, id int64, path string) {
	pid := "/projects/" + strconv.FormatInt(id, 10)
	env.GitLab.Reply(http.MethodGet, "/projects/"+strings.ReplaceAll(path, "/", "%2F"), http.StatusOK, map[string]any{
		"id": id, "path_with_namespace": path, "http_url_to_repo": "https://gitlab.example.com/" + path + ".git",
	})
	env.GitLab.Reply(http.MethodGet, pid+"/hooks", http.StatusOK, `[]`)
	env.GitLab.Reply(http.MethodPost, pid+"/hooks", http.StatusCreated, map[string]any{"id": newHookID, "url": testHookURL})
	env.GitLab.Reply(http.MethodPost, pid+"/deploy_tokens", http.StatusCreated, map[string]any{
		"id": newDeployTokenID, "username": newDeployUser, "token": newDeployToken,
		"expires_at": env.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339),
	})
}

func project(t *testing.T, env *testEnv, id int64) (store.Project, bool) {
	t.Helper()
	p, ok, err := env.Store.Project(env.ctx, testInstance, id)
	if err != nil {
		t.Fatal(err)
	}
	return p, ok
}

func TestReconcileCreatesHookAndToken(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	if err := env.Store.DeleteProject(env.ctx, testInstance, testProjectID); err != nil {
		t.Fatal(err)
	}
	serveProject(env, testProjectID, testProjectPath)

	reconcile(t, env)

	hooks := env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")
	if len(hooks) != 1 {
		t.Fatalf("got %d hook creations, want 1", len(hooks))
	}
	hook := hooks[0].JSON(t)
	if hook["url"] != testHookURL || hook["token"] != testWebhookSecret || hook["merge_requests_events"] != true {
		t.Errorf("hook = %v", hook)
	}
	if hooks[0].Token != testReviewToken {
		t.Errorf("hook created with token %q, want the review bot's", hooks[0].Token)
	}

	tokens := env.GitLab.Requests(http.MethodPost, "/projects/7/deploy_tokens")
	if len(tokens) != 1 {
		t.Fatalf("got %d deploy token creations, want 1", len(tokens))
	}
	dt := tokens[0].JSON(t)
	wantExp := env.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if dt["name"] != "pergent-sh" || dt["expires_at"] != wantExp {
		t.Errorf("deploy token request = %v, want name pergent-sh expiring %s", dt, wantExp)
	}
	if n := len(env.GitLab.Requests(http.MethodDelete, "")); n != 0 {
		t.Errorf("made %d deletes on a first reconcile", n)
	}

	p, ok := project(t, env, testProjectID)
	if !ok {
		t.Fatal("project not stored")
	}
	if p.Path != testProjectPath || p.HTTPURLToRepo != testRepoURL || p.HookID != newHookID ||
		p.DeployTokenID != newDeployTokenID || p.DeployTokenUsername != newDeployUser {
		t.Errorf("project = %+v", p)
	}
	if !p.DeployTokenExpiresAt.Equal(env.Now().Add(30 * 24 * time.Hour)) {
		t.Errorf("deploy token expires %s", p.DeployTokenExpiresAt)
	}
	if bytes.Contains(p.DeployTokenSealed, []byte(newDeployToken)) {
		t.Errorf("the deploy token is stored in the clear")
	}
	plain, err := env.Box.Open(p.DeployTokenSealed)
	if err != nil || string(plain) != newDeployToken {
		t.Errorf("sealed token opens to %q, %v; want %q", plain, err, newDeployToken)
	}
	for _, secret := range []string{newDeployToken, testWebhookSecret, testReviewToken} {
		if strings.Contains(env.Logs(), secret) {
			t.Errorf("a secret reached the log:\n%s", env.Logs())
		}
	}
}

func TestReconcileKeepsFreshToken(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t) // the seeded token expires in 30 days
	serveProject(env, testProjectID, testProjectPath)
	env.GitLab.Reply(http.MethodGet, "/projects/7/hooks", http.StatusOK, []map[string]any{{"id": 11, "url": testHookURL}})
	env.GitLab.Reply(http.MethodPut, "/projects/7/hooks/11", http.StatusOK, map[string]any{"id": 11, "url": testHookURL})

	reconcile(t, env)

	if n := len(env.GitLab.Requests(http.MethodPut, "/projects/7/hooks/11")); n != 1 {
		t.Errorf("got %d hook updates, want 1", n)
	}
	if n := len(env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")); n != 0 {
		t.Errorf("created %d hooks although one exists", n)
	}
	if n := len(env.GitLab.Requests("", "/projects/7/deploy_tokens")); n != 0 {
		t.Errorf("touched the deploy token %d times, want never", n)
	}
	p, _ := project(t, env, testProjectID)
	if p.DeployTokenID != 12 || p.HookID != 11 {
		t.Errorf("project = %+v", p)
	}
}

func TestReconcileRotatesExpiringToken(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.SeedProject(func(p *store.Project) { p.DeployTokenExpiresAt = env.Now().Add(6 * 24 * time.Hour) })
	serveProject(env, testProjectID, testProjectPath)
	var storedAtDelete store.Project
	env.GitLab.Handle(http.MethodDelete, "/projects/7/deploy_tokens/12", func(w http.ResponseWriter, _ *http.Request) {
		storedAtDelete, _ = project(t, env, testProjectID)
		w.WriteHeader(http.StatusNoContent)
	})

	reconcile(t, env)

	if n := len(env.GitLab.Requests(http.MethodPost, "/projects/7/deploy_tokens")); n != 1 {
		t.Fatalf("got %d deploy token creations, want 1", n)
	}
	dels := env.GitLab.Requests(http.MethodDelete, "/projects/7/deploy_tokens/12")
	if len(dels) != 1 || dels[0].Token != testReviewToken {
		t.Fatalf("old token deletes = %d, want 1 by the review bot", len(dels))
	}
	if storedAtDelete.DeployTokenID != newDeployTokenID {
		t.Errorf("the old token was deleted before the new one was stored (stored id %d)", storedAtDelete.DeployTokenID)
	}
	p, _ := project(t, env, testProjectID)
	plain, err := env.Box.Open(p.DeployTokenSealed)
	if p.DeployTokenID != newDeployTokenID || err != nil || string(plain) != newDeployToken {
		t.Errorf("project token = %d, %q, %v", p.DeployTokenID, plain, err)
	}
}

// A fresh token sealed with another key (PERGENT_SH_SECRET_KEY changed) is
// useless to the dispatcher: it is replaced at once, not at expiry.
func TestReconcileReplacesTokenSealedWithAnotherKey(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	other, err := secretbox.New("ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA=")
	if err != nil {
		t.Fatal(err)
	}
	env.SeedProject(func(p *store.Project) { p.DeployTokenSealed = other.Seal([]byte(testDeployToken)) })
	serveProject(env, testProjectID, testProjectPath)
	var storedAtDelete store.Project
	env.GitLab.Handle(http.MethodDelete, "/projects/7/deploy_tokens/12", func(w http.ResponseWriter, _ *http.Request) {
		storedAtDelete, _ = project(t, env, testProjectID)
		w.WriteHeader(http.StatusNoContent)
	})

	reconcile(t, env)

	if n := len(env.GitLab.Requests(http.MethodPost, "/projects/7/deploy_tokens")); n != 1 {
		t.Fatalf("got %d deploy token creations, want 1", n)
	}
	if n := len(env.GitLab.Requests(http.MethodDelete, "/projects/7/deploy_tokens/12")); n != 1 {
		t.Fatalf("old token deletes = %d, want 1", n)
	}
	if storedAtDelete.DeployTokenID != newDeployTokenID {
		t.Errorf("the old token was deleted before the new one was stored (stored id %d)", storedAtDelete.DeployTokenID)
	}
	p, _ := project(t, env, testProjectID)
	plain, err := env.Box.Open(p.DeployTokenSealed)
	if p.DeployTokenID != newDeployTokenID || err != nil || string(plain) != newDeployToken {
		t.Errorf("project token = %d, %q, %v", p.DeployTokenID, plain, err)
	}
	if !strings.Contains(env.Logs(), "level=WARN") {
		t.Errorf("the unreadable token wasn't logged as a warning:\n%s", env.Logs())
	}
	for _, secret := range []string{newDeployToken, testDeployToken} {
		if strings.Contains(env.Logs(), secret) {
			t.Errorf("a token reached the log:\n%s", env.Logs())
		}
	}
}

// A token that can't be created leaves the old one in place.
func TestReconcileTokenCreationFailureKeepsOldToken(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.SeedProject(func(p *store.Project) { p.DeployTokenExpiresAt = env.Now().Add(24 * time.Hour) })
	serveProject(env, testProjectID, testProjectPath)
	env.GitLab.Reply(http.MethodPost, "/projects/7/deploy_tokens", http.StatusForbidden, `{"message":"403 Forbidden"}`)

	if err := env.Engine.Reconcile(env.ctx); err == nil {
		t.Fatal("Reconcile succeeded although the token couldn't be created")
	}
	if n := len(env.GitLab.Requests(http.MethodDelete, "")); n != 0 {
		t.Errorf("deleted %d things although no new token exists", n)
	}
	p, _ := project(t, env, testProjectID)
	if p.DeployTokenID != 12 {
		t.Errorf("project token id = %d, want the old 12 kept", p.DeployTokenID)
	}
}

func TestReconcileRemovesUnconfigured(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	env.SeedProject(func(p *store.Project) {
		p.ProjectID, p.Path, p.HookID, p.DeployTokenID = 8, "acme/old", 21, 22
	})
	env.GitLab.Reply(http.MethodDelete, "/projects/8/hooks/21", http.StatusNoContent, nil)
	env.GitLab.Reply(http.MethodDelete, "/projects/8/deploy_tokens/22", http.StatusNoContent, nil)

	reconcile(t, env)

	for _, path := range []string{"/projects/8/hooks/21", "/projects/8/deploy_tokens/22"} {
		reqs := env.GitLab.Requests(http.MethodDelete, path)
		if len(reqs) != 1 || reqs[0].Token != testReviewToken {
			t.Errorf("DELETE %s: %d requests, want 1 by the review bot", path, len(reqs))
		}
	}
	if _, ok := project(t, env, 8); ok {
		t.Errorf("the unconfigured project is still stored")
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Errorf("the configured project was removed")
	}
}

// A removal GitLab refuses keeps the row, so it is tried again.
func TestReconcileRemovalFailureKeepsRow(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	env.SeedProject(func(p *store.Project) {
		p.ProjectID, p.Path, p.HookID, p.DeployTokenID = 8, "acme/old", 21, 22
	})
	env.GitLab.Reply(http.MethodDelete, "/projects/8/hooks/21", http.StatusForbidden, `{"message":"403 Forbidden"}`)
	env.GitLab.Reply(http.MethodDelete, "/projects/8/deploy_tokens/22", http.StatusNoContent, nil)

	if err := env.Engine.Reconcile(env.ctx); err == nil {
		t.Fatal("Reconcile succeeded although the hook couldn't be deleted")
	}
	if _, ok := project(t, env, 8); !ok {
		t.Errorf("the row was removed although its hook is still there")
	}
}

// One repository's failure is logged and joined; the others are reconciled,
// and a configured project that couldn't be looked up is never removed.
func TestReconcileOneRepoFailureDoesNotStopOthers(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.Repositories = []config.Repository{
		{GitLab: testInstance, Project: testProjectPath, FailureStatus: config.FailureStatusFailed, BlockingStatus: config.BlockingStatusFailed},
		{GitLab: testInstance, Project: "acme/gadgets", FailureStatus: config.FailureStatusFailed, BlockingStatus: config.BlockingStatusFailed},
	}
	env.GitLab.Reply(http.MethodGet, "/projects/acme%2Fwidgets", http.StatusForbidden, `{"message":"403 Forbidden"}`)
	serveProject(env, 9, "acme/gadgets")

	err := env.Engine.Reconcile(env.ctx)
	if err == nil || !strings.Contains(err.Error(), testProjectPath) {
		t.Fatalf("Reconcile = %v, want an error naming %s", err, testProjectPath)
	}
	if !strings.Contains(env.Logs(), testProjectPath) {
		t.Errorf("the failure was not logged:\n%s", env.Logs())
	}
	if p, ok := project(t, env, 9); !ok || p.HookID != newHookID || p.DeployTokenID != newDeployTokenID {
		t.Errorf("acme/gadgets = %+v, %v; want reconciled", p, ok)
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Errorf("acme/widgets was removed although it is configured")
	}
	if n := len(env.GitLab.Requests(http.MethodDelete, "")); n != 0 {
		t.Errorf("made %d deletes", n)
	}
}

// A project deleted and recreated under a configured path is a new project:
// the old row is cleaned up and the new one set up.
func TestReconcileReplacesRecreatedProject(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t) // project 7 at acme/widgets, hook 11, token 12
	serveProject(env, 9, testProjectPath)
	env.GitLab.Reply(http.MethodDelete, "/projects/7/hooks/11", http.StatusNotFound, `{"message":"404 Project Not Found"}`)
	env.GitLab.Reply(http.MethodDelete, "/projects/7/deploy_tokens/12", http.StatusNotFound, `{"message":"404 Project Not Found"}`)

	reconcile(t, env)

	if _, ok := project(t, env, testProjectID); ok {
		t.Errorf("the old project's row is still stored")
	}
	if p, ok := project(t, env, 9); !ok || p.HookID != newHookID || p.DeployTokenID != newDeployTokenID {
		t.Errorf("new project = %+v, %v", p, ok)
	}
}

// A project of an instance removed from the config can't be reached: its row
// is dropped with one warning, not reported as an error every hour.
func TestReconcileForgetsProjectOfRemovedInstance(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	env.SeedProject(func(p *store.Project) {
		p.Instance, p.ProjectID, p.Path, p.HookID, p.DeployTokenID = "old", 8, "acme/old", 21, 22
	})

	reconcile(t, env)

	if _, ok, err := env.Store.Project(env.ctx, "old", 8); err != nil || ok {
		t.Errorf("the removed instance's project is still stored (%v)", err)
	}
	if n := len(env.GitLab.Requests("", "/projects/8/hooks/21")) + len(env.GitLab.Requests("", "/projects/8/deploy_tokens/22")); n != 0 {
		t.Errorf("made %d requests for a project of a removed instance", n)
	}
	if got := strings.Count(env.Logs(), "level=WARN"); got != 1 {
		t.Errorf("got %d warnings, want 1:\n%s", got, env.Logs())
	}
	if strings.Contains(env.Logs(), "level=ERROR") {
		t.Errorf("logged an error:\n%s", env.Logs())
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Errorf("the configured project was removed")
	}
}

// storeLab stores the instance "lab" and a repository of it that is switched on
// and set up, as another pod did. The registry of the engine doesn't know lab.
func storeLab(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.Store.CreateInstance(env.ctx, store.InstanceRow{Name: "lab", Platform: config.PlatformGitLab, URL: "https://gitlab.lab.example.com"},
		nil, env.Now()); err != nil {
		t.Fatal(err)
	}
	dashboardRepo(t, env, store.DashboardRepo{Instance: "lab", Project: "acme/gadgets", CreatedBy: "alice"})
	if err := env.Store.UpsertProject(env.ctx, store.Project{Instance: "lab", ProjectID: 4, Path: "acme/gadgets", HookID: 11}); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Engine.Instances.Get("lab"); ok {
		t.Fatal("the registry knows lab, so the test proves nothing")
	}
}

// wantLabProject fails the test unless the project of storeLab is still stored.
func wantLabProject(t *testing.T, env *testEnv) {
	t.Helper()
	if _, ok, err := env.Store.Project(env.ctx, "lab", 4); err != nil || !ok {
		t.Errorf("the project of lab = %v, %v; want it kept:\n%s", ok, err, env.Logs())
	}
}

// A leader that has not heard of a new instance reads it before it looks for
// projects to remove. It is not connected to it yet, so it can't take anything
// off that platform either.
func TestReconcileLoadsTheInstancesFirst(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	storeLab(t, env)

	if err := env.Engine.Reconcile(env.ctx); err == nil || !strings.Contains(err.Error(), `no bots for instance "lab"`) {
		t.Errorf("Reconcile = %v, want that lab isn't connected", err)
	}
	wantLabProject(t, env)

	if err := env.Store.DeleteDashboardRepo(env.ctx, "lab", "acme/gadgets"); err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Reconcile(env.ctx); err == nil || !strings.Contains(err.Error(), `no bots for instance "lab"`) {
		t.Errorf("Reconcile after the switch-off = %v, want that lab isn't connected", err)
	}
	wantLabProject(t, env)
}

// Without the instances every project of one that this pod doesn't know would
// look left over: nothing is removed, no time is stored, and what was asked for
// stays asked for.
func TestReconcileRemovesNothingWithoutTheInstances(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	storeLab(t, env)
	execSQL(t, env, "ALTER TABLE instances RENAME TO instances_gone")
	defer execSQL(t, env, "ALTER TABLE instances_gone RENAME TO instances")

	if err := env.Engine.Reconcile(env.ctx); err == nil || !strings.Contains(err.Error(), "list instances") {
		t.Errorf("Reconcile = %v, want the failed read of the instances", err)
	}
	wantLabProject(t, env)
	if _, ok, err := env.Store.ReconciledAgo(env.ctx, env.Engine.Setup, env.Engine.Started); err != nil || ok {
		t.Errorf("ReconciledAgo = %v, %v; want no time stored", ok, err)
	}

	keys := []RepoKey{{Instance: "lab", Project: "acme/gadgets"}}
	if err := env.Engine.ReconcileRepos(env.ctx, keys); err == nil {
		t.Error("ReconcileRepos worked without the instances")
	}
	wantLabProject(t, env)
	if got := env.Engine.takeSoonKeys(); !slices.Equal(got, keys) {
		t.Errorf("asked for now: %v, want %v", got, keys)
	}
	if n := len(env.GitLab.Requests("", "")); n != 0 {
		t.Errorf("GitLab got %d requests, want none", n)
	}
}

// A database that takes the read of the instances and never answers holds the
// loop up for registryLimit only. Not parallel: it changes a package variable.
// [no database]
func TestReconcileRemovesNothingWhenTheInstancesHang(t *testing.T) {
	if registryLimit != 10*time.Second {
		t.Errorf("registryLimit = %v, want 10s", registryLimit)
	}
	old := registryLimit
	registryLimit = 200 * time.Millisecond
	t.Cleanup(func() { registryLimit = old })
	e, _ := ciEngine()
	st, statements := hangingStore(t)
	e.Store, e.Instances = st, instances.New(e.Config, st, nil)
	ctx, _, cancel := testTerm(t)
	defer cancel()
	defer time.AfterFunc(20*time.Second, cancel).Stop() // a missing limit fails the test, and doesn't hang it
	keys := []RepoKey{{Instance: "lab", Project: "acme/gadgets"}}

	began := time.Now()
	err := e.ReconcileRepos(ctx, keys)

	if err == nil || !strings.Contains(err.Error(), "list instances") {
		t.Errorf("ReconcileRepos = %v, want the failed read of the instances", err)
	}
	if took := time.Since(began); took < registryLimit || took > 20*registryLimit {
		t.Errorf("it took %v, want about %v", took, registryLimit)
	}
	if n := statements.Load(); n != 1 {
		t.Errorf("%d statements, want 1: nothing else is tried after the read of the instances", n)
	}
	if got := e.takeSoonKeys(); !slices.Equal(got, keys) {
		t.Errorf("asked for now: %v, want %v", got, keys)
	}
}

// bothReconciles are the two callers of reconcile, for the instance lab.
var bothReconciles = map[string]func(*Engine, context.Context) error{
	"Reconcile": (*Engine).Reconcile,
	"ReconcileRepos": func(e *Engine, ctx context.Context) error {
		return e.ReconcileRepos(ctx, []RepoKey{{Instance: "lab"}})
	},
}

// A failed read of the instances leaves an old registry, and no removal is
// finished by it. [no database]
func TestNoRemovalFinishesWithoutTheInstances(t *testing.T) {
	t.Parallel()
	for name, reconcile := range bothReconciles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, logs := ciEngine()
			e.Store = closedStore(t)
			e.Instances = instances.New(e.Config, e.Store, nil)
			e.Instances.Put(instances.Instance{Name: "lab", Platform: config.PlatformGitLab, Source: instances.SourceDashboard, Removing: true})

			if err := reconcile(e, context.Background()); err == nil || !strings.Contains(err.Error(), "list instances") {
				t.Fatalf("%s = %v, want the failed read of the instances", name, err)
			}

			if strings.Contains(logs.String(), "to finish removing instances") {
				t.Errorf("the engine went on with the removal of lab:\n%s", logs)
			}
		})
	}
}

// This pod still remembers that lab is being removed. Another pod finished that,
// and an operator added lab again. While the instances can't be read, the new lab
// and its secrets stay.
func TestAReplacedInstanceOutlivesAFailedLoad(t *testing.T) {
	t.Parallel()
	for name, reconcile := range bothReconciles {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			// An instance with the name of one in the config makes the load
			// fail, and every other statement still works.
			for _, instance := range []string{"lab", testInstance} {
				if err := env.Store.CreateInstance(env.ctx, store.InstanceRow{Name: instance, Platform: config.PlatformGitLab, URL: "https://gitlab.lab.example.com"},
					map[string][]byte{"review_token": env.Box.Seal([]byte("new-review-token"))}, env.Now()); err != nil {
					t.Fatal(err)
				}
			}
			env.Engine.Instances.Put(instances.Instance{Name: "lab", Platform: config.PlatformGitLab, Source: instances.SourceDashboard, Removing: true})
			var gone []string
			env.Engine.OnInstanceRemoved = func(name string) { gone = append(gone, name) }

			if err := reconcile(env.Engine, env.ctx); err == nil || !strings.Contains(err.Error(), "both the config file and the dashboard") {
				t.Fatalf("%s = %v, want the failed load", name, err)
			}

			if _, found, err := env.Store.InstanceRow(env.ctx, "lab"); err != nil || !found {
				t.Errorf("InstanceRow(lab) = %v, %v; want the new instance kept:\n%s", found, err, env.Logs())
			}
			if secrets, err := env.Store.InstanceSecrets(env.ctx, "lab"); err != nil || len(secrets) != 1 {
				t.Errorf("lab has %d secrets, %v; want its one secret kept", len(secrets), err)
			}
			if len(gone) != 0 {
				t.Errorf("taken out of use: %v, want nothing", gone)
			}
		})
	}
}

const singleApprovalText = "one approval is enough to merge here, so pergent's approval alone can unlock it; add a rule requiring a human approval"

// warnedSingleApproval reports whether the log warns that path needs only one
// approval.
func warnedSingleApproval(logs, path string) bool {
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, singleApprovalText) && strings.Contains(line, path) {
			return true
		}
	}
	return false
}

// Reconcile warns when one approval is enough to merge a GitLab project's
// default branch: the approve bot's approval alone would unlock it.
func TestReconcileWarnsSingleApprovalGitLab(t *testing.T) {
	t.Parallel()
	rule := func(required int, branches ...string) map[string]any {
		pbs := []any{}
		for _, b := range branches {
			pbs = append(pbs, map[string]any{"name": b})
		}
		return map[string]any{"rule_type": "any_approver", "approvals_required": required,
			"applies_to_all_protected_branches": false, "protected_branches": pbs}
	}
	for _, tc := range []struct {
		name      string
		rules     any
		approvals any
		warn      bool
	}{
		{name: "one approval required", rules: []any{rule(1)}, warn: true},
		{name: "none required", rules: []any{rule(0)}, warn: true},
		{name: "two required", rules: []any{rule(2)}},
		{name: "two required on the default branch", rules: []any{rule(1, "release/*"), rule(2, "main")}},
		{name: "only another branch requires two", rules: []any{rule(2, "release/*"), rule(1)}, warn: true},
		{name: "two required on all protected branches", rules: []any{map[string]any{
			"rule_type": "regular", "approvals_required": 2, "applies_to_all_protected_branches": true, "protected_branches": []any{}}}},
		{name: "security report rule doesn't count", rules: []any{
			map[string]any{"rule_type": "report_approver", "approvals_required": 2, "protected_branches": []any{}}, rule(1)}, warn: true},
		{name: "no rules, project setting 1", rules: []any{}, approvals: map[string]any{"approvals_before_merge": 1}, warn: true},
		{name: "no rules, project setting 2", rules: []any{}, approvals: map[string]any{"approvals_before_merge": 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			serveProject(env, testProjectID, testProjectPath)
			env.GitLab.Reply(http.MethodGet, "/projects/acme%2Fwidgets", http.StatusOK, map[string]any{
				"id": testProjectID, "path_with_namespace": testProjectPath, "default_branch": "main",
				"http_url_to_repo": "https://gitlab.example.com/acme/widgets.git",
			})
			env.GitLab.Reply(http.MethodGet, "/projects/7/approval_rules", http.StatusOK, tc.rules)
			if tc.approvals != nil {
				env.GitLab.Reply(http.MethodGet, "/projects/7/approvals", http.StatusOK, tc.approvals)
			}

			reconcile(t, env)

			if got := warnedSingleApproval(env.Logs(), testProjectPath); got != tc.warn {
				t.Errorf("warned = %v, want %v:\n%s", got, tc.warn, env.Logs())
			}
			if reqs := env.GitLab.Requests(http.MethodGet, "/projects/7/approval_rules"); len(reqs) != 1 || reqs[0].Token != testReviewToken {
				t.Errorf("approval rules read = %+v; want once by the review bot", reqs)
			}
		})
	}
}

// When GitLab won't say (403), reconcile logs it at info once and goes on.
func TestReconcileSingleApprovalCheckRefusedGitLab(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	env.GitLab.Reply(http.MethodGet, "/projects/7/approval_rules", http.StatusForbidden, `{"message":"403 Forbidden"}`)

	reconcile(t, env)
	reconcile(t, env)

	logs := env.Logs()
	if warnedSingleApproval(logs, testProjectPath) || strings.Contains(logs, "level=ERROR") {
		t.Errorf("a refused check is more than info:\n%s", logs)
	}
	if n := strings.Count(logs, "couldn't check how many approvals"); n != 1 {
		t.Errorf("logged the refused check %d times, want once:\n%s", n, logs)
	}
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "couldn't check how many approvals") && !strings.Contains(line, "level=INFO") {
			t.Errorf("not at info: %s", line)
		}
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Error("the project wasn't stored")
	}
}

func TestWildcardMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"main", "main", true},
		{"main", "mainline", false},
		{"release/*", "release/v1/x", true},
		{"release/*", "main", false},
		{"*", "anything", true},
		{"*-stable", "1-0-stable", true},
		{"*-stable", "1-0-stable-x", false},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxc", false},
	} {
		if got := wildcardMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("wildcardMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func boolPtr(b bool) *bool { return &b }

func dashboardRepo(t *testing.T, env *testEnv, r store.DashboardRepo) {
	t.Helper()
	if err := env.Store.UpsertDashboardRepo(env.ctx, r); err != nil {
		t.Fatalf("UpsertDashboardRepo: %v", err)
	}
}

// setDashboardSkills sets the skills of a dashboard repository with raw SQL,
// which the store refuses for a name that is not in the library: it builds
// the row a skill deleted from the library behind a repository's back would
// leave.
func setDashboardSkills(t *testing.T, env *testEnv, instance, project string, skills []string) {
	t.Helper()
	cfg, err := pgx.ParseConfig(env.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = env.schema
	conn, err := pgx.ConnectConfig(env.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(env.ctx)
	if _, err := conn.Exec(env.ctx, `UPDATE dashboard_repos SET skills = $3 WHERE instance = $1 AND project = $2`,
		instance, project, skills); err != nil {
		t.Fatal(err)
	}
}

// Config wins: a dashboard row for a repository that is also in config is
// deleted, with an info log; other dashboard rows stay.
func TestReconcileDropsDashboardRowOfConfigRepo(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, 9, "acme/gadgets")
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "ACME/Widgets", Approve: boolPtr(false), CreatedBy: "alice"})
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})

	reconcile(t, env)

	if _, found, err := env.Store.DashboardRepo(env.ctx, testInstance, testProjectPath); err != nil || found {
		t.Errorf("the dashboard row of the config repository is still there (%v)", err)
	}
	if _, found, err := env.Store.DashboardRepo(env.ctx, testInstance, "acme/gadgets"); err != nil || !found {
		t.Errorf("the dashboard row of acme/gadgets was deleted (%v)", err)
	}
	logs := env.Logs()
	if !strings.Contains(logs, "level=INFO") || !strings.Contains(logs, "ACME/Widgets") ||
		!strings.Contains(logs, "dashboard record") {
		t.Errorf("the takeover was not logged at info:\n%s", logs)
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Errorf("the config repository's project was removed")
	}
}

// A repository switched on in the dashboard is reconciled like a config one,
// and switching it off removes its webhook and deploy token.
func TestReconcileDashboardRepo(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, 9, "acme/gadgets")
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})

	reconcile(t, env)
	if p, ok := project(t, env, 9); !ok || p.Path != "acme/gadgets" || p.HookID != newHookID || p.DeployTokenID != newDeployTokenID {
		t.Fatalf("dashboard repository = %+v, %v; want reconciled", p, ok)
	}
	reconcile(t, env)
	if n := len(env.GitLab.Requests(http.MethodDelete, "")); n != 0 {
		t.Errorf("made %d deletes while the dashboard repository is on", n)
	}

	if err := env.Store.DeleteDashboardRepo(env.ctx, testInstance, "acme/gadgets"); err != nil {
		t.Fatal(err)
	}
	env.GitLab.Reply(http.MethodDelete, "/projects/9/hooks/31", http.StatusNoContent, nil)
	env.GitLab.Reply(http.MethodDelete, "/projects/9/deploy_tokens/42", http.StatusNoContent, nil)
	reconcile(t, env)
	if _, ok := project(t, env, 9); ok {
		t.Errorf("the switched-off dashboard repository is still stored")
	}
	if len(env.GitLab.Requests(http.MethodDelete, "/projects/9/hooks/31")) != 1 ||
		len(env.GitLab.Requests(http.MethodDelete, "/projects/9/deploy_tokens/42")) != 1 {
		t.Errorf("webhook and deploy token were not removed")
	}
}

// A dashboard switch reconciles only the repositories it names: switching
// one on sets up that one, switching it off tears down that one, and no
// other repository's platform is asked anything.
func TestReconcileReposTouchesOnlyThose(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, 9, "acme/gadgets")
	serveProject(env, 10, "acme/tools")
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/tools", CreatedBy: "alice"})
	reconcile(t, env)
	env.GitLab.Reset()

	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	if err := env.Engine.ReconcileRepos(env.ctx, []RepoKey{{Instance: testInstance, Project: "ACME/Gadgets"}}); err != nil {
		t.Fatalf("ReconcileRepos: %v", err)
	}
	for _, r := range env.GitLab.Requests("", "") {
		if !strings.HasPrefix(r.Path, "/projects/9") && r.Path != "/projects/acme%2Fgadgets" {
			t.Errorf("switching acme/gadgets on asked about another repository: %s %s", r.Method, r.Path)
		}
	}
	if p, ok := project(t, env, 9); !ok || p.HookID != newHookID {
		t.Fatalf("acme/gadgets after ReconcileRepos = %+v, %v; want set up", p, ok)
	}

	env.GitLab.Reset()
	env.GitLab.Reply(http.MethodDelete, "/projects/9/hooks/"+strconv.FormatInt(newHookID, 10), http.StatusNoContent, nil)
	env.GitLab.Reply(http.MethodDelete, "/projects/9/deploy_tokens/"+strconv.FormatInt(newDeployTokenID, 10), http.StatusNoContent, nil)
	if err := env.Store.DeleteDashboardRepo(env.ctx, testInstance, "acme/gadgets"); err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.ReconcileRepos(env.ctx, []RepoKey{{Instance: testInstance, Project: "acme/gadgets"}}); err != nil {
		t.Fatalf("ReconcileRepos: %v", err)
	}
	for _, r := range env.GitLab.Requests("", "") {
		if !strings.HasPrefix(r.Path, "/projects/9/") {
			t.Errorf("switching acme/gadgets off asked about another repository: %s %s", r.Method, r.Path)
		}
	}
	if n := len(env.GitLab.Requests(http.MethodDelete, "")); n != 2 {
		t.Errorf("%d deletions, want the hook and the deploy token", n)
	}
	if _, ok := project(t, env, 9); ok {
		t.Error("acme/gadgets is still stored after it was switched off")
	}
	for _, id := range []int64{testProjectID, 10} {
		if _, ok := project(t, env, id); !ok {
			t.Errorf("project %d was removed", id)
		}
	}
}

// wantWebhookDisabled is the webhook_disabled item, word for word.
const wantWebhookDisabled = "GitLab has switched the webhook off after failed deliveries. " +
	"Reviews start from the 10-minute check until it is on again. " +
	"Open the webhook in GitLab and send a test event to turn it on."

// The hook list shows whether GitLab switched the webhook off: a status other
// than executable, or a disabled_until still to come, sets webhook_disabled;
// executable clears it; an older GitLab that sends neither field leaves it as
// it was.
func TestReconcileWebhookDisabled(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	env.GitLab.Reply(http.MethodPut, "/projects/7/hooks/11", http.StatusOK, map[string]any{"id": 11, "url": testHookURL})
	key := testInstance + "|" + testProjectPath + "|webhook_disabled"
	later := env.Now().Add(time.Hour).Format(time.RFC3339)
	hooks := func(fields map[string]any) {
		h := map[string]any{"id": 11, "url": testHookURL}
		for k, v := range fields {
			h[k] = v
		}
		env.GitLab.Reply(http.MethodGet, "/projects/7/hooks", http.StatusOK, []map[string]any{h})
	}

	steps := []struct {
		name   string
		fields map[string]any
		want   bool
	}{
		{"temporarily_disabled", map[string]any{"alert_status": "temporarily_disabled", "disabled_until": later}, true},
		{"neither field after it was set", nil, true},
		{"executable", map[string]any{"alert_status": "executable"}, false},
		{"neither field after it was cleared", nil, false},
		{"only a disabled_until still to come", map[string]any{"disabled_until": later}, true},
		{"disabled", map[string]any{"alert_status": "disabled"}, true},
	}
	for _, s := range steps {
		hooks(s.fields)
		reconcile(t, env)
		got, set := attention(t, env)[key]
		if set != s.want || (set && got != wantWebhookDisabled) {
			t.Fatalf("%s: webhook_disabled = %q, %v; want set %v with the fixed text", s.name, got, set, s.want)
		}
	}
	if n := len(env.GitLab.Requests(http.MethodPost, "/projects/7/hooks")); n != 0 {
		t.Errorf("created %d hooks although one exists", n)
	}
}
