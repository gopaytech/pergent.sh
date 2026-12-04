package engine

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

// An engine built without a registry knows the config's instances.
func TestEngineWithoutRegistry(t *testing.T) {
	cl := gitlab.New("https://gitlab.example.com", "t", nil)
	e := &Engine{
		Config:    testConfig("https://gitlab.example.com"),
		Platforms: syncmap.New(map[string]Platform{testInstance: {Kind: config.PlatformGitLab, GitLab: cl}}),
	}
	if got := e.gitLab(testInstance); got != cl {
		t.Errorf("gitLab(%q) = %v, want the review client", testInstance, got)
	}
	if e.gitLab("other") != nil {
		t.Error("gitLab(other) is set, want nil")
	}
}

// registerLab adds the instance "lab" of the dashboard to the registry, with a
// repository switched on there, and queues a run of it. The engine has no
// platform for it: pergent.sh couldn't connect to it at startup.
func registerLab(t *testing.T, env *testEnv) string {
	t.Helper()
	env.Engine.Instances.Put(instances.Instance{Name: "lab", Platform: config.PlatformGitLab, Source: instances.SourceDashboard,
		GitLab: &config.Instance{Name: "lab", URL: "https://gitlab.lab.example.com"}})
	dashboardRepo(t, env, store.DashboardRepo{Instance: "lab", Project: "acme/gadgets", CreatedBy: "alice"})
	id, _, err := env.Store.EnqueueRun(env.ctx, store.MRKey{Instance: "lab", ProjectID: 4, IID: 1}, "acme/gadgets", sha('a'), "main")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A queued run of a registered instance pergent.sh isn't connected to waits:
// it is neither superseded nor failed, nothing is launched or posted, and it
// goes on when the instance is connected. The wait is logged at Warn at most
// once a minute per instance.
func TestDispatchWaitsForAnUnconnectedInstance(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	id := registerLab(t, env)

	dispatch(t, env)
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
		t.Fatalf("run = state %s attempts %d; want queued, no attempt", r.State, r.Attempts)
	}
	if len(env.Jobs()) != 0 {
		t.Errorf("a job was launched")
	}
	warns := func() int { return strings.Count(env.Logs(), "isn't connected to their instance") }
	if warns() != 1 {
		t.Fatalf("warnings = %d, want 1:\n%s", warns(), env.Logs())
	}

	// Looked at again 30 s later, still within the minute: no new warning.
	env.SetNow(env.Now().Add(waitDelay + time.Second))
	dispatch(t, env)
	if r := env.Run(id); r.State != store.Queued {
		t.Fatalf("run after the second pass = %s, want queued", r.State)
	}
	if warns() != 1 {
		t.Errorf("warnings = %d within a minute, want 1", warns())
	}

	env.SetNow(env.Now().Add(waitDelay + time.Second))
	dispatch(t, env)
	if warns() != 2 {
		t.Errorf("warnings = %d after a minute, want 2", warns())
	}
	if n := len(env.GitLab.Requests("", "")); n != 0 {
		t.Errorf("GitLab got %d requests for an unconnected instance", n)
	}
}

// Only an instance that is gone, or going, drops its queued runs.
func TestDispatchSupersedesRunsOfAnUnregisteredOrRemovingInstance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(env *testEnv)
	}{
		{"removing", func(env *testEnv) {
			env.Engine.Instances.Put(instances.Instance{Name: "lab", Platform: config.PlatformGitLab, Source: instances.SourceDashboard,
				Removing: true, GitLab: &config.Instance{Name: "lab"}})
		}},
		{"unregistered", func(env *testEnv) { env.Engine.Instances.Remove("lab") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			id := registerLab(t, env)
			tc.edit(env)
			dispatch(t, env)
			if r := env.Run(id); r.State != store.Superseded {
				t.Errorf("run = %s, want superseded", r.State)
			}
		})
	}
}

// With no LLM set, dispatch claims nothing: the run stays queued, no Job or
// status appears, and the wait is logged at Warn once a minute. Once an
// operator saves an LLM, the next pass dispatches with that model and key.
func TestDispatchWaitsWithoutLLM(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)

	const wait = "no LLM is set: an operator sets it on Admin → Global settings"
	dispatch(t, env)
	dispatch(t, env)
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
		t.Fatalf("run = state %s attempts %d; want queued, no attempt", r.State, r.Attempts)
	}
	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d jobs launched without an LLM", n)
	}
	if n := len(env.GitLab.Requests("", "")); n != 0 {
		t.Errorf("GitLab got %d requests without an LLM", n)
	}
	if n := strings.Count(env.Logs(), wait); n != 1 {
		t.Errorf("the wait was logged %d times in a minute, want once:\n%s", n, env.Logs())
	}
	env.SetNow(env.Now().Add(61 * time.Second))
	dispatch(t, env)
	if n := strings.Count(env.Logs(), wait); n != 2 {
		t.Errorf("the wait was logged %d times after a minute, want twice", n)
	}

	if _, err := env.Store.CreateLLMModel(env.ctx, store.LLMModel{Provider: "openai", Model: "gpt-example", BaseURL: "https://llm.example.com/v1",
		APIKeySealed: env.Box.Seal([]byte("llm-key-new"))}, env.Now()); err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	dispatch(t, env)
	if env.Job(id) == nil {
		t.Fatalf("no job after the LLM was set:\n%s", env.Logs())
	}
	if got := string(env.Secret(id).Data["llm-api-key"]); got != "llm-key-new" {
		t.Errorf("the Job's key = %q, want the new one", got)
	}
	vars := map[string]string{}
	for _, v := range env.Job(id).Spec.Template.Spec.Containers[0].Env {
		vars[v.Name] = v.Value
	}
	if vars["OPENCODE_PROVIDER"] != "openai" || vars["OPENCODE_MODEL"] != "gpt-example" || vars["OPENCODE_BASE_URL"] != "https://llm.example.com/v1" {
		t.Errorf("the Job's LLM env = %v", vars)
	}
	if r := env.Run(id); r.Model == nil || *r.Model != "gpt-example" {
		t.Errorf("run model = %v, want gpt-example", r.Model)
	}
	if strings.Contains(env.Logs(), "llm-key-new") {
		t.Errorf("the key reached the log:\n%s", env.Logs())
	}
}

// Every LLM key the engine has held is hidden from text bound for a log or a
// stored reason, the one in use and those it replaced.
func TestRedactsEveryLLMKeySeen(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	var id string // the one entry, created by the first save, its key replaced by the next
	save := func(key string) {
		t.Helper()
		sealed := env.Box.Seal([]byte(key))
		if id == "" {
			m, err := env.Store.CreateLLMModel(env.ctx, store.LLMModel{Provider: "openai", Model: "m", APIKeySealed: sealed}, env.Now())
			if err != nil {
				t.Fatal(err)
			}
			id = m.ID
		} else if found, err := env.Store.UpdateLLMModel(env.ctx, id, "", sealed, env.Now()); err != nil || !found {
			t.Fatalf("UpdateLLMModel = %v, %v", found, err)
		}
		if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
			t.Fatal(err)
		}
	}
	save("llm-key-first")
	save("llm-key-second")
	got := env.Engine.redact("a llm-key-first b llm-key-second c")
	if got != "a *** b *** c" {
		t.Errorf("redact = %q, want both keys hidden", got)
	}
}

// removingLab stores the instance "lab" as an operator removing it: its row
// and a secret in the store, Removing in the registry, and a project of it.
func removingLab(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.Store.CreateInstance(env.ctx, store.InstanceRow{Name: "lab", Platform: config.PlatformGitLab, URL: "https://gitlab.lab.example.com"},
		map[string][]byte{"review_token": env.Box.Seal([]byte("lab-review-token"))}, env.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := env.Store.MarkInstanceRemoving(env.ctx, "lab"); err != nil || !ok {
		t.Fatalf("MarkInstanceRemoving = %v, %v", ok, err)
	}
	if err := env.Engine.Instances.Load(env.ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.Store.UpsertProject(env.ctx, store.Project{Instance: "lab", ProjectID: 4, Path: "acme/gadgets"}); err != nil {
		t.Fatal(err)
	}
}

// An instance being removed is deleted once its projects are gone from the
// store, not before; then its secrets go, the registry forgets it and the
// hook is told. Other instances are left alone.
func TestFinishRemovals(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	removingLab(t, env)
	var gone []string
	env.Engine.OnInstanceRemoved = func(name string) { gone = append(gone, name) }

	env.Engine.finishRemovals(env.ctx)
	if _, ok := env.Engine.Instances.Get("lab"); !ok || len(gone) != 0 {
		t.Fatalf("lab was removed with a project left (hook calls %v)", gone)
	}

	if err := env.Store.DeleteProject(env.ctx, "lab", 4); err != nil {
		t.Fatal(err)
	}
	// An account made by a sign-in that raced the removal goes with it.
	straggler, err := env.Store.UpsertPlatformAccount(env.ctx, config.PlatformGitLab, "lab", 9, "alice", env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := env.Store.Account(env.ctx, straggler.ID); err != nil || !found {
		t.Fatalf("Account(straggler) = %v, %v; want it there", found, err)
	}
	env.Engine.finishRemovals(env.ctx)

	if _, ok := env.Engine.Instances.Get("lab"); ok {
		t.Error("the registry still has lab")
	}
	if _, found, err := env.Store.InstanceRow(env.ctx, "lab"); err != nil || found {
		t.Errorf("InstanceRow(lab) = %v, %v; want gone", found, err)
	}
	if secrets, err := env.Store.InstanceSecrets(env.ctx, "lab"); err != nil || len(secrets) != 0 {
		t.Errorf("InstanceSecrets(lab) = %v, %v; want none", secrets, err)
	}
	if _, found, err := env.Store.Account(env.ctx, straggler.ID); err != nil || found {
		t.Errorf("Account(straggler) = %v, %v; want the straggler gone", found, err)
	}
	if len(gone) != 1 || gone[0] != "lab" {
		t.Errorf("OnInstanceRemoved calls = %v, want [lab]", gone)
	}
	if _, ok := env.Engine.Instances.Get(testInstance); !ok {
		t.Error("the config instance is gone")
	}
	env.Engine.finishRemovals(env.ctx) // nothing left to do
	if len(gone) != 1 {
		t.Errorf("the hook ran again: %v", gone)
	}
}

// A reconcile takes the webhook and deploy token of a removed instance's
// project off its platform, then finishes the removal. One pergent.sh isn't
// connected to can't be reached: its project rows are forgotten with a
// warning, so the removal doesn't wait for ever.
func TestReconcileFinishesRemoval(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveProject(env, testProjectID, testProjectPath)
	removingLab(t, env)
	env.Engine.Platforms.Delete("lab")
	var gone []string
	env.Engine.OnInstanceRemoved = func(name string) { gone = append(gone, name) }

	if err := env.Engine.Reconcile(env.ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if _, ok := env.Engine.Instances.Get("lab"); ok {
		t.Errorf("lab is still registered:\n%s", env.Logs())
	}
	if projects, _ := env.Store.Projects(env.ctx); len(projects) != 1 || projects[0].Instance != testInstance {
		t.Errorf("projects = %+v, want the main one only", projects)
	}
	if !strings.Contains(env.Logs(), "forgot a project of an instance being removed") || len(gone) != 1 {
		t.Errorf("logs / hook = %v\n%s", gone, env.Logs())
	}
}

// Runs waiting for an instance that isn't connected are older than the rest,
// and there can be any number of them: they must take no slot, so a connected
// instance's run is claimed in the first pass.
func TestWaitingRunsDoNotStarveOtherInstances(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	first := registerLab(t, env)
	waiting := []string{first}
	for iid := int64(2); iid <= 30; iid++ {
		id, _, err := env.Store.EnqueueRun(env.ctx, store.MRKey{Instance: "lab", ProjectID: 4, IID: iid}, "acme/gadgets", sha('a'), "main")
		if err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, id)
	}
	head := sha('c')
	healthy := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)

	dispatch(t, env)

	if env.Job(healthy) == nil {
		t.Fatalf("the connected instance's run was not dispatched in the first pass:\n%s", env.Logs())
	}
	for _, id := range waiting {
		if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 || !r.NotBefore.IsZero() {
			t.Fatalf("a waiting run = state %s attempts %d not-before %v; want queued, never claimed or postponed", r.State, r.Attempts, r.NotBefore)
		}
	}
	if n := strings.Count(env.Logs(), "isn't connected to their instance"); n != 1 {
		t.Errorf("warnings = %d, want 1 for the instance", n)
	}
}

// An instance being removed whose platform keeps refusing the cleanup stays,
// with an instance-wide "Needs attention" item naming it; reconcile keeps
// trying, and the item goes when the removal finishes.
func TestStuckRemovalIsReported(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	removingLab(t, env)
	if err := env.Store.UpsertProject(env.ctx, store.Project{Instance: "lab", ProjectID: 4, Path: "acme/gadgets", HookID: 11}); err != nil {
		t.Fatal(err)
	}
	main, _ := env.Engine.Platforms.Get(testInstance)
	env.Engine.Platforms.Set("lab", main)
	keys := []RepoKey{{Instance: "lab", Project: "acme/gadgets"}}
	env.GitLab.Reply(http.MethodDelete, "/projects/4/hooks/11", http.StatusForbidden, `{"message":"403 Forbidden"}`)

	for pass := 0; pass < 2; pass++ {
		if err := env.Engine.ReconcileRepos(env.ctx, keys); err == nil {
			t.Fatal("ReconcileRepos succeeded although the platform refused")
		}
		if _, ok := env.Engine.Instances.Get("lab"); !ok {
			t.Fatal("lab was removed with its webhook still on the platform")
		}
		items, err := env.Store.Attention(env.ctx)
		if err != nil || len(items) != 1 || items[0].Instance != "lab" || items[0].Project != "" || items[0].Kind != "instance_removal_stuck" ||
			!strings.Contains(items[0].Message, `"lab"`) {
			t.Fatalf("attention = %+v, %v; want one instance-wide instance_removal_stuck naming lab", items, err)
		}
		if strings.Contains(items[0].Message, "lab-review-token") {
			t.Errorf("the item holds a secret: %s", items[0].Message)
		}
	}

	env.GitLab.Reply(http.MethodDelete, "/projects/4/hooks/11", http.StatusNoContent, nil)
	if err := env.Engine.ReconcileRepos(env.ctx, keys); err != nil {
		t.Fatalf("ReconcileRepos: %v", err)
	}
	if _, ok := env.Engine.Instances.Get("lab"); ok {
		t.Error("lab is still registered after the cleanup worked")
	}
	if items, _ := env.Store.Attention(env.ctx); len(items) != 0 {
		t.Errorf("attention = %+v, want it cleared with the removal", items)
	}
}

// addModel puts an entry in the dashboard's list with its own key, and loads
// the list. The first one is the default while the config has no llm: block.
func addModel(t *testing.T, env *testEnv, provider, model, baseURL, key string) string {
	t.Helper()
	m, err := env.Store.CreateLLMModel(env.ctx, store.LLMModel{Provider: provider, Model: model, BaseURL: baseURL,
		APIKeySealed: env.Box.Seal([]byte(key))}, env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// chooseModel makes acme/widgets a dashboard repository that runs on the
// entry id (nil: whatever is the default). The config's repository has no
// model setting, so it is dropped.
func chooseModel(t *testing.T, env *testEnv, id *string) {
	t.Helper()
	env.Engine.Config.Repositories = nil
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: testProjectPath, CreatedBy: "alice", ModelID: id})
}

// jobEnv is the environment of the review container of run id's Job.
func jobEnv(env *testEnv, id string) map[string]string {
	vars := map[string]string{}
	for _, v := range env.Job(id).Spec.Template.Spec.Containers[0].Env {
		vars[v.Name] = v.Value
	}
	return vars
}

// A repository that chose a model runs on it: the Job has that entry's model
// and base URL, and its Secret holds that entry's key and no other, whatever
// the default is.
func TestDispatchUsesTheRepositorysModel(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	addModel(t, env, "openai", "gpt-example", "https://llm.example.com/v1", "key-default")
	chosen := addModel(t, env, "litellm", "gpt-chosen", "https://proxy.example.com/v1", "key-chosen")
	chooseModel(t, env, &chosen)
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)

	dispatch(t, env)

	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v\n%s", env.Run(id), env.Logs())
	}
	vars := jobEnv(env, id)
	if vars["OPENCODE_PROVIDER"] != "litellm" || vars["OPENCODE_MODEL"] != "gpt-chosen" || vars["OPENCODE_BASE_URL"] != "https://proxy.example.com/v1" {
		t.Errorf("the Job's LLM env = %v, want the chosen entry's", vars)
	}
	data := env.Secret(id).Data
	if got := string(data["llm-api-key"]); got != "key-chosen" {
		t.Errorf("the Job's key = %q, want the chosen entry's", got)
	}
	for k, v := range data {
		for _, other := range []string{"key-default", testLLMKey} {
			if strings.Contains(string(v), other) {
				t.Errorf("the Job's Secret key %q holds the key of an entry the run does not use", k)
			}
		}
	}
	if r := env.Run(id); r.Provider == nil || *r.Provider != "litellm" || r.Model == nil || *r.Model != "gpt-chosen" {
		t.Errorf("run provider/model = %v / %v, want litellm / gpt-chosen", r.Provider, r.Model)
	}
	if strings.Contains(env.Logs(), "key-chosen") {
		t.Errorf("the key reached the log:\n%s", env.Logs())
	}
}

// A repository that chose none follows the default as it is when the run
// starts, so changing the default moves the next review.
func TestDispatchFollowsDefault(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	first := addModel(t, env, "openai", "gpt-first", "https://one.example.com/v1", "key-first")
	second := addModel(t, env, "openai", "gpt-second", "https://two.example.com/v1", "key-second")
	chooseModel(t, env, nil)
	run := func(iid int64, head string) string {
		id := env.Enqueue(iid, head)
		env.GitLab.SetMR(openMR(iid, head))
		env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
		dispatch(t, env)
		if env.Job(id) == nil {
			t.Fatalf("no job; run = %+v\n%s", env.Run(id), env.Logs())
		}
		return id
	}

	a := run(3, sha('a'))
	if got := jobEnv(env, a)["OPENCODE_MODEL"]; got != "gpt-first" || string(env.Secret(a).Data["llm-api-key"]) != "key-first" {
		t.Errorf("first run: model %q, want the default, %s", got, first)
	}
	if found, err := env.Store.SetDefaultLLMModel(env.ctx, second, env.Now()); err != nil || !found {
		t.Fatalf("SetDefaultLLMModel = %v, %v", found, err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	b := run(4, sha('c'))
	if got := jobEnv(env, b)["OPENCODE_MODEL"]; got != "gpt-second" || string(env.Secret(b).Data["llm-api-key"]) != "key-second" {
		t.Errorf("second run: model %q, want the new default", got)
	}
}

// A repository whose chosen entry can't be used fails with a reason that
// names nothing of it, and never runs on the default instead: the code would
// go to a provider the repository did not ask for.
func TestDispatchFailsWhenChosenModelIsGone(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	addModel(t, env, "openai", "gpt-default", "https://default.example.com/v1", "key-default")
	// The config's entry, once the config has no llm: block, is gone.
	gone := store.ConfigModelID
	chooseModel(t, env, &gone)
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))

	dispatch(t, env)

	r := env.Run(id)
	if r.State != store.Reported || r.FailureReason != reasonModelUnusable {
		t.Fatalf("run = state %s reason %q; want reported, %q", r.State, r.FailureReason, reasonModelUnusable)
	}
	for _, leak := range []string{"openai", "gpt-default", "default.example.com", "key-default", gone} {
		if strings.Contains(r.FailureReason, leak) {
			t.Errorf("the failure reason names %q", leak)
		}
	}
	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d jobs launched; the default must not stand in", n)
	}
	if !strings.Contains(env.Logs(), "model_id="+gone) {
		t.Errorf("the log does not say which entry was unusable:\n%s", env.Logs())
	}
	if r.Provider != nil || r.Model != nil {
		t.Errorf("run provider/model = %v / %v; an entry that is gone has none to record", r.Provider, r.Model)
	}
}

// addUnopenableModel puts an entry in the list whose key was sealed under
// another secret key, so it is listed and can't be used.
func addUnopenableModel(t *testing.T, env *testEnv, provider, model string) string {
	t.Helper()
	m, err := env.Store.CreateLLMModel(env.ctx, store.LLMModel{Provider: provider, Model: model,
		APIKeySealed: []byte("not sealed by this box")}, env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// A default whose key can't be opened doesn't stop a repository that chose
// another entry: it runs on its own entry, and only that key is in the Job.
func TestDispatchRunsTheChosenModelWhenTheDefaultIsUnusable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	addUnopenableModel(t, env, "openai", "gpt-default") // the first entry is the default
	chosen := addModel(t, env, "litellm", "gpt-chosen", "https://proxy.example.com/v1", "key-chosen")
	chooseModel(t, env, &chosen)
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)

	dispatch(t, env)

	if env.Job(id) == nil {
		t.Fatalf("no job; run = %+v\n%s", env.Run(id), env.Logs())
	}
	if got := jobEnv(env, id)["OPENCODE_MODEL"]; got != "gpt-chosen" {
		t.Errorf("the Job's model = %q, want the chosen entry's", got)
	}
	if got := string(env.Secret(id).Data["llm-api-key"]); got != "key-chosen" {
		t.Errorf("the Job's key = %q, want the chosen entry's", got)
	}
}

// A chosen entry whose key can't be opened fails the run whatever the default
// is: no fallback. The failed review keeps the model it tried, for the
// dashboard, while the reason that reaches the comment names nothing.
func TestDispatchFailsWhenChosenModelHasNoUsableKey(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	addModel(t, env, "openai", "gpt-default", "https://default.example.com/v1", "key-default")
	chosen := addUnopenableModel(t, env, "litellm", "gpt-chosen")
	chooseModel(t, env, &chosen)
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))

	dispatch(t, env)

	r := env.Run(id)
	if r.State != store.Reported || r.FailureReason != reasonModelUnusable {
		t.Fatalf("run = state %s reason %q; want reported, %q", r.State, r.FailureReason, reasonModelUnusable)
	}
	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d jobs launched; the default must not stand in", n)
	}
	if r.Provider == nil || *r.Provider != "litellm" || r.Model == nil || *r.Model != "gpt-chosen" {
		t.Errorf("run provider/model = %v / %v, want the entry it tried, litellm / gpt-chosen", r.Provider, r.Model)
	}
	for _, leak := range []string{"litellm", "gpt-chosen", "gpt-default"} {
		if strings.Contains(r.FailureReason, leak) {
			t.Errorf("the failure reason names %q", leak)
		}
	}
}

// With models listed but none that can be used (the key can't be opened), a
// run is claimed and waits, as it does when the list is empty: nothing is
// failed or counted as an attempt.
func TestDispatchWaitsWithoutAnyModel(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.LLM = config.LLM{}
	if _, err := env.Store.CreateLLMModel(env.ctx, store.LLMModel{Provider: "openai", Model: "gpt-example",
		APIKeySealed: []byte("not sealed by this box")}, env.Now()); err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))

	dispatch(t, env)

	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 || r.FailureReason != "" {
		t.Errorf("run = state %s attempts %d reason %q; want queued, no attempt", r.State, r.Attempts, r.FailureReason)
	}
	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d jobs launched without a usable model", n)
	}
	if !strings.Contains(env.Logs(), "no LLM is set") {
		t.Errorf("the wait was not logged:\n%s", env.Logs())
	}
}

// The provider and model are recorded before the Job is launched: a launch
// that fails leaves them on the run, and the next push compares with them.
func TestRunRecordsProviderBeforeLaunch(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	head := sha('a')
	id := env.Enqueue(3, head)
	env.GitLab.SetMR(openMR(3, head))

	dispatch(t, env)

	r := env.Run(id)
	if r.State != store.Queued || r.Attempts != 1 {
		t.Fatalf("run = state %s attempts %d; want queued after one attempt", r.State, r.Attempts)
	}
	if r.Provider == nil || *r.Provider != "anthropic" || r.Model == nil || *r.Model != "claude-sonnet-4" {
		t.Errorf("run provider/model = %v / %v, want anthropic / claude-sonnet-4", r.Provider, r.Model)
	}
}
