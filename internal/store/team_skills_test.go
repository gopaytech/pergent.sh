package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func newTeamSkill(t *testing.T, s *Store, team int64, name, content string) {
	t.Helper()
	if _, err := s.CreateLibrarySkill(ctx, TeamLibrary(team), NewSkill{Name: name, Content: content, Actor: "alice", At: t0}); err != nil {
		t.Fatalf("CreateLibrarySkill(team %d, %s): %v", team, name, err)
	}
}

func skillNames(t *testing.T, s *Store, sc SkillScope) []string {
	t.Helper()
	list, err := s.LibrarySkills(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, k := range list {
		names = append(names, k.Name)
	}
	return names
}

func TestTeamSkillsAreScoped(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	newSkill(t, s, "lint", "global lint")
	newTeamSkill(t, s, a, "lint", "alpha lint")
	newTeamSkill(t, s, a, "sec", "alpha sec")
	newTeamSkill(t, s, b, "sec", "bravo sec")

	if got := skillNames(t, s, GlobalLibrary); !slices.Equal(got, []string{"lint"}) {
		t.Errorf("global skills = %v; want [lint]", got)
	}
	if got := skillNames(t, s, TeamLibrary(a)); !slices.Equal(got, []string{"lint", "sec"}) {
		t.Errorf("team A skills = %v; want [lint sec]", got)
	}
	if _, _, err := s.LibrarySkill(ctx, TeamLibrary(b), "lint"); !errors.Is(err, ErrSkillNotFound) {
		t.Errorf("team B reading lint = %v; want ErrSkillNotFound", err)
	}
	if _, err := s.UpdateLibrarySkill(ctx, TeamLibrary(b), "lint", "hijack", "bob", 1, t0); !errors.Is(err, ErrSkillNotFound) {
		t.Errorf("team B updating lint = %v; want ErrSkillNotFound", err)
	}
	if got, _, err := s.LibrarySkill(ctx, TeamLibrary(a), "lint"); err != nil || got.Content != "alpha lint" || got.Version != 1 {
		t.Errorf("team A lint = %+v, %v; want unchanged", got, err)
	}
	if got, _, err := s.LibrarySkill(ctx, GlobalLibrary, "lint"); err != nil || got.Content != "global lint" {
		t.Errorf("global lint = %+v, %v; want unchanged", got, err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(b), "sec", nil); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.LibrarySkill(ctx, TeamLibrary(a), "sec"); err != nil || got.Content != "alpha sec" {
		t.Errorf("team A sec after B deleted its own = %+v, %v; want kept", got, err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(b), "lint", nil); !errors.Is(err, ErrSkillNotFound) {
		t.Errorf("team B deleting lint = %v; want ErrSkillNotFound", err)
	}
	// B's "sec" went but its versions stay: each team reads its own version 1.
	newTeamSkill(t, s, b, "sec", "bravo again")
	v, err := s.LibrarySkillVersion(ctx, TeamLibrary(a), "sec", 1)
	if err != nil || v.Content != "alpha sec" {
		t.Errorf("team A sec v1 = %+v, %v; want A's text", v, err)
	}
	if v, err := s.LibrarySkillVersion(ctx, TeamLibrary(b), "sec", 1); err != nil || v.Content != "bravo sec" {
		t.Errorf("team B sec v1 = %+v, %v; want B's text", v, err)
	}
	if _, err := s.LibrarySkillVersion(ctx, GlobalLibrary, "sec", 1); !errors.Is(err, ErrSkillNotFound) {
		t.Errorf("global sec v1 = %v; want ErrSkillNotFound", err)
	}
}

func TestTeamSkillVersionsNumberPerTeam(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	newTeamSkill(t, s, a, "x", "one")
	for i, text := range []string{"two", "three"} {
		v, err := s.UpdateLibrarySkill(ctx, TeamLibrary(a), "x", text, "bob", i+1, t0)
		if err != nil || v != i+2 {
			t.Fatalf("UpdateLibrarySkill = %d, %v; want %d", v, err, i+2)
		}
	}
	got, versions, err := s.LibrarySkill(ctx, TeamLibrary(a), "x")
	if err != nil || got.Version != 3 || len(versions) != 3 {
		t.Fatalf("team A x = %+v, %d versions, %v; want version 3", got, len(versions), err)
	}
	vb, err := s.CreateLibrarySkill(ctx, TeamLibrary(b), NewSkill{Name: "x", Content: "b", At: t0})
	if err != nil || vb != 1 {
		t.Errorf("team B x = %d, %v; want 1", vb, err)
	}
	vg, err := s.CreateLibrarySkill(ctx, GlobalLibrary, NewSkill{Name: "x", Content: "g", At: t0})
	if err != nil || vg != 1 {
		t.Errorf("global x = %d, %v; want 1", vg, err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(a), "x", nil); err != nil {
		t.Fatal(err)
	}
	va, err := s.CreateLibrarySkill(ctx, TeamLibrary(a), NewSkill{Name: "x", Content: "again", At: t0})
	if err != nil || va != 4 {
		t.Errorf("team A x re-created = %d, %v; want 4", va, err)
	}
}

func TestTeamSkillsFullPerScope(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	for i := 0; i < MaxLibrarySkills; i++ {
		newTeamSkill(t, s, a, fmt.Sprintf("skill-%03d", i), "x")
	}
	_, err := s.CreateLibrarySkill(ctx, TeamLibrary(a), NewSkill{Name: "one-too-many", Content: "x", At: t0})
	if !errors.Is(err, ErrLibraryFull) || !errors.Is(err, ErrTeamLibraryFull) {
		t.Fatalf("the 201st skill of team A = %v; want ErrLibraryFull and ErrTeamLibraryFull", err)
	}
	newTeamSkill(t, s, b, "one-too-many", "x")
	newSkill(t, s, "one-too-many", "x")
}

func TestTeamDeleteRemovesSkills(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	for _, team := range []int64{a, b} {
		newTeamSkill(t, s, team, "lint", "text")
		if _, err := s.pool.Exec(ctx, `INSERT INTO skill_fetches (id, kind, purpose, team_id, created_at, expires_at)
			VALUES (gen_random_uuid(), 'url', 'install', $1, $2, $2)`, team, t0); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.DeleteTeam(ctx, a, nil); err != nil || !ok {
		t.Fatalf("DeleteTeam = %v, %v", ok, err)
	}
	count := func(table string, team int64) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE team_id = $1`, team).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"team_skills", "team_skill_versions", "skill_fetches"} {
		if n := count(table, a); n != 0 {
			t.Errorf("%s rows of the deleted team = %d; want 0", table, n)
		}
		if n := count(table, b); n != 1 {
			t.Errorf("%s rows of the other team = %d; want 1", table, n)
		}
	}
}

// A team skill's save takes the team row before the skill row, as a team
// delete does, so the 2 never deadlock: a save that meets a delete waits
// for it and then finds no skill.
func TestTeamSkillSaveWaitsForTeamDelete(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, installed := range []bool{false, true} {
		team := newTeam(t, s, fmt.Sprintf("Alpha-%v", installed))
		newTeamSkill(t, s, team, "sec", "text")
		if installed {
			if _, err := s.pool.Exec(ctx, `UPDATE team_skills SET source_kind = 'url', source_url = 'https://example.com/sec.md'
				WHERE team_id = $1`, team); err != nil {
				t.Fatal(err)
			}
		}
		// A delete in progress: the team row is held FOR UPDATE, as
		// DeleteTeam holds it.
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM teams WHERE id = $1 FOR UPDATE`, team); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			var err error
			if installed {
				_, err = s.UpdateInstalledSkill(ctx, TeamLibrary(team), "sec", "new", "alice",
					SkillSource{Kind: "url", URL: "https://example.com/sec.md"}, t0)
			} else {
				_, err = s.UpdateLibrarySkill(ctx, TeamLibrary(team), "sec", "new", "alice", 1, t0)
			}
			done <- err
		}()
		time.Sleep(200 * time.Millisecond) // the save waits on the team row
		if _, err := tx.Exec(ctx, `DELETE FROM teams WHERE id = $1`, team); err != nil {
			t.Fatalf("installed %v: deleting the team = %v; want nil (no deadlock)", installed, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrSkillNotFound) {
			t.Errorf("installed %v: the save after the delete = %v; want ErrSkillNotFound", installed, err)
		}
	}
}

func TestPreviousReleaseSeesNoTeamRows(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newTeam(t, s, "Alpha")
	newTeamSkill(t, s, a, "only-team", "text")
	for _, table := range []string{"library_skills", "library_skill_versions"} {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows = %d, %v; want 0 (the previous release reads them with no filter)", table, n, err)
		}
	}
}

// ownedRepo stores a dashboard repository on instance main and gives team
// its owner tick at the repository level.
func ownedRepo(t *testing.T, s *Store, team int64, project string, skills ...string) {
	t.Helper()
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: project, Skills: skills}); err != nil {
		t.Fatalf("UpsertDashboardRepo(%s): %v", project, err)
	}
	if team == 0 {
		return
	}
	if err := setOwner(t, s, team, TeamRepo{Instance: "main", Project: project, Owner: true}); err != nil {
		t.Fatal(err)
	}
}

func TestResolveTeamSkills(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newTeam(t, s, "Alpha")
	ownedRepo(t, s, a, "acme/a")
	newSkill(t, s, "lint", "global lint")
	newTeamSkill(t, s, a, "sec", "alpha sec")
	if _, err := s.UpdateLibrarySkill(ctx, TeamLibrary(a), "sec", "alpha sec 2", "bob", 1, t0); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/a"}, []string{"lint", "team:sec"})
	if err != nil {
		t.Fatal(err)
	}
	if k := got.Skills["lint"]; k.Version != 1 || k.Content != "global lint" {
		t.Errorf("lint = %+v; want the global v1", k)
	}
	if k := got.Skills["team:sec"]; k.Version != 2 || k.Content != "alpha sec 2" || k.Name != "sec" {
		t.Errorf("team:sec = %+v; want A's sec v2", k)
	}
	if got.Owner != a || got.Missing != nil || got.Problem() != "" {
		t.Errorf("owner %d, missing %v, problem %q; want %d, none, none", got.Owner, got.Missing, got.Problem(), a)
	}
	// No team: entry: the owner is not read.
	if got, err := s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/a"}, []string{"lint"}); err != nil || got.Owner != 0 {
		t.Errorf("ResolveLibrary(lint) = %+v, %v; want owner 0", got, err)
	}
}

func TestResolveTeamSkillInstanceOwner(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newTeam(t, s, "Alpha")
	if err := setOwner(t, s, a, TeamRepo{Instance: "main", Owner: true}); err != nil {
		t.Fatal(err)
	}
	newTeamSkill(t, s, a, "sec", "alpha sec")
	got, err := s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/a"}, []string{"team:sec"})
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := got.Skills["team:sec"]; !ok || k.Content != "alpha sec" || got.Owner != a || got.Problem() != "" {
		t.Errorf("ResolveLibrary(team:sec) = %+v; want A's sec through the instance entry", got)
	}
}

func TestResolveTeamSkillNoFallback(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	newSkill(t, s, "sec", "global sec")
	newTeamSkill(t, s, a, "sec", "alpha sec")

	got, err := s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/none"}, []string{"team:sec"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 0 || !slices.Equal(got.Missing, []string{"team:sec"}) ||
		got.Problem() != `skill "team:sec" needs an owner team: this repository has none` {
		t.Errorf("no owner: %+v, problem %q; want team:sec missing for want of an owner", got, got.Problem())
	}
	if got, err := s.ResolveLibrary(ctx, nil, []string{"team:sec"}); err != nil || len(got.Skills) != 0 ||
		got.Problem() != `skill "team:sec" needs an owner team: this repository has none` {
		t.Errorf("nil repo: %+v, %v; want team:sec missing", got, err)
	}

	ownedRepo(t, s, b, "acme/b")
	got, err = s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/b"}, []string{"team:sec"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 0 || got.Owner != b || !slices.Equal(got.Missing, []string{"team:sec"}) ||
		got.Problem() != `skill "team:sec" is not in the owner team's skills` {
		t.Errorf("owner B without sec: %+v, problem %q; want team:sec missing, never A's or the global", got, got.Problem())
	}
}

func TestResolveCollision(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newTeam(t, s, "Alpha")
	ownedRepo(t, s, a, "acme/a")
	newSkill(t, s, "lint", "global lint")
	newTeamSkill(t, s, a, "lint", "alpha lint")
	got, err := s.ResolveLibrary(ctx, &RepoRef{Instance: "main", Project: "acme/a"}, []string{"lint", "team:lint"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 2 || got.Problem() != CollisionMessage("lint") {
		t.Errorf("ResolveLibrary(lint, team:lint) = %+v, problem %q; want %q", got, got.Problem(), CollisionMessage("lint"))
	}
}

func TestSaveTeamEntries(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	newTeamSkill(t, s, a, "sec", "alpha sec")
	ownedRepo(t, s, a, "acme/a")
	ownedRepo(t, s, 0, "acme/none")
	set := func(project string, skills ...string) error {
		_, err := s.UpdateDashboardRepo(ctx, "main", project, func(r *DashboardRepo) { r.Skills = skills })
		return err
	}
	if err := set("acme/a", "team:sec"); err != nil {
		t.Fatalf("saving team:sec on A's repository = %v", err)
	}
	if r, _, err := s.DashboardRepo(ctx, "main", "acme/a"); err != nil || !slices.Equal(r.Skills, []string{"team:sec"}) {
		t.Errorf("A's repository skills = %v, %v; want [team:sec]", r.Skills, err)
	}
	var missing *MissingSkillError
	if err := set("acme/none", "team:sec"); !errors.As(err, &missing) || *missing != (MissingSkillError{Name: "team:sec", NoOwner: true}) ||
		!errors.Is(err, ErrSkillNotFound) {
		t.Errorf("saving team:sec with no owner = %#v; want a MissingSkillError with NoOwner", err)
	}

	// B owns a repository naming team:sec (saved before B lost its own sec):
	// it resolves against B, so it does not hold A's sec.
	newTeamSkill(t, s, b, "sec", "bravo sec")
	ownedRepo(t, s, b, "acme/b")
	if err := set("acme/b", "team:sec"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(b), "sec", nil); err == nil {
		t.Fatal("deleting B's sec while B's repository names it = nil; want in use")
	}
	if err := set("acme/b"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(b), "sec", nil); err != nil {
		t.Fatal(err)
	}
	// A team: entry the row holds is not checked again (a review fails on
	// it); one a save adds is.
	if _, err := s.pool.Exec(ctx, `UPDATE dashboard_repos SET skills = '{team:sec}' WHERE project = 'acme/b'`); err != nil {
		t.Fatal(err)
	}
	if err := set("acme/b", "team:sec"); err != nil {
		t.Errorf("keeping team:sec on B's repository without B's sec = %v; want nil", err)
	}
	if err := set("acme/b"); err != nil {
		t.Fatal(err)
	}
	if err := set("acme/b", "team:sec"); !errors.As(err, &missing) || *missing != (MissingSkillError{Name: "team:sec"}) {
		t.Errorf("adding team:sec on B's repository without B's sec = %#v; want a MissingSkillError", err)
	}

	want := []RepoRef{{Instance: "main", Project: "acme/a"}}
	for _, name := range []string{"sec", ""} {
		if got, err := s.TeamSkillUsers(ctx, a, name); err != nil || !slices.Equal(got, want) {
			t.Errorf("TeamSkillUsers(A, %q) = %v, %v; want %v", name, got, err, want)
		}
	}
	if got, err := s.TeamSkillUsers(ctx, a, "other"); err != nil || len(got) != 0 {
		t.Errorf("TeamSkillUsers(A, other) = %v, %v; want none", got, err)
	}
	var inUse *SkillInUseError
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(a), "sec", nil); !errors.As(err, &inUse) || inUse.InDefaults ||
		!slices.Equal(inUse.Repos, want) {
		t.Errorf("deleting A's sec = %#v; want in use by A's repository alone", err)
	}
	if err := set("acme/a"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLibrarySkill(ctx, TeamLibrary(a), "sec", nil); err != nil {
		t.Errorf("deleting A's sec once only B's repository names team:sec = %v; want nil", err)
	}
}

// After a release, a repository's stored team: entries no longer resolve.
// A save checks only the team: entries it adds, so the rest of the row can
// still change, the entries can be removed, and a paused repository can be
// switched on again; a new team: entry still needs an owner.
func TestStoredTeamEntriesNotCheckedAgain(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, b := newTeam(t, s, "Alpha"), newTeam(t, s, "Bravo")
	newTeamSkill(t, s, a, "sec", "alpha sec")
	newSkill(t, s, "lint", "lint text")
	ownedRepo(t, s, a, "acme/a")
	update := func(apply func(*DashboardRepo)) error {
		_, err := s.UpdateDashboardRepo(ctx, "main", "acme/a", apply)
		return err
	}
	stored := func() DashboardRepo {
		t.Helper()
		r, found, err := s.AnyDashboardRepo(ctx, "main", "acme/a")
		if err != nil || !found {
			t.Fatalf("AnyDashboardRepo = %v, %v", found, err)
		}
		return r
	}
	if err := update(func(r *DashboardRepo) { r.Skills = []string{"team:sec"} }); err != nil {
		t.Fatal(err)
	}
	if _, released, err := s.ReleaseOwner(ctx, "main", "acme/a", a); err != nil || !released {
		t.Fatalf("ReleaseOwner = %v, %v", released, err)
	}

	turns := 7
	if err := update(func(r *DashboardRepo) { r.MaxTurns = &turns }); err != nil {
		t.Errorf("changing max turns with a stored team:sec and no owner = %v; want nil", err)
	}
	if r := stored(); r.MaxTurns == nil || *r.MaxTurns != 7 || !slices.Equal(r.Skills, []string{"team:sec"}) {
		t.Errorf("after the save: maxTurns %v, skills %q; want 7, [team:sec]", r.MaxTurns, r.Skills)
	}
	if err := update(func(r *DashboardRepo) { r.Skills = []string{"lint", "team:sec"} }); err != nil {
		t.Errorf("adding a global skill beside the stored team:sec = %v; want nil", err)
	}
	var missing *MissingSkillError
	if err := update(func(r *DashboardRepo) { r.Skills = []string{"lint", "team:sec", "team:x"} }); !errors.As(err, &missing) ||
		*missing != (MissingSkillError{Name: "team:x", NoOwner: true}) {
		t.Errorf("adding team:x with no owner = %#v; want a MissingSkillError with NoOwner", err)
	}
	if err := update(func(r *DashboardRepo) { r.Skills = []string{"lint", "gone", "team:sec"} }); !errors.As(err, &missing) ||
		*missing != (MissingSkillError{Name: "gone"}) {
		t.Errorf("adding a global name not in the library = %#v; want a MissingSkillError", err)
	}
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/a", Skills: []string{"team:sec"}}); err != nil {
		t.Errorf("an upsert keeping team:sec = %v; want nil", err)
	}

	// Paused with the stored entry and no owner: it switches on again.
	if _, _, err := s.SetDashboardRepoEnabled(ctx, "main", "acme/a", false); err != nil {
		t.Fatal(err)
	}
	if found, resumed, err := s.ResumeDashboardRepo(ctx, "main", "acme/a", nil); err != nil || !found || !resumed {
		t.Errorf("ResumeDashboardRepo = %v, %v, %v; want resumed", found, resumed, err)
	}
	if _, _, err := s.SetDashboardRepoEnabled(ctx, "main", "acme/a", false); err != nil {
		t.Fatal(err)
	}
	res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/a"}, b, nil)
	if err != nil || !res.Resumed {
		t.Errorf("SwitchOnOwned by Bravo = %+v, %v; want resumed", res, err)
	}
	if r := stored(); !r.Enabled || !slices.Equal(r.Skills, []string{"team:sec"}) {
		t.Errorf("after switching on: enabled %v, skills %q; want true, [team:sec]", r.Enabled, r.Skills)
	}

	// Removing the entry is always possible.
	if err := update(func(r *DashboardRepo) { r.Skills = nil }); err != nil {
		t.Errorf("removing team:sec = %v; want nil", err)
	}
}

func TestLibrarySizeCountsTeam(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newTeam(t, s, "Alpha")
	ownedRepo(t, s, a, "acme/a")
	newSkill(t, s, "lint", strings.Repeat("l", 10))
	newTeamSkill(t, s, a, "sec", strings.Repeat("s", 20))
	newTeamSkill(t, s, newTeam(t, s, "Bravo"), "sec", strings.Repeat("b", 40))
	repo := &RepoRef{Instance: "main", Project: "acme/a"}
	if n, err := s.LibrarySize(ctx, repo, []string{"lint", "team:sec"}); err != nil || n != 30 {
		t.Errorf("LibrarySize(repo, lint, team:sec) = %d, %v; want 30", n, err)
	}
	if n, err := s.LibrarySize(ctx, nil, []string{"team:sec"}); err != nil || n != 0 {
		t.Errorf("LibrarySize(nil, team:sec) = %d, %v; want 0", n, err)
	}
	if n, err := s.LibrarySize(ctx, &RepoRef{Instance: "main", Project: "acme/none"}, []string{"lint", "team:sec"}); err != nil || n != 10 {
		t.Errorf("LibrarySize(no owner, lint, team:sec) = %d, %v; want 10", n, err)
	}
}
