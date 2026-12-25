package store

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestCreateInstanceAndSecrets(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	row := InstanceRow{
		Name: "lab", Platform: "github", APIURL: "https://api.example.com", ReviewAppID: 11, ApproveAppID: 12,
		OAuthClientID: "client-1",
	}
	secrets := map[string][]byte{"review_token": []byte("sealed-a"), "webhook_secret": {0, 1, 2, 255}}
	if err := s.CreateInstance(ctx, row, secrets, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab"}, nil, t0); !errors.Is(err, ErrExists) {
		t.Fatalf("CreateInstance of a taken name = %v; want ErrExists", err)
	}
	if err := s.CreateInstance(ctx, InstanceRow{Name: "bad", Platform: "bitbucket"}, nil, t0); err == nil {
		t.Fatal("CreateInstance with an unknown platform succeeded")
	}
	if err := s.CreateInstance(ctx, InstanceRow{Name: "gl", Platform: "gitlab", URL: "https://gitlab.example.com"}, nil, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	got, found, err := s.InstanceRow(ctx, "lab")
	if err != nil || !found {
		t.Fatalf("InstanceRow = %v, %v", found, err)
	}
	if !got.CreatedAt.Equal(t0) {
		t.Fatalf("CreatedAt = %v; want %v", got.CreatedAt, t0)
	}
	got.CreatedAt = row.CreatedAt
	// A new instance follows its repositories' visibility.
	row.TrustedAuthorsOnly = "follow_visibility"
	if got != row {
		t.Fatalf("InstanceRow = %+v; want %+v", got, row)
	}
	if _, found, err := s.InstanceRow(ctx, "nope"); found || err != nil {
		t.Fatalf("InstanceRow(nope) = %v, %v", found, err)
	}
	all, err := s.Instances(ctx)
	if err != nil || len(all) != 2 || all[0].Name != "gl" || all[1].Name != "lab" || all[0].URL != "https://gitlab.example.com" {
		t.Fatalf("Instances = %+v, %v; want gl then lab", all, err)
	}

	got2, err := s.InstanceSecrets(ctx, "lab")
	if err != nil || len(got2) != 2 {
		t.Fatalf("InstanceSecrets = %+v, %v", got2, err)
	}
	if !bytes.Equal(got2["review_token"].Value, []byte("sealed-a")) || !got2["review_token"].UpdatedAt.Equal(t0) ||
		!bytes.Equal(got2["webhook_secret"].Value, []byte{0, 1, 2, 255}) || !got2["webhook_secret"].UpdatedAt.Equal(t0) {
		t.Fatalf("secrets = %+v", got2)
	}
	if none, err := s.InstanceSecrets(ctx, "gl"); err != nil || len(none) != 0 {
		t.Fatalf("InstanceSecrets of an instance without any = %+v, %v", none, err)
	}
}

// The version of an instance's secrets changes with every change of them,
// whatever time it was stored with, and with nothing else. An instance with no
// secrets has none.
func TestInstanceSecretVersions(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	versions := func(want ...string) map[string]string {
		t.Helper()
		got, err := s.InstanceSecretVersions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
			t.Fatalf("instances with a version = %v; want %v", names, want)
		}
		return got
	}
	update := func(secrets map[string][]byte, at time.Time) {
		t.Helper()
		if found, err := s.UpdateInstance(ctx, "lab", nil, secrets, at); err != nil || !found {
			t.Fatalf("UpdateInstance = %v, %v", found, err)
		}
	}

	versions()
	for name, secrets := range map[string]map[string][]byte{
		"lab":  {"review_token": []byte("a"), "webhook_secret": {0, 1, 2, 255}},
		"corp": {"review_token": []byte("a"), "webhook_secret": {0, 1, 2, 255}},
		"bare": nil,
	} {
		if err := s.CreateInstance(ctx, InstanceRow{Name: name, Platform: "gitlab"}, secrets, t0); err != nil {
			t.Fatal(err)
		}
	}
	first := versions("corp", "lab")
	if first["lab"] == "" || first["lab"] != first["corp"] {
		t.Fatalf("versions = %v; want one for the same secrets", first)
	}
	if again := versions("corp", "lab"); !maps.Equal(again, first) {
		t.Fatalf("versions changed with no change: %v, then %v", first, again)
	}

	// The clock of the pod that saves may be behind.
	update(map[string][]byte{"review_token": []byte("b")}, t0.Add(-time.Hour))
	changed := versions("corp", "lab")
	if changed["lab"] == first["lab"] || changed["corp"] != first["corp"] {
		t.Fatalf("versions = %v after a change of lab, before it %v", changed, first)
	}
	// Only the values count, not the time.
	update(map[string][]byte{"review_token": []byte("b")}, t0.Add(time.Hour))
	if same := versions("corp", "lab"); !maps.Equal(same, changed) {
		t.Fatalf("versions = %v after the same value was stored; want %v", same, changed)
	}
	// The two values swapped are other secrets.
	update(map[string][]byte{"review_token": {0, 1, 2, 255}, "webhook_secret": []byte("b")}, t0)
	swapped := versions("corp", "lab")
	if swapped["lab"] == changed["lab"] {
		t.Fatal("two swapped values have the same version")
	}

	// The store never deletes one secret alone, but the version would show it.
	if _, err := s.pool.Exec(ctx, `DELETE FROM instance_secrets WHERE instance = 'lab' AND field = 'webhook_secret'`); err != nil {
		t.Fatal(err)
	}
	if less := versions("corp", "lab"); less["lab"] == swapped["lab"] || less["corp"] != first["corp"] {
		t.Fatalf("versions = %v after a secret of lab was deleted, before it %v", less, swapped)
	}
	if err := s.DeleteInstance(ctx, "lab"); err != nil {
		t.Fatal(err)
	}
	if left := versions("corp"); left["corp"] != first["corp"] {
		t.Fatalf("versions = %v after lab was deleted; want corp's %q", left, first["corp"])
	}
}

// A GitLab instance's review bot approving is stored and read back.
func TestCreateInstanceApproveWithReviewBot(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	row := InstanceRow{Name: "lab", Platform: "gitlab", URL: "https://gitlab.example.com", ApproveWithReviewBot: true}
	if err := st.CreateInstance(ctx, row, nil, time.Now()); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	got, found, err := st.InstanceRow(ctx, "lab")
	if err != nil || !found || !got.ApproveWithReviewBot {
		t.Errorf("InstanceRow = %+v, %v, %v", got, found, err)
	}
	rows, err := st.Instances(ctx)
	if err != nil || len(rows) != 1 || !rows[0].ApproveWithReviewBot {
		t.Errorf("Instances = %+v, %v", rows, err)
	}
}

func TestCreateInstanceTakenLeavesNoSecrets(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab"}, map[string][]byte{"review_token": []byte("one")}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab"}, map[string][]byte{"review_token": []byte("two")}, t0.Add(time.Hour)); !errors.Is(err, ErrExists) {
		t.Fatalf("second CreateInstance = %v; want ErrExists", err)
	}
	got, _ := s.InstanceSecrets(ctx, "lab")
	if !bytes.Equal(got["review_token"].Value, []byte("one")) || !got["review_token"].UpdatedAt.Equal(t0) {
		t.Fatalf("the first instance's secret was changed: %+v", got)
	}
}

func TestUpdateInstanceKeepsOtherSecrets(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab", URL: "https://gitlab.example.com", OAuthClientID: "client-1"},
		map[string][]byte{"review_token": []byte("old-review"), "approve_token": []byte("approve")}, t0)
	if err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(time.Hour)

	// A nil oauthClientID keeps it; a key in secrets replaces only that field.
	ok, err := s.UpdateInstance(ctx, "lab", nil, map[string][]byte{"review_token": []byte("new-review")}, t1)
	if err != nil || !ok {
		t.Fatalf("UpdateInstance = %v, %v", ok, err)
	}
	row, _, _ := s.InstanceRow(ctx, "lab")
	if row.OAuthClientID != "client-1" || row.URL != "https://gitlab.example.com" {
		t.Fatalf("row after a secret-only update = %+v", row)
	}
	got, _ := s.InstanceSecrets(ctx, "lab")
	if !bytes.Equal(got["review_token"].Value, []byte("new-review")) || !got["review_token"].UpdatedAt.Equal(t1) ||
		!bytes.Equal(got["approve_token"].Value, []byte("approve")) || !got["approve_token"].UpdatedAt.Equal(t0) {
		t.Fatalf("secrets = %+v; want review_token replaced and approve_token untouched", got)
	}

	// A new field is added; an empty (non-nil) client ID clears sign-in.
	empty := ""
	ok, err = s.UpdateInstance(ctx, "lab", &empty, map[string][]byte{"oauth_client_secret": []byte("sec")}, t1)
	if err != nil || !ok {
		t.Fatalf("UpdateInstance = %v, %v", ok, err)
	}
	row, _, _ = s.InstanceRow(ctx, "lab")
	got, _ = s.InstanceSecrets(ctx, "lab")
	if row.OAuthClientID != "" || len(got) != 3 || !bytes.Equal(got["oauth_client_secret"].Value, []byte("sec")) {
		t.Fatalf("row = %+v, secrets = %+v", row, got)
	}

	// A client ID is set; an unknown instance is not found.
	id := "client-2"
	if ok, err := s.UpdateInstance(ctx, "lab", &id, nil, t1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if row, _, _ = s.InstanceRow(ctx, "lab"); row.OAuthClientID != "client-2" {
		t.Fatalf("OAuthClientID = %q", row.OAuthClientID)
	}
	if ok, err := s.UpdateInstance(ctx, "nope", &id, map[string][]byte{"x": []byte("y")}, t1); ok || err != nil {
		t.Fatalf("UpdateInstance(nope) = %v, %v; want not found", ok, err)
	}
	if got, _ := s.InstanceSecrets(ctx, "nope"); len(got) != 0 {
		t.Fatalf("secrets of an unknown instance = %+v", got)
	}
}

func TestMarkInstanceRemovingAndDelete(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab"}, map[string][]byte{"review_token": []byte("x")}, t0); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.MarkInstanceRemoving(ctx, "nope"); ok || err != nil {
		t.Fatalf("MarkInstanceRemoving(nope) = %v, %v", ok, err)
	}
	if ok, err := s.MarkInstanceRemoving(ctx, "lab"); !ok || err != nil {
		t.Fatalf("MarkInstanceRemoving = %v, %v", ok, err)
	}
	if row, _, _ := s.InstanceRow(ctx, "lab"); !row.Removing {
		t.Fatal("the instance is not marked removing")
	}
	if err := s.DeleteInstance(ctx, "lab"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.InstanceRow(ctx, "lab"); found {
		t.Fatal("the instance row is still there")
	}
	if got, _ := s.InstanceSecrets(ctx, "lab"); len(got) != 0 {
		t.Fatalf("secrets after DeleteInstance = %+v", got)
	}
	if err := s.DeleteInstance(ctx, "lab"); err != nil {
		t.Fatalf("DeleteInstance of a missing instance = %v; want nil", err)
	}
}

func TestDeleteInstanceDataCascades(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, name := range []string{"lab", "main"} {
		if err := s.CreateInstance(ctx, InstanceRow{Name: name, Platform: "gitlab"}, map[string][]byte{"review_token": []byte("x")}, t0); err != nil {
			t.Fatal(err)
		}
	}
	admin := mustPassword(t, s, "admin")
	labUser := mustPlatform(t, s, "lab", 1, "alice")
	mainUser := mustPlatform(t, s, "main", 1, "alice")
	for i, a := range []Account{labUser, mainUser} {
		se := Session{
			IDHash: bytes.Repeat([]byte{byte(i + 1)}, 32), AccountID: a.ID, Platform: "gitlab", Instance: a.Instance,
			UserID: 1, Username: "alice", TokenSealed: []byte("sealed"), CSRF: "csrf", LastSeenAt: t0, CreatedAt: t0,
		}
		if err := s.CreateSession(ctx, se); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateSession(ctx, Session{IDHash: bytes.Repeat([]byte{9}, 32), AccountID: admin.ID, CSRF: "csrf", LastSeenAt: t0, CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeam(ctx, "devs", t0)
	if err != nil {
		t.Fatal(err)
	}
	addPlatformMember(t, s, team.ID, labUser.ID)
	addPlatformMember(t, s, team.ID, mainUser.ID)
	if ok, err := s.UpdateTeam(ctx, team.ID, func(tm *Team) error {
		tm.Repos = []TeamRepo{{Instance: "lab", Project: "acme/widgets"}, {Instance: "lab"}, {Instance: "main", Project: "acme/widgets"}}
		return nil
	}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, inst := range []string{"lab", "main"} {
		if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: inst, Project: "acme/widgets"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAttention(ctx, inst, "acme/widgets", "webhook", "missing"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAttention(ctx, inst, "", "token", "expired"); err != nil {
			t.Fatal(err)
		}
	}

	for _, inst := range []string{"lab", "main"} {
		th := InlineThread{MR: MRKey{Instance: inst, ProjectID: 7, IID: 3}, Fingerprint: "f1", Skill: "security", File: "a.go",
			Line: 1, EndLine: 1, Commit: "abc", ThreadID: "T-" + inst, CommentID: 1, State: "open"}
		if err := s.PutInlineThread(ctx, th); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.DeleteInstanceData(ctx, "lab"); err != nil {
		t.Fatal(err)
	}

	if got, _ := s.InlineThreads(ctx, MRKey{Instance: "lab", ProjectID: 7, IID: 3}); len(got) != 0 {
		t.Fatalf("lab's inline threads are still there: %+v", got)
	}
	if got, _ := s.InlineThreads(ctx, MRKey{Instance: "main", ProjectID: 7, IID: 3}); len(got) != 1 {
		t.Fatalf("main's inline threads = %+v; want its one", got)
	}
	if _, found, _ := s.Account(ctx, labUser.ID); found {
		t.Fatal("lab's account is still there")
	}
	if _, found, _ := s.Account(ctx, mainUser.ID); !found {
		t.Fatal("main's account is gone")
	}
	if _, found, _ := s.Account(ctx, admin.ID); !found {
		t.Fatal("the password account is gone")
	}
	if _, found, _ := s.Session(ctx, bytes.Repeat([]byte{1}, 32)); found {
		t.Fatal("lab's session is still there")
	}
	for _, b := range []byte{2, 9} {
		if _, found, _ := s.Session(ctx, bytes.Repeat([]byte{b}, 32)); !found {
			t.Fatalf("session %d is gone", b)
		}
	}
	tm, _, _ := s.Team(ctx, team.ID)
	var members []int64
	rows, err := s.pool.Query(ctx, `SELECT account_id FROM team_members WHERE team_id = $1`, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		members = append(members, id)
	}
	rows.Close()
	if len(members) != 1 || members[0] != mainUser.ID || len(tm.Repos) != 1 || tm.Repos[0] != (TeamRepo{Instance: "main", Project: "acme/widgets"}) {
		t.Fatalf("team members %v, team %+v; want only main's member and repository", members, tm)
	}
	repos, _ := s.DashboardRepos(ctx)
	if len(repos) != 1 || repos[0].Instance != "main" {
		t.Fatalf("dashboard repos = %+v; want main's only", repos)
	}
	att, _ := s.Attention(ctx)
	if len(att) != 2 || att[0].Instance != "main" || att[1].Instance != "main" {
		t.Fatalf("attention = %+v; want main's two", att)
	}
	// The instance row and its secrets stay: it is still Removing.
	if _, found, _ := s.InstanceRow(ctx, "lab"); !found {
		t.Fatal("DeleteInstanceData deleted the instance row")
	}
	if got, _ := s.InstanceSecrets(ctx, "lab"); len(got) != 1 {
		t.Fatalf("DeleteInstanceData changed the secrets: %+v", got)
	}
}

func TestLLMRowKeepsKey(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if _, found, err := s.LLM(ctx); found || err != nil {
		t.Fatalf("LLM before any put = %v, %v", found, err)
	}
	if err := s.PutLLM(ctx, "anthropic", "claude-sonnet-4", "", []byte("sealed-key"), t0); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.LLM(ctx)
	if err != nil || !found || got.Provider != "anthropic" || got.Model != "claude-sonnet-4" || got.BaseURL != "" ||
		!bytes.Equal(got.APIKeySealed, []byte("sealed-key")) || !got.UpdatedAt.Equal(t0) {
		t.Fatalf("LLM = %+v, %v, %v", got, found, err)
	}

	// A nil key keeps the earlier one.
	t1 := t0.Add(time.Hour)
	if err := s.PutLLM(ctx, "openai", "gpt-x", "https://llm.example.com/v1", nil, t1); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.LLM(ctx)
	if got.Provider != "openai" || got.Model != "gpt-x" || got.BaseURL != "https://llm.example.com/v1" ||
		!bytes.Equal(got.APIKeySealed, []byte("sealed-key")) || !got.UpdatedAt.Equal(t1) {
		t.Fatalf("LLM after a put without a key = %+v", got)
	}

	// A new key replaces it.
	if err := s.PutLLM(ctx, "openai", "gpt-x", "", []byte("sealed-2"), t1); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.LLM(ctx)
	if !bytes.Equal(got.APIKeySealed, []byte("sealed-2")) || got.BaseURL != "" {
		t.Fatalf("LLM after a new key = %+v", got)
	}
}

func TestLLMWithoutKey(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if err := s.PutLLM(ctx, "ollama", "llama", "http://ollama:11434", nil, t0); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.LLM(ctx)
	if err != nil || !found || got.Provider != "ollama" || len(got.APIKeySealed) != 0 {
		t.Fatalf("LLM = %+v, %v, %v", got, found, err)
	}
}

func TestRepoDefaultsRoundTrip(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	got, err := s.RepoDefaults(ctx)
	if err != nil || got.Approve != nil || got.ReviewDrafts != nil || got.FailureStatus != nil || got.BlockingStatus != nil ||
		got.JobTimeoutSeconds != nil || got.MaxTurns != nil || got.JobMemory != nil || got.InlineFindings != nil || got.CommandsAuthorAndMaintainersOnly != nil || got.IncrementalReviews != nil || got.LearnFromDismissals != nil || !got.UpdatedAt.IsZero() {
		t.Fatalf("RepoDefaults when unset = %+v, %v; want the zero value", got, err)
	}

	yes, no := true, false
	status, memory, timeout, turns := "neutral", "2Gi", 900, 60
	in := RepoDefaults{Approve: &yes, ReviewDrafts: &no, FailureStatus: &status, BlockingStatus: &status, JobTimeoutSeconds: &timeout, MaxTurns: &turns, JobMemory: &memory, InlineFindings: &no,
		CommandsAuthorAndMaintainersOnly: &no, IncrementalReviews: &no, LearnFromDismissals: &no}
	if err := s.PutRepoDefaults(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err = s.RepoDefaults(ctx)
	if err != nil || got.Approve == nil || !*got.Approve || got.ReviewDrafts == nil || *got.ReviewDrafts ||
		got.FailureStatus == nil || *got.FailureStatus != "neutral" || got.BlockingStatus == nil || *got.BlockingStatus != "neutral" || got.JobTimeoutSeconds == nil || *got.JobTimeoutSeconds != 900 ||
		got.MaxTurns == nil || *got.MaxTurns != 60 || got.JobMemory == nil || *got.JobMemory != "2Gi" ||
		got.InlineFindings == nil || *got.InlineFindings || got.CommandsAuthorAndMaintainersOnly == nil || *got.CommandsAuthorAndMaintainersOnly ||
		got.IncrementalReviews == nil || *got.IncrementalReviews || got.LearnFromDismissals == nil || *got.LearnFromDismissals ||
		got.UpdatedAt.IsZero() {
		t.Fatalf("RepoDefaults = %+v, %v", got, err)
	}

	// A put replaces every field, nil clearing it.
	if err := s.PutRepoDefaults(ctx, RepoDefaults{JobMemory: &memory}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.RepoDefaults(ctx)
	if got.Approve != nil || got.ReviewDrafts != nil || got.FailureStatus != nil || got.BlockingStatus != nil || got.JobTimeoutSeconds != nil ||
		got.MaxTurns != nil || got.InlineFindings != nil || got.CommandsAuthorAndMaintainersOnly != nil || got.IncrementalReviews != nil || got.LearnFromDismissals != nil || got.JobMemory == nil || *got.JobMemory != "2Gi" {
		t.Fatalf("RepoDefaults after a second put = %+v", got)
	}

	bad := "maybe"
	if err := s.PutRepoDefaults(ctx, RepoDefaults{FailureStatus: &bad}); err == nil {
		t.Fatal("PutRepoDefaults accepted an unknown failure status")
	}
	if err := s.PutRepoDefaults(ctx, RepoDefaults{BlockingStatus: &bad}); err == nil {
		t.Fatal("PutRepoDefaults accepted an unknown blocking status")
	}
	for _, n := range []int{4, 201} {
		if err := s.PutRepoDefaults(ctx, RepoDefaults{MaxTurns: &n}); err == nil {
			t.Fatalf("PutRepoDefaults accepted max_turns %d", n)
		}
	}
}

// SupersedeInstance supersedes every live run (queued, running, reported) of
// the instance, one merge request at a time, and leaves other instances'
// runs alone.
func TestSupersedeInstance(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	enqueue := func(instance string, project, iid int64, head string) string {
		id, _, err := s.EnqueueRun(ctx, MRKey{Instance: instance, ProjectID: project, IID: iid}, "acme/x", head, "main")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	head := func(c byte) string { return string(bytes.Repeat([]byte{c}, 40)) }
	running := enqueue("lab", 1, 2, head('b'))
	reported := enqueue("lab", 2, 1, head('c'))
	if _, err := s.ClaimQueued(ctx, 10, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReportFailure(ctx, reported, Failure{Reason: "no clone token"}, t0); err != nil || !ok {
		t.Fatalf("ReportFailure = %v, %v", ok, err)
	}
	queued := enqueue("lab", 1, 1, head('a'))
	other := enqueue("main", 1, 1, head('d'))

	n, err := s.SupersedeInstance(ctx, "lab")
	if err != nil {
		t.Fatal(err)
	}
	state := func(id string) RunState {
		r, ok, err := s.Run(ctx, id)
		if err != nil || !ok {
			t.Fatalf("Run(%s) = %v, %v", id, ok, err)
		}
		return r.State
	}
	if n != 3 {
		t.Errorf("SupersedeInstance = %d, want 3", n)
	}
	for name, id := range map[string]string{"queued": queued, "running": running, "reported": reported} {
		if got := state(id); got != Superseded {
			t.Errorf("%s run = %s, want superseded", name, got)
		}
	}
	if got := state(other); got != Queued {
		t.Errorf("a run of another instance = %s, want queued", got)
	}
	if again, err := s.SupersedeInstance(ctx, "lab"); err != nil || again != 0 {
		t.Errorf("SupersedeInstance again = %d, %v; want 0", again, err)
	}
}

// A removing instance can't be changed: the update finds it removing, and
// leaves its row and secrets as they were.
func TestUpdateInstanceRefusesARemovingInstance(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if err := s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab", OAuthClientID: "c1"},
		map[string][]byte{"review_token": []byte("old")}, t0); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.MarkInstanceRemoving(ctx, "lab"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	id := "c2"
	ok, err := s.UpdateInstance(ctx, "lab", &id, map[string][]byte{"review_token": []byte("new")}, t0.Add(time.Hour))
	if !errors.Is(err, ErrRemoving) || ok {
		t.Fatalf("UpdateInstance of a removing instance = %v, %v; want ErrRemoving", ok, err)
	}
	row, _, _ := s.InstanceRow(ctx, "lab")
	got, _ := s.InstanceSecrets(ctx, "lab")
	if row.OAuthClientID != "c1" || !bytes.Equal(got["review_token"].Value, []byte("old")) {
		t.Fatalf("row = %+v, secrets = %+v; want them unchanged", row, got)
	}
	if ok, err := s.UpdateInstance(ctx, "nope", &id, nil, t0); ok || err != nil {
		t.Fatalf("UpdateInstance(nope) = %v, %v; want not found", ok, err)
	}
}

// AddDefaultSkills appends to the list and touches no other default; two at
// once lose nothing; a name outside the library changes nothing.
func TestAddDefaultSkills(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, n := range []string{"a", "b", "c"} {
		if _, err := s.CreateLibrarySkill(ctx, GlobalLibrary, NewSkill{Name: n, Content: n + " text.", At: t0}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []string {
		t.Helper()
		d, err := s.RepoDefaults(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return d.Skills
	}

	// No defaults row yet: it is created with the names and nothing else.
	if err := s.AddDefaultSkills(ctx, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if got := list(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("skills = %v; want [a]", got)
	}
	if d, _ := s.RepoDefaults(ctx); d.Approve != nil || d.JobMemory != nil || d.UpdatedAt.IsZero() {
		t.Errorf("defaults = %+v; want only skills set", d)
	}

	// The other defaults stay; a name already on the list is not repeated.
	no, memory, perMR := false, "2Gi", 3
	if err := s.PutRepoDefaults(ctx, RepoDefaults{Approve: &no, JobMemory: &memory, RerunLimitPerMR: &perMR, Skills: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDefaultSkills(ctx, []string{"b", "a"}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.RepoDefaults(ctx)
	if !slices.Equal(d.Skills, []string{"a", "b"}) || d.Approve == nil || *d.Approve || d.JobMemory == nil || *d.JobMemory != "2Gi" ||
		d.RerunLimitPerMR == nil || *d.RerunLimitPerMR != 3 {
		t.Errorf("defaults = %+v; want skills a, b and the other fields kept", d)
	}

	// A name outside the library: nothing is added, the error names it.
	err := s.AddDefaultSkills(ctx, []string{"c", "zz"})
	var missing *MissingSkillError
	if !errors.Is(err, ErrSkillNotFound) || !errors.As(err, &missing) || missing.Name != "zz" {
		t.Errorf("AddDefaultSkills of a missing skill = %v; want ErrSkillNotFound naming zz", err)
	}
	if got := list(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("skills = %v after a refused add; want a, b", got)
	}

	// Concurrent adds each land.
	const n = 12
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("p%02d", i)
		if _, err := s.CreateLibrarySkill(ctx, GlobalLibrary, NewSkill{Name: names[i], Content: "P.", At: t0}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.AddDefaultSkills(ctx, []string{name}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got := list()
	if len(got) != 2+n || !slices.Equal(got[:2], []string{"a", "b"}) {
		t.Errorf("skills = %v; want a, b and all %d concurrent adds", got, n)
	}
}

// quiet_reviews in the defaults is NULL (unset), true or false; a put
// replaces it.
func TestRepoDefaultsQuietReviews(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() *bool {
		t.Helper()
		d, err := s.RepoDefaults(ctx)
		if err != nil {
			t.Fatalf("RepoDefaults: %v", err)
		}
		return d.QuietReviews
	}
	if got := read(); got != nil {
		t.Errorf("before any put: quiet_reviews = %v; want NULL", *got)
	}
	for _, in := range []*bool{ptrTo(true), ptrTo(false), nil, ptrTo(true)} {
		if err := s.PutRepoDefaults(ctx, RepoDefaults{QuietReviews: in}); err != nil {
			t.Fatal(err)
		}
		got := read()
		switch {
		case in == nil && got != nil:
			t.Errorf("put NULL: quiet_reviews = %v; want NULL", *got)
		case in != nil && (got == nil || *got != *in):
			t.Errorf("put %v: quiet_reviews = %v", *in, got)
		}
	}
}

// comment_layout in the defaults is NULL (unset) or a list whose order is
// kept; a put replaces it, and an empty list is stored as NULL.
func TestRepoDefaultsCommentLayout(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() []string {
		t.Helper()
		d, err := s.RepoDefaults(ctx)
		if err != nil {
			t.Fatalf("RepoDefaults: %v", err)
		}
		return d.CommentLayout
	}
	if got := read(); got != nil {
		t.Errorf("before any put: comment_layout = %#v; want nil", got)
	}
	for _, in := range [][]string{
		{"summary:open", "findings:collapsed", "files:open"},
		{"findings:open", "summary:collapsed"},
		nil,
		{"findings:collapsed"},
		{},
	} {
		if err := s.PutRepoDefaults(ctx, RepoDefaults{CommentLayout: in}); err != nil {
			t.Fatal(err)
		}
		got := read()
		if !slices.Equal(got, in) || (len(in) == 0) != (got == nil) {
			t.Errorf("put %#v: comment_layout = %#v", in, got)
		}
	}
}

// linked_repos_enabled in the defaults is NULL (unset, off) or a bool; a put
// replaces it. The defaults hold no links.
func TestRepoDefaultsLinkedRepos(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	read := func() *bool {
		t.Helper()
		d, err := s.RepoDefaults(ctx)
		if err != nil {
			t.Fatalf("RepoDefaults: %v", err)
		}
		return d.LinkedReposEnabled
	}
	if got := read(); got != nil {
		t.Errorf("before any put: linked_repos_enabled = %v; want nil", *got)
	}
	for _, in := range []*bool{ptrTo(true), ptrTo(false), nil, ptrTo(true)} {
		if err := s.PutRepoDefaults(ctx, RepoDefaults{LinkedReposEnabled: in}); err != nil {
			t.Fatal(err)
		}
		got := read()
		if (got == nil) != (in == nil) || (got != nil && *got != *in) {
			t.Errorf("put %v: linked_repos_enabled = %v", in, got)
		}
	}
}
