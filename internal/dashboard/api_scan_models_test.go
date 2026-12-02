package dashboard

import (
	"net/http"
	"slices"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const adminScanChainURL = "/api/admin/security/chain"

// The admin's scan list is for admins (404 for anyone else), shows the global
// chain until it has entries, may hold the config file's entries, and is
// cleared by a save with none.
func TestAdminScanChainAPI(t *testing.T) {
	t.Setenv("PERGENT_TEST_LLM_KEY", llmKeyThree)
	e := newEnv(t, func(cfg *config.Config) {
		cfg.LLM = config.LLM{Provider: "anthropic", Model: "from-config", APIKeyEnv: "PERGENT_TEST_LLM_KEY"}
	})
	a := e.addModel("openai", "gpt-a", "", llmKeyOne)
	wantCode(t, e.get(e.signInOn(store.RoleMaintainer), adminScanChainURL), "non-admin GET", http.StatusNotFound)

	c := e.operator()
	v := getJSON[ChainView](e, c, adminScanChainURL)
	if v.Scope != "global" || v.Source != sourceRepositoryChain || v.ReadOnly || !slices.Equal(chainRefs(v), []string{"global/config"}) {
		t.Fatalf("none saved = %+v", v)
	}
	if len(v.Choices) != 2 {
		t.Errorf("choices = %+v, want the config entry and the dashboard one", v.Choices)
	}
	for _, ent := range append(append([]ChainEntryView{}, v.Entries...), v.Choices...) {
		if ent.Fixed {
			t.Errorf("entry %s is fixed in the admin scan view, want no fixed entry", ent.ID)
		}
	}
	v = decode[ChainView](t, e.sendJSON(c, "PUT", adminScanChainURL, entryBody("global/config", "global/"+a.ID)), "PUT", http.StatusOK)
	for _, ent := range v.Entries {
		if ent.Fixed {
			t.Errorf("saved entry %s is fixed, want none", ent.ID)
		}
	}
	if v.Source != "global" || !slices.Equal(chainRefs(v), []string{"global/config", "global/" + a.ID}) {
		t.Errorf("saved = %+v", v)
	}
	if rec := e.sendJSON(c, "PUT", adminScanChainURL, entryBody("team/x")); rec.Code != http.StatusBadRequest {
		t.Errorf("team entry = %d %s, want 400", rec.Code, rec.Body)
	}
	v = decode[ChainView](t, e.sendJSON(c, "PUT", adminScanChainURL, entryBody()), "PUT empty", http.StatusOK)
	if v.Source != sourceRepositoryChain {
		t.Errorf("after a clear = %+v", v)
	}
	want := []string{"security scan global: anthropic/from-config, openai/gpt-a", "security scan global: inherit"}
	if got := auditDetails(e, "chain_changed"); !slices.Equal(got, want) {
		t.Errorf("chain_changed = %q, want %q", got, want)
	}
}

// A team's scan list: a viewer reads it, a maintainer saves it with what a
// team chain may hold, and with none it shows the admin's list.
func TestTeamScanChainAPI(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	shared, private := te.sharedAndPrivate()
	own := te.addTeamModel(te.maintainer, te.payments, "own", teamKeyOne)
	url := teamURL(te.payments, "/security/chain")

	v := getJSON[ChainView](te.env, te.viewer, url)
	if !v.ReadOnly || len(v.Choices) != 0 || v.Scope != "team" || v.Source != sourceRepositoryChain {
		t.Errorf("viewer = %+v", v)
	}
	wantCode(t, te.sendJSON(te.viewer, "PUT", url, entryBody("team/"+own.ID)), "viewer PUT", http.StatusForbidden)
	wantCode(t, te.get(te.other, url), "non-member GET", http.StatusNotFound)
	rec := te.sendJSON(te.maintainer, "PUT", url, entryBody("global/"+private.ID))
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgNotTeamsMayUse {
		t.Errorf("global entry teams may not use = %d %s", rec.Code, rec.Body)
	}
	v = decode[ChainView](t, te.sendJSON(te.maintainer, "PUT", url, entryBody("team/"+own.ID, "global/"+shared.ID)), "PUT", http.StatusOK)
	if v.Source != "team" || v.Team != "Payments" || v.ReadOnly || !slices.Equal(chainRefs(v), []string{"team/" + own.ID, "global/" + shared.ID}) {
		t.Errorf("saved = %+v", v)
	}
	wantCode(t, te.sendJSON(te.admin, "PUT", adminScanChainURL, entryBody("global/"+private.ID)), "admin list", http.StatusOK)
	v = decode[ChainView](t, te.sendJSON(te.maintainer, "PUT", url, entryBody()), "PUT empty", http.StatusOK)
	if v.Source != "global" || !slices.Equal(chainRefs(v), []string{"global/" + private.ID}) {
		t.Errorf("with the admin's list = %+v", v)
	}
	want := []string{"security scan team Payments: own, openai/gpt-shared", "security scan global: openai/gpt-private", "security scan team Payments: inherit"}
	if got := auditDetails(te.env, "chain_changed"); !slices.Equal(got, want) {
		t.Errorf("chain_changed = %q, want %q", got, want)
	}
}

// A repository's scan list shows where it comes from as each list is saved:
// the model chain, the admin's list, its team's, then its own.
func TestSecurityChainSources(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.withSecurity()
	shared, _ := te.sharedAndPrivate()
	own := te.addTeamModel(te.maintainer, te.payments, "own", teamKeyOne)
	url := securityURL("acme/payments", "/chain")
	source := func() ChainView { return getJSON[ChainView](te.env, te.viewer, url) }

	if v := source(); v.Source != "chain" {
		t.Fatalf("none = %+v", v)
	}
	wantCode(t, te.sendJSON(te.admin, "PUT", adminScanChainURL, entryBody("global/"+shared.ID)), "admin list", http.StatusOK)
	if v := source(); v.Source != "global" || !slices.Equal(chainRefs(v), []string{"global/" + shared.ID}) {
		t.Fatalf("admin list = %+v", v)
	}
	wantCode(t, te.sendJSON(te.maintainer, "PUT", teamURL(te.payments, "/security/chain"), entryBody("team/"+own.ID)), "team list", http.StatusOK)
	if v := source(); v.Source != "team" || v.Team != "Payments" || !slices.Equal(chainRefs(v), []string{"team/" + own.ID}) {
		t.Fatalf("team list = %+v", v)
	}
	wantCode(t, te.sendJSON(te.maintainer, "PUT", url, entryBody("global/"+shared.ID)), "repository list", http.StatusOK)
	if v := source(); v.Source != "repository" || !slices.Equal(chainRefs(v), []string{"global/" + shared.ID}) {
		t.Fatalf("repository list = %+v", v)
	}
}

// A model in a scan list shows where in usedIn.
func TestUsedInScanLists(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	shared, _ := te.sharedAndPrivate()
	wantCode(t, te.sendJSON(te.admin, "PUT", adminScanChainURL, entryBody("global/"+shared.ID)), "admin list", http.StatusOK)
	wantCode(t, te.sendJSON(te.maintainer, "PUT", teamURL(te.payments, "/security/chain"), entryBody("global/"+shared.ID)), "team list", http.StatusOK)
	got := modelNamed(t, getJSON[ModelsAdminView](te.env, te.admin, "/api/admin/models"), shared.ID).UsedIn
	if !slices.Contains(got, "security scan (global)") || !slices.Contains(got, "security scan (team Payments)") {
		t.Errorf("usedIn = %q", got)
	}
}
