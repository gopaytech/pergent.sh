package store

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecordUsage(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "head1", `{"schema_version":1,"status":"completed","skills":[]}`)
	rows := []SkillUsage{{Skill: "security", Verdict: "failed", In: 10, Out: 2, Findings: 1, Blocking: 1}}
	if err := s.RecordUsage(ctx, id, rows); err != nil {
		t.Fatal(err)
	}
	// A second call keeps the first rows: the background fill and the
	// callback can meet.
	if err := s.RecordUsage(ctx, id, []SkillUsage{{Skill: "security", In: 99}}); err != nil {
		t.Fatal(err)
	}
	var in int64
	var recorded bool
	if err := s.pool.QueryRow(ctx, `SELECT u.tokens_in, r.usage_recorded FROM run_usage u JOIN runs r ON r.id = u.run_id WHERE u.run_id = $1::uuid`, id).Scan(&in, &recorded); err != nil {
		t.Fatal(err)
	}
	if in != 10 || !recorded {
		t.Errorf("tokens_in = %d, recorded = %v; want 10, true", in, recorded)
	}
}

// The provider a run launched on is copied to its usage rows, "" when the run
// has none.
func TestRecordUsageCopiesProvider(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	on := seedUsageOn(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "anthropic", "sonnet", skillRow("security", "no_blocking_issues", 1, 0))
	none := seedUsage(t, s, usageMR(7, 2), usageAt(5, 11, 0), TriggerPush, false, "old", skillRow("security", "no_blocking_issues", 1, 0))
	for id, want := range map[string]string{on: "anthropic", none: ""} {
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT provider FROM run_usage WHERE run_id = $1::uuid`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("provider of run %s = %q, want %q", id, got, want)
		}
	}
}

// A merge request lists each model its reviews ran on once, whatever the
// number of skills and reviews, by provider then model. A model of one
// provider is not another provider's of the same name, and a run with no
// model lists none.
func TestUsageByMRListsEachModel(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	two := func(skill string) []SkillUsage {
		return []SkillUsage{skillRow(skill, "no_blocking_issues", 10, 0), skillRow(skill+"2", "no_blocking_issues", 10, 0)}
	}
	seedUsageOn(t, s, usageMR(7, 3), usageAt(5, 10, 0), TriggerPush, false, "openai", "gpt", two("a")...)
	seedUsageOn(t, s, usageMR(7, 3), usageAt(5, 11, 0), TriggerPush, false, "anthropic", "sonnet", two("a")...)
	seedUsageOn(t, s, usageMR(7, 3), usageAt(5, 12, 0), TriggerPush, false, "anthropic", "sonnet", two("a")...)
	seedUsageOn(t, s, usageMR(7, 3), usageAt(5, 13, 0), TriggerPush, false, "gateway", "sonnet", two("a")...)
	// Never recorded: it adds tokens and no model.
	seedUsage(t, s, usageMR(7, 3), usageAt(5, 14, 0), TriggerPush, false, "", skillRow("a", "no_blocking_issues", 10, 0))
	seedUsage(t, s, usageMR(7, 4), usageAt(5, 15, 0), TriggerPush, false, "", skillRow("a", "no_blocking_issues", 10, 0))
	// Another repository's, and one before the period.
	seedUsageOn(t, s, usageMR(8, 3), usageAt(5, 10, 0), TriggerPush, false, "other", "elsewhere", skillRow("a", "no_blocking_issues", 10, 0))
	seedUsageOn(t, s, usageMR(7, 4), usageSince.Add(-time.Second), TriggerPush, false, "old", "too-old", skillRow("a", "no_blocking_issues", 10, 0))

	mrs, err := s.UsageByMR(ctx, mr1.Instance, 7, Period{Since: usageSince}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(mrs) != 2 || mrs[0].IID != 3 || mrs[1].IID != 4 {
		t.Fatalf("UsageByMR = %+v, want !3 then !4", mrs)
	}
	want := []ModelUsed{{"anthropic", "sonnet"}, {"gateway", "sonnet"}, {"openai", "gpt"}}
	if fmt.Sprint(mrs[0].Models) != fmt.Sprint(want) {
		t.Errorf("!3 models = %+v, want %+v", mrs[0].Models, want)
	}
	if len(mrs[1].Models) != 0 {
		t.Errorf("!4 models = %+v, want none: its run has no model", mrs[1].Models)
	}

	// The tokens do not repeat once per model.
	wantTokens(t, "!3", mrs[0].Tokens, TokenSum{In: 90})
}

// A model is told apart by its provider.
func TestUsageByModelSplitsByProvider(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seedUsageOn(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "anthropic", "sonnet", skillRow("a", "no_blocking_issues", 100, 0))
	seedUsageOn(t, s, usageMR(7, 2), usageAt(5, 11, 0), TriggerPush, false, "gateway", "sonnet", skillRow("a", "no_blocking_issues", 50, 0))
	seedUsage(t, s, usageMR(7, 3), usageAt(5, 12, 0), TriggerPush, false, "sonnet", skillRow("a", "no_blocking_issues", 5, 0))

	models, err := s.UsageByModel(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 || models[0].Provider != "anthropic" || models[1].Provider != "gateway" || models[2].Provider != "" || models[2].Name != "sonnet" {
		t.Fatalf("UsageByModel = %+v, want anthropic, gateway and a recorded-before-providers sonnet", models)
	}
	skills, err := s.UsageBySkill(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil || len(skills) != 1 || skills[0].Provider != "" {
		t.Errorf("UsageBySkill = %+v, %v; want one skill with no provider", skills, err)
	}
}

// A run's usage is the sum of its skills, and found only once it is recorded.
func TestRunUsage(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "head1", `{"schema_version":1,"status":"completed","skills":[]}`)
	if tk, found, err := s.RunUsage(ctx, id); err != nil || found || tk != (TokenSum{}) {
		t.Errorf("before = %+v, %v, %v; want 0, 0, false", tk, found, err)
	}
	if err := s.RecordUsage(ctx, id, []SkillUsage{{Skill: "a", In: 10, Out: 2}, {Skill: "b", In: 5, Out: 1}}); err != nil {
		t.Fatal(err)
	}
	if tk, found, err := s.RunUsage(ctx, id); err != nil || !found || tk.In != 15 || tk.Out != 3 {
		t.Errorf("after = %+v, %v, %v; want 15, 3, true", tk, found, err)
	}
}

// Counts the Job didn't report are stored as NULL, and the row takes the
// run's own repository, merge request and trigger.
func TestRecordUsageKeepsUnknownCountsNull(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "head1", `{"schema_version":1,"status":"completed","skills":[]}`)
	zero := int64(0)
	rows := []SkillUsage{
		{Skill: "old", In: 1, Out: 1},
		{Skill: "new", In: 1, Out: 1, CacheRead: &zero, CacheWrite: &zero, Reasoning: &zero},
	}
	if err := s.RecordUsage(ctx, id, rows); err != nil {
		t.Fatal(err)
	}
	for skill, wantNull := range map[string]bool{"old": true, "new": false} {
		var cacheRead, reasoning *int64
		var project string
		var iid int64
		var trigger string
		if err := s.pool.QueryRow(ctx, `SELECT cache_read, reasoning, project_path, mr_iid, trigger FROM run_usage WHERE run_id = $1::uuid AND skill = $2`,
			id, skill).Scan(&cacheRead, &reasoning, &project, &iid, &trigger); err != nil {
			t.Fatal(err)
		}
		if (cacheRead == nil) != wantNull || (reasoning == nil) != wantNull {
			t.Errorf("%s: cache_read nil = %v, reasoning nil = %v; want nil = %v", skill, cacheRead == nil, reasoning == nil, wantNull)
		}
		if project != "acme/widgets" || iid != mr1.IID || trigger != TriggerPush {
			t.Errorf("%s: project %q, iid %d, trigger %q", skill, project, iid, trigger)
		}
	}
}

// A run with no skills is still marked, so the background fill doesn't read
// it again on every start.
func TestRecordUsageNoSkillsMarksTheRun(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "head1", `{"schema_version":1,"status":"completed","skills":[]}`)
	if err := s.RecordUsage(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	var rows int
	var recorded bool
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM run_usage WHERE run_id = $1::uuid), usage_recorded FROM runs WHERE id = $1::uuid`, id).Scan(&rows, &recorded); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || !recorded {
		t.Errorf("rows = %d, recorded = %v; want 0, true", rows, recorded)
	}
}

func TestRunsWithoutUsage(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := reported(t, s, mr1, "head1", `{"schema_version":1,"status":"completed","skills":[]}`)
	b := reported(t, s, mr2, "head2", `{"schema_version":1,"status":"completed","skills":[]}`)
	enqueue(t, s, MRKey{Instance: mr1.Instance, ProjectID: 7, IID: 5}, "head3") // no result yet: never returned
	if err := s.RecordUsage(ctx, a, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunsWithoutUsage(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != b {
		t.Errorf("RunsWithoutUsage = %d runs, want only run %s", len(got), b)
	}
}

var usageSeq atomic.Int64

// usageAt is a moment in March 2026, which the usage tests read from
// usageSince on.
func usageAt(day, hour, minute int) time.Time {
	return time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC)
}

var usageSince = usageAt(1, 0, 0)

// skillRow is one skill's usage with every count reported (cache and
// reasoning as zero).
func skillRow(skill, verdict string, in, out int64) SkillUsage {
	zero := int64(0)
	return SkillUsage{Skill: skill, Verdict: verdict, In: in, Out: out, CacheRead: &zero, CacheWrite: &zero, Reasoning: &zero}
}

// usageMR is merge request iid of project projectID on the test instance.
func usageMR(projectID, iid int64) MRKey {
	return MRKey{Instance: mr1.Instance, ProjectID: projectID, IID: iid}
}

// seedUsage inserts a reported run for mr, as the Job's result came in at the
// given time with the given trigger, kind and model, and records its skills.
// The project's path is acme/p<id>.
func seedUsage(t *testing.T, s *Store, mr MRKey, at time.Time, trigger string, incremental bool, model string, skills ...SkillUsage) string {
	t.Helper()
	return seedUsageOn(t, s, mr, at, trigger, incremental, "", model, skills...)
}

// seedUsageOn is seedUsage for a run that was launched on provider, which is
// "" for a run recorded before providers were.
func seedUsageOn(t *testing.T, s *Store, mr MRKey, at time.Time, trigger string, incremental bool, provider, model string, skills ...SkillUsage) string {
	t.Helper()
	head := fmt.Sprintf("usage%d", usageSeq.Add(1))
	id := reported(t, s, mr, head, `{"schema_version":1,"status":"completed","skills":[]}`)
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET created_at = $2::timestamptz, reported_at = $2::timestamptz, trigger = $3::text,
			incremental = $4::boolean, model = $5::text, project_path = $6::text, provider = NULLIF($7::text, '')
		WHERE id = $1::uuid`,
		id, at, trigger, incremental, model, fmt.Sprintf("acme/p%d", mr.ProjectID), provider); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUsage(ctx, id, skills); err != nil {
		t.Fatal(err)
	}
	return id
}

func wantTokens(t *testing.T, what string, got, want TokenSum) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

func TestUsageByRepository(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// Project 7: two reviews, three skill rows, 185 tokens.
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m",
		skillRow("security", "no_blocking_issues", 100, 50), skillRow("style", "no_blocking_issues", 10, 5))
	seedUsage(t, s, usageMR(7, 2), usageAt(6, 10, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 20, 0))
	// Project 8: one review of 1000 tokens, so it comes first.
	seedUsage(t, s, usageMR(8, 1), usageAt(5, 10, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 1000, 0))
	// Before the period: not counted.
	seedUsage(t, s, usageMR(7, 3), usageAt(1, 0, 0).Add(-time.Second), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 5000, 0))

	got, err := s.UsageByRepository(ctx, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("UsageByRepository = %d repositories, want 2: %+v", len(got), got)
	}
	if got[0].ProjectID != 8 || got[0].ProjectPath != "acme/p8" || got[0].Reviews != 1 {
		t.Errorf("first = %+v, want project 8 with 1 review", got[0])
	}
	wantTokens(t, "project 8", got[0].Tokens, TokenSum{In: 1000})
	if got[1].ProjectID != 7 || got[1].Instance != mr1.Instance || got[1].Reviews != 2 {
		t.Errorf("second = %+v, want project 7 with 2 reviews (once per run, not per skill)", got[1])
	}
	wantTokens(t, "project 7", got[1].Tokens, TokenSum{In: 130, Out: 55})
}

func TestUsageDaily(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 23, 30), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 10, 1))
	seedUsage(t, s, usageMR(7, 2), usageAt(6, 0, 30), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 20, 2))
	seedUsage(t, s, usageMR(7, 3), usageAt(6, 12, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 30, 3))
	seedUsage(t, s, usageMR(8, 1), usageAt(6, 12, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 400, 0))

	all, err := s.UsageDaily(ctx, Period{Since: usageSince}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("UsageDaily(all) = %d days, want 2: %+v", len(all), all)
	}
	if !all[0].Day.Equal(usageAt(5, 0, 0)) || !all[1].Day.Equal(usageAt(6, 0, 0)) || all[0].Day.Location() != time.UTC {
		t.Errorf("days = %v, %v; want midnight UTC of the 5th and the 6th", all[0].Day, all[1].Day)
	}
	wantTokens(t, "5th", all[0].Tokens, TokenSum{In: 10, Out: 1})
	wantTokens(t, "6th", all[1].Tokens, TokenSum{In: 450, Out: 5})

	one, err := s.UsageDaily(ctx, Period{Since: usageSince}, mr1.Instance, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 2 {
		t.Fatalf("UsageDaily(project 7) = %d days, want 2", len(one))
	}
	wantTokens(t, "6th of project 7", one[1].Tokens, TokenSum{In: 50, Out: 5})

	late, err := s.UsageDaily(ctx, Period{Since: usageAt(6, 0, 0)}, "", 0)
	if err != nil || len(late) != 1 {
		t.Fatalf("UsageDaily(since the 6th) = %+v, %v; want 1 day", late, err)
	}
}

func TestUsageRepositoryBySkillMRModel(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// MR 3 is reviewed twice; the later run has the newer title.
	old := seedUsage(t, s, usageMR(7, 3), usageAt(5, 10, 0), TriggerPush, false, "small",
		skillRow("security", "has_blocking_issues", 100, 0), skillRow("style", "failed", 10, 0))
	newer := seedUsage(t, s, usageMR(7, 3), usageAt(6, 10, 0), TriggerPush, false, "big",
		skillRow("security", "no_blocking_issues", 200, 0), skillRow("style", "no_blocking_issues", 20, 0))
	seedUsage(t, s, usageMR(7, 4), usageAt(6, 11, 0), TriggerPush, false, "big", skillRow("security", "no_blocking_issues", 500, 0))
	seedUsage(t, s, usageMR(8, 1), usageAt(6, 11, 0), TriggerPush, false, "other", skillRow("security", "no_blocking_issues", 9999, 0))
	for id, title := range map[string]string{old: "Old title", newer: "New title"} {
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET title = $2::text, web_url = $3::text WHERE id = $1::uuid`, id, title, "https://gitlab.example.com/mr/"+title); err != nil {
			t.Fatal(err)
		}
	}

	skills, err := s.UsageBySkill(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 2 || skills[0].Name != "security" || skills[1].Name != "style" {
		t.Fatalf("UsageBySkill = %+v, want security then style", skills)
	}
	wantTokens(t, "security", skills[0].Tokens, TokenSum{In: 800})
	if skills[0].Runs != 3 || skills[0].Failed != 0 || skills[1].Runs != 2 || skills[1].Failed != 1 {
		t.Errorf("runs/failed = %d/%d and %d/%d; want 3/0 and 2/1", skills[0].Runs, skills[0].Failed, skills[1].Runs, skills[1].Failed)
	}

	models, err := s.UsageByModel(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Name != "big" || models[1].Name != "small" {
		t.Fatalf("UsageByModel = %+v, want big then small", models)
	}
	wantTokens(t, "big", models[0].Tokens, TokenSum{In: 720})
	if models[0].Runs != 2 || models[0].Failed != 0 || models[1].Runs != 1 {
		t.Errorf("runs = %d (failed %d) and %d; want 2 (0) and 1: a run counts once, not per skill", models[0].Runs, models[0].Failed, models[1].Runs)
	}

	mrs, err := s.UsageByMR(ctx, mr1.Instance, 7, Period{Since: usageSince}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(mrs) != 2 || mrs[0].IID != 4 || mrs[1].IID != 3 {
		t.Fatalf("UsageByMR = %+v, want !4 then !3", mrs)
	}
	wantTokens(t, "!3", mrs[1].Tokens, TokenSum{In: 330})
	if mrs[1].Reviews != 2 || mrs[1].Title != "New title" || mrs[1].WebURL != "https://gitlab.example.com/mr/New title" {
		t.Errorf("!3 = %+v, want 2 reviews and the latest title and address", mrs[1])
	}
	top, err := s.UsageByMR(ctx, mr1.Instance, 7, Period{Since: usageSince}, 1)
	if err != nil || len(top) != 1 || top[0].IID != 4 {
		t.Errorf("UsageByMR(limit 1) = %+v, %v; want only !4", top, err)
	}
}

func TestUsageWasted(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// A failed skill counts, a passing skill of the same run doesn't.
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m",
		skillRow("security", "failed", 100, 10), skillRow("style", "no_blocking_issues", 50, 5))
	// A re-run is counted apart, and its failed skill is waste as well.
	seedUsage(t, s, usageMR(7, 2), usageAt(5, 11, 0), "rerun", false, "m", skillRow("security", "no_blocking_issues", 7, 3))
	seedUsage(t, s, usageMR(7, 3), usageAt(5, 12, 0), "rerun_failed", false, "m", skillRow("security", "failed", 20, 0))
	// The first review of an untrusted author's change, once started, is
	// not a re-run.
	seedUsage(t, s, usageMR(7, 5), usageAt(5, 13, 0), TriggerStart, false, "m", skillRow("security", "no_blocking_issues", 4000, 0))
	// Before the period, and another repository: not counted.
	seedUsage(t, s, usageMR(7, 4), usageAt(1, 0, 0).Add(-time.Second), TriggerPush, false, "m", skillRow("security", "failed", 5000, 0))
	seedUsage(t, s, usageMR(8, 1), usageAt(5, 10, 0), TriggerPush, false, "m", skillRow("security", "failed", 9000, 0))

	setState := func(id, state, failure string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET state = $2::text, failure_reason = $3::text, created_at = $4::timestamptz WHERE id = $1::uuid`,
			id, state, failure, usageAt(5, 9, 0)); err != nil {
			t.Fatal(err)
		}
	}
	// A reported run with no result and a reason: no result.
	setState(dispatched(t, s, usageMR(7, 10), "noresult", "tok-noresult"), "reported", "the Job failed")
	// A review with no result that a re-run then superseded still counts as
	// no result, not as superseded.
	setState(dispatched(t, s, usageMR(7, 15), "failedthenrerun", "tok-failedthenrerun"), "superseded", "the Job failed")
	// A reported run with no result and no reason is still being told apart
	// from a failure: not counted.
	setState(dispatched(t, s, usageMR(7, 11), "nofailure", "tok-nofailure"), "reported", "")
	// A superseded run that was dispatched and left no result: superseded.
	setState(dispatched(t, s, usageMR(7, 12), "stopped", "tok-stopped"), "superseded", "")
	// A superseded run that kept its result: neither.
	setState(reported(t, s, usageMR(7, 13), "kept", `{"schema_version":1,"status":"completed","skills":[]}`), "superseded", "")
	// A superseded run that never started: neither.
	setState(enqueue(t, s, usageMR(7, 14), "never"), "superseded", "")

	got, err := s.UsageWasted(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	wantTokens(t, "Failed", got.Failed, TokenSum{In: 120, Out: 10})
	wantTokens(t, "Reruns", got.Reruns, TokenSum{In: 27, Out: 3})
	if got.RerunCount != 2 || got.NoResult != 2 || got.Superseded != 1 {
		t.Errorf("RerunCount, NoResult, Superseded = %d, %d, %d; want 2, 2, 1", got.RerunCount, got.NoResult, got.Superseded)
	}
}

func TestUsageMediansAndOutliers(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	full := func(iid int64, rows ...SkillUsage) string {
		return seedUsage(t, s, usageMR(7, iid), usageAt(5, 10, int(iid)), TriggerPush, false, "m", rows...)
	}
	incremental := func(iid int64, tokens int64) {
		seedUsage(t, s, usageMR(7, iid), usageAt(5, 11, int(iid)), TriggerPush, true, "m", skillRow("security", "no_blocking_issues", tokens, 0))
	}
	full(1, skillRow("security", "no_blocking_issues", 100, 0))
	full(2, skillRow("security", "no_blocking_issues", 60, 40))
	full(3, skillRow("security", "no_blocking_issues", 100, 0))
	// Exactly three times the median, over two skills: not an outlier.
	full(4, skillRow("security", "no_blocking_issues", 200, 0), skillRow("style", "no_blocking_issues", 0, 100))
	over := full(5, skillRow("security", "no_blocking_issues", 300, 1))
	incremental(6, 10)
	incremental(7, 20)
	incremental(8, 30)
	// A re-run of the failed skills covers a subset: in neither kind.
	seedUsage(t, s, usageMR(7, 9), usageAt(5, 12, 0), "rerun_failed", true, "m", skillRow("security", "failed", 9999, 0))

	got, err := s.UsageCostPerReview(ctx, mr1.Instance, 7, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if got.FullMedian == nil || *got.FullMedian != 100 {
		t.Errorf("FullMedian = %v, want 100", got.FullMedian)
	}
	if got.IncrementalMedian == nil || *got.IncrementalMedian != 20 {
		t.Errorf("IncrementalMedian = %v, want 20", got.IncrementalMedian)
	}
	if len(got.Outliers) != 1 {
		t.Fatalf("Outliers = %+v, want only the review of 301 tokens", got.Outliers)
	}
	o := got.Outliers[0]
	if o.RunID != over || o.IID != 5 || o.Incremental || o.Total != 301 || !o.At.Equal(usageAt(5, 10, 5)) {
		t.Errorf("outlier = %+v, want run %s, !5, full, 301 tokens", o, over)
	}

	none, err := s.UsageCostPerReview(ctx, mr1.Instance, 99, Period{Since: usageSince})
	if err != nil {
		t.Fatal(err)
	}
	if none.FullMedian != nil || none.IncrementalMedian != nil || len(none.Outliers) != 0 {
		t.Errorf("without reviews: %+v, want no medians and no outliers", none)
	}
}

// A count the Job didn't report is not zero: the row adds to Unknown and to
// no sum of that count.
func TestUsageCacheUnknown(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	three, four := int64(3), int64(4)
	known := int64(5)
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m",
		SkillUsage{Skill: "old", Verdict: "no_blocking_issues", In: 1, Out: 1, CacheWrite: &three, Reasoning: &four},
		SkillUsage{Skill: "new", Verdict: "no_blocking_issues", In: 1, Out: 1, CacheRead: &known, CacheWrite: &known, Reasoning: &known})

	got, err := s.UsageByRepository(ctx, Period{Since: usageSince})
	if err != nil || len(got) != 1 {
		t.Fatalf("UsageByRepository = %+v, %v", got, err)
	}
	wantTokens(t, "tokens", got[0].Tokens, TokenSum{In: 2, Out: 2, CacheRead: 5, CacheWrite: 8, Reasoning: 9, Unknown: 1})
}

// The rows come oldest first, with a count the Job didn't report as nil, for
// one repository or all, and no more than the limit.
func TestUsageRows(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seedUsage(t, s, usageMR(7, 2), usageAt(6, 10, 0), TriggerPush, true, "m2", skillRow("style", "has_blocking_issues", 20, 2))
	seedUsageOn(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "anthropic", "m1",
		SkillUsage{Skill: "security", Verdict: "no_blocking_issues", In: 10, Out: 1, Findings: 3, Blocking: 1})
	seedUsage(t, s, usageMR(8, 1), usageAt(5, 12, 0), TriggerPush, false, "m1", skillRow("security", "failed", 400, 0))
	// Before the period: not listed.
	seedUsage(t, s, usageMR(7, 3), usageSince.Add(-time.Second), TriggerPush, false, "m1", skillRow("security", "failed", 5000, 0))

	collect := func(instance string, projectID int64, limit int) []UsageRow {
		t.Helper()
		var got []UsageRow
		if err := s.UsageRows(ctx, Period{Since: usageSince}, instance, projectID, limit, func(u UsageRow) error {
			got = append(got, u)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	all := collect("", 0, 100)
	if len(all) != 3 {
		t.Fatalf("UsageRows(all) = %d rows, want 3: %+v", len(all), all)
	}
	if !all[0].ReportedAt.Equal(usageAt(5, 10, 0)) || !all[1].ReportedAt.Equal(usageAt(5, 12, 0)) || !all[2].ReportedAt.Equal(usageAt(6, 10, 0)) {
		t.Errorf("times = %v, %v, %v; want oldest first", all[0].ReportedAt, all[1].ReportedAt, all[2].ReportedAt)
	}
	first := all[0]
	if first.Project != "acme/p7" || first.MR != 1 || first.Trigger != TriggerPush || first.Incremental || first.Model != "m1" ||
		first.Skill != "security" || first.Verdict != "no_blocking_issues" || first.In != 10 || first.Out != 1 ||
		first.Findings != 3 || first.Blocking != 1 || first.Provider != "anthropic" {
		t.Errorf("first = %+v", first)
	}
	if all[1].Provider != "" {
		t.Errorf("second provider = %q, want empty for a run with none", all[1].Provider)
	}
	if first.CacheRead != nil || first.CacheWrite != nil || first.Reasoning != nil {
		t.Errorf("first counts = %v, %v, %v; want nil for what the Job didn't report", first.CacheRead, first.CacheWrite, first.Reasoning)
	}
	if all[2].CacheRead == nil || *all[2].CacheRead != 0 || !all[2].Incremental {
		t.Errorf("third = %+v; want a reported 0 and an incremental review", all[2])
	}
	if one := collect(mr1.Instance, 7, 100); len(one) != 2 {
		t.Errorf("UsageRows(project 7) = %d rows, want 2", len(one))
	}
	if two := collect("", 0, 2); len(two) != 2 || !two[1].ReportedAt.Equal(usageAt(5, 12, 0)) {
		t.Errorf("UsageRows(limit 2) = %+v; want the 2 oldest", two)
	}
	stop := errors.New("stop")
	n := 0
	if err := s.UsageRows(ctx, Period{Since: usageSince}, "", 0, 100, func(UsageRow) error { n++; return stop }); !errors.Is(err, stop) || n != 1 {
		t.Errorf("an error from each: err = %v after %d rows; want it returned after 1", err, n)
	}
}

func TestUsageProjectID(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// A repository's project row is gone once it is switched off, its usage
	// is not: the usage names the project too.
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m1", skillRow("security", "no_blocking_issues", 10, 1))
	id, ok, err := s.UsageProjectID(ctx, mr1.Instance, "ACME/p7")
	if err != nil || !ok || id != 7 {
		t.Errorf("UsageProjectID = %d, %v, %v; want 7 for the path in any case", id, ok, err)
	}
	if _, ok, err := s.UsageProjectID(ctx, mr1.Instance, "acme/none"); ok || err != nil {
		t.Errorf("UsageProjectID of an unknown path = %v, %v", ok, err)
	}
	if _, ok, err := s.UsageProjectID(ctx, "other", "acme/p7"); ok || err != nil {
		t.Errorf("UsageProjectID on another instance = %v, %v", ok, err)
	}
}

// Reviews with no result are counted by the step that failed, "" for a
// failure before any Job. A stopped run and a run that kept its result are
// not counted.
func TestMetricsTotalsNoResultByStep(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	fail := func(mr MRKey, head, step string) {
		t.Helper()
		id := dispatched(t, s, mr, head, "tok-"+head)
		if ok, err := s.ReportFailure(ctx, id, Failure{Reason: "the Job failed", Step: step}, t0); err != nil || !ok {
			t.Fatalf("ReportFailure = %v, %v", ok, err)
		}
	}
	fail(usageMR(9, 1), "aaaa", "clone")
	fail(usageMR(9, 2), "bbbb", "clone")
	fail(usageMR(9, 3), "cccc", "")
	// A superseded run with no failure, and a run that has its result.
	stopped := dispatched(t, s, usageMR(9, 4), "dddd", "tok-dddd")
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET state = 'superseded' WHERE id = $1::uuid`, stopped); err != nil {
		t.Fatal(err)
	}
	seedUsage(t, s, usageMR(9, 5), usageAt(5, 10, 0), TriggerPush, false, "m", skillRow("security", "no_blocking_issues", 1, 1))

	got, err := s.MetricsTotals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[[3]string]int64{}
	for _, n := range got.NoResult {
		counts[[3]string{n.Instance, n.Project, n.Step}] += n.Reviews
	}
	in := mr1.Instance
	want := map[[3]string]int64{{in, "acme/widgets", "clone"}: 2, {in, "acme/widgets", ""}: 1}
	if len(counts) != len(want) || counts[[3]string{in, "acme/widgets", "clone"}] != 2 || counts[[3]string{in, "acme/widgets", ""}] != 1 {
		t.Errorf("no result by step = %v, want %v", counts, want)
	}
}

func TestMetricsTotals(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	security := skillRow("security", "no_blocking_issues", 100, 10)
	security.Findings, security.Blocking = 3, 1
	style := skillRow("style", "has_blocking_issues", 50, 5)
	style.Findings, style.Blocking = 2, 2
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m", security, style)
	seedUsage(t, s, usageMR(7, 2), usageAt(5, 11, 0), TriggerPush, true, "m", skillRow("security", "failed", 20, 0))
	seedUsage(t, s, usageMR(7, 3), usageAt(5, 12, 0), "rerun", false, "other-model", skillRow("security", "no_blocking_issues", 7, 3))
	// A result from an older pergent adds nothing to the sums it didn't report.
	seedUsage(t, s, usageMR(8, 1), usageAt(5, 10, 0), TriggerPush, false, "m", SkillUsage{Skill: "security", Verdict: "no_blocking_issues", In: 1, Out: 1})

	setState := func(id, state, failure string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET state = $2::text, failure_reason = $3::text WHERE id = $1::uuid`, id, state, failure); err != nil {
			t.Fatal(err)
		}
	}
	setState(dispatched(t, s, usageMR(9, 10), "noresult", "tok-noresult"), "reported", "the Job failed")
	setState(dispatched(t, s, usageMR(9, 11), "stopped", "tok-stopped"), "superseded", "")
	setState(dispatched(t, s, usageMR(9, 12), "nofailure", "tok-nofailure"), "reported", "")

	if err := s.UpsertProject(ctx, Project{Instance: mr1.Instance, ProjectID: 7, Path: "acme/p7"}); err != nil {
		t.Fatal(err)
	}
	for i, d := range []Dismissal{
		{MR: usageMR(7, 1), Fingerprint: "a", Severity: "blocking", Skill: "security"},
		{MR: usageMR(7, 2), Fingerprint: "b", Severity: "suggestion", Skill: "security"},
		{MR: usageMR(5, 1), Fingerprint: "c", Severity: "suggestion", Skill: "style"}, // no projects row
	} {
		if _, err := s.Dismiss(ctx, d); err != nil {
			t.Fatalf("Dismiss %d: %v", i, err)
		}
	}

	got, err := s.MetricsTotals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in := mr1.Instance

	tokens := map[[4]string]TokenSum{}
	rows := map[[4]string]int64{}
	for _, u := range got.Tokens {
		tokens[[4]string{u.Instance, u.Project, u.Skill, u.Model}] = u.Tokens
		rows[[4]string{u.Instance, u.Project, u.Skill, u.Model}] = u.Rows
	}
	if rows[[4]string{in, "acme/p7", "security", "m"}] != 2 || rows[[4]string{in, "acme/p8", "security", "m"}] != 1 {
		t.Errorf("token rows = %v, want 2 for p7's security and 1 for p8's (all of p8's unreported)", rows)
	}
	wantTokens(t, "security on p7", tokens[[4]string{in, "acme/p7", "security", "m"}], TokenSum{In: 120, Out: 10})
	wantTokens(t, "security on p7 re-run", tokens[[4]string{in, "acme/p7", "security", "other-model"}], TokenSum{In: 7, Out: 3})
	wantTokens(t, "security on p8", tokens[[4]string{in, "acme/p8", "security", "m"}], TokenSum{In: 1, Out: 1, Unknown: 1})

	reviews := map[[4]string]int64{}
	for _, r := range got.Reviews {
		reviews[[4]string{r.Instance, r.Project, r.Trigger, fmt.Sprint(r.Incremental)}] += r.Reviews
	}
	if reviews[[4]string{in, "acme/p7", TriggerPush, "false"}] != 1 || reviews[[4]string{in, "acme/p7", TriggerPush, "true"}] != 1 ||
		reviews[[4]string{in, "acme/p7", "rerun", "false"}] != 1 {
		t.Errorf("reviews = %v", reviews)
	}

	unfinished := map[string]UnfinishedTotal{}
	for _, u := range got.Unfinished {
		unfinished[u.Instance+" "+u.Project] = u
	}
	if u := unfinished[in+" acme/widgets"]; u.Superseded != 1 {
		t.Errorf("unfinished = %+v, want 1 superseded", got.Unfinished)
	}
	// The failed run was given no step, so it is counted with the empty one.
	if len(got.NoResult) != 1 || got.NoResult[0] != (NoResultTotal{Instance: in, Project: "acme/widgets", Step: "", Reviews: 1}) {
		t.Errorf("no result = %+v, want 1 with no step", got.NoResult)
	}

	runs := map[[4]string]int64{}
	for _, r := range got.SkillRuns {
		runs[[4]string{r.Instance, r.Project, r.Skill, r.Verdict}] = r.Runs
	}
	if runs[[4]string{in, "acme/p7", "security", "no_blocking_issues"}] != 2 || runs[[4]string{in, "acme/p7", "security", "failed"}] != 1 ||
		runs[[4]string{in, "acme/p7", "style", "has_blocking_issues"}] != 1 {
		t.Errorf("skill runs = %v", runs)
	}

	findings := map[[3]string]FindingTotal{}
	for _, f := range got.Findings {
		findings[[3]string{f.Instance, f.Project, f.Skill}] = f
	}
	if f, ok := findings[[3]string{in, "acme/p7", "security"}]; !ok || f.Blocking != 1 || f.Suggestions != 2 {
		t.Errorf("security findings = %+v (found %v), want 1 blocking and 2 suggestions", f, ok)
	}
	if f, ok := findings[[3]string{in, "acme/p7", "style"}]; !ok || f.Blocking != 2 || f.Suggestions != 0 {
		t.Errorf("style findings = %+v (found %v), want 2 blocking and 0 suggestions", f, ok)
	}

	dismissals := map[[3]string]int64{}
	for _, d := range got.Dismissals {
		dismissals[[3]string{d.Instance, d.Project, d.Skill}] = d.Dismissals
	}
	if dismissals[[3]string{in, "acme/p7", "security"}] != 2 || dismissals[[3]string{in, "", "style"}] != 1 {
		t.Errorf("dismissals = %v", dismissals)
	}
}

// Prompt is in, cache read and cache write; Output is out and reasoning; Total
// is both: every part counts the same, with no weight.
func TestTokenSumTotals(t *testing.T) {
	t.Parallel()
	sum := TokenSum{In: 42, CacheRead: 525000, CacheWrite: 75000, Out: 2500, Reasoning: 2000}
	if got := sum.Prompt(); got != 600042 {
		t.Errorf("Prompt = %d, want 600042", got)
	}
	if got := sum.Output(); got != 4500 {
		t.Errorf("Output = %d, want 4500", got)
	}
	if got := sum.Total(); got != 604542 {
		t.Errorf("Total = %d, want 604542", got)
	}
	if got := (TokenSum{In: 100, Out: 20}).Total(); got != 120 {
		t.Errorf("Total of in and out alone = %d, want 120", got)
	}
}

// partsRow is a skill row with all 5 token parts set.
func partsRow(skill string, in, cacheRead, cacheWrite, out, reasoning int64) SkillUsage {
	return SkillUsage{Skill: skill, Verdict: "no_blocking_issues", In: in, Out: out,
		CacheRead: ptrTo(cacheRead), CacheWrite: ptrTo(cacheWrite), Reasoning: ptrTo(reasoning)}
}

// Every ranking sorts by all tokens. A has 2000 in plus out; B has 50110,
// most of it cache read, so B is first. Under in plus out, A (2000) would beat B (110).
func TestUsageRankingCountsAllTokens(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := func() SkillUsage { return skillRow("sk-a", "no_blocking_issues", 1000, 1000) }
	b := func() SkillUsage { return partsRow("sk-b", 10, 50000, 0, 100, 0) }

	// The owner team is set when a row is written, so it comes first.
	team := newTeam(t, s, "Ranking")
	if err := setOwner(t, s, team, TeamRepo{Instance: mr1.Instance, Project: "acme/p40", Owner: true},
		TeamRepo{Instance: mr1.Instance, Project: "acme/p41", Owner: true}); err != nil {
		t.Fatal(err)
	}

	// One repository holds both merge requests, skills and models.
	seedUsage(t, s, usageMR(30, 1), usageAt(5, 10, 0), TriggerPush, false, "m-a", a())
	seedUsage(t, s, usageMR(30, 2), usageAt(5, 11, 0), TriggerPush, false, "m-b", b())
	// Two repositories, one each, and two teams' views of them.
	seedUsage(t, s, usageMR(40, 1), usageAt(5, 12, 0), TriggerPush, false, "m-a", a())
	seedUsage(t, s, usageMR(41, 1), usageAt(5, 13, 0), TriggerPush, false, "m-b", b())
	// Two API clients: the first by name is the smaller.
	ca, cb := newAPIClient(t, s, "a-client"), newAPIClient(t, s, "b-client")
	seedTenantUsage(t, s, ca.ID, "t", "s1", usageAt(5, 14, 0), a())
	seedTenantUsage(t, s, cb.ID, "t", "s1", usageAt(5, 15, 0), b())

	t.Run("repository", func(t *testing.T) {
		got, err := s.UsageByRepository(ctx, Period{Since: usageSince})
		if err != nil {
			t.Fatal(err)
		}
		at := func(project int64) int {
			for i, r := range got {
				if r.ProjectID == project {
					return i
				}
			}
			t.Fatalf("repository %d not listed in %+v", project, got)
			return -1
		}
		if at(41) > at(40) {
			t.Errorf("UsageByRepository = %+v; want the repository of 50110 tokens before 2000", got)
		}
	})
	t.Run("skill", func(t *testing.T) {
		got, err := s.UsageBySkill(ctx, mr1.Instance, 30, Period{Since: usageSince})
		if err != nil || len(got) != 2 || got[0].Name != "sk-b" {
			t.Errorf("UsageBySkill = %+v, %v; want sk-b first", got, err)
		}
	})
	t.Run("model", func(t *testing.T) {
		got, err := s.UsageByModel(ctx, mr1.Instance, 30, Period{Since: usageSince})
		if err != nil || len(got) != 2 || got[0].Name != "m-b" {
			t.Errorf("UsageByModel = %+v, %v; want m-b first", got, err)
		}
	})
	t.Run("merge request", func(t *testing.T) {
		got, err := s.UsageByMR(ctx, mr1.Instance, 30, Period{Since: usageSince}, 10)
		if err != nil || len(got) != 2 || got[0].IID != 2 {
			t.Errorf("UsageByMR = %+v, %v; want merge request 2 first", got, err)
		}
	})
	t.Run("api client", func(t *testing.T) {
		got, err := s.UsageByAPIClient(ctx, Period{Since: usageSince})
		if err != nil || len(got) != 2 || got[0].Name != "b-client" {
			t.Errorf("UsageByAPIClient = %+v, %v; want b-client first", got, err)
		}
	})
	t.Run("team", func(t *testing.T) {
		got, err := s.TeamUsage(ctx, team, Period{Since: usageSince})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Repos) != 2 || got.Repos[0].ProjectID != 41 {
			t.Errorf("TeamUsage repos = %+v; want project 41 first", got.Repos)
		}
		if len(got.Models) != 2 || got.Models[0].Name != "m-b" {
			t.Errorf("TeamUsage models = %+v; want m-b first", got.Models)
		}
	})
}

// UsageBySource sums all 5 parts on each source.
func TestUsageBySourceCountsAllTokens(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Source")
	seedUsage(t, s, usageMR(60, 1), usageAt(5, 10, 0), TriggerPush, false, "m", allParts("security"))
	paid := seedUsage(t, s, usageMR(60, 2), usageAt(5, 11, 0), TriggerPush, false, "m", partsRow("security", 1, 2, 4, 8, 16))
	if _, err := s.pool.Exec(ctx, `UPDATE run_usage SET source = 'team', team_id = $2 WHERE run_id = $1::uuid`, paid, team); err != nil {
		t.Fatal(err)
	}
	global, teamTokens, err := s.UsageBySource(ctx, mr1.Instance, 60, Period{Since: usageSince})
	if err != nil || global != 604542 || teamTokens != 31 {
		t.Errorf("UsageBySource = %d, %d, %v; want 604542 and 31", global, teamTokens, err)
	}
}

// The median and the outlier test read all tokens: reviews that are mostly
// cache read are compared as a whole.
func TestCostPerReviewCountsAllTokens(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	review := func(project, iid, cacheRead int64) {
		seedUsage(t, s, usageMR(project, iid), usageAt(5, 10, int(iid)), TriggerPush, false, "m", partsRow("security", 42, cacheRead, 0, 0, 0))
	}
	// 600042, 600042 and 1800000: the last is under 3 times the median
	// (1800126), so it is not an outlier.
	review(70, 1, 600000)
	review(70, 2, 600000)
	review(70, 3, 1800000-42)
	// The same pair with a review of 4000042 tokens, far above 3 times.
	review(71, 1, 600000)
	review(71, 2, 600000)
	review(71, 3, 4000000)

	got, err := s.UsageCostPerReview(ctx, mr1.Instance, 70, Period{Since: usageSince})
	if err != nil || got.FullMedian == nil || *got.FullMedian != 600042 || len(got.Outliers) != 0 {
		t.Errorf("UsageCostPerReview(under 3x) = %+v, %v; want median 600042 and no outlier", got, err)
	}
	got, err = s.UsageCostPerReview(ctx, mr1.Instance, 71, Period{Since: usageSince})
	if err != nil || got.FullMedian == nil || *got.FullMedian != 600042 || len(got.Outliers) != 1 || got.Outliers[0].IID != 3 || got.Outliers[0].Total != 4000042 {
		t.Errorf("UsageCostPerReview(over 3x) = %+v, %v; want median 600042 and review 3 of 4000042", got, err)
	}
}

// A run's usage is the TokenSum of its skills; an old skill row with NULL
// cache and reasoning adds its in and out, and counts as unknown.
func TestRunUsageAllParts(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "head-parts", `{"schema_version":1,"status":"completed","skills":[]}`)
	if err := s.RecordUsage(ctx, id, []SkillUsage{allParts("a"), {Skill: "b", Verdict: "no_blocking_issues", In: 5, Out: 1}}); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.RunUsage(ctx, id)
	want := TokenSum{In: 47, Out: 2501, CacheRead: 525000, CacheWrite: 75000, Reasoning: 2000, Unknown: 1}
	if err != nil || !found || got != want {
		t.Errorf("RunUsage = %+v, %v, %v; want %+v, true", got, found, err, want)
	}
	if got.Total() != 604548 {
		t.Errorf("RunUsage total = %d, want 604548", got.Total())
	}
	if got, found, err := s.RunUsage(ctx, "00000000-0000-0000-0000-000000000001"); err != nil || found || got != (TokenSum{}) {
		t.Errorf("RunUsage(unknown run) = %+v, %v, %v; want none", got, found, err)
	}
}

// What a skill used on decided changes carries all 5 parts.
func TestUsageOnDecidedChangesAllParts(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	mr := usageMR(80, 1)
	seedUsage(t, s, mr, usageAt(5, 10, 0), TriggerPush, false, "m", allParts("security"))
	storeFates(t, s, mr, "acme/p80", []FindingFate{fate("a", "security", "h", "blocking", "fixed")}, true, false, usageAt(6, 10, 0))
	got, err := s.UsageOnDecidedChanges(ctx, mr.Instance, mr.ProjectID, usageSince)
	if err != nil || len(got) != 1 || got[0].Skill != "security" || got[0].Tokens.Total() != 604542 || got[0].Tokens.CacheRead != 525000 {
		t.Errorf("UsageOnDecidedChanges = %+v, %v; want security with 604542 tokens", got, err)
	}
}

// No read gives a row at Until, and the days it makes are those before it. The
// routes cannot show two of these: a day at Until is left out of a chart by
// its days, and a model of a merge request is not a total.
func TestUsageReadsStopAtUntil(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Until")
	if err := setOwner(t, s, team, TeamRepo{Instance: mr1.Instance, Project: "acme/p40", Owner: true}); err != nil {
		t.Fatal(err)
	}
	until := usageAt(10, 0, 0)
	p := Period{Since: usageSince, Until: until}
	// !1 is reviewed on m-in the last second before Until and on m-end at Until.
	seedUsage(t, s, usageMR(40, 1), until.Add(-time.Second), TriggerPush, false, "m-in", skillRow("security", "no_blocking_issues", 10, 0))
	seedUsage(t, s, usageMR(40, 1), until, TriggerPush, false, "m-end", skillRow("security", "no_blocking_issues", 500, 0))

	days, err := s.UsageDaily(ctx, p, "", 0)
	if err != nil || len(days) != 1 || !days[0].Day.Equal(usageAt(9, 0, 0)) || days[0].Tokens.In != 10 {
		t.Errorf("UsageDaily = %+v, %v; want only 9 March, with 10 in", days, err)
	}
	got, err := s.TeamUsage(ctx, team, p)
	if err != nil || len(got.Daily) != 1 || !got.Daily[0].Day.Equal(usageAt(9, 0, 0)) || got.Tokens.In != 10 || len(got.Models) != 1 {
		t.Errorf("TeamUsage = %+v, %v; want only 9 March, 10 in, 1 model", got, err)
	}
	mrs, err := s.UsageByMR(ctx, mr1.Instance, 40, p, 10)
	if err != nil || len(mrs) != 1 || mrs[0].IID != 1 || mrs[0].Tokens.In != 10 || len(mrs[0].Models) != 1 || mrs[0].Models[0].Model != "m-in" {
		t.Errorf("UsageByMR = %+v, %v; want !1 with 10 in and the model m-in only", mrs, err)
	}
}

// UsageReviews counts runs, not skills, and leaves out a security scan, but
// every model count keeps the scan's tokens. Both stop at Until.
func TestUsageReviewsAndModelsOfAll(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// Project 7: run A has 2 skills (10 + 20 in) on m1, run B has 2 skills (5 + 5)
	// on m2, and a scan (1,000) on m1.
	seedUsage(t, s, usageMR(7, 1), usageAt(5, 10, 0), TriggerPush, false, "m1",
		skillRow("security", "no_blocking_issues", 10, 0), skillRow("style", "no_blocking_issues", 20, 0))
	seedUsage(t, s, usageMR(7, 2), usageAt(6, 10, 0), TriggerPush, false, "m2",
		skillRow("security", "no_blocking_issues", 5, 0), skillRow("style", "no_blocking_issues", 5, 0))
	scan := seedUsage(t, s, usageMR(7, 3), usageAt(6, 11, 0), TriggerPush, false, "m1", skillRow("security-scan", "security", 1000, 0))
	if _, err := s.pool.Exec(ctx, `UPDATE run_usage SET trigger = 'security_scan' WHERE run_id = $1::uuid`, scan); err != nil {
		t.Fatal(err)
	}
	// At Until and before Since: out. Another repository's (300 in): in the models only.
	seedUsage(t, s, usageMR(7, 4), usageAt(10, 0, 0), TriggerPush, false, "m1", skillRow("security", "no_blocking_issues", 7000, 0))
	seedUsage(t, s, usageMR(7, 5), usageSince.Add(-time.Second), TriggerPush, false, "m1", skillRow("security", "no_blocking_issues", 9000, 0))
	seedUsage(t, s, usageMR(8, 1), usageAt(5, 10, 0), TriggerPush, false, "m3", skillRow("security", "no_blocking_issues", 300, 0))
	p := Period{Since: usageSince, Until: usageAt(10, 0, 0)}

	if n, err := s.UsageReviews(ctx, mr1.Instance, 7, p); err != nil || n != 2 {
		t.Errorf("UsageReviews = %d, %v; want 2: runs A and B, not their 4 skills, the scan or the run at Until", n, err)
	}
	// With no end, the run at Until is a third review: the end is what leaves it out.
	if n, err := s.UsageReviews(ctx, mr1.Instance, 7, Period{Since: usageSince}); err != nil || n != 3 {
		t.Errorf("UsageReviews with no end = %d, %v; want 3", n, err)
	}

	got, err := s.UsageByModelAll(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	// m1: 10 + 20 + the scan's 1,000 in 2 runs; m3: 300; m2: 5 + 5.
	if len(got) != 3 || got[0].Name != "m1" || got[1].Name != "m3" || got[2].Name != "m2" {
		t.Fatalf("UsageByModelAll = %+v; want m1, m3, m2", got)
	}
	wantTokens(t, "m1", got[0].Tokens, TokenSum{In: 1030})
	wantTokens(t, "m3", got[1].Tokens, TokenSum{In: 300})
	wantTokens(t, "m2", got[2].Tokens, TokenSum{In: 10})
	if got[0].Runs != 2 || got[2].Runs != 1 {
		t.Errorf("runs = %d for m1, %d for m2; want 2 and 1", got[0].Runs, got[2].Runs)
	}
}
