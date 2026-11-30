package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

// pagedCatalog is a fakeCatalog whose platform pages on its own side, as
// GitLab does: it keeps the order it was given and counts each page asked for.
type pagedCatalog struct {
	*fakeCatalog
	pmu   sync.Mutex
	asked []pageAsk
}

type pageAsk struct {
	search        string
	page, perPage int
}

func (p *pagedCatalog) ReachablePage(_ context.Context, search string, page, perPage int) ([]string, bool, error) {
	p.pmu.Lock()
	p.asked = append(p.asked, pageAsk{search, page, perPage})
	p.pmu.Unlock()
	p.mu.Lock()
	repos, fail := slices.Clone(p.repos), p.fail
	p.mu.Unlock()
	if fail != nil {
		return nil, false, fail
	}
	var match []string
	for _, r := range repos {
		if strings.Contains(strings.ToLower(r), strings.ToLower(search)) {
			match = append(match, r)
		}
	}
	from := min((page-1)*perPage, len(match))
	to := min(from+perPage, len(match))
	return match[from:to], to < len(match), nil
}

func (p *pagedCatalog) pageCalls() []pageAsk {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return slices.Clone(p.asked)
}

// ReachableName makes the fake spell a path as GitLab does: the case it holds.
func (p *pagedCatalog) ReachableName(_ context.Context, project string) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return "", false, p.fail
	}
	for _, r := range p.repos {
		if strings.EqualFold(r, project) {
			return r, true, nil
		}
	}
	return "", false, nil
}

var (
	_ PagedRepoCatalog    = (*pagedCatalog)(nil)
	_ SpellingRepoCatalog = (*pagedCatalog)(nil)
)

// A dashboard with no store: the picker needs only the config (acme/widgets
// and acme/payments are on, on "main" and "gl"), the registry and a catalog
// per instance. gl's catalog pages on the platform, main's and gh's don't.
type pickerEnv struct {
	d     *Dashboard
	clock *clock
	main  *fakeCatalog
	gh    *fakeCatalog
	gl    *pagedCatalog
}

func newPickerEnv(t *testing.T) *pickerEnv {
	t.Helper()
	cfg := &config.Config{
		GitLab: []config.Instance{
			{Name: "main", URL: "https://gitlab.example.com"},
			{Name: "gl", URL: "https://gitlab2.example.com"},
		},
		GitHub: []config.GitHubInstance{{Name: "gh", APIURL: "https://api.github.com"}},
		Repositories: []config.Repository{
			{GitLab: "main", Project: "acme/widgets"},
			{GitLab: "gl", Project: "acme/widgets"},
			{GitHub: "gh", Project: "acme/widgets"},
		},
		Dashboard: config.Dashboard{URL: dashboardURL},
	}
	e := &pickerEnv{clock: &clock{t: time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)},
		main: &fakeCatalog{}, gh: &fakeCatalog{}, gl: &pagedCatalog{fakeCatalog: &fakeCatalog{}}}
	cats := syncmap.New[RepoCatalog](map[string]RepoCatalog{"main": e.main, "gh": e.gh, "gl": e.gl})
	d, err := New(Options{Config: cfg, Instances: instances.New(cfg, nil, nil), Catalogs: cats, SecretKey: testKey(t), Now: e.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	e.d = d
	return e
}

type pickerBody struct {
	Items     []AvailableRepo `json:"items"`
	Page      int             `json:"page"`
	HasMore   bool            `json:"hasMore"`
	Truncated bool            `json:"truncated"`
}

// get calls the picker's handler for the instance and returns the answer.
func (e *pickerEnv) get(t *testing.T, instance, query string) (int, pickerBody, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	e.d.listAvailable(rec, httptest.NewRequest(http.MethodGet, "/api/repositories/available?"+query, nil), instance)
	var body pickerBody
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("answer %q: %v", rec.Body, err)
		}
	}
	return rec.Code, body, rec.Body.String()
}

func (e *pickerEnv) page(t *testing.T, instance, query string) pickerBody {
	t.Helper()
	code, body, raw := e.get(t, instance, query)
	if code != http.StatusOK {
		t.Fatalf("GET %s %s = %d: %s", instance, query, code, raw)
	}
	return body
}

func pickNames(n int, format string) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

// On a platform that pages (GitLab) each page is one request to it, with the
// page and the size of 50, and its order is kept. A project switched on stays
// in its page, with its state.
func TestAvailablePagesOnThePlatform(t *testing.T) {
	e := newPickerEnv(t)
	all := pickNames(120, "acme/repo-%03d")
	all[3] = "acme/widgets" // on already
	e.gl.set(all...)

	one := e.page(t, "gl", "")
	if one.Page != 1 || !one.HasMore || one.Truncated || len(one.Items) != 50 {
		t.Fatalf("page 1 = page %d, %d items, hasMore %v, truncated %v; want page 1, 50, more",
			one.Page, len(one.Items), one.HasMore, one.Truncated)
	}
	// The page is sorted by path, and acme/widgets sorts after the repo-NNN.
	if one.Items[0].Project != "acme/repo-000" || one.Items[3].Project != "acme/repo-004" || one.Items[49].Project != "acme/widgets" {
		t.Errorf("items = %v; want the platform's page sorted, the one on at its end", projectsOf(one.Items[:5]))
	}
	for i, it := range one.Items {
		want := stateOff
		if i == 49 {
			want = stateOn
		}
		if it.Instance != "gl" || it.Platform != "gitlab" || it.State != want || it.Config != (i == 49) {
			t.Fatalf("item %d = %+v; want state %s, config only on the config repository", i, it, want)
		}
	}

	three := e.page(t, "gl", "page=3")
	if three.Page != 3 || three.HasMore || len(three.Items) != 20 || three.Items[0].Project != "acme/repo-100" {
		t.Errorf("page 3 = page %d, %d items from %v, hasMore %v; want the last 20", three.Page, len(three.Items),
			projectsOf(three.Items[:1]), three.HasMore)
	}
	if past := e.page(t, "gl", "page=9"); len(past.Items) != 0 || past.HasMore || past.Page != 9 {
		t.Errorf("page 9 = %+v; want none and no more", past)
	}

	want := []pageAsk{{"", 1, 50}, {"", 3, 50}, {"", 9, 50}}
	if got := e.gl.pageCalls(); !slices.Equal(got, want) {
		t.Errorf("the platform was asked %v, want %v: one request for each page, never the whole list", got, want)
	}
	if n := e.gl.callCount(); n != 0 {
		t.Errorf("the whole list was read %d times, want 0", n)
	}
}

// The search goes to the platform, and a new search is its own list.
func TestAvailableSearchGoesToThePlatform(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set("acme/alpha", "acme/beta", "acme/alpha-two")
	got := e.page(t, "gl", "search=%20ALPHA%20&page=1")
	if !slices.Equal(projectsOf(got.Items), []string{"acme/alpha", "acme/alpha-two"}) || got.HasMore {
		t.Errorf("search = %v hasMore %v", projectsOf(got.Items), got.HasMore)
	}
	if asked := e.gl.pageCalls(); len(asked) != 1 || asked[0] != (pageAsk{"ALPHA", 1, 50}) {
		t.Errorf("asked %v; want the trimmed search with page 1", asked)
	}
}

// A page is kept 5 minutes by instance, search and page.
func TestAvailablePageCache(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set(pickNames(120, "acme/repo-%03d")...)

	e.page(t, "gl", "page=2")
	e.page(t, "gl", "page=2")
	if n := len(e.gl.pageCalls()); n != 1 {
		t.Fatalf("page 2 twice asked the platform %d times, want 1", n)
	}
	e.page(t, "gl", "page=3")
	e.page(t, "gl", "page=2&search=repo")
	e.page(t, "gl", "page=2&search=REPO")
	if n := len(e.gl.pageCalls()); n != 3 {
		t.Errorf("another page and another search made %d requests in all, want 3 (search ignores case)", n)
	}
	e.clock.advance(5*time.Minute + time.Second)
	e.page(t, "gl", "page=2")
	if n := len(e.gl.pageCalls()); n != 4 {
		t.Errorf("after 5 minutes %d requests, want 4", n)
	}
}

// A platform that can't page (GitHub) is read whole once, kept, and served 50
// at a time from that list. The pages are cut from the sorted list, and a
// repository switched on stays in its page with its state, so switching one on
// between two Load more clicks moves no page.
func TestAvailableServesAWholeListInPages(t *testing.T) {
	e := newPickerEnv(t)
	all := pickNames(120, "acme/repo-%03d")
	// Acme/Widgets is on already (the config has acme/widgets) and sorts first.
	e.gh.set(append([]string{"Acme/Widgets", "Acme/Zeta"}, all...)...)

	one := e.page(t, "gh", "")
	if one.Page != 1 || len(one.Items) != 50 || !one.HasMore || one.Truncated {
		t.Fatalf("page 1 = page %d, %d items, hasMore %v, truncated %v; want 50, more",
			one.Page, len(one.Items), one.HasMore, one.Truncated)
	}
	if one.Items[0].Project != "Acme/Widgets" || one.Items[1].Project != "Acme/Zeta" || one.Items[49].Project != "acme/repo-047" {
		t.Errorf("items %v ... %v; want the sorted list", projectsOf(one.Items[:2]), projectsOf(one.Items[48:]))
	}
	for i, it := range one.Items {
		want := stateOff
		if i == 0 {
			want = stateOn // Acme/Widgets is in the config, matched ignoring case
		}
		if it.Instance != "gh" || it.Platform != "github" || it.State != want {
			t.Fatalf("item %d = %+v; want state %s", i, it, want)
		}
	}
	two := e.page(t, "gh", "page=2")
	three := e.page(t, "gh", "page=3")
	if len(two.Items) != 50 || !two.HasMore || len(three.Items) != 22 || three.HasMore ||
		two.Items[0].Project != "acme/repo-048" || three.Items[0].Project != "acme/repo-098" {
		t.Errorf("pages 2 and 3 hold %d and %d items from %s and %s, hasMore %v and %v; want 50 and 22 from repo-048 and repo-098, true and false",
			len(two.Items), len(three.Items), two.Items[0].Project, three.Items[0].Project, two.HasMore, three.HasMore)
	}
	seen := map[string]bool{}
	for _, b := range []pickerBody{one, two, three} {
		for _, it := range b.Items {
			if seen[it.Project] {
				t.Fatalf("%s is on two pages", it.Project)
			}
			seen[it.Project] = true
		}
	}
	if len(seen) != 122 {
		t.Errorf("the pages hold %d repositories, want 122 (the one on is listed with its state)", len(seen))
	}
	if past := e.page(t, "gh", "page=4"); len(past.Items) != 0 || past.HasMore {
		t.Errorf("page 4 = %+v; want none", past)
	}
	if n := e.gh.callCount(); n != 1 {
		t.Errorf("the list was read %d times for 4 pages, want 1", n)
	}

	// acme/repo-060 is switched on between two Load more clicks: its row
	// changes state, and no page moves.
	e.d.cfg.Repositories = append(e.d.cfg.Repositories, config.Repository{GitHub: "gh", Project: "acme/repo-060"})
	two = e.page(t, "gh", "page=2")
	three = e.page(t, "gh", "page=3")
	if len(two.Items) != 50 || three.Items[0].Project != "acme/repo-098" || len(three.Items) != 22 {
		t.Errorf("after switching one on, page 2 holds %d and page 3 starts at %s with %d items; want 50, repo-098, 22",
			len(two.Items), three.Items[0].Project, len(three.Items))
	}
	if i := slices.Index(projectsOf(two.Items), "acme/repo-060"); i < 0 || two.Items[i].State != stateOn {
		t.Errorf("acme/repo-060 = %+v; want it on page 2, state on", two.Items)
	}
}

// The whole list's own limits still show as truncated, on every page.
func TestAvailableWholeListTruncated(t *testing.T) {
	e := newPickerEnv(t)
	e.d.listLimit = 60
	e.gh.set(pickNames(100, "acme/repo-%03d")...)
	one, two := e.page(t, "gh", ""), e.page(t, "gh", "page=2")
	if len(one.Items) != 50 || !one.HasMore || !one.Truncated || len(two.Items) != 10 || two.HasMore || !two.Truncated {
		t.Errorf("page 1 %d items hasMore %v truncated %v; page 2 %d items hasMore %v truncated %v; want 50 true true; 10 false true",
			len(one.Items), one.HasMore, one.Truncated, len(two.Items), two.HasMore, two.Truncated)
	}
}

func TestAvailableRejectsABadPage(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set("acme/a")
	for _, q := range []string{"page=0", "page=-1", "page=abc", "page=1.5", "page=10001", "page=99999999999999999999"} {
		if code, _, raw := e.get(t, "gl", q); code != http.StatusBadRequest || !strings.Contains(raw, "page must be") {
			t.Errorf("?%s = %d %s; want 400 about the page", q, code, raw)
		}
	}
	if n := len(e.gl.pageCalls()); n != 0 {
		t.Errorf("a bad page reached the platform %d times", n)
	}
	if got := e.page(t, "gl", "page=10000"); got.Page != 10000 {
		t.Errorf("page 10000 = %+v", got)
	}
}

// A page that can't be read is a 502 that leaks nothing, and isn't kept.
func TestAvailablePageFails(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set("acme/a")
	e.gl.setFail(errors.New("gitlab: status 500: SECRET"))
	code, _, raw := e.get(t, "gl", "page=2")
	if code != http.StatusBadGateway || strings.Contains(raw, "SECRET") || strings.Contains(raw, "500") {
		t.Errorf("GET = %d %s; want 502 with no upstream detail", code, raw)
	}
	e.gl.setFail(nil)
	if got := e.page(t, "gl", "page=1"); len(got.Items) != 1 {
		t.Errorf("after the failure: %+v; want the list again (a failure isn't kept)", got)
	}
}

// GitLab pages by ID, so a page comes in no order of path; the picker sorts
// within the page and never across pages.
func TestAvailableSortsWithinAPage(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set("acme/zeta", "acme/alpha", "Acme/Mid", "acme/beta")
	got := e.page(t, "gl", "")
	if want := []string{"Acme/Mid", "acme/alpha", "acme/beta", "acme/zeta"}; !slices.Equal(projectsOf(got.Items), want) {
		t.Errorf("items = %v, want %v", projectsOf(got.Items), want)
	}
	e.gl.set(append([]string{"acme/zzz"}, pickNames(60, "acme/a-%02d")...)...)
	e.clock.advance(catalogTTL)
	one, two := e.page(t, "gl", ""), e.page(t, "gl", "page=2")
	if !one.HasMore || len(one.Items) != 50 || one.Items[0].Project != "acme/a-00" || one.Items[49].Project != "acme/zzz" {
		t.Errorf("page 1 = %d items from %s to %s, hasMore %v; want 50, a-00 to zzz, more", len(one.Items),
			one.Items[0].Project, one.Items[len(one.Items)-1].Project, one.HasMore)
	}
	if two.Items[0].Project != "acme/a-49" {
		t.Errorf("page 2 starts at %s; want the platform's next project, not a re-sorted list", two.Items[0].Project)
	}
}

// Switching on uses GitLab's spelling of the path, whatever case the client
// sent; a platform that has no spelling to give (GitHub, and the fake of
// "main") keeps the name as sent, trimmed.
func TestSwitchOnUsesThePlatformsSpelling(t *testing.T) {
	e := newPickerEnv(t)
	e.gl.set("acme/gadgets", "acme/widgets-old", "acme/Widgets-New")
	e.main.set("acme/gadgets")
	ctx := context.Background()

	for _, sent := range []string{"Acme/Gadgets", " ACME/GADGETS ", "acme/gadgets"} {
		name, ok, err := e.d.switchOnAvailable(ctx, "gl", sent)
		if err != nil || !ok || name != "acme/gadgets" {
			t.Errorf("gl %q = %q, %v, %v; want acme/gadgets", sent, name, ok, err)
		}
	}
	if name, ok, err := e.d.switchOnAvailable(ctx, "gl", "acme/widgets-new"); err != nil || !ok || name != "acme/Widgets-New" {
		t.Errorf("gl widgets-new = %q, %v, %v; want GitLab's spelling acme/Widgets-New", name, ok, err)
	}
	if _, ok, err := e.d.switchOnAvailable(ctx, "gl", "acme/widgets"); err != nil || ok {
		t.Errorf("gl acme/widgets = %v, %v; want not reached (only longer names are listed)", ok, err)
	}
	if name, ok, err := e.d.switchOnAvailable(ctx, "main", " Acme/Gadgets "); err != nil || !ok || name != "Acme/Gadgets" {
		t.Errorf("main = %q, %v, %v; want the name as sent, trimmed", name, ok, err)
	}
	e.gl.setFail(errors.New("down"))
	if _, ok, err := e.d.switchOnAvailable(ctx, "gl", "acme/gadgets"); err == nil || ok {
		t.Errorf("gl while down = %v, %v; want an error", ok, err)
	}
}

// The picker says off, paused or on for each row, and the owner team: its
// own, else the instance's, "" for none. One env, one run of each case.
func TestAvailableStatesAndOwners(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.cat["main"].set("acme/off", "acme/paused", "acme/owned", "acme/widgets")
	e.cat["gh"].set("acme/free", "acme/own")
	e.pausedRepo("main", "acme/paused", nil)
	e.dashboardRepo("main", "acme/owned", nil)
	e.team("A", nil, store.TeamRepo{Instance: "main", Project: "acme/owned", Owner: true},
		store.TeamRepo{Instance: "gh", Project: "acme/own", Owner: true})
	e.team("B", nil, store.TeamRepo{Instance: "gh", Owner: true})
	e.dashboardRepo("gh", "acme/own", nil)
	c := e.userOnMain(true)

	type row struct{ state, owner string }
	rows := func(v AvailableView) map[string]row {
		out := map[string]row{}
		for _, it := range v.Items {
			out[it.Project] = row{it.State, it.OwnerTeam}
		}
		return out
	}
	t.Run("states and own owners", func(t *testing.T) {
		v := getJSON[AvailableView](e, c, "/api/repositories/available?instance=main")
		want := map[string]row{
			"acme/off": {stateOff, ""}, "acme/paused": {statePaused, ""}, "acme/owned": {stateOn, "A"}, "acme/widgets": {stateOn, ""},
		}
		if got := rows(v); !maps.Equal(got, want) || v.InstanceOwner != "" {
			t.Errorf("rows = %v instanceOwner %q; want %v and none", got, v.InstanceOwner, want)
		}
	})
	t.Run("the instance owner", func(t *testing.T) {
		v := getJSON[AvailableView](e, c, "/api/repositories/available?instance=gh")
		want := map[string]row{"acme/free": {stateOff, "B"}, "acme/own": {stateOn, "A"}}
		if got := rows(v); !maps.Equal(got, want) || v.InstanceOwner != "B" {
			t.Errorf("rows = %v instanceOwner %q; want %v and B", got, v.InstanceOwner, want)
		}
	})
}

// The picker says, as the repository page does, when reviews would leave out
// the built-in rules chosen at Switch on.
func TestAvailableBuiltInRulesOff(t *testing.T) {
	e := newPickerEnv(t)
	e.main.set("acme/gadgets")
	for _, image := range []string{"", "registry.example.com/pergent:v0.11.0", "registry.example.com/pergent:v99.0.0"} {
		e.d.cfg.Jobs.Image = image
		rec := httptest.NewRecorder()
		e.d.listAvailable(rec, httptest.NewRequest(http.MethodGet, "/api/repositories/available?instance=main", nil), "main")
		if rec.Code != http.StatusOK {
			t.Fatalf("image %q: GET = %d %s", image, rec.Code, rec.Body)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := json.Unmarshal(raw["builtInRulesOff"], &got); err != nil {
			t.Fatalf("image %q: builtInRulesOff in %s: %v", image, rec.Body, err)
		}
		if want := builtInRulesOff(image); got != want {
			t.Errorf("image %q: builtInRulesOff = %q, want %q", image, got, want)
		}
		// An image at or above the floor loads them; an older one doesn't.
		if loads := image == "registry.example.com/pergent:v99.0.0"; (got == "") != loads {
			t.Errorf("image %q: builtInRulesOff = %q; want it empty only for an image that loads the rules", image, got)
		}
	}
}
