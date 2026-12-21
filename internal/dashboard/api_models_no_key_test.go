package dashboard

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
)

// The fields of a new entry that needs no key, without a database: no key
// with it, and a base URL. A hosted provider with no base URL still needs a
// key.
func TestCheckEntryFieldsNoKey(t *testing.T) {
	key := "k"
	for _, tc := range []struct {
		name    string
		baseURL string
		apiKey  *string
		noKey   bool
		msg     string
	}{
		{"no key and a base URL", "http://llm.example.com/v1", nil, true, ""},
		{"no key and no base URL", "", nil, true, msgNoKeyBaseURL},
		{"no key and a key", "http://llm.example.com/v1", &key, true, msgKeyAndNoKey},
		{"a key", "", &key, false, ""},
		{"neither", "http://llm.example.com/v1", nil, false, msgKeyRequired},
	} {
		rec := httptest.NewRecorder()
		ok := checkEntryFields(rec, "openai", "llama", tc.baseURL, tc.apiKey, tc.noKey)
		if tc.msg == "" {
			if !ok {
				t.Errorf("%s: refused, %d %s", tc.name, rec.Code, rec.Body)
			}
			continue
		}
		if ok || rec.Code != http.StatusBadRequest || errorOf(t, rec) != tc.msg {
			t.Errorf("%s: = %v, %d %s; want 400 %q", tc.name, ok, rec.Code, rec.Body, tc.msg)
		}
	}
}

// The Test button of an entry that needs no key sends no key, to the base
// URL in the form; without a base URL it is refused. This needs no
// database.
func TestFormTargetNoKey(t *testing.T) {
	keyed := instances.Model{ID: "m1", Name: "gateway", Key: llmKeyOne,
		LLM: config.LLM{Provider: "openai", Model: "gpt-x", BaseURL: "https://llm.example.com/v1"}}
	local := instances.Model{ID: "m2", Name: "local", NoKey: true,
		LLM: config.LLM{Provider: "openai", Model: "llama", BaseURL: "http://llm.example.com/v1"}}
	find := func(id string) (instances.Model, bool) {
		for _, m := range []instances.Model{keyed, local} {
			if m.ID == id {
				return m, true
			}
		}
		return instances.Model{}, false
	}
	for _, tc := range []struct {
		name, body string
		msg        string
		want       modelTarget
	}{
		{"new entry", `{"provider":"openai","model":"llama","baseURL":"http://llm.example.com/v1","noKey":true}`, "",
			modelTarget{provider: "openai", model: "llama", baseURL: "http://llm.example.com/v1", label: "openai / llama"}},
		{"new entry, empty key", `{"provider":"openai","model":"llama","baseURL":"http://llm.example.com/v1","apiKey":"","noKey":true}`, "",
			modelTarget{provider: "openai", model: "llama", baseURL: "http://llm.example.com/v1", label: "openai / llama"}},
		{"new entry, no base URL", `{"provider":"openai","model":"llama","noKey":true}`, msgNoKeyBaseURL, modelTarget{}},
		{"new entry, a key too", `{"provider":"openai","model":"llama","baseURL":"http://llm.example.com/v1","apiKey":"k","noKey":true}`, msgKeyAndNoKey, modelTarget{}},
		{"stored no-key entry", `{"id":"m2","baseURL":"http://llm.example.com/v1"}`, "",
			modelTarget{provider: "openai", model: "llama", baseURL: "http://llm.example.com/v1", label: "local"}},
		{"stored no-key entry, new URL", `{"id":"m2","baseURL":"http://other.example.com/v1"}`, "",
			modelTarget{provider: "openai", model: "llama", baseURL: "http://other.example.com/v1", label: "local"}},
		{"stored no-key entry, URL cleared", `{"id":"m2","baseURL":""}`, msgNoKeyBaseURL, modelTarget{}},
		// The edit form of a keyed entry, ticked to need no key: the stored
		// key stays home.
		{"keyed entry, ticked", `{"id":"m1","baseURL":"http://other.example.com/v1","noKey":true}`, "",
			modelTarget{provider: "openai", model: "gpt-x", baseURL: "http://other.example.com/v1", label: "gateway"}},
		{"keyed entry, ticked, no URL", `{"id":"m1","baseURL":"","noKey":true}`, msgNoKeyBaseURL, modelTarget{}},
		{"keyed entry, ticked, a key too", `{"id":"m1","baseURL":"http://x.example.com","apiKey":"k","noKey":true}`, msgKeyAndNoKey, modelTarget{}},
	} {
		rec := httptest.NewRecorder()
		got, ok := formTarget(rec, httptest.NewRequest("POST", modelTestURL, strings.NewReader(tc.body)), find)
		if tc.msg == "" {
			if !ok || got != tc.want {
				t.Errorf("%s: = %+v, %v (%d %s); want %+v", tc.name, got, ok, rec.Code, rec.Body, tc.want)
			}
			continue
		}
		if ok || rec.Code != http.StatusBadRequest || errorOf(t, rec) != tc.msg {
			t.Errorf("%s: = %v, %d %s; want 400 %q", tc.name, ok, rec.Code, rec.Body, tc.msg)
		}
	}

	// A saved no-key entry is tested with no key; an entry with neither is 409.
	rec := httptest.NewRecorder()
	if got, ok := savedTarget(rec, local); !ok || got.key != "" || got.baseURL != "http://llm.example.com/v1" {
		t.Errorf("savedTarget(no-key) = %+v, %v (%d %s)", got, ok, rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	if _, ok := savedTarget(rec, instances.Model{ID: "m3"}); ok || rec.Code != http.StatusConflict {
		t.Errorf("savedTarget(no key, no mark) = %v, %d; want 409", ok, rec.Code)
	}
}

// Global and team entries that need no key, through the API on one env: add
// one (refused with no base URL, or with a key too), see noKey in the view,
// test it with no key sent, then give it a key (clears noKey) and take it
// away again (noKey drops the key). A no-key entry keeps needing a base URL.
func TestModelsNoKey(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)

	t.Run("global", func(t *testing.T) {
		op := te.admin
		for name, body := range map[string]map[string]any{
			msgNoKeyBaseURL: {"name": "local", "provider": "openai", "model": "llama", "noKey": true},
			msgKeyAndNoKey:  {"name": "local", "provider": "openai", "model": "llama", "baseURL": f.srv.URL, "apiKey": llmKeyOne, "noKey": true},
		} {
			rec := te.sendJSON(op, "POST", modelsURL, body)
			if rec.Code != http.StatusBadRequest || errorOf(t, rec) != name {
				t.Errorf("POST = %d %s, want 400 %q", rec.Code, rec.Body, name)
			}
		}
		m := decode[ModelAdminView](t, te.sendJSON(op, "POST", modelsURL,
			map[string]any{"name": "local", "provider": "openai", "model": "llama", "baseURL": f.srv.URL, "noKey": true}), "POST no-key", http.StatusCreated)
		if !m.NoKey || m.Key.Set {
			t.Errorf("created = %+v; want noKey and no key set", m)
		}
		if got := modelNamed(t, getJSON[ModelsAdminView](te.env, op, modelsURL), m.ID); !got.NoKey {
			t.Errorf("listed = %+v; want noKey", got)
		}
		if reg, ok := te.reg.ModelByID(m.ID); !ok || reg.Key != "" || !reg.NoKey {
			t.Errorf("registry = %+v, %v; want usable with no key", reg, ok)
		}

		// The Test button sends no key at all.
		v := decode[ModelTestView](t, te.send(op, "POST", savedTestURL(m.ID), ""), "test no-key", http.StatusOK)
		if !v.OK || f.lastAuth() != "" {
			t.Errorf("test = %+v, Authorization %q; want OK and no key sent", v, f.lastAuth())
		}

		url := modelsURL + "/" + m.ID
		rec := te.sendJSON(op, "PUT", url, map[string]any{"baseURL": ""})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgNoKeyBaseURL {
			t.Errorf("clearing the base URL = %d %s, want 400 %q", rec.Code, rec.Body, msgNoKeyBaseURL)
		}
		// No key is stored, so a new base URL needs none typed.
		wantCode(t, te.sendJSON(op, "PUT", url, map[string]any{"baseURL": f.srv.URL + "/v1"}), "new URL, no key", http.StatusOK)
		rec = te.sendJSON(op, "PUT", url, map[string]any{"baseURL": f.srv.URL, "apiKey": llmKeyOne, "noKey": true})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgKeyAndNoKey {
			t.Errorf("both = %d %s, want 400 %q", rec.Code, rec.Body, msgKeyAndNoKey)
		}

		got := decode[ModelAdminView](t, te.sendJSON(op, "PUT", url, map[string]any{"baseURL": f.srv.URL, "apiKey": llmKeyOne}), "PUT key", http.StatusOK)
		if got.NoKey || !got.Key.Set {
			t.Errorf("after a key = %+v; want a key and no noKey", got)
		}
		if reg, ok := te.reg.ModelByID(m.ID); !ok || reg.Key != llmKeyOne || reg.NoKey {
			t.Errorf("registry after a key = %+v, %v", reg, ok)
		}

		got = decode[ModelAdminView](t, te.sendJSON(op, "PUT", url, map[string]any{"baseURL": f.srv.URL, "noKey": true}), "PUT noKey", http.StatusOK)
		if !got.NoKey || got.Key.Set {
			t.Errorf("after noKey = %+v; want noKey and no key", got)
		}
		rows, err := te.st.LLMModels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == m.ID && (row.APIKeySealed != nil || !row.NoKey) {
				t.Errorf("stored = %+v; want the key dropped", row)
			}
		}
		if d := auditDetails(te.env, "model_updated"); len(d) == 0 || !strings.HasSuffix(d[len(d)-1], "(no_key)") {
			t.Errorf("audit = %q; want the last change to name no_key", d)
		}
	})

	t.Run("team", func(t *testing.T) {
		c := te.maintainer
		models := teamURL(te.payments, "/models")
		rec := te.sendJSON(c, "POST", models, map[string]any{"name": "local", "provider": "openai", "model": "llama", "noKey": true})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgNoKeyBaseURL {
			t.Errorf("POST with no base URL = %d %s, want 400 %q", rec.Code, rec.Body, msgNoKeyBaseURL)
		}
		m := decode[TeamModelView](t, te.sendJSON(c, "POST", models,
			map[string]any{"name": "local", "provider": "openai", "model": "llama", "baseURL": "https://llm.example.com/v1", "noKey": true}),
			"POST team no-key", http.StatusCreated)
		if !m.NoKey || m.Key.Set {
			t.Errorf("created = %+v", m)
		}
		url := models + "/" + m.ID
		rec = te.sendJSON(c, "PUT", url, map[string]any{"baseURL": ""})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgNoKeyBaseURL {
			t.Errorf("clearing the base URL = %d %s, want 400 %q", rec.Code, rec.Body, msgNoKeyBaseURL)
		}
		got := decode[TeamModelView](t, te.sendJSON(c, "PUT", url, map[string]any{"apiKey": teamKeyOne}), "PUT key", http.StatusOK)
		if got.NoKey || !got.Key.Set {
			t.Errorf("after a key = %+v", got)
		}
		got = decode[TeamModelView](t, te.sendJSON(c, "PUT", url, map[string]any{"noKey": true, "baseURL": "https://other.example.com/v1"}), "PUT noKey", http.StatusOK)
		if !got.NoKey || got.Key.Set || got.BaseURL != "https://other.example.com/v1" {
			t.Errorf("after noKey = %+v", got)
		}
		for _, reg := range te.reg.TeamModels(te.payments) {
			if reg.ID == m.ID && (reg.Key != "" || !reg.NoKey) {
				t.Errorf("registry = %+v; want no key and NoKey", reg)
			}
		}
		// The key it had stays hidden; an empty key is never held.
		if keys := te.reg.LLMKeys(); !slices.Contains(keys, teamKeyOne) || slices.Contains(keys, "") {
			t.Errorf("LLMKeys = %q; want the old key and no empty one", keys)
		}
	})
}
