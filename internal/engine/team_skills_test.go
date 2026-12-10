package engine

import (
	"reflect"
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
