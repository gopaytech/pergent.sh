package store

import (
	"testing"
	"time"
)

// Migration 0017 adds inline_available: a row stored before it can be posted
// to, a GitLab project always can, and a GitHub one stores what it is given.
func TestProjectInlineAvailable(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	inst := "https://gitlab.example.com"
	if _, err := s.pool.Exec(ctx, `INSERT INTO projects (instance, project_id, path) VALUES ($1, 5, 'acme/old')`, inst); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Project(ctx, inst, 5); err != nil || !ok || !got.InlineAvailable {
		t.Fatalf("a row from before the column = %+v, %v, %v; want inline available", got, ok, err)
	}

	// A GitLab row keeps true whatever the caller passes.
	if err := s.UpsertProject(ctx, Project{Instance: inst, ProjectID: 6, Path: "acme/new"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, inst, 6); !got.InlineAvailable {
		t.Errorf("GitLab project: inline available = false, want true")
	}

	// A GitHub row stores it as given, on insert and on update.
	gh := Project{Instance: "github", ProjectID: 900, Path: "acme/widgets", InstallationID: 55, ApproveAvailable: true}
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, "github", 900); got.InlineAvailable {
		t.Errorf("GitHub insert: inline available = true, want false as given")
	}
	gh.InlineAvailable = true
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, "github", 900); !got.InlineAvailable || !got.ApproveAvailable {
		t.Errorf("GitHub update = %+v; want inline and approve available", got)
	}
	gh.InlineAvailable = false
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	all, err := s.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if p.Instance == "github" && p.InlineAvailable {
			t.Errorf("Projects: GitHub row = %+v; want inline unavailable", p)
		}
	}
}

// Migration 0018 adds protection_readable: a row stored before it counts as
// readable, a GitLab project always is, and a GitHub one stores what it is
// given.
func TestProjectProtectionReadable(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	inst := "https://gitlab.example.com"
	if _, err := s.pool.Exec(ctx, `INSERT INTO projects (instance, project_id, path) VALUES ($1, 5, 'acme/old')`, inst); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Project(ctx, inst, 5); err != nil || !ok || !got.ProtectionReadable {
		t.Fatalf("a row from before the column = %+v, %v, %v; want protection readable", got, ok, err)
	}

	// A GitLab row keeps true whatever the caller passes.
	if err := s.UpsertProject(ctx, Project{Instance: inst, ProjectID: 6, Path: "acme/new"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, inst, 6); !got.ProtectionReadable {
		t.Errorf("GitLab project: protection readable = false, want true")
	}

	// A GitHub row stores it as given, on insert and on update.
	gh := Project{Instance: "github", ProjectID: 900, Path: "acme/widgets", InstallationID: 55}
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, "github", 900); got.ProtectionReadable {
		t.Errorf("GitHub insert: protection readable = true, want false as given")
	}
	gh.ProtectionReadable = true
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, "github", 900); !got.ProtectionReadable {
		t.Errorf("GitHub update = %+v; want protection readable", got)
	}
	gh.ProtectionReadable = false
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}
	all, err := s.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if p.Instance == "github" && p.ProtectionReadable {
			t.Errorf("Projects: GitHub row = %+v; want protection unreadable", p)
		}
	}
}

// SetProjectApproveAvailable changes approve_available alone; a project that
// is not stored is not an error and gains no row.
func TestSetProjectApproveAvailable(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	gh := Project{Instance: "github", ProjectID: 900, Path: "acme/widgets", InstallationID: 55,
		ApproveAvailable: true, InlineAvailable: true, ProtectionReadable: true}
	if err := s.UpsertGitHubProject(ctx, gh); err != nil {
		t.Fatal(err)
	}

	if err := s.SetProjectApproveAvailable(ctx, "github", 900, false); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Project(ctx, "github", 900)
	if err != nil || !ok {
		t.Fatalf("Project = %v, %v", ok, err)
	}
	if got.ApproveAvailable {
		t.Errorf("approve available = true; want false")
	}
	if !got.InlineAvailable || !got.ProtectionReadable || got.InstallationID != 55 || got.Path != "acme/widgets" {
		t.Errorf("project = %+v; want its other fields kept", got)
	}

	if err := s.SetProjectApproveAvailable(ctx, "github", 404, true); err != nil {
		t.Errorf("SetProjectApproveAvailable of an unknown project = %v, want nil", err)
	}
	if _, ok, err := s.Project(ctx, "github", 404); err != nil || ok {
		t.Errorf("unknown project after the write = %v, %v; want no row", ok, err)
	}
	if again, _, _ := s.Project(ctx, "github", 900); again.ApproveAvailable {
		t.Errorf("stored project = %+v; want it unchanged by the unknown id", again)
	}
}

// The sweep state: a new project starts on (review_from set, never checked),
// an upsert leaves both columns as they are, and pause and resume move them.
func TestProjectSweepState(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	inst := "https://gitlab.example.com"
	p := Project{Instance: inst, ProjectID: 11, Path: "acme/sweep"}
	if err := s.UpsertProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Project(ctx, inst, 11)
	if err != nil || !ok {
		t.Fatalf("Project = %+v, %v, %v", got, ok, err)
	}
	if got.ReviewFrom == nil {
		t.Fatal("a new project has no review_from; want it set")
	}
	if got.PushesCheckedAt != nil {
		t.Fatalf("a new project has pushes_checked_at %v; want nil", got.PushesCheckedAt)
	}
	from := *got.ReviewFrom

	// An upsert keeps both columns.
	t1 := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := s.SetPushesChecked(ctx, inst, 11, t1); err != nil {
		t.Fatal(err)
	}
	p.Path = "acme/sweep-renamed"
	if err := s.UpsertProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Project(ctx, inst, 11)
	if got.ReviewFrom == nil || !got.ReviewFrom.Equal(from) {
		t.Errorf("after upsert review_from = %v, want %v", got.ReviewFrom, from)
	}
	if got.PushesCheckedAt == nil || !got.PushesCheckedAt.Equal(t1) {
		t.Errorf("after upsert pushes_checked_at = %v, want %v", got.PushesCheckedAt, t1)
	}

	// Pause clears both and the project leaves the sweep.
	if err := s.MarkSweepPaused(ctx, inst, 11); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Project(ctx, inst, 11)
	if got.ReviewFrom != nil || got.PushesCheckedAt != nil {
		t.Errorf("after pause = %v, %v; want both nil", got.ReviewFrom, got.PushesCheckedAt)
	}
	sweep, err := s.ProjectsToSweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range sweep {
		if sp.ProjectID == 11 {
			t.Errorf("ProjectsToSweep returned the paused project")
		}
	}

	// Resume sets both to now, once. A second call changes nothing.
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	changed, err := s.MarkSweepResumed(ctx, inst, 11, now)
	if err != nil || !changed {
		t.Fatalf("MarkSweepResumed = %v, %v; want true", changed, err)
	}
	got, _, _ = s.Project(ctx, inst, 11)
	if got.ReviewFrom == nil || !got.ReviewFrom.Equal(now) || got.PushesCheckedAt == nil || !got.PushesCheckedAt.Equal(now) {
		t.Errorf("after resume = %v, %v; want both %v", got.ReviewFrom, got.PushesCheckedAt, now)
	}
	later := now.Add(time.Hour)
	changed, err = s.MarkSweepResumed(ctx, inst, 11, later)
	if err != nil || changed {
		t.Fatalf("second MarkSweepResumed = %v, %v; want false", changed, err)
	}
	got, _, _ = s.Project(ctx, inst, 11)
	if got.ReviewFrom == nil || !got.ReviewFrom.Equal(now) || got.PushesCheckedAt == nil || !got.PushesCheckedAt.Equal(now) {
		t.Errorf("after second resume = %v, %v; want both still %v", got.ReviewFrom, got.PushesCheckedAt, now)
	}
}

// ProjectsToSweep returns the project that waited longest first: by
// pushes_checked_at, or by review_from when it was never checked.
func TestProjectsToSweepOrder(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	inst := "https://gitlab.example.com"
	day := func(d int) time.Time { return time.Date(2026, 5, d, 0, 0, 0, 0, time.UTC) }
	// Ids run against the expected order, so the id tie-break cannot pass it.
	for _, id := range []int64{1, 2, 3} {
		if err := s.UpsertProject(ctx, Project{Instance: inst, ProjectID: id, Path: "acme/p"}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(id int64, from time.Time, checked *time.Time) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE projects SET review_from = $3, pushes_checked_at = $4
			WHERE instance = $1 AND project_id = $2`, inst, id, from, checked); err != nil {
			t.Fatal(err)
		}
	}
	long, recent := day(10), day(28)
	set(1, day(20), &recent) // checked just now
	set(2, day(25), &long)   // checked long ago
	set(3, day(5), nil)      // never checked, old review_from

	got, err := s.ProjectsToSweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, p := range got {
		ids = append(ids, p.ProjectID)
	}
	// 3 (day 5), 2 (day 10), 1 (day 28).
	if len(ids) != 3 || ids[0] != 3 || ids[1] != 2 || ids[2] != 1 {
		t.Errorf("order = %v, want [3 2 1]", ids)
	}
}
