package dashboard

import (
	"net/http"
	"testing"
)

// A PUT with a base URL other than the stored one and no key is 400 and
// stores nothing, not even a name change in the same body. With a key it
// saves; the same base URL (also with a trailing "/") with no key saves;
// clearing the base URL counts as a change.
func TestUpdateModelNewURLNeedsKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.addModel("openai", "gpt-x", "https://llm.example.com/v1", llmKeyOne)
	url := modelsURL + "/" + m.ID
	op := e.operator()
	stored := func() string {
		t.Helper()
		return modelNamed(t, getJSON[ModelsAdminView](e, op, modelsURL), m.ID).BaseURL
	}

	// An unnamed entry is shown by provider/model.
	nameBefore := modelNamed(t, getJSON[ModelsAdminView](e, op, modelsURL), m.ID).Name
	for name, body := range map[string]map[string]any{
		"a new URL":          {"baseURL": "https://other.example.com/v1"},
		"a new URL and name": {"baseURL": "https://other.example.com/v1", "name": "renamed"},
		"cleared":            {"baseURL": ""},
	} {
		rec := e.sendJSON(op, "PUT", url, body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgSaveNewBaseURL {
			t.Errorf("%s with no key = %d %s, want 400 %q", name, rec.Code, rec.Body, msgSaveNewBaseURL)
		}
	}
	if got := stored(); got != "https://llm.example.com/v1" {
		t.Errorf("base URL after the refusals = %q, want it unchanged", got)
	}
	if got := modelNamed(t, getJSON[ModelsAdminView](e, op, modelsURL), m.ID).Name; got != nameBefore {
		t.Errorf("name after the refusals = %q, want it unchanged", got)
	}

	wantCode(t, e.sendJSON(op, "PUT", url, map[string]any{"baseURL": "https://llm.example.com/v1/"}), "same URL with a slash, no key", http.StatusOK)
	wantCode(t, e.sendJSON(op, "PUT", url, map[string]any{"baseURL": "https://other.example.com/v1", "apiKey": llmKeyTwo}), "new URL with a key", http.StatusOK)
	if got := stored(); got != "https://other.example.com/v1" {
		t.Errorf("base URL after a save with a key = %q", got)
	}
	wantCode(t, e.sendJSON(op, "PUT", url, map[string]any{"baseURL": "https://other.example.com/v1"}), "same URL, no key", http.StatusOK)
}

// The same rule on a team entry. The base URL is optional there: left out,
// it is unchanged and needs no key.
func TestUpdateTeamModelNewURLNeedsKey(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	own := decode[TeamModelView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/models"),
		map[string]any{"name": "own", "provider": "openai", "model": "gpt-own", "baseURL": "https://llm.example.com/v1", "apiKey": teamKeyOne}), "POST team model", http.StatusCreated)
	url := teamURL(te.payments, "/models/"+own.ID)
	stored := func() string {
		t.Helper()
		rows, err := te.st.TeamModels(ctx, te.payments)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0].BaseURL
	}

	for name, body := range map[string]map[string]any{
		"a new URL":          {"baseURL": "https://other.example.com/v1"},
		"a new URL and name": {"baseURL": "https://other.example.com/v1", "name": "renamed"},
		"cleared":            {"baseURL": ""},
	} {
		rec := te.sendJSON(te.maintainer, "PUT", url, body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgSaveNewBaseURL {
			t.Errorf("%s with no key = %d %s, want 400 %q", name, rec.Code, rec.Body, msgSaveNewBaseURL)
		}
	}
	if got := stored(); got != "https://llm.example.com/v1" {
		t.Errorf("base URL after the refusals = %q, want it unchanged", got)
	}
	rows, _ := te.st.TeamModels(ctx, te.payments)
	if rows[0].Name != "own" {
		t.Errorf("name after the refusals = %q, want it unchanged", rows[0].Name)
	}

	wantCode(t, te.sendJSON(te.maintainer, "PUT", url, map[string]any{"name": "own2"}), "no base URL in the body", http.StatusOK)
	wantCode(t, te.sendJSON(te.maintainer, "PUT", url, map[string]any{"baseURL": "https://llm.example.com/v1/"}), "same URL with a slash, no key", http.StatusOK)
	wantCode(t, te.sendJSON(te.maintainer, "PUT", url, map[string]any{"baseURL": "https://other.example.com/v1", "apiKey": teamKeyTwo}), "new URL with a key", http.StatusOK)
	if got := stored(); got != "https://other.example.com/v1" {
		t.Errorf("base URL after a save with a key = %q", got)
	}
	wantCode(t, te.sendJSON(te.maintainer, "PUT", url, map[string]any{"baseURL": "https://other.example.com/v1"}), "same URL, no key", http.StatusOK)
}

// A global entry teams may use is still not a team's: the team routes that
// test a saved entry or a form with its id answer 404.
func TestModelTestSharedGlobalEntryNotOnTeamRoutes(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	g := te.addModel("openai", "gpt-shared", f.srv.URL, llmKeyOne)
	if found, err := te.st.SetLLMModelMeta(ctx, g.ID, nil, boolPtr(true), te.clock.now()); err != nil || !found {
		t.Fatal(found, err)
	}
	if err := te.reg.LoadLLM(ctx); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*http.Cookie{"maintainer": te.maintainer, "admin": te.admin} {
		wantCode(t, te.send(c, "POST", teamURL(te.payments, "/models/"+g.ID+"/test"), ""), name+": saved route", http.StatusNotFound)
		wantCode(t, te.sendJSON(c, "POST", teamURL(te.payments, "/models/test"), map[string]any{"id": g.ID, "baseURL": f.srv.URL}), name+": form route with its id", http.StatusNotFound)
	}
	if got := f.hits.Load(); got != 0 {
		t.Errorf("the provider got %d requests", got)
	}
}
