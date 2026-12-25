package dashboard

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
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

// pagesTool is getPage as a source stores it, for the links of
// https://docs.example.com/{path}/{id}.
func pagesTool(path string) knowledge.Tool {
	return knowledge.Tool{Name: "getPage", Description: "Reads a page.", Patterns: []string{"https://docs.example.com/" + path + "/{id}"},
		Inputs: map[string]knowledge.Input{"id": {Text: "{id}", Type: "integer"}}}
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
// image is too old for a review: only of a repository that has a source.
func TestRepoKnowledgeView(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	d.sources = syncmap.New[RepoSource](nil)
	d.sources.Set("main", &visSource{vis: forge.VisPrivate})
	d.sources.Set("open", &visSource{vis: forge.VisPublic})
	team := store.Team{ID: 3, Name: "Payments"}
	sources := []store.KnowledgeSource{{ID: "s1", TeamID: 3, Name: "Docs", Tools: []knowledge.Tool{{Name: "getPage"}}}}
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
	} {
		d.cfg.Jobs.Image = tc.image
		v := d.describeRepoKnowledge(ctx, settings.Effective{Instance: tc.instance, Project: "acme/payments"}, tc.rs, true)
		if v.Note != tc.note || v.ImageNote != tc.imageNote || !v.CanEdit || v.Sources == nil || len(v.Sources) != len(tc.rs.sources) {
			t.Errorf("%s: %+v, want the notes %q and %q", tc.name, v, tc.note, tc.imageNote)
		}
	}
}

// What a repository's Test reads: as a review would, with its switches. A
// server is asked only for a link that is read. The Job image doesn't count, so
// a source can be set up before the image is changed.
func TestRepoKnowledgeRead(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	d.cfg.Jobs.Image = oldImage
	s := docsServer()
	address := s.Start(t)
	source := func(url string) []knowledge.Source {
		return []knowledge.Source{{ID: "s1", Name: "Docs", URL: url, HeaderName: "Authorization", HeaderValue: docsToken,
			Tools: []knowledge.Tool{pagesTool("d")}}}
	}
	matched := knowledge.Row{Source: "Docs", SourceID: "s1", Tool: "getPage", Name: "42", Link: docLink}
	with := func(result knowledge.Result, reason string, chars int) knowledge.Row {
		row := matched
		row.Result, row.Reason, row.Chars = result, reason, chars
		return row
	}
	const other = "https://docs.example.com/other"
	for _, tc := range []struct {
		name    string
		sources []knowledge.Source
		off     knowledge.Off
		note    string
		link    string
		view    mcp.View
		want    knowledge.Row // Reason: its start
		text    string
		asks    bool
	}{
		{"a page", source(address), nil, "", docLink, mcp.ViewSaved, with(knowledge.ResultRead, "", len(docText)), docText, true},
		{"the tool is off", source(address), knowledge.Off{{Source: "s1", Tool: "getPage"}: true}, "", docLink, mcp.ViewSaved,
			with(knowledge.ResultOff, "", 0), "", false},
		{"the source is off", source(address), knowledge.Off{{Source: "s1"}: true}, "", docLink, mcp.ViewSaved,
			with(knowledge.ResultOff, "", 0), "", false},
		{"no source covers the link", source(address), nil, "", other, mcp.ViewSaved,
			knowledge.Row{Link: other, Result: knowledge.ResultIgnored}, "", false},
		{"no source", nil, nil, "", docLink, mcp.ViewSaved, knowledge.Row{Link: docLink, Result: knowledge.ResultIgnored}, "", false},
		{"nothing is read here", source(address), nil, publicNote, docLink, mcp.ViewAdmin,
			knowledge.Row{Link: docLink, Result: knowledge.ResultOff, Reason: publicNote}, "", false},
		{"no server, maintainer", source(closedAddress), nil, "", docLink, mcp.ViewSaved,
			with(knowledge.ResultFailed, "no MCP server answered at this address", 0), "", false},
		{"no server, admin", source(closedAddress), nil, "", docLink, mcp.ViewAdmin,
			with(knowledge.ResultFailed, "cannot reach the server: ", 0), "", false},
	} {
		before := asked(s)
		row, text := d.testRepoLink(ctx, tc.sources, tc.off, tc.note, tc.link, tc.view)
		reason := row.Reason
		if tc.view == mcp.ViewAdmin && strings.HasPrefix(reason, tc.want.Reason) {
			reason = tc.want.Reason
		}
		row.Reason, row.ReadAt = reason, time.Time{}
		if row != tc.want || text != tc.text {
			t.Errorf("%s: %+v, %q\nwant %+v, %q", tc.name, row, text, tc.want, tc.text)
		}
		if got := asked(s) > before; got != tc.asks {
			t.Errorf("%s: the server was asked: %v, want %v", tc.name, got, tc.asks)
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

// A run's page has no knowledge for a run that has neither a link nor a note.
func TestRunKnowledgeRows(t *testing.T) {
	t.Parallel()
	if got := runKnowledgeView(nil, ""); got != nil {
		t.Errorf("neither = %+v, want null", got)
	}
	if got, want := runKnowledgeView(nil, publicNote), (&RunKnowledgeView{Note: publicNote, Links: []RunKnowledgeLinkView{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("a note alone = %+v, want %+v", got, want)
	}
	rows := []knowledge.Row{
		{Link: docLink, SourceID: "s1", Source: "Docs", Tool: "getPage", Name: "42", Result: knowledge.ResultRead, Chars: 7, ReadAt: time.Now()},
		{Link: "https://docs.example.com/other", Result: knowledge.ResultOverLimit, Reason: "why"},
	}
	want := &RunKnowledgeView{Links: []RunKnowledgeLinkView{
		{Link: docLink, Source: "Docs", Tool: "getPage", Name: "42", Result: "read", Chars: 7},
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
func (te *teamsEnv) storeSource(team int64, name, path, address string, teams ...int64) string {
	te.t.Helper()
	id, err := te.st.CreateKnowledgeSource(ctx, store.KnowledgeSource{TeamID: team, Name: name, Description: "The " + name + " pages",
		URL: address, HeaderName: "Authorization", HeaderSealed: te.d.Auth.box.Seal([]byte(docsToken)),
		Tools: []knowledge.Tool{pagesTool(path)}, Teams: teams, CreatedAt: te.clock.now(), UpdatedAt: te.clock.now()})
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

// repoTest is a Test of link on the repository of base, without the time it
// took.
func (te *teamsEnv) repoTest(c *http.Cookie, base, link string) KnowledgeTestView {
	te.t.Helper()
	v := decode[KnowledgeTestView](te.t, te.sendJSON(c, "POST", base+"/test", map[string]any{"link": link}), "Test "+link, http.StatusOK)
	v.MS = 0
	return v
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
	wiki := te.storeSource(0, "Wiki", "w", address, te.payments)
	docs := te.storeSource(te.payments, "Docs", "d", address)
	te.storeSource(te.widgets, "Widgets docs", "x", address)
	te.storeSource(0, "Widgets wiki", "y", address, te.widgets)

	source := func(id, name, path string, global bool) RepoKnowledgeSourceView {
		return RepoKnowledgeSourceView{ID: id, Name: name, Description: "The " + name + " pages", Global: global, On: true,
			Tools: []RepoKnowledgeToolView{{Name: "getPage", Description: "Reads a page.", Patterns: []string{"https://docs.example.com/" + path + "/{id}"}, On: true}}}
	}
	for who, tc := range map[string]struct {
		c       *http.Cookie
		canEdit bool
	}{"a viewer": {te.viewer, false}, "a maintainer": {te.maintainer, true}, "an admin": {te.admin, true}} {
		want := RepoKnowledgeView{Team: &TeamRef{ID: te.payments, Name: "Payments"}, CanEdit: tc.canEdit,
			Sources: []RepoKnowledgeSourceView{source(docs, "Docs", "d", false), source(wiki, "Wiki", "w", true)}}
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
	te := newTeamsEnv(t)
	s := docsServer()
	te.storeSource(te.payments, "Docs", "d", s.Start(t))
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
		if got, want := te.repoTest(te.maintainer, base, docLink), (KnowledgeTestView{Result: "off", Reason: tc.note}); got != want {
			t.Errorf("%s: Test = %+v, want %+v", tc.name, got, want)
		}
	}
	if n := asked(s); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	off := "link=" + docLink + ", result=off"
	if got := auditDetails(te.env, "knowledge_tested"); !slices.Equal(got, []string{off, off, off}) {
		t.Errorf("knowledge_tested = %q", got)
	}

	// An internal repository is read, so the server was not left alone by
	// chance.
	te.visibility(forge.VisInternal, nil)
	if v := te.repoKnowledge(te.maintainer, base); v.Note != "" {
		t.Errorf("internal: note %q", v.Note)
	}
	if got := te.repoTest(te.maintainer, base, docLink); got.Result != "read" || got.Text != docText {
		t.Errorf("internal: Test = %+v", got)
	}
}

// A switch is stored and shown, also for a repository of the config file. The
// switches that the page does not show stay, with no audit text.
func TestRepoKnowledgeSwitch(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.visibility(forge.VisPrivate, nil)
	const address = "https://kb.example.com/mcp"
	docs := te.storeSource(te.payments, "Docs", "d", address)
	wiki := te.storeSource(0, "Wiki", "w", address, te.payments)
	// Docs has no tool of this name.
	te.exec(`UPDATE knowledge_sources SET tools = replace(tools::text, 'getPage', 'getSpace')::jsonb WHERE id = $1`, wiki)
	parked := te.storeSource(0, "Parked", "p", address, te.widgets)
	other := te.storeSource(te.widgets, "Other", "o", address)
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
	s := docsServer()
	docs := te.storeSource(te.payments, "Docs", "d", s.Start(t))
	base := repoKnowledgeURL("acme/payments")
	const hidden = "/api/repositories/gh/acme/widgets/knowledge" // no team covers it yet
	const refusal = "only admins and maintainers of the repository's owner team change its knowledge base"
	link := map[string]any{"link": docLink}

	for who, c := range map[string]*http.Cookie{
		"a viewer": te.viewer, "a maintainer of another team": te.otherMaintainer, "a viewer of another team": te.other,
	} {
		if v := te.repoKnowledge(c, base); v.CanEdit || len(v.Sources) != 1 {
			t.Errorf("%s: %+v", who, v)
		}
		wantRefused(t, te.turn(c, base, docs, "", false), who+" switches", http.StatusForbidden, refusal)
		wantRefused(t, te.sendJSON(c, "POST", base+"/test", link), who+" tests", http.StatusForbidden, refusal)
	}
	for who, c := range map[string]*http.Cookie{"a viewer": te.viewer, "a maintainer": te.maintainer, "another maintainer": te.otherMaintainer} {
		wantCode(t, te.get(c, hidden), who+" reads an unseen repository", http.StatusNotFound)
		wantCode(t, te.turn(c, hidden, docs, "", false), who+" switches an unseen repository", http.StatusNotFound)
		wantCode(t, te.sendJSON(c, "POST", hidden+"/test", link), who+" tests an unseen repository", http.StatusNotFound)
	}
	if n := asked(s); n != 0 {
		t.Errorf("the refused requests sent %d requests to the server", n)
	}
	if off := te.knowledgeOff("acme/payments"); len(off) != 0 {
		t.Errorf("a refused write switched %v off", off)
	}
	if got := len(auditDetails(te.env, "knowledge_tested")) + len(auditDetails(te.env, "knowledge_repo_changed")); got != 0 {
		t.Errorf("%d audit entries for refused requests", got)
	}

	decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, docs, "", false), "a maintainer switches", http.StatusOK)
	if got := te.repoTest(te.maintainer, base, docLink); got.Result != "off" {
		t.Errorf("a maintainer tests = %+v", got)
	}
	decode[RepoKnowledgeView](t, te.turn(te.admin, base, docs, "", true), "an admin switches", http.StatusOK)
	if got := te.repoTest(te.admin, base, docLink); got.Result != "read" {
		t.Errorf("an admin tests = %+v", got)
	}

	// With no owner team there is nothing to switch. A maintainer who sees the
	// repository reads why, and so does the page.
	te.team("Hub", []store.TeamMember{{AccountID: te.accountID("maintainer@example.com"), Role: store.RoleMaintainer}},
		store.TeamRepo{Instance: "gh", Project: "acme/widgets"})
	if v := te.repoKnowledge(te.maintainer, hidden); v.CanEdit || v.Note != noOwnerNote {
		t.Errorf("a maintainer with no owner team reads %+v", v)
	}
	wantRefused(t, te.turn(te.maintainer, hidden, docs, "", true), "a maintainer switches with no owner team", http.StatusForbidden, noOwnerNote)
	wantRefused(t, te.sendJSON(te.maintainer, "POST", hidden+"/test", link), "a maintainer tests with no owner team", http.StatusForbidden, noOwnerNote)
	wantRefused(t, te.turn(te.admin, hidden, docs, "", true), "an admin switches with no owner team", http.StatusBadRequest, switchGone)
	if got, want := te.repoTest(te.admin, hidden, docLink), (KnowledgeTestView{Result: "ignored"}); got != want {
		t.Errorf("an admin tests with no owner team = %+v", got)
	}
}

// A repository's Test reads with its owner team's stored sources and its
// switches, and records that it did, without the text.
func TestRepoKnowledgeTest(t *testing.T) {
	t.Parallel()
	// A review on this image reads nothing; the Test still reads.
	te := newTeamsEnvWith(t, func(c *config.Config) { c.Jobs.Image = oldImage })
	te.visibility(forge.VisPrivate, nil)
	key := te.addKnownKey()
	s := docsServer()
	quoteKey(s, key)
	address := s.Start(t)
	docs := te.storeSource(te.payments, "Docs", "d", address)
	te.storeSource(te.payments, "Down", "down", closedAddress)
	stale := te.storeSource(te.payments, "Stale", "stale", address)
	te.exec(`UPDATE knowledge_sources SET header_sealed = $2 WHERE id = $1`, stale, []byte("sealed with another key"))
	te.storeSource(te.widgets, "Widgets docs", "o", address)
	base := repoKnowledgeURL("acme/payments")
	page := func(path string) string { return "https://docs.example.com/" + path + "/42" }

	read := KnowledgeTestView{Result: "read", Source: "Docs", Tool: "getPage", Name: "42", Chars: len(docText), Text: docText}
	if got := te.repoTest(te.maintainer, base, "  "+page("d")+"\n"); got != read {
		t.Errorf("a page = %+v\nwant %+v", got, read)
	}
	calls := called(s)
	if got, want := te.repoTest(te.maintainer, base, page("o")), (KnowledgeTestView{Result: "ignored"}); got != want {
		t.Errorf("a link of another team's source = %+v", got)
	}
	down := KnowledgeTestView{Result: "failed", Reason: "no MCP server answered at this address", Source: "Down", Tool: "getPage", Name: "42"}
	if got := te.repoTest(te.maintainer, base, page("down")); got != down {
		t.Errorf("no server, maintainer = %+v\nwant %+v", got, down)
	}
	if got := te.repoTest(te.admin, base, page("down")); got.Result != "failed" || !strings.HasPrefix(got.Reason, "cannot reach the server: ") {
		t.Errorf("no server, admin = %+v", got)
	}
	if got, want := te.repoTest(te.maintainer, base, page("stale")), (KnowledgeTestView{Result: "failed", Reason: "type the header value again",
		Source: "Stale", Tool: "getPage", Name: "42"}); got != want {
		t.Errorf("a value that can't be opened = %+v\nwant %+v", got, want)
	}
	if n := called(s); n != calls {
		t.Errorf("%d more tools were called", n-calls)
	}

	off := KnowledgeTestView{Result: "off", Source: "Docs", Tool: "getPage", Name: "42"}
	before := asked(s)
	for _, tool := range []string{"getPage", ""} {
		decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, docs, tool, false), "switch off", http.StatusOK)
		if got := te.repoTest(te.maintainer, base, page("d")); got != off {
			t.Errorf("with %q off = %+v\nwant %+v", tool, got, off)
		}
		decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, docs, tool, true), "switch on", http.StatusOK)
	}
	if n := asked(s) - before; n != 0 {
		t.Errorf("the server got %d requests for a tool that is off", n)
	}

	// A key in a link is in no answer, log or audit entry, also not a part of it.
	keyed := KnowledgeTestView{Result: "failed", Reason: "***", Source: "Docs", Tool: "getPage", Name: "***"}
	if got := te.repoTest(te.maintainer, base, "https://docs.example.com/d/"+key); got != keyed {
		t.Errorf("a key in the link = %+v\nwant %+v", got, keyed)
	}
	// Nor is a key that a doc holds.
	if got := te.repoTest(te.maintainer, base, keyPage); got.Result != "read" || got.Text != keyPageRedacted {
		t.Errorf("a doc with a key = %+v", got)
	}

	for _, link := range []string{"", "see " + docLink, docLink + " " + docLink, "ftp://docs.example.com/d/42"} {
		wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", map[string]any{"link": link}), "Test of "+link,
			http.StatusBadRequest, "paste one http or https link")
	}
	wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", map[string]any{"link": docLink, "url": address}), "a URL in the body",
		http.StatusBadRequest, `the body must be {"link": ...}`)
	release, ok := te.d.startModelTest(te.accountID("maintainer@example.com"))
	if !ok {
		t.Fatal("a test is still marked as running")
	}
	defer release()
	wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", map[string]any{"link": docLink}), "a second test",
		http.StatusTooManyRequests, "a test is already running")

	entry := func(source, path, result string) string {
		return "Payments: " + source + ", tool=getPage, link=" + page(path) + ", result=" + result
	}
	want := []string{
		entry("Docs", "d", "read"),
		"link=" + page("o") + ", result=ignored",
		entry("Down", "down", "failed"),
		entry("Down", "down", "failed"),
		entry("Stale", "stale", "failed"),
		entry("Docs", "d", "off"),
		entry("Docs", "d", "off"),
		"Payments: Docs, tool=getPage, link=https://docs.example.com/d/***, result=failed",
		"Payments: Docs, tool=getPage, link=" + keyPage + ", result=read",
	}
	if got := auditDetails(te.env, "knowledge_tested"); !slices.Equal(got, want) {
		t.Errorf("knowledge_tested = %q\nwant %q", got, want)
	}
	for _, e := range te.auditEntries() {
		if strings.Contains(e.Detail, "DOC-MARKER-31") {
			t.Errorf("an audit entry holds the text: %q", e.Detail)
		}
	}
	if strings.Contains(te.logs.String(), "DOC-MARKER-31") {
		t.Error("a log line holds the text")
	}
	te.wantNoSecret(docsSecret, hostOf(t, address), "example-example-")
}

// A review's page lists the links of its run in order, and why nothing was
// read, with no ID and no URL of a source.
func TestRunKnowledge(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	docs := te.storeSource(te.payments, "Docs", "d", "https://kb.example.com/PATH-88")
	run := te.addRun(runFix{project: "acme/payments", number: 1, head: "a1"})
	noted := te.addRun(runFix{project: "acme/payments", number: 2, head: "a2"})
	plain := te.addRun(runFix{project: "acme/payments", number: 3, head: "a3"})
	const noAccess = "No doc was read: the author has no write access"
	if err := te.st.SetRunKnowledge(ctx, run, []knowledge.Row{
		{Link: "https://docs.example.com/d/7", SourceID: docs, Source: "Docs", Tool: "getPage", Name: "7",
			Result: knowledge.ResultFailed, Reason: "the server said: no such page", ReadAt: te.clock.now()},
		{Link: docLink, SourceID: docs, Source: "Docs", Tool: "getPage", Name: "42", Result: knowledge.ResultRead, Chars: 57, ReadAt: te.clock.now()},
		{Link: "https://docs.example.com/other", Result: knowledge.ResultIgnored},
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := te.st.SetRunKnowledge(ctx, noted, nil, noAccess, nil); err != nil {
		t.Fatal(err)
	}

	want := &RunKnowledgeView{Links: []RunKnowledgeLinkView{
		{Link: "https://docs.example.com/d/7", Source: "Docs", Tool: "getPage", Name: "7", Result: "failed", Reason: "the server said: no such page"},
		{Link: docLink, Source: "Docs", Tool: "getPage", Name: "42", Result: "read", Chars: 57},
		{Link: "https://docs.example.com/other", Result: "ignored"},
	}}
	rec := te.get(te.viewer, "/api/runs/"+run)
	if got := decode[RunDetailView](t, rec, "a run", http.StatusOK).Knowledge; !reflect.DeepEqual(got, want) {
		t.Errorf("knowledge = %+v\nwant %+v", got, want)
	}
	for _, hidden := range []string{docs, "kb.example.com", "PATH-88"} {
		if strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("the page holds %q: %s", hidden, rec.Body)
		}
	}
	got := getJSON[RunDetailView](te.env, te.viewer, "/api/runs/"+noted).Knowledge
	if want := (&RunKnowledgeView{Note: noAccess, Links: []RunKnowledgeLinkView{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("a note alone = %+v, want %+v", got, want)
	}
	rec = te.get(te.viewer, "/api/runs/"+plain)
	if got := decode[RunDetailView](t, rec, "a run", http.StatusOK).Knowledge; got != nil || !strings.Contains(rec.Body.String(), `"knowledge":null`) {
		t.Errorf("neither = %+v: %s", got, rec.Body)
	}
}
