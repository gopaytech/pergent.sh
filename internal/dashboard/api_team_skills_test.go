package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/inputs"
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
	// Widgets owns this one: its team:sec is Widgets' sec, not Payments'.
	te.dashboardRepo("main", "acme/widgets", func(r *store.DashboardRepo) { r.Skills = []string{"team:sec"} })
	gen := te.d.inputs.generation()

	got := decode[SkillInUseView](t, te.send(te.maintainer, "DELETE", teamURL(te.payments, "/skills/sec"), ""), "DELETE sec in use", http.StatusConflict)
	if !slices.Equal(got.Repositories, []SkillUserRepoView{{Instance: "main", Project: "acme/payments"}}) || got.InDefaults || got.Error == "" {
		t.Errorf("409 = %+v; want main/acme/payments only", got)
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
