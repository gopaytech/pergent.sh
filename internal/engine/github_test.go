package engine

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge/githubforge"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The GitHub instance the GitHub tests add next to the GitLab one. None of
// these is a real secret.
const (
	ghInstance            = "gh"
	ghRepoID              = int64(900)
	ghRepoPath            = "acme/gadgets"
	ghCloneURL            = "https://github.com/acme/gadgets.git"
	ghReviewApp           = int64(1)
	ghApproveApp          = int64(2)
	ghInstallation        = int64(55)
	ghApproveInstallation = int64(66)
	ghReviewBot           = int64(4001)
	ghApproveBot          = int64(4002)

	ghReviewToken  = "ghs_review-installation-token-example"
	ghApproveToken = "ghs_approve-installation-token-example"
	ghCloneToken   = "ghs_clone-token-example"
)

var (
	ghKeyOnce sync.Once
	ghKeyPEM  string
)

// ghPEM is one App private key for every test (generating one is slow).
func ghPEM() string {
	ghKeyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		ghKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	})
	return ghKeyPEM
}

// githubRequest is one request the fake GitHub received. App is the App ID
// of a request made with an App JWT, else 0; Token is the bearer token of
// any other.
type githubRequest struct {
	Method, Path string
	App          int64
	Token        string
	Body         []byte
}

func (r githubRequest) JSON(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("request %s %s body %q: %v", r.Method, r.Path, r.Body, err)
	}
	return m
}

// fakeGitHub is an httptest GitHub. It mints installation tokens (a clone
// token when the request is scoped to repositories), answers each App's
// installation lookups from installs, and routes everything else on method
// and escaped path; an unrouted request is 404. Use 4xx codes other than 404
// and 429 for errors: 5xx and 429 make the client retry with real sleeps.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	routes   map[string]http.HandlerFunc
	installs map[int64]map[string]int64 // app → "owner/name" → installation
	requests []githubRequest
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, routes: map[string]http.HandlerFunc{}, installs: map[int64]map[string]int64{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// jwtApp is the iss of a JWT bearer token, or 0.
func jwtApp(auth string) int64 {
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		return 0
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var c struct {
		ISS string `json:"iss"`
	}
	if json.Unmarshal(b, &c) != nil {
		return 0
	}
	id, _ := strconv.ParseInt(c.ISS, 10, 64)
	return id
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	auth := r.Header.Get("Authorization")
	req := githubRequest{Method: r.Method, Path: r.URL.EscapedPath(), App: jwtApp(auth), Body: body}
	if req.App == 0 {
		req.Token = strings.TrimPrefix(auth, "Bearer ")
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	h := f.routes[r.Method+" "+req.Path]
	installs := f.installs[req.App]
	f.mu.Unlock()

	r.Body = io.NopCloser(bytes.NewReader(body))
	switch {
	case h != nil:
		h(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(req.Path, "/app/installations/") && req.App != 0:
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(req.Path, "/app/installations/"), "/access_tokens"), 10, 64)
		tok := map[int64]string{ghInstallation: ghReviewToken, ghApproveInstallation: ghApproveToken}[id]
		out := map[string]any{"token": tok, "expires_at": time.Now().Add(time.Hour).UTC()}
		if bytes.Contains(body, []byte("repository_ids")) {
			out["token"], out["permissions"] = ghCloneToken, map[string]string{"contents": "read", "metadata": "read"}
		}
		writeJSON(w, http.StatusCreated, out)
	case r.Method == http.MethodGet && strings.HasPrefix(req.Path, "/repos/") && strings.HasSuffix(req.Path, "/installation") && req.App != 0:
		repo := strings.TrimSuffix(strings.TrimPrefix(req.Path, "/repos/"), "/installation")
		if id, ok := installs[repo]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"id": id})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Install makes app's installation lookup of owner/name answer id.
func (f *fakeGitHub) Install(app int64, repo string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installs[app] == nil {
		f.installs[app] = map[string]int64{}
	}
	f.installs[app][repo] = id
}

// Uninstall removes app's installation on owner/name.
func (f *fakeGitHub) Uninstall(app int64, repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.installs[app], repo)
}

func (f *fakeGitHub) Handle(method, path string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = h
}

func (f *fakeGitHub) Reply(method, path string, status int, v any) {
	f.Handle(method, path, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, status, v) })
}

// Requests returns the recorded requests for method and path; "" matches any.
func (f *fakeGitHub) Requests(method, path string) []githubRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []githubRequest
	for _, r := range f.requests {
		if (method == "" || r.Method == method) && (path == "" || r.Path == path) {
			out = append(out, r)
		}
	}
	return out
}

// Reset forgets the recorded requests (routes and installations stay).
func (f *fakeGitHub) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// Writes are the requests that change something on GitHub, minting tokens
// aside.
func (f *fakeGitHub) Writes() []githubRequest {
	var out []githubRequest
	for _, r := range f.Requests("", "") {
		if r.Method != http.MethodGet && !strings.HasSuffix(r.Path, "/access_tokens") {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeGitHub) app(t *testing.T, id int64) *github.App {
	t.Helper()
	a, err := github.NewApp(f.srv.URL, id, ghPEM(), f.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

const ghRepoAPI = "/repos/" + ghRepoPath

func ghPRPath(n int64) string { return ghRepoAPI + "/pulls/" + strconv.FormatInt(n, 10) }

// ghPR is an open pull request at head against main, whose recorded base is
// sha('5').
func ghPR(n int64, head string) map[string]any {
	return map[string]any{
		"number": n, "state": "open", "merged": false, "draft": false,
		"head": map[string]any{"ref": "feature", "sha": head},
		"base": map[string]any{"ref": "main", "sha": sha('5')},
	}
}

// ServePR serves pull request n and a merge base of sha('b') for it.
func (f *fakeGitHub) ServePR(n int64, pr map[string]any) {
	f.Reply(http.MethodGet, ghPRPath(n), http.StatusOK, pr)
	head := pr["head"].(map[string]any)["sha"].(string)
	f.Reply(http.MethodGet, ghRepoAPI+"/compare/"+sha('5')+"..."+head, http.StatusOK,
		map[string]any{"merge_base_commit": map[string]any{"sha": sha('b')}})
}

// addGitHub adds GitHub instance gh with repository acme/gadgets to env: the
// review App installed as ghInstallation and, when approveInstalled, the
// approve App as ghApproveInstallation. The repository is stored as
// reconcile would, with approve_available = approveInstalled.
func addGitHub(t *testing.T, env *testEnv, approveInstalled bool) *fakeGitHub {
	t.Helper()
	f := newFakeGitHub(t)
	f.Install(ghReviewApp, ghRepoPath, ghInstallation)
	if approveInstalled {
		f.Install(ghApproveApp, ghRepoPath, ghApproveInstallation)
	}
	cfg := env.Engine.Config
	cfg.GitHub = append(cfg.GitHub, config.GitHubInstance{
		Name: ghInstance, APIURL: f.srv.URL,
		ReviewApp:        config.App{AppID: ghReviewApp, PrivateKeyEnv: "GITHUB_REVIEW_KEY"},
		ApproveApp:       &config.App{AppID: ghApproveApp, PrivateKeyEnv: "GITHUB_APPROVE_KEY"},
		WebhookSecretEnv: "GITHUB_WEBHOOK_SECRET",
		// Every author is trusted unless a test turns it on.
		TrustedAuthorsOnly: config.TrustOff,
	})
	cfg.Repositories = append(cfg.Repositories, config.Repository{
		GitHub: ghInstance, Project: ghRepoPath, FailureStatus: config.FailureStatusFailed, BlockingStatus: config.BlockingStatusFailed,
	})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config with GitHub is invalid: %v", err)
	}
	repos := GitHubRepos(env.Store, ghInstance)
	review := f.app(t, ghReviewApp)
	approver := githubforge.NewAppApprover(f.app(t, ghApproveApp), ghApproveBot, "pergent-approve", repos)
	env.Engine.Platforms.Set(ghInstance, Platform{
		Kind:     config.PlatformGitHub,
		Forge:    githubforge.NewForge(review, ghReviewBot, "pergent-review", repos),
		Approver: approver,
		GitHub:   &GitHub{App: review, Approve: approver},
	})
	env.SeedGitHub(func(p *store.Project) { p.ApproveAvailable = approveInstalled })
	return f
}

// SeedGitHub stores acme/gadgets as reconcile would; edit, when not nil,
// changes the row first.
func (e *testEnv) SeedGitHub(edit func(p *store.Project)) {
	e.t.Helper()
	p := store.Project{
		Instance: ghInstance, ProjectID: ghRepoID, Path: ghRepoPath, HTTPURLToRepo: ghCloneURL,
		InstallationID: ghInstallation, ApproveAvailable: true,
	}
	if edit != nil {
		edit(&p)
	}
	if err := e.Store.UpsertGitHubProject(e.ctx, p); err != nil {
		e.t.Fatalf("UpsertGitHubProject: %v", err)
	}
}

func ghKey(n int64) store.MRKey {
	return store.MRKey{Instance: ghInstance, ProjectID: ghRepoID, IID: n}
}

// ghEnqueue queues a run of head against main on pull request n.
func ghEnqueue(t *testing.T, env *testEnv, n int64, head string) string {
	t.Helper()
	id, _, err := env.Store.EnqueueRun(env.ctx, ghKey(n), ghRepoPath, head, "main")
	if err != nil {
		t.Fatalf("EnqueueRun: %v", err)
	}
	return id
}

// ghReport moves a run of head on pull request n through dispatch to
// reported with result stored, as Report does for GitLab.
func ghReport(t *testing.T, env *testEnv, n int64, head string, result []byte) string {
	t.Helper()
	id := ghEnqueue(t, env, n, head)
	if _, err := env.Store.ClaimQueued(env.ctx, 100, env.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := env.Store.MarkDispatched(env.ctx, id, "job-"+id[:8], store.RunnerKubernetes, sha('b'), sha('5'), hashToken("seed-token"), env.Now().Add(time.Hour), env.Now()); err != nil {
		t.Fatal(err)
	}
	if out, err := env.Store.StoreResult(env.ctx, id, "seed-token", result, env.Now()); err != nil || out != store.ResultStored {
		t.Fatalf("StoreResult = %v, %v", out, err)
	}
	return id
}

// ---------------------------------------------------------------------------
// Dispatch

// A GitHub run's Job clones with a token minted for it alone: scoped to the
// one repository with contents:read, as x-access-token, from the pull
// request's ref. The token is in the Job's Secret and nowhere else.
func TestDispatchGitHub(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghEnqueue(t, env, 3, head)
	gh.ServePR(3, ghPR(3, head))
	gh.Reply(http.MethodPost, ghRepoAPI+"/check-runs", http.StatusCreated, map[string]any{"id": 1})

	dispatch(t, env)

	job := env.Job(id)
	if job == nil {
		t.Fatalf("no job; run %+v; logs:\n%s", env.Run(id), env.Logs())
	}
	checkout := map[string]string{}
	for _, v := range job.Spec.Template.Spec.InitContainers[0].Env {
		checkout[v.Name] = v.Value
	}
	if checkout["REPO_URL"] != ghCloneURL || checkout["GIT_USERNAME"] != "x-access-token" ||
		checkout["MR_REF"] != "refs/pull/3/head" || checkout["TARGET_BRANCH"] != "main" {
		t.Errorf("checkout env = %v", checkout)
	}
	args := job.Spec.Template.Spec.Containers[0].Args
	if !hasArg(args, "--base="+sha('b')) || !hasArg(args, "--head="+head) {
		t.Errorf("job args %v lack the merge base or head", args)
	}
	// GitHub refuses a comment over 65,536 characters: pergent's part stays
	// under 60,000 bytes, leaving room for the notes policy appends.
	if !hasArg(args, "--max-comment-size=60000") || hasArg(args, "--max-comment-size=990000") {
		t.Errorf("job args %v: want --max-comment-size=60000 on GitHub", args)
	}
	if got := string(env.Secret(id).Data["git-token"]); got != ghCloneToken {
		t.Errorf("git-token = %q, want the minted clone token", got)
	}

	var scoped []githubRequest
	for _, r := range gh.Requests(http.MethodPost, "/app/installations/55/access_tokens") {
		if len(r.Body) > 0 {
			scoped = append(scoped, r)
		}
	}
	if len(scoped) != 1 {
		t.Fatalf("%d scoped token requests, want 1", len(scoped))
	}
	if scoped[0].App != ghReviewApp {
		t.Errorf("clone token minted by app %d, want the review App", scoped[0].App)
	}
	got, _ := json.Marshal(scoped[0].JSON(t))
	if string(got) != `{"permissions":{"contents":"read"},"repository_ids":[900]}` {
		t.Errorf("clone token request = %s", got)
	}

	spec, _ := json.Marshal(job)
	if bytes.Contains(spec, []byte(ghCloneToken)) {
		t.Error("the clone token is in the Job spec")
	}
	if strings.Contains(env.Logs(), ghCloneToken) || strings.Contains(env.Logs(), ghReviewToken) {
		t.Error("a GitHub token was logged")
	}

	runs := gh.Requests(http.MethodPost, ghRepoAPI+"/check-runs")
	if len(runs) != 1 || runs[0].Token != ghReviewToken {
		t.Fatalf("check runs = %+v; want one by the review App", runs)
	}
	if body := runs[0].JSON(t); body["status"] != "in_progress" || body["head_sha"] != head || body["name"] != "pergent" {
		t.Errorf("running check run = %v", body)
	}
	if r := env.Run(id); r.State != store.Running {
		t.Errorf("run state = %s, want running", r.State)
	}
}

// The review App isn't installed on the repository (any more): the run is
// reported with that reason, and no clone token is asked for.
func TestDispatchGitHubReviewAppNotInstalled(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	env.SeedGitHub(func(p *store.Project) { p.InstallationID = 0 })
	id := ghEnqueue(t, env, 3, sha('a'))

	dispatch(t, env)

	r := env.Run(id)
	if r.State != store.Reported || r.FailureReason != "the pergent review App isn't installed on this repository" {
		t.Fatalf("run = %s %q; want reported as not installed", r.State, r.FailureReason)
	}
	if env.Job(id) != nil {
		t.Error("a Job was started")
	}
	if n := len(gh.Requests("", "")); n != 0 {
		t.Errorf("%d GitHub requests for a repository the review App can't reach", n)
	}
}

// The installation was removed after reconcile stored it: GitHub refuses the
// clone token with 404, which is the same failure, at once.
func TestDispatchGitHubCloneTokenNotFound(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghEnqueue(t, env, 3, head)
	gh.ServePR(3, ghPR(3, head))
	gh.Handle(http.MethodPost, "/app/installations/55/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("repository_ids")) {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": ghReviewToken, "expires_at": time.Now().Add(time.Hour).UTC()})
	})

	dispatch(t, env)

	if r := env.Run(id); r.State != store.Reported || r.FailureReason != "the pergent review App isn't installed on this repository" {
		t.Fatalf("run = %s %q; want reported as not installed\n%s", r.State, r.FailureReason, env.Logs())
	}
	if env.Job(id) != nil {
		t.Error("a Job was started")
	}
}

// ---------------------------------------------------------------------------
// Reconcile

func ghProject(t *testing.T, env *testEnv) (store.Project, bool) {
	t.Helper()
	p, ok, err := env.Store.Project(env.ctx, ghInstance, ghRepoID)
	if err != nil {
		t.Fatal(err)
	}
	return p, ok
}

// Reconcile stores the review App's installation, the repository ID and clone
// URL; an approve App that isn't installed is stored as approve_available =
// false with a warning, and is not an error.
func TestReconcileGitHub(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	if err := env.Store.DeleteProject(env.ctx, ghInstance, ghRepoID); err != nil {
		t.Fatal(err)
	}
	serveProject(env, testProjectID, testProjectPath)
	gh.Reply(http.MethodGet, ghRepoAPI, http.StatusOK, map[string]any{"id": ghRepoID, "full_name": ghRepoPath, "clone_url": ghCloneURL})

	reconcile(t, env)

	p, ok := ghProject(t, env)
	if !ok || p.InstallationID != ghInstallation || p.ApproveAvailable || p.HTTPURLToRepo != ghCloneURL || p.Path != ghRepoPath {
		t.Fatalf("stored = %+v, %v; want installation 55, approve unavailable, the clone URL", p, ok)
	}
	if reqs := gh.Requests(http.MethodGet, ghRepoAPI); len(reqs) != 1 || reqs[0].Token != ghReviewToken {
		t.Errorf("repository read = %+v; want once with the review installation's token", reqs)
	}
	if !strings.Contains(env.Logs(), "level=WARN") || !strings.Contains(env.Logs(), "approve") {
		t.Errorf("no warning about the approve side:\n%s", env.Logs())
	}
	if w := gh.Writes(); len(w) != 0 {
		t.Errorf("reconcile wrote to GitHub: %+v", w)
	}
	for _, tok := range []string{ghReviewToken, ghApproveToken, ghCloneToken} {
		if strings.Contains(env.Logs(), tok) {
			t.Errorf("token %q logged", tok)
		}
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Error("the GitLab project is gone")
	}

	// The approve App gets installed: the next pass says so.
	gh.Install(ghApproveApp, ghRepoPath, ghApproveInstallation)
	reconcile(t, env)
	if p, _ := ghProject(t, env); !p.ApproveAvailable || p.InstallationID != ghInstallation {
		t.Fatalf("after installing the approve App = %+v; want approve available", p)
	}
}

// The token approver reaches a repository its token can read.
func TestReconcileGitHubTokenApprover(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	plat, _ := env.Engine.Platforms.Get(ghInstance)
	approver := githubforge.NewTokenApprover(github.NewTokenClient(gh.srv.URL, "github_pat_example", gh.srv.Client()), ghApproveBot, "pergent-approve[bot]", GitHubRepos(env.Store, ghInstance), nil)
	plat.Approver, plat.GitHub.Approve = approver, approver
	env.Engine.Platforms.Set(ghInstance, plat)
	serveProject(env, testProjectID, testProjectPath)
	gh.Handle(http.MethodGet, ghRepoAPI, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": ghRepoID, "full_name": ghRepoPath, "clone_url": ghCloneURL})
	})

	reconcile(t, env)

	if p, _ := ghProject(t, env); !p.ApproveAvailable {
		t.Fatalf("stored = %+v; want approve available", p)
	}
	var byToken bool
	for _, r := range gh.Requests(http.MethodGet, ghRepoAPI) {
		byToken = byToken || r.Token == "github_pat_example"
	}
	if !byToken {
		t.Error("the approve token was never checked against the repository")
	}
}

// The review App was uninstalled: the stored repository keeps its row with
// no installation, so its runs are reported as not installed, and the pass
// reports the error.
func TestReconcileGitHubReviewAppUninstalled(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	gh.Uninstall(ghReviewApp, ghRepoPath)
	serveProject(env, testProjectID, testProjectPath)

	err := env.Engine.Reconcile(env.ctx)
	if err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("Reconcile = %v; want the review App not installed", err)
	}
	p, ok := ghProject(t, env)
	if !ok || p.InstallationID != 0 {
		t.Fatalf("stored = %+v, %v; want the row kept with installation 0", p, ok)
	}
}

// A GitHub repository removed from the config loses its row and nothing
// else: there is no webhook or token to delete.
func TestReconcileGitHubRemoved(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	env.Engine.Config.Repositories = env.Engine.Config.Repositories[:1]
	serveProject(env, testProjectID, testProjectPath)

	reconcile(t, env)

	if _, ok := ghProject(t, env); ok {
		t.Fatal("the removed repository's row is still stored")
	}
	if n := len(gh.Requests("", "")); n != 0 {
		t.Errorf("%d GitHub requests to remove a repository", n)
	}
	if logs := env.Logs(); !strings.Contains(logs, "repository switched off") || strings.Contains(logs, "deploy token") {
		t.Errorf("removal logged as something else than a switched-off GitHub repository:\n%s", logs)
	}
	if _, ok := project(t, env, testProjectID); !ok {
		t.Error("the GitLab project is gone")
	}
}

// ---------------------------------------------------------------------------
// Publish

// servePublishGitHub routes what a publish of pull request n at head needs.
func servePublishGitHub(gh *fakeGitHub, n int64, head string) {
	gh.ServePR(n, ghPR(n, head))
	comments := ghRepoAPI + "/issues/" + strconv.FormatInt(n, 10) + "/comments"
	gh.Reply(http.MethodGet, comments, http.StatusOK, []any{})
	gh.Reply(http.MethodPost, comments, http.StatusCreated, map[string]any{"id": 77})
	gh.Reply(http.MethodPost, ghRepoAPI+"/check-runs", http.StatusCreated, map[string]any{"id": 1})
	gh.Reply(http.MethodPost, ghPRPath(n)+"/reviews", http.StatusOK, map[string]any{"id": 9})
}

func onlyCheckRun(t *testing.T, gh *fakeGitHub) map[string]any {
	t.Helper()
	runs := gh.Requests(http.MethodPost, ghRepoAPI+"/check-runs")
	if len(runs) != 1 || runs[0].Token != ghReviewToken {
		t.Fatalf("check runs = %+v; want one by the review App", runs)
	}
	return runs[0].JSON(t)
}

func TestPublishGitHubApproves(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)

	publish(t, env)

	wantPublished(t, env, id)
	run := onlyCheckRun(t, gh)
	out, _ := run["output"].(map[string]any)
	if run["conclusion"] != "success" || run["status"] != "completed" || out["title"] != "No blocking issues" {
		t.Errorf("check run = %v", run)
	}
	reviews := gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews")
	if len(reviews) != 1 || reviews[0].Token != ghApproveToken {
		t.Fatalf("reviews = %+v; want one by the approve App", reviews)
	}
	if body := reviews[0].JSON(t); body["event"] != "APPROVE" || body["commit_id"] != head {
		t.Errorf("review = %v", body)
	}
	if a := approvals(t, env); len(a) != 1 || a[0].MR != ghKey(3) || a[0].ApprovedSHA != head {
		t.Errorf("approvals = %+v", a)
	}
}

// The approve App isn't installed on the repository: the review is
// published with its status and a note, never approved and never retried.
func TestPublishGitHubApproveUnavailable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)

	publish(t, env)

	wantPublished(t, env, id)
	if r := env.Run(id); r.Attempts != 0 {
		t.Errorf("attempts = %d, want 0", r.Attempts)
	}
	run := onlyCheckRun(t, gh)
	out, _ := run["output"].(map[string]any)
	if run["conclusion"] != "success" || out["title"] != "No blocking issues; not approved: the pergent approve App isn't installed on this repository or lacks Pull requests: write" {
		t.Errorf("check run = %v", run)
	}
	comments := gh.Requests(http.MethodPost, ghRepoAPI+"/issues/3/comments")
	if len(comments) != 1 {
		t.Fatalf("%d comments posted", len(comments))
	}
	if body, _ := comments[0].JSON(t)["body"].(string); !strings.Contains(body, "**Not approved:** the pergent approve App isn't installed on this repository or lacks Pull requests: write.") {
		t.Errorf("comment lacks the note: %q", body)
	}
	for _, r := range gh.Requests("", "") {
		if r.App == ghApproveApp || r.Token == ghApproveToken || strings.HasSuffix(r.Path, "/reviews") {
			t.Errorf("approve side called: %s %s", r.Method, r.Path)
		}
	}
	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
}

// ---------------------------------------------------------------------------
// Approval sweep

func ghApproved(t *testing.T, env *testEnv, n int64, head string) {
	t.Helper()
	id := ghReport(t, env, n, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.MarkPublished(env.ctx, id, store.RunDecision{}); err != nil {
		t.Fatal(err)
	}
	if err := env.Store.SetApprovedSHA(env.ctx, ghKey(n), head, "main"); err != nil {
		t.Fatal(err)
	}
}

// A closed pull request GitHub reports as merged: the approval record is
// cleared without any GitHub write, as for GitLab's merged.
func TestSweepGitHubMerged(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	ghApproved(t, env, 3, sha('a'))
	pr := ghPR(3, sha('a'))
	pr["state"], pr["merged"] = "closed", true
	gh.Reply(http.MethodGet, ghPRPath(3), http.StatusOK, pr)

	sweep(t, env)

	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
	if w := gh.Writes(); len(w) != 0 {
		t.Errorf("GitHub writes for a merged pull request: %+v", w)
	}
}

// The head moved without a webhook: the approve App's approval is dismissed
// and the current head is queued.
func TestSweepGitHubMovedHead(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	ghApproved(t, env, 3, sha('a'))
	gh.ServePR(3, ghPR(3, sha('c')))
	gh.Reply(http.MethodGet, ghPRPath(3)+"/reviews", http.StatusOK, []map[string]any{
		{"id": 41, "user": map[string]any{"id": ghApproveBot}, "state": "APPROVED", "commit_id": sha('a')},
	})
	gh.Reply(http.MethodPut, ghPRPath(3)+"/reviews/41/dismissals", http.StatusOK, map[string]any{"id": 41})

	sweep(t, env)

	d := gh.Requests(http.MethodPut, ghPRPath(3)+"/reviews/41/dismissals")
	if len(d) != 1 || d[0].Token != ghApproveToken {
		t.Fatalf("dismissals = %+v; want one by the approve App", d)
	}
	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
	if _, created, err := env.Store.EnqueueRun(env.ctx, ghKey(3), ghRepoPath, sha('c'), "main"); err != nil || created {
		t.Errorf("no run of the current head queued (created=%v, %v)", created, err)
	}
}

// ---------------------------------------------------------------------------
// Fix round 1

// The review installation's token can't be minted (the review App was
// uninstalled or reinstalled under another id): the sweep can't read the
// pull request, so it keeps the approval record and tries again; it never
// forgets an approval that may still stand.
func TestSweepGitHubReviewMintFailsKeepsApproval(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	ghApproved(t, env, 3, sha('a'))
	gh.Reply(http.MethodPost, "/app/installations/55/access_tokens", http.StatusNotFound, map[string]string{"message": "Not Found"})

	sweep(t, env)

	if a := approvals(t, env); len(a) != 1 || a[0].ApprovedSHA != sha('a') {
		t.Errorf("approvals = %+v; want the record kept", a)
	}
	if !strings.Contains(env.Logs(), "couldn't check the approval") {
		t.Errorf("the failure wasn't logged:\n%s", env.Logs())
	}
	if w := gh.Writes(); len(w) != 0 {
		t.Errorf("GitHub writes: %+v", w)
	}
}

// reconcileGitHubSetup routes the GitLab project and the GitHub repository
// for a reconcile pass.
func reconcileGitHubSetup(env *testEnv, gh *fakeGitHub) {
	serveProject(env, testProjectID, testProjectPath)
	gh.Reply(http.MethodGet, ghRepoAPI, http.StatusOK, map[string]any{"id": ghRepoID, "full_name": ghRepoPath, "clone_url": ghCloneURL})
}

// The approve App is uninstalled after a pass found it (and the approver
// remembered its installation): the next pass records it as unreachable.
func TestReconcileGitHubApproveAppUninstalled(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	reconcileGitHubSetup(env, gh)
	reconcile(t, env)
	if p, _ := ghProject(t, env); !p.ApproveAvailable {
		t.Fatalf("stored = %+v; want approve available", p)
	}

	gh.Uninstall(ghApproveApp, ghRepoPath)
	reconcile(t, env)

	if p, _ := ghProject(t, env); p.ApproveAvailable {
		t.Fatalf("stored = %+v; want approve unavailable after the uninstall", p)
	}
}

// An App approver whose installation lacks Pull requests: write can't
// approve: the pass stores the repository as unreachable and records the
// item; once the permission is accepted, the next pass undoes both.
func TestReconcileGitHubApproveAppWithoutPullRequestsWrite(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	reconcileGitHubSetup(env, gh)
	level := "read"
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation, "permissions": map[string]string{"pull_requests": "read"}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation, "permissions": map[string]string{"pull_requests": level}})
	})
	key := ghInstance + "|" + ghRepoPath + "|approver_unreachable"

	reconcile(t, env)
	if p, _ := ghProject(t, env); p.ApproveAvailable {
		t.Fatalf("stored = %+v; want approve unavailable without the permission", p)
	}
	if got := attention(t, env); got[key] != wantAppUnreachable {
		t.Fatalf("attention = %v; want approver_unreachable naming the permission", got)
	}

	level = "write"
	reconcile(t, env)
	if p, _ := ghProject(t, env); !p.ApproveAvailable {
		t.Fatalf("stored = %+v; want approve available once the permission is there", p)
	}
	if got := attention(t, env); len(got) != 0 {
		t.Fatalf("attention = %v; want none", got)
	}
}

// Whether the review App may post inline threads follows its installation's
// Pull requests permission, on every pass: read-only turns it off, write turns
// it back on.
func TestReconcileGitHubInlineAvailable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	reconcileGitHubSetup(env, gh)
	level := "read"
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation, "permissions": map[string]string{"pull_requests": level}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation, "permissions": map[string]string{"pull_requests": "write"}})
	})

	reconcile(t, env)
	if p, _ := ghProject(t, env); p.InlineAvailable || !p.ApproveAvailable {
		t.Fatalf("stored = %+v; want inline unavailable with a read-only review App", p)
	}

	level = "write"
	reconcile(t, env)
	if p, _ := ghProject(t, env); !p.InlineAvailable {
		t.Fatalf("stored = %+v; want inline available once the permission is there", p)
	}

	// A new repository whose installation reports no permissions is not
	// stored as unable to post inline.
	if err := env.Store.DeleteProject(env.ctx, ghInstance, ghRepoID); err != nil {
		t.Fatal(err)
	}
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation})
	})
	reconcile(t, env)
	if p, ok := ghProject(t, env); !ok || !p.InlineAvailable {
		t.Fatalf("new project stored = %+v, %v; want inline available", p, ok)
	}
}

// Whether the review App may read classic branch protection follows its
// installation's Administration permission, on every pass; an installation that
// reports no permissions counts as allowed.
func TestReconcileGitHubProtectionReadable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	reconcileGitHubSetup(env, gh)
	perms := map[string]string{"pull_requests": "write"}
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation, "permissions": perms})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation, "permissions": map[string]string{"pull_requests": "write"}})
	})

	reconcile(t, env)
	if p, ok := ghProject(t, env); !ok || p.ProtectionReadable {
		t.Fatalf("stored = %+v; want protection unreadable without Administration", p)
	}

	perms = map[string]string{"pull_requests": "write", "administration": "read"}
	reconcile(t, env)
	if p, _ := ghProject(t, env); !p.ProtectionReadable {
		t.Fatalf("stored = %+v; want protection readable with Administration: Read", p)
	}

	// A new repository whose installation reports no permissions is not
	// stored as unreadable.
	if err := env.Store.DeleteProject(env.ctx, ghInstance, ghRepoID); err != nil {
		t.Fatal(err)
	}
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation})
	})
	reconcile(t, env)
	if p, ok := ghProject(t, env); !ok || !p.ProtectionReadable {
		t.Fatalf("new project stored = %+v, %v; want protection readable", p, ok)
	}
}

// The approve side can't be asked (GitHub refuses the lookup): the pass
// reports it and keeps the stored answer.
func TestReconcileGitHubApproveCheckErrorKeepsStored(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	reconcileGitHubSetup(env, gh)
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		switch jwtApp(r.Header.Get("Authorization")) {
		case ghReviewApp:
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation})
		default:
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		}
	})

	if err := env.Engine.Reconcile(env.ctx); err == nil || !strings.Contains(err.Error(), "approve side") {
		t.Fatalf("Reconcile = %v; want the approve check's error", err)
	}
	if p, _ := ghProject(t, env); p.ApproveAvailable || p.InstallationID != ghInstallation {
		t.Fatalf("stored = %+v; want approve unavailable kept", p)
	}
}

// With approve_token_env the approve side is a bot user: a repository it
// can't reach is published with that note, not the App's.
func TestPublishGitHubTokenApproverUnavailable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	inst := &env.Engine.Config.GitHub[len(env.Engine.Config.GitHub)-1]
	inst.ApproveApp, inst.ApproveTokenEnv = nil, "GITHUB_APPROVE_TOKEN"
	if err := env.Engine.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)

	publish(t, env)

	wantPublished(t, env, id)
	run := onlyCheckRun(t, gh)
	if out, _ := run["output"].(map[string]any); out["title"] != "No blocking issues; not approved: the pergent approve bot can't reach this repository" {
		t.Errorf("check run = %v", run)
	}
	comments := gh.Requests(http.MethodPost, ghRepoAPI+"/issues/3/comments")
	if len(comments) != 1 {
		t.Fatalf("%d comments posted", len(comments))
	}
	body, _ := comments[0].JSON(t)["body"].(string)
	if !strings.Contains(body, "**Not approved:** the pergent approve bot can't reach this repository.") || strings.Contains(body, "approve App") {
		t.Errorf("comment note: %q", body)
	}
}

// With approve_with_review_app the approve side is the review App: an
// unavailable approver names its missing Pull requests: write.
func TestPublishGitHubReviewAppApproverUnavailable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	inst := &env.Engine.Config.GitHub[len(env.Engine.Config.GitHub)-1]
	inst.ApproveApp, inst.ApproveWithReviewApp = nil, true
	if err := env.Engine.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)

	publish(t, env)

	wantPublished(t, env, id)
	run := onlyCheckRun(t, gh)
	if out, _ := run["output"].(map[string]any); out["title"] != "No blocking issues; not approved: the pergent review App lacks Pull requests: write on this repository" {
		t.Errorf("check run = %v", run)
	}
}

// ---------------------------------------------------------------------------
// Final review

// A pod that stopped right after its approval, before the run was marked
// published: the next publish finds the approval on GitHub and posts no second
// one.
func TestPublishGitHubApprovesOnce(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodGet, ghPRPath(3)+"/reviews", http.StatusOK, []map[string]any{
		{"id": 41, "user": map[string]any{"id": ghApproveBot}, "state": "APPROVED", "commit_id": head},
	})

	publish(t, env)

	wantPublished(t, env, id)
	if n := len(gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews")); n != 0 {
		t.Errorf("%d approvals posted, want none", n)
	}
	if a := approvals(t, env); len(a) != 1 || a[0].MR != ghKey(3) || a[0].ApprovedSHA != head {
		t.Errorf("approvals = %+v; want the head recorded", a)
	}
}

// GitHub refuses the approval (422), and the approve App's latest review
// approves the head by then, though the list read just before didn't show it:
// the run is published, not retried.
func TestPublishGitHubApproveRefusedButAlreadyApproved(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghPRPath(3)+"/reviews", http.StatusUnprocessableEntity, map[string]string{"message": "Unprocessable Entity"})
	gh.Handle(http.MethodGet, ghPRPath(3)+"/reviews", func(w http.ResponseWriter, _ *http.Request) {
		list := []map[string]any{{"id": 40, "user": map[string]any{"id": int64(31)}, "state": "COMMENTED", "commit_id": head}}
		if len(gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews")) > 0 {
			list = append(list, map[string]any{"id": 41, "user": map[string]any{"id": ghApproveBot}, "state": "APPROVED", "commit_id": head})
		}
		writeJSON(w, http.StatusOK, list)
	})

	publish(t, env)

	wantPublished(t, env, id)
	if r := env.Run(id); r.Attempts != 0 || r.PublishError != "" {
		t.Errorf("attempts %d, publish error %q; want 0, none", r.Attempts, r.PublishError)
	}
	if n := len(gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews")); n != 1 {
		t.Errorf("%d approvals posted, want 1", n)
	}
	lists := gh.Requests(http.MethodGet, ghPRPath(3)+"/reviews")
	if len(lists) != 2 || lists[0].Token != ghApproveToken || lists[1].Token != ghApproveToken {
		t.Errorf("review lists = %+v; want 2 by the approve App, before and after the refusal", lists)
	}
	if a := approvals(t, env); len(a) != 1 || a[0].MR != ghKey(3) || a[0].ApprovedSHA != head {
		t.Errorf("approvals = %+v; want the head recorded", a)
	}
	if !strings.Contains(env.Logs(), "already approves") {
		t.Errorf("the fallback isn't logged:\n%s", env.Logs())
	}
}

// Without an approval of the head to fall back on, a refused approval is a
// failed publish, retried later.
func TestPublishGitHubApproveRefusedNotApproved(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghPRPath(3)+"/reviews", http.StatusUnprocessableEntity, map[string]string{"message": "Unprocessable Entity"})
	gh.Reply(http.MethodGet, ghPRPath(3)+"/reviews", http.StatusOK, []map[string]any{
		// An approval of an older head is not one of this head.
		{"id": 41, "user": map[string]any{"id": ghApproveBot}, "state": "APPROVED", "commit_id": sha('9')},
	})

	publish(t, env)

	if r := env.Run(id); r.State != store.Reported || r.Attempts != 1 || !strings.Contains(r.PublishError, "422") {
		t.Errorf("run state %s, attempts %d, error %q; want reported, 1, the 422", r.State, r.Attempts, r.PublishError)
	}
}

// The approve App reads the pull request itself right before approving and
// finds another head (a push between the engine's re-check and the
// approval): no review is posted and the publish is no error. The approval
// recorded ahead of the attempt stays, as on GitLab: removing it later is
// harmless.
func TestPublishGitHubApproverSeesHeadMoved(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Handle(http.MethodGet, ghPRPath(3), func(w http.ResponseWriter, r *http.Request) {
		// The review App (the engine's reads) still sees the reviewed head;
		// the approve App, reading last, sees the push.
		pr := ghPR(3, head)
		if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") == ghApproveToken {
			pr = ghPR(3, sha('c'))
		}
		writeJSON(w, http.StatusOK, pr)
	})

	publish(t, env)

	wantPublished(t, env, id)
	if r := env.Run(id); r.Attempts != 0 || r.PublishError != "" {
		t.Errorf("attempts %d, publish error %q; want 0, none", r.Attempts, r.PublishError)
	}
	reads := gh.Requests(http.MethodGet, ghPRPath(3))
	if len(reads) == 0 || reads[len(reads)-1].Token != ghApproveToken {
		t.Fatalf("pull request reads = %+v; want the last by the approve App", reads)
	}
	if n := len(gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews")); n != 0 {
		t.Errorf("%d reviews posted, want none", n)
	}
	if n := len(gh.Requests(http.MethodGet, ghPRPath(3)+"/reviews")); n != 1 {
		t.Errorf("reviews listed %d times, want 1 before the head check; a moved head isn't a refusal to fall back from", n)
	}
	if run := onlyCheckRun(t, gh); run["conclusion"] != "success" {
		t.Errorf("check run = %v", run)
	}
	if !strings.Contains(env.Logs(), "head moved") {
		t.Errorf("the moved head isn't logged:\n%s", env.Logs())
	}
	if a := approvals(t, env); len(a) != 1 || a[0].ApprovedSHA != head {
		t.Errorf("approvals = %+v; want the write-ahead record of %s", a, head)
	}
}

// A pull request closed without merging (it could be reopened): the sweep
// dismisses the approve App's approval, clears the record and queues nothing.
func TestSweepGitHubClosedDismisses(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	ghApproved(t, env, 3, sha('a'))
	pr := ghPR(3, sha('a'))
	pr["state"], pr["merged"] = "closed", false
	gh.Reply(http.MethodGet, ghPRPath(3), http.StatusOK, pr)
	gh.Reply(http.MethodGet, ghPRPath(3)+"/reviews", http.StatusOK, []map[string]any{
		{"id": 41, "user": map[string]any{"id": ghApproveBot}, "state": "APPROVED", "commit_id": sha('a')},
	})
	gh.Reply(http.MethodPut, ghPRPath(3)+"/reviews/41/dismissals", http.StatusOK, map[string]any{"id": 41})

	sweep(t, env)

	d := gh.Requests(http.MethodPut, ghPRPath(3)+"/reviews/41/dismissals")
	if len(d) != 1 || d[0].Token != ghApproveToken {
		t.Fatalf("dismissals = %+v; want one by the approve App", d)
	}
	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
	if w := gh.Writes(); len(w) != 1 {
		t.Errorf("GitHub writes = %+v; want only the dismissal", w)
	}
	if logs := env.Logs(); !strings.Contains(logs, "approval of a closed merge request removed") || strings.Contains(logs, "queued a review") {
		t.Errorf("want the removal logged and no run queued:\n%s", logs)
	}
}

// A GitHub repository set to neutral: the Check Run of a review that can't be
// posted is completed as neutral, with the same title, and nothing is approved.
func TestPublishGitHubGiveUpNeutralCheckRun(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	for i := range env.Engine.Config.Repositories {
		if env.Engine.Config.Repositories[i].GitHub == ghInstance {
			env.Engine.Config.Repositories[i].FailureStatus = config.FailureStatusNeutral
		}
	}
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghRepoAPI+"/issues/3/comments", http.StatusUnprocessableEntity,
		map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "body is too long (maximum is 65536 characters)"}}})

	publishUntilGivenUp(t, env, id)

	run := onlyCheckRun(t, gh)
	out, _ := run["output"].(map[string]any)
	if run["status"] != "completed" || run["conclusion"] != "neutral" || run["head_sha"] != head ||
		out["title"] != "pergent couldn't post its review" {
		t.Errorf("check run = %v", run)
	}
	if reviews := gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews"); len(reviews) != 0 {
		t.Errorf("approved %d times", len(reviews))
	}
	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
}

// With neutral, a review with blocking findings that can't be posted still
// completes its Check Run as a failure.
func TestPublishGitHubGiveUpNeutralCIBlockedIsFailure(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	for i := range env.Engine.Config.Repositories {
		if env.Engine.Config.Repositories[i].GitHub == ghInstance {
			env.Engine.Config.Repositories[i].FailureStatus = config.FailureStatusNeutral
		}
	}
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	if err := env.Store.SetRunCI(env.ctx, id, []store.CIJobResult{{Name: "test", Result: "failed", Read: "status", Blocks: true}}); err != nil {
		t.Fatal(err)
	}
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghRepoAPI+"/issues/3/comments", http.StatusUnprocessableEntity,
		map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "body is too long (maximum is 65536 characters)"}}})

	publishUntilGivenUp(t, env, id)

	run := onlyCheckRun(t, gh)
	if run["status"] != "completed" || run["conclusion"] != "failure" {
		t.Errorf("check run = %v", run)
	}
}

func TestPublishGitHubGiveUpNeutralBlockingIsFailure(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	for i := range env.Engine.Config.Repositories {
		if env.Engine.Config.Repositories[i].GitHub == ghInstance {
			env.Engine.Config.Repositories[i].FailureStatus = config.FailureStatusNeutral
		}
	}
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, skillWithFinding(t, "has_blocking_issues", "blocking")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghRepoAPI+"/issues/3/comments", http.StatusUnprocessableEntity,
		map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "body is too long (maximum is 65536 characters)"}}})

	publishUntilGivenUp(t, env, id)

	run := onlyCheckRun(t, gh)
	out, _ := run["output"].(map[string]any)
	if run["status"] != "completed" || run["conclusion"] != "failure" || out["title"] != "pergent couldn't post its review" {
		t.Errorf("check run = %v", run)
	}
}

// GitHub refuses the comment every time (too long, say): after the 10th
// attempt the in-progress Check Run is completed as a failure, once, and the
// pull request is never approved.
func TestPublishGitHubFailedCompletesCheckRun(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	head := sha('a')
	id := ghReport(t, env, 3, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
	servePublishGitHub(gh, 3, head)
	gh.Reply(http.MethodPost, ghRepoAPI+"/issues/3/comments", http.StatusUnprocessableEntity,
		map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "body is too long (maximum is 65536 characters)"}}})

	publishUntilGivenUp(t, env, id)
	publish(t, env)

	run := onlyCheckRun(t, gh)
	out, _ := run["output"].(map[string]any)
	if run["status"] != "completed" || run["conclusion"] != "failure" || run["head_sha"] != head ||
		out["title"] != "pergent couldn't post its review" {
		t.Errorf("check run = %v", run)
	}
	if reviews := gh.Requests(http.MethodPost, ghPRPath(3)+"/reviews"); len(reviews) != 0 {
		t.Errorf("approved %d times", len(reviews))
	}
	if a := approvals(t, env); len(a) != 0 {
		t.Errorf("approvals = %+v, want none", a)
	}
}

// Reconcile warns when one approving review is enough to merge a GitHub
// repository's default branch and the approve side can reach it.
func TestReconcileWarnsSingleApprovalGitHub(t *testing.T) {
	t.Parallel()
	prRule := func(n int) map[string]any {
		return map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": n}}
	}
	for _, tc := range []struct {
		name       string
		rules      any
		protection int // HTTP status of the classic protection read; 0 = not routed
		classic    int
		warn       bool
		infoOnce   bool
	}{
		{name: "ruleset requires one", rules: []any{prRule(1)}, protection: http.StatusForbidden, warn: true},
		{name: "ruleset requires two", rules: []any{map[string]any{"type": "deletion"}, prRule(2)}},
		{name: "ruleset one, classic two", rules: []any{prRule(1)}, protection: http.StatusOK, classic: 2},
		{name: "no ruleset, classic one", rules: []any{}, protection: http.StatusOK, classic: 1, warn: true},
		{name: "no ruleset, classic two", rules: []any{}, protection: http.StatusOK, classic: 2},
		{name: "no ruleset, classic forbidden", rules: []any{}, protection: http.StatusForbidden, infoOnce: true},
		{name: "no ruleset, classic not found", rules: []any{}, protection: http.StatusNotFound, infoOnce: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			gh := addGitHub(t, env, true)
			serveProject(env, testProjectID, testProjectPath)
			gh.Reply(http.MethodGet, ghRepoAPI, http.StatusOK, map[string]any{
				"id": ghRepoID, "full_name": ghRepoPath, "clone_url": ghCloneURL, "default_branch": "main"})
			gh.Reply(http.MethodGet, ghRepoAPI+"/rules/branches/main", http.StatusOK, tc.rules)
			switch tc.protection {
			case http.StatusOK:
				gh.Reply(http.MethodGet, ghRepoAPI+"/branches/main/protection/required_pull_request_reviews", http.StatusOK,
					map[string]any{"required_approving_review_count": tc.classic})
			case 0:
			default:
				gh.Reply(http.MethodGet, ghRepoAPI+"/branches/main/protection/required_pull_request_reviews", tc.protection,
					map[string]any{"message": "Resource not accessible by integration"})
			}

			reconcile(t, env)
			reconcile(t, env)

			logs := env.Logs()
			if got := warnedSingleApproval(logs, ghRepoPath); got != tc.warn {
				t.Errorf("warned = %v, want %v:\n%s", got, tc.warn, logs)
			}
			n := 0
			for _, line := range strings.Split(logs, "\n") {
				if strings.Contains(line, "couldn't check how many approvals") && strings.Contains(line, ghRepoPath) {
					n++
					if !strings.Contains(line, "level=INFO") {
						t.Errorf("not at info: %s", line)
					}
				}
			}
			if tc.infoOnce && n != 1 || !tc.infoOnce && n != 0 {
				t.Errorf("logged the unchecked repository %d times (want once: %v):\n%s", n, tc.infoOnce, logs)
			}
			if strings.Contains(logs, "level=ERROR") {
				t.Errorf("logged an error:\n%s", logs)
			}
			if reqs := gh.Requests(http.MethodGet, ghRepoAPI+"/rules/branches/main"); len(reqs) != 2 || reqs[0].Token != ghReviewToken {
				t.Errorf("rules read = %+v; want once a pass with the review installation's token", reqs)
			}
		})
	}
}

// An approve side that can't reach the repository approves nothing there, so
// the repository's merge rules aren't checked.
func TestReconcileSingleApprovalSkippedWithoutApprover(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, false)
	serveProject(env, testProjectID, testProjectPath)
	gh.Reply(http.MethodGet, ghRepoAPI, http.StatusOK, map[string]any{
		"id": ghRepoID, "full_name": ghRepoPath, "clone_url": ghCloneURL, "default_branch": "main"})

	reconcile(t, env)

	if reqs := gh.Requests(http.MethodGet, ghRepoAPI+"/rules/branches/main"); len(reqs) != 0 {
		t.Errorf("read the rules %d times, want never", len(reqs))
	}
}

// The review App's Actions: Read permission and check_run subscription are
// stored on every pass, for logs and reports and for waking a waiting run; an
// installation that reports neither counts as allowed.
func TestReconcileGitHubCIAccess(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	gh := addGitHub(t, env, true)
	reconcileGitHubSetup(env, gh)
	perms := map[string]string{"pull_requests": "write"}
	events := []string{"pull_request"}
	gh.Handle(http.MethodGet, ghRepoAPI+"/installation", func(w http.ResponseWriter, r *http.Request) {
		if jwtApp(r.Header.Get("Authorization")) == ghReviewApp {
			writeJSON(w, http.StatusOK, map[string]any{"id": ghInstallation, "permissions": perms, "events": events})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": ghApproveInstallation, "permissions": map[string]string{"pull_requests": "write"}})
	})

	reconcile(t, env)
	p, ok := ghProject(t, env)
	if !ok || p.ActionsReadable == nil || *p.ActionsReadable || p.CheckRunEvents == nil || *p.CheckRunEvents {
		t.Fatalf("stored = %+v; want no Actions read and no check_run event", p)
	}

	perms = map[string]string{"pull_requests": "write", "actions": "read"}
	events = []string{"pull_request", "check_run"}
	reconcile(t, env)
	p, _ = ghProject(t, env)
	if p.ActionsReadable == nil || !*p.ActionsReadable || p.CheckRunEvents == nil || !*p.CheckRunEvents {
		t.Fatalf("stored = %+v; want Actions read and check_run event", p)
	}
}
