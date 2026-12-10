package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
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
	// B's "sec" went, so version 1 of "sec" is A's alone.
	newTeamSkill(t, s, b, "sec", "bravo again")
	v, err := s.LibrarySkillVersion(ctx, TeamLibrary(a), "sec", 1)
	if err != nil || v.Content != "alpha sec" {
		t.Errorf("team A sec v1 = %+v, %v; want A's text", v, err)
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
