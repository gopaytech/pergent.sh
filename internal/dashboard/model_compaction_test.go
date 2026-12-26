package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
)

func bareDashboard(t *testing.T) *Dashboard {
	t.Helper()
	cfg := &config.Config{Dashboard: config.Dashboard{URL: dashboardURL}}
	d, err := New(Options{Config: cfg, Instances: instances.New(cfg, nil, nil), SecretKey: testKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// compaction is true, false, null or absent. The bodies are read before the
// store, so this needs no database: an edit with a bad base URL shows that its
// body was read.
func TestModelCompactionBody(t *testing.T) {
	t.Parallel()
	d := bareDashboard(t)
	for _, msg := range []string{msgBadModelBody, msgBadModelEdit, msgBadTeamModelBody, msgBadTeamModelEdit} {
		if !strings.Contains(msg, `"compaction": ...`) {
			t.Errorf("message does not name compaction: %s", msg)
		}
	}
	for name, bad := range map[string]any{"text": "yes", "number": 1} {
		rec := callAdminHandler(t, d.createModel, map[string]any{"compaction": bad})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadModelBody {
			t.Errorf("POST %s = %d %s", name, rec.Code, rec.Body)
		}
		rec = callAdminHandler(t, d.updateModel, map[string]any{"baseURL": "ftp://x", "compaction": bad})
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadModelEdit {
			t.Errorf("PUT %s = %d %s", name, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"true":   {"baseURL": "ftp://x", "compaction": true},
		"false":  {"baseURL": "ftp://x", "compaction": false},
		"null":   {"baseURL": "ftp://x", "compaction": nil},
		"absent": {"baseURL": "ftp://x"},
	} {
		rec := callAdminHandler(t, d.updateModel, body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadBaseURL {
			t.Errorf("PUT %s = %d %s, want the body read", name, rec.Code, rec.Body)
		}
	}
}

func TestCompactionChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		before, after bool
		want          []string
	}{
		{false, true, []string{"compaction off to on"}},
		{true, false, []string{"compaction on to off"}},
		{false, false, nil},
		{true, true, nil},
	} {
		if got := compactionChanges(tc.before, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("compactionChanges(%v, %v) = %q, want %q", tc.before, tc.after, got, tc.want)
		}
	}
}

// Both views always carry compaction, for a viewer too.
func TestModelCompactionViews(t *testing.T) {
	t.Parallel()
	d := bareDashboard(t)
	for _, on := range []bool{true, false} {
		global := d.modelView(store.LLMModel{ID: "g", Compaction: on}, modelLists{})
		team := d.teamModelView(store.TeamModel{ID: "t", Compaction: on}, modelLists{}, false)
		want := `"compaction":false`
		if on {
			want = `"compaction":true`
		}
		for name, v := range map[string]any{"global": global, "team viewer": team} {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), want) {
				t.Errorf("%s view lacks %s: %s", name, want, b)
			}
		}
	}
}

func TestModelCompactionOff(t *testing.T) {
	t.Parallel()
	const (
		newImage = "r/pergent:v0.18.0"
		oldImage = "r/pergent:v0.17.0"
		why      = `image tag "v0.17.0" is older than v0.18.0, the first pergent that supports this.`
	)
	for _, tc := range []struct{ name, review, scan, want string }{
		{"both new", newImage, newImage, ""},
		{"both old", oldImage, oldImage, "Jobs do not compact for now: " + why},
		{"review old", oldImage, newImage, "Reviews do not compact for now: " + why},
		{"scan old", newImage, oldImage, "Security scans do not compact for now: " + why},
	} {
		if got := modelCompactionOff(tc.review, tc.scan); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// compactionEnv is a teams env with a config llm: block that compacts.
func compactionEnv(t *testing.T) *teamsEnv {
	t.Helper()
	return newTeamsEnvWith(t, func(cfg *config.Config) {
		cfg.LLM = config.LLM{Provider: "anthropic", Model: "from-config", APIKeyEnv: "PERGENT_TEST_LLM_KEY", Compaction: true}
	})
}

// A global entry and a team entry hold compaction: off unless asked for, kept
// by an edit that does not name it, and changed by the same people who change
// the context window.
func TestModelCompactionAPI(t *testing.T) {
	t.Parallel()
	te := compactionEnv(t)
	for _, k := range []struct {
		kind, url string
		owner     *http.Cookie
		// edit is what every PUT of this kind must hold.
		edit              map[string]any
		badBody, badEdit  string
		refused           []*http.Cookie
		compactionOfEntry func(t *testing.T, id string) bool
	}{
		{kind: "global", url: modelsURL, owner: te.admin, edit: map[string]any{"baseURL": ""},
			badBody: msgBadModelBody, badEdit: msgBadModelEdit,
			refused: []*http.Cookie{te.viewer, te.maintainer, te.otherMaintainer},
			compactionOfEntry: func(t *testing.T, id string) bool {
				list := decode[ModelsAdminView](t, te.get(te.admin, modelsURL), "GET models", http.StatusOK)
				if list.CompactionOff == "" || !modelNamed(t, list, store.ConfigModelID).Compaction {
					t.Errorf("list = %+v, want compactionOff set and the config entry compacting", list)
				}
				return modelNamed(t, list, id).Compaction
			}},
		{kind: "team", url: teamURL(te.payments, "/models"), owner: te.maintainer, edit: map[string]any{},
			badBody: msgBadTeamModelBody, badEdit: msgBadTeamModelEdit,
			refused: []*http.Cookie{te.viewer, te.otherMaintainer, te.other},
			compactionOfEntry: func(t *testing.T, id string) bool {
				list := decode[TeamModelsView](t, te.get(te.viewer, teamURL(te.payments, "/models")), "viewer GET", http.StatusOK)
				if list.CompactionOff == "" {
					t.Errorf("list = %+v, want compactionOff set", list)
				}
				for _, m := range list.Models {
					if m.ID == id {
						return m.Compaction
					}
				}
				t.Fatalf("no entry %s in %+v", id, list)
				return false
			}},
	} {
		t.Run(k.kind, func(t *testing.T) {
			with := func(extra map[string]any) map[string]any {
				body := map[string]any{}
				for _, m := range []map[string]any{k.edit, extra} {
					for key, v := range m {
						body[key] = v
					}
				}
				return body
			}
			create := func(name string, extra map[string]any) (string, bool) {
				body := map[string]any{"name": name, "provider": "openai", "model": "gpt-" + name, "apiKey": teamKeyOne}
				for key, v := range extra {
					body[key] = v
				}
				v := decode[TeamModelView](t, te.sendJSON(k.owner, "POST", k.url, body), "POST "+name, http.StatusCreated)
				te.clock.advance(time.Second)
				return v.ID, v.Compaction
			}
			if _, on := create("plain", nil); on {
				t.Error("created without compaction: on")
			}
			id, on := create("compacts", map[string]any{"compaction": true})
			if !on || !k.compactionOfEntry(t, id) {
				t.Error("created with compaction: off")
			}
			rec := te.sendJSON(k.owner, "POST", k.url, map[string]any{"name": "bad", "provider": "openai", "model": "gpt",
				"apiKey": teamKeyOne, "compaction": "yes"})
			if rec.Code != http.StatusBadRequest || errorOf(t, rec) != k.badBody {
				t.Errorf("POST yes = %d %s", rec.Code, rec.Body)
			}
			one := k.url + "/" + id
			put := func(step string, extra map[string]any, want bool) {
				t.Helper()
				v := decode[TeamModelView](t, te.sendJSON(k.owner, "PUT", one, with(extra)), step, http.StatusOK)
				if v.Compaction != want || k.compactionOfEntry(t, id) != want {
					t.Errorf("%s: compaction = %v, want %v", step, v.Compaction, want)
				}
			}
			put("absent keeps", map[string]any{"name": "renamed-" + k.kind}, true)
			put("null keeps", map[string]any{"compaction": nil}, true)
			rec = te.sendJSON(k.owner, "PUT", one, with(map[string]any{"compaction": "yes"}))
			if rec.Code != http.StatusBadRequest || errorOf(t, rec) != k.badEdit {
				t.Errorf("PUT yes = %d %s", rec.Code, rec.Body)
			}
			put("false clears", map[string]any{"compaction": false}, false)
			put("true sets", map[string]any{"compaction": true}, true)

			for i, c := range k.refused {
				window := te.sendJSON(c, "PUT", one, with(map[string]any{"contextWindow": 64_000, "maxOutput": 32_000}))
				got := te.sendJSON(c, "PUT", one, with(map[string]any{"compaction": false}))
				if got.Code < 400 || got.Code != window.Code || got.Body.String() != window.Body.String() {
					t.Errorf("refused[%d] = %d %s, context window gets %d %s", i, got.Code, got.Body, window.Code, window.Body)
				}
			}
			if !k.compactionOfEntry(t, id) {
				t.Error("a refused edit changed compaction")
			}
		})
	}
}

// An edit that changes only compaction is one audit entry, and one that changes
// nothing adds none. An edit of more fields names them all in one entry.
func TestModelCompactionAudit(t *testing.T) {
	t.Parallel()
	te := compactionEnv(t)
	global := decode[ModelAdminView](t, te.sendJSON(te.admin, "POST", modelsURL, map[string]any{"name": "g", "provider": "openai",
		"model": "gpt-g", "apiKey": teamKeyOne}), "POST global", http.StatusCreated)
	team := te.addTeamModel(te.maintainer, te.payments, "own", teamKeyTwo)
	for _, k := range []struct {
		action, url, detail, allDetail string
		c                              *http.Cookie
		body, all                      map[string]any
	}{
		{"model_updated", modelsURL + "/" + global.ID, "g (openai / gpt-g) (compaction off to on)",
			"g2 (openai / gpt-g) (name, context_window none to 64000, max_output none to 32000, compaction on to off)", te.admin,
			map[string]any{"baseURL": "", "compaction": true},
			map[string]any{"baseURL": "", "name": "g2", "contextWindow": 64_000, "maxOutput": 32_000, "compaction": false}},
		{"team_model_updated", teamURL(te.payments, "/models/"+team.ID), "Payments: own (openai / gpt-own) (compaction off to on)",
			"Payments: own2 (openai / gpt-own) (name, context_window none to 64000, max_output none to 32000, compaction on to off)", te.maintainer,
			map[string]any{"compaction": true},
			map[string]any{"name": "own2", "contextWindow": 64_000, "maxOutput": 32_000, "compaction": false}},
	} {
		te.clock.advance(time.Minute)
		wantCode(t, te.sendJSON(k.c, "PUT", k.url, k.body), "PUT on", http.StatusOK)
		wantCode(t, te.sendJSON(k.c, "PUT", k.url, k.body), "PUT again", http.StatusOK)
		if got := auditDetails(te.env, k.action); !slices.Equal(got, []string{k.detail}) {
			t.Errorf("%s = %q, want %q", k.action, got, k.detail)
		}
		te.clock.advance(time.Minute)
		wantCode(t, te.sendJSON(k.c, "PUT", k.url, k.all), "PUT all", http.StatusOK)
		if got := auditDetails(te.env, k.action); !slices.Equal(got, []string{k.detail, k.allDetail}) {
			t.Errorf("%s = %q, want %q then %q", k.action, got, k.detail, k.allDetail)
		}
	}
}
