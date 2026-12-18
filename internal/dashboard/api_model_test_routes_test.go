package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	modelTestURL  = "/api/admin/models/test"
	fakeLLMAnswer = `{"choices":[{"message":{"content":"OK"}}],"marker":"BODY-MARKER-77"}`
	typedTestKey  = "typed-test-key-SECRET-555"
)

// fakeLLM is a model provider: it counts the requests it gets, keeps their
// Authorization headers, and answers with status and body. While block is
// open, each request waits for it to close.
type fakeLLM struct {
	srv    *httptest.Server
	hits   atomic.Int32
	status int
	body   string

	mu    sync.Mutex
	auth  []string
	block chan struct{}
}

func newFakeLLM(t *testing.T, status int, body string) *fakeLLM {
	t.Helper()
	f := &fakeLLM{status: status, body: body}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		block := f.block
		f.mu.Unlock()
		if block != nil {
			<-block
		}
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// hold makes every request wait until the returned channel is closed.
func (f *fakeLLM) hold() chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.block = make(chan struct{})
	return f.block
}

// lastAuth is the Authorization header of the last request.
func (f *fakeLLM) lastAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auth) == 0 {
		return ""
	}
	return f.auth[len(f.auth)-1]
}

func savedTestURL(id string) string { return modelsURL + "/" + id + "/test" }

// An admin tests a saved global entry: the stored key goes to its base URL,
// and the answer has the status, the time and the body. An entry whose key
// can't be opened is 409 and sends nothing; an unknown one is 404.
func TestModelTestSaved(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	m := e.addModel("openai", "gpt-x", f.srv.URL, llmKeyOne)

	v := decode[ModelTestView](t, e.send(c, "POST", savedTestURL(m.ID), ""), "test saved", http.StatusOK)
	if !v.OK || v.Status != http.StatusOK || v.Body != fakeLLMAnswer || v.Reason != "" || v.MS < 1 {
		t.Errorf("answer = %+v", v)
	}
	if got := f.lastAuth(); got != "Bearer "+llmKeyOne {
		t.Errorf("Authorization = %q, want the stored key", got)
	}

	wantCode(t, e.send(c, "POST", savedTestURL("no-such-entry"), ""), "test unknown", http.StatusNotFound)

	// A key sealed with another secret key can't be opened.
	broken, err := e.st.CreateLLMModel(ctx, store.LLMModel{Name: "broken", Provider: "openai", Model: "gpt-y",
		BaseURL: f.srv.URL, APIKeySealed: []byte("not sealed")}, e.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.reg.LoadLLM(ctx); err != nil {
		t.Fatal(err)
	}
	before := f.hits.Load()
	rec := e.send(c, "POST", savedTestURL(broken.ID), "")
	if rec.Code != http.StatusConflict || errorOf(t, rec) != msgTestNoKey {
		t.Errorf("test with no key = %d %s, want 409 %q", rec.Code, rec.Body, msgTestNoKey)
	}
	rec = e.sendJSON(c, "POST", modelTestURL, map[string]any{"id": broken.ID, "baseURL": f.srv.URL})
	if rec.Code != http.StatusConflict || errorOf(t, rec) != msgTestNoKey {
		t.Errorf("form test with no key = %d %s, want 409 %q", rec.Code, rec.Body, msgTestNoKey)
	}
	if got := f.hits.Load(); got != before {
		t.Errorf("the provider got %d requests for an entry with no key", got-before)
	}
}

// The form tests the values sent, with the add form's rules and texts, and
// stores nothing.
func TestModelTestForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)

	v := decode[ModelTestView](t, e.sendJSON(c, "POST", modelTestURL,
		map[string]any{"provider": "openai", "model": "gpt-x", "baseURL": f.srv.URL, "apiKey": typedTestKey}), "form test", http.StatusOK)
	if !v.OK || v.Status != http.StatusOK || v.Body != fakeLLMAnswer {
		t.Errorf("answer = %+v", v)
	}
	if got := f.lastAuth(); got != "Bearer "+typedTestKey {
		t.Errorf("Authorization = %q, want the typed key", got)
	}
	if rows, err := e.st.LLMModels(ctx); err != nil || len(rows) != 0 {
		t.Errorf("stored models = %+v, %v; a test stores nothing", rows, err)
	}

	hits := f.hits.Load()
	for _, tc := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"no apiKey", map[string]any{"provider": "openai", "model": "gpt-x", "baseURL": f.srv.URL}, msgKeyRequired},
		{"empty apiKey", map[string]any{"provider": "openai", "model": "gpt-x", "baseURL": f.srv.URL, "apiKey": ""}, msgKeyRequired},
		{"blank apiKey", map[string]any{"provider": "openai", "model": "gpt-x", "baseURL": f.srv.URL, "apiKey": "   "}, msgBadKey},
		{"bad base URL", map[string]any{"provider": "openai", "model": "gpt-x", "baseURL": "ftp://llm.example.com", "apiKey": typedTestKey}, msgBadBaseURL},
		{"no provider", map[string]any{"model": "gpt-x", "baseURL": f.srv.URL, "apiKey": typedTestKey}, msgLLMRequired},
		{"no model", map[string]any{"provider": "openai", "baseURL": f.srv.URL, "apiKey": typedTestKey}, msgLLMRequired},
		{"unknown field", map[string]any{"provider": "openai", "model": "gpt-x", "apiKey": typedTestKey, "name": "x"}, msgBadModelTestBody},
	} {
		rec := e.sendJSON(c, "POST", modelTestURL, tc.body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != tc.want {
			t.Errorf("%s = %d %s, want 400 %q", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	wantCode(t, e.sendJSON(c, "POST", modelTestURL, map[string]any{"id": "no-such-entry", "baseURL": ""}), "form with an unknown id", http.StatusNotFound)
	if got := f.hits.Load(); got != hits {
		t.Errorf("refused forms sent %d requests", got-hits)
	}
}

// A stored key never goes to a new base URL: a form with id, another base
// URL and no key is 400 and sends nothing. A trailing "/" is the same URL,
// and with a key typed the new URL is tested with it. The provider and model
// come from the stored entry.
func TestModelTestStoredKeyNewURL(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	other := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	m := e.addModel("openai", "gpt-x", f.srv.URL, llmKeyOne)

	for _, url := range []string{other.srv.URL, "", "https://llm.example.com/v1"} {
		rec := e.sendJSON(c, "POST", modelTestURL, map[string]any{"id": m.ID, "baseURL": url})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgTestNewBaseURL {
			t.Errorf("new base URL %q with no key = %d %s, want 400 %q", url, rec.Code, rec.Body, msgTestNewBaseURL)
		}
	}
	if f.hits.Load() != 0 || other.hits.Load() != 0 {
		t.Fatalf("requests sent: %d to the stored URL, %d to the new one; want none", f.hits.Load(), other.hits.Load())
	}

	// The body's provider and model are ignored with an id.
	v := decode[ModelTestView](t, e.sendJSON(c, "POST", modelTestURL,
		map[string]any{"id": m.ID, "provider": "anthropic", "model": "other", "baseURL": " " + f.srv.URL + "/ "}), "same URL with a trailing /", http.StatusOK)
	if !v.OK || f.hits.Load() != 1 || f.lastAuth() != "Bearer "+llmKeyOne {
		t.Errorf("answer = %+v, hits %d, auth %q; want the stored key at the stored URL", v, f.hits.Load(), f.lastAuth())
	}

	decode[ModelTestView](t, e.sendJSON(c, "POST", modelTestURL,
		map[string]any{"id": m.ID, "baseURL": other.srv.URL, "apiKey": typedTestKey}), "new URL with a key", http.StatusOK)
	if other.hits.Load() != 1 || other.lastAuth() != "Bearer "+typedTestKey {
		t.Errorf("the new URL got %d requests, auth %q; want 1 with the typed key", other.hits.Load(), other.lastAuth())
	}
}

// Team entries: a maintainer of the team gets the status and never the
// body; an admin gets the body. A viewer of the team and a maintainer of
// another team get 403, anyone else 404. A global entry is not a team's.
func TestModelTestTeam(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	own := decode[TeamModelView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/models"),
		map[string]any{"name": "own", "provider": "openai", "model": "gpt-own", "baseURL": f.srv.URL, "apiKey": teamKeyOne}), "POST team model", http.StatusCreated)
	g := te.addModel("openai", "gpt-global", f.srv.URL, llmKeyOne)
	saved := teamURL(te.payments, "/models/"+own.ID+"/test")
	form := teamURL(te.payments, "/models/test")

	v := decode[ModelTestView](t, te.send(te.maintainer, "POST", saved, ""), "maintainer saved", http.StatusOK)
	if !v.OK || v.Status != http.StatusOK || v.Body != "" {
		t.Errorf("maintainer answer = %+v, want status 200 and no body", v)
	}
	if got := f.lastAuth(); got != "Bearer "+teamKeyOne {
		t.Errorf("Authorization = %q, want the team key", got)
	}
	v = decode[ModelTestView](t, te.send(te.admin, "POST", saved, ""), "admin saved", http.StatusOK)
	if v.Body != fakeLLMAnswer {
		t.Errorf("admin answer = %+v, want the body", v)
	}

	newEntry := map[string]any{"provider": "openai", "model": "gpt-new", "baseURL": f.srv.URL, "apiKey": typedTestKey}
	v = decode[ModelTestView](t, te.sendJSON(te.maintainer, "POST", form, newEntry), "maintainer form", http.StatusOK)
	if !v.OK || v.Body != "" || f.lastAuth() != "Bearer "+typedTestKey {
		t.Errorf("maintainer form answer = %+v, auth %q", v, f.lastAuth())
	}
	decode[ModelTestView](t, te.sendJSON(te.maintainer, "POST", form, map[string]any{"id": own.ID, "baseURL": f.srv.URL}), "maintainer form with id", http.StatusOK)
	if got := f.lastAuth(); got != "Bearer "+teamKeyOne {
		t.Errorf("form with id: Authorization = %q, want the team key", got)
	}

	hits := f.hits.Load()
	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "other maintainer": te.otherMaintainer} {
		for what, rec := range map[string]*httptest.ResponseRecorder{"saved": te.send(c, "POST", saved, ""), "form": te.sendJSON(c, "POST", form, newEntry)} {
			if rec.Code != http.StatusForbidden || (name == "viewer" && errorOf(t, rec) != msgTeamTest) {
				t.Errorf("%s as %s = %d %s, want 403 %q", what, name, rec.Code, rec.Body, msgTeamTest)
			}
		}
	}
	wantCode(t, te.send(te.other, "POST", saved, ""), "saved as a non-member", http.StatusNotFound)
	wantCode(t, te.sendJSON(te.other, "POST", form, newEntry), "form as a non-member", http.StatusNotFound)
	// Another team's route does not reach this team's entry, nor a global one.
	wantCode(t, te.send(te.otherMaintainer, "POST", teamURL(te.widgets, "/models/"+own.ID+"/test"), ""), "entry of another team", http.StatusNotFound)
	wantCode(t, te.send(te.maintainer, "POST", teamURL(te.payments, "/models/"+g.ID+"/test"), ""), "global entry on the team route", http.StatusNotFound)
	wantCode(t, te.sendJSON(te.maintainer, "POST", form, map[string]any{"id": g.ID, "baseURL": f.srv.URL}), "global id in the team form", http.StatusNotFound)
	if got := f.hits.Load(); got != hits {
		t.Errorf("refused tests sent %d requests", got-hits)
	}
}

// The global test routes are admin routes: anyone else gets the 404 of an
// unknown path, a maintainer included, also for an entry teams may use.
func TestModelTestGlobalAdminsOnly(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	m := te.addModel("openai", "gpt-x", f.srv.URL, llmKeyOne)
	if _, err := te.st.SetLLMModelMeta(ctx, m.ID, nil, boolPtr(true), te.clock.now()); err != nil {
		t.Fatal(err)
	}
	unknown := te.get(te.maintainer, "/api/admin/no-such-route")
	for name, c := range map[string]*http.Cookie{"maintainer": te.maintainer, "viewer": te.viewer} {
		for _, rec := range []*httptest.ResponseRecorder{
			te.send(c, "POST", savedTestURL(m.ID), ""),
			te.sendJSON(c, "POST", modelTestURL, map[string]any{"id": m.ID, "baseURL": f.srv.URL}),
		} {
			if rec.Code != http.StatusNotFound || rec.Body.String() != unknown.Body.String() {
				t.Errorf("as a %s = %d %s, want the 404 of an unknown path", name, rec.Code, rec.Body)
			}
		}
	}
	if got := f.hits.Load(); got != 0 {
		t.Errorf("the provider got %d requests", got)
	}
}

// With no answer, a maintainer gets the bare reason and no body; an admin
// also gets the error text.
func TestModelTestReasonForMaintainer(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	// A server that drops every connection without an answer. (A closed
	// server's port could be taken by another test's server meanwhile.)
	dropped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(dropped.Close)
	closedURL := dropped.URL
	own := decode[TeamModelView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/models"),
		map[string]any{"name": "own", "provider": "openai", "model": "gpt-own", "baseURL": closedURL, "apiKey": teamKeyOne}), "POST team model", http.StatusCreated)
	saved := teamURL(te.payments, "/models/"+own.ID+"/test")

	v := decode[ModelTestView](t, te.send(te.maintainer, "POST", saved, ""), "maintainer", http.StatusOK)
	if v.OK || v.Status != 0 || v.Reason != "cannot reach the host" || v.Body != "" {
		t.Errorf("maintainer answer = %+v, want status 0, the bare reason and no body", v)
	}
	v = decode[ModelTestView](t, te.send(te.admin, "POST", saved, ""), "admin", http.StatusOK)
	if v.Status != 0 || v.Reason != "cannot reach the host" || v.Body == "" {
		t.Errorf("admin answer = %+v, want the reason and the error text", v)
	}
	if strings.Contains(v.Body, teamKeyOne) {
		t.Errorf("the error text holds the key: %s", v.Body)
	}
}

// memberLimits turns on the limits of a team maintainer's test. newEnv turns
// them off, as its test servers listen on 127.0.0.1 at random ports.
func (e *env) memberLimits() {
	e.d.memberClient = modelcheck.PublicOnly(&http.Client{})
	e.d.memberPort = modelcheck.CheckPort
}

// A team maintainer's test goes only to ports 80 and 443: any other port is
// 400, nothing is sent and nothing is audited. It goes only to public
// addresses: any other is refused before it connects, with status 0 and the
// bare reason, and is audited. An admin on the same routes has no limit.
func TestModelTestMemberLimits(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.memberLimits()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	own := decode[TeamModelView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/models"),
		map[string]any{"name": "own", "provider": "openai", "model": "gpt-own", "baseURL": f.srv.URL, "apiKey": teamKeyOne}), "POST team model", http.StatusCreated)
	saved := teamURL(te.payments, "/models/"+own.ID+"/test")
	form := teamURL(te.payments, "/models/test")
	entry := func(baseURL string) map[string]any {
		return map[string]any{"provider": "openai", "model": "gpt-new", "baseURL": baseURL, "apiKey": typedTestKey}
	}

	for what, rec := range map[string]*httptest.ResponseRecorder{
		"saved, random port": te.send(te.maintainer, "POST", saved, ""),
		"form, random port":  te.sendJSON(te.maintainer, "POST", form, entry(f.srv.URL)),
		"form, port 8080":    te.sendJSON(te.maintainer, "POST", form, entry("http://llm.example.com:8080/v1")),
	} {
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != "a team maintainer can test only ports 80 and 443" {
			t.Errorf("%s = %d %s, want 400 %q", what, rec.Code, rec.Body, modelcheck.ErrPort)
		}
	}
	if got := f.hits.Load(); got != 0 {
		t.Errorf("refused ports sent %d requests", got)
	}
	if got := auditDetails(te.env, "model_tested"); len(got) != 0 {
		t.Errorf("refused ports were audited: %q", got)
	}

	// Port 443 is allowed; 127.0.0.1 is not public, so nothing connects.
	local := "http://127.0.0.1:443/v1"
	v := decode[ModelTestView](t, te.sendJSON(te.maintainer, "POST", form, entry(local)), "maintainer, local address", http.StatusOK)
	if v.OK || v.Status != 0 || v.Reason != "not a public address" || v.Body != "" {
		t.Errorf("maintainer answer = %+v, want status 0, reason %q and no body", v, "not a public address")
	}

	v = decode[ModelTestView](t, te.send(te.admin, "POST", saved, ""), "admin saved", http.StatusOK)
	if !v.OK || v.Body != fakeLLMAnswer {
		t.Errorf("admin saved answer = %+v, want status 200 and the body", v)
	}
	adminLocal := decode[ModelTestView](t, te.sendJSON(te.admin, "POST", form, entry(local)), "admin, local address", http.StatusOK)
	if adminLocal.Reason == "not a public address" {
		t.Errorf("admin answer = %+v, want no address limit", adminLocal)
	}
	if got := f.hits.Load(); got != 1 {
		t.Errorf("the provider got %d requests, want 1", got)
	}
	got := auditDetails(te.env, "model_tested")
	want := []string{"Payments: openai / gpt-new, status=0", "Payments: own, status=200",
		"Payments: openai / gpt-new, status=" + strconv.Itoa(adminLocal.Status)}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("model_tested = %q, want %q", got, want)
	}
}

// The config file's entries are tested with their env keys.
func TestModelTestConfigEntries(t *testing.T) {
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	t.Setenv("PERGENT_TEST_LLM_KEY", llmKeyThree)
	t.Setenv("PERGENT_TEST_LLM_KEY_2", llmKeyFour)
	e := newEnv(t, func(cfg *config.Config) {
		cfg.LLM = config.LLM{Provider: "openai", Model: "from-config", BaseURL: f.srv.URL, APIKeyEnv: "PERGENT_TEST_LLM_KEY"}
		cfg.LLMFallbacks = []config.LLM{{Provider: "openai", Model: "backup", BaseURL: f.srv.URL + "/", APIKeyEnv: "PERGENT_TEST_LLM_KEY_2"}}
	})
	c := e.operator()
	for id, key := range map[string]string{store.ConfigModelID: llmKeyThree, store.ConfigModelID + "-1": llmKeyFour} {
		v := decode[ModelTestView](t, e.send(c, "POST", savedTestURL(id), ""), "test "+id, http.StatusOK)
		if !v.OK || f.lastAuth() != "Bearer "+key {
			t.Errorf("%s: answer %+v, auth %q; want the env key", id, v, f.lastAuth())
		}
	}
	wantCode(t, e.send(c, "POST", savedTestURL(store.ConfigModelID+"-2"), ""), "a fallback the config lacks", http.StatusNotFound)
}

// A provider pergent has no URL for, with no base URL, sends nothing.
func TestModelTestNoAddress(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	rec := e.sendJSON(c, "POST", modelTestURL, map[string]any{"provider": "custom", "model": "m", "baseURL": "", "apiKey": typedTestKey})
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != "pergent cannot test this provider without a base URL" {
		t.Errorf("form = %d %s, want 400", rec.Code, rec.Body)
	}
	m := e.addModel("custom", "m", "", llmKeyOne)
	rec = e.send(c, "POST", savedTestURL(m.ID), "")
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != "pergent cannot test this provider without a base URL" {
		t.Errorf("saved = %d %s, want 400", rec.Code, rec.Body)
	}
	if got := auditDetails(e, "model_tested"); len(got) != 0 {
		t.Errorf("model_tested = %q; nothing was sent", got)
	}
}

// A base URL with a query or a fragment would choose the path that is sent:
// 400, nothing sent, nothing audited.
func TestModelTestQueryOrFragment(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	for _, base := range []string{f.srv.URL + "/admin/purge?x=", f.srv.URL + "/admin/purge#", f.srv.URL + "/v1?"} {
		rec := e.sendJSON(c, "POST", modelTestURL, map[string]any{"provider": "custom", "model": "m", "baseURL": base, "apiKey": typedTestKey})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != "a base URL with a query or a fragment cannot be tested" {
			t.Errorf("%s: form = %d %s, want 400", base, rec.Code, rec.Body)
		}
	}
	if n := f.hits.Load(); n != 0 {
		t.Errorf("the provider got %d requests; want none", n)
	}
	if got := auditDetails(e, "model_tested"); len(got) != 0 {
		t.Errorf("model_tested = %q; nothing was sent", got)
	}
}

// One test at a time per person: a second one while the first runs is 429,
// and the first still finishes. After it, a test works again.
func TestModelTestOneAtATime(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	block := f.hold()
	m := e.addModel("openai", "gpt-x", f.srv.URL, llmKeyOne)

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- e.send(c, "POST", savedTestURL(m.ID), "") }()
	deadline := time.Now().Add(10 * time.Second)
	for f.hits.Load() == 0 {
		if time.Now().After(deadline) {
			close(block)
			t.Fatal("the first test never reached the provider")
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec := e.send(c, "POST", savedTestURL(m.ID), "")
	if rec.Code != http.StatusTooManyRequests || errorOf(t, rec) != msgTestRunning {
		t.Errorf("second test = %d %s, want 429 %q", rec.Code, rec.Body, msgTestRunning)
	}
	rec = e.sendJSON(c, "POST", modelTestURL, map[string]any{"id": m.ID, "baseURL": f.srv.URL})
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("second test through the form = %d %s, want 429", rec.Code, rec.Body)
	}
	close(block)
	if v := decode[ModelTestView](t, <-first, "first test", http.StatusOK); !v.OK {
		t.Errorf("first answer = %+v", v)
	}
	if v := decode[ModelTestView](t, e.send(c, "POST", savedTestURL(m.ID), ""), "third test", http.StatusOK); !v.OK {
		t.Errorf("third answer = %+v", v)
	}
	if got := f.hits.Load(); got != 2 {
		t.Errorf("the provider got %d requests, want 2", got)
	}
}

// Each test sent is audited as model_tested with the entry and the status,
// never the key or the body.
func TestModelTestAudit(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	f := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	m, err := te.st.CreateLLMModel(ctx, store.LLMModel{Name: "gateway", Provider: "openai", Model: "gpt-x", BaseURL: f.srv.URL,
		APIKeySealed: te.d.Auth.box.Seal([]byte(llmKeyOne))}, te.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := te.reg.LoadLLM(ctx); err != nil {
		t.Fatal(err)
	}
	decode[ModelTestView](t, te.send(te.admin, "POST", savedTestURL(m.ID), ""), "saved", http.StatusOK)
	decode[ModelTestView](t, te.sendJSON(te.admin, "POST", modelTestURL,
		map[string]any{"provider": "openai", "model": "gpt-new", "baseURL": f.srv.URL, "apiKey": typedTestKey}), "form", http.StatusOK)
	decode[ModelTestView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/models/test"),
		map[string]any{"provider": "openai", "model": "gpt-team", "baseURL": f.srv.URL, "apiKey": teamKeyOne}), "team form", http.StatusOK)
	// A refused test sends nothing and is not audited.
	wantCode(t, te.sendJSON(te.admin, "POST", modelTestURL, map[string]any{"provider": "openai", "model": "gpt-x"}), "no key", http.StatusBadRequest)

	got := auditDetails(te.env, "model_tested")
	want := []string{"gateway, status=200", "openai / gpt-new, status=200", "Payments: openai / gpt-team, status=200"}
	if len(got) != len(want) {
		t.Fatalf("model_tested = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("model_tested[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	for _, entry := range te.auditEntries() {
		if strings.Contains(entry.Detail, "BODY-MARKER-77") {
			t.Errorf("an audit entry holds the body: %q", entry.Detail)
		}
	}
	if strings.Contains(te.logs.String(), "BODY-MARKER-77") {
		t.Error("a log line holds the body")
	}
	te.wantNoSecret(llmKeyOne, typedTestKey, teamKeyOne)
}

// A test changes nothing: a rejected key does not mark the entry, and a
// pass does not clear a mark.
func TestModelTestNoSideEffects(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	rejected := newFakeLLM(t, http.StatusUnauthorized, `{"error":"bad key"}`)
	ok := newFakeLLM(t, http.StatusOK, fakeLLMAnswer)
	bad := e.addModel("openai", "gpt-bad", rejected.srv.URL, llmKeyOne)
	good := e.addModel("openai", "gpt-good", ok.srv.URL, llmKeyTwo)
	until := e.clock.now().Add(time.Hour)
	e.markEntry(store.EntryRef{Source: store.SourceGlobal, ID: good.ID}, store.ClassQuota, &until)

	if v := decode[ModelTestView](t, e.send(c, "POST", savedTestURL(bad.ID), ""), "401 test", http.StatusOK); v.OK || v.Status != http.StatusUnauthorized {
		t.Errorf("401 answer = %+v", v)
	}
	if v := decode[ModelTestView](t, e.send(c, "POST", savedTestURL(good.ID), ""), "200 test", http.StatusOK); !v.OK {
		t.Errorf("200 answer = %+v", v)
	}
	marks, err := e.st.Marks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(marks) != 1 || marks[0].Ref.ID != good.ID || marks[0].Class != store.ClassQuota {
		t.Errorf("marks = %+v; want the one set before, alone", marks)
	}
	rows, err := e.st.LLMModels(ctx)
	if err != nil || len(rows) != 2 {
		t.Errorf("stored models = %+v, %v", rows, err)
	}
}

// Two base URLs are the same after trimming spaces and one trailing "/".
func TestSameBaseURL(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"https://llm.example.com/v1", "https://llm.example.com/v1", true},
		{"https://llm.example.com/v1", "https://llm.example.com/v1/", true},
		{" https://llm.example.com/v1/ ", "https://llm.example.com/v1", true},
		{"", "", true},
		{"", "  ", true},
		{"https://llm.example.com/v1", "https://llm.example.com/v2", false},
		{"https://llm.example.com/v1", "", false},
		{"https://llm.example.com/v1//", "https://llm.example.com/v1", false},
		{"https://llm.example.com/compatible-mode/v1", "https://llm.example.com", false},
	} {
		if got := sameBaseURL(tc.a, tc.b); got != tc.same {
			t.Errorf("sameBaseURL(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.same)
		}
		if got := sameBaseURL(tc.b, tc.a); got != tc.same {
			t.Errorf("sameBaseURL(%q, %q) = %v, want %v", tc.b, tc.a, got, tc.same)
		}
	}
}

// formTarget reads the form without a database: the rules of the add form
// without an id, the stored entry's provider, model and key with one.
func TestFormTarget(t *testing.T) {
	stored := instances.Model{ID: "m1", Name: "gateway", Key: llmKeyOne,
		LLM: config.LLM{Provider: "openai", Model: "gpt-x", BaseURL: "https://llm.example.com/v1"}}
	noKey := instances.Model{ID: "m2", Name: "broken", LLM: config.LLM{Provider: "openai", Model: "gpt-y"}}
	find := func(id string) (instances.Model, bool) {
		for _, m := range []instances.Model{stored, noKey} {
			if m.ID == id {
				return m, true
			}
		}
		return instances.Model{}, false
	}
	for _, tc := range []struct {
		name, body string
		code       int
		msg        string
		want       modelTarget
	}{
		{"new entry", `{"provider":" openai ","model":"gpt-n","baseURL":"https://llm.example.com/v2","apiKey":"k"}`, 0, "",
			modelTarget{provider: "openai", model: "gpt-n", baseURL: "https://llm.example.com/v2", key: "k", label: "openai / gpt-n"}},
		{"no key", `{"provider":"openai","model":"gpt-n"}`, 400, msgKeyRequired, modelTarget{}},
		{"empty key", `{"provider":"openai","model":"gpt-n","apiKey":""}`, 400, msgKeyRequired, modelTarget{}},
		{"blank key", `{"provider":"openai","model":"gpt-n","apiKey":" "}`, 400, msgBadKey, modelTarget{}},
		{"long key", `{"provider":"openai","model":"gpt-n","apiKey":"` + strings.Repeat("k", maxSecretBytes+1) + `"}`, 400, msgBadKey, modelTarget{}},
		{"no provider", `{"model":"gpt-n","apiKey":"k"}`, 400, msgLLMRequired, modelTarget{}},
		{"bad URL", `{"provider":"openai","model":"gpt-n","baseURL":"https://user:pw@llm.example.com","apiKey":"k"}`, 400, msgBadBaseURL, modelTarget{}},
		{"unknown field", `{"provider":"openai","model":"gpt-n","apiKey":"k","teamsMayUse":true}`, 400, msgBadModelTestBody, modelTarget{}},
		{"not JSON", `nope`, 400, msgBadModelTestBody, modelTarget{}},
		{"id, stored key", `{"id":"m1","provider":"anthropic","model":"other","baseURL":"https://llm.example.com/v1/"}`, 0, "",
			modelTarget{provider: "openai", model: "gpt-x", baseURL: "https://llm.example.com/v1/", key: llmKeyOne, label: "gateway"}},
		{"id, new URL, no key", `{"id":"m1","baseURL":"https://llm.example.com/v2"}`, 400, msgTestNewBaseURL, modelTarget{}},
		{"id, URL cleared, no key", `{"id":"m1","baseURL":""}`, 400, msgTestNewBaseURL, modelTarget{}},
		{"id, new URL, key", `{"id":"m1","baseURL":"https://llm.example.com/v2","apiKey":"k"}`, 0, "",
			modelTarget{provider: "openai", model: "gpt-x", baseURL: "https://llm.example.com/v2", key: "k", label: "gateway"}},
		{"id, key missing", `{"id":"m2","baseURL":""}`, 409, msgTestNoKey, modelTarget{}},
		{"id, key missing, key typed", `{"id":"m2","baseURL":"","apiKey":"k"}`, 0, "",
			modelTarget{provider: "openai", model: "gpt-y", key: "k", label: "broken"}},
		{"unknown id", `{"id":"nope","baseURL":""}`, 404, "", modelTarget{}},
	} {
		rec := httptest.NewRecorder()
		got, ok := formTarget(rec, httptest.NewRequest("POST", modelTestURL, strings.NewReader(tc.body)), find)
		if tc.code == 0 {
			if !ok || got != tc.want {
				t.Errorf("%s: = %+v, %v (%d %s); want %+v", tc.name, got, ok, rec.Code, rec.Body, tc.want)
			}
			continue
		}
		if ok || rec.Code != tc.code {
			t.Errorf("%s: = %v, %d %s; want %d", tc.name, ok, rec.Code, rec.Body, tc.code)
			continue
		}
		if tc.msg != "" && errorOf(t, rec) != tc.msg {
			t.Errorf("%s: error %q, want %q", tc.name, errorOf(t, rec), tc.msg)
		}
	}
}

// newModelRequest builds the test request without a database, or answers
// 400: no address, a query or a fragment in the base URL, a bad base URL.
func TestNewModelRequest(t *testing.T) {
	for _, tc := range []struct {
		name, provider, baseURL string
		msg                     string
	}{
		{"ok", "openai", "https://llm.example.com/v1/", ""},
		{"no address", "custom", "", "pergent cannot test this provider without a base URL"},
		{"query", "custom", "https://llm.example.com/admin/purge?x=", "a base URL with a query or a fragment cannot be tested"},
		{"bare ?", "openai", "https://llm.example.com/v1?", "a base URL with a query or a fragment cannot be tested"},
		{"fragment", "anthropic", "https://llm.example.com/admin/purge#", "a base URL with a query or a fragment cannot be tested"},
		{"bad URL", "custom", "https://llm.example.com/%zz", msgBadBaseURL},
	} {
		rec := httptest.NewRecorder()
		req, ok := newModelRequest(rec, httptest.NewRequest("POST", modelTestURL, nil),
			modelTarget{provider: tc.provider, model: "m", baseURL: tc.baseURL, key: "k"})
		if tc.msg == "" {
			if !ok || req == nil || req.URL.String() != "https://llm.example.com/v1/chat/completions" {
				t.Errorf("%s: = %v, %v (%d %s)", tc.name, req, ok, rec.Code, rec.Body)
			}
			continue
		}
		if ok || req != nil || rec.Code != http.StatusBadRequest || errorOf(t, rec) != tc.msg {
			t.Errorf("%s: = %v, %v, %d %s; want 400 %q", tc.name, req, ok, rec.Code, rec.Body, tc.msg)
		}
	}
}

// One test at a time per account; another account is not held up, and a
// released account may test again.
func TestStartModelTest(t *testing.T) {
	d := &Dashboard{modelTests: map[int64]bool{}}
	release, ok := d.startModelTest(1)
	if !ok {
		t.Fatal("the first test was refused")
	}
	if _, ok := d.startModelTest(1); ok {
		t.Error("a second test of the same account was allowed")
	}
	other, ok := d.startModelTest(2)
	if !ok {
		t.Error("another account was held up")
	}
	release()
	again, ok := d.startModelTest(1)
	if !ok {
		t.Error("a test after release was refused")
	}
	again()
	other()
	if len(d.modelTests) != 0 {
		t.Errorf("modelTests = %v after every release", d.modelTests)
	}
}

// New limits a team maintainer's test: the public-only client, with no
// proxy, and the port check, which answers 400 before the test starts.
func TestRunModelTestMemberPort(t *testing.T) {
	d, err := New(Options{Config: &config.Config{Dashboard: config.Dashboard{URL: dashboardURL}}, SecretKey: testKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	if tr, ok := d.memberClient.Transport.(*http.Transport); !ok || tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("memberClient transport = %#v, want the public-only one", d.memberClient.Transport)
	}
	// Nothing may be sent: a broken port check fails here, offline.
	d.memberClient = &http.Client{Transport: failRoundTrip{t}}
	r := httptest.NewRequest("POST", modelTestURL, nil)
	r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, Session{AccountID: 7, Username: "maintainer@example.com"}))
	rec := httptest.NewRecorder()
	d.runModelTest(rec, r, modelTarget{provider: "openai", model: "gpt-x", baseURL: "http://llm.example.com:8080/v1", key: typedTestKey, label: "x"}, "Payments: ")
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != "a team maintainer can test only ports 80 and 443" {
		t.Errorf("port 8080 = %d %s, want 400 %q", rec.Code, rec.Body, modelcheck.ErrPort)
	}
	if len(d.modelTests) != 0 {
		t.Errorf("modelTests = %v, want none", d.modelTests)
	}
}

// failRoundTrip stops the test when a request is sent through it. The
// client calls it on the test's goroutine, so Fatalf may stop the test here.
type failRoundTrip struct{ t *testing.T }

func (f failRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Fatalf("a request was sent to %s, want none", r.URL)
	return nil, errors.New("no request may be sent")
}
