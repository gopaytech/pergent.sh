package engine

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/store"
)

// ownerTeam makes a team that owns the test repository and returns its id.
func makeOwnerTeam(t *testing.T, env *testEnv, name string) int64 {
	t.Helper()
	tm, err := env.Store.CreateTeam(env.ctx, name, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Store.UpdateTeam(env.ctx, tm.ID, func(x *store.Team) error {
		x.Repos = append(x.Repos, store.TeamRepo{Instance: testInstance, Project: testProjectPath, Owner: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tm.ID
}

// teamSkill adds a skill to a team's own skills.
func teamSkill(t *testing.T, env *testEnv, team int64, name, content string) {
	t.Helper()
	if _, err := env.Store.CreateLibrarySkill(env.ctx, store.TeamLibrary(team), store.NewSkill{Name: name, Content: content, Actor: "test"}); err != nil {
		t.Fatalf("CreateLibrarySkill(team, %s): %v", name, err)
	}
}

// A repository naming "team:sec" gets the owner team's skill under the plain
// name, and the run records source "team" and the team skill's version.
func TestDispatchTeamSkill(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.Engine.Config.Repositories[0].Skills = []string{"team:sec"}
	team := makeOwnerTeam(t, env, "Platform")
	teamSkill(t, env, team, "sec", "---\nname: sec\n---\nTeam security rules.\n")
	if _, err := env.Store.UpdateLibrarySkill(env.ctx, store.TeamLibrary(team), "sec",
		"---\nname: sec\n---\nTeam security rules, edited.\n", "test", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	id, _ := queue(env)

	dispatch(t, env)

	r := env.Run(id)
	if r.State != store.Running {
		t.Fatalf("state = %s (%s)\n%s", r.State, r.FailureReason, env.Logs())
	}
	if got := jobInputs(t, env, id); !strings.Contains(got, "Team security rules, edited.") {
		t.Errorf("inputs = %q, want the team skill", got)
	}
	if want := map[string]string{"sec": "team"}; !reflect.DeepEqual(r.SkillSources, want) {
		t.Errorf("skill sources = %v, want %v", r.SkillSources, want)
	}
	if want := map[string]int{"sec": 2}; !reflect.DeepEqual(r.SkillVersions, want) {
		t.Errorf("skill versions = %v, want %v", r.SkillVersions, want)
	}
}

// A team: entry that can't be had fails the run with no Job: no owner, an
// owner team without it. Nothing falls back to a global skill of that name.
func TestDispatchTeamSkillFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		owner bool
		want  string
	}{
		{"no owner", false, `skill "team:sec" needs an owner team: this repository has none`},
		{"owner without it", true, `skill "team:sec" is not in the owner team's skills`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			env.AddSkill("sec", "---\nname: sec\n---\nGlobal sec.\n") // never a fallback
			env.Engine.Config.Repositories[0].Skills = []string{"team:sec"}
			if tc.owner {
				makeOwnerTeam(t, env, "Platform")
			}
			id, _ := queue(env)

			dispatch(t, env)

			r := env.Run(id)
			if r.State != store.Reported || r.FailureReason != tc.want {
				t.Fatalf("run = %s %q, want reported %q", r.State, r.FailureReason, tc.want)
			}
			if len(env.Jobs()) != 0 {
				t.Errorf("a job was launched")
			}
			if a := attentionItem(t, env, attSkillMissing); a == nil || a.Message != tc.want {
				t.Errorf("attention skill_missing = %+v, want %q", a, tc.want)
			}
		})
	}
}

// A kept skill that was the library's "b" at version 1 and is now the owner
// team's "b" at version 1 is not the same skill: the re-run is a full one.
func TestIncrementalSourceChange(t *testing.T) {
	t.Parallel()
	env, head, base := twoSkills(t, map[string]int{"a": 1, "b": 1})
	team := makeOwnerTeam(t, env, "Platform")
	teamSkill(t, env, team, "b", "---\nname: b\n---\nTeam b.\n")
	env.Engine.Config.Repositories[0].Skills = []string{"a", "team:b"}

	r := dispatchRerun(t, env, head, base)

	if r.Trigger != store.TriggerRerun || r.SkillSubset != nil || r.BaseRunID != nil {
		t.Errorf("run = %q %v %v, want a full re-run", r.Trigger, r.SkillSubset, r.BaseRunID)
	}
	if want := map[string]string{"a": "library", "b": "team"}; !reflect.DeepEqual(r.SkillSources, want) {
		t.Errorf("skill sources = %v, want %v", r.SkillSources, want)
	}
	if !strings.Contains(env.Logs(), "a skill changed since the earlier result") {
		t.Errorf("the reason was not logged:\n%s", env.Logs())
	}
}

// storedContent is the content the library of sc holds for name, as a
// dispatch reads it.
func storedContent(t *testing.T, env *testEnv, sc store.SkillScope, name string) []byte {
	t.Helper()
	k, _, err := env.Store.LibrarySkill(env.ctx, sc, name)
	if err != nil {
		t.Fatalf("LibrarySkill(%s): %v", name, err)
	}
	return []byte(k.Content)
}

// A kept team skill is the owner team's: when the repository's owner moves
// to another team whose "b" is at the same version number but has other
// text, the earlier result of "b" was made under the old team's text, so the
// re-run is a full one. With the same owner and text, b is kept.
func TestIncrementalOwnerTeamChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		move      bool // the owner moves to another team before the re-run
		noHashes  bool // the earlier run recorded no hashes (an older run)
		wantKept  bool
		wantInLog string
	}{
		{name: "owner moved, same version, other text", move: true, wantInLog: "a skill changed since the earlier result"},
		{name: "same owner, same text", wantKept: true},
		{name: "no hash recorded for the team skill", noHashes: true, wantInLog: "a skill changed since the earlier result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env.AddSkill("a", "---\nname: a\n---\nCheck a.\n")
			env.Engine.Config.Repositories[0].Skills = []string{"a", "team:b"}
			teamA := makeOwnerTeam(t, env, "Platform")
			teamSkill(t, env, teamA, "b", "---\nname: b\n---\nPlatform b.\n")
			head := sha('a')
			base := env.Publish(1, head, resultFor(t, head, namedSkill(t, "a", "failed", "", ""), namedSkill(t, "b", "no_blocking_issues", "", "")))
			// What a dispatch of the earlier run records: b is team A's.
			var hashes map[string]string
			if !tc.noHashes {
				hashes = skillHashes(map[string][]byte{
					"a": storedContent(t, env, store.GlobalLibrary, "a"),
					"b": storedContent(t, env, store.TeamLibrary(teamA), "b"),
				})
			}
			if err := env.Store.SetRunInputs(env.ctx, base, "m", 0,
				map[string]string{"a": "library", "b": "team"}, map[string]int{"a": 1, "b": 1}, hashes); err != nil {
				t.Fatal(err)
			}
			if tc.move {
				if _, released, err := env.Store.ReleaseOwner(env.ctx, testInstance, testProjectPath, teamA); err != nil || !released {
					t.Fatalf("ReleaseOwner = %v, %v", released, err)
				}
				teamB := makeOwnerTeam(t, env, "Payments")
				teamSkill(t, env, teamB, "b", "---\nname: b\n---\nPayments b.\n")
			}

			r := dispatchRerun(t, env, head, base)

			kept := r.Trigger == store.TriggerRerunFailed && slices.Equal(r.SkillSubset, []string{"a"}) && r.BaseRunID != nil && *r.BaseRunID == base
			full := r.Trigger == store.TriggerRerun && r.SkillSubset == nil && r.BaseRunID == nil
			if tc.wantKept && !kept {
				t.Errorf("run = %q %v %v, want the re-run of a with b kept from %s\n%s", r.Trigger, r.SkillSubset, r.BaseRunID, base, env.Logs())
			}
			if !tc.wantKept && !full {
				t.Errorf("run = %q %v %v, want a full re-run", r.Trigger, r.SkillSubset, r.BaseRunID)
			}
			if tc.wantInLog != "" && !strings.Contains(env.Logs(), tc.wantInLog) {
				t.Errorf("the reason %q was not logged:\n%s", tc.wantInLog, env.Logs())
			}
			if tc.move {
				if got := jobInputs(t, env, r.ID); !strings.Contains(got, "Payments b.") || strings.Contains(got, "Platform b.") {
					t.Errorf("inputs = %q, want the new owner team's b", got)
				}
			}
		})
	}
}

// A kept skill's text is the earlier run's when the hashes match. An earlier
// run with no hash for it is judged as before for a library or repository
// skill, but a team skill can't be shown to be the same team's.
func TestKeptTextChanged(t *testing.T) {
	t.Parallel()
	was := map[string]string{"b": "h1"}
	for _, tc := range []struct {
		name      string
		was       map[string]string
		now, src  string
		wantDiffs bool
	}{
		{"same hash, library", was, "h1", "library", false},
		{"same hash, team", was, "h1", "team", false},
		{"same hash, repository folder", was, "h1", ".pergent/skills", false},
		{"other hash, library", was, "h2", "library", true},
		{"other hash, team", was, "h2", "team", true},
		{"other hash, repository folder", was, "h2", ".agents/skills", true},
		{"no hashes, library", nil, "h1", "library", false},
		{"no hashes, repository folder", nil, "h1", ".pergent/skills", false},
		{"no hashes, team", nil, "h1", "team", true},
		{"no hash for this skill, team", map[string]string{"other": "h1"}, "h1", "team", true},
	} {
		if got := keptTextChanged(tc.was, "b", tc.now, tc.src); got != tc.wantDiffs {
			t.Errorf("%s: keptTextChanged = %v, want %v", tc.name, got, tc.wantDiffs)
		}
	}
}
