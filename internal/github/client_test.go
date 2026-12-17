package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/lease"
)

const testToken = "github_pat_super-secret-token"

type recorded struct {
	Method string
	Path   string // escaped path
	Query  string
	Body   string
	Header http.Header
}

type recorder struct {
	mu   sync.Mutex
	reqs []recorded
}

func (r *recorder) all() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recorded(nil), r.reqs...)
}

func (r *recorder) get(i int) recorded {
	all := r.all()
	if i >= len(all) {
		panic("request " + strconv.Itoa(i) + " was not made")
	}
	return all[i]
}

// server starts an httptest server that records each request before handing
// it to h.
func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, recorded{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b), r.Header.Clone()})
		rec.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// serve returns a token client against a recording server, with sleeps skipped.
func serve(t *testing.T, h http.HandlerFunc) (*Client, *recorder) {
	t.Helper()
	srv, rec := server(t, h)
	c := NewTokenClient(srv.URL, testToken, srv.Client())
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c, rec
}

func jsonReply(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func expect(t *testing.T, got recorded, method, path, query string) {
	t.Helper()
	if got.Method != method || got.Path != path || got.Query != query {
		t.Fatalf("request = %s %s ?%s, want %s %s ?%s", got.Method, got.Path, got.Query, method, path, query)
	}
}

// jsonEq compares a JSON request body with want, ignoring key order.
func jsonEq(t *testing.T, body string, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(body), &g); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("body = %s, want %s", body, want)
	}
}

var ctx = context.Background()

func TestHeaders(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 5, "login": "pergent-approver"}))
	u, err := c.CurrentUser(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != 5 || u.Login != "pergent-approver" {
		t.Fatalf("user = %+v", u)
	}
	got := rec.get(0)
	expect(t, got, "GET", "/user", "")
	for k, want := range map[string]string{
		"Accept":               "application/vnd.github+json",
		"X-Github-Api-Version": "2022-11-28",
		"User-Agent":           "pergent-sh",
		"Authorization":        "Bearer " + testToken,
	} {
		if g := got.Header.Get(k); g != want {
			t.Errorf("%s = %q, want %q", k, g, want)
		}
	}
	if got.Header.Get("Content-Type") != "" {
		t.Errorf("Content-Type on a GET without a body = %q", got.Header.Get("Content-Type"))
	}
}

func TestBaseURLTrailingSlashAndDefault(t *testing.T) {
	srv, rec := server(t, jsonReply(map[string]any{"id": 5}))
	c := NewTokenClient(srv.URL+"/api/v3/", testToken, srv.Client())
	if _, err := c.CurrentUser(ctx); err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), "GET", "/api/v3/user", "")
	if d := NewTokenClient("", testToken, nil); d.base != "https://api.github.com" {
		t.Fatalf("default base = %q", d.base)
	}
}

func TestRepo(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 99, "full_name": "acme/widgets", "clone_url": "https://github.com/acme/widgets.git", "private": true, "default_branch": "main"}))
	r, err := c.Repo(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	want := Repository{ID: 99, FullName: "acme/widgets", CloneURL: "https://github.com/acme/widgets.git", Private: true, DefaultBranch: "main"}
	if r != want {
		t.Fatalf("repo = %+v", r)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets", "")
}

// GitHub's visibility word is kept: private is true for internal too.
func TestRepoVisibility(t *testing.T) {
	for _, v := range []string{"public", "internal", "private"} {
		c, _ := serve(t, jsonReply(map[string]any{"id": 99, "full_name": "acme/widgets", "private": v != "public", "visibility": v}))
		r, err := c.Repo(ctx, "acme", "widgets")
		if err != nil || r.Visibility != v || r.Private != (v != "public") {
			t.Errorf("Repo with visibility %q = %+v, %v", v, r, err)
		}
	}
	c, _ := serve(t, jsonReply(map[string]any{"id": 99, "private": true}))
	if r, err := c.Repo(ctx, "acme", "widgets"); err != nil || r.Visibility != "" {
		t.Errorf("Repo without visibility = %+v, %v; want it empty", r, err)
	}
}

func TestRepoNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Not Found"}`, 404) })
	_, err := c.Repo(ctx, "acme", "none")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// Owner and repo are single path segments: a "/" or a space is escaped, and
// a segment that would change the path ("", ".", "..") is refused unsent.
func TestPathSegmentsEscaped(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 1}))
	if _, err := c.Repo(ctx, "ac/me", "wid gets"); err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), "GET", "/repos/ac%2Fme/wid%20gets", "")
	for _, bad := range [][2]string{{"", "widgets"}, {"acme", ".."}, {".", "widgets"}} {
		if _, err := c.Repo(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("Repo(%q, %q) succeeded", bad[0], bad[1])
		}
	}
	if _, _, err := c.File(ctx, "acme", "widgets", ".pergent/../secret", "abc"); err == nil {
		t.Error("File accepted a .. segment")
	}
	if n := len(rec.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestPullRequest(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{
		"number": 3, "state": "closed", "merged": true, "draft": true,
		"head": map[string]any{"ref": "feature", "sha": "h1"},
		"base": map[string]any{"ref": "main", "sha": "b1"},
	}))
	pr, err := c.PullRequest(ctx, "acme", "widgets", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequest{Number: 3, State: "closed", Merged: true, Draft: true, Head: Ref{Ref: "feature", SHA: "h1"}, Base: Ref{Ref: "main", SHA: "b1"}}
	if pr != want {
		t.Fatalf("pr = %+v", pr)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/pulls/3", "")
}

func TestCompare(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"merge_base_commit": map[string]any{"sha": "mb"}, "status": "ahead"}))
	mb, err := c.Compare(ctx, "acme", "widgets", "b1", "h1")
	if err != nil || mb != "mb" {
		t.Fatalf("Compare = %q, %v", mb, err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/compare/b1...h1", "")
}

func TestCompareNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	if _, err := c.Compare(ctx, "acme", "widgets", "b1", "h1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestFile(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "be kind\n") })
	b, ok, err := c.File(ctx, "acme", "widgets", ".pergent/instructions.md", sha)
	if err != nil || !ok || string(b) != "be kind\n" {
		t.Fatalf("File = %q, %v, %v", b, ok, err)
	}
	got := rec.get(0)
	expect(t, got, "GET", "/repos/acme/widgets/contents/.pergent/instructions.md", "ref="+sha)
	if a := got.Header.Get("Accept"); a != "application/vnd.github.raw+json" {
		t.Fatalf("Accept = %q", a)
	}
}

func TestCommitSHA(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	c, rec := serve(t, jsonReply(map[string]any{"sha": sha}))
	got, err := c.CommitSHA(ctx, "acme", "widgets", "release/v1.0")
	if err != nil || got != sha {
		t.Fatalf("CommitSHA = %q, %v", got, err)
	}
	// The ref is one path segment: its slash is escaped.
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/commits/release%2Fv1.0", "")

	missing, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Not Found"}`, 404) })
	if _, err := missing.CommitSHA(ctx, "acme", "widgets", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	empty, _ := serve(t, jsonReply(map[string]any{"node_id": "x"}))
	if _, err := empty.CommitSHA(ctx, "acme", "widgets", "main"); err == nil {
		t.Fatal("a reply with no sha must be an error")
	}
	if _, err := c.CommitSHA(ctx, "acme", "widgets", ".."); err == nil {
		t.Fatal(`ref ".." must be refused`)
	}
}

func TestFileMaxIsBounded(t *testing.T) {
	big := strings.Repeat("x", 4096)
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, big) })
	if b, ok, err := c.FileMax(ctx, "acme", "widgets", "a.md", "sha", 4096); err != nil || !ok || len(b) != 4096 {
		t.Fatalf("at the limit: len=%d ok=%v err=%v", len(b), ok, err)
	}
	b, ok, err := c.FileMax(ctx, "acme", "widgets", "a.md", "sha", 4095)
	if !errors.Is(err, ErrTooLarge) || ok || b != nil {
		t.Fatalf("over the limit: len=%d ok=%v err=%v, want ErrTooLarge", len(b), ok, err)
	}
	// An oversize file is not retried.
	var n int
	c2, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { n++; _, _ = io.WriteString(w, big) })
	_, _, _ = c2.FileMax(ctx, "acme", "widgets", "a.md", "sha", 10)
	if n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	if b, ok, err := c.File(ctx, "acme", "widgets", "a.md", "sha"); err != nil || !ok || len(b) != 4096 {
		t.Fatalf("File: len=%d ok=%v err=%v", len(b), ok, err)
	}
}

func TestFilePathSegmentsEscaped(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") })
	if _, _, err := c.File(ctx, "acme", "widgets", ".pergent/skills/a b#?.md", "feature/x"); err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/contents/.pergent/skills/a%20b%23%3F.md", "ref=feature%2Fx")
}

func TestFileNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Not Found"}`, 404) })
	b, ok, err := c.File(ctx, "acme", "widgets", ".pergent/instructions.md", "abc")
	if b != nil || ok || err != nil {
		t.Fatalf("File = %q, %v, %v", b, ok, err)
	}
}

// A path that is a directory: even with the raw media type GitHub answers
// with the JSON listing. That is not a file (as on GitLab).
func TestFileDirectoryIsNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, ` [{"name":"a.md","path":".pergent/skills/a.md","type":"file"}]`)
	})
	b, ok, err := c.File(ctx, "acme", "widgets", ".pergent/skills", "abc")
	if b != nil || ok || err != nil {
		t.Fatalf("File(directory) = %q, %v, %v; want nil, false, nil", b, ok, err)
	}
}

// A file whose content happens to start with '[' is still a file: the raw
// media type is not JSON.
func TestFileStartingWithBracket(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.github.raw+json")
		_, _ = io.WriteString(w, "[section]\n")
	})
	b, ok, err := c.File(ctx, "acme", "widgets", "a.ini", "abc")
	if string(b) != "[section]\n" || !ok || err != nil {
		t.Fatalf("File = %q, %v, %v", b, ok, err)
	}
}

func TestTree(t *testing.T) {
	c, rec := serve(t, jsonReply([]map[string]any{
		{"name": "a.md", "path": ".pergent/skills/a.md", "type": "file"},
		{"name": "b", "path": ".pergent/skills/b", "type": "dir"},
		{"name": "l.md", "path": ".pergent/skills/l.md", "type": "symlink"},
		{"name": "sub", "path": ".pergent/skills/sub", "type": "submodule"},
	}))
	got, err := c.Tree(ctx, "acme", "widgets", ".pergent/skills", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.TreeEntry{
		{Name: "a.md", Path: ".pergent/skills/a.md", Type: "blob"},
		{Name: "b", Path: ".pergent/skills/b", Type: "tree"},
		{Name: "l.md", Path: ".pergent/skills/l.md", Type: "symlink"},
		{Name: "sub", Path: ".pergent/skills/sub", Type: "commit"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tree = %+v", got)
	}
	r := rec.get(0)
	expect(t, r, "GET", "/repos/acme/widgets/contents/.pergent/skills", "ref=abc")
	if a := r.Header.Get("Accept"); a != "application/vnd.github+json" {
		t.Fatalf("Accept = %q", a)
	}
}

func TestTreeNotFoundOrNotADirectory(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	got, err := c.Tree(ctx, "acme", "widgets", ".pergent/skills", "abc")
	if got != nil || err != nil {
		t.Fatalf("Tree = %v, %v", got, err)
	}
	// A file at the path is an object, not a listing: no directory there.
	c, _ = serve(t, jsonReply(map[string]any{"type": "file", "name": "skills", "path": ".pergent/skills"}))
	got, err = c.Tree(ctx, "acme", "widgets", ".pergent/skills", "abc")
	if got != nil || err != nil {
		t.Fatalf("Tree on a file = %v, %v", got, err)
	}
}

func TestIssueCommentsPaginates(t *testing.T) {
	var srvURL string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<`+srvURL+`/repositories/99/issues/3/comments?per_page=100&page=2>; rel="next", <`+srvURL+`/repositories/99/issues/3/comments?per_page=100&page=2>; rel="last"`)
			_, _ = io.WriteString(w, `[{"id":1,"body":"a","user":{"id":7,"login":"x"}}]`)
			return
		}
		w.Header().Set("Link", `<`+srvURL+`/repositories/99/issues/3/comments?per_page=100&page=1>; rel="prev", <`+srvURL+`/repositories/99/issues/3/comments?per_page=100&page=1>; rel="first"`)
		_, _ = io.WriteString(w, `[{"id":2,"body":"<!-- pergent -->","user":{"id":8,"login":"y"}}]`)
	})
	srvURL = c.base
	got, err := c.IssueComments(ctx, "acme", "widgets", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Comment{{ID: 1, Body: "a", User: User{ID: 7, Login: "x"}}, {ID: 2, Body: "<!-- pergent -->", User: User{ID: 8, Login: "y"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("comments = %+v", got)
	}
	all := rec.all()
	if len(all) != 2 {
		t.Fatalf("requests = %d", len(all))
	}
	expect(t, all[0], "GET", "/repos/acme/widgets/issues/3/comments", "per_page=100")
	expect(t, all[1], "GET", "/repositories/99/issues/3/comments", "per_page=100&page=2")
	if all[1].Header.Get("Authorization") != "Bearer "+testToken {
		t.Fatal("page 2 sent without the token")
	}
}

// A next link to another host would carry the token there: refused.
func TestPaginationLinkToAnotherHostRefused(t *testing.T) {
	var leaked int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked++
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(other.Close)
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<`+other.URL+`/repos/acme/widgets/issues/3/comments?page=2>; rel="next"`)
		_, _ = io.WriteString(w, `[]`)
	})
	_, err := c.IssueComments(ctx, "acme", "widgets", 3)
	if err == nil || leaked != 0 {
		t.Fatalf("err = %v, other host requests = %d", err, leaked)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateIssueComment(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":44}`)
	})
	id, err := c.CreateIssueComment(ctx, "acme", "widgets", 3, "hello")
	if err != nil || id != 44 {
		t.Fatalf("CreateIssueComment = %d, %v", id, err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/issues/3/comments", "")
	jsonEq(t, got.Body, `{"body":"hello"}`)
	if got.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", got.Header.Get("Content-Type"))
	}
}

func TestUpdateIssueComment(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 44}))
	if err := c.UpdateIssueComment(ctx, "acme", "widgets", 44, "new"); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "PATCH", "/repos/acme/widgets/issues/comments/44", "")
	jsonEq(t, got.Body, `{"body":"new"}`)
}

func TestUpdateIssueCommentNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	if err := c.UpdateIssueComment(ctx, "acme", "widgets", 44, "new"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateCheckRun(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":555}`)
	})
	id, err := c.CreateCheckRun(ctx, "acme", "widgets", "pergent", "h1", "in_progress", "success", "pergent review running", "See the PR comment.")
	if err != nil || id != 555 {
		t.Fatalf("CreateCheckRun = %d, %v", id, err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/check-runs", "")
	// Not completed: the conclusion is left out even when given.
	jsonEq(t, got.Body, `{"name":"pergent","head_sha":"h1","status":"in_progress","output":{"title":"pergent review running","summary":"See the PR comment."}}`)

	if _, err := c.CreateCheckRun(ctx, "acme", "widgets", "pergent", "h1", "completed", "neutral", "No blocking issues", "See the PR comment."); err != nil {
		t.Fatal(err)
	}
	jsonEq(t, rec.get(1).Body, `{"name":"pergent","head_sha":"h1","status":"completed","conclusion":"neutral","output":{"title":"No blocking issues","summary":"See the PR comment."}}`)
}

// UpdateCheckRun changes a check run in place: its status, conclusion (only
// when completed) and output, never its name or commit. A check run that is
// gone is ErrNotFound.
func TestUpdateCheckRun(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/9") {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":555}`)
	})
	if err := c.UpdateCheckRun(ctx, "acme", "widgets", 555, "in_progress", "success", "retrying on backup model (2 of 3)", "See the PR comment."); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "PATCH", "/repos/acme/widgets/check-runs/555", "")
	jsonEq(t, got.Body, `{"status":"in_progress","output":{"title":"retrying on backup model (2 of 3)","summary":"See the PR comment."}}`)

	if err := c.UpdateCheckRun(ctx, "acme", "widgets", 555, "completed", "failure", "Failed", "See the PR comment."); err != nil {
		t.Fatal(err)
	}
	jsonEq(t, rec.get(1).Body, `{"status":"completed","conclusion":"failure","output":{"title":"Failed","summary":"See the PR comment."}}`)

	if err := c.UpdateCheckRun(ctx, "acme", "widgets", 9, "completed", "failure", "Failed", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateCheckRun of a gone check run = %v, want ErrNotFound", err)
	}
}

func TestCreateReview(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 80}))
	id, err := c.CreateReview(ctx, "acme", "widgets", 3, "h1", "APPROVE")
	if err != nil || id != 80 {
		t.Fatalf("CreateReview = %d, %v", id, err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/pulls/3/reviews", "")
	jsonEq(t, got.Body, `{"commit_id":"h1","event":"APPROVE"}`)
}

func TestListReviewsPaginates(t *testing.T) {
	var base string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<`+base+`/repos/acme/widgets/pulls/3/reviews?per_page=100&page=2>; rel="next"`)
			_, _ = io.WriteString(w, `[{"id":1,"user":{"id":7},"state":"APPROVED","commit_id":"h0"}]`)
			return
		}
		_, _ = io.WriteString(w, `[{"id":2,"user":{"id":7},"state":"DISMISSED","commit_id":"h1"}]`)
	})
	base = c.base
	got, err := c.ListReviews(ctx, "acme", "widgets", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Review{{ID: 1, User: User{ID: 7}, State: "APPROVED", CommitID: "h0"}, {ID: 2, User: User{ID: 7}, State: "DISMISSED", CommitID: "h1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reviews = %+v", got)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/pulls/3/reviews", "per_page=100")
	expect(t, rec.get(1), "GET", "/repos/acme/widgets/pulls/3/reviews", "per_page=100&page=2")
}

func TestDismissReview(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 80, "state": "DISMISSED"}))
	if err := c.DismissReview(ctx, "acme", "widgets", 3, 80, "pergent: the reviewed commit or target changed"); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "PUT", "/repos/acme/widgets/pulls/3/reviews/80/dismissals", "")
	jsonEq(t, got.Body, `{"message":"pergent: the reviewed commit or target changed","event":"DISMISS"}`)
}

func TestDismissReviewNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	if err := c.DismissReview(ctx, "acme", "widgets", 3, 80, "m"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestTokenExpiry(t *testing.T) {
	n := 0
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			w.Header().Set("GitHub-Authentication-Token-Expiration", "2026-11-10 08:00:00 UTC")
		} else {
			w.Header().Set("GitHub-Authentication-Token-Expiration", "2026-12-01 10:00:00 +0700")
		}
		_, _ = io.WriteString(w, `{"id":1}`)
	})
	if _, ok := c.TokenExpiry(); ok {
		t.Fatal("expiry known before any response")
	}
	if _, err := c.CurrentUser(ctx); err != nil {
		t.Fatal(err)
	}
	exp, ok := c.TokenExpiry()
	if !ok || !exp.Equal(time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("expiry = %v, %v", exp, ok)
	}
	if _, err := c.CurrentUser(ctx); err != nil {
		t.Fatal(err)
	}
	exp, _ = c.TokenExpiry()
	if !exp.Equal(time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("expiry = %v", exp)
	}
}

func TestRetryOn503ThenSuccess(t *testing.T) {
	n := 0
	var slept []time.Duration
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		if n < 3 {
			http.Error(w, "unavailable", 503)
			return
		}
		_, _ = io.WriteString(w, `{"id":5}`)
	})
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	u, err := c.CurrentUser(ctx)
	if err != nil || u.ID != 5 {
		t.Fatalf("u=%+v err=%v", u, err)
	}
	if len(rec.all()) != 3 {
		t.Fatalf("requests = %d", len(rec.all()))
	}
	if !reflect.DeepEqual(slept, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("slept = %v", slept)
	}
}

func TestRetryResendsBody(t *testing.T) {
	n := 0
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			http.Error(w, "x", 502)
			return
		}
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":1}`)
	})
	if _, err := c.CreateIssueComment(ctx, "acme", "widgets", 3, "hi"); err != nil {
		t.Fatal(err)
	}
	jsonEq(t, rec.get(1).Body, `{"body":"hi"}`)
}

func TestRetryGivesUpAfterThree(t *testing.T) {
	var slept []time.Duration
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 500) })
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	_, err := c.CurrentUser(ctx)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 500 {
		t.Fatalf("err = %v", err)
	}
	if len(rec.all()) != 4 {
		t.Fatalf("requests = %d", len(rec.all()))
	}
	if !reflect.DeepEqual(slept, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Fatalf("slept = %v", slept)
	}
}

func TestRetryAfterHonoredAndCapped(t *testing.T) {
	n := 0
	var slept []time.Duration
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			w.Header().Set("Retry-After", "7")
			http.Error(w, "slow down", 429)
		case 2:
			w.Header().Set("Retry-After", "600")
			http.Error(w, "slow down", 429)
		default:
			_, _ = io.WriteString(w, `{"id":5}`)
		}
	})
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	if _, err := c.CurrentUser(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(slept, []time.Duration{7 * time.Second, 30 * time.Second}) {
		t.Fatalf("slept = %v", slept)
	}
}

// GitHub's primary rate limit is a 403 (or 429) with X-RateLimit-Remaining: 0;
// the wait runs until X-RateLimit-Reset, capped at 30 s.
func TestRetryOnRateLimit403UntilReset(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	n := 0
	var slept []time.Duration
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(12*time.Second).Unix(), 10))
			http.Error(w, `{"message":"API rate limit exceeded"}`, 403)
		case 2:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
			http.Error(w, `{"message":"API rate limit exceeded"}`, 429)
		default:
			_, _ = io.WriteString(w, `{"id":5}`)
		}
	})
	c.now = func() time.Time { return now }
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	if _, err := c.CurrentUser(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rec.all()) != 3 || !reflect.DeepEqual(slept, []time.Duration{12 * time.Second, 30 * time.Second}) {
		t.Fatalf("requests = %d, slept = %v", len(rec.all()), slept)
	}
}

// A 403 that isn't a rate limit is a permission answer: not retried.
func TestNoRetryOnPlain403Or400(t *testing.T) {
	for _, status := range []int{400, 403, 422} {
		c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "4999")
			http.Error(w, `{"message":"no"}`, status)
		})
		_, err := c.CurrentUser(ctx)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != status {
			t.Fatalf("err = %v", err)
		}
		if len(rec.all()) != 1 {
			t.Fatalf("%d: requests = %d", status, len(rec.all()))
		}
	}
}

func TestRetryOnConnectionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	u := srv.URL
	srv.Close()
	c := NewTokenClient(u, testToken, nil)
	calls := 0
	c.sleep = func(ctx context.Context, d time.Duration) error { calls++; return nil }
	_, err := c.CurrentUser(ctx)
	if err == nil || calls != 3 {
		t.Fatalf("err = %v, sleeps = %d", err, calls)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error contains token: %v", err)
	}
}

func TestRetryStopsOnContextCancel(t *testing.T) {
	cctx, cancel := context.WithCancel(ctx)
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	c.sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	if _, err := c.CurrentUser(cctx); err == nil {
		t.Fatal("expected error")
	}
	if len(rec.all()) != 1 {
		t.Fatalf("requests = %d", len(rec.all()))
	}
}

// GitHub (or a proxy) echoing the token in an error body must not put it in
// the error, even where the stored body is cut at 4096 bytes.
func TestAPIErrorNeverContainsToken(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		pad := strings.Repeat("x", storedBody-len("echo: ")-len(tok)-len(tok)/2)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "echo: "+tok+pad+tok)
	})
	_, err := c.CurrentUser(ctx)
	if rec.get(0).Header.Get("Authorization") != "Bearer "+testToken {
		t.Fatal("the server didn't see the token, so the test proves nothing")
	}
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %T %v, want *APIError", err, err)
	}
	half := testToken[:len(testToken)/2]
	for name, text := range map[string]string{"err.Error()": err.Error(), "APIError.Body": ae.Body} {
		if strings.Contains(text, testToken) || strings.Contains(text, half) {
			t.Errorf("%s contains (part of) the token", name)
		}
	}
	if !strings.HasPrefix(ae.Body, "echo: ***") {
		t.Errorf("body = %q, want the token masked", ae.Body[:40])
	}
}

// The token travels in a header, so a redirect to another host (or port) is
// refused and nothing reaches that host.
func TestRedirectToAnotherHostRefused(t *testing.T) {
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	t.Cleanup(other.Close)
	for _, client := range []struct {
		name string
		hc   func(srv *httptest.Server) *http.Client
	}{
		{"given client", func(srv *httptest.Server) *http.Client { return srv.Client() }},
		{"default client", func(*httptest.Server) *http.Client { return nil }},
	} {
		t.Run(client.name, func(t *testing.T) {
			leaked = nil
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/user", http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			hc := client.hc(srv)
			c := NewTokenClient(srv.URL, testToken, hc)
			slept := 0
			c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
			_, err := c.CurrentUser(ctx)
			if err == nil {
				t.Fatal("followed a redirect to another host")
			}
			if len(leaked) != 0 {
				t.Fatalf("the other host got %d requests", len(leaked))
			}
			if strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "redirect") {
				t.Errorf("err = %v", err)
			}
			if slept != 0 {
				t.Errorf("retried a refused redirect %d times", slept)
			}
			if hc != nil && hc.CheckRedirect != nil {
				t.Error("NewTokenClient changed the caller's http.Client")
			}
		})
	}
}

func TestRedirectOnSameHostFollowed(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets" {
			http.Redirect(w, r, "/repositories/99", http.StatusMovedPermanently)
			return
		}
		_, _ = io.WriteString(w, `{"id":99}`)
	})
	r, err := c.Repo(ctx, "acme", "widgets")
	if err != nil || r.ID != 99 {
		t.Fatalf("Repo = %+v, %v", r, err)
	}
	if all := rec.all(); len(all) != 2 || all[1].Header.Get("Authorization") != "Bearer "+testToken {
		t.Fatalf("requests = %d", len(all))
	}
}

func TestAPIErrorTruncatesBody(t *testing.T) {
	e := &APIError{Status: 500, Body: strings.Repeat("x", 1000)}
	if msg := e.Error(); !strings.Contains(msg, "500") || len(msg) > 300 {
		t.Fatalf("msg = %q", msg)
	}
}

func TestMalformedJSONErrorHasNoToken(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "not json "+testToken) })
	_, err := c.CurrentUser(ctx)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestRulesetApprovals(t *testing.T) {
	c, rec := serve(t, jsonReply([]map[string]any{
		{"type": "deletion"},
		{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}},
		{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 2}},
	}))
	n, found, err := c.RulesetApprovals(context.Background(), "acme", "widgets", "release/v1")
	if err != nil || !found || n != 2 {
		t.Fatalf("RulesetApprovals = %d, %v, %v; want 2, true", n, found, err)
	}
	expect(t, rec.get(0), http.MethodGet, "/repos/acme/widgets/rules/branches/release/v1", "per_page=100")

	c, _ = serve(t, jsonReply([]any{}))
	if n, found, err := c.RulesetApprovals(context.Background(), "acme", "widgets", "main"); err != nil || found || n != 0 {
		t.Errorf("no rules: %d, %v, %v", n, found, err)
	}
	if _, _, err := c.RulesetApprovals(context.Background(), "acme", "widgets", ""); err == nil {
		t.Error("an empty branch was accepted")
	}
}

func TestProtectionApprovals(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"required_approving_review_count": 2}))
	n, err := c.ProtectionApprovals(context.Background(), "acme", "widgets", "main")
	if err != nil || n != 2 {
		t.Fatalf("ProtectionApprovals = %d, %v", n, err)
	}
	expect(t, rec.get(0), http.MethodGet, "/repos/acme/widgets/branches/main/protection/required_pull_request_reviews", "")

	c, _ = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, err := c.ProtectionApprovals(context.Background(), "acme", "widgets", "main"); err == nil {
		t.Error("a 403 was not an error")
	}
}

func TestBranchProtection(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{
		"required_status_checks": map[string]any{"contexts": []string{"ci"},
			"checks": []map[string]any{{"context": "ci"}, {"context": "build"}}},
		"required_pull_request_reviews": map[string]any{"required_approving_review_count": 0},
		"restrictions":                  map[string]any{"users": []any{}, "teams": []any{}},
		"lock_branch":                   map[string]any{"enabled": true},
		"allow_force_pushes":            map[string]any{"enabled": false},
	}))
	p, err := c.BranchProtection(context.Background(), "acme", "widgets", "release/v1")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), http.MethodGet, "/repos/acme/widgets/branches/release/v1/protection", "")
	if want := (Protection{PullRequestReviews: true, Restrictions: true, Locked: true, RequiredChecks: 2}); p != want {
		t.Errorf("BranchProtection = %+v; want %+v", p, want)
	}

	// Only force pushes and deletion blocked: nothing that stops a push.
	c, _ = serve(t, jsonReply(map[string]any{
		"allow_force_pushes": map[string]any{"enabled": false}, "allow_deletions": map[string]any{"enabled": false},
		"lock_branch":            map[string]any{"enabled": false},
		"required_status_checks": map[string]any{"contexts": []string{}, "checks": []any{}},
	}))
	if p, err := c.BranchProtection(context.Background(), "acme", "widgets", "main"); err != nil || p != (Protection{}) {
		t.Errorf("BranchProtection = %+v, %v; want nothing required", p, err)
	}

	c, _ = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, err := c.BranchProtection(context.Background(), "acme", "widgets", "main"); err == nil {
		t.Error("a 403 was not an error")
	}
	if _, err := c.BranchProtection(context.Background(), "acme", "widgets", ""); err == nil {
		t.Error("an empty branch was accepted")
	}
}

func TestBranchAndRuleTypes(t *testing.T) {
	// A protected branch: contexts and checks are counted once each.
	c, rec := serve(t, jsonReply(map[string]any{
		"name": "release/v1", "commit": map[string]any{"sha": "abc123"}, "protected": true,
		"protection": map[string]any{"enabled": true, "required_status_checks": map[string]any{
			"enforcement_level": "everyone", "contexts": []string{"ci", "lint"},
			"checks": []map[string]any{{"context": "ci", "app_id": 1}, {"context": "build", "app_id": 2}},
		}},
	}))
	b, err := c.Branch(context.Background(), "acme", "widgets", "release/v1")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), http.MethodGet, "/repos/acme/widgets/branches/release/v1", "")
	if want := (Branch{Commit: "abc123", Protected: true, ProtectionShown: true, RequiredChecks: 3}); b != want {
		t.Errorf("Branch = %+v; want %+v", b, want)
	}

	// No protection object (the caller isn't shown it): not shown, no checks.
	c, _ = serve(t, jsonReply(map[string]any{"name": "main", "commit": map[string]any{"sha": "def"}, "protected": true}))
	if b, err := c.Branch(context.Background(), "acme", "widgets", "main"); err != nil ||
		b != (Branch{Commit: "def", Protected: true}) {
		t.Errorf("Branch without protection = %+v, %v", b, err)
	}

	// A branch that doesn't exist is ErrNotFound.
	c, _ = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Branch not found"}`)
	})
	if _, err := c.Branch(context.Background(), "acme", "widgets", "main"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing branch: err = %v; want ErrNotFound", err)
	}
	if _, err := c.Branch(context.Background(), "acme", "widgets", ""); err == nil {
		t.Error("an empty branch was accepted")
	}

	// Rule types, across pages, in order.
	var srvURL string
	c, rec = serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<`+srvURL+r.URL.EscapedPath()+`?per_page=100&page=2>; rel="next"`)
			jsonReply([]map[string]any{{"type": "deletion"}, {"type": "pull_request"}})(w, r)
			return
		}
		jsonReply([]map[string]any{{"type": "required_status_checks"}})(w, r)
	})
	srvURL = c.base
	types, err := c.BranchRuleTypes(context.Background(), "acme", "widgets", "release/v1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(types, []string{"deletion", "pull_request", "required_status_checks"}) {
		t.Errorf("BranchRuleTypes = %v", types)
	}
	expect(t, rec.get(0), http.MethodGet, "/repos/acme/widgets/rules/branches/release/v1", "per_page=100")

	c, _ = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, err := c.BranchRuleTypes(context.Background(), "acme", "widgets", "main"); err == nil {
		t.Error("a 403 was not an error")
	}
}

func TestRepoAccess(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 99, "full_name": "acme/widgets", "private": true,
		"permissions": map[string]any{"admin": false, "push": false, "pull": true}}))
	a, err := c.RepoAccess(ctx, "acme", "widgets")
	if err != nil || a != (RepoAccess{ID: 99, FullName: "acme/widgets", Private: true, Pull: true}) {
		t.Fatalf("RepoAccess = %+v, %v", a, err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets", "")

	// No permissions object (an App token never gets one): no pull.
	c, _ = serve(t, jsonReply(map[string]any{"private": false}))
	if a, err := c.RepoAccess(ctx, "acme", "widgets"); err != nil || a != (RepoAccess{}) {
		t.Fatalf("RepoAccess without permissions = %+v, %v", a, err)
	}

	c, _ = serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Not Found"}`, 404) })
	if _, err := c.RepoAccess(ctx, "acme", "widgets"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RepoAccess of an unseen repository = %v, want ErrNotFound", err)
	}
}

func TestUserReposReadableOnly(t *testing.T) {
	c, rec := serve(t, jsonReply([]map[string]any{
		{"full_name": "acme/widgets", "private": true, "permissions": map[string]any{"pull": true}},
		{"full_name": "acme/secret", "private": true, "permissions": map[string]any{"pull": false}},
		{"full_name": "acme/open", "private": false, "permissions": map[string]any{"pull": true}},
	}))
	got, truncated, err := c.UserRepos(ctx, ListOptions{Limit: 10})
	if err != nil || truncated {
		t.Fatalf("truncated=%v err=%v", truncated, err)
	}
	if strings.Join(got, ",") != "acme/widgets,acme/open" {
		t.Fatalf("repos = %v", got)
	}
	expect(t, rec.get(0), "GET", "/user/repos", "per_page=100")

	// Match keeps the names holding it, ignoring case, before the limit.
	got, truncated, err = c.UserRepos(ctx, ListOptions{Match: "OPEN", Limit: 1})
	if err != nil || truncated || strings.Join(got, ",") != "acme/open" {
		t.Fatalf("matched = %v, %v, %v", got, truncated, err)
	}
}

func TestUserReposStopsAtLimit(t *testing.T) {
	var srvURL string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<`+srvURL+`/user/repos?page=2>; rel="next"`)
		jsonReply([]map[string]any{
			{"full_name": "acme/a", "permissions": map[string]any{"pull": true}},
			{"full_name": "acme/b", "permissions": map[string]any{"pull": true}},
		})(w, r)
	})
	srvURL = c.base
	got, truncated, err := c.UserRepos(ctx, ListOptions{Limit: 1})
	if err != nil || !truncated || len(got) != 1 {
		t.Fatalf("got=%v truncated=%v err=%v", got, truncated, err)
	}
	if n := len(rec.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

// Each page has its own deadline; a failed page returns the pages read
// before it with the error.
func TestUserReposPageTimeoutKeepsWhatWasRead(t *testing.T) {
	var srvURL string
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Link", `<`+srvURL+`/user/repos?page=2>; rel="next"`)
		jsonReply([]map[string]any{{"full_name": "acme/a", "permissions": map[string]any{"pull": true}}})(w, r)
	})
	srvURL = c.base
	got, _, err := c.UserRepos(ctx, ListOptions{Limit: 10, CallTimeout: 100 * time.Millisecond})
	if err == nil || strings.Join(got, ",") != "acme/a" {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestInstallationReposPaginates(t *testing.T) {
	var srvURL string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			jsonReply(map[string]any{"total_count": 2, "repositories": []map[string]any{{"full_name": "acme/payments"}}})(w, r)
			return
		}
		w.Header().Set("Link", `<`+srvURL+`/installation/repositories?page=2>; rel="next"`)
		jsonReply(map[string]any{"total_count": 2, "repositories": []map[string]any{{"full_name": "acme/widgets"}}})(w, r)
	})
	srvURL = c.base
	got, truncated, err := c.InstallationRepos(ctx, ListOptions{Limit: 10})
	if err != nil || truncated || strings.Join(got, ",") != "acme/widgets,acme/payments" {
		t.Fatalf("got=%v truncated=%v err=%v", got, truncated, err)
	}
	expect(t, rec.get(0), "GET", "/installation/repositories", "per_page=100")
	got, _, err = c.InstallationRepos(ctx, ListOptions{Match: "pay", Limit: 10})
	if err != nil || strings.Join(got, ",") != "acme/payments" {
		t.Fatalf("matched = %v, %v", got, err)
	}
}

func TestReactToIssueComment(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":1,"content":"+1"}`)
	})
	if err := c.ReactToIssueComment(ctx, "acme", "widgets", 44, "+1"); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/issues/comments/44/reactions", "")
	jsonEq(t, got.Body, `{"content":"+1"}`)
}

// Reacting twice with the same content is a 200 for the existing reaction.
func TestReactToIssueCommentExisting(t *testing.T) {
	c, _ := serve(t, jsonReply(map[string]any{"id": 1, "content": "eyes"}))
	if err := c.ReactToIssueComment(ctx, "acme", "widgets", 44, "eyes"); err != nil {
		t.Fatal(err)
	}
}

func TestReactToIssueCommentGone(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	if err := c.ReactToIssueComment(ctx, "acme", "widgets", 44, "eyes"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestCollaboratorPermission(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"permission": "write", "role_name": "maintain",
		"user": map[string]any{"login": "dev"}}))
	p, err := c.CollaboratorPermission(ctx, "acme", "widgets", "dev")
	if err != nil || p.Permission != "write" || p.Role != "maintain" {
		t.Fatalf("CollaboratorPermission = %+v, %v", p, err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/collaborators/dev/permission", "")
}

func TestCollaboratorPermissionEscapesLogin(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"permission": "none"}))
	if _, err := c.CollaboratorPermission(ctx, "acme", "widgets", "a/b"); err != nil {
		t.Fatal(err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/collaborators/a%2Fb/permission", "")
}

func TestCollaboratorPermissionUnknownUser(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 404) })
	if _, err := c.CollaboratorPermission(ctx, "acme", "widgets", "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPullFiles(t *testing.T) {
	var srvURL string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<`+srvURL+`/repositories/99/pulls/3/files?per_page=100&page=2>; rel="next"`)
			_, _ = io.WriteString(w, `[{"filename":"a.go","status":"modified","patch":"@@ -1 +1 @@\n-a\n+b"},{"filename":"gone.go","status":"removed","patch":"@@ -1 +0,0 @@\n-x"}]`)
			return
		}
		_, _ = io.WriteString(w, `[{"filename":"new.go","previous_filename":"old.go","status":"renamed"},{"filename":"img.png","status":"added"}]`)
	})
	srvURL = c.base
	got, err := c.PullFiles(ctx, "acme", "widgets", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.FileDiff{
		{Path: "a.go", Patch: "@@ -1 +1 @@\n-a\n+b"},
		{Path: "gone.go", Deleted: true, Patch: "@@ -1 +0,0 @@\n-x"},
		{Path: "new.go", OldPath: "old.go"},
		{Path: "img.png"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PullFiles = %+v", got)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/pulls/3/files", "per_page=100")
	expect(t, rec.get(1), "GET", "/repositories/99/pulls/3/files", "per_page=100&page=2")
}

func TestCompareFiles(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": "aaa"}, "files": []map[string]any{
		{"filename": "a.go", "status": "modified", "patch": "@@ -1 +1 @@\n-a\n+b"},
		{"filename": "b.go", "status": "removed"},
	}}))
	got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.FileDiff{{Path: "a.go", Patch: "@@ -1 +1 @@\n-a\n+b"}, {Path: "b.go", Deleted: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CompareFiles = %+v", got)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/compare/aaa...bbb", "per_page=100")
}

// The files of a three-dot comparison describe from..to only when from is an
// ancestor of to; after a force-push they are the diff from the merge base.
func TestCompareFilesAncestry(t *testing.T) {
	files := []map[string]any{{"filename": "a.go", "status": "modified"}}
	for name, tc := range map[string]struct {
		reply   map[string]any
		wantErr bool
		wantLen int
	}{
		"ahead":     {map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": "aaa"}, "files": files}, false, 1},
		"identical": {map[string]any{"status": "identical", "merge_base_commit": map[string]any{"sha": "aaa"}, "files": []map[string]any{}}, false, 0},
		"diverged":  {map[string]any{"status": "diverged", "merge_base_commit": map[string]any{"sha": "ccc"}, "files": files}, true, 0},
		"behind":    {map[string]any{"status": "behind", "merge_base_commit": map[string]any{"sha": "bbb"}, "files": files}, true, 0},
		"no status": {map[string]any{"files": files}, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := serve(t, jsonReply(tc.reply))
			got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb")
			if tc.wantErr {
				if !errors.Is(err, ErrNotAncestor) || got != nil {
					t.Fatalf("got=%+v err=%v, want ErrNotAncestor", got, err)
				}
				return
			}
			if err != nil || len(got) != tc.wantLen {
				t.Fatalf("len=%d err=%v", len(got), err)
			}
		})
	}
}

// A response with no file list says nothing about what changed, so it is not
// taken for no change (ErrPartialDiff); an empty list is.
func TestCompareFilesWithoutAListIsPartial(t *testing.T) {
	for name, reply := range map[string]map[string]any{
		"no files key": {"status": "ahead", "merge_base_commit": map[string]any{"sha": "aaa"}},
		"null files":   {"status": "ahead", "merge_base_commit": map[string]any{"sha": "aaa"}, "files": nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := serve(t, jsonReply(reply))
			got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb")
			if !errors.Is(err, ErrPartialDiff) || got != nil {
				t.Fatalf("got=%+v err=%v, want ErrPartialDiff", got, err)
			}
		})
	}
	c, _ := serve(t, jsonReply(map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": "aaa"}, "files": []map[string]any{}}))
	if got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb"); err != nil || len(got) != 0 {
		t.Fatalf("an empty list: got=%+v err=%v, want no files and no error", got, err)
	}
}

func nFiles(n int) []map[string]any {
	files := make([]map[string]any, n)
	for i := range files {
		files[i] = map[string]any{"filename": "f" + strconv.Itoa(i) + ".go", "status": "modified"}
	}
	return files
}

// GitHub lists at most 3000 files of a pull request: that many may be cut short.
func TestPullFilesAtTheCapIsPartial(t *testing.T) {
	c, _ := serve(t, jsonReply(nFiles(3000)))
	if _, err := c.PullFiles(ctx, "acme", "widgets", 3); !errors.Is(err, ErrPartialDiff) {
		t.Fatalf("err = %v, want ErrPartialDiff", err)
	}
	c, _ = serve(t, jsonReply(nFiles(2999)))
	got, err := c.PullFiles(ctx, "acme", "widgets", 3)
	if err != nil || len(got) != 2999 {
		t.Fatalf("len=%d err=%v", len(got), err)
	}
}

// The compare API lists at most 300 files.
func TestCompareFilesAtTheCapIsPartial(t *testing.T) {
	c, _ := serve(t, jsonReply(map[string]any{"status": "ahead", "files": nFiles(300)}))
	if _, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb"); !errors.Is(err, ErrPartialDiff) {
		t.Fatalf("err = %v, want ErrPartialDiff", err)
	}
	c, _ = serve(t, jsonReply(map[string]any{"status": "ahead", "files": nFiles(299)}))
	got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb")
	if err != nil || len(got) != 299 {
		t.Fatalf("len=%d err=%v", len(got), err)
	}
}

// Later pages of a comparison list commits, not files: only page 1 is read.
func TestCompareFilesReadsOnlyTheFirstPage(t *testing.T) {
	var srvURL string
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Link", `<`+srvURL+`/repositories/99/compare/aaa...bbb?per_page=100&page=2>; rel="next"`)
		_, _ = io.WriteString(w, `{"status":"ahead","files":[{"filename":"a.go","status":"modified"}],"commits":[]}`)
	})
	srvURL = c.base
	got, err := c.CompareFiles(ctx, "acme", "widgets", "aaa", "bbb")
	if err != nil || len(got) != 1 || got[0].Path != "a.go" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if n := len(rec.all()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestCreateReviewComments(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 77}))
	id, err := c.CreateReviewComments(ctx, "acme", "widgets", 3, "abc1234def", "Findings.", []ReviewComment{
		{Path: "a.go", Line: 10, Body: "one"},
		{Path: "b.go", Line: 4, EndLine: 9, Body: "two"},
		{Path: "c.go", Line: 5, EndLine: 5, Body: "same line"},
	})
	if err != nil || id != 77 {
		t.Fatalf("CreateReviewComments = %d, %v", id, err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/pulls/3/reviews", "")
	jsonEq(t, got.Body, `{"commit_id":"abc1234def","event":"COMMENT","body":"Findings.","comments":[
		{"path":"a.go","body":"one","line":10,"side":"RIGHT"},
		{"path":"b.go","body":"two","line":9,"side":"RIGHT","start_line":4,"start_side":"RIGHT"},
		{"path":"c.go","body":"same line","line":5,"side":"RIGHT"}]}`)
}

func TestCreateReviewCommentsError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Unprocessable"}`, 422) })
	_, err := c.CreateReviewComments(ctx, "acme", "widgets", 3, "abc", "b", []ReviewComment{{Path: "a.go", Line: 1, Body: "x"}})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 422 {
		t.Fatalf("err = %v", err)
	}
}

// A retried POST whose first attempt landed would duplicate every thread, so
// the review is sent once whatever the reply.
func TestCreateReviewCommentsSentOnce(t *testing.T) {
	for _, status := range []int{502, 503, 429} {
		c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", status) })
		_, err := c.CreateReviewComments(ctx, "acme", "widgets", 3, "abc", "b", []ReviewComment{{Path: "a.go", Line: 1, Body: "x"}})
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != status {
			t.Fatalf("status %d: err = %v", status, err)
		}
		if n := len(rec.all()); n != 1 {
			t.Fatalf("status %d: requests = %d, want 1", status, n)
		}
	}
}

func TestCreateReviewCommentsConnectionErrorSentOnce(t *testing.T) {
	srv, rec := server(t, func(w http.ResponseWriter, r *http.Request) {
		// Drop the connection without a reply.
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
	})
	c := NewTokenClient(srv.URL, testToken, srv.Client())
	c.sleep = func(context.Context, time.Duration) error { return nil }
	_, err := c.CreateReviewComments(ctx, "acme", "widgets", 3, "abc", "b", []ReviewComment{{Path: "a.go", Line: 1, Body: "x"}})
	if n := len(rec.all()); err == nil || n != 1 {
		t.Fatalf("err = %v, requests = %d, want an error after 1 request", err, n)
	}
}

func TestReplyReviewComment(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 5}))
	if err := c.ReplyReviewComment(ctx, "acme", "widgets", 3, 123, "thanks"); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/pulls/3/comments/123/replies", "")
	jsonEq(t, got.Body, `{"body":"thanks"}`)
}

func TestReactToReviewComment(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 5}))
	if err := c.ReactToReviewComment(ctx, "acme", "widgets", 123, "+1"); err != nil {
		t.Fatal(err)
	}
	got := rec.get(0)
	expect(t, got, "POST", "/repos/acme/widgets/pulls/comments/123/reactions", "")
	jsonEq(t, got.Body, `{"content":"+1"}`)
}

func TestThreadResolutionRequired(t *testing.T) {
	rules := func(required bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/protection") {
				t.Errorf("classic protection read after the rules answered: %s", r.URL.Path)
			}
			jsonReply([]map[string]any{
				{"type": "deletion"},
				{"type": "pull_request", "parameters": map[string]any{"required_review_thread_resolution": required}},
			})(w, r)
		}
	}
	c, rec := serve(t, rules(true))
	got, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", "release/v1")
	if err != nil || !got {
		t.Fatalf("from rules = %v, %v", got, err)
	}
	expect(t, rec.get(0), "GET", "/repos/acme/widgets/rules/branches/release/v1", "per_page=100")
	if n := len(rec.all()); n != 1 {
		t.Errorf("requests = %d, want 1", n)
	}

	// Rules say no; the classic protection says yes.
	classic := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/rules/") {
				jsonReply([]map[string]any{{"type": "pull_request", "parameters": map[string]any{"required_review_thread_resolution": false}}})(w, r)
				return
			}
			h(w, r)
		}
	}
	c, rec = serve(t, classic(jsonReply(map[string]any{"required_conversation_resolution": map[string]any{"enabled": true}})))
	got, err = c.ThreadResolutionRequired(ctx, "acme", "widgets", "main")
	if err != nil || !got {
		t.Fatalf("from classic protection = %v, %v", got, err)
	}
	expect(t, rec.get(1), "GET", "/repos/acme/widgets/branches/main/protection", "")

	c, _ = serve(t, classic(jsonReply(map[string]any{"required_conversation_resolution": map[string]any{"enabled": false}})))
	if got, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", "main"); err != nil || got {
		t.Errorf("disabled = %v, %v", got, err)
	}
	c, _ = serve(t, classic(jsonReply(map[string]any{"required_status_checks": nil})))
	if got, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", "main"); err != nil || got {
		t.Errorf("absent = %v, %v", got, err)
	}

	// No protection (404) is not protected.
	c, _ = serve(t, classic(func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"Branch not protected"}`, 404) }))
	if got, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", "main"); err != nil || got {
		t.Errorf("404 = %v, %v", got, err)
	}

	// Anything else is an error.
	c, _ = serve(t, classic(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by integration"}`, 403)
	}))
	if _, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", "main"); !errors.Is(err, ErrForbidden) {
		t.Errorf("403 err = %v, want ErrForbidden", err)
	}
	if _, err := c.ThreadResolutionRequired(ctx, "acme", "widgets", ""); err == nil {
		t.Error("an empty branch was accepted")
	}
}

// underTerm is a context with a live term.
func underTerm() (context.Context, *lease.Term) {
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	return lease.With(context.Background(), term), term
}

// wantNotLeader checks that err says the term ended, and nothing of the request.
func wantNotLeader(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err = %v; want ErrNotLeader", err)
	}
	var ue *url.Error
	if errors.As(err, &ue) || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "://") {
		t.Fatalf("the error shows the request: %v", err)
	}
}

func TestAnEndedTermSendsNothing(t *testing.T) {
	c, rec := serve(t, jsonReply(map[string]any{"id": 5}))
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
	a, appRec, _ := testApp(t, jsonReply(map[string]any{"id": 5}))
	a.sleep = c.sleep
	tctx, term := underTerm()
	term.End()
	for name, send := range map[string]func() error{
		"read":    func() error { _, err := c.CurrentUser(tctx); return err },
		"write":   func() error { _, err := c.CreateIssueComment(tctx, "acme", "widgets", 3, "hi"); return err },
		"graphql": func() error { _, err := c.ReviewThreads(tctx, "acme", "widgets", 3); return err },
		"stream":  func() error { _, err := c.JobLogs(tctx, "acme", "widgets", 9); return err },
		"archive": func() error { _, err := c.Tarball(tctx, "acme", "widgets", "abc"); return err },
		// Cleanup that outlives its caller keeps the term.
		"uncancelled":        func() error { _, err := c.CurrentUser(context.WithoutCancel(tctx)); return err },
		"app":                func() error { _, err := a.Slug(tctx); return err },
		"installation token": func() error { _, err := a.Client(9).Repo(tctx, "acme", "widgets"); return err },
		"clone token":        func() error { _, _, err := a.CloneToken(tctx, 9, 1); return err },
	} {
		t.Run(name, func(t *testing.T) {
			err := send()
			wantNotLeader(t, err)
			// It says nothing about the installation, so nobody may forget it.
			if errors.Is(err, ErrInstallation) {
				t.Errorf("err = %v; want it not to be about the installation", err)
			}
		})
	}
	if n := len(rec.all()) + len(appRec.all()); n != 0 || slept != 0 {
		t.Fatalf("requests = %d, retry waits = %d; want none", n, slept)
	}
	// The same client still works for a caller with no term.
	if _, err := c.CurrentUser(ctx); err != nil || len(rec.all()) != 1 {
		t.Fatalf("with no term: err = %v, requests = %d", err, len(rec.all()))
	}
}

// The term ends in the wait before a retry: the retry is not sent.
func TestAnEndedTermIsNotRetried(t *testing.T) {
	tctx, term := underTerm()
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; term.End(); return nil }
	_, err := c.CurrentUser(tctx)
	wantNotLeader(t, err)
	if len(rec.all()) != 1 || slept != 1 {
		t.Fatalf("requests = %d, retry waits = %d; want 1 of each", len(rec.all()), slept)
	}
}

// The term can end during a wait of up to 30 s, and the wait must end with it.
func TestAnEndedTermStopsTheRetryWait(t *testing.T) {
	tctx, term := underTerm()
	time.AfterFunc(10*time.Millisecond, term.End)
	if err := sleepCtx(tctx, time.Hour); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err = %v; want ErrNotLeader", err)
	}
}

// The term ends while the body of an answer is read.
func TestAnEndedTermStopsTheRead(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		read   func(ctx context.Context, c *Client) error
	}{
		"answer":       {200, func(ctx context.Context, c *Client) error { _, err := c.CurrentUser(ctx); return err }},
		"error":        {500, func(ctx context.Context, c *Client) error { _, err := c.CurrentUser(ctx); return err }},
		"stream error": {403, func(ctx context.Context, c *Client) error { _, err := c.JobLogs(ctx, "acme", "widgets", 9); return err }},
		"artifact": {200, func(ctx context.Context, c *Client) error {
			_, err := c.RunArtifactFile(ctx, "acme", "widgets", 77, "report", "x.json")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			tctx, term := underTerm()
			release := make(chan struct{})
			c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/runs/77/artifacts") {
					jsonReply(map[string]any{"artifacts": []map[string]any{{"id": 4, "name": "report"}}})(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"id":`)
				w.(http.Flusher).Flush()
				time.AfterFunc(20*time.Millisecond, term.End)
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			t.Cleanup(func() { close(release) }) // before the server closes, which waits for the handler
			wantNotLeader(t, tc.read(tctx, c))
		})
	}
}

// endOnClose ends the term when the body of an answer is closed.
type endOnClose struct {
	base http.RoundTripper
	term *lease.Term
}

func (e endOnClose) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := e.base.RoundTrip(r)
	if err == nil {
		res.Body = closeBody{res.Body, e.term}
	}
	return res, err
}

type closeBody struct {
	io.ReadCloser
	term *lease.Term
}

func (b closeBody) Close() error {
	b.term.End()
	return b.ReadCloser.Close()
}

// The term ends right after a 503 was read: there is no wait for a retry that
// would be refused.
func TestAnEndedTermWaitsForNoRetry(t *testing.T) {
	tctx, term := underTerm()
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	c.hc.Transport = endOnClose{c.hc.Transport, term}
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
	_, err := c.CurrentUser(tctx)
	wantNotLeader(t, err)
	if len(rec.all()) != 1 || slept != 0 {
		t.Fatalf("requests = %d, retry waits = %d; want 1 and none", len(rec.all()), slept)
	}
}

// lateEnd ends the term when a request fails, or the read of its body does, and
// not before the timeout of the http.Client has passed: the client closes
// Cancel right after it noted that.
type lateEnd struct {
	base http.RoundTripper
	end  func()
}

func (l lateEnd) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := l.base.RoundTrip(r)
	if err != nil {
		<-r.Cancel
		l.end()
		return nil, err
	}
	res.Body = lateEndBody{res.Body, r.Cancel, l.end}
	return res, nil
}

type lateEndBody struct {
	io.ReadCloser
	timedOut <-chan struct{}
	end      func()
}

func (b lateEndBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		<-b.timedOut
		b.end()
	}
	return n, err
}

// The last try of a token mint fails when the client's timeout and the term are
// both over. That says nothing about the installation.
func TestAnEndedTermIsNoInstallationErrorAfterTheClientTimeout(t *testing.T) {
	var tries atomic.Int32
	release := make(chan struct{})
	a, _, _ := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) <= maxRetries {
			http.Error(w, "down", 503)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	tctx, term := underTerm()
	a.hc.Timeout = 200 * time.Millisecond
	a.hc.Transport = lateEnd{a.hc.Transport, term.End}
	_, _, err := a.CloneToken(tctx, 9, 1)
	wantNotLeader(t, err)
	if errors.Is(err, ErrInstallation) {
		t.Errorf("err = %v; want it not to be about the installation", err)
	}
}

func TestOpenPullsUpdatedSince(t *testing.T) {
	since := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	var srvURL string
	srv, rec := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"number":3,"updated_at":"2026-12-17T01:00:00Z"},{"number":4,"updated_at":"2026-12-16T23:00:00Z"},{"number":5,"updated_at":"2026-12-16T22:00:00Z"}]`))
			return
		}
		w.Header().Set("ETag", `W/"abc"`)
		w.Header().Set("Link", `<`+srvURL+`/repos/o/r/pulls?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"number":1,"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-17T05:00:00Z"},{"number":2,"updated_at":"2026-12-17T02:00:00Z"}]`))
	})
	srvURL = srv.URL
	c := NewTokenClient(srv.URL, testToken, srv.Client())
	c.sleep = func(context.Context, time.Duration) error { return nil }

	prs, etag, notModified, complete, err := c.OpenPullsUpdatedSince(context.Background(), "o", "r", since, `W/"old"`, 5)
	if err != nil || notModified || !complete || etag != `W/"abc"` {
		t.Fatalf("etag=%q notModified=%v complete=%v err=%v", etag, notModified, complete, err)
	}
	// 4 is older than since: it and everything after it is dropped.
	if len(prs) != 3 || prs[2].Number != 3 || prs[0].CreatedAt.IsZero() || prs[0].UpdatedAt.IsZero() {
		t.Fatalf("prs = %+v", prs)
	}
	first := rec.get(0)
	q, _ := url.ParseQuery(first.Query)
	if first.Path != "/repos/o/r/pulls" || q.Get("state") != "open" || q.Get("sort") != "updated" || q.Get("direction") != "desc" || q.Get("per_page") != "100" {
		t.Fatalf("first request = %s ?%s", first.Path, first.Query)
	}
	if got := first.Header.Get("If-None-Match"); got != `W/"old"` {
		t.Fatalf("If-None-Match = %q", got)
	}
	if got := rec.get(1).Header.Get("If-None-Match"); got != "" {
		t.Fatalf("page 2 If-None-Match = %q", got)
	}
}

func TestOpenPullsUpdatedSinceNotModified(t *testing.T) {
	c, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `W/"same"`)
		w.WriteHeader(http.StatusNotModified)
	})
	prs, etag, notModified, complete, err := c.OpenPullsUpdatedSince(context.Background(), "o", "r", time.Now(), `W/"same"`, 5)
	if err != nil || !notModified || len(prs) != 0 || etag != `W/"same"` || !complete {
		t.Fatalf("prs=%v etag=%q notModified=%v complete=%v err=%v", prs, etag, notModified, complete, err)
	}
	if n := len(rec.all()); n != 1 {
		t.Fatalf("requests = %d, want 1 (a 304 is not retried)", n)
	}
}

func TestOpenPullsUpdatedSinceMaxPages(t *testing.T) {
	var srvURL string
	srv, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Link", `<`+srvURL+`/repos/o/r/pulls?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"number":1,"updated_at":"2026-12-17T05:00:00Z"}]`))
	})
	srvURL = srv.URL
	c := NewTokenClient(srv.URL, testToken, srv.Client())
	prs, _, _, complete, err := c.OpenPullsUpdatedSince(context.Background(), "o", "r", time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), "", 1)
	if err != nil || complete || len(prs) != 1 {
		t.Fatalf("prs=%v complete=%v err=%v", prs, complete, err)
	}
}
