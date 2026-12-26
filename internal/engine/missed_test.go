package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The missed-push check compares the changes' times with the database's clock,
// which a test can't move. So the tests take their times from the wall clock,
// as the database does, and "10 minutes later" moves every stored and listed
// time 10 minutes back (tenMinutesLater).

// mrListPath is the list of the open merge requests of project id.
func mrListPath(id int64) string { return "/projects/" + strconv.FormatInt(id, 10) + "/merge_requests" }

// missedList is the list of a project's open merge requests on a fake GitLab.
// It answers as GitLab does: the ones updated after updated_after, the oldest
// change first, 100 to a page, with X-Next-Page when a page follows.
type missedList struct {
	mu   sync.Mutex
	mrs  []gitlab.MergeRequest
	fail int // when set, every answer has this status
}

// serveMissed serves mrs as the open merge requests of project id.
func serveMissed(env *testEnv, id int64, mrs ...gitlab.MergeRequest) *missedList {
	l := &missedList{mrs: mrs}
	env.GitLab.Handle(http.MethodGet, mrListPath(id), l.serve)
	return l
}

func (l *missedList) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if l.fail != 0 {
		w.WriteHeader(l.fail)
		_, _ = io.WriteString(w, `{"message":"refused"}`)
		return
	}
	q := r.URL.Query()
	since, err := time.Parse(time.RFC3339, q.Get("updated_after"))
	if err != nil || q.Get("state") != "opened" || q.Get("order_by") != "updated_at" || q.Get("sort") != "asc" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"not the query of the check"}`)
		return
	}
	var got []gitlab.MergeRequest
	for _, mr := range l.mrs {
		if mr.UpdatedAt.After(since) {
			got = append(got, mr)
		}
	}
	sort.SliceStable(got, func(i, j int) bool { return got[i].UpdatedAt.Before(got[j].UpdatedAt) })
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(page, 1)
	from := min((page-1)*100, len(got))
	to := min(from+100, len(got))
	if to < len(got) {
		w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
	}
	_ = json.NewEncoder(w).Encode(append([]gitlab.MergeRequest{}, got[from:to]...))
}

// failWith makes every answer have status; 0 answers again.
func (l *missedList) failWith(status int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fail = status
}

// back moves the times of every listed merge request back by d.
func (l *missedList) back(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.mrs {
		l.mrs[i].CreatedAt = l.mrs[i].CreatedAt.Add(-d)
		l.mrs[i].UpdatedAt = l.mrs[i].UpdatedAt.Add(-d)
	}
}

// missedMR is merge request iid, open at head against main, created and last
// updated those durations ago.
func missedMR(iid int64, head string, created, updated time.Duration) gitlab.MergeRequest {
	mr := openMR(iid, head)
	now := time.Now().UTC()
	mr.CreatedAt, mr.UpdatedAt = now.Add(-created), now.Add(-updated)
	return mr
}

// reviewFrom sets review_from of every project to ago before the database's
// now, and forgets how far the check got.
func reviewFrom(t *testing.T, env *testEnv, ago time.Duration) {
	t.Helper()
	rawExec(t, env, fmt.Sprintf(`UPDATE projects SET review_from = now() - interval '%d seconds', pushes_checked_at = NULL`,
		int(ago.Seconds())))
}

// tenMinutesLater moves every time the check reads 10 minutes back, as if 10
// minutes passed on the database's clock.
func tenMinutesLater(t *testing.T, env *testEnv, lists ...*missedList) {
	t.Helper()
	rawExec(t, env, `UPDATE projects SET review_from = review_from - interval '10 minutes',
		pushes_checked_at = pushes_checked_at - interval '10 minutes'`)
	for _, l := range lists {
		l.back(10 * time.Minute)
	}
}

// checkedAt is the pushes_checked_at of a project; nil when it was never checked.
func checkedAt(t *testing.T, env *testEnv, instance string, id int64) *time.Time {
	t.Helper()
	p, ok, err := env.Store.Project(env.ctx, instance, id)
	if err != nil || !ok {
		t.Fatalf("Project(%s, %d) = %v, %v", instance, id, ok, err)
	}
	return p.PushesCheckedAt
}

// sweptRun is a run as the missed-push tests look at it.
type sweptRun struct {
	id, head, target string
	state            store.RunState
	bySweep          bool
}

// sweptRuns returns every run of mr, oldest first.
func sweptRuns(t *testing.T, env *testEnv, mr store.MRKey) []sweptRun {
	t.Helper()
	var out []sweptRun
	fateDB(t, env, func(conn *pgx.Conn) {
		rows, err := conn.Query(env.ctx, `SELECT id::text, head_sha, target_branch, state, found_by_sweep FROM runs
			WHERE instance = $1 AND project_id = $2 AND mr_iid = $3 ORDER BY created_at, id`,
			mr.Instance, mr.ProjectID, mr.IID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var r sweptRun
			var state string
			if err := rows.Scan(&r.id, &r.head, &r.target, &state, &r.bySweep); err != nil {
				t.Fatal(err)
			}
			r.state = store.RunState(state)
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	})
	return out
}

// missedLine is the line the check logs for each push it queues.
const missedLine = `msg="queued a review of a push that no webhook reported"`

// A push whose webhook never came, 3 minutes ago, to a change opened after
// review_from: it is queued once, as the sweep's, and the dispatcher is woken.
func TestMissedPushIsQueued(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	reviewFrom(t, env, time.Hour)
	head := sha('b')
	serveMissed(env, testProjectID, missedMR(4, head, 10*time.Minute, 3*time.Minute))

	env.Engine.sweepMissedPushes(env.ctx)

	runs := sweptRuns(t, env, env.MRKey(4))
	if len(runs) != 1 || runs[0].head != head || runs[0].target != "main" || runs[0].state != store.Queued || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want one queued run of the head on main, found by the sweep\n%s", runs, env.Logs())
	}
	if !woken(env) {
		t.Error("the dispatcher was not woken")
	}
	logs := env.Logs()
	if !strings.Contains(logs, missedLine) || !strings.Contains(logs, "instance="+testInstance) ||
		!strings.Contains(logs, "project="+testProjectPath) || !strings.Contains(logs, "mr=4") || !strings.Contains(logs, "head="+head) {
		t.Errorf("no line about the missed push with its instance, project, mr and head:\n%s", logs)
	}
	if at := checkedAt(t, env, testInstance, testProjectID); at == nil || time.Since(*at) > time.Minute {
		t.Errorf("pushes_checked_at = %v; want the time of the list", at)
	}

	env.Engine.sweepMissedPushes(env.ctx)
	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 1 {
		t.Errorf("the next sweep left %d runs, want the one", len(runs))
	}
}

// A change updated 30 seconds ago may still have its webhook on the way: the
// check leaves it. 10 minutes later the overlap brings it back and it is queued.
func TestMissedPushWebhookOnItsWay(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	reviewFrom(t, env, time.Hour)
	head := sha('b')
	l := serveMissed(env, testProjectID, missedMR(4, head, 10*time.Minute, 30*time.Second))

	env.Engine.sweepMissedPushes(env.ctx)
	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 0 {
		t.Fatalf("runs = %+v; want none while the webhook may still come", runs)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, mrListPath(testProjectID))); n != 1 {
		t.Fatalf("%d lists, want 1", n)
	}

	tenMinutesLater(t, env, l)
	env.Engine.sweepMissedPushes(env.ctx)
	runs := sweptRuns(t, env, env.MRKey(4))
	if len(runs) != 1 || runs[0].head != head || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want one run of the head found by the sweep\n%s", runs, env.Logs())
	}
}

// A draft in a repository that does not review drafts is left, as its
// webhook would be. It still counts as read.
func TestMissedPushSkipsDrafts(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	no := false
	env.Engine.Config.Repositories[0].ReviewDrafts = &no
	reviewFrom(t, env, time.Hour)
	mr := missedMR(4, sha('b'), 10*time.Minute, 3*time.Minute)
	mr.Draft = true
	serveMissed(env, testProjectID, mr)

	env.Engine.sweepMissedPushes(env.ctx)

	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 0 {
		t.Errorf("runs = %+v; want none for a draft", runs)
	}
	if strings.Contains(env.Logs(), missedLine) {
		t.Errorf("a draft was logged as queued:\n%s", env.Logs())
	}
	if at := checkedAt(t, env, testInstance, testProjectID); at == nil || time.Since(*at) > time.Minute {
		t.Errorf("pushes_checked_at = %v; want the time of the list", at)
	}
}

// The head stays and the target moves, with no webhook: the head is reviewed
// against the new target, and the run of the old one is superseded.
func TestMissedPushRetarget(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	reviewFrom(t, env, time.Hour)
	head := sha('b')
	old := env.Enqueue(4, head)
	mr := missedMR(4, head, 10*time.Minute, 3*time.Minute)
	mr.TargetBranch = "release"
	serveMissed(env, testProjectID, mr)

	env.Engine.sweepMissedPushes(env.ctx)

	runs := sweptRuns(t, env, env.MRKey(4))
	if len(runs) != 2 || runs[0].id != old || runs[0].state != store.Superseded ||
		runs[1].head != head || runs[1].target != "release" || runs[1].state != store.Queued || !runs[1].bySweep {
		t.Fatalf("runs = %+v; want the run on main superseded and one on release queued by the sweep\n%s", runs, env.Logs())
	}
}

// A list that fails leaves pushes_checked_at as it was, so the next sweep,
// with a good answer, still sees the push.
func TestMissedPushFailedListKeepsTheWindow(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	reviewFrom(t, env, time.Hour)
	rawExec(t, env, `UPDATE projects SET pushes_checked_at = now() - interval '20 minutes'`)
	before := checkedAt(t, env, testInstance, testProjectID)
	if before == nil {
		t.Fatal("no pushes_checked_at, so the test proves nothing")
	}
	// Not a 5xx: the client would try again with real waits.
	l := serveMissed(env, testProjectID, missedMR(4, sha('b'), 10*time.Minute, 3*time.Minute))
	l.failWith(http.StatusForbidden)

	env.Engine.sweepMissedPushes(env.ctx)

	if at := checkedAt(t, env, testInstance, testProjectID); at == nil || !at.Equal(*before) {
		t.Fatalf("pushes_checked_at = %v after a failed list, want %v", at, *before)
	}
	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 0 {
		t.Fatalf("runs = %+v after a failed list", runs)
	}
	if !strings.Contains(env.Logs(), "couldn't list the open changes") {
		t.Errorf("the failed list was not logged:\n%s", env.Logs())
	}

	l.failWith(0)
	env.Engine.sweepMissedPushes(env.ctx)
	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 1 || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want the push queued by the next sweep\n%s", runs, env.Logs())
	}
	if at := checkedAt(t, env, testInstance, testProjectID); at == nil || !at.After(*before) {
		t.Errorf("pushes_checked_at = %v, want it moved past %v", at, *before)
	}
}

// The check starts no repository after its budget. The repository it did not
// come to keeps its time, and so it is the first of the next sweep.
// Not parallel: it changes a package variable. The budget is 1 ns, so the
// test does not depend on how fast the first repository is.
func TestMissedPushBudget(t *testing.T) {
	old := missedBudget
	missedBudget = time.Nanosecond
	t.Cleanup(func() { missedBudget = old })
	env := newTestEnv(t)
	const gizmosID, gizmosPath = int64(8), "acme/gizmos"
	cfg := env.Engine.Config
	cfg.Repositories = append(cfg.Repositories, config.Repository{
		GitLab: testInstance, Project: gizmosPath, FailureStatus: config.FailureStatusFailed, BlockingStatus: config.BlockingStatusFailed,
	})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	env.SeedProject(func(p *store.Project) {
		p.ProjectID, p.Path, p.HTTPURLToRepo, p.HookID, p.DeployTokenID = gizmosID, gizmosPath, "https://gitlab.example.com/acme/gizmos.git", 21, 22
	})
	rawExec(t, env, `UPDATE projects SET review_from = now() - interval '2 hours' WHERE project_id = 7`)
	rawExec(t, env, `UPDATE projects SET review_from = now() - interval '1 hour' WHERE project_id = 8`)
	serveMissed(env, testProjectID)
	serveMissed(env, gizmosID)
	lists := func(id int64) int { return len(env.GitLab.Requests(http.MethodGet, mrListPath(id))) }

	env.Engine.sweepMissedPushes(env.ctx)
	if lists(testProjectID) != 1 || lists(gizmosID) != 0 {
		t.Fatalf("lists = %d of the first and %d of the second; want 1 and 0\n%s", lists(testProjectID), lists(gizmosID), env.Logs())
	}
	if at := checkedAt(t, env, testInstance, gizmosID); at != nil {
		t.Fatalf("the repository the sweep did not come to has pushes_checked_at %v; want none", at)
	}
	if !strings.Contains(env.Logs(), "out of time") {
		t.Errorf("the end of the budget was not logged:\n%s", env.Logs())
	}

	env.Engine.sweepMissedPushes(env.ctx)
	if lists(testProjectID) != 1 || lists(gizmosID) != 1 {
		t.Errorf("lists = %d of the first and %d of the second; want 1 and 1: the second goes first", lists(testProjectID), lists(gizmosID))
	}
	if at := checkedAt(t, env, testInstance, gizmosID); at == nil {
		t.Error("the second repository was not checked")
	}
}

// More than 5 pages of changes, all inside one 5-minute span: 5 pages are
// read, and the next check goes on from the last change read. Before, the
// next check went back by the overlap to the same 500 changes, every time.
func TestMissedPushGitLabPages(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	no := false
	env.Engine.Config.Repositories[0].ReviewDrafts = &no
	reviewFrom(t, env, 4*time.Hour)
	// Drafts, so that no change needs the store: only the pages matter here.
	// 600 changes 400 ms apart span 4 minutes.
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	mrs := make([]gitlab.MergeRequest, 600)
	for i := range mrs {
		mrs[i] = openMR(int64(i+1), sha('b'))
		mrs[i].Draft = true
		mrs[i].CreatedAt = base.Add(-time.Hour)
		mrs[i].UpdatedAt = base.Add(time.Duration(i) * 400 * time.Millisecond)
	}
	// One change past the 5 pages is not a draft and was opened after
	// review_from, so the check queues it when it comes to it.
	mrs[550].Draft = false
	mrs[550].CreatedAt = base.Add(-10 * time.Minute)
	serveMissed(env, testProjectID, mrs...)

	env.Engine.sweepMissedPushes(env.ctx)

	reqs := env.GitLab.Requests(http.MethodGet, mrListPath(testProjectID))
	if len(reqs) != 5 {
		t.Fatalf("%d pages read, want 5", len(reqs))
	}
	if slices.ContainsFunc(reqs, func(r gitlabRequest) bool { return r.Query.Get("page") == "6" }) {
		t.Error("page 6 was read")
	}
	// The next check subtracts the overlap, so it starts at the 500th change.
	if at, want := checkedAt(t, env, testInstance, testProjectID), mrs[499].UpdatedAt.Add(missedOverlap); at == nil || !at.Equal(want) {
		t.Fatalf("pushes_checked_at = %v, want the 500th change's updated_at plus the overlap, %v", at, want)
	}
	if runs := sweptRuns(t, env, env.MRKey(551)); len(runs) != 0 {
		t.Fatalf("runs = %+v of a change past the 5 pages", runs)
	}

	env.Engine.sweepMissedPushes(env.ctx)

	reqs = env.GitLab.Requests(http.MethodGet, mrListPath(testProjectID))
	if len(reqs) != 7 {
		t.Fatalf("%d pages read in all, want 5 and then 2", len(reqs))
	}
	if got, want := reqs[5].Query.Get("updated_after"), mrs[499].UpdatedAt.Format(time.RFC3339); got != want {
		t.Errorf("the next check listed from %s, want the 500th change's %s", got, want)
	}
	if runs := sweptRuns(t, env, env.MRKey(551)); len(runs) != 1 || runs[0].state != store.Queued || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want the change past the 5 pages queued by the next check\n%s", runs, env.Logs())
	}
	if at := checkedAt(t, env, testInstance, testProjectID); at == nil || time.Since(*at) > time.Minute {
		t.Errorf("pushes_checked_at = %v; want the time of the list, which read to the end", at)
	}
}

// Where the next GitLab list starts when the pages ran out: the last change
// read, or an earlier one left by the grace, and always a later second than
// the list before, which GitLab reads to the second.
func TestMissedPushResume(t *testing.T) {
	t.Parallel()
	listedAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	since := listedAt.Add(-time.Hour).Add(200 * time.Millisecond)
	at := func(d time.Duration) time.Time { return since.Add(d) }
	for _, tc := range []struct {
		name      string
		updated   []time.Time
		want      time.Time
		wantStuck bool
	}{
		{"the last change read", []time.Time{at(time.Minute), at(2 * time.Minute)}, at(2 * time.Minute), false},
		{"a change left by the grace", []time.Time{at(time.Minute), listedAt.Add(-30 * time.Second), listedAt.Add(-10 * time.Second)},
			listedAt.Add(-30 * time.Second), false},
		{"all in the second of since", []time.Time{at(100 * time.Millisecond), at(700 * time.Millisecond)},
			since.Truncate(time.Second).Add(time.Second), true},
		{"in the next second", []time.Time{at(100 * time.Millisecond), at(800 * time.Millisecond)}, at(800 * time.Millisecond), false},
	} {
		next, stuck := missedResume(since, listedAt, tc.updated)
		if !next.Equal(tc.want) || stuck != tc.wantStuck {
			t.Errorf("%s: missedResume = %v, %v; want %v, %v", tc.name, next, stuck, tc.want, tc.wantStuck)
		}
	}
}

// ghPulls is the first page of a GitHub repository's open pull requests. It
// answers 304 to the ETag it gives while the page is the same, and notes the
// If-None-Match of each request of the first page.
type ghPulls struct {
	mu    sync.Mutex
	page  []map[string]any
	more  []map[string]any // page 2, linked from page 1 when not nil
	sent  []string         // If-None-Match of each request of page 1
	page2 int              // how many requests page 2 got
}

const ghPullsETag = `"pulls-page-1"`

func serveGHPulls(f *fakeGitHub, p *ghPulls) {
	f.Handle(http.MethodGet, ghRepoAPI+"/pulls", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.URL.Query().Get("page") == "2" {
			p.page2++
			writeJSON(w, http.StatusOK, p.more)
			return
		}
		match := r.Header.Get("If-None-Match")
		p.sent = append(p.sent, match)
		w.Header().Set("ETag", ghPullsETag)
		if match == ghPullsETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if p.more != nil {
			w.Header().Set("Link", "<"+f.srv.URL+ghRepoAPI+"/pulls?state=open&page=2>; rel=\"next\"")
		}
		writeJSON(w, http.StatusOK, p.page)
	})
}

// back moves the times of the pull requests back by d.
func (p *ghPulls) back(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pr := range append(slices.Clone(p.page), p.more...) {
		pr["created_at"] = pr["created_at"].(time.Time).Add(-d)
		pr["updated_at"] = pr["updated_at"].(time.Time).Add(-d)
	}
}

// If-None-Match values the first page got, in order.
func (p *ghPulls) sentETags() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

// ghMissedPR is pull request n, open at head against main, created and last
// updated those durations ago.
func ghMissedPR(n int64, head string, created, updated time.Duration) map[string]any {
	pr := ghPR(n, head)
	now := time.Now().UTC()
	pr["created_at"], pr["updated_at"] = now.Add(-created), now.Add(-updated)
	return pr
}

// The second sweep sends the ETag of the first page. GitHub answers 304, so
// nothing changed: no second page is read and nothing more is queued, and the
// repository counts as checked.
func TestMissedPushGitHubETag(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	f := addGitHub(t, env, true)
	reviewFrom(t, env, time.Hour)
	serveMissed(env, testProjectID)
	p := &ghPulls{
		page: []map[string]any{ghMissedPR(5, sha('b'), 10*time.Minute, 3*time.Minute)},
		more: []map[string]any{ghMissedPR(6, sha('c'), 72*time.Hour, 48*time.Hour)},
	}
	serveGHPulls(f, p)

	env.Engine.sweepMissedPushes(env.ctx)
	if runs := sweptRuns(t, env, ghKey(5)); len(runs) != 1 || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want the push queued by the sweep\n%s", runs, env.Logs())
	}
	first := checkedAt(t, env, ghInstance, ghRepoID)
	if first == nil {
		t.Fatal("the repository was not checked")
	}

	env.Engine.sweepMissedPushes(env.ctx)

	if got := p.sentETags(); !slices.Equal(got, []string{"", ghPullsETag}) {
		t.Errorf("If-None-Match = %q; want none, then the ETag of the first answer", got)
	}
	p.mu.Lock()
	page2 := p.page2
	p.mu.Unlock()
	if page2 != 1 {
		t.Errorf("page 2 read %d times, want once: a 304 ends the list", page2)
	}
	if runs := sweptRuns(t, env, ghKey(5)); len(runs) != 1 {
		t.Errorf("runs = %+v after the 304; want the one", runs)
	}
	if runs := sweptRuns(t, env, ghKey(6)); len(runs) != 0 {
		t.Errorf("runs = %+v of a change older than the window", runs)
	}
	if at := checkedAt(t, env, ghInstance, ghRepoID); at == nil || at.Before(*first) {
		t.Errorf("pushes_checked_at = %v after the 304, want it at the time of the list (after %v)", at, *first)
	}
}

// A pull request left by the grace must not hide behind a 304: the ETag of a
// page with such a change is not kept, so the next sweep reads the page again
// and queues it.
func TestMissedPushGitHubGraceIsNotHidden(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	f := addGitHub(t, env, true)
	reviewFrom(t, env, time.Hour)
	l := serveMissed(env, testProjectID)
	p := &ghPulls{page: []map[string]any{ghMissedPR(5, sha('b'), 10*time.Minute, 30*time.Second)}}
	serveGHPulls(f, p)

	env.Engine.sweepMissedPushes(env.ctx)
	if runs := sweptRuns(t, env, ghKey(5)); len(runs) != 0 {
		t.Fatalf("runs = %+v; want none while the webhook may still come", runs)
	}

	tenMinutesLater(t, env, l)
	p.back(10 * time.Minute)
	env.Engine.sweepMissedPushes(env.ctx)

	if got := p.sentETags(); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("If-None-Match = %q; want none twice: the ETag of a page with a change left must not be sent", got)
	}
	if runs := sweptRuns(t, env, ghKey(5)); len(runs) != 1 || !runs[0].bySweep {
		t.Errorf("runs = %+v; want the push queued by the next sweep\n%s", runs, env.Logs())
	}
}

// A missed push by an author without write access waits for someone with
// write access, as the run of its webhook would.
func TestMissedPushUntrustedAuthor(t *testing.T) {
	t.Parallel()
	head := sha('a')
	env := trustEnv(t, 3, head, 20)
	reviewFrom(t, env, time.Hour)
	mr := missedMR(3, head, 10*time.Minute, 3*time.Minute)
	mr.Author = gitlab.User{ID: strangerID, Username: strangerName}
	serveMissed(env, testProjectID, mr)

	env.Engine.sweepMissedPushes(env.ctx)
	runs := sweptRuns(t, env, env.MRKey(3))
	if len(runs) != 1 {
		t.Fatalf("runs = %+v; want the push queued\n%s", runs, env.Logs())
	}
	dispatch(t, env)

	if r := env.Run(runs[0].id); r.State != store.Waiting || r.SkipReason != store.WaitUntrusted || r.Trigger != store.TriggerPush {
		t.Fatalf("run = %s/%q/%s, want waiting/%s/%s", r.State, r.SkipReason, r.Trigger, store.WaitUntrusted, store.TriggerPush)
	}
	if jobs := env.Jobs(); len(jobs) != 0 {
		t.Errorf("%d jobs were created", len(jobs))
	}
	if got := statusesOf(t, env, head); len(got) != 1 || got[0] != "pending: "+waitingDescription {
		t.Errorf("statuses = %v", got)
	}
}

// A term that skips the full reconcile still lists the changes, once, after
// its first pass: when terms end every few minutes, the 10-minute ticker never
// comes.
func TestRunSweepsMissedPushesEveryTerm(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	if err := env.Store.SetReconciled(env.ctx, env.Engine.Setup); err != nil { // a full reconcile a moment ago
		t.Fatal(err)
	}
	serveMissed(env, testProjectID)
	head := sha('a')
	queueReview(env, 1, head)
	listPath := mrListPath(testProjectID)

	runTerm(t, env, "the term listed no changes", func() bool {
		return len(env.GitLab.Requests(http.MethodGet, listPath)) > 0
	})

	if n := len(env.GitLab.Requests(http.MethodGet, projectLookup)); n != 0 {
		t.Fatalf("%d lookups of the project: the term did the full reconcile, so the test proves nothing", n)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, listPath)); n != 1 {
		t.Errorf("%d lists in the term, want 1", n)
	}
	listed := slices.IndexFunc(env.GitLab.Requests("", ""), func(r gitlabRequest) bool {
		return r.Method == http.MethodGet && r.Path == listPath
	})
	if started := firstPost(env, statusPath(head)); started < 0 || listed < started {
		t.Errorf("review started at request %d, changes listed at %d; want the review first", started, listed)
	}
}

// resumedLine is the line the reconcile logs when a pause ends.
const resumedLine = `msg="repository resumed: the missed-push check starts from now"`

// A paused repository leaves the check: review_from is empty and its changes
// are not listed. A resume starts the check from that moment: a change pushed
// during the pause gets no run, and a push after the resume does.
func TestMissedPushPauseAndResume(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	const gadgets = int64(9)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, gadgets, "acme/gadgets")
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	reconcile(t, env)
	// Both repositories were on for an hour, so a check from before the
	// pause would reach the change made during it.
	reviewFrom(t, env, time.Hour)
	serveMissed(env, testProjectID)
	duringPause := missedMR(1, sha('c'), 30*time.Minute, 20*time.Minute)
	l := serveMissed(env, gadgets, duringPause)
	mr := func(iid int64) store.MRKey { return store.MRKey{Instance: testInstance, ProjectID: gadgets, IID: iid} }
	sweepOf := func() *store.Project {
		t.Helper()
		p, ok, err := env.Store.Project(env.ctx, testInstance, gadgets)
		if err != nil || !ok {
			t.Fatalf("Project(%d) = %v, %v", gadgets, ok, err)
		}
		return &p
	}

	pause(t, env, "acme/gadgets", false)
	env.GitLab.Reply(http.MethodDelete, "/projects/9/hooks/31", http.StatusNoContent, nil)
	env.GitLab.Reply(http.MethodDelete, "/projects/9/deploy_tokens/42", http.StatusNoContent, nil)
	reconcile(t, env)
	if p := sweepOf(); p.ReviewFrom != nil || p.PushesCheckedAt != nil {
		t.Fatalf("paused: review_from = %v, pushes_checked_at = %v; want both empty", p.ReviewFrom, p.PushesCheckedAt)
	}
	if p, _ := project(t, env, testProjectID); p.ReviewFrom == nil {
		t.Error("the pause emptied review_from of another repository")
	}
	env.Engine.sweepMissedPushes(env.ctx)
	if n := len(env.GitLab.Requests(http.MethodGet, mrListPath(gadgets))); n != 0 {
		t.Errorf("the check listed the paused repository %d times", n)
	}
	if runs := sweptRuns(t, env, mr(1)); len(runs) != 0 {
		t.Fatalf("runs during the pause = %+v; want none", runs)
	}

	pause(t, env, "acme/gadgets", true)
	reconcile(t, env)
	p := sweepOf()
	if p.ReviewFrom == nil || time.Since(*p.ReviewFrom).Abs() > time.Minute ||
		p.PushesCheckedAt == nil || !p.PushesCheckedAt.Equal(*p.ReviewFrom) {
		t.Fatalf("resumed: review_from = %v, pushes_checked_at = %v; want both now", p.ReviewFrom, p.PushesCheckedAt)
	}
	logs := env.Logs()
	if !strings.Contains(logs, resumedLine) || !strings.Contains(logs, "project=acme/gadgets") {
		t.Errorf("no line about the resume:\n%s", logs)
	}
	// The next reconcile finds it on already, and leaves the time.
	from := *p.ReviewFrom
	reconcile(t, env)
	if p := sweepOf(); p.ReviewFrom == nil || !p.ReviewFrom.Equal(from) {
		t.Errorf("a second reconcile moved review_from from %v to %v", from, p.ReviewFrom)
	}
	if n := strings.Count(env.Logs(), resumedLine); n != 1 {
		t.Errorf("the resume was logged %d times, want once", n)
	}

	tenMinutesLater(t, env, l)
	afterResume := missedMR(2, sha('d'), 4*time.Minute, 2*time.Minute)
	l.mu.Lock()
	l.mrs = append(l.mrs, afterResume)
	l.mu.Unlock()
	env.Engine.sweepMissedPushes(env.ctx)

	if runs := sweptRuns(t, env, mr(1)); len(runs) != 0 {
		t.Errorf("runs of the change pushed during the pause = %+v; want none", runs)
	}
	runs := sweptRuns(t, env, mr(2))
	if len(runs) != 1 || runs[0].head != sha('d') || runs[0].state != store.Queued || !runs[0].bySweep {
		t.Fatalf("runs of the push after the resume = %+v; want one queued by the sweep\n%s", runs, env.Logs())
	}
}

// A GitLab instance that does not answer holds the check only for
// missedListTimeout. The other repository of that instance waits for the next
// check, and a GitHub repository is still listed in the same check. The
// repositories are ordered by the time of the failed try, so in the next check
// the other one is listed first, and the one that did not answer after it.
// Not parallel: it changes a package variable.
func TestMissedPushInstanceDown(t *testing.T) {
	old := missedListTimeout
	missedListTimeout = 300 * time.Millisecond
	t.Cleanup(func() { missedListTimeout = old })
	env := newTestEnv(t)
	f := addGitHub(t, env, true)
	const gizmosID, gizmosPath = int64(8), "acme/gizmos"
	cfg := env.Engine.Config
	cfg.Repositories = append(cfg.Repositories, config.Repository{
		GitLab: testInstance, Project: gizmosPath, FailureStatus: config.FailureStatusFailed, BlockingStatus: config.BlockingStatusFailed,
	})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	env.SeedProject(func(p *store.Project) {
		p.ProjectID, p.Path, p.HTTPURLToRepo, p.HookID, p.DeployTokenID = gizmosID, gizmosPath, "https://gitlab.example.com/acme/gizmos.git", 21, 22
	})
	reviewFrom(t, env, time.Hour)
	// At first the one that does not answer is the oldest, then the other
	// GitLab one, then the GitHub one.
	rawExec(t, env, `UPDATE projects SET review_from = now() - interval '3 hours' WHERE project_id = 7`)
	rawExec(t, env, `UPDATE projects SET review_from = now() - interval '2 hours' WHERE project_id = 8`)
	env.GitLab.Handle(http.MethodGet, mrListPath(testProjectID), func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // until the client gives up
	})
	serveMissed(env, gizmosID)
	p := &ghPulls{page: []map[string]any{ghMissedPR(5, sha('b'), 10*time.Minute, 3*time.Minute)}}
	serveGHPulls(f, p)
	lists := func(id int64) int { return len(env.GitLab.Requests(http.MethodGet, mrListPath(id))) }

	start := time.Now()
	env.Engine.sweepMissedPushes(env.ctx)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the check took %v; want about the list timeout, %v", took, missedListTimeout)
	}

	if lists(testProjectID) != 1 || lists(gizmosID) != 0 {
		t.Fatalf("lists = %d of the one that does not answer and %d of the other; want 1 and 0\n%s",
			lists(testProjectID), lists(gizmosID), env.Logs())
	}
	if runs := sweptRuns(t, env, ghKey(5)); len(runs) != 1 || !runs[0].bySweep {
		t.Fatalf("runs = %+v; want the GitHub push queued in the same check\n%s", runs, env.Logs())
	}
	if at := checkedAt(t, env, testInstance, testProjectID); at != nil {
		t.Errorf("pushes_checked_at = %v of the one that does not answer; want none", at)
	}
	logs := env.Logs()
	if !strings.Contains(logs, "took longer than "+missedListTimeout.String()) ||
		!strings.Contains(logs, "instance="+testInstance) || !strings.Contains(logs, "project="+testProjectPath) {
		t.Errorf("no warning about the list that did not end, with its instance and project:\n%s", logs)
	}

	env.Engine.sweepMissedPushes(env.ctx)
	if lists(testProjectID) != 2 || lists(gizmosID) != 1 {
		t.Errorf("lists = %d of the one that does not answer and %d of the other; want 2 and 1: its failed try is the latest, so it is after the other",
			lists(testProjectID), lists(gizmosID))
	}
	if at := checkedAt(t, env, testInstance, gizmosID); at == nil {
		t.Error("the other repository was not checked")
	}
}

// The list never starts before review_from. After a resume, a change with a
// run from before the pause, pushed 2 minutes before the resume, gets no run:
// the overlap must not reach into the pause. A change pushed 2 minutes after
// the resume is queued.
func TestMissedPushWindowStartsAtReviewFrom(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	old := env.Enqueue(4, sha('a'))
	// A resume 10 minutes ago sets both times then.
	rawExec(t, env, `UPDATE projects SET review_from = now() - interval '10 minutes',
		pushes_checked_at = now() - interval '10 minutes'`)
	duringPause := missedMR(4, sha('c'), time.Hour, 12*time.Minute)
	afterResume := missedMR(5, sha('d'), 9*time.Minute, 8*time.Minute)
	serveMissed(env, testProjectID, duringPause, afterResume)

	env.Engine.sweepMissedPushes(env.ctx)

	if runs := sweptRuns(t, env, env.MRKey(4)); len(runs) != 1 || runs[0].id != old || runs[0].state != store.Queued {
		t.Errorf("runs of the change pushed during the pause = %+v; want only the run from before the pause, as it was", runs)
	}
	runs := sweptRuns(t, env, env.MRKey(5))
	if len(runs) != 1 || runs[0].head != sha('d') || runs[0].state != store.Queued || !runs[0].bySweep {
		t.Fatalf("runs of the push after the resume = %+v; want one queued by the sweep\n%s", runs, env.Logs())
	}
}

// A pause whose webhook can't be deleted still stops the check: review_from
// is emptied before GitLab is asked.
func TestMissedPushPauseWithFailedCleanup(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	const gadgets = int64(9)
	serveProject(env, testProjectID, testProjectPath)
	serveProject(env, gadgets, "acme/gadgets")
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	reconcile(t, env)
	if p, _ := project(t, env, gadgets); p.ReviewFrom == nil {
		t.Fatal("no review_from before the pause, so the test proves nothing")
	}

	pause(t, env, "acme/gadgets", false)
	env.GitLab.Reply(http.MethodDelete, "/projects/9/hooks/"+strconv.FormatInt(newHookID, 10), http.StatusForbidden,
		`{"message":"403 Forbidden"}`)
	if err := env.Engine.Reconcile(env.ctx); err == nil {
		t.Fatal("Reconcile = nil; want the failed webhook delete")
	}

	if p, _ := project(t, env, gadgets); p.ReviewFrom != nil || p.PushesCheckedAt != nil {
		t.Errorf("review_from = %v, pushes_checked_at = %v after a pause whose cleanup failed; want both empty",
			p.ReviewFrom, p.PushesCheckedAt)
	}
}

// missedOrder sorts by the later of the last failed try and the last check, so
// a repository whose list failed waits one round and is never starved.
// [no database]
func TestMissedOrder(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	proj := func(path string, checked, from time.Time) store.Project {
		p := store.Project{Instance: "gl", Path: path, ReviewFrom: &from}
		if !checked.IsZero() {
			p.PushesCheckedAt = &checked
		}
		return p
	}
	names := func(ps []store.Project) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Path)
		}
		return strings.Join(out, ",")
	}
	key := func(path string) repoKey { return keyOf("gl", path) }
	from := at(-600)

	t.Run("no tries keep the order of the store", func(t *testing.T) {
		e := &Engine{}
		in := []store.Project{proj("c", at(5), from), proj("a", at(1), from), proj("b", at(3), from)}
		if got := names(e.missedOrder(in)); got != "c,a,b" {
			t.Errorf("order = %s; want c,a,b", got)
		}
	})

	t.Run("a try goes after the earlier checks and before the later ones", func(t *testing.T) {
		e := &Engine{missedTried: map[repoKey]time.Time{key("s"): at(10)}}
		in := []store.Project{
			proj("s", at(1), from), proj("early", at(5), from),
			proj("late", at(20), from), proj("never", time.Time{}, from),
		}
		// never is checked at review_from, long ago, so it is first.
		if got := names(e.missedOrder(in)); got != "never,early,s,late" {
			t.Errorf("order = %s; want never,early,s,late", got)
		}
	})

	t.Run("a tied time keeps the order of the store", func(t *testing.T) {
		e := &Engine{missedTried: map[repoKey]time.Time{key("x"): at(5)}}
		in := []store.Project{proj("a", at(5), from), proj("x", at(1), from), proj("b", at(5), from)}
		if got := names(e.missedOrder(in)); got != "a,x,b" {
			t.Errorf("order = %s; want a,x,b", got)
		}
	})

	t.Run("a repository that failed is first again after one round", func(t *testing.T) {
		e := &Engine{missedTried: map[repoKey]time.Time{key("s"): at(10)}}
		// S failed at 10. A and B were checked before it, S is behind them.
		in := []store.Project{proj("s", at(1), from), proj("a", at(2), from), proj("b", at(3), from)}
		got := e.missedOrder(in)
		if names(got) != "a,b,s" {
			t.Fatalf("round 1 = %s; want a,b,s", names(got))
		}
		// The budget ends after A and B: both are checked after the try of S.
		in = []store.Project{proj("s", at(1), from), proj("a", at(11), from), proj("b", at(12), from)}
		if got := names(e.missedOrder(in)); got != "s,a,b" {
			t.Errorf("round 2 = %s; want s,a,b: S would be starved", got)
		}
		// S fails again at 13, so it waits behind A and B once more.
		e.missedTried[key("s")] = at(13)
		if got := names(e.missedOrder(in)); got != "a,b,s" {
			t.Errorf("round 3 = %s; want a,b,s", got)
		}
	})

	t.Run("entries of repositories not in the list are dropped", func(t *testing.T) {
		e := &Engine{missedTried: map[repoKey]time.Time{
			key("a"): at(10), key("gone"): at(10), keyOf("other", "a"): at(10),
		}}
		e.missedOrder([]store.Project{proj("a", at(1), from)})
		if len(e.missedTried) != 1 {
			t.Errorf("missedTried = %v; want only a", e.missedTried)
		}
		if _, ok := e.missedTried[key("a")]; !ok {
			t.Error("the entry of a listed repository was dropped")
		}
	})
}

// A failed list stores the time the caller gives (the database's time) in
// missedTried, whatever the kind of failure; only the instance-trouble kinds
// report down. A list that works removes the entry.
// Not parallel: one case changes a package variable.
// [no database]
func TestListChangesTriedTime(t *testing.T) {
	listedAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p := store.Project{Instance: "gl", Path: "acme/widgets"}
	k := keyOf(p.Instance, p.Path)
	warn := func(string, error) {}
	run := func(e *Engine, err error) (ok, down bool) {
		return e.listChanges(t.Context(), p, warn, listedAt, func(context.Context) error { return err })
	}
	cases := []struct {
		name string
		err  error
		down bool
	}{
		{"gitlab 5xx", &gitlab.APIError{Status: 502}, true},
		{"gitlab 429", &gitlab.APIError{Status: 429}, true},
		{"github 5xx", &github.APIError{Status: 503}, true},
		{"github 403 rate limit", &github.APIError{Status: 403, RateLimited: true}, true},
		{"gitlab 403", &gitlab.APIError{Status: 403}, false},
		{"gitlab 404", &gitlab.APIError{Status: 404}, false},
		{"github 403 refusal", &github.APIError{Status: 403}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := &Engine{Config: &config.Config{}}
			ok, down := run(e, c.err)
			if ok || down != c.down {
				t.Errorf("ok, down = %v, %v; want false, %v", ok, down, c.down)
			}
			if got, in := e.missedTried[k]; !in || !got.Equal(listedAt) {
				t.Errorf("missedTried = %v, %v; want %v", got, in, listedAt)
			}
		})
	}

	t.Run("a timeout is instance trouble", func(t *testing.T) {
		old := missedListTimeout
		missedListTimeout = 20 * time.Millisecond
		t.Cleanup(func() { missedListTimeout = old })
		e := &Engine{Config: &config.Config{}}
		ok, down := e.listChanges(t.Context(), p, warn, listedAt, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if ok || !down {
			t.Errorf("ok, down = %v, %v; want false, true", ok, down)
		}
		if got := e.missedTried[k]; !got.Equal(listedAt) {
			t.Errorf("missedTried = %v; want %v", got, listedAt)
		}
	})

	t.Run("a list that works removes the entry", func(t *testing.T) {
		e := &Engine{Config: &config.Config{}, missedTried: map[repoKey]time.Time{k: listedAt.Add(-time.Hour)}}
		if ok, down := run(e, nil); !ok || down {
			t.Errorf("ok, down = %v, %v; want true, false", ok, down)
		}
		if _, in := e.missedTried[k]; in {
			t.Error("the entry stayed after a list that works")
		}
	})
}
