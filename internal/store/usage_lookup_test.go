package store

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// addLookup stores the tokens of a lookup or a Test.
func addLookup(t *testing.T, s *Store, u LookupUsage) {
	t.Helper()
	if err := s.AddLookupUsage(ctx, u); err != nil {
		t.Fatalf("AddLookupUsage(%+v): %v", u, err)
	}
}

// The tokens of a lookup, and of a Test, are in every sum, quota and limit. The
// review has 1,000 tokens on a team's entry. On a global entry are its lookup
// (100, all 5 parts), a Test of the repository (10) and a Test of a source of
// another team (1), which belongs to no repository.
func TestLookupTokensCount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	tester, owner := newTeam(t, s, "Tester"), newTeam(t, s, "Owner")
	ownRepo(t, s, owner, mr1.Instance, "acme/p7")
	review := seedUsageOn(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "openai", "review-m",
		skillRow("security", "no_blocking_issues", 900, 100))
	setRun(t, s, review, `model_source = 'team', model_entry_id = 't1', model_team_id = $2`, owner)
	if _, err := s.pool.Exec(ctx, `UPDATE run_usage SET source = 'team', team_id = $2 WHERE run_id = $1::uuid`, review, owner); err != nil {
		t.Fatal(err)
	}

	global, teamEntry := EntryRef{SourceGlobal, "m1"}, EntryRef{SourceTeam, "t1"}
	lookup := LookupUsage{RunID: review, MR: usageMR(7, 1), ProjectPath: "acme/p7", Entry: global, Provider: "anthropic", Model: "lookup-m",
		At:    usageAt(5, 9, 0),
		Usage: toolcall.Usage{In: 60, Out: 20, CacheRead: ptrTo(int64(10)), CacheWrite: ptrTo(int64(6)), Reasoning: ptrTo(int64(4))}}
	repoTest, sourceTest := lookup, lookup
	repoTest.RunID, repoTest.MR.IID, repoTest.At, repoTest.Usage = "", 0, usageAt(6, 9, 0), toolcall.Usage{In: 10}
	sourceTest.RunID, sourceTest.MR, sourceTest.ProjectPath, sourceTest.Team = "", MRKey{}, "", tester
	sourceTest.At, sourceTest.Usage = usageAt(7, 9, 0), toolcall.Usage{In: 1}
	for _, u := range []LookupUsage{lookup, repoTest, sourceTest} {
		addLookup(t, s, u)
	}

	in, all := mr1.Instance, Period{Since: usageSince}
	type named struct {
		provider, name       string
		tokens, runs, failed int64
	}
	namesOf := func(t *testing.T, rows []NamedUsage, err error) []named {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []named
		for _, r := range rows {
			out = append(out, named{r.Provider, r.Name, r.Tokens.Total(), r.Runs, r.Failed})
		}
		return out
	}
	daysOf := func(t *testing.T, rows []DayUsage, err error) []int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, r := range rows {
			out = append(out, r.Tokens.Total())
		}
		return out
	}

	t.Run("quotas", func(t *testing.T) {
		for _, project := range []int64{7, 0} {
			if n, err := s.TokensSince(ctx, in, project, usageSince); err != nil || n != 1110 {
				t.Errorf("TokensSince(%d) = %d, %v; want 1110", project, n, err)
			}
		}
		if n, err := s.TokensSince(ctx, in, 7, usageAt(5, 9, 30)); err != nil || n != 1010 {
			t.Errorf("TokensSince after the lookup = %d, %v; want 1010", n, err)
		}
		if n, err := s.InstanceGlobalTokensSince(ctx, in, usageSince); err != nil || n != 110 {
			t.Errorf("InstanceGlobalTokensSince = %d, %v; want 110: the review ran on a team's key", n, err)
		}
	})
	t.Run("limits", func(t *testing.T) {
		got, err := s.EntryTokensSince(ctx, usageSince)
		want := []EntryTokens{{global, tester, 1}, {global, owner, 110}, {teamEntry, owner, 1000}}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("EntryTokensSince = %+v, %v; want %+v", got, err, want)
		}
		got, err = s.EntryTokensSince(ctx, usageAt(6, 0, 0))
		want = []EntryTokens{{global, tester, 1}, {global, owner, 10}}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("EntryTokensSince of 6 March = %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("by repository", func(t *testing.T) {
		got, err := s.UsageByRepository(ctx, all)
		if err != nil || len(got) != 1 {
			t.Fatalf("UsageByRepository = %+v, %v; want acme/p7 alone, no row for the Test of a source", got, err)
		}
		if r := got[0]; r.Instance != in || r.ProjectID != 7 || r.ProjectPath != "acme/p7" || r.Tokens.Total() != 1110 || r.Reviews != 1 ||
			r.GlobalTokens != 110 || r.TeamTokens != 1000 {
			t.Errorf("repository = %+v; want 1110 tokens (110 global, 1000 team) and 1 review", r)
		}
		if g, tm, err := s.UsageBySource(ctx, in, 7, all); err != nil || g != 110 || tm != 1000 {
			t.Errorf("UsageBySource = %d, %d, %v; want 110 and 1000", g, tm, err)
		}
	})
	t.Run("by day", func(t *testing.T) {
		rows, err := s.UsageDaily(ctx, all, "", 0)
		if got := daysOf(t, rows, err); !slices.Equal(got, []int64{1100, 10, 1}) {
			t.Errorf("every repository = %v; want 1100, 10 and 1", got)
		}
		rows, err = s.UsageDaily(ctx, all, in, 7)
		if got := daysOf(t, rows, err); !slices.Equal(got, []int64{1100, 10}) {
			t.Errorf("the repository = %v; want 1100 and 10", got)
		}
	})
	t.Run("by skill", func(t *testing.T) {
		rows, err := s.UsageBySkill(ctx, in, 7, all)
		// The Test is no run.
		want := []named{{"", "security", 1000, 1, 0}, {"", "knowledge-lookup", 110, 1, 0}}
		if got := namesOf(t, rows, err); !slices.Equal(got, want) {
			t.Errorf("UsageBySkill = %+v; want %+v", got, want)
		}
	})
	t.Run("by model", func(t *testing.T) {
		rows, err := s.UsageByModel(ctx, in, 7, all)
		want := []named{{"openai", "review-m", 1000, 1, 0}, {"anthropic", "lookup-m", 110, 1, 0}}
		if got := namesOf(t, rows, err); !slices.Equal(got, want) {
			t.Errorf("UsageByModel = %+v; want %+v", got, want)
		}
		rows, err = s.UsageByModelAll(ctx, all)
		want[1].tokens = 111
		if got := namesOf(t, rows, err); !slices.Equal(got, want) {
			t.Errorf("UsageByModelAll = %+v; want %+v", got, want)
		}
	})
	t.Run("by merge request", func(t *testing.T) {
		got, err := s.UsageByMR(ctx, in, 7, all, 10)
		if err != nil || len(got) != 1 {
			t.Fatalf("UsageByMR = %+v, %v; want !1 alone, no row for the Test", got, err)
		}
		if m := got[0]; m.IID != 1 || m.Tokens.Total() != 1100 || m.Reviews != 1 || !slices.Equal(m.Models, []ModelUsed{{"openai", "review-m"}}) {
			t.Errorf("!1 = %+v; want 1100 tokens, 1 review, and only the model that reviewed", m)
		}
	})
	t.Run("rows", func(t *testing.T) {
		var got []UsageRow
		if err := s.UsageRows(ctx, all, "", 0, 100, func(u UsageRow) error {
			if u.Skill == "knowledge-lookup" {
				got = append(got, u)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		row := UsageRow{ReportedAt: usageAt(5, 9, 0), Instance: in, Project: "acme/p7", MR: 1, Trigger: "knowledge_lookup", Provider: "anthropic",
			Model: "lookup-m", Skill: "knowledge-lookup", In: 60, Out: 20, CacheRead: ptrTo(int64(10)), CacheWrite: ptrTo(int64(6)),
			Reasoning: ptrTo(int64(4)), Source: SourceGlobal}
		test := row
		test.ReportedAt, test.MR, test.In, test.Out, test.CacheRead, test.CacheWrite, test.Reasoning = usageAt(6, 9, 0), 0, 10, 0, ptrTo(int64(0)), ptrTo(int64(0)), ptrTo(int64(0))
		if want := []UsageRow{row, test}; !reflect.DeepEqual(got, want) {
			t.Errorf("rows = %+v; want %+v", got, want)
		}
	})
	t.Run("metrics", func(t *testing.T) {
		got, err := s.MetricsTotals(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var tokens int64
		for _, u := range got.Tokens {
			if u.Instance == "" || u.Project == "" {
				t.Errorf("a metric with no repository: %+v", u)
			}
			if u.Skill == "knowledge-lookup" && u.Model == "lookup-m" {
				tokens += u.Tokens.Total()
			}
		}
		if tokens != 110 {
			t.Errorf("metrics tokens of the lookup = %d; want 110", tokens)
		}
	})
	t.Run("tests of sources", func(t *testing.T) {
		got, err := s.UsageOfSourceTests(ctx, all)
		if err != nil {
			t.Fatal(err)
		}
		wantTokens(t, "every team's", got, TokenSum{In: 1})
		if got, err := s.UsageOfSourceTests(ctx, Period{Since: usageSince, Until: usageAt(7, 9, 0)}); err != nil || got != (TokenSum{}) {
			t.Errorf("before the Test = %+v, %v; want none", got, err)
		}
	})
	t.Run("by team", func(t *testing.T) {
		got, err := s.TeamUsage(ctx, owner, all)
		if err != nil || got.Tokens.Total() != 1110 || got.Tests != (TokenSum{}) || got.Reviews != 1 || len(got.Repos) != 1 ||
			got.Repos[0].ProjectPath != "acme/p7" || got.Repos[0].Tokens.Total() != 1110 || got.Repos[0].Reviews != 1 {
			t.Errorf("the owner = %+v, %v; want 1110 tokens, all in acme/p7, 1 review and no Tests", got, err)
		}
		if got, want := namesOf(t, got.Models, nil), []named{{"openai", "review-m", 1000, 1, 0}, {"anthropic", "lookup-m", 110, 1, 0}}; !slices.Equal(got, want) {
			t.Errorf("the owner's models = %+v; want %+v", got, want)
		}
		got, err = s.TeamUsage(ctx, tester, all)
		if err != nil || got.Tokens.Total() != 1 || got.Tests.Total() != 1 || got.Reviews != 0 || len(got.Repos) != 0 {
			t.Errorf("the tester = %+v, %v; want 1 token, in Tests, and no repository", got, err)
		}
		if days := daysOf(t, got.Daily, nil); !slices.Equal(days, []int64{1}) {
			t.Errorf("the tester's days = %v; want 1", days)
		}
	})
}

// A multi review has its total in run_usage and each Job in run_usage_by_model.
// Its lookup, on the entry and the model of reviewer 1, counts once beside them.
func TestLookupOfMultiReviewCountsOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id, ms := multiReviewWithEntries(t, s, mr1, "a1", 2)
	setRun(t, s, id, `model_source = 'global', model_entry_id = 'e1', provider = 'p1', model = 'm1'`)
	for i, in := range []int64{100, 50} {
		doneReviewer(t, s, ms[i].ID, `{"status":"completed"}`)
		if err := s.RecordReviewMemberUsage(ctx, ms[i].ID, []SkillUsage{{Skill: "security", In: in}}); err != nil {
			t.Fatal(err)
		}
	}
	judgeRun(t, s, id, JudgeRow{Reviewers: []int{1, 2}, Provider: "anthropic", Model: "judge-m", Entry: judgeEntry})
	if err := s.RecordJudgeUsage(ctx, id, []SkillUsage{{Skill: "security", In: 20}}); err != nil {
		t.Fatal(err)
	}
	addLookup(t, s, LookupUsage{RunID: id, MR: mr1, ProjectPath: "acme/widgets", Entry: EntryRef{SourceGlobal, "e1"}, Provider: "p1", Model: "m1",
		At: t0, Usage: toolcall.Usage{In: 1000}})

	since := t0.Add(-time.Hour)
	if n, err := s.InstanceGlobalTokensSince(ctx, mr1.Instance, since); err != nil || n != 1100 {
		t.Errorf("InstanceGlobalTokensSince = %d, %v; want 1100: reviewer 1 and the lookup", n, err)
	}
	if n, err := s.TokensSince(ctx, mr1.Instance, mr1.ProjectID, since); err != nil || n != 1170 {
		t.Errorf("TokensSince = %d, %v; want 1170", n, err)
	}
	entries, err := s.EntryTokensSince(ctx, since)
	want := []EntryTokens{{Ref: EntryRef{SourceGlobal, "e1"}, Tokens: 1100}, {Ref: EntryRef{SourceTeam, "e2"}, Tokens: 50},
		{Ref: EntryRef{SourceTeam, "j1"}, Tokens: 20}}
	if err != nil || !slices.Equal(entries, want) {
		t.Errorf("EntryTokensSince = %+v, %v; want %+v", entries, err, want)
	}
	models, err := s.UsageByModel(ctx, mr1.Instance, mr1.ProjectID, Period{Since: since})
	if err != nil {
		t.Fatal(err)
	}
	got := map[ModelUsed]int64{}
	for _, m := range models {
		got[ModelUsed{m.Provider, m.Name}] = m.Tokens.Total()
	}
	if want := map[ModelUsed]int64{{"p1", "m1"}: 1100, {"p2", "m2"}: 50, {"anthropic", "judge-m"}: 20}; !reflect.DeepEqual(got, want) {
		t.Errorf("UsageByModel = %v; want %v", got, want)
	}
}

// A push replaced a review after its lookup, so the lookup is all it used. Its
// tokens count, and no number of reviews, skills or findings moves.
func TestLookupIsNoReview(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")
	ownRepo(t, s, team, mr1.Instance, "acme/p7")
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 100, 50))
	replaced := enqueue(t, s, usageMR(7, 2), "replaced")
	setRun(t, s, replaced, `state = 'superseded', created_at = $2, project_path = 'acme/p7', title = 'Add login'`, usageAt(6, 10, 0))
	for iid := range int64(2) { // both are decided, so their skills are counted
		storeFates(t, s, usageMR(7, iid+1), "acme/p7", []FindingFate{fate("a", "security", "h", "blocking", "fixed")}, true, false, usageAt(7, 10, 0))
	}

	in, all := mr1.Instance, Period{Since: usageSince}
	type counts struct {
		repoReviews, reviews, teamReviews, teamRepoReviews int64
		wasted                                             WastedUsage
		cost                                               CostPerReview
		decided                                            []SkillTokens
		metrics                                            MetricsTotals // without Tokens
	}
	read := func() (c counts, tokens int64) {
		t.Helper()
		repos, err := s.UsageByRepository(ctx, all)
		if err != nil || len(repos) != 1 {
			t.Fatalf("UsageByRepository = %+v, %v; want acme/p7", repos, err)
		}
		c.repoReviews, tokens = repos[0].Reviews, repos[0].Tokens.Total()
		if c.reviews, err = s.UsageReviews(ctx, in, 7, all); err != nil {
			t.Fatal(err)
		}
		tu, err := s.TeamUsage(ctx, team, all)
		if err != nil || len(tu.Repos) != 1 || tu.Tokens.Total() != tokens {
			t.Fatalf("TeamUsage = %+v, %v; want acme/p7 and %d tokens", tu, err, tokens)
		}
		c.teamReviews, c.teamRepoReviews = tu.Reviews, tu.Repos[0].Reviews
		if c.wasted, err = s.UsageWasted(ctx, in, 7, all); err != nil {
			t.Fatal(err)
		}
		if c.cost, err = s.UsageCostPerReview(ctx, in, 7, all); err != nil {
			t.Fatal(err)
		}
		if c.decided, err = s.UsageOnDecidedChanges(ctx, in, 7, usageSince); err != nil {
			t.Fatal(err)
		}
		if c.metrics, err = s.MetricsTotals(ctx); err != nil {
			t.Fatal(err)
		}
		c.metrics.Tokens = nil
		return c, tokens
	}

	before, tokens := read()
	if tokens != 150 || before.repoReviews != 1 || before.reviews != 1 || before.teamReviews != 1 || before.cost.FullMedian == nil ||
		len(before.decided) != 1 || len(before.metrics.Reviews) != 1 || len(before.metrics.SkillRuns) != 1 || len(before.metrics.Findings) != 1 {
		t.Fatalf("before = %+v with %d tokens; want 1 review of 150 tokens in every count", before, tokens)
	}
	addLookup(t, s, LookupUsage{RunID: replaced, MR: usageMR(7, 2), ProjectPath: "acme/p7", Entry: EntryRef{SourceGlobal, "m1"},
		Provider: "anthropic", Model: "lookup-m", At: usageAt(6, 10, 1), Usage: toolcall.Usage{In: 9000}})
	after, tokens := read()
	if tokens != 9150 {
		t.Errorf("tokens = %d; want 9150", tokens)
	}
	if !reflect.DeepEqual(after, before) {
		t.Errorf("counts = %+v\nwant the ones before the lookup: %+v", after, before)
	}

	// The merge request is listed, with no review and no model that reviewed.
	mrs, err := s.UsageByMR(ctx, in, 7, all, 10)
	if err != nil || len(mrs) != 2 {
		t.Fatalf("UsageByMR = %+v, %v; want !2 and !1", mrs, err)
	}
	if m := mrs[0]; m.IID != 2 || m.Title != "Add login" || m.Tokens.Total() != 9000 || m.Reviews != 0 || len(m.Models) != 0 {
		t.Errorf("!2 = %+v; want 9000 tokens, no review and no model", m)
	}
	if m := mrs[1]; m.IID != 1 || m.Tokens.Total() != 150 || m.Reviews != 1 {
		t.Errorf("!1 = %+v; want 150 tokens and 1 review", m)
	}
}

// A repository that used tokens only for lookups is found by its path, as one
// with reviews is.
func TestUsageProjectIDOfLookup(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	addLookup(t, s, LookupUsage{MR: MRKey{Instance: mr1.Instance, ProjectID: 9}, ProjectPath: "acme/p9", Entry: EntryRef{SourceGlobal, "m1"},
		Provider: "openai", Model: "m", At: usageAt(5, 10, 0).Add(time.Second), Usage: toolcall.Usage{In: 1}})
	if id, ok, err := s.UsageProjectID(ctx, mr1.Instance, "Acme/p9"); err != nil || !ok || id != 9 {
		t.Errorf("UsageProjectID = %d, %v, %v; want 9", id, ok, err)
	}
}
