package store

import (
	"errors"
	"testing"
)

// These need no database.

func TestMissingSkillMessage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		entry   string
		noOwner bool
		want    string
	}{
		{"lint", false, `skill "lint" is not in the skill library`},
		{"lint", true, `skill "lint" is not in the skill library`},
		{"team:sec", true, `skill "team:sec" needs an owner team: this repository has none`},
		{"team:sec", false, `skill "team:sec" is not in the owner team's skills`},
	} {
		if got := MissingSkillMessage(c.entry, c.noOwner); got != c.want {
			t.Errorf("MissingSkillMessage(%q, %t) = %q; want %q", c.entry, c.noOwner, got, c.want)
		}
	}
	err := error(&MissingSkillError{Name: "team:sec", NoOwner: true})
	if !errors.Is(err, ErrSkillNotFound) || err.Error() != `store: skill "team:sec" needs an owner team: this repository has none` {
		t.Errorf("MissingSkillError = %q; want the no-owner text, matching ErrSkillNotFound", err)
	}
}

func TestCollisionMessage(t *testing.T) {
	t.Parallel()
	want := `skill "lint" and "team:lint" can't both be on: a review knows a skill by its name`
	if got := CollisionMessage("lint"); got != want {
		t.Errorf("CollisionMessage(lint) = %q; want %q", got, want)
	}
}

func TestResolvedLibraryProblem(t *testing.T) {
	t.Parallel()
	have := func(entries ...string) map[string]LibrarySkill {
		m := map[string]LibrarySkill{}
		for _, e := range entries {
			m[e] = LibrarySkill{}
		}
		return m
	}
	for name, c := range map[string]struct {
		r    ResolvedLibrary
		want string
	}{
		"good":                 {ResolvedLibrary{Skills: have("lint", "team:sec"), Owner: 1}, ""},
		"empty":                {ResolvedLibrary{}, ""},
		"global missing":       {ResolvedLibrary{Skills: have("a"), Missing: []string{"gone", "team:x"}, Owner: 1}, `skill "gone" is not in the skill library`},
		"team missing":         {ResolvedLibrary{Missing: []string{"team:x", "gone"}, Owner: 1}, `skill "team:x" is not in the owner team's skills`},
		"no owner":             {ResolvedLibrary{Missing: []string{"team:x"}}, `skill "team:x" needs an owner team: this repository has none`},
		"collision first":      {ResolvedLibrary{Skills: have("lint", "team:lint"), Missing: []string{"gone"}, Owner: 1}, CollisionMessage("lint")},
		"collision of missing": {ResolvedLibrary{Skills: have("lint"), Missing: []string{"team:lint"}}, CollisionMessage("lint")},
		"first collision":      {ResolvedLibrary{Skills: have("b", "team:b", "a", "team:a"), Owner: 1}, CollisionMessage("a")},
	} {
		if got := c.r.Problem(); got != c.want {
			t.Errorf("%s: Problem() = %q; want %q", name, got, c.want)
		}
	}
}
