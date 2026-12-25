package store

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

func ptrTo[T any](v T) *T { return &v }

func TestDashboardReposCRUD(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	if rows, err := s.DashboardRepos(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("DashboardRepos on an empty store = %v, %v", rows, err)
	}
	if _, found, err := s.DashboardRepo(ctx, "main", "acme/widgets"); found || err != nil {
		t.Fatalf("DashboardRepo of a missing row = %v, %v", found, err)
	}

	// Only approve is set: every other setting is NULL, "use the default".
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{
		Instance: "main", Project: "Acme/Widgets", Approve: ptrTo(false), CreatedBy: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	r, found, err := s.DashboardRepo(ctx, "main", "acme/WIDGETS")
	if err != nil || !found {
		t.Fatalf("DashboardRepo = %v, %v", found, err)
	}
	if r.Instance != "main" || r.Project != "Acme/Widgets" || r.CreatedBy != "alice" {
		t.Errorf("row = %+v", r)
	}
	if r.Approve == nil || *r.Approve || r.ReviewDrafts != nil || r.FailureStatus != nil || r.BlockingStatus != nil ||
		r.Skills != nil || r.JobTimeoutSeconds != nil || r.MaxTurns != nil || r.JobMemory != nil || r.InlineFindings != nil || r.CommandsAuthorAndMaintainersOnly != nil || r.IncrementalReviews != nil || r.LearnFromDismissals != nil {
		t.Errorf("nullable columns = %+v", r)
	}
	if r.CreatedAt.IsZero() || r.UpdatedAt.Before(r.CreatedAt) {
		t.Errorf("times = %s %s", r.CreatedAt, r.UpdatedAt)
	}

	newSkill(t, s, "security", "x") // a repository can only name library skills
	newSkill(t, s, "style", "x")
	// An upsert in another case updates the same row: every setting is
	// replaced, the creator and creation time stay.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{
		Instance: "main", Project: "acme/widgets",
		ReviewDrafts: ptrTo(false), FailureStatus: ptrTo("neutral"), BlockingStatus: ptrTo("neutral"), Skills: []string{"security", "style"},
		JobTimeoutSeconds: ptrTo(1200), MaxTurns: ptrTo(60), JobMemory: ptrTo("6Gi"), InlineFindings: ptrTo(false), CreatedBy: "bob",
		CommandsAuthorAndMaintainersOnly: ptrTo(false), IncrementalReviews: ptrTo(false), LearnFromDismissals: ptrTo(false),
	}); err != nil {
		t.Fatal(err)
	}
	u, _, err := s.DashboardRepo(ctx, "main", "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if u.Approve != nil || u.ReviewDrafts == nil || *u.ReviewDrafts || u.FailureStatus == nil || *u.FailureStatus != "neutral" ||
		u.BlockingStatus == nil || *u.BlockingStatus != "neutral" ||
		!slices.Equal(u.Skills, []string{"security", "style"}) || u.JobTimeoutSeconds == nil || *u.JobTimeoutSeconds != 1200 ||
		u.MaxTurns == nil || *u.MaxTurns != 60 || u.JobMemory == nil || *u.JobMemory != "6Gi" ||
		u.InlineFindings == nil || *u.InlineFindings || u.CommandsAuthorAndMaintainersOnly == nil || *u.CommandsAuthorAndMaintainersOnly ||
		u.IncrementalReviews == nil || *u.IncrementalReviews || u.LearnFromDismissals == nil || *u.LearnFromDismissals {
		t.Errorf("updated row = %+v", u)
	}
	if u.CreatedBy != "alice" || !u.CreatedAt.Equal(r.CreatedAt) {
		t.Errorf("creator changed: %q %s, want alice %s", u.CreatedBy, u.CreatedAt, r.CreatedAt)
	}

	// An empty skill list is stored as NULL: there is no "no skills".
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/payments", Skills: []string{}}); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.DashboardRepo(ctx, "gh", "acme/payments"); p.Skills != nil {
		t.Errorf("empty skills stored as %#v, want NULL", p.Skills)
	}

	// Bad values are refused by the table.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/x", FailureStatus: ptrTo("maybe")}); err == nil {
		t.Errorf("failure_status maybe was stored")
	}
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/x", BlockingStatus: ptrTo("maybe")}); err == nil {
		t.Errorf("blocking_status maybe was stored")
	}
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/x", JobTimeoutSeconds: ptrTo(0)}); err == nil {
		t.Errorf("job_timeout_seconds 0 was stored")
	}
	for _, n := range []int{4, 201} {
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/x", MaxTurns: ptrTo(n)}); err == nil {
			t.Errorf("max_turns %d was stored", n)
		}
	}

	rows, err := s.DashboardRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.Instance+":"+row.Project)
	}
	if !slices.Equal(keys, []string{"gh:acme/payments", "main:acme/widgets"}) {
		t.Errorf("DashboardRepos = %v", keys)
	}

	if err := s.DeleteDashboardRepo(ctx, "main", "ACME/widgets"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); found {
		t.Errorf("row still there after delete")
	}
	if err := s.DeleteDashboardRepo(ctx, "main", "acme/widgets"); err != nil {
		t.Errorf("deleting a missing row: %v", err)
	}
}

func TestDashboardMigrationTables(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := enqueue(t, s, mr1, "aaaa")
	var title, webURL string
	if err := s.pool.QueryRow(ctx, `SELECT title, web_url FROM runs WHERE id = $1`, id).Scan(&title, &webURL); err != nil {
		t.Fatalf("runs.title/web_url: %v", err)
	}
	if title != "" || webURL != "" {
		t.Errorf("title, web_url = %q, %q; want empty", title, webURL)
	}
	account := mustPlatform(t, s, "main", 1, "alice")
	for _, stmt := range []string{
		`INSERT INTO run_logs (run_id, text) VALUES ('` + id + `', 'log')`,
		`INSERT INTO repo_attention (instance, project, kind, message) VALUES ('main', 'acme/widgets', 'no_hook', 'x')`,
		fmt.Sprintf(`INSERT INTO sessions (id_hash, account_id, platform, instance, user_id, username, token_sealed, csrf)
			VALUES ('\x01', %d, 'gitlab', 'main', 1, 'alice', '\x02', 'csrf')`, account.ID),
		`INSERT INTO user_access (session_hash, instance, project, project_id) VALUES ('\x01', 'main', 'acme/widgets', 7)`,
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// repo_attention is keyed case-insensitively on the project.
	if _, err := s.pool.Exec(ctx, `INSERT INTO repo_attention (instance, project, kind, message)
		VALUES ('main', 'ACME/widgets', 'no_hook', 'y')`); err == nil {
		t.Errorf("a second repo_attention row differing only in case was stored")
	}
	// Deleting a session drops its access rows.
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM user_access`).Scan(&n); err != nil || n != 0 {
		t.Errorf("user_access rows after the session went = %d, %v", n, err)
	}
}

func TestRunLogRoundTrip(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := enqueue(t, s, mr1, "aaaa")

	if _, found, err := s.RunLog(ctx, id); err != nil || found {
		t.Fatalf("RunLog before = found %v, %v; want not found", found, err)
	}
	if _, found, err := s.RunLog(ctx, "not-a-uuid"); err != nil || found {
		t.Fatalf("RunLog of a malformed id = found %v, %v; want not found", found, err)
	}
	if err := s.PutRunLog(ctx, id, "first\n"); err != nil {
		t.Fatal(err)
	}
	// An empty log is still a log: it marks the run as recorded.
	if err := s.PutRunLog(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if text, found, err := s.RunLog(ctx, id); err != nil || !found || text != "" {
		t.Errorf("RunLog = %q, %v, %v; want empty and found", text, found, err)
	}
	if err := s.PutRunLog(ctx, id, "second\n"); err != nil {
		t.Fatal(err)
	}
	if text, _, _ := s.RunLog(ctx, id); text != "second\n" {
		t.Errorf("RunLog = %q, want the latest", text)
	}
}

// Postgres text takes neither NUL nor invalid UTF-8: such a log is stored
// with them made safe instead of failing (it is never tried again).
func TestRunLogNULAndInvalidUTF8(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := enqueue(t, s, mr1, "aaaa")
	if err := s.PutRunLog(ctx, id, "a\x00b \xff\xfe c\n"); err != nil {
		t.Fatalf("PutRunLog with a NUL and invalid bytes: %v", err)
	}
	if text, found, err := s.RunLog(ctx, id); err != nil || !found || text != "ab \uFFFD c\n" {
		t.Errorf("RunLog = %q, %v, %v; want the NUL dropped and the invalid bytes replaced", text, found, err)
	}
}

func TestPruneRunLogs(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	oldID := enqueue(t, s, mr1, "aaaa")
	newID := enqueue(t, s, MRKey{Instance: mr1.Instance, ProjectID: 7, IID: 4}, "bbbb")
	for _, id := range []string{oldID, newID} {
		if err := s.PutRunLog(ctx, id, "log "+id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE run_logs SET created_at = now() - interval '31 days' WHERE run_id = $1::uuid`, oldID); err != nil {
		t.Fatal(err)
	}

	n, err := s.PruneRunLogs(ctx, time.Now().Add(-30*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PruneRunLogs = %d, %v; want 1", n, err)
	}
	if _, found, _ := s.RunLog(ctx, oldID); found {
		t.Errorf("the 31-day-old log is still there")
	}
	if _, found, _ := s.RunLog(ctx, newID); !found {
		t.Errorf("the fresh log was pruned")
	}
	if n, err := s.PruneRunLogs(ctx, time.Now().Add(-30*24*time.Hour)); err != nil || n != 0 {
		t.Errorf("second PruneRunLogs = %d, %v; want 0", n, err)
	}
}

func TestRunsToLog(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	mk := func(iid int64, head string, finish func(id string)) string {
		mr := MRKey{Instance: mr1.Instance, ProjectID: 7, IID: iid}
		id := enqueue(t, s, mr, head)
		if _, err := s.ClaimQueued(ctx, 100, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkDispatched(ctx, id, "job-"+head, RunnerKubernetes, "b", "s", hash("tok"), now.Add(time.Hour), now); err != nil {
			t.Fatal(err)
		}
		finish(id)
		return id
	}
	running := mk(10, "r", func(string) {})
	reported := mk(11, "p", func(id string) {
		if out, err := s.StoreResult(ctx, id, "tok", []byte(`{}`), now); err != nil || out != ResultStored {
			t.Fatalf("StoreResult = %v, %v", out, err)
		}
	})
	logged := mk(12, "l", func(id string) {
		if _, err := s.ReportFailure(ctx, id, Failure{Reason: "x"}, now); err != nil {
			t.Fatal(err)
		}
		if err := s.PutRunLog(ctx, id, "have it"); err != nil {
			t.Fatal(err)
		}
	})
	old := mk(13, "o", func(id string) {
		if _, err := s.ReportFailure(ctx, id, Failure{Reason: "x"}, now.Add(-5*time.Hour)); err != nil {
			t.Fatal(err)
		}
	})
	// Reported just now, but queued more than a week before: past the
	// lookback that keeps the query on recent rows.
	ancient := mk(14, "a", func(id string) {
		if out, err := s.StoreResult(ctx, id, "tok", []byte(`{}`), now); err != nil || out != ResultStored {
			t.Fatalf("StoreResult = %v, %v", out, err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET created_at = $2 WHERE id = $1::uuid`, id, now.Add(-8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	})
	_, _, _, _ = running, logged, old, ancient

	runs, err := s.RunsToLog(ctx, now.Add(-3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != reported {
		var ids []string
		for _, r := range runs {
			ids = append(ids, r.ID+":"+string(r.State))
		}
		t.Errorf("RunsToLog = %v; want only the recently reported run %s without a log", ids, reported)
	}
}

func TestAttentionSetClearList(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	if rows, err := s.Attention(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("Attention on an empty store = %v, %v", rows, err)
	}
	if err := s.SetAttention(ctx, "main", "Acme/Widgets", "single_approval", "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAttention(ctx, "main", "acme/payments", "out_of_memory", "oom"); err != nil {
		t.Fatal(err)
	}
	// Instance-wide: the project is empty.
	if err := s.SetAttention(ctx, "gh", "", "token_expiry", "token"); err != nil {
		t.Fatal(err)
	}
	// Setting it again, in another case, replaces the message.
	if err := s.SetAttention(ctx, "main", "acme/widgets", "single_approval", "second"); err != nil {
		t.Fatal(err)
	}

	rows, err := s.Attention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("Attention = %+v; want 3 rows", rows)
	}
	got := map[string]Attention{}
	for _, r := range rows {
		got[r.Instance+"|"+r.Kind] = r
		if r.UpdatedAt.IsZero() {
			t.Errorf("row without a time: %+v", r)
		}
	}
	if r := got["main|single_approval"]; r.Message != "second" || r.Project != "acme/widgets" {
		t.Errorf("single_approval = %+v; want the new message and spelling", r)
	}
	if r := got["gh|token_expiry"]; r.Project != "" || r.Message != "token" {
		t.Errorf("token_expiry = %+v", r)
	}

	// Clearing ignores case and a missing row is not an error.
	if err := s.ClearAttention(ctx, "main", "ACME/WIDGETS", "single_approval"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearAttention(ctx, "main", "acme/widgets", "single_approval"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearAttention(ctx, "gh", "", "token_expiry"); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.Attention(ctx)
	if len(rows) != 1 || rows[0].Kind != "out_of_memory" {
		t.Errorf("after clearing = %+v", rows)
	}
}

func TestCountFailedRuns(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	t0 := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	fail := func(iid int64, project, reason string, at time.Time) {
		t.Helper()
		mr := MRKey{"main", 7, iid}
		id := dispatched(t, s, mr, "aaa", "tok")
		if _, err := s.pool.Exec(ctx, `UPDATE runs SET project_path = $2 WHERE id = $1::uuid`, id, project); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.ReportFailure(ctx, id, Failure{Reason: reason}, at); err != nil || !ok {
			t.Fatalf("ReportFailure = %v, %v", ok, err)
		}
	}
	oom := "the review job ran out of memory (OOMKilled)"
	fail(1, "acme/widgets", oom, t0.Add(-time.Hour))
	fail(2, "Acme/Widgets", oom, t0.Add(-24*time.Hour))
	fail(3, "acme/widgets", oom, t0.Add(-8*24*time.Hour)) // too old
	fail(4, "acme/widgets", "the review job hit its deadline", t0.Add(-time.Hour))
	fail(5, "acme/payments", oom, t0.Add(-time.Hour))

	n, err := s.CountFailedRuns(ctx, "main", "acme/widgets", "OOMKilled", t0.Add(-7*24*time.Hour))
	if err != nil || n != 2 {
		t.Errorf("CountFailedRuns = %d, %v; want 2", n, err)
	}
	if n, err := s.CountFailedRuns(ctx, "other", "acme/widgets", "OOMKilled", t0.Add(-7*24*time.Hour)); err != nil || n != 0 {
		t.Errorf("another instance = %d, %v; want 0", n, err)
	}
}

func TestClearStaleAttention(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	const kind = "instance_unreachable"
	for _, a := range []struct {
		instance, project, kind string
		minutes                 int // how old it is
	}{
		{"lab", "", kind, 4},
		{"corp", "", kind, 4},
		{"fresh", "", kind, 2},
		{"other", "", kind, 4},
		{"lab", "", "token_expiry", 4},
		{"lab", "acme/widgets", kind, 4},
	} {
		if err := s.SetAttention(ctx, a.instance, a.project, a.kind, "x"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE repo_attention SET updated_at = now() - make_interval(mins => $4)
			WHERE instance = $1 AND project = $2 AND kind = $3`, a.instance, a.project, a.kind, a.minutes); err != nil {
			t.Fatal(err)
		}
	}
	left := func(want ...string) {
		t.Helper()
		items, err := s.Attention(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range items {
			got = append(got, a.Instance+"|"+a.Project+"|"+a.Kind)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("items = %v; want %v", got, want)
		}
	}
	stay := []string{"fresh||" + kind, "other||" + kind, "lab||token_expiry", "lab|acme/widgets|" + kind}

	if err := s.ClearStaleAttention(ctx, []string{"lab", "corp", "fresh", "none"}, kind, 3*time.Minute); err != nil {
		t.Fatal(err)
	}
	left(slices.Clone(stay)...)

	// Recording an old item again makes it fresh.
	if err := s.SetAttention(ctx, "other", "", kind, "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearStaleAttention(ctx, []string{"other"}, kind, 3*time.Minute); err != nil {
		t.Fatal(err)
	}
	left(slices.Clone(stay)...)
}

func TestDeleteAttentionForProject(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, a := range []Attention{
		{Instance: "main", Project: "Acme/Widgets", Kind: "single_approval"},
		{Instance: "main", Project: "acme/widgets", Kind: "out_of_memory"},
		{Instance: "main", Project: "acme/payments", Kind: "single_approval"},
		{Instance: "other", Project: "acme/widgets", Kind: "single_approval"},
		{Instance: "main", Project: "", Kind: "token_expiry"},
	} {
		if err := s.SetAttention(ctx, a.Instance, a.Project, a.Kind, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAttentionForProject(ctx, "main", "ACME/widgets"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAttentionForProject(ctx, "main", "acme/none"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Attention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Instance+"|"+r.Project+"|"+r.Kind)
	}
	want := []string{"main||token_expiry", "main|acme/payments|single_approval", "other|acme/widgets|single_approval"}
	if !slices.Equal(got, want) {
		t.Errorf("left = %v; want %v", got, want)
	}
}

func TestSetRunChange(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := enqueue(t, s, mr1, "a1")
	if err := s.SetRunChange(ctx, id, ChangeDetails{Title: "Add login", WebURL: "https://gitlab.example.com/acme/widgets/-/merge_requests/3",
		SourceBranch: "feature/login", Author: "alice"}); err != nil {
		t.Fatal(err)
	}
	r := getRun(t, s, id)
	if r.Title != "Add login" || r.WebURL != "https://gitlab.example.com/acme/widgets/-/merge_requests/3" ||
		r.SourceBranch != "feature/login" || r.Author != "alice" {
		t.Errorf("run = %+v", r)
	}
	if err := s.SetRunChange(ctx, "not-a-uuid", ChangeDetails{}); err == nil {
		t.Error("SetRunChange of a malformed id = nil error")
	}
}

// InsertDashboardRepo creates a row only when the repository (ignoring
// case) has none: a second admin switching it on doesn't reset its settings.
func TestInsertDashboardRepo(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice"})
	if err != nil || !created {
		t.Fatalf("first insert = %v, %v", created, err)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.Approve = ptrTo(false) }); err != nil {
		t.Fatal(err)
	}
	created, err = s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "ACME/widgets", CreatedBy: "bob"})
	if err != nil || created {
		t.Fatalf("second insert = %v, %v; want not created", created, err)
	}
	r, _, err := s.DashboardRepo(ctx, "main", "acme/widgets")
	if err != nil || r.CreatedBy != "alice" || r.Project != "acme/widgets" || r.Approve == nil || *r.Approve {
		t.Errorf("row = %+v, %v", r, err)
	}
}

// SwitchOnOwned switches a repository on (or resumes a paused one) and makes
// a team its owner in one transaction; a refused owner or an unknown team
// leaves everything as it was.
func TestSwitchOnOwned(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	payments, _ := s.CreateTeam(ctx, "Payments", t0)
	growth, _ := s.CreateTeam(ctx, "Growth", t0)
	// Growth owns the whole of lab; a repository of lab can still get its own owner.
	if err := setOwner(t, s, growth.ID, TeamRepo{Instance: "lab", Owner: true}); err != nil {
		t.Fatal(err)
	}
	pause := func(t *testing.T, project string) {
		t.Helper()
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: project, CreatedBy: "carol"}); err != nil {
			t.Fatal(err)
		}
		if found, _, err := s.SetDashboardRepoEnabled(ctx, "main", project, false); err != nil || !found {
			t.Fatalf("pause %s = %v, %v", project, found, err)
		}
	}
	addRepos := func(t *testing.T, id int64, repos ...TeamRepo) {
		t.Helper()
		if _, err := s.UpdateTeam(ctx, id, func(tm *Team) error { tm.Repos = append(tm.Repos, repos...); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	hasEntry := func(t *testing.T, id int64, want TeamRepo) bool {
		t.Helper()
		tm, _, err := s.Team(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(tm.Repos, want)
	}
	row := func(t *testing.T, instance, project string) (DashboardRepo, bool) {
		t.Helper()
		r, found, err := s.AnyDashboardRepo(ctx, instance, project)
		if err != nil {
			t.Fatal(err)
		}
		return r, found
	}

	t.Run("new", func(t *testing.T) {
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/new", CreatedBy: "alice"}, payments.ID, nil)
		if err != nil || !res.Created || res.Resumed {
			t.Fatalf("SwitchOnOwned = %+v, %v; want created", res, err)
		}
		if r, found := row(t, "main", "acme/new"); !found || !r.Enabled || r.CreatedBy != "alice" {
			t.Errorf("row = %+v, %v", r, found)
		}
		owned := TeamRepo{Instance: "main", Project: "acme/new", Owner: true}
		if !hasEntry(t, payments.ID, owned) {
			t.Error("Payments does not own acme/new")
		}
		if slices.Contains(res.Before.Repos, owned) || !slices.Contains(res.After.Repos, owned) || res.After.Name != "Payments" {
			t.Errorf("before = %+v, after = %+v", res.Before, res.After)
		}
	})
	t.Run("paused", func(t *testing.T) {
		pause(t, "Acme/Paused")
		addRepos(t, payments.ID, TeamRepo{Instance: "main", Project: "Acme/Paused"})
		addRepos(t, growth.ID, TeamRepo{Instance: "main", Project: "Acme/Paused"})
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/paused"}, payments.ID, nil)
		if err != nil || res.Created || !res.Resumed {
			t.Fatalf("SwitchOnOwned = %+v, %v; want resumed", res, err)
		}
		if r, _ := row(t, "main", "acme/paused"); !r.Enabled || r.Project != "Acme/Paused" {
			t.Errorf("row = %+v; want enabled, spelled as stored", r)
		}
		if !hasEntry(t, payments.ID, TeamRepo{Instance: "main", Project: "Acme/Paused", Owner: true}) {
			t.Error("Payments' row was lost or not ticked")
		}
		if !hasEntry(t, growth.ID, TeamRepo{Instance: "main", Project: "Acme/Paused"}) {
			t.Error("Growth's row was lost")
		}
	})
	t.Run("already owner", func(t *testing.T) {
		pause(t, "acme/mine")
		addRepos(t, payments.ID, TeamRepo{Instance: "main", Project: "acme/mine", Owner: true})
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "ACME/mine"}, payments.ID, nil)
		if err != nil || !res.Resumed {
			t.Fatalf("SwitchOnOwned = %+v, %v; want resumed", res, err)
		}
		if !slices.Equal(res.Before.Repos, res.After.Repos) {
			t.Errorf("before %+v, after %+v; want the same", res.Before.Repos, res.After.Repos)
		}
	})
	t.Run("instance owner elsewhere", func(t *testing.T) {
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "lab", Project: "acme/lab-repo"}, payments.ID, nil)
		if err != nil || !res.Created {
			t.Fatalf("SwitchOnOwned = %+v, %v; want created", res, err)
		}
		if !hasEntry(t, payments.ID, TeamRepo{Instance: "lab", Project: "acme/lab-repo", Owner: true}) {
			t.Error("Payments did not get the repository-level owner tick")
		}
		if !hasEntry(t, growth.ID, TeamRepo{Instance: "lab", Owner: true}) {
			t.Error("Growth lost the instance owner tick")
		}
	})
	t.Run("repository owner elsewhere", func(t *testing.T) {
		pause(t, "acme/theirs")
		addRepos(t, growth.ID, TeamRepo{Instance: "main", Project: "acme/theirs", Owner: true})
		before, _, _ := s.Team(ctx, payments.ID)
		_, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/theirs"}, payments.ID, nil)
		var taken *OwnerTakenError
		if !errors.As(err, &taken) || taken.Team != "Growth" {
			t.Fatalf("SwitchOnOwned = %v; want *OwnerTakenError of Growth", err)
		}
		if r, _ := row(t, "main", "acme/theirs"); r.Enabled {
			t.Error("the repository was resumed although the owner was refused")
		}
		if after, _, _ := s.Team(ctx, payments.ID); !slices.Equal(before.Repos, after.Repos) {
			t.Errorf("Payments changed: %+v -> %+v", before.Repos, after.Repos)
		}
	})
	t.Run("already on", func(t *testing.T) {
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/on"}); err != nil {
			t.Fatal(err)
		}
		before, _, _ := s.Team(ctx, payments.ID)
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/on"}, payments.ID, nil)
		if err != nil || res.Created || res.Resumed {
			t.Fatalf("SwitchOnOwned = %+v, %v; want neither created nor resumed", res, err)
		}
		if after, _, _ := s.Team(ctx, payments.ID); !slices.Equal(before.Repos, after.Repos) {
			t.Errorf("Payments changed: %+v -> %+v", before.Repos, after.Repos)
		}
	})
	t.Run("resume with setup", func(t *testing.T) {
		seedSetupLibrary(t, s)
		approveOn := true
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/setup", Approve: &approveOn,
			Skills: []string{"a"}, BuiltInRules: []string{"r1"}, CreatedBy: "carol"}); err != nil {
			t.Fatal(err)
		}
		if found, _, err := s.SetDashboardRepoEnabled(ctx, "main", "acme/setup", false); err != nil || !found {
			t.Fatalf("pause = %v, %v", found, err)
		}
		res, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/setup"}, payments.ID, func(r *DashboardRepo) {
			r.Skills = []string{"b"}
			r.RuleSets = nil
		})
		if err != nil || !res.Resumed {
			t.Fatalf("SwitchOnOwned = %+v, %v; want resumed", res, err)
		}
		r, _ := row(t, "main", "acme/setup")
		if !r.Enabled || !slices.Equal(r.Skills, []string{"b"}) || r.RuleSets != nil ||
			!slices.Equal(r.BuiltInRules, []string{"r1"}) || r.Approve == nil || !*r.Approve || r.CreatedBy != "carol" {
			t.Errorf("row = %+v; want enabled, skills [b], no rule sets, built-in [r1], approve and creator kept", r)
		}
	})
	t.Run("resume with setup, unknown skill", func(t *testing.T) {
		seedSetupLibrary(t, s)
		pause(t, "acme/setup-bad")
		before, _, _ := s.Team(ctx, payments.ID)
		_, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/setup-bad"}, payments.ID, func(r *DashboardRepo) {
			r.Skills = []string{"zz"}
		})
		if !errors.Is(err, ErrSkillNotFound) {
			t.Fatalf("SwitchOnOwned = %v; want ErrSkillNotFound", err)
		}
		if r, _ := row(t, "main", "acme/setup-bad"); r.Enabled || len(r.Skills) != 0 {
			t.Errorf("row = %+v; want still paused, skills unchanged", r)
		}
		if after, _, _ := s.Team(ctx, payments.ID); !slices.Equal(before.Repos, after.Repos) {
			t.Errorf("Payments changed: %+v -> %+v", before.Repos, after.Repos)
		}
	})
	t.Run("resume with setup, owner taken", func(t *testing.T) {
		seedSetupLibrary(t, s)
		pause(t, "acme/setup-taken")
		addRepos(t, growth.ID, TeamRepo{Instance: "main", Project: "acme/setup-taken", Owner: true})
		_, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/setup-taken"}, payments.ID, func(r *DashboardRepo) {
			r.Skills = []string{"b"}
		})
		var taken *OwnerTakenError
		if !errors.As(err, &taken) {
			t.Fatalf("SwitchOnOwned = %v; want *OwnerTakenError", err)
		}
		if r, _ := row(t, "main", "acme/setup-taken"); r.Enabled || len(r.Skills) != 0 {
			t.Errorf("row = %+v; want still paused, skills unchanged", r)
		}
	})
	t.Run("no team", func(t *testing.T) {
		_, err := s.SwitchOnOwned(ctx, DashboardRepo{Instance: "main", Project: "acme/orphan"}, 999999, nil)
		if !errors.Is(err, ErrUnknownTeam) {
			t.Fatalf("SwitchOnOwned = %v; want ErrUnknownTeam", err)
		}
		if _, found := row(t, "main", "acme/orphan"); found {
			t.Error("a row was stored for an unknown team")
		}
	})
}

// seedSetupLibrary adds the skills a and b and the rule set rs1 to the
// library, once per store.
func seedSetupLibrary(t *testing.T, s *Store) {
	t.Helper()
	for _, n := range []string{"a", "b"} {
		if _, err := s.CreateLibrarySkill(ctx, GlobalLibrary, NewSkill{Name: n, Content: n + " text.", At: t0}); err != nil && !errors.Is(err, ErrSkillExists) {
			t.Fatal(err)
		}
	}
	if err := s.CreateRuleSet(ctx, "rs1", "Rule one.", t0); err != nil && !errors.Is(err, ErrRuleSetExists) {
		t.Fatal(err)
	}
}

// ResumeDashboardRepo switches a paused repository on and writes its review
// setup in one transaction.
func TestResumeDashboardRepo(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seedSetupLibrary(t, s)
	add := func(t *testing.T, project string, on bool) {
		t.Helper()
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: project, Skills: []string{"a"},
			BuiltInRules: []string{"r1"}}); err != nil {
			t.Fatal(err)
		}
		if !on {
			if found, _, err := s.SetDashboardRepoEnabled(ctx, "main", project, false); err != nil || !found {
				t.Fatalf("pause = %v, %v", found, err)
			}
		}
	}
	row := func(t *testing.T, project string) DashboardRepo {
		t.Helper()
		r, found, err := s.AnyDashboardRepo(ctx, "main", project)
		if err != nil || !found {
			t.Fatalf("AnyDashboardRepo = %v, %v", found, err)
		}
		return r
	}
	setup := func(r *DashboardRepo) {
		r.Skills = []string{"b"}
		r.RuleSets = []string{"rs1"}
		r.BuiltInRules = nil
	}

	t.Run("paused", func(t *testing.T) {
		add(t, "acme/paused", false)
		found, resumed, err := s.ResumeDashboardRepo(ctx, "main", "ACME/paused", setup)
		if err != nil || !found || !resumed {
			t.Fatalf("ResumeDashboardRepo = %v, %v, %v; want found, resumed", found, resumed, err)
		}
		r := row(t, "acme/paused")
		if !r.Enabled || !slices.Equal(r.Skills, []string{"b"}) || !slices.Equal(r.RuleSets, []string{"rs1"}) || r.BuiltInRules != nil {
			t.Errorf("row = %+v; want enabled with the setup written", r)
		}
	})
	t.Run("on already", func(t *testing.T) {
		add(t, "acme/on", true)
		found, resumed, err := s.ResumeDashboardRepo(ctx, "main", "acme/on", setup)
		if err != nil || !found || resumed {
			t.Fatalf("ResumeDashboardRepo = %v, %v, %v; want found, not resumed", found, resumed, err)
		}
		if r := row(t, "acme/on"); !slices.Equal(r.Skills, []string{"a"}) || r.RuleSets != nil || !slices.Equal(r.BuiltInRules, []string{"r1"}) {
			t.Errorf("row = %+v; want nothing written", r)
		}
	})
	t.Run("no row", func(t *testing.T) {
		found, resumed, err := s.ResumeDashboardRepo(ctx, "main", "acme/none", setup)
		if err != nil || found || resumed {
			t.Fatalf("ResumeDashboardRepo = %v, %v, %v; want not found", found, resumed, err)
		}
	})
	t.Run("unknown rule set", func(t *testing.T) {
		add(t, "acme/bad", false)
		_, _, err := s.ResumeDashboardRepo(ctx, "main", "acme/bad", func(r *DashboardRepo) { r.RuleSets = []string{"zz"} })
		if !errors.Is(err, ErrRuleSetNotFound) {
			t.Fatalf("ResumeDashboardRepo = %v; want ErrRuleSetNotFound", err)
		}
		if r := row(t, "acme/bad"); r.Enabled || r.RuleSets != nil {
			t.Errorf("row = %+v; want still paused, unchanged", r)
		}
	})
	t.Run("no setup", func(t *testing.T) {
		add(t, "acme/plain", false)
		found, resumed, err := s.ResumeDashboardRepo(ctx, "main", "acme/plain", nil)
		if err != nil || !found || !resumed {
			t.Fatalf("ResumeDashboardRepo = %v, %v, %v; want found, resumed", found, resumed, err)
		}
		if r := row(t, "acme/plain"); !r.Enabled || !slices.Equal(r.Skills, []string{"a"}) || r.RuleSets != nil || !slices.Equal(r.BuiltInRules, []string{"r1"}) {
			t.Errorf("row = %+v; want only enabled changed", r)
		}
	})
}

// UpdateDashboardRepo changes an existing row's settings and never creates
// one: a repository switched off meanwhile stays off.
func TestUpdateDashboardRepo(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	found, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.Approve = ptrTo(true) })
	if err != nil || found {
		t.Fatalf("update of a missing row = %v, %v", found, err)
	}
	if _, ok, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); ok {
		t.Fatal("update created a row")
	}
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "Acme/Widgets",
		JobMemory: ptrTo("6Gi"), MaxTurns: ptrTo(60), CreatedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	newSkill(t, s, "style", "x") // a repository can only name library skills
	found, err = s.UpdateDashboardRepo(ctx, "main", "acme/WIDGETS", func(r *DashboardRepo) {
		if r.JobMemory == nil || *r.JobMemory != "6Gi" {
			t.Errorf("apply got %+v", r)
		}
		r.Skills = []string{"style"}
		r.JobMemory = nil
		r.Project, r.CreatedBy = "evil/other", "mallory" // not settings: ignored
	})
	if err != nil || !found {
		t.Fatalf("update = %v, %v", found, err)
	}
	r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets")
	if r.Project != "Acme/Widgets" || r.CreatedBy != "alice" || !slices.Equal(r.Skills, []string{"style"}) || r.JobMemory != nil {
		t.Errorf("row = %+v", r)
	}
	// max_turns stays when another setting changes, and is written when set.
	if r.MaxTurns == nil || *r.MaxTurns != 60 {
		t.Errorf("max_turns after an update of other settings = %v; want 60", r.MaxTurns)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(120) }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.MaxTurns == nil || *r.MaxTurns != 120 {
		t.Errorf("max_turns after setting 120 = %v; want 120", r.MaxTurns)
	}
	// A value outside 5 to 200 is refused by the table and the row stays.
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(201) }); err == nil {
		t.Error("update with max_turns 201 = nil error")
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.MaxTurns == nil || *r.MaxTurns != 120 {
		t.Errorf("max_turns after a refused update = %v; want 120", r.MaxTurns)
	}
	// inline_findings is NULL until set, then written, kept by other updates and cleared by nil.
	if r.InlineFindings != nil {
		t.Errorf("inline_findings before it is set = %v; want NULL", r.InlineFindings)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.InlineFindings = ptrTo(false) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(80) }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.InlineFindings == nil || *r.InlineFindings {
		t.Errorf("inline_findings after setting false = %v; want false", r.InlineFindings)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.InlineFindings = nil }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.InlineFindings != nil {
		t.Errorf("inline_findings after clearing = %v; want NULL", r.InlineFindings)
	}

	// commands_author_and_maintainers_only behaves the same.
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.CommandsAuthorAndMaintainersOnly != nil {
		t.Errorf("commands_author_and_maintainers_only before it is set = %v; want NULL", r.CommandsAuthorAndMaintainersOnly)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.CommandsAuthorAndMaintainersOnly = ptrTo(false) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(90) }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.CommandsAuthorAndMaintainersOnly == nil || *r.CommandsAuthorAndMaintainersOnly {
		t.Errorf("commands_author_and_maintainers_only after setting false = %v; want false", r.CommandsAuthorAndMaintainersOnly)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.CommandsAuthorAndMaintainersOnly = nil }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.CommandsAuthorAndMaintainersOnly != nil {
		t.Errorf("commands_author_and_maintainers_only after clearing = %v; want NULL", r.CommandsAuthorAndMaintainersOnly)
	}

	// incremental_reviews behaves the same.
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.IncrementalReviews != nil {
		t.Errorf("incremental_reviews before it is set = %v; want NULL", r.IncrementalReviews)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.IncrementalReviews = ptrTo(false) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(90) }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.IncrementalReviews == nil || *r.IncrementalReviews {
		t.Errorf("incremental_reviews after setting false = %v; want false", r.IncrementalReviews)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.IncrementalReviews = nil }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.IncrementalReviews != nil {
		t.Errorf("incremental_reviews after clearing = %v; want NULL", r.IncrementalReviews)
	}

	// learn_from_dismissals behaves the same.
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.LearnFromDismissals != nil {
		t.Errorf("learn_from_dismissals before it is set = %v; want NULL", r.LearnFromDismissals)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.LearnFromDismissals = ptrTo(false) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(91) }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.LearnFromDismissals == nil || *r.LearnFromDismissals {
		t.Errorf("learn_from_dismissals after setting false = %v; want false", r.LearnFromDismissals)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.LearnFromDismissals = nil }); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := s.DashboardRepo(ctx, "main", "acme/widgets"); r.LearnFromDismissals != nil {
		t.Errorf("learn_from_dismissals after clearing = %v; want NULL", r.LearnFromDismissals)
	}
}

func TestCapsColumnsRoundTrip(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	// Unset is NULL, "use the default", for a repository and the defaults.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets"}); err != nil {
		t.Fatal(err)
	}
	r, _, err := s.DashboardRepo(ctx, "main", "acme/widgets")
	if err != nil || r.RerunLimitPerMR != nil || r.RerunLimitPerRepo != nil {
		t.Fatalf("unset caps = %+v, %v", r, err)
	}

	// Upsert, Insert and Update all carry the caps.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets",
		RerunLimitPerMR: ptrTo(3), RerunLimitPerRepo: ptrTo(20)}); err != nil {
		t.Fatal(err)
	}
	r, _, _ = s.DashboardRepo(ctx, "main", "acme/widgets")
	if r.RerunLimitPerMR == nil || *r.RerunLimitPerMR != 3 || r.RerunLimitPerRepo == nil || *r.RerunLimitPerRepo != 20 {
		t.Fatalf("after upsert = %+v", r)
	}
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/gadgets",
		RerunLimitPerMR: ptrTo(1)}); err != nil || !created {
		t.Fatalf("insert = %v, %v", created, err)
	}
	r, _, _ = s.DashboardRepo(ctx, "main", "acme/gadgets")
	if r.RerunLimitPerMR == nil || *r.RerunLimitPerMR != 1 || r.RerunLimitPerRepo != nil {
		t.Fatalf("after insert = %+v", r)
	}
	found, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) {
		r.RerunLimitPerMR = nil
		r.RerunLimitPerRepo = ptrTo(7)
	})
	if err != nil || !found {
		t.Fatalf("update = %v, %v", found, err)
	}
	r, _, _ = s.DashboardRepo(ctx, "main", "acme/widgets")
	if r.RerunLimitPerMR != nil || r.RerunLimitPerRepo == nil || *r.RerunLimitPerRepo != 7 {
		t.Fatalf("after update = %+v", r)
	}
	rows, err := s.DashboardRepos(ctx)
	if err != nil || len(rows) != 2 || rows[1].RerunLimitPerRepo == nil || *rows[1].RerunLimitPerRepo != 7 {
		t.Fatalf("DashboardRepos = %+v, %v", rows, err)
	}

	// Zero and negative caps are refused.
	for _, bad := range []int{0, -1} {
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/bad", RerunLimitPerMR: ptrTo(bad)}); err == nil {
			t.Errorf("repository per-MR cap %d accepted", bad)
		}
		if err := s.PutRepoDefaults(ctx, RepoDefaults{RerunLimitPerRepo: ptrTo(bad)}); err == nil {
			t.Errorf("default per-repository cap %d accepted", bad)
		}
	}

	// The defaults carry them too, and a put replaces them.
	if err := s.PutRepoDefaults(ctx, RepoDefaults{RerunLimitPerMR: ptrTo(5), RerunLimitPerRepo: ptrTo(40)}); err != nil {
		t.Fatal(err)
	}
	d, err := s.RepoDefaults(ctx)
	if err != nil || d.RerunLimitPerMR == nil || *d.RerunLimitPerMR != 5 || d.RerunLimitPerRepo == nil || *d.RerunLimitPerRepo != 40 {
		t.Fatalf("defaults = %+v, %v", d, err)
	}
	if err := s.PutRepoDefaults(ctx, RepoDefaults{}); err != nil {
		t.Fatal(err)
	}
	d, _ = s.RepoDefaults(ctx)
	if d.RerunLimitPerMR != nil || d.RerunLimitPerRepo != nil {
		t.Errorf("defaults after clearing = %+v", d)
	}
}

// quiet_reviews is NULL (the default, off), true or false, through insert,
// update and upsert.
func TestDashboardRepoQuietReviews(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() *bool {
		t.Helper()
		r, found, err := s.DashboardRepo(ctx, "main", "acme/widgets")
		if err != nil || !found {
			t.Fatalf("DashboardRepo = %v, %v", found, err)
		}
		return r.QuietReviews
	}
	want := func(step string, got *bool, want *bool) {
		t.Helper()
		switch {
		case want == nil && got != nil:
			t.Errorf("%s: quiet_reviews = %v; want NULL", step, *got)
		case want != nil && (got == nil || *got != *want):
			t.Errorf("%s: quiet_reviews = %v; want %v", step, got, *want)
		}
	}

	// Insert: true is stored; a second insert of the same repository is left alone.
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", QuietReviews: ptrTo(true)}); err != nil || !created {
		t.Fatalf("InsertDashboardRepo = %v, %v", created, err)
	}
	want("insert true", read(), ptrTo(true))
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "bob", QuietReviews: ptrTo(false)}); err != nil || created {
		t.Fatalf("second InsertDashboardRepo = %v, %v; want not created", created, err)
	}
	want("second insert", read(), ptrTo(true))

	// Update: false, then NULL, then true, each written back; another
	// setting changed alone leaves it as it is.
	for _, step := range []struct {
		name string
		set  *bool
	}{{"update false", ptrTo(false)}, {"update NULL", nil}, {"update true", ptrTo(true)}} {
		if found, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.QuietReviews = step.set }); err != nil || !found {
			t.Fatalf("%s: UpdateDashboardRepo = %v, %v", step.name, found, err)
		}
		want(step.name, read(), step.set)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(80) }); err != nil {
		t.Fatal(err)
	}
	want("update of another setting", read(), ptrTo(true))

	// Upsert replaces every setting, NULL included.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", QuietReviews: ptrTo(false)}); err != nil {
		t.Fatal(err)
	}
	want("upsert false", read(), ptrTo(false))
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	want("upsert NULL", read(), nil)
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", QuietReviews: ptrTo(true)}); err != nil {
		t.Fatal(err)
	}
	want("upsert true", read(), ptrTo(true))
}

// check_deleted is NULL (the default, off), true or false, through insert,
// update and upsert.
func TestDashboardRepoCheckDeleted(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() *bool {
		t.Helper()
		r, found, err := s.DashboardRepo(ctx, "main", "acme/widgets")
		if err != nil || !found {
			t.Fatalf("DashboardRepo = %v, %v", found, err)
		}
		return r.CheckDeleted
	}
	want := func(step string, got *bool, want *bool) {
		t.Helper()
		switch {
		case want == nil && got != nil:
			t.Errorf("%s: check_deleted = %v; want NULL", step, *got)
		case want != nil && (got == nil || *got != *want):
			t.Errorf("%s: check_deleted = %v; want %v", step, got, *want)
		}
	}

	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", CheckDeleted: ptrTo(true)}); err != nil || !created {
		t.Fatalf("InsertDashboardRepo = %v, %v", created, err)
	}
	want("insert true", read(), ptrTo(true))

	for _, step := range []struct {
		name string
		set  *bool
	}{{"update false", ptrTo(false)}, {"update NULL", nil}, {"update true", ptrTo(true)}} {
		if found, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.CheckDeleted = step.set }); err != nil || !found {
			t.Fatalf("%s: UpdateDashboardRepo = %v, %v", step.name, found, err)
		}
		want(step.name, read(), step.set)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(80) }); err != nil {
		t.Fatal(err)
	}
	want("update of another setting", read(), ptrTo(true))

	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", CheckDeleted: ptrTo(false)}); err != nil {
		t.Fatal(err)
	}
	want("upsert false", read(), ptrTo(false))
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	want("upsert NULL", read(), nil)
}

// comment_layout is NULL (the default layout) or a list whose order is kept,
// through insert, update and upsert. An empty list is stored as NULL.
func TestDashboardRepoCommentLayout(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() []string {
		t.Helper()
		r, found, err := s.DashboardRepo(ctx, "main", "acme/widgets")
		if err != nil || !found {
			t.Fatalf("DashboardRepo = %v, %v", found, err)
		}
		return r.CommentLayout
	}
	want := func(step string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%s: comment_layout = %#v; want %#v", step, got, want)
		}
	}
	a := []string{"summary:open", "findings:collapsed", "checks:open"}
	b := []string{"findings:open", "summary:collapsed"}

	// Insert: the list and its order are stored; a second insert of the same
	// repository is left alone.
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", CommentLayout: a}); err != nil || !created {
		t.Fatalf("InsertDashboardRepo = %v, %v", created, err)
	}
	want("insert", read(), a)
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "bob", CommentLayout: b}); err != nil || created {
		t.Fatalf("second InsertDashboardRepo = %v, %v; want not created", created, err)
	}
	want("second insert", read(), a)

	// Update: another list, then NULL, then a list again; another setting
	// changed alone leaves it as it is.
	for _, step := range []struct {
		name string
		set  []string
	}{{"update", b}, {"update NULL", nil}, {"update empty", []string{}}, {"update again", a}} {
		if found, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.CommentLayout = step.set }); err != nil || !found {
			t.Fatalf("%s: UpdateDashboardRepo = %v, %v", step.name, found, err)
		}
		if len(step.set) == 0 {
			want(step.name, read(), nil)
		} else {
			want(step.name, read(), step.set)
		}
	}
	if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(80) }); err != nil {
		t.Fatal(err)
	}
	want("update of another setting", read(), a)

	// Upsert replaces every setting, NULL included.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", CommentLayout: b}); err != nil {
		t.Fatal(err)
	}
	want("upsert", read(), b)
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	want("upsert NULL", read(), nil)
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets", CreatedBy: "alice", CommentLayout: a}); err != nil {
		t.Fatal(err)
	}
	want("upsert again", read(), a)
}

// linked_repos_enabled is NULL (the default, off) or a bool, and linked_repos
// is NULL (no links) or a list whose order, watched paths and can_block are
// kept, through insert, update and upsert. An empty list is stored as NULL,
// and a link with no watched paths reads back with none.
func TestDashboardRepoLinks(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() DashboardRepo {
		t.Helper()
		r, found, err := s.DashboardRepo(ctx, "gh", "acme/widgets")
		if err != nil || !found {
			t.Fatalf("DashboardRepo = %v, %v", found, err)
		}
		return r
	}
	wantLinks := func(step string, want []Link) {
		t.Helper()
		got := read().LinkedRepos
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: linked_repos = %#v; want %#v", step, got, want)
		}
	}
	wantEnabled := func(step string, want *bool) {
		t.Helper()
		got := read().LinkedReposEnabled
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s: linked_repos_enabled = %v; want %v", step, got, want)
		}
	}
	a := []Link{
		{Target: "acme/pergent.sh", Watched: []string{"render/**", "scope/**"}, CanBlock: false},
		{Target: "acme/docs", CanBlock: true},
	}
	b := []Link{{Target: "acme/api", Watched: []string{"*.proto"}, CanBlock: true}}

	// Insert: the links and the setting are stored; a second insert of the
	// same repository is left alone.
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/widgets", CreatedBy: "alice", LinkedReposEnabled: ptrTo(true), LinkedRepos: a}); err != nil || !created {
		t.Fatalf("InsertDashboardRepo = %v, %v", created, err)
	}
	wantLinks("insert", a)
	wantEnabled("insert", ptrTo(true))
	if created, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/widgets", CreatedBy: "bob", LinkedRepos: b}); err != nil || created {
		t.Fatalf("second InsertDashboardRepo = %v, %v; want not created", created, err)
	}
	wantLinks("second insert", a)

	// Update: other links, then NULL, then an empty list, then links again;
	// another setting changed alone leaves them as they are.
	for _, step := range []struct {
		name string
		set  []Link
		want []Link
	}{{"update", b, b}, {"update NULL", nil, nil}, {"update empty", []Link{}, nil}, {"update again", a, a}} {
		if found, err := s.UpdateDashboardRepo(ctx, "gh", "acme/widgets", func(r *DashboardRepo) { r.LinkedRepos = step.set }); err != nil || !found {
			t.Fatalf("%s: UpdateDashboardRepo = %v, %v", step.name, found, err)
		}
		wantLinks(step.name, step.want)
	}
	for _, v := range []*bool{ptrTo(false), nil, ptrTo(true)} {
		if _, err := s.UpdateDashboardRepo(ctx, "gh", "acme/widgets", func(r *DashboardRepo) { r.LinkedReposEnabled = v }); err != nil {
			t.Fatal(err)
		}
		wantEnabled("update of the setting", v)
		wantLinks("update of the setting alone", a)
	}
	if _, err := s.UpdateDashboardRepo(ctx, "gh", "acme/widgets", func(r *DashboardRepo) { r.MaxTurns = ptrTo(80) }); err != nil {
		t.Fatal(err)
	}
	wantLinks("update of another setting", a)
	wantEnabled("update of another setting", ptrTo(true))

	// Upsert replaces every setting, NULL included.
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/widgets", CreatedBy: "alice", LinkedReposEnabled: ptrTo(false), LinkedRepos: b}); err != nil {
		t.Fatal(err)
	}
	wantLinks("upsert", b)
	wantEnabled("upsert", ptrTo(false))
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/widgets", CreatedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	wantLinks("upsert NULL", nil)
	wantEnabled("upsert NULL", nil)
	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "gh", Project: "acme/widgets", CreatedBy: "alice", LinkedRepos: a}); err != nil {
		t.Fatal(err)
	}
	wantLinks("upsert again", a)

	// The list reads the same way as one row.
	all, err := s.DashboardRepos(ctx)
	if err != nil || len(all) != 1 || !reflect.DeepEqual(all[0].LinkedRepos, a) {
		t.Errorf("DashboardRepos = %+v, %v; want one row with the links", all, err)
	}
}

// run_backend is NULL (the default) until it is set, and only the 2 known
// values are accepted. Every write path stores it.
func TestDashboardRepoRunBackend(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func(t *testing.T, project string) *string {
		t.Helper()
		r, found, err := s.DashboardRepo(ctx, "main", project)
		if err != nil || !found {
			t.Fatalf("DashboardRepo(%s) = %v, %v", project, found, err)
		}
		return r.RunBackend
	}
	t.Run("insert", func(t *testing.T) {
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/none", CreatedBy: "a"}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/none"); got != nil {
			t.Errorf("RunBackend of a new row = %q, want nil", *got)
		}
		if _, err := s.InsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/ins", CreatedBy: "a", RunBackend: ptrTo("substrate")}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/ins"); got == nil || *got != "substrate" {
			t.Errorf("RunBackend after insert = %v, want substrate", got)
		}
	})
	t.Run("upsert", func(t *testing.T) {
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/ups", CreatedBy: "a", RunBackend: ptrTo("kubernetes")}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/ups"); got == nil || *got != "kubernetes" {
			t.Errorf("RunBackend after upsert = %v, want kubernetes", got)
		}
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/ups", CreatedBy: "a"}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/ups"); got != nil {
			t.Errorf("RunBackend after an upsert with nil = %q, want nil", *got)
		}
	})
	t.Run("update", func(t *testing.T) {
		if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/none", func(r *DashboardRepo) { r.RunBackend = ptrTo("substrate") }); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/none"); got == nil || *got != "substrate" {
			t.Errorf("RunBackend after update = %v, want substrate", got)
		}
		// Another change keeps it.
		if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/none", func(r *DashboardRepo) { r.Approve = ptrTo(false) }); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/none"); got == nil || *got != "substrate" {
			t.Errorf("RunBackend after another update = %v, want substrate", got)
		}
		if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/none", func(r *DashboardRepo) { r.RunBackend = nil }); err != nil {
			t.Fatal(err)
		}
		if got := read(t, "acme/none"); got != nil {
			t.Errorf("RunBackend after reset = %q, want nil", *got)
		}
	})
	t.Run("a bad value is refused", func(t *testing.T) {
		if _, err := s.UpdateDashboardRepo(ctx, "main", "acme/none", func(r *DashboardRepo) { r.RunBackend = ptrTo("lambda") }); err == nil {
			t.Error("UpdateDashboardRepo with run backend lambda = nil, want an error")
		}
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/x", RunBackend: ptrTo("lambda")}); err == nil {
			t.Error("UpsertDashboardRepo with run backend lambda = nil, want an error")
		}
	})
}
