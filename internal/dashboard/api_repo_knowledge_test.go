package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

const (
	oldImage         = "ghcr.io/gopaytech/pergent:v0.16.0"
	newImage         = "ghcr.io/gopaytech/pergent:v0.17.0"
	imageNeeded      = "Knowledge base needs pergent v0.17.0 or newer"
	noOwnerNote      = "This repository has no owner team, so it uses no source."
	publicNote       = "Knowledge base is off for public repositories"
	noVisibilityNote = "could not check the repository's visibility"
	switchGone       = "reload the page: this source or tool is gone"
	tooManyTools     = "Too many tools are on: switch some off"
	// docLink is what a row of v0.38.0 has.
	docLink = "https://docs.example.com/d/42"
)

// visSource is a fakeSource that also tells a repository's visibility. repo
// is what the last question named, and left the time it had.
type visSource struct {
	*fakeSource
	vis  forge.Visibility
	err  error
	repo string
	left time.Duration
}

func (s *visSource) Visibility(ctx context.Context, repo string) (forge.Visibility, error) {
	s.repo = repo
	if end, ok := ctx.Deadline(); ok {
		s.left = time.Until(end)
	}
	return s.vis, s.err
}

// storedTool is a tool as a source stores it.
func storedTool(name string) knowledge.Tool {
	return knowledge.Tool{Name: name, Description: "Reads a page.", Schema: json.RawMessage(`{"properties":{"id":{"type":"integer"}},"type":"object"}`)}
}

// storedTools are n of them, with names that start with prefix.
func storedTools(prefix string, n int) []knowledge.Tool {
	out := make([]knowledge.Tool, n)
	for i := range out {
		out[i] = storedTool(prefix + strconv.Itoa(i))
	}
	return out
}

// --- without a database ---

// Only a private or an internal repository is read. The platform has 5
// seconds to say which it is, and anything it does not say reads nothing.
func TestRepoKnowledgeVisibility(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	d.sources = syncmap.New[RepoSource](nil)
	for _, tc := range []struct {
		name, instance string
		src            RepoSource
		want           string
	}{
		{"private", "main", &visSource{vis: forge.VisPrivate}, ""},
		{"internal", "main", &visSource{vis: forge.VisInternal}, ""},
		{"public", "main", &visSource{vis: forge.VisPublic}, publicNote},
		{"a failed read", "main", &visSource{vis: forge.VisPrivate, err: errors.New("502")}, noVisibilityNote},
		{"an unknown value", "main", &visSource{vis: "secret"}, noVisibilityNote},
		{"a source that can't tell", "main", newFakeSource(), noVisibilityNote},
		{"an instance with no source", "gone", &visSource{vis: forge.VisPrivate}, noVisibilityNote},
	} {
		d.sources.Set("main", tc.src)
		if got := d.knowledgeVisibilityNote(ctx, settings.Effective{Instance: tc.instance, Project: "acme/payments"}); got != tc.want {
			t.Errorf("%s: note %q, want %q", tc.name, got, tc.want)
		}
		if s, ok := tc.src.(*visSource); ok && tc.instance == "main" && (s.repo != "acme/payments" || s.left <= 0 || s.left > 5*time.Second) {
			t.Errorf("%s: asked about %q with %v left", tc.name, s.repo, s.left)
		}
	}
}

// The page says why nothing is read here, and apart from that that the Job
// image is too old for a review: only of a repository that has a source. As in a
// review, too many tools come before the visibility, and what is off or needs a
// reconnect does not count.
func TestRepoKnowledgeView(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	d.sources = syncmap.New[RepoSource](nil)
	d.sources.Set("main", &visSource{vis: forge.VisPrivate})
	d.sources.Set("open", &visSource{vis: forge.VisPublic})
	team := store.Team{ID: 3, Name: "Payments"}
	sources := []store.KnowledgeSource{{ID: "s1", TeamID: 3, Name: "Docs", Tools: []knowledge.Tool{storedTool("getPage")}}}
	many := []store.KnowledgeSource{{ID: "s1", TeamID: 3, Tools: storedTools("a", 50)}, {ID: "s2", Tools: storedTools("b", 15)}}
	old := []store.KnowledgeSource{many[0], {ID: "s2", Tools: slices.Clone(many[1].Tools)}}
	old[1].Tools[3] = knowledge.Tool{Name: "b3", Patterns: []string{"https://docs.example.com/d/{id}"}}
	for _, tc := range []struct {
		name, image, instance string
		rs                    repoSources
		note, imageNote       string
	}{
		{"no owner team", oldImage, "main", repoSources{}, noOwnerNote, ""},
		{"no source", oldImage, "open", repoSources{team: team}, "", ""},
		{"an old image", oldImage, "main", repoSources{team: team, sources: sources}, "", imageNeeded},
		{"no image", "", "main", repoSources{team: team, sources: sources}, "", imageNeeded},
		{"a new image", newImage, "main", repoSources{team: team, sources: sources}, "", ""},
		{"public, an old image", oldImage, "open", repoSources{team: team, sources: sources}, publicNote, imageNeeded},
		{"65 tools", newImage, "main", repoSources{team: team, sources: many}, tooManyTools, ""},
		{"65 tools, public, an old image", oldImage, "open", repoSources{team: team, sources: many}, tooManyTools, imageNeeded},
		{"65 tools, one off", newImage, "main", repoSources{team: team, sources: many, off: knowledge.Off{{Source: "s2", Tool: "b3"}: true}}, "", ""},
		{"65 tools, a source off", newImage, "open", repoSources{team: team, sources: many, off: knowledge.Off{{Source: "s2"}: true}}, publicNote, ""},
		{"65 tools, one needs a reconnect", newImage, "main", repoSources{team: team, sources: old}, "", ""},
	} {
		d.cfg.Jobs.Image = tc.image
		v := d.describeRepoKnowledge(ctx, settings.Effective{Instance: tc.instance, Project: "acme/payments"}, tc.rs, true)
		if v.Note != tc.note || v.ImageNote != tc.imageNote || !v.CanEdit || v.Sources == nil || len(v.Sources) != len(tc.rs.sources) {
			t.Errorf("%s: %+v, want the notes %q and %q", tc.name, v, tc.note, tc.imageNote)
		}
		for i, k := range v.Sources {
			if want := tc.rs.sources[i].ID == "s2" && !tc.rs.sources[i].Tools[3].Ready(); k.Reconnect != want {
				t.Errorf("%s: source %s: reconnect %v, want %v", tc.name, k.ID, k.Reconnect, want)
			}
		}
	}
}

// A save names one switch and its new value, with all 3 fields.
func TestRepoKnowledgeInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body   string
		sw     knowledge.Switch
		on, ok bool
	}{
		{body: `{"source":"own","tool":"","on":false}`, sw: knowledge.Switch{Source: "own"}, ok: true},
		{body: `{"source":"own","tool":"getPage","on":true}`, sw: knowledge.Switch{Source: "own", Tool: "getPage"}, on: true, ok: true},
		{body: `{}`},
		{body: `null`},
		{body: `{"tool":"","on":true}`},
		{body: `{"source":"own","on":true}`},
		{body: `{"source":"own","tool":""}`},
		{body: `{"source":null,"tool":"","on":true}`},
		{body: `{"source":"own","tool":null,"on":true}`},
		{body: `{"source":"own","tool":"","on":null}`},
	} {
		var in RepoKnowledgeInput
		if err := decodeStrict(httptest.NewRequest("PUT", "/", strings.NewReader(tc.body)), &in); err != nil {
			t.Errorf("%s: %v", tc.body, err)
			continue
		}
		if sw, on, ok := switchInput(in); sw != tc.sw || on != tc.on || ok != tc.ok {
			t.Errorf("%s: %+v, %v, %v; want %+v, %v, %v", tc.body, sw, on, ok, tc.sw, tc.on, tc.ok)
		}
	}
}

// A save takes only the sources that apply and their tools, and the audit log
// names what went off and on, a team's source after the name of the team.
func TestRepoKnowledgeSwitches(t *testing.T) {
	t.Parallel()
	sources := []store.KnowledgeSource{
		{ID: "own", TeamID: 3, Name: "Docs", Tools: []knowledge.Tool{{Name: "getPage"}, {Name: "getSpace"}}},
		{ID: "global", Name: "Wiki", Tools: []knowledge.Tool{{Name: "getPage"}}},
	}
	shown := []knowledge.Switch{{Source: "own"}, {Source: "own", Tool: "getPage"}, {Source: "own", Tool: "getSpace"},
		{Source: "global"}, {Source: "global", Tool: "getPage"}}
	if got := shownSwitches(sources); !slices.Equal(got, shown) {
		t.Errorf("shownSwitches = %v, want %v", got, shown)
	}

	page := knowledge.Switch{Source: "own", Tool: "getPage"}
	wiki := knowledge.Switch{Source: "global"}
	gone := knowledge.Switch{Source: "own", Tool: "noLongerOffered"}
	for _, tc := range []struct {
		name          string
		before, after knowledge.Off
		want          string
	}{
		{"off", nil, knowledge.Off{page: true, wiki: true}, "off: Payments: Docs tool=getPage, Wiki"},
		{"on", knowledge.Off{page: true, wiki: true}, knowledge.Off{}, "on: Payments: Docs tool=getPage, Wiki"},
		{"both", knowledge.Off{page: true}, knowledge.Off{{Source: "own"}: true}, "off: Payments: Docs; on: Payments: Docs tool=getPage"},
		{"no change", knowledge.Off{wiki: true}, knowledge.Off{wiki: true}, ""},
		{"a tool that is gone", knowledge.Off{gone: true}, knowledge.Off{}, ""},
	} {
		if got := switchChanges(sources, store.Team{ID: 3, Name: "Payments"}, tc.before, tc.after); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A run's page has no knowledge for a run that has neither a row nor a note.
func TestRunKnowledgeRows(t *testing.T) {
	t.Parallel()
	if got := runKnowledgeView(nil, ""); got != nil {
		t.Errorf("neither = %+v, want null", got)
	}
	if got, want := runKnowledgeView(nil, publicNote), (&RunKnowledgeView{Note: publicNote, Calls: []RunKnowledgeCallView{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("a note alone = %+v, want %+v", got, want)
	}
	rows := []knowledge.Row{
		{SourceID: "s1", Source: "Docs", Tool: "search", Arguments: `{"q":"refunds"}`, Result: knowledge.Searched, Chars: 90, ReadAt: time.Now()},
		{SourceID: "s1", Source: "Docs", Tool: "getPage", Arguments: `{"id":42}`, Name: "Refunds PRD", Result: knowledge.ResultRead, Chars: 7,
			Reason: "The description names it.", ReadAt: time.Now()},
		{Link: "https://docs.example.com/other", Result: knowledge.ResultOverLimit, Reason: "why"},
	}
	want := &RunKnowledgeView{Calls: []RunKnowledgeCallView{
		{Source: "Docs", Tool: "search", Arguments: `{"q":"refunds"}`, Result: "searched", Chars: 90},
		{Source: "Docs", Tool: "getPage", Arguments: `{"id":42}`, Name: "Refunds PRD", Result: "read", Chars: 7, Reason: "The description names it."},
		{Link: "https://docs.example.com/other", Result: "over_limit", Reason: "why"},
	}}
	if got := runKnowledgeView(rows, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("rows = %+v\nwant %+v", got, want)
	}
}

// --- with a database ---

// visibility makes the platform of "main" answer vis or err.
func (e *env) visibility(vis forge.Visibility, err error) {
	e.sources.Set("main", &visSource{fakeSource: e.src["main"], vis: vis, err: err})
}

// storeSource stores a source as a Save would and returns its ID: of team, or
// with 0 a global one for teams. A source stored later has a later time.
func (te *teamsEnv) storeSource(team int64, name, address string, teams ...int64) string {
	te.t.Helper()
	id, err := te.st.CreateKnowledgeSource(ctx, store.KnowledgeSource{TeamID: team, Name: name, Description: "The " + name + " pages",
		URL: address, HeaderName: "Authorization", HeaderSealed: te.d.Auth.box.Seal([]byte(docsToken)),
		Tools: []knowledge.Tool{storedTool("getPage")}, Teams: teams, CreatedAt: te.clock.now(), UpdatedAt: te.clock.now()})
	if err != nil {
		te.t.Fatal(err)
	}
	te.clock.advance(time.Second)
	return id
}

func repoKnowledgeURL(project string) string {
	return "/api/repositories/main/" + project + "/knowledge"
}

func (te *teamsEnv) repoKnowledge(c *http.Cookie, target string) RepoKnowledgeView {
	te.t.Helper()
	return decode[RepoKnowledgeView](te.t, te.get(c, target), "GET "+target, http.StatusOK)
}

// repoTest is a Test of testText on the repository of base.
func (te *teamsEnv) repoTest(c *http.Cookie, base string) KnowledgeTestView {
	te.t.Helper()
	return decode[KnowledgeTestView](te.t, te.sendJSON(c, "POST", base+"/test", RepoKnowledgeTestInput{Text: testText}), "Test on "+base, http.StatusOK)
}

// turn saves one switch of a repository; tool "" is the whole source.
func (te *teamsEnv) turn(c *http.Cookie, base, source, tool string, on bool) *httptest.ResponseRecorder {
	te.t.Helper()
	return te.sendJSON(c, "PUT", base, RepoKnowledgeInput{Source: &source, Tool: &tool, On: &on})
}

func (te *teamsEnv) knowledgeOff(project string) knowledge.Off {
	te.t.Helper()
	off, err := te.st.KnowledgeOff(ctx, "main", project)
	if err != nil {
		te.t.Fatal(err)
	}
	return off
}

// A repository uses the sources of its owner team, the team's own first, and
// no source of another team that it is in. Anyone who sees it reads them,
// without the URL of a source.
func TestRepoKnowledge(t *testing.T) {
	t.Parallel()
	te := newTeamsEnvWith(t, func(c *config.Config) { c.Jobs.Image = oldImage })
	payments, widgets := repoKnowledgeURL("acme/payments"), repoKnowledgeURL("acme/widgets")

	// With no source there is nothing to read, so the note is empty, also for
	// a public repository.
	te.visibility(forge.VisPublic, nil)
	want := RepoKnowledgeView{Team: &TeamRef{ID: te.widgets, Name: "Widgets"}, CanEdit: true, Sources: []RepoKnowledgeSourceView{}}
	if got := te.repoKnowledge(te.otherMaintainer, widgets); !reflect.DeepEqual(got, want) {
		t.Errorf("an owner team with no source = %+v\nwant %+v", got, want)
	}

	te.visibility(forge.VisPrivate, nil)
	te.cfg.Jobs.Image = newImage
	const address = "https://kb.example.com/PATH-88"
	// The global one is the older one, and still comes second.
	wiki := te.storeSource(0, "Wiki", address, te.payments)
	docs := te.storeSource(te.payments, "Docs", address)
	te.storeSource(te.widgets, "Widgets docs", address)
	te.storeSource(0, "Widgets wiki", address, te.widgets)

	source := func(id, name string, global bool) RepoKnowledgeSourceView {
		return RepoKnowledgeSourceView{ID: id, Name: name, Description: "The " + name + " pages", Global: global, On: true,
			Tools: []RepoKnowledgeToolView{{Name: "getPage", Description: "Reads a page.", On: true}}}
	}
	for who, tc := range map[string]struct {
		c       *http.Cookie
		canEdit bool
	}{"a viewer": {te.viewer, false}, "a maintainer": {te.maintainer, true}, "an admin": {te.admin, true}} {
		want := RepoKnowledgeView{Team: &TeamRef{ID: te.payments, Name: "Payments"}, CanEdit: tc.canEdit,
			Sources: []RepoKnowledgeSourceView{source(docs, "Docs", false), source(wiki, "Wiki", true)}}
		rec := te.get(tc.c, payments)
		if got := decode[RepoKnowledgeView](t, rec, who, http.StatusOK); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v\nwant %+v", who, got, want)
		}
		for _, hidden := range []string{"kb.example.com", "PATH-88", "Authorization", docsSecret} {
			if strings.Contains(rec.Body.String(), hidden) {
				t.Errorf("%s reads %q: %s", who, hidden, rec.Body)
			}
		}
	}

	te.cfg.Jobs.Image = oldImage
	if v := te.repoKnowledge(te.viewer, payments); v.Note != "" || v.ImageNote != imageNeeded || len(v.Sources) != 2 {
		t.Errorf("an old image = %+v", v)
	}

	want = RepoKnowledgeView{Note: noOwnerNote, CanEdit: true, Sources: []RepoKnowledgeSourceView{}}
	if got := te.repoKnowledge(te.admin, "/api/repositories/gh/acme/widgets/knowledge"); !reflect.DeepEqual(got, want) {
		t.Errorf("no owner team = %+v\nwant %+v", got, want)
	}
}

// A public repository, and one whose visibility can't be read, reads nothing
// and asks no server.
func TestRepoKnowledgePublic(t *testing.T) {
	t.Parallel()
	te, s, _ := newTestEnv(t, nil)
	model := (&lookupModel{}).start(t)
	te.modelAt(0, "global", model.url)
	base := repoKnowledgeURL("acme/payments")

	for _, tc := range []struct {
		name, note string
		set        func()
	}{
		{"public", publicNote, func() { te.visibility(forge.VisPublic, nil) }},
		{"a failed read", noVisibilityNote, func() { te.visibility("", errors.New("502 from the platform")) }},
		{"a platform that can't tell", noVisibilityNote, func() { te.sources.Set("main", te.src["main"]) }},
	} {
		tc.set()
		if v := te.repoKnowledge(te.maintainer, base); v.Note != tc.note || len(v.Sources) != 1 {
			t.Errorf("%s: %+v, want the note %q and the source", tc.name, v, tc.note)
		}
		wantView(t, tc.name+": Test", te.repoTest(te.maintainer, base), noteView(tc.note))
	}
	if n := asked(s) + model.requests(); n != 0 {
		t.Errorf("the server and the model got %d requests", n)
	}
	if got := auditDetails(te.env, "knowledge_tested"); !slices.Equal(got, []string{"no call", "no call", "no call"}) {
		t.Errorf("knowledge_tested = %q", got)
	}

	te.visibility(forge.VisInternal, nil)
	if v := te.repoKnowledge(te.maintainer, base); v.Note != "" {
		t.Errorf("internal: note %q", v.Note)
	}
	wantView(t, "internal: Test", te.repoTest(te.maintainer, base), readView("global"))
	if called(s) != 1 {
		t.Errorf("internal: %d tools were called, want 1", called(s))
	}
}

// A switch is stored and shown, also for a repository of the config file. The
// switches that the page does not show stay, with no audit text.
func TestRepoKnowledgeSwitch(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.visibility(forge.VisPrivate, nil)
	const address = "https://kb.example.com/mcp"
	docs := te.storeSource(te.payments, "Docs", address)
	wiki := te.storeSource(0, "Wiki", address, te.payments)
	// Docs has no tool of this name.
	te.exec(`UPDATE knowledge_sources SET tools = replace(tools::text, 'getPage', 'getSpace')::jsonb WHERE id = $1`, wiki)
	parked := te.storeSource(0, "Parked", address, te.widgets)
	other := te.storeSource(te.widgets, "Other", address)
	// Switches that the page does not show: of a source that is not assigned,
	// and of a tool that Docs does not offer now.
	hidden := []knowledge.Switch{{Source: parked}, {Source: docs, Tool: "getOld"}}
	if _, _, err := te.st.SetKnowledgeOff(ctx, "main", "acme/payments", hidden, knowledge.Off{hidden[0]: true, hidden[1]: true}); err != nil {
		t.Fatal(err)
	}
	base := repoKnowledgeURL("acme/payments")
	switches := func(v RepoKnowledgeView) map[string]bool {
		out := map[string]bool{}
		for _, k := range v.Sources {
			out[k.Name] = k.On
			for _, tool := range k.Tools {
				out[k.Name+"/"+tool.Name] = tool.On
			}
		}
		return out
	}
	put := func(c *http.Cookie, what string, want map[string]bool, source, tool string, on bool) {
		t.Helper()
		v := decode[RepoKnowledgeView](t, te.turn(c, base, source, tool, on), what, http.StatusOK)
		if got := switches(v); !maps.Equal(got, want) {
			t.Errorf("%s: shown %v, want %v", what, got, want)
		}
		if got := switches(te.repoKnowledge(te.viewer, base)); !maps.Equal(got, want) {
			t.Errorf("%s: read again %v, want %v", what, got, want)
		}
	}
	wantStored := func(what string, want ...knowledge.Switch) {
		t.Helper()
		off := knowledge.Off{}
		for _, sw := range append(want, hidden...) {
			off[sw] = true
		}
		if got := te.knowledgeOff("acme/payments"); !maps.Equal(got, off) {
			t.Errorf("%s: stored %v, want %v", what, got, off)
		}
	}
	wantAudit := func(what string, want ...string) {
		t.Helper()
		if got := auditDetails(te.env, "knowledge_repo_changed"); !slices.Equal(got, want) {
			t.Errorf("%s: knowledge_repo_changed = %q\nwant %q", what, got, want)
		}
	}
	page, source := knowledge.Switch{Source: docs, Tool: "getPage"}, knowledge.Switch{Source: wiki}

	put(te.maintainer, "a tool off", map[string]bool{"Docs": true, "Docs/getPage": false, "Wiki": true, "Wiki/getSpace": true},
		docs, "getPage", false)
	wantStored("a tool off", page)
	one := "off: Payments: Docs tool=getPage"
	wantAudit("a tool off", one)
	state := map[string]bool{"Docs": true, "Docs/getPage": false, "Wiki": false, "Wiki/getSpace": true}
	put(te.maintainer, "a source off", state, wiki, "", false)
	wantStored("a source off", page, source)
	two := "off: Wiki"
	wantAudit("a source off", one, two)
	put(te.maintainer, "the same again", state, wiki, "", false)
	wantAudit("the same again", one, two)

	// An admin switches Docs off after the maintainer read the page. The
	// maintainer's next switch leaves it so.
	put(te.admin, "another person", map[string]bool{"Docs": false, "Docs/getPage": false, "Wiki": false, "Wiki/getSpace": true},
		docs, "", false)
	put(te.maintainer, "a tool on", map[string]bool{"Docs": false, "Docs/getPage": true, "Wiki": false, "Wiki/getSpace": true},
		docs, "getPage", true)
	wantStored("a tool on", knowledge.Switch{Source: docs}, source)
	three, four := "off: Payments: Docs", "on: Payments: Docs tool=getPage"
	wantAudit("a tool on", one, two, three, four)

	for name, sw := range map[string]knowledge.Switch{
		"a source that is not assigned": {Source: parked},
		"another team's source":         {Source: other},
		"an unknown source":             {Source: "no-such-source"},
		"an unknown tool":               {Source: docs, Tool: "deletePage"},
		"a tool not offered now":        {Source: docs, Tool: "getOld"},
		"a tool of another source":      {Source: docs, Tool: "getSpace"},
		"a tool with no source":         {Tool: "getPage"},
	} {
		wantRefused(t, te.turn(te.maintainer, base, sw.Source, sw.Tool, false), name, http.StatusBadRequest, switchGone)
	}
	for _, body := range []string{`{}`, `{"source":"x","tool":""}`, `{"source":"x","tool":"","on":null}`, `{"off":[]}`,
		`{"source":"x","tool":"","on":true,"off":[]}`, `[]`} {
		wantRefused(t, te.send(te.maintainer, "PUT", base, body), body, http.StatusBadRequest,
			`the body must be {"source": ..., "tool": ..., "on": ...}`)
	}
	wantStored("after the refused ones", knowledge.Switch{Source: docs}, source)
	wantAudit("after the refused ones", one, two, three, four)

	put(te.maintainer, "a source on", map[string]bool{"Docs": true, "Docs/getPage": true, "Wiki": false, "Wiki/getSpace": true},
		docs, "", true)
	put(te.maintainer, "all on", map[string]bool{"Docs": true, "Docs/getPage": true, "Wiki": true, "Wiki/getSpace": true},
		wiki, "", true)
	wantStored("all on")
	wantAudit("all on", one, two, three, four, "on: Payments: Docs", "on: Wiki")
	for _, entry := range te.auditEntries() {
		if entry.Action == "knowledge_repo_changed" && (entry.Instance != "main" || entry.Project != "acme/payments") {
			t.Errorf("the entry is on %s/%s", entry.Instance, entry.Project)
		}
	}
}

// An admin and a maintainer of the owner team switch and test. Anyone else who
// sees the repository only reads, and who does not see it gets 404.
func TestRepoKnowledgeRoles(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.visibility(forge.VisPrivate, nil)
	te.storeProjects("acme/payments")
	model := (&lookupModel{}).start(t)
	te.modelAt(0, "global", model.url)
	s := docsServer()
	docs := te.storeSource(te.payments, "Docs", s.Start(t))
	base := repoKnowledgeURL("acme/payments")
	const hidden = "/api/repositories/gh/acme/widgets/knowledge" // no team covers it yet
	const refusal = "only admins and maintainers of the repository's owner team change its knowledge base"
	body := RepoKnowledgeTestInput{Text: testText}

	for who, c := range map[string]*http.Cookie{
		"a viewer": te.viewer, "a maintainer of another team": te.otherMaintainer, "a viewer of another team": te.other,
	} {
		if v := te.repoKnowledge(c, base); v.CanEdit || len(v.Sources) != 1 {
			t.Errorf("%s: %+v", who, v)
		}
		wantRefused(t, te.turn(c, base, docs, "", false), who+" switches", http.StatusForbidden, refusal)
		wantRefused(t, te.sendJSON(c, "POST", base+"/test", body), who+" tests", http.StatusForbidden, refusal)
	}
	for who, c := range map[string]*http.Cookie{"a viewer": te.viewer, "a maintainer": te.maintainer, "another maintainer": te.otherMaintainer} {
		wantCode(t, te.get(c, hidden), who+" reads an unseen repository", http.StatusNotFound)
		wantCode(t, te.turn(c, hidden, docs, "", false), who+" switches an unseen repository", http.StatusNotFound)
		wantCode(t, te.sendJSON(c, "POST", hidden+"/test", body), who+" tests an unseen repository", http.StatusNotFound)
	}
	if n := asked(s) + model.requests(); n != 0 {
		t.Errorf("the refused requests sent %d requests to the server and the model", n)
	}
	if off := te.knowledgeOff("acme/payments"); len(off) != 0 {
		t.Errorf("a refused write switched %v off", off)
	}
	if got := len(auditDetails(te.env, "knowledge_tested")) + len(auditDetails(te.env, "knowledge_repo_changed")); got != 0 {
		t.Errorf("%d audit entries for refused requests", got)
	}

	decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, docs, "", false), "a maintainer switches", http.StatusOK)
	decode[RepoKnowledgeView](t, te.turn(te.admin, base, docs, "", true), "an admin switches", http.StatusOK)
	wantView(t, "a maintainer tests", te.repoTest(te.maintainer, base), readView("global"))
	wantView(t, "an admin tests", te.repoTest(te.admin, base), readView("global"))

	wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", RepoKnowledgeTestInput{Text: " \n"}), "Test of no text", http.StatusBadRequest, badTestText)
	wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", RepoKnowledgeTestInput{Text: strings.Repeat("a", 16<<10+1)}), "Test of a long text",
		http.StatusBadRequest, badTestText)
	release, ok := te.d.startModelTest(te.accountID("maintainer@example.com"))
	if !ok {
		t.Fatal("a test is still marked as running")
	}
	wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", body), "a second test", http.StatusTooManyRequests, testRunning)
	release()

	// With no owner team there is nothing to switch. A maintainer who sees the
	// repository reads why, and so does the page.
	te.team("Hub", []store.TeamMember{{AccountID: te.accountID("maintainer@example.com"), Role: store.RoleMaintainer}},
		store.TeamRepo{Instance: "gh", Project: "acme/widgets"})
	if v := te.repoKnowledge(te.maintainer, hidden); v.CanEdit || v.Note != noOwnerNote {
		t.Errorf("a maintainer with no owner team reads %+v", v)
	}
	wantRefused(t, te.turn(te.maintainer, hidden, docs, "", true), "a maintainer switches with no owner team", http.StatusForbidden, noOwnerNote)
	wantRefused(t, te.sendJSON(te.maintainer, "POST", hidden+"/test", body), "a maintainer tests with no owner team", http.StatusForbidden, noOwnerNote)
	wantRefused(t, te.turn(te.admin, hidden, docs, "", true), "an admin switches with no owner team", http.StatusBadRequest, switchGone)
	wantView(t, "an admin tests with no owner team", te.repoTest(te.admin, hidden), noteView(noOwnerNote))
}

// The page says that too many tools are on until enough are switched off, and
// again when one comes back. The answer of the switch says it too.
func TestRepoTooManyTools(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.visibility(forge.VisPrivate, nil)
	var ids []string
	for _, n := range []int{50, 15} {
		id, err := te.st.CreateKnowledgeSource(ctx, store.KnowledgeSource{TeamID: te.payments, Name: strconv.Itoa(n) + " tools", URL: "https://kb.example.com/mcp",
			HeaderName: "Authorization", HeaderSealed: te.d.Auth.box.Seal([]byte(docsToken)), Tools: storedTools("tool", n),
			CreatedAt: te.clock.now(), UpdatedAt: te.clock.now()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	base := repoKnowledgeURL("acme/payments")
	if v := te.repoKnowledge(te.viewer, base); v.Note != tooManyTools || len(v.Sources) != 2 {
		t.Errorf("65 tools = %+v, want the note", v)
	}
	for _, tc := range []struct {
		what, source, tool string
		on                 bool
		note               string
	}{
		{"a tool off", ids[0], "tool3", false, ""},
		{"the tool on", ids[0], "tool3", true, tooManyTools},
		{"a source off", ids[1], "", false, ""},
		{"the source on", ids[1], "", true, tooManyTools},
	} {
		v := decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, tc.source, tc.tool, tc.on), tc.what, http.StatusOK)
		if v.Note != tc.note {
			t.Errorf("%s: note %q, want %q", tc.what, v.Note, tc.note)
		}
		if again := te.repoKnowledge(te.viewer, base); again.Note != tc.note {
			t.Errorf("%s, read again: note %q, want %q", tc.what, again.Note, tc.note)
		}
	}
}

// A review's page lists the calls of its run in order, and why nothing was read,
// with no ID and no URL of a source. Only an admin reads the exact error that the
// note hides.
func TestRunKnowledgeView(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	docs := te.storeSource(te.payments, "Docs", "https://kb.example.com/PATH-88")
	const (
		noAccess = "No doc was read: the author has no write access"
		general  = "No doc was read: the model did not answer"
		exact    = "No doc was read: the model refused the key (HTTP 401)"
		nothing  = "The lookup found nothing to read in the description"
	)
	number := int64(0)
	add := func(rows []knowledge.Row, note string, rec *store.LookupRecord) string {
		t.Helper()
		number++
		run := te.addRun(runFix{project: "acme/payments", number: number, head: "a" + strconv.FormatInt(number, 10)})
		if err := te.st.SetRunKnowledge(ctx, run, rows, note, rec); err != nil {
			t.Fatal(err)
		}
		return run
	}
	now := te.clock.now()
	row := func(tool, arguments, name string, result knowledge.Result, chars int, reason string) knowledge.Row {
		return knowledge.Row{SourceID: docs, Source: "Docs", Tool: tool, Arguments: arguments, Name: name, Result: result, Chars: chars, Reason: reason, ReadAt: now}
	}
	calls := add([]knowledge.Row{
		row("search", `{"q":"refunds"}`, "", knowledge.Searched, 90, ""),
		row("getPage", `{"id":42}`, "Refunds PRD", knowledge.ResultRead, 57, "The description names it."),
		row("getPage", `{"id":7}`, "", knowledge.ResultFailed, 0, "the server said: no such page"),
	}, "", &store.LookupRecord{Key: "k", Ended: true, At: now})
	callViews := &RunKnowledgeView{Calls: []RunKnowledgeCallView{
		{Source: "Docs", Tool: "search", Arguments: `{"q":"refunds"}`, Result: "searched", Chars: 90},
		{Source: "Docs", Tool: "getPage", Arguments: `{"id":42}`, Name: "Refunds PRD", Result: "read", Chars: 57, Reason: "The description names it."},
		{Source: "Docs", Tool: "getPage", Arguments: `{"id":7}`, Result: "failed", Reason: "the server said: no such page"},
	}}
	oldRow := row("getPage", "", "42", knowledge.ResultRead, 57, "")
	oldRow.Link = docLink
	old := add([]knowledge.Row{oldRow, {Link: "https://docs.example.com/other", Result: knowledge.ResultIgnored}}, "", nil)
	oldViews := &RunKnowledgeView{Calls: []RunKnowledgeCallView{
		{Link: docLink, Source: "Docs", Tool: "getPage", Name: "42", Result: "read", Chars: 57},
		{Link: "https://docs.example.com/other", Result: "ignored"},
	}}
	note := func(text string) *RunKnowledgeView {
		return &RunKnowledgeView{Note: text, Calls: []RunKnowledgeCallView{}}
	}

	for _, tc := range []struct {
		name          string
		run           string
		viewer, admin *RunKnowledgeView
	}{
		{"calls", calls, callViews, callViews},
		{"links of an old run", old, oldViews, oldViews},
		{"a note with no lookup", add(nil, noAccess, nil), note(noAccess), note(noAccess)},
		{"a lookup that hides nothing", add(nil, nothing, &store.LookupRecord{Key: "k", Ended: true, At: now}), note(nothing), note(nothing)},
		{"a hidden error", add(nil, general, &store.LookupRecord{Key: "k", AdminNote: exact, At: now}), note(general), note(exact)},
		{"neither", add(nil, "", nil), nil, nil},
	} {
		for who, c := range map[string]struct {
			cookie *http.Cookie
			want   *RunKnowledgeView
		}{"a viewer": {te.viewer, tc.viewer}, "a maintainer": {te.maintainer, tc.viewer}, "an admin": {te.admin, tc.admin}} {
			rec := te.get(c.cookie, "/api/runs/"+tc.run)
			if got := decode[RunDetailView](t, rec, tc.name, http.StatusOK).Knowledge; !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s, %s: knowledge = %+v\nwant %+v", tc.name, who, got, c.want)
			}
			for _, hidden := range []string{docs, "kb.example.com", "PATH-88"} {
				if strings.Contains(rec.Body.String(), hidden) {
					t.Errorf("%s: the page holds %q: %s", tc.name, hidden, rec.Body)
				}
			}
			if tc.viewer == nil && !strings.Contains(rec.Body.String(), `"knowledge":null`) {
				t.Errorf("%s: %s", tc.name, rec.Body)
			}
			if who != "an admin" && strings.Contains(rec.Body.String(), "HTTP 401") {
				t.Errorf("%s: %s reads the exact error: %s", tc.name, who, rec.Body)
			}
		}
	}
}
