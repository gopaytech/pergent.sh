package webhook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

const ciHead = "0123456789abcdef0123456789abcdef01234567"

type ciCall struct {
	instance, project, head string
	iid                     int64
}

// fakeCI notes the calls. With err, each one fails with it. As in the store, a
// call whose context has ended stores nothing.
type fakeCI struct {
	err   error
	mu    sync.Mutex
	calls []ciCall
	left  time.Duration // until the deadline of the last call, 0 without one
}

func (f *fakeCI) CIChanged(ctx context.Context, instance, project, head string) error {
	return f.add(ctx, ciCall{instance: instance, project: project, head: head})
}

func (f *fakeCI) CIChangedMR(ctx context.Context, instance, project string, iid int64) error {
	return f.add(ctx, ciCall{instance: instance, project: project, iid: iid})
}

func (f *fakeCI) add(ctx context.Context, call ciCall) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if deadline, ok := ctx.Deadline(); ok {
		f.left = time.Until(deadline)
	}
	f.calls = append(f.calls, call)
	return f.err
}

// ciRepos answers for one repository, with or without ci_jobs.
type ciRepos struct {
	platform, instance, project string
	jobs                        []store.CIJob
}

func (c ciRepos) Get(_ context.Context, instance, project string) (settings.Effective, bool, error) {
	if instance != c.instance || !strings.EqualFold(project, c.project) {
		return settings.Effective{}, false, nil
	}
	return settings.Effective{Platform: c.platform, Instance: instance, Project: c.project,
		CIJobs: store.CIJobs{WaitSeconds: 1800, Jobs: c.jobs}}, true, nil
}

var someJobs = []store.CIJob{{Name: "test", Read: "status", BlocksApproval: true}}

func gitlabCIRig(jobs []store.CIJob, ci CINotifier) http.Handler {
	cfg := &config.Config{GitLab: []config.Instance{{Name: "main", URL: "https://gitlab.example.com"}}}
	return &Handler{
		Config: cfg, Instances: instances.New(cfg, nil, nil),
		Secrets: syncmap.New(map[string]string{"main": testSecret}), Queue: &fakeQueue{},
		Repos: ciRepos{config.PlatformGitLab, "main", "Acme/Widgets", jobs}, CI: ci,
		Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	}
}

func postGitLab(h http.Handler, event, token, body string) int {
	return postGitLabCtx(context.Background(), h, event, token, body)
}

func postGitLabCtx(ctx context.Context, h http.Handler, event, token, body string) int {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhooks/gitlab/main", strings.NewReader(body))
	req.SetPathValue("instance", "main")
	req.Header.Set("X-Gitlab-Event", event)
	req.Header.Set("X-Gitlab-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestPipelineHookNotifies(t *testing.T) {
	body := fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"object_attributes":{"sha":%q}}`, ciHead)
	ci := &fakeCI{}
	if code := postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, body); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "main", project: "Acme/Widgets", head: ciHead}) {
		t.Fatalf("calls = %+v", ci.calls)
	}
	// No ci_jobs, no call.
	ci = &fakeCI{}
	postGitLab(gitlabCIRig(nil, ci), "Pipeline Hook", testSecret, body)
	// An unknown project is ignored.
	other := strings.Replace(body, "Acme/Widgets", "Other/Thing", 1)
	postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, other)
	if len(ci.calls) != 0 {
		t.Fatalf("calls = %+v, want none", ci.calls)
	}
	// A bad token is 401 as today.
	if code := postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", "wrong", body); code != 401 {
		t.Fatalf("bad token: status %d, want 401", code)
	}
	if len(ci.calls) != 0 {
		t.Fatalf("bad token notified: %+v", ci.calls)
	}
}

func TestJobHookNotifies(t *testing.T) {
	body := fmt.Sprintf(`{"object_kind":"build","build_name":"test","sha":%q,"project_id":42,"project":{"id":42,"path_with_namespace":"Acme/Widgets"}}`, ciHead)
	ci := &fakeCI{}
	if code := postGitLab(gitlabCIRig(someJobs, ci), "Job Hook", testSecret, body); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "main", project: "Acme/Widgets", head: ciHead}) {
		t.Fatalf("calls = %+v", ci.calls)
	}
	ci = &fakeCI{}
	postGitLab(gitlabCIRig(nil, ci), "Job Hook", testSecret, body)
	if len(ci.calls) != 0 {
		t.Fatalf("no ci_jobs notified: %+v", ci.calls)
	}
	// Without a path the project id finds it through Projects.
	noPath := fmt.Sprintf(`{"object_kind":"build","build_name":"test","sha":%q,"project_id":42}`, ciHead)
	h := gitlabCIRig(someJobs, ci).(*Handler)
	h.Projects = fakeProjects{}
	if code := postGitLab(h, "Job Hook", testSecret, noPath); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(ci.calls) != 1 || ci.calls[0].project != "Acme/Widgets" {
		t.Fatalf("calls = %+v", ci.calls)
	}
	// No notifier: ignored.
	if code := postGitLab(gitlabCIRig(someJobs, nil), "Job Hook", testSecret, body); code != 200 {
		t.Fatalf("nil CI: status %d", code)
	}
}

type fakeProjects struct{}

func (fakeProjects) Project(_ context.Context, _ string, id int64) (store.Project, bool, error) {
	return store.Project{Path: "Acme/Widgets"}, id == 42, nil
}

func githubCIRig(jobs []store.CIJob, ci CINotifier) http.Handler {
	cfg := &config.Config{GitHub: []config.GitHubInstance{{Name: "gh",
		ReviewApp: config.App{AppID: 111}, ApproveApp: &config.App{AppID: 222}}}}
	return &GitHubHandler{
		Config: cfg, Instances: instances.New(cfg, nil, nil),
		Secrets: syncmap.New(map[string]string{"gh": ghSecret}), Queue: &fakeQueue{},
		Repos: ciRepos{config.PlatformGitHub, "gh", "Acme/Widgets", jobs}, CI: ci,
		Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	}
}

func postCheckRun(h http.Handler, body string) int {
	return postCheckRunCtx(context.Background(), h, body)
}

func postCheckRunCtx(ctx context.Context, h http.Handler, body string) int {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhooks/github/gh", strings.NewReader(body))
	req.SetPathValue("instance", "gh")
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", sign(ghSecret, []byte(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestGitHubCheckRunNotifies(t *testing.T) {
	// A fork: pull_requests is empty, and the event still counts.
	body := func(app int64) string {
		return fmt.Sprintf(`{"action":"completed","repository":{"full_name":"Acme/Widgets"},"check_run":{"name":"test","head_sha":%q,"pull_requests":[],"app":{"id":%d}}}`, ciHead, app)
	}
	ci := &fakeCI{}
	if code := postCheckRun(githubCIRig(someJobs, ci), body(999)); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "gh", project: "Acme/Widgets", head: ciHead}) {
		t.Fatalf("calls = %+v", ci.calls)
	}
	for _, app := range []int64{111, 222} {
		ci = &fakeCI{}
		postCheckRun(githubCIRig(someJobs, ci), body(app))
		if len(ci.calls) != 0 {
			t.Fatalf("own app %d notified: %+v", app, ci.calls)
		}
	}
	ci = &fakeCI{}
	postCheckRun(githubCIRig(nil, ci), body(999))
	if len(ci.calls) != 0 {
		t.Fatalf("no ci_jobs notified: %+v", ci.calls)
	}
}

// A merged-results pipeline carries the merge commit's sha: the event names
// the merge request instead.
func TestMergedResultsEventsNotifyByMR(t *testing.T) {
	pipe := fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"object_attributes":{"sha":%q,"ref":"refs/merge-requests/12/merge"}}`, ciHead)
	job := fmt.Sprintf(`{"object_kind":"build","build_name":"test","sha":%q,"ref":"refs/merge-requests/9/head","project":{"id":42,"path_with_namespace":"Acme/Widgets"}}`, ciHead)
	for event, tc := range map[string]struct {
		body string
		iid  int64
	}{"Pipeline Hook": {pipe, 12}, "Job Hook": {job, 9}} {
		ci := &fakeCI{}
		if code := postGitLab(gitlabCIRig(someJobs, ci), event, testSecret, tc.body); code != 200 {
			t.Fatalf("%s: status %d", event, code)
		}
		if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "main", project: "Acme/Widgets", iid: tc.iid}) {
			t.Fatalf("%s: calls = %+v", event, ci.calls)
		}
	}
	// A branch ref keeps the sha path.
	ci := &fakeCI{}
	postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, strings.Replace(pipe, "refs/merge-requests/12/merge", "feature", 1))
	if len(ci.calls) != 1 || ci.calls[0].head != ciHead || ci.calls[0].iid != 0 {
		t.Fatalf("calls = %+v", ci.calls)
	}
}

// A dashboard GitHub instance's own Apps are ignored too.
func TestGitHubCheckRunIgnoresDashboardOwnApps(t *testing.T) {
	cfg := &config.Config{}
	reg := instances.New(cfg, nil, nil)
	reg.Put(instances.FromRow(store.InstanceRow{Name: "gh", Platform: config.PlatformGitHub, ReviewAppID: 111, ApproveAppID: 222}))
	ci := &fakeCI{}
	h := &GitHubHandler{Config: cfg, Instances: reg, Secrets: syncmap.New(map[string]string{"gh": ghSecret}),
		Queue: &fakeQueue{}, Repos: ciRepos{config.PlatformGitHub, "gh", "Acme/Widgets", someJobs}, CI: ci,
		Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil))}
	for _, app := range []int64{111, 222} {
		postCheckRun(h, fmt.Sprintf(`{"repository":{"full_name":"Acme/Widgets"},"check_run":{"name":"test","head_sha":%q,"app":{"id":%d}}}`, ciHead, app))
	}
	if len(ci.calls) != 0 {
		t.Fatalf("own apps notified: %+v", ci.calls)
	}
	postCheckRun(h, fmt.Sprintf(`{"repository":{"full_name":"Acme/Widgets"},"check_run":{"name":"test","head_sha":%q,"app":{"id":5}}}`, ciHead))
	if len(ci.calls) != 1 {
		t.Fatalf("calls = %+v", ci.calls)
	}
}

// A merge request pipeline's own merge_request.iid decides, whatever the ref.
func TestPipelineHookMergeRequestIID(t *testing.T) {
	withMR := fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"merge_request":{"iid":7},"object_attributes":{"sha":%q,"ref":"feature"}}`, ciHead)
	ci := &fakeCI{}
	postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, withMR)
	if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "main", project: "Acme/Widgets", iid: 7}) {
		t.Fatalf("calls = %+v, want one by MR 7", ci.calls)
	}
	ci = &fakeCI{}
	without := strings.Replace(withMR, `"merge_request":{"iid":7},`, "", 1)
	postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, without)
	if len(ci.calls) != 1 || ci.calls[0] != (ciCall{instance: "main", project: "Acme/Widgets", head: ciHead}) {
		t.Fatalf("calls = %+v, want one by sha", ci.calls)
	}
}

// A Job Hook or check_run of a job the repository doesn't choose changes
// nothing pergent.sh reads: it is ignored, by exact name. A Pipeline Hook
// always counts, since a pipeline ending can end the wait.
func TestCIEventsFilteredByJobName(t *testing.T) {
	job := func(name string) string {
		return fmt.Sprintf(`{"object_kind":"build","build_name":%q,"sha":%q,"project":{"id":42,"path_with_namespace":"Acme/Widgets"}}`, name, ciHead)
	}
	for name, want := range map[string]int{"test": 1, "lint": 0, "Test": 0, "test ": 0, "": 0} {
		ci := &fakeCI{}
		if code := postGitLab(gitlabCIRig(someJobs, ci), "Job Hook", testSecret, job(name)); code != 200 {
			t.Fatalf("Job Hook %q: status %d", name, code)
		}
		if len(ci.calls) != want {
			t.Errorf("Job Hook %q: %d calls, want %d", name, len(ci.calls), want)
		}
	}
	pipe := fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"object_attributes":{"sha":%q,"name":"lint"}}`, ciHead)
	ci := &fakeCI{}
	postGitLab(gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, pipe)
	if len(ci.calls) != 1 {
		t.Errorf("Pipeline Hook: %d calls, want 1", len(ci.calls))
	}
	run := func(name string) string {
		return fmt.Sprintf(`{"repository":{"full_name":"Acme/Widgets"},"check_run":{"name":%q,"head_sha":%q,"app":{"id":5}}}`, name, ciHead)
	}
	for name, want := range map[string]int{"test": 1, "lint": 0, "TEST": 0, "": 0} {
		ci := &fakeCI{}
		if code := postCheckRun(githubCIRig(someJobs, ci), run(name)); code != 200 {
			t.Fatalf("check_run %q: status %d", name, code)
		}
		if len(ci.calls) != want {
			t.Errorf("check_run %q: %d calls, want %d", name, len(ci.calls), want)
		}
	}
}

// A platform that hangs up must not take the event with it: nothing reports it
// again. A database that doesn't answer must not hold the answer either.
func TestCIEventOutlivesTheRequest(t *testing.T) {
	pipe := func(ref string) string {
		return fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"object_attributes":{"sha":%q,"ref":%q}}`, ciHead, ref)
	}
	check := fmt.Sprintf(`{"repository":{"full_name":"Acme/Widgets"},"check_run":{"name":"test","head_sha":%q,"app":{"id":5}}}`, ciHead)
	for name, tc := range map[string]struct {
		post func(ctx context.Context, ci CINotifier) int
		want ciCall
	}{
		"GitLab head": {func(ctx context.Context, ci CINotifier) int {
			return postGitLabCtx(ctx, gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, pipe("feature"))
		}, ciCall{instance: "main", project: "Acme/Widgets", head: ciHead}},
		"GitLab merge request": {func(ctx context.Context, ci CINotifier) int {
			return postGitLabCtx(ctx, gitlabCIRig(someJobs, ci), "Pipeline Hook", testSecret, pipe("refs/merge-requests/12/merge"))
		}, ciCall{instance: "main", project: "Acme/Widgets", iid: 12}},
		"GitHub": {func(ctx context.Context, ci CINotifier) int {
			return postCheckRunCtx(ctx, githubCIRig(someJobs, ci), check)
		}, ciCall{instance: "gh", project: "Acme/Widgets", head: ciHead}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			ci := &fakeCI{}
			if code := tc.post(ctx, ci); code != http.StatusOK {
				t.Errorf("status %d, want 200", code)
			}
			if len(ci.calls) != 1 || ci.calls[0] != tc.want {
				t.Fatalf("stored %+v, want %+v", ci.calls, tc.want)
			}
			if ci.left <= 0 || ci.left > fatesRequestTimeout {
				t.Errorf("time left to store it = %v, want within (0, %v]", ci.left, fatesRequestTimeout)
			}
		})
	}
}

// A CI event that can't be stored is logged with its error and nothing of the
// payload. The answer is still 200, so that the platform does not turn the
// webhook off.
func TestCIStoreErrorIsLogged(t *testing.T) {
	const marker = "text-of-the-payload"
	pipe := func(ref string) string {
		return fmt.Sprintf(`{"object_kind":"pipeline","project":{"id":42,"path_with_namespace":"Acme/Widgets"},"object_attributes":{"sha":%q,"ref":%q,"name":%q}}`, ciHead, ref, marker)
	}
	check := fmt.Sprintf(`{"repository":{"full_name":"Acme/Widgets"},"check_run":{"name":"test","head_sha":%q,"output":{"title":%q},"app":{"id":5}}}`, ciHead, marker)
	for name, post := range map[string]func(ci CINotifier, log *slog.Logger) int{
		"GitLab head": func(ci CINotifier, log *slog.Logger) int {
			h := gitlabCIRig(someJobs, ci).(*Handler)
			h.Log = log
			return postGitLab(h, "Pipeline Hook", testSecret, pipe("feature"))
		},
		"GitLab merge request": func(ci CINotifier, log *slog.Logger) int {
			h := gitlabCIRig(someJobs, ci).(*Handler)
			h.Log = log
			return postGitLab(h, "Pipeline Hook", testSecret, pipe("refs/merge-requests/12/merge"))
		},
		"GitHub": func(ci CINotifier, log *slog.Logger) int {
			h := githubCIRig(someJobs, ci).(*GitHubHandler)
			h.Log = log
			return postCheckRun(h, check)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var buf strings.Builder
			ci := &fakeCI{err: errors.New("db down")}
			code := post(ci, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
			logs := buf.String()
			if code != http.StatusOK || len(ci.calls) != 1 {
				t.Errorf("status %d after %d calls, want 200 after 1", code, len(ci.calls))
			}
			for _, want := range []string{"level=ERROR", "outcome=ci_store_error", "db down"} {
				if !strings.Contains(logs, want) {
					t.Errorf("the log has no %q:\n%s", want, logs)
				}
			}
			for _, bad := range []string{marker, "outcome=ci_changed"} {
				if strings.Contains(logs, bad) {
					t.Errorf("the log has %q:\n%s", bad, logs)
				}
			}
		})
	}
}
