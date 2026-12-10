package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/skillfetch"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const msgTeamSkillWriteWant = "only maintainers of this team change its skills"

// teamSkill adds a skill written in the dashboard to team's skills, as
// version 1.
func (te *teamsEnv) teamSkill(team int64, name, content string) {
	te.t.Helper()
	if _, err := te.st.CreateLibrarySkill(ctx, store.TeamLibrary(team), store.NewSkill{Name: name, Content: content,
		Actor: "seed", At: te.clock.now()}); err != nil {
		te.t.Fatal(err)
	}
}

// storedTeamSkill is team's skill as the store holds it; found is false when
// the team has no such skill.
func (te *teamsEnv) storedTeamSkill(team int64, name string) (sk store.LibrarySkill, found bool) {
	te.t.Helper()
	sk, _, err := te.st.LibrarySkill(ctx, store.TeamLibrary(team), name)
	if errors.Is(err, store.ErrSkillNotFound) {
		return store.LibrarySkill{}, false
	}
	if err != nil {
		te.t.Fatal(err)
	}
	return sk, true
}

func (te *teamsEnv) teamSkillNames(team int64) []string {
	te.t.Helper()
	list, err := te.st.LibrarySkills(ctx, store.TeamLibrary(team))
	if err != nil {
		te.t.Fatal(err)
	}
	var out []string
	for _, sk := range list {
		out = append(out, sk.Name)
	}
	return out
}

func viewNames(list []LibrarySkillView) []string {
	var out []string
	for _, v := range list {
		out = append(out, v.Name)
	}
	return out
}

// Who reaches a team's skills, on every route: a person not on the team 404
// (a maintainer of another team too, on a read); a viewer reads and is 403 on
// every write; a maintainer of another team is 403 on every write; a
// maintainer and an admin do all of it.
func TestTeamSkillAccess(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.skill("lint", "Lint text.")
	te.teamSkill(te.payments, "sec", "Sec text.")
	skills := teamURL(te.payments, "/skills")

	reads := []string{skills, skills + "/sec", skills + "/sec/versions/1"}
	for _, target := range reads {
		for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "maintainer": te.maintainer, "admin": te.admin} {
			wantCode(t, te.get(c, target), "GET "+target+" as "+name, http.StatusOK)
		}
		for name, c := range map[string]*http.Cookie{"other viewer": te.other, "other maintainer": te.otherMaintainer} {
			wantCode(t, te.get(c, target), "GET "+target+" as "+name, http.StatusNotFound)
		}
	}
	wantCode(t, te.get(te.admin, teamURL(99999, "/skills")), "GET an unknown team", http.StatusNotFound)

	type write struct {
		method, target string
		body           any
		ok             int
	}
	writes := func(tag string, version int) []write {
		return []write{
			{"POST", skills, map[string]any{"name": tag + "-new", "content": "New text."}, http.StatusCreated},
			{"PUT", skills + "/sec", map[string]any{"content": "Sec by " + tag + ".", "version": version}, http.StatusOK},
			{"POST", skills + "/sec/copy", map[string]any{"name": tag + "-copy"}, http.StatusCreated},
			{"POST", teamURL(te.payments, "/library-skills/lint/copy"), map[string]any{"name": tag + "-lint"}, http.StatusCreated},
			{"DELETE", skills + "/" + tag + "-new", nil, http.StatusNoContent},
		}
	}
	do := func(c *http.Cookie, w write) *httptest.ResponseRecorder {
		if w.body == nil {
			return te.send(c, w.method, w.target, "")
		}
		return te.sendJSON(c, w.method, w.target, w.body)
	}

	// The refused writers first: nothing they send changes the team's skills.
	// "x-new" is there so the DELETE has a skill to refuse.
	te.teamSkill(te.payments, "x-new", "Delete me.")
	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "other maintainer": te.otherMaintainer} {
		for _, w := range writes("x", 1) {
			rec := do(c, w)
			wantCode(t, rec, w.method+" "+w.target+" as "+name, http.StatusForbidden)
			if got := errorOf(t, rec); got != msgTeamSkillWriteWant {
				t.Errorf("%s %s as %s: error = %q; want %q", w.method, w.target, name, got, msgTeamSkillWriteWant)
			}
		}
	}
	for _, w := range writes("x", 1) {
		wantCode(t, do(te.other, w), w.method+" "+w.target+" as a viewer of another team", http.StatusNotFound)
	}
	if got := te.teamSkillNames(te.payments); !slices.Equal(got, []string{"sec", "x-new"}) {
		t.Errorf("Payments' skills after refused writes = %v; want sec, x-new", got)
	}
	if sk, _ := te.storedTeamSkill(te.payments, "sec"); sk.Version != 1 || sk.Content != "Sec text." {
		t.Errorf("sec = %+v after refused writes", sk)
	}

	// A maintainer of the team, then an admin.
	for i, who := range []struct {
		name string
		c    *http.Cookie
	}{{"maintainer", te.maintainer}, {"admin", te.admin}} {
		for _, w := range writes(who.name, i+1) {
			wantCode(t, do(who.c, w), w.method+" "+w.target+" as "+who.name, w.ok)
		}
	}
	want := []string{"admin-copy", "admin-lint", "maintainer-copy", "maintainer-lint", "sec", "x-new"}
	if got := te.teamSkillNames(te.payments); !slices.Equal(got, want) {
		t.Errorf("Payments' skills = %v; want %v", got, want)
	}
	if sk, _ := te.storedTeamSkill(te.payments, "sec"); sk.Version != 3 || sk.Content != "Sec by admin." {
		t.Errorf("sec = %+v; want version 3 by the admin", sk)
	}
	if got := te.teamSkillNames(te.widgets); len(got) != 0 {
		t.Errorf("Widgets' skills = %v; want none", got)
	}
}

// A team's writes keep the library's checks and answers, and stay in the
// team: the global library and another team never see them.
func TestTeamSkillWrites(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	const held = "held-secret-TEAM-SKILL-777"
	te.d.heldSecrets = func(context.Context) ([]string, error) { return []string{held}, nil }
	te.installedSkill("lint", "---\nname: lint\n---\nLint body.\n")
	te.teamSkill(te.widgets, "wid", "Widgets text.")
	skills := teamURL(te.payments, "/skills")
	m := te.maintainer

	got := decode[skillWritten](t, te.sendJSON(m, "POST", skills, map[string]any{"name": "sec", "content": "Sec one."}), "POST sec", http.StatusCreated)
	if got.Version != 1 {
		t.Errorf("version = %d; want 1", got.Version)
	}
	if sk, found := te.storedTeamSkill(te.payments, "sec"); !found || sk.Content != "Sec one." || sk.Source != nil {
		t.Errorf("sec = %+v, %v", sk, found)
	}
	// A team create takes no addToDefaults: its skills are never on the default list.
	rec := te.sendJSON(m, "POST", skills, map[string]any{"name": "dflt", "content": "Text.", "addToDefaults": true})
	wantCode(t, rec, "POST with addToDefaults", http.StatusBadRequest)
	if errorOf(t, rec) != `the body must be {"name": ..., "content": ...}` {
		t.Errorf("error = %q", errorOf(t, rec))
	}
	// A taken name in the team is 409; a name another team or the library holds is not taken.
	wantCode(t, te.sendJSON(m, "POST", skills, map[string]any{"name": "sec", "content": "Again."}), "POST sec again", http.StatusConflict)
	decode[skillWritten](t, te.sendJSON(m, "POST", skills, map[string]any{"name": "wid", "content": "Payments' wid."}), "POST wid", http.StatusCreated)
	// The skill checks.
	rec = te.sendJSON(m, "POST", skills, map[string]any{"name": "bad", "content": "---\nname: other\n---\nText."})
	wantCode(t, rec, "POST a frontmatter name that differs", http.StatusBadRequest)
	if want := inputs.CheckSkill("bad", []byte("---\nname: other\n---\nText.")); want == nil || errorOf(t, rec) != want.Error() {
		t.Errorf("error = %q; want %v", errorOf(t, rec), want)
	}

	decode[skillWritten](t, te.sendJSON(m, "PUT", skills+"/sec", map[string]any{"content": "Sec two.", "version": 1}), "PUT sec", http.StatusOK)
	rec = te.sendJSON(m, "PUT", skills+"/sec", map[string]any{"content": "Stale.", "version": 1})
	wantCode(t, rec, "PUT a stale version", http.StatusConflict)
	if errorOf(t, rec) != msgStaleSkill {
		t.Errorf("error = %q; want %q", errorOf(t, rec), msgStaleSkill)
	}
	rec = te.sendJSON(m, "PUT", skills+"/sec", map[string]any{"content": "Use " + held + " here.", "version": 2})
	wantCode(t, rec, "PUT a held secret", http.StatusBadRequest)
	if errorOf(t, rec) != msgSecretInSkill || strings.Contains(rec.Body.String(), held) {
		t.Errorf("error = %s; want %q, naming no secret", rec.Body, msgSecretInSkill)
	}
	if sk, _ := te.storedTeamSkill(te.payments, "sec"); sk.Version != 2 || sk.Content != "Sec two." {
		t.Errorf("sec = %+v; want version 2 kept", sk)
	}

	decode[skillWritten](t, te.sendJSON(m, "POST", skills+"/sec/copy", map[string]any{"name": "sec2"}), "copy sec", http.StatusCreated)
	if sk, _ := te.storedTeamSkill(te.payments, "sec2"); sk.Content != "Sec two." || sk.Version != 1 {
		t.Errorf("sec2 = %+v", sk)
	}
	// Another team's skill is not there to copy, and the library's is copied
	// only through library-skills.
	wantCode(t, te.sendJSON(m, "POST", teamURL(te.payments, "/skills/lint/copy"), map[string]any{"name": "x"}), "copy a library skill as a team one", http.StatusNotFound)
	wantCode(t, te.sendJSON(m, "POST", teamURL(te.widgets, "/skills/wid/copy"), map[string]any{"name": "x"}), "copy in another team", http.StatusForbidden)
	wantCode(t, te.sendJSON(m, "POST", teamURL(te.payments, "/library-skills/nope/copy"), map[string]any{"name": "x"}), "copy an unknown library skill", http.StatusNotFound)

	// A copy from the library, of an installed skill: the team's copy is
	// written in the dashboard, so it can be edited.
	decode[skillWritten](t, te.sendJSON(m, "POST", teamURL(te.payments, "/library-skills/lint/copy"), map[string]any{"name": "lint"}),
		"copy lint from the library", http.StatusCreated)
	sk, found := te.storedTeamSkill(te.payments, "lint")
	if !found || sk.Source != nil || sk.Content != "---\nname: \"lint\"\n---\nLint body.\n" {
		t.Errorf("team lint = %+v, %v; want an editable copy", sk, found)
	}
	v := decode[SkillDetailView](t, te.get(m, skills+"/lint"), "GET team lint", http.StatusOK)
	if v.Source != nil || v.Version != 1 {
		t.Errorf("team lint view = %+v; want source null", v)
	}
	decode[skillWritten](t, te.sendJSON(m, "PUT", skills+"/lint", map[string]any{"content": "Team lint.", "version": 1}), "edit team lint", http.StatusOK)
	if g, _ := te.storedSkill("lint"); g.Content != "---\nname: lint\n---\nLint body.\n" || g.Source == nil {
		t.Errorf("the library's lint changed: %+v", g)
	}

	wantCode(t, te.send(m, "DELETE", skills+"/sec2", ""), "DELETE sec2", http.StatusNoContent)
	if _, found := te.storedTeamSkill(te.payments, "sec2"); found {
		t.Error("sec2 is still in the team")
	}
	wantCode(t, te.send(m, "DELETE", skills+"/sec2", ""), "DELETE sec2 again", http.StatusNotFound)

	// No leak: the library and Widgets never list Payments' skills.
	if names := viewNames(getJSON[[]LibrarySkillView](te.env, te.admin, "/api/skills")); !slices.Equal(names, []string{"lint"}) {
		t.Errorf("GET /api/skills = %v; want lint only", names)
	}
	if names := viewNames(getJSON[[]LibrarySkillView](te.env, te.otherMaintainer, teamURL(te.widgets, "/skills"))); !slices.Equal(names, []string{"wid"}) {
		t.Errorf("Widgets' skills = %v; want wid only", names)
	}
	if names := viewNames(getJSON[[]LibrarySkillView](te.env, te.viewer, skills)); !slices.Equal(names, []string{"lint", "sec", "wid"}) {
		t.Errorf("Payments' skills = %v", names)
	}
	if g, _ := te.storedTeamSkill(te.widgets, "wid"); g.Content != "Widgets text." {
		t.Errorf("Widgets' wid = %+v", g)
	}
}

// A team's views show an installed skill's repository to every member, and
// who wrote it to admins only; no team skill is on the default list.
func TestTeamSkillViews(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	src := &store.SkillSource{Kind: store.SourceKindInstance, Instance: "main", Repo: "acme/payments",
		Ref: "main", Path: "skills/sec.md", Commit: "abc123"}
	if _, err := te.st.CreateLibrarySkill(ctx, store.TeamLibrary(te.payments), store.NewSkill{Name: "sec", Content: "Sec text.",
		Actor: "installer", Source: src, At: te.clock.now()}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "admin": te.admin} {
		list := decode[[]LibrarySkillView](t, te.get(c, teamURL(te.payments, "/skills")), "GET as "+name, http.StatusOK)
		if len(list) != 1 || list[0].Source == nil || list[0].Source.Hidden || list[0].Source.Repo != "acme/payments" || list[0].InDefaults {
			t.Errorf("%s: list = %+v; want the source repository shown, not a default", name, list)
		}
		if (list[0].UpdatedBy != "") != (name == "admin") {
			t.Errorf("%s: updatedBy = %q; want it for admins only", name, list[0].UpdatedBy)
		}
		d := decode[SkillDetailView](t, te.get(c, teamURL(te.payments, "/skills/sec")), "GET sec as "+name, http.StatusOK)
		if d.Source == nil || d.Source.Repo != "acme/payments" || d.Content != "Sec text." || len(d.Versions) != 1 {
			t.Errorf("%s: detail = %+v", name, d)
		}
		if (d.Versions[0].Actor != "") != (name == "admin") {
			t.Errorf("%s: version actor = %q; want it for admins only", name, d.Versions[0].Actor)
		}
	}
	// An installed team skill can't be edited.
	rec := te.sendJSON(te.maintainer, "PUT", teamURL(te.payments, "/skills/sec"), map[string]any{"content": "Edit.", "version": 1})
	wantCode(t, rec, "PUT an installed team skill", http.StatusConflict)
	if errorOf(t, rec) != msgInstalledEdit {
		t.Errorf("error = %q; want %q", errorOf(t, rec), msgInstalledEdit)
	}
}

// A team skill that a repository the team owns names as team:<name> can't be
// deleted: the 409 lists that repository, and not one another team owns.
func TestTeamSkillDeleteInUse(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.teamSkill(te.payments, "sec", "Sec text.")
	te.dashboardRepo("main", "acme/payments", func(r *store.DashboardRepo) { r.Skills = []string{"team:sec"} })
	// Widgets owns this one: its team:sec is Widgets' own sec, not Payments'.
	// A save checks a team: entry against the owner team's skills, so Widgets
	// needs a sec of its own first.
	te.teamSkill(te.widgets, "sec", "Widgets' sec text.")
	te.dashboardRepo("main", "acme/widgets", func(r *store.DashboardRepo) { r.Skills = []string{"team:sec"} })
	gen := te.d.inputs.generation()

	got := decode[SkillInUseView](t, te.send(te.maintainer, "DELETE", teamURL(te.payments, "/skills/sec"), ""), "DELETE sec in use", http.StatusConflict)
	if !slices.Equal(got.Repositories, []SkillUserRepoView{{Instance: "main", Project: "acme/payments"}}) || got.InDefaults ||
		got.Error != "the skill is in use: take it off the repositories that name it first" {
		t.Errorf("409 = %+v; want main/acme/payments only, with the team text", got)
	}
	if _, found := te.storedTeamSkill(te.payments, "sec"); !found {
		t.Error("a skill in use was deleted")
	}
	if te.d.inputs.generation() != gen {
		t.Error("a refused delete invalidated the inputs views")
	}
	for _, a := range te.auditEntries() {
		if a.Action == "skill_deleted" {
			t.Errorf("a refused delete was audited: %+v", a)
		}
	}
}

// A team holds at most 200 skills, counted apart from the library.
func TestTeamSkillFull(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	for i := 0; i < inputs.MaxLibrarySkills; i++ {
		te.teamSkill(te.payments, fmt.Sprintf("s%03d", i), "Text.")
	}
	te.skill("lint", "Lint text.")
	for _, w := range []struct {
		what, target string
		body         map[string]any
	}{
		{"create", teamURL(te.payments, "/skills"), map[string]any{"name": "one-more", "content": "Text."}},
		{"copy", teamURL(te.payments, "/skills/s000/copy"), map[string]any{"name": "one-more"}},
		{"copy from the library", teamURL(te.payments, "/library-skills/lint/copy"), map[string]any{"name": "one-more"}},
	} {
		rec := te.sendJSON(te.maintainer, "POST", w.target, w.body)
		wantCode(t, rec, w.what+" into a full team", http.StatusBadRequest)
		if want := "this team holds 200 skills, the most it can"; errorOf(t, rec) != want {
			t.Errorf("%s: error = %q; want %q", w.what, errorOf(t, rec), want)
		}
	}
	if _, found := te.storedTeamSkill(te.payments, "one-more"); found {
		t.Error("a skill went into a full team")
	}
	// Another team, and the library, still take skills.
	decode[skillWritten](t, te.sendJSON(te.otherMaintainer, "POST", teamURL(te.widgets, "/skills"),
		map[string]any{"name": "one-more", "content": "Text."}), "create in Widgets", http.StatusCreated)
	decode[skillWritten](t, te.sendJSON(te.admin, "POST", "/api/admin/skills",
		map[string]any{"name": "one-more", "content": "Text."}), "create in the library", http.StatusCreated)
}

// A team's writes are audited with the existing actions, the detail led by
// `team=<team name> `, and never with a skill's text.
func TestTeamSkillAudit(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.skill("lint", "Lint text.")
	const marker = "DISTINCTIVE-TEAM-SKILL-TEXT-MARKER"
	skills := teamURL(te.payments, "/skills")
	m := te.maintainer

	decode[skillWritten](t, te.sendJSON(m, "POST", skills, map[string]any{"name": "sec", "content": marker + " one"}), "create", http.StatusCreated)
	decode[skillWritten](t, te.sendJSON(m, "PUT", skills+"/sec", map[string]any{"content": marker + " two", "version": 1}), "update", http.StatusOK)
	decode[skillWritten](t, te.sendJSON(m, "POST", skills+"/sec/copy", map[string]any{"name": "sec2"}), "copy", http.StatusCreated)
	decode[skillWritten](t, te.sendJSON(m, "POST", teamURL(te.payments, "/library-skills/lint/copy"), map[string]any{"name": "lint"}),
		"copy from the library", http.StatusCreated)
	wantCode(t, te.send(m, "DELETE", skills+"/sec2", ""), "delete", http.StatusNoContent)

	for action, want := range map[string][]string{
		"skill_created": {"team=Payments sec: v1"},
		"skill_updated": {"team=Payments sec: v1 -> v2"},
		"skill_copied":  {"team=Payments sec2: from sec", "team=Payments lint: from the library's lint"},
		"skill_deleted": {"team=Payments sec2"},
	} {
		if got := auditDetails(te.env, action); !slices.Equal(got, want) {
			t.Errorf("%s = %q; want %q", action, got, want)
		}
	}
	for _, a := range te.auditEntries() {
		if strings.Contains(a.Detail+a.Action+a.Project+a.Instance, marker) {
			t.Errorf("an audit entry holds a skill's text: %+v", a)
		}
	}
	if strings.Contains(te.logs.String(), marker) {
		t.Error("the log holds a skill's text")
	}
}

const msgTeamSourceWant = "a team installs only from repositories it owns, or a public URL"

// fetchStarter is a stand-in for the Jobs that read a public URL: it starts
// nothing and records the URL of each, and the token each Job would post its
// result with, by fetch ID.
type fetchStarter struct {
	mu     sync.Mutex
	urls   []string
	tokens map[string]string
}

func (l *fetchStarter) LaunchFetch(_ context.Context, p kube.FetchJobParams, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.urls = append(l.urls, p.URL)
	if l.tokens == nil {
		l.tokens = map[string]string{}
	}
	l.tokens[p.FetchID] = token
	return nil
}

// token is the token the Job of fetch id would post its result with.
func (l *fetchStarter) token(id string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tokens[id]
}

// teamFetches is the base of team's skill fetch routes.
func teamFetches(team int64) string { return teamURL(team, "/skill-fetches") }

// fetchDoneAt starts a read on base (a skill-fetches route) as c and waits
// for it, wanting it done; it returns the read's ID and view.
func (te *teamsEnv) fetchDoneAt(c *http.Cookie, base string, body map[string]any) (string, SkillFetchView) {
	te.t.Helper()
	started := decode[SkillFetchStartedView](te.t, te.sendJSON(c, "POST", base, body), "start a fetch on "+base, http.StatusAccepted)
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := getJSON[SkillFetchView](te.env, c, base+"/"+started.ID)
		if v.Status == store.FetchDone {
			return started.ID, v
		}
		if v.Status != store.FetchRunning {
			te.t.Fatalf("fetch = %+v; want done", v)
		}
		if time.Now().After(deadline) {
			te.t.Fatalf("fetch %s still running", started.ID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (te *teamsEnv) fetchCount() int {
	te.t.Helper()
	var n int
	if err := te.db.QueryRow(ctx, `SELECT count(*) FROM skill_fetches`).Scan(&n); err != nil {
		te.t.Fatal(err)
	}
	return n
}

// A team reads only a repository it owns that is switched on, or a public
// URL: a repository it only covers is 403 with the exact text, and so is one
// not switched on that its instance-wide owner tick answers for. The rule is
// the team's, so it holds for an admin on the team's route too. Who may read
// at all is the team's writers: a viewer and another team's maintainer 403,
// anyone else 404. A refused read records nothing.
func TestTeamInstallSource(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	files := map[string]string{"style.md": "Be kind."}
	for _, repo := range []string{"acme/payments", "acme/widgets", "acme/skills"} {
		te.skillRepo("main", repo, "v1.0", commitV1, files)
	}
	base := teamFetches(te.payments)
	read := func(repo string) map[string]any {
		return map[string]any{"instance": "main", "repo": repo, "ref": "v1.0"}
	}

	id, v := te.fetchDoneAt(te.maintainer, base, read("acme/payments"))
	if len(v.Skills) != 1 || v.Skills[0].Name != "style" || v.Skills[0].Taken {
		t.Errorf("read of acme/payments = %+v", v)
	}
	wantResults(t, decode[[]SkillFetchResultView](t, te.sendJSON(te.maintainer, "POST", base+"/"+id+"/install",
		map[string]any{"names": []string{"style"}}), "install", http.StatusOK), SkillFetchResultView{Name: "style", OK: true})
	sk, found := te.storedTeamSkill(te.payments, "style")
	if !found || sk.Source == nil || sk.Source.Repo != "acme/payments" || sk.Source.Commit != commitV1 {
		t.Errorf("installed = %+v, %v", sk, found)
	}
	// The repository's spelling does not matter.
	te.fetchDoneAt(te.maintainer, base, read("ACME/Payments"))

	before := te.fetchCount()
	for name, c := range map[string]*http.Cookie{"maintainer": te.maintainer, "admin": te.admin} {
		rec := te.sendJSON(c, "POST", base, read("acme/widgets"))
		if rec.Code != http.StatusForbidden || errorOf(t, rec) != msgTeamSourceWant {
			t.Errorf("%s reads a repository Payments only covers = %d %s", name, rec.Code, rec.Body)
		}
	}
	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "other maintainer": te.otherMaintainer} {
		rec := te.sendJSON(c, "POST", base, read("acme/payments"))
		if rec.Code != http.StatusForbidden || errorOf(t, rec) != msgTeamSkillWriteWant {
			t.Errorf("%s reads for Payments = %d %s", name, rec.Code, rec.Body)
		}
	}
	wantCode(t, te.sendJSON(te.other, "POST", base, read("acme/payments")), "a person not on Payments", http.StatusNotFound)

	// An instance-wide owner tick answers for every path on main, but a
	// repository not switched on is still refused; a repository another team
	// owns stays refused.
	te.editTeam(te.payments, func(tm *store.Team) {
		tm.Repos = append(tm.Repos, store.TeamRepo{Instance: "main", Project: "", Owner: true})
	})
	for _, repo := range []string{"acme/skills", "acme/widgets"} {
		rec := te.sendJSON(te.maintainer, "POST", base, read(repo))
		if rec.Code != http.StatusForbidden || errorOf(t, rec) != msgTeamSourceWant {
			t.Errorf("read of %s = %d %s", repo, rec.Code, rec.Body)
		}
	}
	if got := te.fetchCount(); got != before {
		t.Errorf("refused reads recorded %d fetches", got-before)
	}

	// A public https URL is any team's.
	starter := &fetchStarter{}
	te.d.fetcher.Image, te.d.fetcher.Launcher = "pergent-sh:test", starter
	started := decode[SkillFetchStartedView](t, te.sendJSON(te.maintainer, "POST", base,
		map[string]any{"url": "https://example.com/skills.git", "ref": "main"}), "read a URL", http.StatusAccepted)
	f, err := te.st.SkillFetch(ctx, started.ID)
	if err != nil || f.Team != te.payments || f.Kind != store.SourceKindURL {
		t.Errorf("URL read = %+v, %v; want Payments' URL read", f, err)
	}
	if len(starter.urls) != 1 || starter.urls[0] != "https://example.com/skills.git" {
		t.Errorf("Jobs started for %q", starter.urls)
	}
}

// The source is checked again on install and update: once the owner tick
// moves to Widgets, Payments' finished reads of acme/payments install and
// update nothing.
func TestTeamInstallRecheck(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.skillRepo("main", "acme/payments", "v1.0", commitV1, map[string]string{"style.md": "Be kind.", "lint.md": "Lint."})
	te.skillRepo("main", "acme/payments", "v1.1", commitV11, map[string]string{"style.md": "Be kinder.", "lint.md": "Lint."})
	base := teamFetches(te.payments)
	m := te.maintainer

	first, _ := te.fetchDoneAt(m, base, map[string]any{"instance": "main", "repo": "acme/payments", "ref": "v1.0"})
	wantResults(t, decode[[]SkillFetchResultView](t, te.sendJSON(m, "POST", base+"/"+first+"/install",
		map[string]any{"names": []string{"style"}}), "install style", http.StatusOK), SkillFetchResultView{Name: "style", OK: true})
	install, _ := te.fetchDoneAt(m, base, map[string]any{"instance": "main", "repo": "acme/payments", "ref": "v1.0"})
	update, uv := te.fetchDoneAt(m, base, map[string]any{"instance": "main", "repo": "acme/payments", "ref": "v1.1",
		"purpose": "update", "fromRef": "v1.0"})
	if len(uv.Updates) != 1 || uv.Updates[0].Name != "style" || uv.Updates[0].State != updateChanged {
		t.Errorf("updates = %+v", uv.Updates)
	}

	te.editTeam(te.payments, func(tm *store.Team) {
		tm.Repos = []store.TeamRepo{{Instance: "main", Project: "acme/payments"}, {Instance: "main", Project: "acme/widgets"}}
	})
	te.editTeam(te.widgets, func(tm *store.Team) {
		tm.Repos = []store.TeamRepo{{Instance: "main", Project: "acme/widgets", Owner: true}, {Instance: "main", Project: "acme/payments", Owner: true}}
	})

	for _, c := range []struct{ id, action, name string }{{install, "install", "lint"}, {update, "update", "style"}} {
		rec := te.sendJSON(m, "POST", base+"/"+c.id+"/"+c.action, map[string]any{"names": []string{c.name}})
		if rec.Code != http.StatusForbidden || errorOf(t, rec) != msgTeamSourceWant {
			t.Errorf("%s after the tick moved = %d %s", c.action, rec.Code, rec.Body)
		}
	}
	if _, found := te.storedTeamSkill(te.payments, "lint"); found {
		t.Error("lint was installed after the owner tick moved")
	}
	if sk, _ := te.storedTeamSkill(te.payments, "style"); sk.Version != 1 || sk.Content != "Be kind." {
		t.Errorf("style = v%d %q; want v1 unchanged", sk.Version, sk.Content)
	}
	if got := auditDetails(te.env, "skill_source_updated"); len(got) != 0 {
		t.Errorf("skill_source_updated = %q; want none", got)
	}
}

// A team's read is the team's: 404 on another team's routes and on the admin
// routes, and a global read is 404 on a team's. Taken lists the scope's own
// skills. Installing and updating add to Payments alone, audited with
// `team=Payments `; a team install takes no addToDefaults.
func TestTeamFetchIsTheTeams(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.skill("style", "Global style.")
	te.teamSkill(te.payments, "lint", "Team lint.")
	te.skillRepo("main", "acme/payments", "v1.0", commitV1, map[string]string{"style.md": "Be kind.", "lint.md": "Lint."})
	te.skillRepo("main", "acme/payments", "v1.1", commitV11, map[string]string{"style.md": "Be kinder.", "lint.md": "Lint."})
	body := map[string]any{"instance": "main", "repo": "acme/payments", "ref": "v1.0"}
	base := teamFetches(te.payments)
	globalBefore := viewNames(getJSON[[]LibrarySkillView](te.env, te.admin, "/api/skills"))

	// An admin's team read and global read, side by side.
	teamRead, tv := te.fetchDoneAt(te.admin, base, body)
	globalRead, gv := te.fetchDoneAt(te.admin, "/api/admin/skill-fetches", body)
	taken := func(v SkillFetchView) map[string]bool {
		out := map[string]bool{}
		for _, s := range v.Skills {
			out[s.Name] = s.Taken
		}
		return out
	}
	if got := taken(tv); !got["lint"] || got["style"] {
		t.Errorf("team read's taken = %v; want lint only", got)
	}
	if got := taken(gv); got["lint"] || !got["style"] {
		t.Errorf("global read's taken = %v; want style only", got)
	}
	te.wantStatus(te.admin, teamFetches(te.widgets)+"/"+teamRead, http.StatusNotFound)
	te.wantStatus(te.admin, "/api/admin/skill-fetches/"+teamRead, http.StatusNotFound)
	te.wantStatus(te.admin, base+"/"+globalRead, http.StatusNotFound)
	for _, action := range []string{"install", "update"} {
		rec := te.sendJSON(te.admin, "POST", teamFetches(te.widgets)+"/"+teamRead+"/"+action, map[string]any{"names": []string{"style"}})
		wantCode(t, rec, action+" on Widgets' route", http.StatusNotFound)
		rec = te.sendJSON(te.admin, "POST", "/api/admin/skill-fetches/"+teamRead+"/"+action, map[string]any{"names": []string{"style"}})
		wantCode(t, rec, action+" on the admin route", http.StatusNotFound)
		rec = te.sendJSON(te.admin, "POST", base+"/"+globalRead+"/"+action, map[string]any{"names": []string{"style"}})
		wantCode(t, rec, action+" of a global read on Payments' route", http.StatusNotFound)
	}

	// A maintainer's read is theirs: not the admin's, not another maintainer's.
	mine, _ := te.fetchDoneAt(te.maintainer, base, body)
	te.wantStatus(te.admin, base+"/"+mine, http.StatusNotFound)
	te.wantStatus(te.maintainer, "/api/admin/skill-fetches/"+mine, http.StatusNotFound)
	te.wantStatus(te.viewer, base+"/"+mine, http.StatusForbidden)

	// No addToDefaults on a team's install.
	rec := te.sendJSON(te.maintainer, "POST", base+"/"+mine+"/install", map[string]any{"names": []string{"style"}, "addToDefaults": false})
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != `the body must be {"names": [the skills to install]}` {
		t.Errorf("install with addToDefaults = %d %s", rec.Code, rec.Body)
	}
	wantResults(t, decode[[]SkillFetchResultView](t, te.sendJSON(te.maintainer, "POST", base+"/"+mine+"/install",
		map[string]any{"names": []string{"style", "lint"}}), "install", http.StatusOK),
		SkillFetchResultView{Name: "style", OK: true}, SkillFetchResultView{Name: "lint", Error: msgSkillExists})

	update, uv := te.fetchDoneAt(te.maintainer, base, map[string]any{"instance": "main", "repo": "acme/payments", "ref": "v1.1",
		"purpose": "update", "fromRef": "v1.0"})
	if len(uv.Updates) != 1 || uv.Updates[0].Name != "style" || uv.Updates[0].State != updateChanged {
		t.Errorf("updates = %+v; want Payments' style alone", uv.Updates)
	}
	wantResults(t, decode[[]SkillFetchResultView](t, te.sendJSON(te.maintainer, "POST", base+"/"+update+"/update",
		map[string]any{"names": []string{"style"}}), "update", http.StatusOK), SkillFetchResultView{Name: "style", OK: true})

	if sk, _ := te.storedTeamSkill(te.payments, "style"); sk.Version != 2 || sk.Content != "Be kinder." {
		t.Errorf("Payments' style = v%d %q; want v2 from v1.1", sk.Version, sk.Content)
	}
	if sk, _ := te.storedSkill("style"); sk.Version != 1 || sk.Content != "Global style." || sk.Source != nil {
		t.Errorf("global style = %+v; want unchanged", sk)
	}
	if got := viewNames(getJSON[[]LibrarySkillView](te.env, te.admin, "/api/skills")); !slices.Equal(got, globalBefore) {
		t.Errorf("GET /api/skills = %v; want %v", got, globalBefore)
	}
	if got := te.teamSkillNames(te.widgets); len(got) != 0 {
		t.Errorf("Widgets' skills = %v; want none", got)
	}
	if got := auditDetails(te.env, "skill_installed"); !slices.Equal(got,
		[]string{"team=Payments style: installed from a repository on main at v1.0 (1111111), v1"}) {
		t.Errorf("skill_installed = %q", got)
	}
	if got := auditDetails(te.env, "skill_source_updated"); !slices.Equal(got,
		[]string{"team=Payments style: v1 -> v2 from a repository on main at v1.1 (2222222)"}) {
		t.Errorf("skill_source_updated = %q", got)
	}
}

// A team has at most 2 reads running at once, of an instance or a URL: a
// third is 429 with the exact text and records nothing. Another team and the
// global library are not held back, and once a read ends the team may start
// another.
func TestTeamFetchLimit(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.skillRepo("main", "acme/payments", "v1.0", commitV1, map[string]string{"style.md": "Be kind."})
	starter := &fetchStarter{}
	te.d.fetcher.Image, te.d.fetcher.Launcher = "pergent-sh:test", starter
	url := map[string]any{"url": "https://example.com/skills.git", "ref": "main"}
	start := func(c *http.Cookie, base string, body map[string]any) *httptest.ResponseRecorder {
		return te.sendJSON(c, "POST", base, body)
	}
	base := teamFetches(te.payments)

	// URL reads stay running: no Job posts a result here.
	var ids []string
	for i := range 2 {
		ids = append(ids, decode[SkillFetchStartedView](t, start(te.maintainer, base, url), fmt.Sprintf("read %d", i+1), http.StatusAccepted).ID)
	}
	before := te.fetchCount()
	for name, body := range map[string]map[string]any{
		"a URL": url, "an instance": {"instance": "main", "repo": "acme/payments", "ref": "v1.0"},
	} {
		for who, c := range map[string]*http.Cookie{"maintainer": te.maintainer, "admin": te.admin} {
			rec := start(c, base, body)
			if rec.Code != http.StatusTooManyRequests || errorOf(t, rec) != "this team has 2 skill reads running: try again when one is done" {
				t.Errorf("third read (%s) by the %s = %d %s", name, who, rec.Code, rec.Body)
			}
		}
	}
	if got := te.fetchCount(); got != before {
		t.Errorf("refused reads recorded %d fetches", got-before)
	}

	wantCode(t, start(te.otherMaintainer, teamFetches(te.widgets), url), "Widgets' read", http.StatusAccepted)
	for i := range 3 {
		wantCode(t, start(te.admin, "/api/admin/skill-fetches", url), fmt.Sprintf("global read %d", i+1), http.StatusAccepted)
	}

	// The first read's Job posts a failure with its token: a URL read holds a
	// token hash, so only the Job's own token ends it.
	if got, err := te.d.fetcher.CompleteJob(ctx, ids[0], starter.token(ids[0]), []byte(`{"error":"it broke"}`)); err != nil || got != skillfetch.JobStored {
		t.Fatalf("the first read's Job result = %v, %v; want stored", got, err)
	}
	wantCode(t, start(te.maintainer, base, url), "a read after one ended", http.StatusAccepted)
}

// newTeamSkillsEnv is a teams env whose main/acme/payments and
// main/acme/widgets are dashboard repositories, not the config file's, so
// their settings can be changed.
func newTeamSkillsEnv(t *testing.T) *teamsEnv {
	t.Helper()
	te := newTeamsEnvWith(t, func(c *config.Config) { c.Repositories = nil })
	te.dashboardRepo("main", "acme/payments", nil)
	te.dashboardRepo("main", "acme/widgets", nil)
	return te
}

const paymentsRepoURL = "/api/repositories/main/acme/payments"

// A repository's skill list names its owner team's skills as team:<name>.
// Only a maintainer of the owner team or an admin changes which team:
// entries it has: a maintainer of a covering team is 403 on a PUT or a reset
// that would drop them, and may still change the rest. The detail carries
// the owner team's skills for anyone who reads the repository.
func TestRepoSettingsTeamEntries(t *testing.T) {
	t.Parallel()
	te := newTeamSkillsEnv(t)
	te.skill("lint", "Lint text.")
	te.teamSkill(te.payments, "sec", "Sec text.")
	settingsURL := paymentsRepoURL + "/settings"
	wantSec := []TeamSkillOptionView{{Name: "sec", Version: 1, Size: len("Sec text.")}}
	stored := func() store.DashboardRepo {
		t.Helper()
		r, found := te.storedRepo("main", "acme/payments")
		if !found {
			t.Fatal("main/acme/payments is gone")
		}
		return r
	}

	v := decode[RepositoryDetailView](t, te.sendJSON(te.maintainer, "PUT", settingsURL,
		map[string]any{"skills": []string{"lint", "team:sec"}}), "PUT as the owner team's maintainer", http.StatusOK)
	if !slices.Equal(v.TeamSkills, wantSec) || !v.CanSetTeamSkills {
		t.Errorf("maintainer: teamSkills = %+v, canSetTeamSkills = %v; want %+v, true", v.TeamSkills, v.CanSetTeamSkills, wantSec)
	}
	if got := stored().Skills; !slices.Equal(got, []string{"lint", "team:sec"}) {
		t.Errorf("stored skills = %q", got)
	}
	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "covering maintainer": te.otherMaintainer} {
		d := decode[RepositoryDetailView](t, te.get(c, paymentsRepoURL), "GET as "+name, http.StatusOK)
		if !slices.Equal(d.TeamSkills, wantSec) || d.CanSetTeamSkills {
			t.Errorf("%s: teamSkills = %+v, canSetTeamSkills = %v; want %+v, false", name, d.TeamSkills, d.CanSetTeamSkills, wantSec)
		}
	}

	// The covering team's maintainer: dropping the entry, or the whole list
	// back to the default, is 403 and nothing is written.
	before := stored()
	for what, body := range map[string]map[string]any{
		"drop team:sec":    {"skills": []string{"lint"}},
		"the default list": {"skills": nil},
		"add another":      {"skills": []string{"lint", "team:sec", "team:other"}},
	} {
		rec := te.sendJSON(te.otherMaintainer, "PUT", settingsURL, body)
		wantCode(t, rec, "covering maintainer: "+what, http.StatusForbidden)
		if errorOf(t, rec) != msgNotOwnerMaintainer {
			t.Errorf("%s: error = %q; want %q", what, errorOf(t, rec), msgNotOwnerMaintainer)
		}
	}
	if after := stored(); !after.UpdatedAt.Equal(before.UpdatedAt) || !slices.Equal(after.Skills, before.Skills) {
		t.Errorf("a refused PUT changed the row: %q", after.Skills)
	}
	// The same team: entries, or other settings, are the covering
	// maintainer's to change.
	decode[RepositoryDetailView](t, te.sendJSON(te.otherMaintainer, "PUT", settingsURL,
		map[string]any{"maxTurns": 50}), "covering maintainer: maxTurns", http.StatusOK)
	decode[RepositoryDetailView](t, te.sendJSON(te.otherMaintainer, "PUT", settingsURL,
		map[string]any{"skills": []string{"team:sec"}, "approve": false}), "covering maintainer: same team: entries", http.StatusOK)
	if got := stored().Skills; !slices.Equal(got, []string{"team:sec"}) {
		t.Errorf("stored skills = %q; want [team:sec]", got)
	}

	// A reset drops the team: entries: the covering maintainer's is 403.
	before = stored()
	rec := te.send(te.otherMaintainer, "POST", paymentsRepoURL+"/settings/reset", "")
	wantCode(t, rec, "covering maintainer: reset", http.StatusForbidden)
	if errorOf(t, rec) != msgNotOwnerMaintainer {
		t.Errorf("reset: error = %q", errorOf(t, rec))
	}
	if after := stored(); !after.UpdatedAt.Equal(before.UpdatedAt) || !slices.Equal(after.Skills, []string{"team:sec"}) {
		t.Errorf("a refused reset changed the row: %q", after.Skills)
	}
	decode[RepositoryDetailView](t, te.send(te.maintainer, "POST", paymentsRepoURL+"/settings/reset", ""), "maintainer: reset", http.StatusOK)
	if got := stored().Skills; got != nil {
		t.Errorf("after the reset skills = %q; want the default list", got)
	}

	// The list's own 400s.
	for _, c := range []struct {
		skills []string
		want   string
	}{
		{[]string{"lint", "team:lint"}, store.CollisionMessage("lint")},
		{[]string{"team:lint", "lint"}, store.CollisionMessage("lint")},
		{[]string{"team:nope"}, `skill "team:nope" is not in the owner team's skills`},
		{[]string{"team:../x"}, `skill "team:../x" is not in the owner team's skills`},
	} {
		rec := te.sendJSON(te.maintainer, "PUT", settingsURL, map[string]any{"skills": c.skills})
		wantCode(t, rec, fmt.Sprintf("PUT %q", c.skills), http.StatusBadRequest)
		if errorOf(t, rec) != c.want {
			t.Errorf("PUT %q: error = %q; want %q", c.skills, errorOf(t, rec), c.want)
		}
	}

	// A repository with no owner team: no team skills to show, and a team:
	// entry needs an owner.
	te.dashboardRepo("main", "acme/gadgets", nil)
	rec = te.sendJSON(te.admin, "PUT", "/api/repositories/main/acme/gadgets/settings", map[string]any{"skills": []string{"team:sec"}})
	wantCode(t, rec, "PUT team:sec with no owner", http.StatusBadRequest)
	if want := `skill "team:sec" needs an owner team: this repository has none`; errorOf(t, rec) != want {
		t.Errorf("no owner: error = %q; want %q", errorOf(t, rec), want)
	}
	d := decode[RepositoryDetailView](t, te.get(te.admin, "/api/repositories/main/acme/gadgets"), "GET with no owner", http.StatusOK)
	if d.TeamSkills == nil || len(d.TeamSkills) != 0 || !d.CanSetTeamSkills {
		t.Errorf("no owner: teamSkills = %#v, canSetTeamSkills = %v; want [], true for an admin", d.TeamSkills, d.CanSetTeamSkills)
	}
}

// A team: entry has no owner team to name outside a repository's settings:
// the default list and a Switch on refuse it.
func TestTeamEntryRefusedElsewhere(t *testing.T) {
	t.Parallel()
	te := newTeamSkillsEnv(t)
	te.teamSkill(te.payments, "sec", "Sec text.")

	rec := te.sendJSON(te.admin, "PUT", "/api/admin/defaults", map[string]any{"skills": []string{"team:sec"}})
	wantCode(t, rec, "PUT the defaults with team:sec", http.StatusBadRequest)
	if errorOf(t, rec) != msgDefaultTeamSkill {
		t.Errorf("defaults: error = %q; want %q", errorOf(t, rec), msgDefaultTeamSkill)
	}
	if got := te.defaultSkills(); len(got) != 0 {
		t.Errorf("default skills = %q", got)
	}

	rec = te.sendJSON(te.admin, "POST", "/api/repositories", map[string]any{"instance": "main", "project": "acme/new",
		"ownerTeam": te.payments, "skills": []string{"team:sec"}})
	wantCode(t, rec, "switch on with team:sec", http.StatusBadRequest)
	if errorOf(t, rec) != msgSwitchOnTeamSkill {
		t.Errorf("switch on: error = %q; want %q", errorOf(t, rec), msgSwitchOnTeamSkill)
	}
	if _, found := te.storedRepo("main", "acme/new"); found {
		t.Error("a refused Switch on switched the repository on")
	}
}

// The team page lists the repositories the team owns that name its skills;
// a team whose skills no repository names lists none.
func TestTeamPageSkillUsers(t *testing.T) {
	t.Parallel()
	te := newTeamSkillsEnv(t)
	te.teamSkill(te.payments, "sec", "Sec text.")
	decode[RepositoryDetailView](t, te.sendJSON(te.maintainer, "PUT", paymentsRepoURL+"/settings",
		map[string]any{"skills": []string{"team:sec"}}), "PUT team:sec", http.StatusOK)

	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "admin": te.admin} {
		v := decode[TeamPageView](t, te.get(c, teamURL(te.payments, "")), "Payments as "+name, http.StatusOK)
		if !slices.Equal(v.SkillUsers, []string{"main/acme/payments"}) {
			t.Errorf("%s: Payments skillUsers = %q; want [main/acme/payments]", name, v.SkillUsers)
		}
	}
	v := decode[TeamPageView](t, te.get(te.otherMaintainer, teamURL(te.widgets, "")), "Widgets", http.StatusOK)
	if v.SkillUsers == nil || len(v.SkillUsers) != 0 {
		t.Errorf("Widgets skillUsers = %#v; want []", v.SkillUsers)
	}
}

// skillNames reads a list as the Settings tab, the default list and a Switch
// on each take it: a team: entry only where it is allowed, its name a
// skill's, and never a name listed both ways.
func TestSkillNamesTeamEntries(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		names     []string
		allowTeam bool
		want      []string
		msg       string
	}{
		{[]string{"lint", "team:sec", "lint", "team:sec"}, true, []string{"lint", "team:sec"}, ""},
		{[]string{"lint", "team:lint"}, true, nil, store.CollisionMessage("lint")},
		{[]string{"team:lint", "lint"}, true, nil, store.CollisionMessage("lint")},
		{[]string{"team:"}, true, nil, `skill "team:" is not in the owner team's skills`},
		{[]string{"team:a b"}, true, nil, `skill "team:a b" is not in the owner team's skills`},
		{[]string{"team:team:x"}, true, nil, `skill "team:team:x" is not in the owner team's skills`},
		{[]string{"../x"}, true, nil, `skill "../x" is not in the skill library`},
		{[]string{"lint", "team:sec"}, false, nil, "refused"},
		{[]string{"lint"}, false, []string{"lint"}, ""},
	} {
		got, msg := skillNames(c.names, c.allowTeam, "refused")
		if msg != c.msg || !slices.Equal(got, c.want) {
			t.Errorf("skillNames(%q, %v) = %q, %q; want %q, %q", c.names, c.allowTeam, got, msg, c.want, c.msg)
		}
	}
	raw := []byte(`["team:sec"]`)
	if _, msg := defaultSkillsSetting(raw, false); msg != msgDefaultTeamSkill {
		t.Errorf("default list: %q", msg)
	}
	if _, _, msg := parseSwitchOnSetup(raw, nil, nil); msg != msgSwitchOnTeamSkill {
		t.Errorf("switch on: %q", msg)
	}
	edit, msg := skillsSetting(raw, false)
	if msg != "" {
		t.Fatalf("settings: %q", msg)
	}
	var row store.DashboardRepo
	edit(&row)
	if !slices.Equal(row.Skills, []string{"team:sec"}) {
		t.Errorf("settings stored %q", row.Skills)
	}
}

// A team skill's text is for the members of the owner team and admins. A
// team that only covers the repository sees the name and version in the
// inputs view, never the text. An owner change clears the kept views, so
// the old owner's text is not served after it.
func TestTeamSkillTextInInputs(t *testing.T) {
	t.Parallel()
	te := newTeamSkillsEnv(t)
	te.teamSkill(te.payments, "sec", "Sec text.")
	if err := te.st.UpsertProject(ctx, store.Project{Instance: "main", ProjectID: testID("acme/payments"), Path: "acme/payments"}); err != nil {
		t.Fatal(err)
	}
	decode[RepositoryDetailView](t, te.sendJSON(te.maintainer, "PUT", paymentsRepoURL+"/settings",
		map[string]any{"skills": []string{"team:sec"}}), "PUT team:sec", http.StatusOK)
	sec := func(c *http.Cookie) InputSkill {
		t.Helper()
		v := getJSON[InputsView](te.env, c, paymentsRepoURL+"/inputs")
		i := slices.IndexFunc(v.Skills, func(s InputSkill) bool { return s.Name == "sec" || s.Name == "team:sec" })
		if i < 0 {
			t.Fatalf("no sec in %+v", v.Skills)
		}
		return v.Skills[i]
	}

	readers := []struct {
		name string
		c    *http.Cookie
		text string
	}{
		{"Payments viewer", te.viewer, "Sec text."},
		{"Payments maintainer", te.maintainer, "Sec text."},
		{"admin", te.admin, "Sec text."},
		{"Widgets viewer (covering)", te.other, ""},
		{"Widgets maintainer (covering)", te.otherMaintainer, ""},
		// Once more: the kept view still has the text.
		{"Payments viewer again", te.viewer, "Sec text."},
	}
	for _, r := range readers {
		s := sec(r.c)
		if s.Name != "sec" || s.Source != inputs.SourceTeam || s.Version != 1 || s.Problem != "" || s.Content != r.text {
			t.Errorf("%s: sec = %+v; want the team skill v1 with text %q", r.name, s, r.text)
		}
	}

	// Released: the kept view is dropped, and the entry now needs an owner.
	wantCode(t, te.send(te.maintainer, "POST", paymentsRepoURL+"/release", "{}"), "release", http.StatusOK)
	want := `skill "team:sec" needs an owner team: this repository has none`
	if s := sec(te.viewer); s.Content != "" || s.Problem != want {
		t.Errorf("after the release: sec = %+v; want the problem %q", s, want)
	}
}

// After a release, a repository's stored team: entries no longer resolve.
// Anyone who may edit the settings can still change the rest and remove the
// entries; nobody can add one (it needs an owner team); and the repository,
// paused, can still be switched on again.
func TestTeamEntriesWithNoOwner(t *testing.T) {
	t.Parallel()
	te := newTeamSkillsEnv(t)
	te.skill("lint", "Lint text.")
	te.teamSkill(te.payments, "sec", "Sec text.")
	te.cat["main"].set("acme/payments")
	settingsURL := paymentsRepoURL + "/settings"
	stored := func() store.DashboardRepo {
		t.Helper()
		r, found := te.storedRepo("main", "acme/payments")
		if !found {
			t.Fatal("main/acme/payments is gone")
		}
		return r
	}
	decode[RepositoryDetailView](t, te.sendJSON(te.maintainer, "PUT", settingsURL,
		map[string]any{"skills": []string{"lint", "team:sec"}}), "PUT team:sec", http.StatusOK)
	wantCode(t, te.send(te.maintainer, "POST", paymentsRepoURL+"/release", "{}"), "release", http.StatusOK)

	decode[RepositoryDetailView](t, te.sendJSON(te.otherMaintainer, "PUT", settingsURL,
		map[string]any{"maxTurns": 50}), "covering maintainer: maxTurns", http.StatusOK)
	if r := stored(); r.MaxTurns == nil || *r.MaxTurns != 50 || !slices.Equal(r.Skills, []string{"lint", "team:sec"}) {
		t.Errorf("after maxTurns: maxTurns %v, skills %q; want 50, [lint team:sec]", r.MaxTurns, r.Skills)
	}
	wantAdd := `skill "team:x" needs an owner team: this repository has none`
	for name, c := range map[string]*http.Cookie{"former owner maintainer": te.maintainer, "covering maintainer": te.otherMaintainer, "admin": te.admin} {
		rec := te.sendJSON(c, "PUT", settingsURL, map[string]any{"skills": []string{"lint", "team:sec", "team:x"}})
		wantCode(t, rec, name+": add team:x", http.StatusBadRequest)
		if errorOf(t, rec) != wantAdd {
			t.Errorf("%s: add team:x: error = %q; want %q", name, errorOf(t, rec), wantAdd)
		}
	}

	// Paused, it switches on again: as it was, and with a new owner team.
	for _, owner := range []any{nil, te.widgets} {
		if _, _, err := te.st.SetDashboardRepoEnabled(ctx, "main", "acme/payments", false); err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"instance": "main", "project": "acme/payments"}
		if owner != nil {
			body["ownerTeam"] = owner
		}
		decode[RepositoryDetailView](t, te.sendJSON(te.admin, "POST", "/api/repositories", body),
			fmt.Sprintf("switch on (owner %v)", owner), http.StatusOK)
		if r := stored(); !r.Enabled || !slices.Equal(r.Skills, []string{"lint", "team:sec"}) {
			t.Errorf("switch on (owner %v): enabled %v, skills %q; want on, [lint team:sec]", owner, r.Enabled, r.Skills)
		}
	}

	// Widgets owns it now and releases it again; Payments, which only covers
	// it, removes the entry.
	wantCode(t, te.send(te.otherMaintainer, "POST", paymentsRepoURL+"/release", "{}"), "Widgets release", http.StatusOK)
	decode[RepositoryDetailView](t, te.sendJSON(te.maintainer, "PUT", settingsURL,
		map[string]any{"skills": []string{"lint"}}), "covering maintainer: remove team:sec", http.StatusOK)
	if got := stored().Skills; !slices.Equal(got, []string{"lint"}) {
		t.Errorf("after the removal skills = %q; want [lint]", got)
	}
}
