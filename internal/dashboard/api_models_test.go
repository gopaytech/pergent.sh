package dashboard

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	modelsURL    = "/api/admin/models"
	gadgetsURL   = "/api/repositories/main/acme/gadgets"
	modelBaseURL = "https://llm-gateway.example.com/v1"
	llmKeyThree  = "llm-api-key-SECRET-999"
)

// addModel stores an entry of the list as the API would, and reads the list
// into the registry.
func (e *env) addModel(provider, model, baseURL, key string) store.LLMModel {
	e.t.Helper()
	m, err := e.st.CreateLLMModel(ctx, store.LLMModel{Provider: provider, Model: model, BaseURL: baseURL,
		APIKeySealed: e.d.Auth.box.Seal([]byte(key))}, e.clock.now())
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.reg.LoadLLM(ctx); err != nil {
		e.t.Fatal(err)
	}
	// The list is ordered by when entries were added.
	e.clock.advance(time.Second)
	return m
}

func modelNamed(t *testing.T, v ModelsAdminView, id string) ModelAdminView {
	t.Helper()
	i := slices.IndexFunc(v.Models, func(m ModelAdminView) bool { return m.ID == id })
	if i < 0 {
		t.Fatalf("model %s is not in %+v", id, v.Models)
	}
	return v.Models[i]
}

func auditDetails(e *env, action string) []string {
	var out []string
	for _, a := range e.auditEntries() {
		if a.Action == action {
			out = append(out, a.Detail)
		}
	}
	slices.Reverse(out) // oldest first
	return out
}

// An admin adds entries, makes another one the default, and removes one that
// is not; the first entry is the default, a different provider or model on a
// change is refused, and every change is audited with the name, provider and
// model.
func TestModelsAdminLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()

	one := decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL,
		map[string]any{"name": "one", "provider": "anthropic", "model": "claude-sonnet-4", "apiKey": llmKeyOne}), "POST one", http.StatusCreated)
	two := decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL,
		map[string]any{"name": "two", "provider": "openai", "model": "gpt-x", "baseURL": modelBaseURL, "apiKey": llmKeyTwo}), "POST two", http.StatusCreated)
	if !one.Default || two.Default {
		t.Errorf("default flags = %v, %v; want the first entry the default and not the second", one.Default, two.Default)
	}

	// The same model again is another entry, told apart by its name.
	decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL,
		map[string]any{"name": "three", "provider": "openai", "model": "gpt-x", "apiKey": llmKeyThree}), "POST same model, no base URL", http.StatusCreated)

	// The provider and model of an entry never change.
	for _, body := range []map[string]any{
		{"baseURL": "", "provider": "openai"},
		{"baseURL": "", "model": "gpt-y"},
		{"provider": "openai", "model": "gpt-y"},
		{},
	} {
		if rec := e.sendJSON(c, "PUT", modelsURL+"/"+two.ID, body); rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadModelEdit {
			t.Errorf("PUT %v = %d %s, want 400", body, rec.Code, rec.Body)
		}
	}
	wantCode(t, e.sendJSON(c, "PUT", modelsURL+"/no-such-entry", map[string]any{"baseURL": ""}), "PUT unknown", http.StatusNotFound)

	// Another default; the list says so, and the registry follows.
	list := decode[ModelsAdminView](t, e.send(c, "POST", modelsURL+"/"+two.ID+"/default", ""), "default", http.StatusOK)
	if !modelNamed(t, list, two.ID).Default || modelNamed(t, list, one.ID).Default {
		t.Errorf("after the default changed = %+v", list.Models)
	}
	if m, ok := e.reg.DefaultModel(); !ok || m.ID != two.ID {
		t.Errorf("registry default = %+v, %v", m, ok)
	}
	// Again changes nothing and is not audited a second time, but reads the
	// list back, so a retry after a failed read-back gets the engine current.
	reads, load := 0, e.d.loadLLM
	e.d.loadLLM = func(ctx context.Context) error { reads++; return load(ctx) }
	decode[ModelsAdminView](t, e.send(c, "POST", modelsURL+"/"+two.ID+"/default", ""), "default again", http.StatusOK)
	e.d.loadLLM = load
	if reads != 1 {
		t.Errorf("default again read the list back %d times, want 1", reads)
	}
	wantCode(t, e.send(c, "POST", modelsURL+"/no-such-entry/default", ""), "default of an unknown entry", http.StatusNotFound)

	// The default can't go; another can.
	rec := e.send(c, "DELETE", modelsURL+"/"+two.ID, "")
	if rec.Code != http.StatusConflict || errorOf(t, rec) != msgModelIsDefault {
		t.Errorf("DELETE of the default = %d %s, want 409", rec.Code, rec.Body)
	}
	wantCode(t, e.send(c, "DELETE", modelsURL+"/"+one.ID, ""), "DELETE", http.StatusNoContent)
	wantCode(t, e.send(c, "DELETE", modelsURL+"/"+one.ID, ""), "DELETE again", http.StatusNotFound)
	if _, ok := e.reg.ModelByID(one.ID); ok {
		t.Error("the removed entry is still in the registry")
	}

	if got := auditDetails(e, "model_added"); !slices.Equal(got, []string{"one (anthropic / claude-sonnet-4)", "two (openai / gpt-x)", "three (openai / gpt-x)"}) {
		t.Errorf("model_added details = %q", got)
	}
	if got := auditDetails(e, "model_default_changed"); !slices.Equal(got, []string{"openai / gpt-x (was anthropic / claude-sonnet-4)"}) {
		t.Errorf("model_default_changed details = %q", got)
	}
	if got := auditDetails(e, "model_removed"); !slices.Equal(got, []string{"one (anthropic / claude-sonnet-4)"}) {
		t.Errorf("model_removed details = %q", got)
	}
}

// The load holds a lock that the reload of the pod waits for, so a database that
// hangs must not keep it for as long as the request. When the time is over, the
// request goes on, and the log says that the models were saved.
func TestReloadModelsHasALimit(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	var left time.Duration
	d := &Dashboard{Log: slog.New(slog.NewTextHandler(&logs, nil)), registry: instances.New(&config.Config{}, nil, nil),
		loadLLM: func(ctx context.Context) error {
			if end, ok := ctx.Deadline(); ok {
				left = time.Until(end)
			}
			return context.DeadlineExceeded
		}}
	d.reloadModels(context.Background(), "")
	if left <= 0 || left > 10*time.Second {
		t.Errorf("the load has %v left, want a limit of at most 10 s", left)
	}
	if out := logs.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "the models were saved") ||
		!strings.Contains(out, "deadline exceeded") {
		t.Errorf("log = %q, want that the models were saved and why they were not read", out)
	}
}

// No response, log line or audit entry holds a key entered for a model, the
// one a change replaced included.
func TestModelsNeverReturnAKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	one := decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL,
		map[string]any{"name": "one", "provider": "anthropic", "model": "m", "baseURL": modelBaseURL, "apiKey": llmKeyOne}), "POST", http.StatusCreated)
	e.sendJSON(c, "PUT", modelsURL+"/"+one.ID, map[string]any{"baseURL": modelBaseURL, "apiKey": llmKeyTwo})
	two := decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL,
		map[string]any{"name": "two", "provider": "openai", "model": "m", "apiKey": llmKeyThree}), "POST", http.StatusCreated)
	e.send(c, "POST", modelsURL+"/"+two.ID+"/default", "")
	// Failing writes echo nothing either.
	e.sendJSON(c, "POST", modelsURL, map[string]any{"name": "one", "provider": "anthropic", "model": "m", "baseURL": modelBaseURL, "apiKey": "dup-" + llmKeyOne})
	e.sendJSON(c, "PUT", modelsURL+"/"+one.ID, map[string]any{"baseURL": "not a url", "apiKey": "bad-" + llmKeyOne})
	e.dashboardRepo("main", "acme/gadgets", func(r *store.DashboardRepo) { r.ModelID = &one.ID })
	e.send(c, "DELETE", modelsURL+"/"+one.ID, "")
	for _, target := range []string{modelsURL, gadgetsURL, "/api/admin/settings", "/api/audit"} {
		e.get(c, target)
	}

	e.mu.Lock()
	var bodies []string
	for _, rec := range e.responses {
		bodies = append(bodies, rec.Body.String())
		for _, vs := range rec.Header() {
			bodies = append(bodies, strings.Join(vs, " "))
		}
	}
	e.mu.Unlock()
	for _, entry := range e.auditEntries() {
		bodies = append(bodies, entry.Actor, entry.Action, entry.Instance, entry.Project, entry.Detail)
	}
	bodies = append(bodies, e.logs.String())
	for _, secret := range []string{llmKeyOne, llmKeyTwo, llmKeyThree, "dup-" + llmKeyOne, "bad-" + llmKeyOne} {
		for _, body := range bodies {
			if strings.Contains(body, secret) {
				t.Fatalf("the key %q is in a response, log or audit entry:\n%s", secret, body)
			}
		}
	}
}

// Only admins see or change the list: anyone else gets what an unknown path
// gets, whatever the method.
func TestModelsRoutesAreAdminsOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.addModel("anthropic", "m", "", llmKeyOne)
	unknown := e.get(e.userOnMain(false, "acme/widgets"), "/api/admin/no-such-route")
	for name, c := range map[string]*http.Cookie{
		"viewer":  e.aliceSession(),
		"waiting": e.sessionFor(e.sso("waiting@example.com")),
	} {
		for _, tc := range []struct{ method, target, body string }{
			{"GET", modelsURL, ""},
			{"POST", modelsURL, `{"provider":"p","model":"m","apiKey":"k"}`},
			{"PUT", modelsURL + "/" + m.ID, `{"baseURL":""}`},
			{"POST", modelsURL + "/" + m.ID + "/default", ""},
			{"DELETE", modelsURL + "/" + m.ID, ""},
		} {
			var rec *httptest.ResponseRecorder
			if tc.method == "GET" {
				rec = e.get(c, tc.target)
			} else {
				rec = e.send(c, tc.method, tc.target, tc.body)
			}
			if rec.Code != http.StatusNotFound || rec.Body.String() != unknown.Body.String() {
				t.Errorf("%s %s as a %s = %d %s, want the 404 of an unknown path (%s)", tc.method, tc.target, name, rec.Code, rec.Body, unknown.Body)
			}
		}
	}
	rows, err := e.st.LLMModels(ctx)
	if err != nil || len(rows) != 1 || rows[0].BaseURL != "" {
		t.Errorf("stored models = %+v, %v; want the one entry untouched", rows, err)
	}
}

// The default is moved from and to: the list says how many repositories
// follow it and which name each entry.
func TestSetDefaultReportsFollowers(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	one := e.addModel("anthropic", "claude-sonnet-4", "", llmKeyOne)
	two := e.addModel("openai", "gpt-x", "", llmKeyTwo)
	// The three repositories of the config follow the default, and so does
	// gadgets; gizmos names the second entry.
	e.dashboardRepo("main", "acme/gadgets", nil)
	e.dashboardRepo("main", "acme/gizmos", func(r *store.DashboardRepo) { r.ModelID = &two.ID })

	v := getJSON[ModelsAdminView](e, c, modelsURL)
	if v.FollowingDefault != 4 {
		t.Errorf("followingDefault = %d, want 4", v.FollowingDefault)
	}
	if got := modelNamed(t, v, two.ID).Repositories; !slices.Equal(got, []RepoRefView{{Instance: "main", Project: "acme/gizmos"}}) {
		t.Errorf("repositories naming the second entry = %+v", got)
	}
	if got := modelNamed(t, v, one.ID).Repositories; len(got) != 0 {
		t.Errorf("repositories naming the first entry = %+v, want none (and [] in JSON)", got)
	}
	if !strings.Contains(e.get(c, modelsURL).Body.String(), `"repositories":[]`) {
		t.Error("an entry no repository names must list [], not null")
	}

	// The answer to the change carries the same count, and the repositories
	// that follow the default now run on the new one.
	after := decode[ModelsAdminView](t, e.send(c, "POST", modelsURL+"/"+two.ID+"/default", ""), "default", http.StatusOK)
	if after.FollowingDefault != 4 || !modelNamed(t, after, two.ID).Default {
		t.Errorf("after the change = %+v", after)
	}
	if got := getJSON[RepositoryDetailView](e, c, gadgetsURL).Model; got != "openai / gpt-x" {
		t.Errorf("gadgets runs on %q after the default moved, want openai / gpt-x", got)
	}
}

// A settings reset, by an admin too, leaves the model chain: it has its own
// reset.
func TestResetKeepsModelChain(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.addModel("openai", "gpt-x", "", llmKeyOne)
	e.dashboardRepo("main", "acme/gadgets", func(r *store.DashboardRepo) { r.ModelID = &m.ID })
	e.aliceOn("main", store.RoleAdmin)
	admin := e.aliceSession()
	wantCode(t, e.send(admin, "POST", gadgetsSettings+"/reset", ""), "admin reset", http.StatusOK)
	if r, _ := e.storedRepo("main", "acme/gadgets"); r.ModelID == nil || *r.ModelID != m.ID || r.ChainMode != "custom" {
		t.Errorf("after an admin's reset the model = %v, %s; want %s kept", r.ModelID, r.ChainMode, m.ID)
	}
	if got := auditDetails(e, "settings_reset"); !slices.Equal(got, []string{""}) {
		t.Errorf("settings_reset details = %q", got)
	}
}

// Anyone who sees a repository sees the name of its model, never the base URL
// or key.
func TestViewerSeesModelNameNotBaseURL(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addModel("anthropic", "claude-sonnet-4", "", llmKeyOne)
	m := e.addModel("openai", "gpt-x", modelBaseURL, llmKeyTwo)
	e.dashboardRepo("main", "acme/gadgets", func(r *store.DashboardRepo) { r.ModelID = &m.ID })
	e.dashboardRepo("main", "acme/gizmos", nil)
	viewer := e.userOnMain(false, "acme/gadgets", "acme/gizmos")

	rec := e.get(viewer, gadgetsURL)
	v := decode[RepositoryDetailView](t, rec, "GET", http.StatusOK)
	if v.Role != "viewer" || v.Model != "openai / gpt-x" {
		t.Errorf("role %q, model %q; want a viewer who sees the name", v.Role, v.Model)
	}
	if got := getJSON[RepositoryDetailView](e, viewer, "/api/repositories/main/acme/gizmos").Model; got != "anthropic / claude-sonnet-4" {
		t.Errorf("a repository that follows the default shows %q", got)
	}
	for _, secret := range []string{modelBaseURL, "llm-gateway", llmKeyOne, llmKeyTwo} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("the repository shows %q: %s", secret, rec.Body)
		}
	}

	// An admin's view has no base URL or key either.
	admin := e.signInRole(store.RoleAdmin)
	rec = e.get(admin, gadgetsURL)
	for _, secret := range []string{modelBaseURL, "llm-gateway", llmKeyOne, llmKeyTwo} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("an admin's repository shows %q: %s", secret, rec.Body)
		}
	}
}

// A global entry holds a context window and a max output, both or neither:
// a PUT judges the pair after the change (a missing field keeps, null
// empties), and only a change is audited.
func TestModelWindowAdmin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(cfg *config.Config) {
		cfg.LLM = config.LLM{Provider: "anthropic", Model: "from-config", APIKeyEnv: "PERGENT_TEST_LLM_KEY",
			ContextWindow: 200_000, MaxOutput: 32_000}
	})
	c := e.operator()
	intOf := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	read := func(id string) ModelAdminView {
		return modelNamed(t, decode[ModelsAdminView](t, e.get(c, modelsURL), "GET models", http.StatusOK), id)
	}
	want := func(step string, v ModelAdminView, cw, mo int) {
		t.Helper()
		if intOf(v.ContextWindow) != cw || intOf(v.MaxOutput) != mo {
			t.Errorf("%s: context window %v, max output %v; want %d, %d", step, v.ContextWindow, v.MaxOutput, cw, mo)
		}
	}
	created := decode[ModelAdminView](t, e.sendJSON(c, "POST", modelsURL, map[string]any{"name": "big", "provider": "openai", "model": "gpt-x",
		"apiKey": llmKeyOne, "contextWindow": 1_000_000, "maxOutput": 64_000}), "POST", http.StatusCreated)
	want("POST", created, 1_000_000, 64_000)
	url := modelsURL + "/" + created.ID

	v := decode[ModelAdminView](t, e.sendJSON(c, "PUT", url, map[string]any{"baseURL": ""}), "PUT keeps", http.StatusOK)
	want("PUT with neither field", v, 1_000_000, 64_000)
	if got := auditDetails(e, "model_updated"); len(got) != 0 {
		t.Errorf("a PUT that changed nothing was audited: %q", got)
	}

	// One value alone is refused, whatever side is emptied or changed.
	const pair = "Set both Context window and Max output, or neither."
	for name, body := range map[string]map[string]any{
		"maxOutput null":     {"baseURL": "", "maxOutput": nil},
		"contextWindow null": {"baseURL": "", "contextWindow": nil},
	} {
		if rec := e.sendJSON(c, "PUT", url, body); rec.Code != http.StatusBadRequest || errorOf(t, rec) != pair {
			t.Errorf("PUT %s = %d %s, want 400 %q", name, rec.Code, rec.Body, pair)
		}
	}
	rec := e.sendJSON(c, "PUT", url, map[string]any{"baseURL": "", "contextWindow": 100_000, "maxOutput": 200_000})
	if rec.Code != http.StatusBadRequest || !strings.Contains(errorOf(t, rec), "to 100000, the entry's context window") {
		t.Errorf("PUT output above context = %d %s", rec.Code, rec.Body)
	}
	rec = e.send(c, "PUT", url, `{"baseURL":"","contextWindow":1e6}`)
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadContextWindow {
		t.Errorf("PUT 1e6 = %d %s", rec.Code, rec.Body)
	}
	want("after the refusals", read(created.ID), 1_000_000, 64_000)

	v = decode[ModelAdminView](t, e.sendJSON(c, "PUT", url, map[string]any{"baseURL": "", "maxOutput": 128_000}), "PUT output", http.StatusOK)
	want("PUT max output", v, 1_000_000, 128_000)
	v = decode[ModelAdminView](t, e.sendJSON(c, "PUT", url, map[string]any{"baseURL": "", "contextWindow": nil, "maxOutput": nil}), "PUT clear", http.StatusOK)
	want("PUT clear both", v, -1, -1)
	v = decode[ModelAdminView](t, e.sendJSON(c, "PUT", url, map[string]any{"baseURL": "", "contextWindow": 1_000_000, "maxOutput": 64_000}), "PUT set", http.StatusOK)
	want("PUT set both", v, 1_000_000, 64_000)
	if got := auditDetails(e, "model_updated"); !slices.Equal(got, []string{
		"big (openai / gpt-x) (max_output 64000 to 128000)",
		"big (openai / gpt-x) (context_window 1000000 to none, max_output 128000 to none)",
		"big (openai / gpt-x) (context_window none to 1000000, max_output none to 64000)",
	}) {
		t.Errorf("model_updated = %q", got)
	}

	list := decode[ModelsAdminView](t, e.get(c, modelsURL), "GET models", http.StatusOK)
	want("config entry", modelNamed(t, list, store.ConfigModelID), 200_000, 32_000)
	// The test config names no Jobs image, so no image passes the gate.
	if !strings.HasPrefix(list.WindowOff, "Jobs get no context window or max output for now: ") {
		t.Errorf("windowOff = %q", list.WindowOff)
	}
}
