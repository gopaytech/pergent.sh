package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/modelcheck"
)

// The Test button of a model entry: the server sends one fixed request
// (modelcheck) with the entry's base URL, model and key, and answers with the
// status, the time and, for admins only, the body. A test changes nothing: no
// mark is set or cleared, no usage is counted, nothing is stored but its
// audit line.

const (
	msgTestRunning      = "a test is already running"
	msgTestNewBaseURL   = "type the key again to test with a new base URL"
	msgTeamTest         = "only maintainers of this team test its models"
	msgTestNoKey        = "this model's key is missing or cannot be opened"
	msgBadModelTestBody = `the body must be {"id": ..., "provider": ..., "model": ..., "baseURL": ..., "apiKey": ..., "noKey": ...}`
)

// sameBaseURL reports whether a and b name the same base URL: equal after
// trimming spaces and one trailing "/". A stored key goes only to the base
// URL it was saved with.
func sameBaseURL(a, b string) bool {
	norm := func(s string) string { return strings.TrimSuffix(strings.TrimSpace(s), "/") }
	return norm(a) == norm(b)
}

// modelTarget is what one test sends to, and how the audit log names it.
type modelTarget struct {
	provider, model, baseURL, key string
	label                         string
}

// entryLabel is how the audit log names a stored entry: its name, or its
// provider and model when it has none.
func entryLabel(m instances.Model) string {
	if m.Name != "" {
		return m.Name
	}
	return modelLabel(m.LLM.Provider, m.LLM.Model)
}

// savedTarget is the target of stored entry m, as it is saved, with no key
// for an entry that needs none. ok is false when it answered: 409 when the
// key is missing or can't be opened.
func savedTarget(w http.ResponseWriter, m instances.Model) (modelTarget, bool) {
	if !m.Usable() {
		writeError(w, http.StatusConflict, msgTestNoKey)
		return modelTarget{}, false
	}
	return modelTarget{provider: m.LLM.Provider, model: m.LLM.Model, baseURL: m.LLM.BaseURL, key: m.Key, label: entryLabel(m)}, true
}

// formTarget reads the body of a form test: {"id"?, "provider", "model",
// "baseURL", "apiKey"?, "noKey"?}. find looks an id up among the entries the
// route may test. Without an id the fields follow the add form's rules and
// texts. With an id, the provider and model are the stored entry's (the
// body's are ignored), and with no key the stored one is used, but only at
// the stored base URL. noKey, or a stored entry that needs no key, sends no
// key, to any base URL but none. An empty apiKey counts as none. ok is false
// when it answered.
func formTarget(w http.ResponseWriter, r *http.Request, find func(id string) (instances.Model, bool)) (modelTarget, bool) {
	var in struct {
		ID       string  `json:"id"`
		Provider string  `json:"provider"`
		Model    string  `json:"model"`
		BaseURL  string  `json:"baseURL"`
		APIKey   *string `json:"apiKey"`
		NoKey    bool    `json:"noKey"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, msgBadModelTestBody)
		return modelTarget{}, false
	}
	id := strings.TrimSpace(in.ID)
	provider, model, baseURL := strings.TrimSpace(in.Provider), strings.TrimSpace(in.Model), strings.TrimSpace(in.BaseURL)
	// An empty apiKey counts as none here, and a missing key is "apiKey is required".
	var typed *string
	if in.APIKey != nil && *in.APIKey != "" {
		typed = in.APIKey
	}
	if id == "" && !checkEntryFields(w, provider, model, baseURL, typed, in.NoKey) {
		return modelTarget{}, false
	}
	if id != "" {
		if !checkBaseURL(baseURL) {
			writeError(w, http.StatusBadRequest, msgBadBaseURL)
			return modelTarget{}, false
		}
		if in.NoKey && !checkNoKey(w, typed != nil, baseURL) {
			return modelTarget{}, false
		}
		if typed != nil && !checkKeyText(w, *typed) {
			return modelTarget{}, false
		}
	}
	key := ""
	if typed != nil {
		key = *typed
	}
	if id == "" {
		return modelTarget{provider: provider, model: model, baseURL: baseURL, key: key, label: modelLabel(provider, model)}, true
	}
	m, found := find(id)
	if !found {
		notFound(w)
		return modelTarget{}, false
	}
	switch {
	case in.NoKey:
	case key == "" && m.NoKey:
		// No key is stored, so none goes anywhere.
		if !checkNoKey(w, false, baseURL) {
			return modelTarget{}, false
		}
	case key == "":
		// A stored key is never sent to a new place.
		if !sameBaseURL(baseURL, m.LLM.BaseURL) {
			writeError(w, http.StatusBadRequest, msgTestNewBaseURL)
			return modelTarget{}, false
		}
		if m.Key == "" {
			writeError(w, http.StatusConflict, msgTestNoKey)
			return modelTarget{}, false
		}
		key = m.Key
	}
	return modelTarget{provider: m.LLM.Provider, model: m.LLM.Model, baseURL: baseURL, key: key, label: entryLabel(m)}, true
}

// teamEntry finds an entry of team.
func (d *Dashboard) teamEntry(team int64) func(id string) (instances.Model, bool) {
	return func(id string) (instances.Model, bool) {
		for _, m := range d.registry.TeamModels(team) {
			if m.ID == id {
				return m, true
			}
		}
		return instances.Model{}, false
	}
}

// startModelTest marks account as running a test, of a model or of a knowledge
// source. ok is false when it already runs one; otherwise release ends it and
// must be deferred.
func (d *Dashboard) startModelTest(account int64) (release func(), ok bool) {
	d.modelTestsMu.Lock()
	defer d.modelTestsMu.Unlock()
	if d.modelTests[account] {
		return nil, false
	}
	d.modelTests[account] = true
	return func() {
		d.modelTestsMu.Lock()
		defer d.modelTestsMu.Unlock()
		delete(d.modelTests, account)
	}, true
}

// newModelRequest builds the test request of tg. ok is false when it
// answered 400: no address for the provider, a base URL with a query or a
// fragment (either one would choose the path that is sent), or a bad one.
func newModelRequest(w http.ResponseWriter, r *http.Request, tg modelTarget) (*http.Request, bool) {
	req, err := modelcheck.NewRequest(r.Context(), tg.provider, tg.model, tg.baseURL, tg.key)
	if errors.Is(err, modelcheck.ErrNoAddress) || errors.Is(err, modelcheck.ErrQueryOrFragment) {
		writeError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	if err != nil {
		// A base URL that passed checkBaseURL builds; a stored one of the
		// config file may not.
		writeError(w, http.StatusBadRequest, msgBadBaseURL)
		return nil, false
	}
	return req, true
}

// runModelTest sends the test of tg and answers with ModelTestView. Only a
// test that was sent is audited (model_tested, with prefix and the entry, and
// the status). Anyone but an admin gets no body, and is limited: a port other
// than 80 or 443 is 400 and sends nothing, and an address that is not public
// is refused before it connects (status 0, reason "not a public address").
func (d *Dashboard) runModelTest(w http.ResponseWriter, r *http.Request, tg modelTarget, prefix string) {
	ctx, se := r.Context(), session(r)
	req, ok := newModelRequest(w, r, tg)
	if !ok {
		return
	}
	client := d.modelClient
	if !se.Admin {
		if err := d.memberPort(req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		client = d.memberClient
	}
	release, ok := d.startModelTest(se.AccountID)
	if !ok {
		writeError(w, http.StatusTooManyRequests, msgTestRunning)
		return
	}
	defer release()
	res := modelcheck.Run(ctx, client, req, tg.key)
	label := prefix + tg.label
	d.Log.Info("dashboard: model tested", "model", label, "status", res.Status, "by", se.Username)
	d.audit(ctx, se, "model_tested", "", "", label+", status="+strconv.Itoa(res.Status))
	v := ModelTestView{OK: res.OK, Status: res.Status, MS: res.MS, Body: res.Body, Reason: res.Reason}
	if !se.Admin {
		v.Body = ""
	}
	writeJSON(w, http.StatusOK, v)
}

// --- POST /api/admin/models/test ---

// testGlobalModelForm tests the values of the add or edit form of a global
// entry (admins).
func (d *Dashboard) testGlobalModelForm(w http.ResponseWriter, r *http.Request) {
	tg, ok := formTarget(w, r, d.globalEntry)
	if !ok {
		return
	}
	d.runModelTest(w, r, tg, "")
}

// --- POST /api/admin/models/{id}/test ---

// testGlobalModel tests a saved global entry, the config file's included
// (admins, also for an entry teams may use).
func (d *Dashboard) testGlobalModel(w http.ResponseWriter, r *http.Request) {
	m, found := d.globalEntry(r.PathValue("id"))
	if !found {
		notFound(w)
		return
	}
	tg, ok := savedTarget(w, m)
	if !ok {
		return
	}
	d.runModelTest(w, r, tg, "")
}

// --- POST /api/teams/{id}/models/test ---

// testTeamModelForm tests the values of the add or edit form of a team
// entry (the team's maintainers and admins).
func (d *Dashboard) testTeamModelForm(w http.ResponseWriter, r *http.Request) {
	t, _, ok := d.teamForMsg(w, r, RoleMaintainer, msgTeamTest)
	if !ok {
		return
	}
	tg, ok := formTarget(w, r, d.teamEntry(t.ID))
	if !ok {
		return
	}
	d.runModelTest(w, r, tg, t.Name+": ")
}

// --- POST /api/teams/{id}/models/{model}/test ---

// testTeamModel tests a saved entry of the team (the team's maintainers and
// admins). A global entry is not the team's: 404.
func (d *Dashboard) testTeamModel(w http.ResponseWriter, r *http.Request) {
	t, _, ok := d.teamForMsg(w, r, RoleMaintainer, msgTeamTest)
	if !ok {
		return
	}
	m, found := d.teamEntry(t.ID)(r.PathValue("model"))
	if !found {
		notFound(w)
		return
	}
	tg, ok := savedTarget(w, m)
	if !ok {
		return
	}
	d.runModelTest(w, r, tg, t.Name+": ")
}
