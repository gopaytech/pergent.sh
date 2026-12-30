package githubforge

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/github"
)

// None of these is a real secret.
const (
	repoID         = int64(900)
	installationID = int64(55)
	reviewBotID    = int64(4001)
	approveBotID   = int64(4002)
	reviewSlug     = "acme-review"
	approveSlug    = "acme-approve"
	installToken   = "ghs_installation-token-example"
	patToken       = "github_pat_approve-token-example"
)

var (
	_ forge.Forge        = (*Forge)(nil)
	_ forge.Approver     = (*Approver)(nil)
	_ forge.SourceReader = (*Forge)(nil)
)

var (
	keyOnce sync.Once
	keyPEM  string
)

// appKey is one RSA key for every test App (generating one is slow).
func appKey(t *testing.T) string {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	})
	return keyPEM
}

type request struct {
	Method, Path, Query, Body, Auth string
}

// fakeGitHub routes on "METHOD /escaped/path" and records every request. An
// unrouted request is 404. Every App's installation token request succeeds.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	reqs   []request
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, routes: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, request{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b), r.Header.Get("Authorization")})
		h := f.routes[r.Method+" "+r.URL.EscapedPath()]
		f.mu.Unlock()
		if h == nil && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") {
			h = reply(http.StatusCreated, map[string]any{"token": installToken, "expires_at": time.Now().Add(time.Hour)})
		}
		if h == nil {
			h = reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func reply(status int, v any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *fakeGitHub) handle(method, path string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = h
}

func (f *fakeGitHub) reply(method, path string, status int, v any) {
	f.handle(method, path, reply(status, v))
}

// requests returns the recorded requests for method and path, without the
// installation token requests.
func (f *fakeGitHub) requests(method, path string) []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []request
	for _, r := range f.reqs {
		if (method == "" || r.Method == method) && (path == "" || r.Path == path) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeGitHub) app(t *testing.T) *github.App {
	t.Helper()
	a, err := github.NewApp(f.srv.URL, 123, appKey(t), f.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// repos knows acme/widgets as repoID, installed as installationID.
func repos() ReposFunc {
	return func(_ context.Context, id int64) (Repo, error) {
		switch id {
		case repoID:
			return Repo{Owner: "acme", Name: "widgets", InstallationID: installationID}, nil
		case 901:
			return Repo{Owner: "acme", Name: "gadgets"}, nil // review App not installed
		}
		return Repo{}, ErrUnknownRepo
	}
}

func (f *fakeGitHub) forge(t *testing.T) *Forge {
	return NewForge(f.app(t), reviewBotID, reviewSlug, repos())
}

const prPath = "/repos/acme/widgets/pulls/3"

func sha(c byte) string { return strings.Repeat(string(c), 40) }

func pr(state string, merged, draft bool) map[string]any {
	return map[string]any{
		"number": 3, "state": state, "merged": merged, "draft": draft,
		"title": "Add login", "body": "Why it changes.", "html_url": "https://github.example.com/acme/widgets/pull/3",
		"user": map[string]any{"id": 5, "login": "alice"},
		"head": map[string]any{"ref": "feature", "sha": sha('a')},
		"base": map[string]any{"ref": "main", "sha": sha('5')},
	}
}

var ctx = context.Background()

func TestGetChangeOpen(t *testing.T) {
	f := newFake(t)
	f.reply("GET", prPath, 200, pr("open", false, true))
	f.reply("GET", "/repos/acme/widgets/compare/"+sha('5')+"..."+sha('a'), 200,
		map[string]any{"merge_base_commit": map[string]any{"sha": sha('b')}})

	got, err := f.forge(t).GetChange(ctx, repoID, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := forge.Change{Number: 3, State: forge.StateOpen, Draft: true, HeadSHA: sha('a'),
		TargetBranch: "main", BaseSHA: sha('b'), StartSHA: sha('5'),
		SourceBranch: "feature", Title: "Add login", Description: "Why it changes.", Author: "alice", AuthorID: 5,
		WebURL: "https://github.example.com/acme/widgets/pull/3"}
	if got != want {
		t.Fatalf("GetChange = %+v\nwant %+v", got, want)
	}
	if reqs := f.requests("GET", prPath); len(reqs) != 1 || reqs[0].Auth != "Bearer "+installToken {
		t.Errorf("pull request read = %+v; want one with the installation token", reqs)
	}
}

func TestDefaultBranch(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/widgets", 200, map[string]any{"id": repoID, "full_name": "acme/widgets", "default_branch": "trunk"})
	got, err := f.forge(t).DefaultBranch(ctx, repoID)
	if err != nil || got != "trunk" {
		t.Fatalf("DefaultBranch = %q, %v; want trunk", got, err)
	}
	if reqs := f.requests("GET", "/repos/acme/widgets"); len(reqs) != 1 || reqs[0].Auth != "Bearer "+installToken {
		t.Errorf("repository read = %+v; want one with the installation token", reqs)
	}
	if _, err := f.forge(t).DefaultBranch(ctx, 901); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("DefaultBranch without the review App = %v; want ErrNotInstalled", err)
	}
}

func TestGetChangeStates(t *testing.T) {
	for _, tc := range []struct {
		state  string
		merged bool
		want   forge.ChangeState
	}{
		{"closed", true, forge.StateMerged},
		{"closed", false, forge.StateClosed},
	} {
		f := newFake(t)
		f.reply("GET", prPath, 200, pr(tc.state, tc.merged, false))
		got, err := f.forge(t).GetChange(ctx, repoID, 3)
		if err != nil || got.State != tc.want {
			t.Errorf("state %q merged %v: GetChange = %+v, %v; want %s", tc.state, tc.merged, got, err, tc.want)
		}
		// A change that isn't open is never dispatched: no compare.
		if n := len(f.requests("GET", "")); n != 1 { // the installation token is a POST
			t.Errorf("state %q: %d GET requests, want the pull request only", tc.state, n)
		}
	}
}

// A compare GitHub can't answer (404: a head or base it doesn't have yet;
// 422: no common history) leaves the change not ready, not an error.
func TestGetChangeCompareUnavailableIsNotReady(t *testing.T) {
	for _, status := range []int{404, 422} {
		f := newFake(t)
		f.reply("GET", prPath, 200, pr("open", false, false))
		f.reply("GET", "/repos/acme/widgets/compare/"+sha('5')+"..."+sha('a'), status, map[string]string{"message": "nope"})
		got, err := f.forge(t).GetChange(ctx, repoID, 3)
		if err != nil {
			t.Fatalf("compare %d: error %v", status, err)
		}
		if got.BaseSHA != "" || got.HeadSHA != sha('a') || got.StartSHA != sha('5') {
			t.Errorf("compare %d: GetChange = %+v; want an empty BaseSHA", status, got)
		}
	}
}

func TestGetChangeCompareErrorIsError(t *testing.T) {
	f := newFake(t)
	f.reply("GET", prPath, 200, pr("open", false, false))
	f.reply("GET", "/repos/acme/widgets/compare/"+sha('5')+"..."+sha('a'), 403, map[string]string{"message": "forbidden"})
	if _, err := f.forge(t).GetChange(ctx, repoID, 3); err == nil {
		t.Fatal("GetChange with a refused compare = nil error")
	}
}

func TestGetChangeNotFound(t *testing.T) {
	f := newFake(t)
	_, err := f.forge(t).GetChange(ctx, repoID, 3)
	if !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("GetChange of a missing pull request = %v; want forge.ErrNotFound", err)
	}
}

// A repository the review App isn't installed on, or one pergent.sh doesn't
// know, can't be read; neither is "not found" (which would forget an
// approval).
func TestRepoLookupErrors(t *testing.T) {
	f := newFake(t)
	fg := f.forge(t)
	if _, err := fg.GetChange(ctx, 901, 3); !errors.Is(err, ErrNotInstalled) || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("not installed: %v", err)
	}
	if _, err := fg.GetChange(ctx, 999, 3); !errors.Is(err, ErrUnknownRepo) || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if n := len(f.requests("", "")); n != 0 {
		t.Errorf("%d requests made for repositories that can't be reached", n)
	}
}

func TestSetStatusCreatesCheckRun(t *testing.T) {
	for _, tc := range []struct {
		state forge.StatusState
		want  string
	}{
		{forge.StatusRunning, `{"name":"pergent","head_sha":"` + sha('a') + `","status":"in_progress","output":{"title":"pergent review running","summary":"See the pergent comment on this pull request."}}`},
		{forge.StatusSuccess, `{"name":"pergent","head_sha":"` + sha('a') + `","status":"completed","conclusion":"success","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`},
		{forge.StatusFailed, `{"name":"pergent","head_sha":"` + sha('a') + `","status":"completed","conclusion":"failure","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`},
		{forge.StatusNeutral, `{"name":"pergent","head_sha":"` + sha('a') + `","status":"completed","conclusion":"neutral","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`},
		{forge.StatusCanceled, `{"name":"pergent","head_sha":"` + sha('a') + `","status":"completed","conclusion":"cancelled","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`},
		{"weird", `{"name":"pergent","head_sha":"` + sha('a') + `","status":"completed","conclusion":"failure","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`},
	} {
		f := newFake(t)
		f.reply("POST", "/repos/acme/widgets/check-runs", 201, map[string]any{"id": 1})
		if err := f.forge(t).SetStatus(ctx, repoID, sha('a'), tc.state, "desc"); err != nil {
			t.Fatalf("%s: %v", tc.state, err)
		}
		reqs := f.requests("POST", "/repos/acme/widgets/check-runs")
		if len(reqs) != 1 {
			t.Fatalf("%s: %d check runs", tc.state, len(reqs))
		}
		jsonEq(t, reqs[0].Body, tc.want)
	}
}

// SetStatusRef creates the Check Run when it has no ref and returns its ID,
// and updates that one after.
func TestSetStatusRefUpdates(t *testing.T) {
	f := newFake(t)
	f.reply("POST", "/repos/acme/widgets/check-runs", 201, map[string]any{"id": 41})
	f.reply("PATCH", "/repos/acme/widgets/check-runs/41", 200, map[string]any{"id": 41})
	fg := f.forge(t)
	var su forge.StatusUpdater = fg
	ref, err := su.SetStatusRef(ctx, repoID, sha('a'), 0, forge.StatusRunning, "")
	if err != nil || ref != 41 {
		t.Fatalf("SetStatusRef(0) = %d, %v; want 41", ref, err)
	}
	ref, err = su.SetStatusRef(ctx, repoID, sha('a'), 41, forge.StatusFailed, "desc")
	if err != nil || ref != 41 {
		t.Fatalf("SetStatusRef(41) = %d, %v; want 41", ref, err)
	}
	if n := len(f.requests("POST", "/repos/acme/widgets/check-runs")); n != 1 {
		t.Errorf("%d check runs created, want 1", n)
	}
	patches := f.requests("PATCH", "/repos/acme/widgets/check-runs/41")
	if len(patches) != 1 {
		t.Fatalf("%d updates, want 1", len(patches))
	}
	jsonEq(t, patches[0].Body, `{"status":"completed","conclusion":"failure","output":{"title":"desc","summary":"See the pergent comment on this pull request."}}`)
}

// A Check Run that is gone (deleted with its suite, or made by another App)
// is created again, and the new ID returned.
func TestSetStatusRefRecreatesOn404(t *testing.T) {
	f := newFake(t)
	f.reply("PATCH", "/repos/acme/widgets/check-runs/41", 404, map[string]any{"message": "Not Found"})
	f.reply("POST", "/repos/acme/widgets/check-runs", 201, map[string]any{"id": 42})
	ref, err := f.forge(t).SetStatusRef(ctx, repoID, sha('a'), 41, forge.StatusRunning, "retrying on backup model (2 of 3)")
	if err != nil || ref != 42 {
		t.Fatalf("SetStatusRef = %d, %v; want a new one, 42", ref, err)
	}
	posts := f.requests("POST", "/repos/acme/widgets/check-runs")
	if len(posts) != 1 {
		t.Fatalf("%d check runs created, want 1", len(posts))
	}
	// A running status with a description of its own shows it.
	jsonEq(t, posts[0].Body, `{"name":"pergent","head_sha":"`+sha('a')+`","status":"in_progress","output":{"title":"retrying on backup model (2 of 3)","summary":"See the pergent comment on this pull request."}}`)
}

func TestFindCommentOnlyTheReviewBots(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/widgets/issues/3/comments", 200, []map[string]any{
		{"id": 1, "body": "<!-- pergent --> fake", "user": map[string]any{"id": 77}},
		{"id": 2, "body": "unrelated", "user": map[string]any{"id": reviewBotID}},
		{"id": 3, "body": "x <!-- pergent --> y", "user": map[string]any{"id": reviewBotID}},
	})
	id, ok, err := f.forge(t).FindComment(ctx, repoID, 3, "<!-- pergent -->")
	if err != nil || !ok || id != 3 {
		t.Fatalf("FindComment = %d, %v, %v; want 3, true", id, ok, err)
	}
	id, ok, err = f.forge(t).FindComment(ctx, repoID, 3, "<!-- other -->")
	if err != nil || ok || id != 0 {
		t.Fatalf("FindComment(missing) = %d, %v, %v", id, ok, err)
	}
}

func TestCreateAndUpdateComment(t *testing.T) {
	f := newFake(t)
	f.reply("POST", "/repos/acme/widgets/issues/3/comments", 201, map[string]any{"id": 31})
	f.reply("PATCH", "/repos/acme/widgets/issues/comments/31", 200, map[string]any{"id": 31})
	fg := f.forge(t)
	id, err := fg.CreateComment(ctx, repoID, 3, "hello")
	if err != nil || id != 31 {
		t.Fatalf("CreateComment = %d, %v", id, err)
	}
	if err := fg.UpdateComment(ctx, repoID, 3, 31, "again"); err != nil {
		t.Fatal(err)
	}
	jsonEq(t, f.requests("PATCH", "/repos/acme/widgets/issues/comments/31")[0].Body, `{"body":"again"}`)
	if err := fg.UpdateComment(ctx, repoID, 3, 32, "gone"); !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("UpdateComment(deleted) = %v; want forge.ErrNotFound", err)
	}
}

func TestCommentBody(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/widgets/issues/comments/31", 200, map[string]any{"id": 31, "body": "hello"})
	fg := f.forge(t)
	if got, err := fg.CommentBody(ctx, repoID, 3, 31); err != nil || got != "hello" {
		t.Fatalf("CommentBody = %q, %v", got, err)
	}
	if _, err := fg.CommentBody(ctx, repoID, 3, 32); !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("CommentBody(deleted) = %v; want forge.ErrNotFound", err)
	}
}

func TestGetFileAndListTree(t *testing.T) {
	f := newFake(t)
	f.handle("GET", "/repos/acme/widgets/contents/.pergent/instructions.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "be kind\n")
	})
	f.reply("GET", "/repos/acme/widgets/contents/.pergent/skills", 200, []map[string]any{
		{"name": "a.md", "path": ".pergent/skills/a.md", "type": "file"},
		{"name": "b", "path": ".pergent/skills/b", "type": "dir"},
	})
	fg := f.forge(t)
	b, ok, err := fg.GetFile(ctx, repoID, ".pergent/instructions.md", sha('5'))
	if err != nil || !ok || string(b) != "be kind\n" {
		t.Fatalf("GetFile = %q, %v, %v", b, ok, err)
	}
	if r := f.requests("GET", "/repos/acme/widgets/contents/.pergent/instructions.md"); r[0].Query != "ref="+sha('5') {
		t.Errorf("GetFile query = %q", r[0].Query)
	}
	// A directory is not a file.
	if b, ok, err := fg.GetFile(ctx, repoID, ".pergent/skills", sha('5')); b != nil || ok || err != nil {
		t.Errorf("GetFile(directory) = %q, %v, %v", b, ok, err)
	}
	if b, ok, err := fg.GetFile(ctx, repoID, "missing.md", sha('5')); b != nil || ok || err != nil {
		t.Errorf("GetFile(missing) = %q, %v, %v", b, ok, err)
	}
	entries, err := fg.ListTree(ctx, repoID, ".pergent/skills", sha('5'))
	want := []forge.TreeEntry{{Name: "a.md", Path: ".pergent/skills/a.md", Type: "blob"}, {Name: "b", Path: ".pergent/skills/b", Type: "tree"}}
	if err != nil || !reflect.DeepEqual(entries, want) {
		t.Fatalf("ListTree = %+v, %v", entries, err)
	}
}

func TestChangeRef(t *testing.T) {
	if got := (&Forge{}).ChangeRef(42); got != "refs/pull/42/head" {
		t.Fatalf("ChangeRef = %q", got)
	}
}

// ---------------------------------------------------------------------------
// Approvers

// approvers returns the App approver and the token approver against f, both
// with the approve bot approveBotID.
func approvers(t *testing.T, f *fakeGitHub) map[string]*Approver {
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66})
	return map[string]*Approver{
		"app":   NewAppApprover(f.app(t), approveBotID, approveSlug, repos()),
		"token": NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil),
	}
}

func TestApprove(t *testing.T) {
	for name := range approvers(t, newFake(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath, 200, pr("open", false, false))
			f.reply("POST", prPath+"/reviews", 200, map[string]any{"id": 5})
			if err := a.Approve(ctx, repoID, 3, sha('a')); err != nil {
				t.Fatal(err)
			}
			reqs := f.requests("POST", prPath+"/reviews")
			if len(reqs) != 1 {
				t.Fatalf("%d reviews posted", len(reqs))
			}
			jsonEq(t, reqs[0].Body, `{"event":"APPROVE","commit_id":"`+sha('a')+`"}`)
			wantAuth := "Bearer " + installToken
			if name == "token" {
				wantAuth = "Bearer " + patToken
			}
			if reqs[0].Auth != wantAuth {
				t.Errorf("approved with %q", reqs[0].Auth)
			}
		})
	}
}

// GitHub takes a second approval of the same commit, so a publish that was cut
// short after its approval must find that one instead of adding another.
func TestApproveOncePerCommit(t *testing.T) {
	for _, tc := range []struct {
		name string
		list []map[string]any // nil: the reviews can't be read
		want int
	}{
		{"already approves this head", reviews(review(1, approveBotID, "APPROVED", sha('a'))), 0},
		{"approved, then commented", reviews(review(1, approveBotID, "APPROVED", sha('a')), review(2, approveBotID, "COMMENTED", sha('a'))), 0},
		{"its approval was dismissed", reviews(review(1, approveBotID, "DISMISSED", sha('a'))), 1},
		{"approved another head", reviews(review(1, approveBotID, "APPROVED", sha('9'))), 1},
		{"someone else approved", reviews(review(1, 77, "APPROVED", sha('a'))), 1},
		{"the reviews can't be read", nil, 1},
	} {
		for name := range approvers(t, newFake(t)) {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				f := newFake(t)
				a := approvers(t, f)[name]
				f.reply("GET", prPath, 200, pr("open", false, false))
				f.reply("POST", prPath+"/reviews", 200, map[string]any{"id": 5})
				if tc.list != nil {
					f.reply("GET", prPath+"/reviews", 200, tc.list)
				} else {
					f.reply("GET", prPath+"/reviews", 403, map[string]any{"message": "Forbidden"})
				}
				if err := a.Approve(ctx, repoID, 3, sha('a')); err != nil {
					t.Fatal(err)
				}
				if n := len(f.requests("POST", prPath+"/reviews")); n != tc.want {
					t.Errorf("%d reviews posted, want %d", n, tc.want)
				}
			})
		}
	}
}

func TestApproveHeadMoved(t *testing.T) {
	for name := range approvers(t, newFake(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath, 200, pr("open", false, false)) // head is sha('a')
			err := a.Approve(ctx, repoID, 3, sha('c'))
			if !errors.Is(err, forge.ErrHeadMoved) {
				t.Fatalf("Approve of an old head = %v; want forge.ErrHeadMoved", err)
			}
			if n := len(f.requests("POST", prPath+"/reviews")); n != 0 {
				t.Errorf("%d reviews posted for a moved head", n)
			}
		})
	}
}

// A push that lands while the bot's reviews are read is still seen: the head is
// the last thing read before the approval.
func TestApproveHeadMovesWhileReviewsAreRead(t *testing.T) {
	for name := range approvers(t, newFake(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath, 200, pr("open", false, false)) // head is sha('a')
			f.reply("POST", prPath+"/reviews", 200, map[string]any{"id": 5})
			f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, r *http.Request) {
				moved := pr("open", false, false)
				moved["head"].(map[string]any)["sha"] = sha('c')
				f.reply("GET", prPath, 200, moved)
				reply(200, reviews())(w, r)
			})
			if err := a.Approve(ctx, repoID, 3, sha('a')); !errors.Is(err, forge.ErrHeadMoved) {
				t.Fatalf("Approve = %v; want forge.ErrHeadMoved", err)
			}
			if n := len(f.requests("POST", prPath+"/reviews")); n != 0 {
				t.Errorf("%d reviews posted for a moved head", n)
			}
		})
	}
}

func reviews(list ...map[string]any) []map[string]any { return list }

func review(id int64, user int64, state, commit string) map[string]any {
	return map[string]any{"id": id, "user": map[string]any{"id": user}, "state": state, "commit_id": commit}
}

func TestHasApproved(t *testing.T) {
	for _, tc := range []struct {
		name string
		list []map[string]any
		want bool
	}{
		{"latest approves this head", reviews(review(1, approveBotID, "DISMISSED", sha('9')), review(2, 77, "CHANGES_REQUESTED", sha('a')), review(3, approveBotID, "APPROVED", sha('a'))), true},
		{"approved another head", reviews(review(1, approveBotID, "APPROVED", sha('9'))), false},
		{"latest is dismissed", reviews(review(1, approveBotID, "APPROVED", sha('a')), review(2, approveBotID, "DISMISSED", sha('a'))), false},
		{"someone else approved", reviews(review(1, 77, "APPROVED", sha('a'))), false},
		{"none", reviews(), false},
	} {
		for name := range approvers(t, newFake(t)) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath+"/reviews", 200, tc.list)
			got, err := a.HasApproved(ctx, repoID, 3, sha('a'))
			if err != nil || got != tc.want {
				t.Errorf("%s/%s: HasApproved = %v, %v; want %v", tc.name, name, got, err, tc.want)
			}
		}
	}
}

func TestUnapproveDismissesTheBotsApprovals(t *testing.T) {
	for name := range approvers(t, newFake(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath+"/reviews", 200, reviews(
				review(1, approveBotID, "APPROVED", sha('9')),
				review(2, approveBotID, "DISMISSED", sha('8')),
				review(3, 77, "APPROVED", sha('a')),
				review(4, approveBotID, "APPROVED", sha('a')),
				review(5, approveBotID, "APPROVED", sha('a')),
			))
			f.reply("PUT", prPath+"/reviews/1/dismissals", 200, map[string]any{"id": 1})
			f.handle("PUT", prPath+"/reviews/4/dismissals", func(w http.ResponseWriter, r *http.Request) {
				// Already dismissed meanwhile: the next listing says so.
				f.reply("GET", prPath+"/reviews", 200, reviews(
					review(1, approveBotID, "DISMISSED", sha('9')),
					review(3, 77, "APPROVED", sha('a')),
					review(4, approveBotID, "DISMISSED", sha('a')),
				))
				reply(422, map[string]any{"message": "already dismissed"})(w, r)
			})
			// review 5: no route, 404 (gone meanwhile)
			if err := a.Unapprove(ctx, repoID, 3); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range f.requests("PUT", "") {
				got = append(got, r.Path)
				jsonEq(t, r.Body, `{"event":"DISMISS","message":"pergent: the reviewed commit or target changed"}`)
			}
			want := []string{prPath + "/reviews/1/dismissals", prPath + "/reviews/4/dismissals", prPath + "/reviews/5/dismissals"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("dismissed %v, want %v", got, want)
			}
		})
	}
}

// GitHub refuses a dismissal with 422 also when branch protection doesn't let
// the approve side dismiss: the approval is still there, which is an error
// (the record is kept and the dismissal retried).
func TestUnapprove422StillApprovedIsError(t *testing.T) {
	for name := range approvers(t, newFake(t)) {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath+"/reviews", 200, reviews(review(4, approveBotID, "APPROVED", sha('a'))))
			f.reply("PUT", prPath+"/reviews/4/dismissals", 422, map[string]any{"message": "not allowed to dismiss"})
			if err := a.Unapprove(ctx, repoID, 3); err == nil {
				t.Fatal("Unapprove with a refused dismissal of a standing approval = nil error")
			}
			if n := len(f.requests("GET", prPath+"/reviews")); n != 2 {
				t.Errorf("reviews listed %d times, want 2 (again after the 422)", n)
			}
		})
	}
}

func TestUnapproveErrorIsReturned(t *testing.T) {
	f := newFake(t)
	a := approvers(t, f)["app"]
	f.reply("GET", prPath+"/reviews", 200, reviews(review(1, approveBotID, "APPROVED", sha('9'))))
	f.reply("PUT", prPath+"/reviews/1/dismissals", 403, map[string]any{"message": "no"})
	if err := a.Unapprove(ctx, repoID, 3); err == nil {
		t.Fatal("Unapprove with a refused dismissal = nil error")
	}
}

// The approve App reaches a repository through its own installation, looked
// up once per repository.
func TestAppApproverInstallationCached(t *testing.T) {
	f := newFake(t)
	a := approvers(t, f)["app"]
	f.reply("GET", prPath+"/reviews", 200, reviews())
	for range 3 {
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.requests("GET", "/repos/acme/widgets/installation")); n != 1 {
		t.Errorf("installation looked up %d times, want 1", n)
	}
	if n := len(f.requests("POST", "/app/installations/66/access_tokens")); n != 1 {
		t.Errorf("approve installation token minted %d times, want 1", n)
	}
}

func TestCanReach(t *testing.T) {
	f := newFake(t)
	as := approvers(t, f)
	f.reply("GET", "/repos/acme/widgets", 200, map[string]any{"id": repoID})
	for name, a := range as {
		ok, err := a.CanReach(ctx, "acme", "widgets")
		if err != nil || !ok {
			t.Errorf("%s: CanReach(installed) = %v, %v", name, ok, err)
		}
		ok, err = a.CanReach(ctx, "acme", "gadgets") // 404 for both
		if err != nil || ok {
			t.Errorf("%s: CanReach(not installed) = %v, %v; want false, nil", name, ok, err)
		}
	}
	f.reply("GET", "/repos/acme/broken/installation", 401, map[string]any{"message": "Bad credentials"})
	if _, err := as["app"].CanReach(ctx, "acme", "broken"); err == nil {
		t.Error("CanReach on a GitHub error = nil error")
	}
}

// An App approver whose installation lacks Pull requests: write can't
// approve, so it can't reach the repository for this purpose; with the
// permission it can. A token approver is not affected.
func TestAppCanReachNeedsPullRequestsWrite(t *testing.T) {
	f := newFake(t)
	as := approvers(t, f)
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66, "permissions": map[string]string{"pull_requests": "read", "metadata": "read"}})
	if ok, err := as["app"].CanReach(ctx, "acme", "widgets"); err != nil || ok {
		t.Fatalf("CanReach(read-only installation) = %v, %v; want false, nil", ok, err)
	}
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66, "permissions": map[string]string{"pull_requests": "write", "metadata": "read"}})
	if ok, err := as["app"].CanReach(ctx, "acme", "widgets"); err != nil || !ok {
		t.Fatalf("CanReach(write installation) = %v, %v; want true, nil", ok, err)
	}
}

// CanReach asks GitHub every time, so reconcile sees the approve App being
// uninstalled, and drops the remembered installation with it.
func TestAppCanReachSeesUninstall(t *testing.T) {
	f := newFake(t)
	a := approvers(t, f)["app"]
	f.reply("GET", prPath+"/reviews", 200, reviews())
	if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil { // remembers installation 66
		t.Fatal(err)
	}
	if ok, err := a.CanReach(ctx, "acme", "widgets"); err != nil || !ok {
		t.Fatalf("CanReach(installed) = %v, %v", ok, err)
	}
	f.reply("GET", "/repos/acme/widgets/installation", 404, map[string]any{"message": "Not Found"})
	if ok, err := a.CanReach(ctx, "acme", "widgets"); err != nil || ok {
		t.Fatalf("CanReach(uninstalled) = %v, %v; want false, nil", ok, err)
	}
	if n := len(f.requests("GET", "/repos/acme/widgets/installation")); n != 3 {
		t.Errorf("installation looked up %d times, want 3 (each CanReach asks)", n)
	}
	// The remembered installation is gone: the next call looks it up again
	// and finds none.
	if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err == nil {
		t.Error("HasApproved after the uninstall = nil error")
	}
	if n := len(f.requests("GET", "/repos/acme/widgets/installation")); n != 4 {
		t.Errorf("installation looked up %d times, want 4", n)
	}
	// Reinstalled under another id: CanReach remembers the new one.
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 67})
	if ok, err := a.CanReach(ctx, "acme", "widgets"); err != nil || !ok {
		t.Fatalf("CanReach(reinstalled) = %v, %v", ok, err)
	}
	if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
		t.Fatal(err)
	}
	if n := len(f.requests("POST", "/app/installations/67/access_tokens")); n != 1 {
		t.Errorf("new installation's token minted %d times, want 1", n)
	}
}

// Only a 404 means the token can't reach the repository; a final 403 (a rate
// limit GitHub kept answering, say) is an error, so reconcile keeps what it
// stored.
func TestTokenCanReach403IsError(t *testing.T) {
	f := newFake(t)
	a := approvers(t, f)["token"]
	f.reply("GET", "/repos/acme/widgets", 403, map[string]any{"message": "Resource not accessible"})
	if ok, err := a.CanReach(ctx, "acme", "widgets"); err == nil {
		t.Fatalf("CanReach on 403 = %v, nil; want an error", ok)
	}
}

// A cached approve installation whose token can no longer be minted (the App
// was uninstalled): the call fails and the installation is looked up again
// next time.
func TestAppApproverForgetsInstallationOnMintFailure(t *testing.T) {
	f := newFake(t)
	a := approvers(t, f)["app"]
	f.reply("GET", prPath+"/reviews", 200, reviews())
	f.reply("POST", "/app/installations/66/access_tokens", 404, map[string]any{"message": "Not Found"})
	if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err == nil {
		t.Fatal("HasApproved with an unmintable token = nil error")
	}
	_, _ = a.HasApproved(ctx, repoID, 3, sha('a'))
	if n := len(f.requests("GET", "/repos/acme/widgets/installation")); n != 2 {
		t.Errorf("installation looked up %d times, want 2 (forgotten after the failed mint)", n)
	}
}

// The review installation's token can't be minted (404: the App was
// uninstalled or reinstalled under another id): that is an error, never
// "not found", or the sweep would forget a live approval and a missing token
// would read as a missing file.
func TestForgeMintFailureIsNotNotFound(t *testing.T) {
	f := newFake(t)
	f.reply("POST", "/app/installations/55/access_tokens", 404, map[string]any{"message": "Not Found"})
	fg := f.forge(t)
	if _, err := fg.GetChange(ctx, repoID, 3); err == nil || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("GetChange = %v; want an error that isn't forge.ErrNotFound", err)
	}
	if b, ok, err := fg.GetFile(ctx, repoID, ".pergent/instructions.md", sha('5')); err == nil || ok || b != nil {
		t.Errorf("GetFile = %q, %v, %v; want an error, not a missing file", b, ok, err)
	}
	if entries, err := fg.ListTree(ctx, repoID, ".pergent/skills", sha('5')); err == nil {
		t.Errorf("ListTree = %v, nil; want an error, not a missing directory", entries)
	}
	if err := fg.UpdateComment(ctx, repoID, 3, 31, "x"); err == nil || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("UpdateComment = %v; want an error that isn't forge.ErrNotFound", err)
	}
}

// The token approver warns when GitHub says its token expires within 14
// days, at most once an hour, and never logs the token.
func TestTokenApproverExpiryWarning(t *testing.T) {
	f := newFake(t)
	var expiry string
	f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("GitHub-Authentication-Token-Expiration", expiry)
		reply(200, reviews())(w, nil)
	})
	var logs bytes.Buffer
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	a := NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(),
		slog.New(slog.NewTextHandler(&logs, nil)))
	a.now = func() time.Time { return now }

	call := func() {
		t.Helper()
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Fatal(err)
		}
	}
	expiry = now.Add(30 * 24 * time.Hour).Format("2006-01-02 15:04:05 MST")
	call()
	if logs.Len() != 0 {
		t.Fatalf("warned 30 days ahead: %s", logs.String())
	}
	expiry = now.Add(10 * 24 * time.Hour).Format("2006-01-02 15:04:05 MST")
	call()
	call()
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("%d warnings, want 1: %s", n, logs.String())
	}
	now = now.Add(61 * time.Minute)
	call()
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Fatalf("%d warnings after an hour, want 2: %s", n, logs.String())
	}
	if strings.Contains(logs.String(), patToken) {
		t.Fatal("the token was logged")
	}
}

// The token approver tells its watcher what GitHub says about the expiry:
// on the first sighting, and whenever the token turns soon-to-expire, stops
// being so, or its date moves while it is; not on every call.
func TestTokenApproverExpiryNotify(t *testing.T) {
	f := newFake(t)
	var expiry string
	f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("GitHub-Authentication-Token-Expiration", expiry)
		reply(200, reviews())(w, nil)
	})
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	a := NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil)
	a.now = func() time.Time { return now }
	type note struct {
		exp  time.Time
		soon bool
	}
	var notes []note
	a.OnTokenExpiry(func(exp time.Time, soon bool) error { notes = append(notes, note{exp, soon}); return nil })

	call := func(in time.Duration) time.Time {
		t.Helper()
		exp := now.Add(in)
		expiry = exp.Format("2006-01-02 15:04:05 MST")
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Fatal(err)
		}
		return exp
	}
	day := 24 * time.Hour

	call(30 * day)
	call(30 * day)
	if len(notes) != 1 || notes[0].soon {
		t.Fatalf("notes after two calls 30 days ahead = %+v; want one, not soon", notes)
	}
	call(31 * day) // still not soon: nothing new to say
	if len(notes) != 1 {
		t.Fatalf("notes = %+v after the date moved while not soon", notes)
	}
	exp := call(10 * day)
	call(10 * day)
	if len(notes) != 2 || !notes[1].soon || !notes[1].exp.Equal(exp) {
		t.Fatalf("notes = %+v; want a soon note for %s", notes, exp)
	}
	exp = call(9 * day) // the date moved while soon
	if len(notes) != 3 || !notes[2].soon || !notes[2].exp.Equal(exp) {
		t.Fatalf("notes = %+v; want a soon note for %s", notes, exp)
	}
	call(60 * day) // rotated
	if len(notes) != 4 || notes[3].soon {
		t.Fatalf("notes = %+v; want a not-soon note last", notes)
	}
}

// A failed write is not remembered as told: the next call tells it again.
func TestTokenApproverExpiryNotifyRetriesAfterFailure(t *testing.T) {
	f := newFake(t)
	f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("GitHub-Authentication-Token-Expiration", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04:05 MST"))
		reply(200, reviews())(w, nil)
	})
	a := NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil)
	var calls int
	a.OnTokenExpiry(func(time.Time, bool) error {
		calls++
		if calls == 1 {
			return errors.New("store down")
		}
		return nil
	})
	for range 3 {
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("callback ran %d times; want 2 (the failed one, one retry, then settled)", calls)
	}
}

// Calls that overlap are serialised, and the state told last is the last
// one observed.
func TestTokenApproverExpiryNotifySerialised(t *testing.T) {
	f := newFake(t)
	var (
		mu     sync.Mutex
		expiry string
	)
	f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		w.Header().Set("GitHub-Authentication-Token-Expiration", expiry)
		mu.Unlock()
		reply(200, reviews())(w, nil)
	})
	setExpiry := func(d time.Duration) {
		mu.Lock()
		expiry = time.Now().Add(d).Format("2006-01-02 15:04:05 MST")
		mu.Unlock()
	}
	a := NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil)
	var (
		nmu      sync.Mutex
		notes    []bool
		inFlight int
		overlap  bool
	)
	entered, gate := make(chan struct{}), make(chan struct{})
	a.OnTokenExpiry(func(_ time.Time, soon bool) error {
		nmu.Lock()
		inFlight++
		overlap = overlap || inFlight > 1
		first := len(notes) == 0
		nmu.Unlock()
		if first {
			close(entered)
			<-gate
		}
		nmu.Lock()
		notes = append(notes, soon)
		inFlight--
		nmu.Unlock()
		return nil
	})
	call := func() {
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	setExpiry(30 * 24 * time.Hour)
	wg.Add(1)
	go func() { defer wg.Done(); call() }()
	<-entered
	setExpiry(48 * time.Hour)
	wg.Add(1)
	go func() { defer wg.Done(); call() }()
	time.Sleep(200 * time.Millisecond)
	close(gate)
	wg.Wait()

	nmu.Lock()
	defer nmu.Unlock()
	if overlap || len(notes) != 2 || notes[0] || !notes[1] {
		t.Fatalf("notes = %v, overlap = %v; want [false true] one at a time", notes, overlap)
	}
}

// A token that never reports an expiry tells its watcher once, after a call
// that succeeded; a failed call says nothing.
func TestTokenApproverNoExpiryHeader(t *testing.T) {
	f := newFake(t)
	fail := true
	f.handle("GET", prPath+"/reviews", func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		reply(200, reviews())(w, r)
	})
	a := NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil)
	var notes []bool
	a.OnTokenExpiry(func(exp time.Time, soon bool) error {
		if !exp.IsZero() {
			t.Errorf("expiry %s for a token without one", exp)
		}
		notes = append(notes, soon)
		return nil
	})
	if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err == nil {
		t.Fatal("want the 403 to be an error")
	}
	if len(notes) != 0 {
		t.Fatalf("notes after a failed call = %v", notes)
	}
	fail = false
	for range 2 {
		if _, err := a.HasApproved(ctx, repoID, 3, sha('a')); err != nil {
			t.Fatal(err)
		}
	}
	if len(notes) != 1 || notes[0] {
		t.Fatalf("notes = %v; want one, not soon", notes)
	}
}

func jsonEq(t *testing.T, body, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(body), &g); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("body = %s\nwant %s", body, want)
	}
}

// The review App reaches the repositories of every installation.
func TestReachableRepos(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/app/installations", 200, []map[string]any{{"id": 55}, {"id": 56}})
	f.reply("GET", "/installation/repositories", 200, map[string]any{"total_count": 2,
		"repositories": []map[string]any{{"full_name": "acme/widgets"}, {"full_name": "acme/payments"}}})

	got, truncated, err := f.forge(t).ReachableRepos(ctx, "", 10)
	if err != nil || truncated {
		t.Fatalf("truncated=%v err=%v", truncated, err)
	}
	if strings.Join(got, ",") != "acme/widgets,acme/payments,acme/widgets,acme/payments" {
		t.Errorf("repos = %v (the same from each installation of the fake)", got)
	}
	if n := len(f.requests("GET", "/installation/repositories")); n != 2 {
		t.Errorf("listed %d installations, want 2", n)
	}

	got, truncated, err = f.forge(t).ReachableRepos(ctx, "", 1)
	if err != nil || !truncated || len(got) != 1 {
		t.Errorf("limit 1: got=%v truncated=%v err=%v", got, truncated, err)
	}
	got, _, err = f.forge(t).ReachableRepos(ctx, "PAY", 10)
	if err != nil || strings.Join(got, ",") != "acme/payments,acme/payments" {
		t.Errorf("search: got=%v err=%v", got, err)
	}
}

// The review App reaches a repository when it has an installation there.
func TestForgeCanReach(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 55})
	f.reply("GET", "/repos/acme/broken/installation", 422, map[string]any{"message": "boom"})
	fg := f.forge(t)
	if ok, err := fg.CanReach(ctx, "acme/widgets"); !ok || err != nil {
		t.Errorf("acme/widgets = %v, %v", ok, err)
	}
	if ok, err := fg.CanReach(ctx, "acme/gadgets"); ok || err != nil {
		t.Errorf("acme/gadgets (not installed) = %v, %v", ok, err)
	}
	if ok, err := fg.CanReach(ctx, "acme"); ok || err != nil {
		t.Errorf("a malformed name = %v, %v", ok, err)
	}
	if _, err := fg.CanReach(ctx, "acme/broken"); err == nil {
		t.Errorf("a failed lookup is no error")
	}
}

func TestBotAndMention(t *testing.T) {
	f := newFake(t)
	fg := f.forge(t)
	if got := fg.Bot(); got != (forge.Identity{ID: reviewBotID, Username: reviewSlug + "[bot]"}) {
		t.Errorf("Bot = %+v", got)
	}
	if got := fg.Mention(); got != reviewSlug {
		t.Errorf("Mention = %q, want the App's slug", got)
	}
	for name, a := range map[string]*Approver{
		"app":   NewAppApprover(f.app(t), approveBotID, approveSlug, repos()),
		"token": NewTokenApprover(github.NewTokenClient(f.srv.URL, patToken, f.srv.Client()), approveBotID, approveSlug+"[bot]", repos(), nil),
	} {
		if got := a.Bot(); got != (forge.Identity{ID: approveBotID, Username: approveSlug + "[bot]"}) {
			t.Errorf("%s Approver.Bot = %+v", name, got)
		}
	}
	if n := len(f.requests("", "")); n != 0 {
		t.Errorf("made %d requests, want 0 (the slug is cached)", n)
	}
}

func TestReact(t *testing.T) {
	for r, want := range map[forge.Reaction]string{
		forge.ReactSeen: "eyes", forge.ReactDone: "+1", forge.ReactRefused: "-1",
	} {
		t.Run(want, func(t *testing.T) {
			f := newFake(t)
			f.reply("POST", "/repos/acme/widgets/issues/comments/31/reactions", 201, map[string]any{"id": 1})
			if err := f.forge(t).React(ctx, repoID, 3, 31, r); err != nil {
				t.Fatal(err)
			}
			reqs := f.requests("POST", "/repos/acme/widgets/issues/comments/31/reactions")
			if len(reqs) != 1 || reqs[0].Body != `{"content":"`+want+`"}` || reqs[0].Auth != "Bearer "+installToken {
				t.Errorf("requests = %+v, want content %q by the installation", reqs, want)
			}
		})
	}

	f := newFake(t)
	if err := f.forge(t).React(ctx, repoID, 3, 31, forge.Reaction("party")); err == nil {
		t.Error("React with an unknown reaction = nil")
	}
	if n := len(f.requests("", "")); n != 0 {
		t.Errorf("an unknown reaction sent %d requests", n)
	}

	if err := newFake(t).forge(t).React(ctx, repoID, 3, 31, forge.ReactSeen); !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("React on a deleted comment = %v, want forge.ErrNotFound", err)
	}
	if err := f.forge(t).React(ctx, 901, 3, 31, forge.ReactSeen); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("React where the App isn't installed = %v, want ErrNotInstalled", err)
	}
}

// A reply is a new comment with the text as given: no marker is added.
func TestReply(t *testing.T) {
	f := newFake(t)
	f.reply("POST", "/repos/acme/widgets/issues/3/comments", 201, map[string]any{"id": 32})
	if err := f.forge(t).Reply(ctx, repoID, 3, "nothing failed"); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests("POST", "/repos/acme/widgets/issues/3/comments")
	if len(reqs) != 1 || reqs[0].Body != `{"body":"nothing failed"}` {
		t.Errorf("requests = %+v", reqs)
	}
}

// customRole is a permission reply for a role pergent.sh doesn't know, with
// the user's permission flags and, optionally, the legacy permission.
func customRole(flags map[string]any, legacy ...string) map[string]any {
	p := "write"
	if len(legacy) > 0 {
		p = legacy[0]
	}
	return map[string]any{"permission": p, "role_name": "release-manager",
		"user": map[string]any{"login": "dev", "permissions": flags}}
}

// GitHub's webhook says whether a commenter is a bot; the forge never asks.
func TestIsBotNeverAsks(t *testing.T) {
	f := newFake(t)
	if bot, err := f.forge(t).IsBot(context.Background(), 12); err != nil || bot {
		t.Errorf("IsBot = %v, %v; want false, nil", bot, err)
	}
	if n := len(f.requests("", "")); n != 0 {
		t.Errorf("%d requests", n)
	}
}

func TestAccessLevel(t *testing.T) {
	const path = "/repos/acme/widgets/collaborators/dev/permission"
	for _, tc := range []struct {
		name string
		body map[string]any
		want forge.Access
	}{
		{"read", map[string]any{"permission": "read", "role_name": "read"}, forge.AccessRead},
		{"triage", map[string]any{"permission": "read", "role_name": "triage"}, forge.AccessRead},
		{"write", map[string]any{"permission": "write", "role_name": "write"}, forge.AccessWrite},
		// The legacy permission field reports maintain as write: the role
		// is what tells.
		{"maintain", map[string]any{"permission": "write", "role_name": "maintain"}, forge.AccessMaintain},
		{"admin", map[string]any{"permission": "admin", "role_name": "admin"}, forge.AccessMaintain},
		{"none", map[string]any{"permission": "none", "role_name": "none"}, forge.AccessNone},
		{"no role", map[string]any{"permission": "write"}, forge.AccessWrite},
		{"triage without role", map[string]any{"permission": "read"}, forge.AccessRead},
		{"custom role", map[string]any{"permission": "write", "role_name": "release-manager"}, forge.AccessWrite},
		{"custom role below write", map[string]any{"permission": "read", "role_name": "auditor"}, forge.AccessRead},
		{"unknown", map[string]any{"permission": "superuser"}, forge.AccessNone},
		// A custom role is read off what the user can do.
		{"custom role with admin", customRole(map[string]any{"admin": true, "maintain": true, "push": true}), forge.AccessMaintain},
		{"custom role with maintain", customRole(map[string]any{"maintain": true, "push": true}), forge.AccessMaintain},
		{"custom role with push", customRole(map[string]any{"push": true, "triage": true}), forge.AccessWrite},
		{"custom role with neither", customRole(map[string]any{"triage": true, "pull": true}), forge.AccessRead},
		// What the role can do wins over the legacy field.
		{"custom role, legacy admin, push flag only", customRole(map[string]any{"push": true}, "admin"), forge.AccessWrite},
		// GitHub sent no flags at all: the legacy permission decides.
		{"custom role without flags, legacy admin", map[string]any{"permission": "admin", "role_name": "release-manager"}, forge.AccessMaintain},
		{"custom role without flags, legacy write", map[string]any{"permission": "write", "role_name": "release-manager"}, forge.AccessWrite},
		{"custom role without flags, legacy read", map[string]any{"permission": "read", "role_name": "release-manager"}, forge.AccessRead},
		// Flags that are all false are flags: nothing more than read.
		{"custom role with every flag false", customRole(map[string]any{}, "admin"), forge.AccessRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.reply("GET", path, 200, tc.body)
			got, err := f.forge(t).AccessLevel(ctx, repoID, "dev", 0)
			if err != nil || got != tc.want {
				t.Fatalf("AccessLevel = %v, %v; want %v", got, err, tc.want)
			}
			if n := len(f.requests("GET", path)); n != 1 {
				t.Errorf("permission requests = %d", n)
			}
		})
	}

	// A user GitHub doesn't know: 404.
	if got, err := newFake(t).forge(t).AccessLevel(ctx, repoID, "ghost", 0); err != nil || got != forge.AccessNone {
		t.Errorf("unknown user = %v, %v; want AccessNone, nil", got, err)
	}

	// No login: nothing is asked.
	f := newFake(t)
	if got, err := f.forge(t).AccessLevel(ctx, repoID, "", 5); err != nil || got != forge.AccessNone {
		t.Errorf("no login = %v, %v; want AccessNone, nil", got, err)
	}
	if n := len(f.requests("", "")); n != 0 {
		t.Errorf("no login sent %d requests", n)
	}

	// A failure is an error, never a level.
	f = newFake(t)
	f.reply("GET", path, 403, map[string]any{"message": "Forbidden"})
	if got, err := f.forge(t).AccessLevel(ctx, repoID, "dev", 0); err == nil || got != forge.AccessNone {
		t.Errorf("403 = %v, %v; want AccessNone and an error", got, err)
	}
}

// forgeWithoutRepos is a Forge that has stored no repository: the source reader must
// not need one.
func (f *fakeGitHub) forgeWithoutRepos(t *testing.T) *Forge {
	return NewForge(f.app(t), reviewBotID, reviewSlug, ReposFunc(func(context.Context, int64) (Repo, error) {
		return Repo{}, ErrUnknownRepo
	}))
}

// A repository by owner/name, with no stored repository: the review App's
// installation on it reads the files at the commit.
func TestGitHubSourceReader(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/skills/installation", 200, map[string]any{"id": installationID})
	f.reply("GET", "/repos/acme/skills/commits/release%2Fv1", 200, map[string]any{"sha": sha('7')})
	f.reply("GET", "/repos/acme/skills/contents/skills", 200, []map[string]any{
		{"name": "a.md", "path": "skills/a.md", "type": "file"},
	})
	f.handle("GET", "/repos/acme/skills/contents/skills/a.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "# a")
	})
	g := f.forgeWithoutRepos(t)

	got, err := g.ResolveRef(ctx, "acme/skills", "release/v1")
	if err != nil || got != sha('7') {
		t.Fatalf("ResolveRef = %q, %v", got, err)
	}
	entries, err := g.ListTreeAt(ctx, "acme/skills", "skills", sha('7'))
	if want := []forge.TreeEntry{{Name: "a.md", Path: "skills/a.md", Type: "blob"}}; err != nil || !reflect.DeepEqual(entries, want) {
		t.Fatalf("ListTreeAt = %+v, %v", entries, err)
	}
	b, ok, err := g.GetFileAt(ctx, "acme/skills", "skills/a.md", sha('7'))
	if err != nil || !ok || string(b) != "# a" {
		t.Fatalf("GetFileAt = %q, %v, %v", b, ok, err)
	}
	for _, r := range f.requests("GET", "/repos/acme/skills/contents/skills/a.md") {
		if r.Query != "ref="+sha('7') {
			t.Errorf("file read at %q; want the commit", r.Query)
		}
		if r.Auth != "Bearer "+installToken {
			t.Errorf("file read with %q; want the installation's token", r.Auth)
		}
	}

	// Same not-found semantics as the Source methods.
	if e, err := g.ListTreeAt(ctx, "acme/skills", "nope", sha('7')); err != nil || len(e) != 0 {
		t.Errorf("ListTreeAt of a missing folder = %+v, %v; want empty, nil", e, err)
	}
	if b, ok, err := g.GetFileAt(ctx, "acme/skills", "nope.md", sha('7')); err != nil || ok || b != nil {
		t.Errorf("GetFileAt of a missing file = %q, %v, %v; want nil, false, nil", b, ok, err)
	}
	// A directory is not a file.
	if b, ok, err := g.GetFileAt(ctx, "acme/skills", "skills", sha('7')); err != nil || ok || b != nil {
		t.Errorf("GetFileAt of a directory = %q, %v, %v; want nil, false, nil", b, ok, err)
	}
}

// A repository the review App is not installed on (or one that doesn't
// exist: GitHub says the same), a ref GitHub can't resolve (422), and a
// malformed project are forge.ErrSourceNotFound, from all three methods.
func TestGitHubSourceReaderNotInstalled(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/skills/installation", 200, map[string]any{"id": installationID})
	f.reply("GET", "/repos/acme/skills/commits/no-such-ref", 422, map[string]string{"message": "No commit found for SHA: no-such-ref"})
	g := f.forgeWithoutRepos(t)

	for _, project := range []string{"acme/private", "acme", "", "acme/skills/extra", "/skills"} {
		if _, err := g.ResolveRef(ctx, project, "main"); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("ResolveRef(%q) = %v; want ErrSourceNotFound", project, err)
		}
		if _, err := g.ListTreeAt(ctx, project, "skills", sha('7')); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("ListTreeAt(%q) = %v; want ErrSourceNotFound", project, err)
		}
		if _, _, err := g.GetFileAt(ctx, project, "a.md", sha('7')); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("GetFileAt(%q) = %v; want ErrSourceNotFound", project, err)
		}
	}
	if _, err := g.ResolveRef(ctx, "acme/skills", "no-such-ref"); !errors.Is(err, forge.ErrSourceNotFound) {
		t.Errorf("ResolveRef of an unknown ref = %v; want ErrSourceNotFound", err)
	}
}

// A file bigger than a review can carry is never read whole into memory.
func TestGitHubSourceReaderFileTooLarge(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/skills/installation", 200, map[string]any{"id": installationID})
	f.handle("GET", "/repos/acme/skills/contents/big.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", forge.MaxSourceFile+1))
	})
	f.handle("GET", "/repos/acme/skills/contents/ok.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", forge.MaxSourceFile))
	})
	g := f.forgeWithoutRepos(t)
	if _, ok, err := g.GetFileAt(ctx, "acme/skills", "big.md", sha('7')); ok || !errors.Is(err, forge.ErrFileTooLarge) {
		t.Errorf("GetFileAt of a big file = %v, %v; want ErrFileTooLarge", ok, err)
	}
	if b, ok, err := g.GetFileAt(ctx, "acme/skills", "ok.md", sha('7')); err != nil || !ok || len(b) != forge.MaxSourceFile {
		t.Errorf("GetFileAt at the limit = %d, %v, %v", len(b), ok, err)
	}
}

// An installation without Contents read (GitHub answers 403, not a rate
// limit) is forge.ErrSourceNotFound too, so the admin is never shown a raw
// platform error.
func TestGitHubSourceReaderForbidden(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/skills/installation", 200, map[string]any{"id": installationID})
	forbidden := map[string]string{"message": "Resource not accessible by integration"}
	f.reply("GET", "/repos/acme/skills/commits/main", 403, forbidden)
	f.reply("GET", "/repos/acme/skills/contents/skills", 403, forbidden)
	f.reply("GET", "/repos/acme/skills/contents/a.md", 403, forbidden)
	f.reply("GET", "/repos/acme/secret/installation", 403, forbidden)
	g := f.forgeWithoutRepos(t)

	if _, err := g.ResolveRef(ctx, "acme/skills", "main"); !errors.Is(err, forge.ErrSourceNotFound) {
		t.Errorf("ResolveRef = %v; want ErrSourceNotFound", err)
	}
	if _, err := g.ListTreeAt(ctx, "acme/skills", "skills", sha('7')); !errors.Is(err, forge.ErrSourceNotFound) {
		t.Errorf("ListTreeAt = %v; want ErrSourceNotFound", err)
	}
	if _, _, err := g.GetFileAt(ctx, "acme/skills", "a.md", sha('7')); !errors.Is(err, forge.ErrSourceNotFound) {
		t.Errorf("GetFileAt = %v; want ErrSourceNotFound", err)
	}
	if _, err := g.ResolveRef(ctx, "acme/secret", "main"); !errors.Is(err, forge.ErrSourceNotFound) {
		t.Errorf("ResolveRef with a forbidden installation lookup = %v; want ErrSourceNotFound", err)
	}
}

// The review App's COMMENT review carries its inline threads; with
// approve_with_review_app it would hide the App's own approval.
func TestHasApprovedIgnoresCommentReview(t *testing.T) {
	for _, tc := range []struct {
		name string
		list []map[string]any
		want bool
	}{
		{"approved, then commented", reviews(review(1, approveBotID, "APPROVED", sha('a')), review(2, approveBotID, "COMMENTED", sha('a'))), true},
		{"only commented", reviews(review(1, approveBotID, "COMMENTED", sha('a'))), false},
		{"dismissed, then commented", reviews(review(1, approveBotID, "APPROVED", sha('a')), review(2, approveBotID, "DISMISSED", sha('a')), review(3, approveBotID, "COMMENTED", sha('a'))), false},
	} {
		for name := range approvers(t, newFake(t)) {
			f := newFake(t)
			a := approvers(t, f)[name]
			f.reply("GET", prPath+"/reviews", 200, tc.list)
			got, err := a.HasApproved(ctx, repoID, 3, sha('a'))
			if err != nil || got != tc.want {
				t.Errorf("%s/%s: HasApproved = %v, %v; want %v", tc.name, name, got, err, tc.want)
			}
		}
	}
}

// GitHub says in the pull request whether a bot opened it, so a change needs
// no further call to tell.
func TestGetChangeAuthorIsBot(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		want bool
	}{{"Bot", true}, {"User", false}, {"", false}} {
		f := newFake(t)
		body := pr("closed", true, false)
		body["user"] = map[string]any{"id": 9, "login": "dependabot[bot]", "type": tc.typ}
		f.reply("GET", prPath, 200, body)

		got, err := f.forge(t).GetChange(ctx, repoID, 3)
		if err != nil || got.AuthorIsBot != tc.want {
			t.Errorf("type %q: AuthorIsBot = %v, %v; want %v", tc.typ, got.AuthorIsBot, err, tc.want)
		}
		if n := len(f.requests("GET", "")); n != 1 {
			t.Errorf("type %q: %d GET requests; want only the pull request", tc.typ, n)
		}
	}
}

// internal is told from private, which GitHub's private flag alone can't do.
// A repository the App can't read, and one whose visibility GitHub leaves out
// or contradicts, is an error and never public.
func TestGitHubVisibility(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"open", "inside", "closed", "unsaid", "unsaid-open", "odd", "mismatch-open", "mismatch-closed", "hidden", "broken"} {
		f.reply("GET", "/repos/acme/"+name+"/installation", 200, map[string]any{"id": installationID})
	}
	f.reply("GET", "/repos/acme/open", 200, map[string]any{"private": false, "visibility": "public"})
	f.reply("GET", "/repos/acme/inside", 200, map[string]any{"private": true, "visibility": "internal"})
	f.reply("GET", "/repos/acme/closed", 200, map[string]any{"private": true, "visibility": "private"})
	// No visibility field, however the private flag reads.
	f.reply("GET", "/repos/acme/unsaid", 200, map[string]any{"private": true})
	f.reply("GET", "/repos/acme/unsaid-open", 200, map[string]any{"private": false})
	f.reply("GET", "/repos/acme/odd", 200, map[string]any{"private": false, "visibility": "secret"})
	f.reply("GET", "/repos/acme/mismatch-open", 200, map[string]any{"private": true, "visibility": "public"})
	f.reply("GET", "/repos/acme/mismatch-closed", 200, map[string]any{"private": false, "visibility": "private"})
	f.reply("GET", "/repos/acme/hidden", 404, map[string]string{"message": "Not Found"})
	f.reply("GET", "/repos/acme/broken", 500, map[string]string{"message": "boom"})
	// acme/other has no installation route: the App isn't installed there.
	g := f.forgeWithoutRepos(t)

	for repo, want := range map[string]forge.Visibility{
		"acme/open":   forge.VisPublic,
		"acme/inside": forge.VisInternal,
		"acme/closed": forge.VisPrivate,
	} {
		got, err := g.Visibility(ctx, repo)
		if err != nil || got != want {
			t.Errorf("Visibility(%s) = %q, %v; want %q", repo, got, err, want)
		}
	}
	for _, repo := range []string{"acme/unsaid", "acme/unsaid-open", "acme/odd", "acme/mismatch-open", "acme/mismatch-closed", "acme/hidden", "acme/broken", "acme/other", "acme", "", "acme/a/b"} {
		got, err := g.Visibility(ctx, repo)
		if err == nil || got != "" {
			t.Errorf("Visibility(%q) = %q, %v; want an error and no visibility", repo, got, err)
		}
	}
	// A repository the App can't read says so.
	for _, repo := range []string{"acme/hidden", "acme/other", "acme"} {
		if _, err := g.Visibility(ctx, repo); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("Visibility(%q) = %v; want ErrSourceNotFound", repo, err)
		}
	}
	// It is read with the installation's token.
	for _, r := range f.requests("GET", "/repos/acme/inside") {
		if r.Auth != "Bearer "+installToken {
			t.Errorf("repository read with %q; want the installation's token", r.Auth)
		}
	}
}

// A linked repository's ID and installation come from GitHub, not from a
// stored row (a repository nobody switched on has none).
func TestLinkTarget(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"api", "noid", "hidden", "broken"} {
		f.reply("GET", "/repos/acme/"+name+"/installation", 200, map[string]any{"id": installationID})
	}
	f.reply("GET", "/repos/acme/api", 200, map[string]any{"id": 4242, "private": false, "visibility": "public"})
	f.reply("GET", "/repos/acme/noid", 200, map[string]any{"private": false, "visibility": "public"})
	f.reply("GET", "/repos/acme/hidden", 404, map[string]string{"message": "Not Found"})
	f.reply("GET", "/repos/acme/broken", 500, map[string]string{"message": "boom"})
	g := f.forgeWithoutRepos(t)

	got, err := g.LinkTarget(ctx, "acme/api")
	if err != nil || got != (Target{RepoID: 4242, InstallationID: installationID}) {
		t.Fatalf("LinkTarget(acme/api) = %+v, %v", got, err)
	}
	for _, repo := range []string{"acme/noid", "acme/hidden", "acme/broken", "acme/other", "acme", "acme/a/b"} {
		if got, err := g.LinkTarget(ctx, repo); err == nil || got != (Target{}) {
			t.Errorf("LinkTarget(%q) = %+v, %v; want an error", repo, got, err)
		}
	}
	for _, repo := range []string{"acme/hidden", "acme/other", "acme"} {
		if _, err := g.LinkTarget(ctx, repo); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("LinkTarget(%q) = %v; want ErrSourceNotFound", repo, err)
		}
	}
}

// LinkInfo is Visibility and the installation in one lookup and one read, with
// Visibility's rules: nothing that GitHub left out or contradicts is public.
func TestLinkInfo(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"open", "closed", "unsaid", "mismatch", "hidden", "broken"} {
		f.reply("GET", "/repos/acme/"+name+"/installation", 200, map[string]any{"id": installationID})
	}
	f.reply("GET", "/repos/acme/open", 200, map[string]any{"private": false, "visibility": "public"})
	f.reply("GET", "/repos/acme/closed", 200, map[string]any{"private": true, "visibility": "private"})
	f.reply("GET", "/repos/acme/unsaid", 200, map[string]any{"private": false})
	f.reply("GET", "/repos/acme/mismatch", 200, map[string]any{"private": true, "visibility": "public"})
	f.reply("GET", "/repos/acme/hidden", 404, map[string]string{"message": "Not Found"})
	f.reply("GET", "/repos/acme/broken", 500, map[string]string{"message": "boom"})
	g := f.forgeWithoutRepos(t)

	for repo, want := range map[string]forge.Visibility{"acme/open": forge.VisPublic, "acme/closed": forge.VisPrivate} {
		v, id, err := g.LinkInfo(ctx, repo)
		if err != nil || v != want || id != installationID {
			t.Errorf("LinkInfo(%s) = %q, %d, %v; want %q, %d", repo, v, id, err, want, installationID)
		}
	}
	for _, repo := range []string{"acme/unsaid", "acme/mismatch", "acme/hidden", "acme/broken", "acme/other", "acme", "", "acme/a/b"} {
		if v, id, err := g.LinkInfo(ctx, repo); err == nil || v != "" || id != 0 {
			t.Errorf("LinkInfo(%q) = %q, %d, %v; want an error and nothing else", repo, v, id, err)
		}
	}
	for _, repo := range []string{"acme/hidden", "acme/other", "acme"} {
		if _, _, err := g.LinkInfo(ctx, repo); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("LinkInfo(%q) = %v; want ErrSourceNotFound", repo, err)
		}
	}
	// One lookup of the installation and one read of the repository each.
	if n := len(f.requests("GET", "/repos/acme/open/installation")); n != 1 {
		t.Errorf("%d installation lookups for acme/open; want 1", n)
	}
	if n := len(f.requests("GET", "/repos/acme/open")); n != 1 {
		t.Errorf("%d reads of acme/open; want 1", n)
	}
}

// Pending is a queued Check Run: not finished, so a required check stays unmet.
func TestSetStatusPending(t *testing.T) {
	f := newFake(t)
	f.reply("POST", "/repos/acme/widgets/check-runs", 201, map[string]any{"id": 1})
	if err := f.forge(t).SetStatus(ctx, repoID, sha('a'), forge.StatusPending, "Waiting"); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests("POST", "/repos/acme/widgets/check-runs")
	if len(reqs) != 1 {
		t.Fatalf("%d check runs", len(reqs))
	}
	jsonEq(t, reqs[0].Body, `{"name":"pergent","head_sha":"`+sha('a')+`","status":"queued","output":{"title":"Waiting","summary":"See the pergent comment on this pull request."}}`)
}

// A login is looked up as it is, bot logins included.
func TestUserByName(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66})
	f.reply("GET", "/users/dependabot%5Bbot%5D", 200, map[string]any{"id": 49699333, "login": "dependabot[bot]", "type": "Bot"})
	u, err := f.forge(t).UserByName(ctx, "acme/widgets", "dependabot[bot]")
	if err != nil || u != (forge.User{ID: 49699333, Username: "dependabot[bot]"}) {
		t.Fatalf("UserByName = %+v, %v", u, err)
	}
	f = newFake(t)
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66})
	f.reply("GET", "/users/ghost", 404, map[string]any{"message": "Not Found"})
	if _, err := f.forge(t).UserByName(ctx, "acme/widgets", "ghost"); !errors.Is(err, forge.ErrNotFound) {
		t.Errorf("404: err = %v, want ErrNotFound", err)
	}
	f = newFake(t)
	f.reply("GET", "/repos/acme/widgets/installation", 200, map[string]any{"id": 66})
	f.reply("GET", "/users/alice", 500, map[string]any{"message": "boom"})
	if _, err := f.forge(t).UserByName(ctx, "acme/widgets", "alice"); err == nil || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("500: err = %v, want an error that isn't ErrNotFound", err)
	}
}

// Archive reads owner/name with the review App's installation on it; a
// repository the App is not installed on, or a commit GitHub doesn't have,
// is forge.ErrSourceNotFound.
func TestGitHubArchiveReader(t *testing.T) {
	f := newFake(t)
	f.reply("GET", "/repos/acme/skills/installation", 200, map[string]any{"id": installationID})
	f.handle("GET", "/repos/acme/skills/tarball/"+sha('7'), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tar-gz-bytes")
	})
	g := f.forgeWithoutRepos(t)

	rc, err := g.Archive(ctx, "acme/skills", sha('7'))
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "tar-gz-bytes" {
		t.Errorf("archive = %q", b)
	}
	if r := f.requests("GET", "/repos/acme/skills/tarball/"+sha('7')); len(r) != 1 || r[0].Auth != "Bearer "+installToken {
		t.Errorf("tarball requests = %+v; want one with the installation token", r)
	}
	for _, c := range []struct{ project, commit string }{{"acme/private", sha('7')}, {"acme/skills", sha('8')}, {"acme", sha('7')}} {
		if _, err := g.Archive(ctx, c.project, c.commit); !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("Archive(%q, %q) = %v; want ErrSourceNotFound", c.project, c.commit, err)
		}
	}
}
