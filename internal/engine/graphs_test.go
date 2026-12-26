package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent/graph"

	"github.com/gopaytech/pergent.sh/internal/codegraph"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const testGraphImage = "ghcr.io/gopaytech/pergent.sh-graph:v0.0.0-test"

// graphEnv is a test environment with graph storage on and acme/widgets a
// dashboard repository whose Code graph switch is on (unless off).
func graphEnv(t *testing.T, on bool) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	env.Engine.ScanImage = testScanImage
	env.Engine.GraphImage = testGraphImage
	env.Engine.GraphDir = t.TempDir()
	env.Engine.Config.Repositories = nil
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: testProjectPath, CreatedBy: "alice"})
	if on {
		if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, testInstance, testProjectPath, true); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// testGraphFile is a small valid graph of commit.
func testGraphFile(t *testing.T, commit string) []byte {
	t.Helper()
	f := graph.File{
		Format: graph.Format, Provider: "graphify", ProviderVersion: "0.9.112", Commit: commit,
		BuiltAt: "2026-11-20T10:00:00Z",
		Nodes: []graph.Node{
			{ID: "n1", Kind: graph.KindFunction, Name: "Dispatch", File: "internal/engine/dispatch.go", Line: 10},
			{ID: "n2", Kind: graph.KindFunction, Name: "Run", File: "internal/engine/engine.go", Line: 5},
		},
		Edges: []graph.Edge{{From: "n2", To: "n1", Kind: graph.EdgeCalls}},
	}
	b, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// startedBuild queues, claims and starts a build of commit of branch for
// acme/widgets, as the loop would, and returns its id and token.
func startedBuild(t *testing.T, env *testEnv, branch, commit string) (id, token string) {
	t.Helper()
	if _, err := env.Store.TakeGraphCheck(env.ctx, testInstance, testProjectPath, env.Now().Add(-time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	if ok, err := env.Store.QueueGraphBuild(env.ctx, testInstance, testProjectPath, branch, commit, env.Now()); err != nil || !ok {
		t.Fatalf("QueueGraphBuild = %v, %v", ok, err)
	}
	g, ok, err := env.Store.ClaimGraphBuild(env.ctx, 1, env.Now().Add(time.Hour))
	if err != nil || !ok {
		t.Fatalf("ClaimGraphBuild = %v, %v", ok, err)
	}
	token, hash, err := mintToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Store.StartGraphJob(env.ctx, g.BuildID, kube.GraphJobName(g.BuildID), hash, env.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return g.BuildID, token
}

// storeTestGraph stores a graph of commit of branch through CompleteGraph.
func storeTestGraph(t *testing.T, env *testEnv, branch, commit string) {
	t.Helper()
	id, token := startedBuild(t, env, branch, commit)
	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, testGraphFile(t, commit)); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
}

func repoGraph(t *testing.T, env *testEnv) (store.RepoGraph, bool) {
	t.Helper()
	g, ok, err := env.Store.RepoGraph(env.ctx, testInstance, testProjectPath)
	if err != nil {
		t.Fatal(err)
	}
	return g, ok
}

func hasGraph(job *batchv1.Job) bool {
	spec := job.Spec.Template.Spec
	for _, c := range spec.InitContainers {
		if c.Name == "graph" {
			return true
		}
	}
	for _, a := range spec.Containers[0].Args {
		if strings.HasPrefix(a, "--graph") {
			return true
		}
	}
	for _, e := range spec.Containers[0].Env {
		if e.Name == "PERGENT_GRAPH" {
			return true
		}
	}
	for _, v := range spec.Volumes {
		if v.Name == "graph" {
			return true
		}
	}
	return false
}

// With the switch off nothing on the review path changes: the Job has no
// graph, no row is read or made, and no head check is asked for, even with
// graph storage on.
func TestDispatchGraphOff(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, false)
	id, _ := queue(env)
	dispatch(t, env)
	job := env.Job(id)
	if job == nil {
		t.Fatalf("no job; run = %+v\n%s", env.Run(id), env.Logs())
	}
	if hasGraph(job) {
		t.Errorf("a review with the switch off got the graph")
	}
	if _, ok := repoGraph(t, env); ok {
		t.Errorf("a repo_graphs row was made")
	}
	if n := len(env.Engine.graphWantCh()); n != 0 {
		t.Errorf("%d head checks asked for", n)
	}
}

// With the switch on, a review asks for a head check, and a change into the
// branch the stored graph was built from gets the graph init container and
// PERGENT_GRAPH; a change into another branch does not.
func TestDispatchGraphOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
		stored, want bool
	}{
		{"graph of the target branch", "main", true, true},
		{"graph of another branch", "release", true, false},
		{"no graph yet", "main", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := graphEnv(t, true)
			if tc.stored {
				storeTestGraph(t, env, tc.branch, sha('d'))
			}
			id, _ := queue(env) // targets main
			dispatch(t, env)
			job := env.Job(id)
			if job == nil {
				t.Fatalf("no job; run = %+v\n%s", env.Run(id), env.Logs())
			}
			if got := hasGraph(job); got != tc.want {
				t.Fatalf("graph in the Job = %v; want %v", got, tc.want)
			}
			if tc.want {
				g := job.Spec.Template.Spec.InitContainers[1]
				wantURL := "--url=" + strings.TrimRight(env.Engine.Config.CallbackURL, "/") + "/runs/" + id + "/graph"
				if g.Image != testScanImage || !slices.Contains(g.Args, wantURL) {
					t.Errorf("graph container = %s %v; want %s", g.Image, g.Args, wantURL)
				}
			}
			select {
			case k := <-env.Engine.graphWantCh():
				if k.Instance != testInstance || k.Project != testProjectPath {
					t.Errorf("head check asked for %+v", k)
				}
			default:
				t.Error("no head check asked for")
			}
		})
	}
}

// Without graph storage in the install, a repository with the switch on gets
// no graph and asks for nothing.
func TestDispatchGraphStorageOff(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	env.Engine.GraphDir = ""
	id, _ := queue(env)
	dispatch(t, env)
	if job := env.Job(id); job == nil || hasGraph(job) {
		t.Fatalf("job = %v; want one with no graph", job != nil)
	}
	if n := len(env.Engine.graphWantCh()); n != 0 {
		t.Errorf("%d head checks asked for", n)
	}
}

// A good graph is stored encoded again, in a file named by a hash, and the
// row says what it holds.
func TestCompleteGraphStores(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	id, token := startedBuild(t, env, "main", sha('d'))
	// The callback's pre-check, before it reads the body.
	if ok, err := env.Engine.GraphTokenOK(env.ctx, id, "wrong"); err != nil || ok {
		t.Errorf("GraphTokenOK of a wrong token = %v, %v; want false", ok, err)
	}
	if ok, err := env.Engine.GraphTokenOK(env.ctx, id, token); err != nil || !ok {
		t.Errorf("GraphTokenOK of the build's token = %v, %v; want true", ok, err)
	}
	if out, err := env.Engine.CompleteGraph(env.ctx, id, "wrong", testGraphFile(t, sha('d'))); err != nil || out != codegraph.Unauthorized {
		t.Fatalf("wrong token = %v, %v", out, err)
	}
	// Extra spaces: what is stored is pergent.sh's own encoding.
	spaced := []byte(" " + string(testGraphFile(t, sha('d'))) + "  ")
	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, spaced); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
	path := env.Engine.graphPath(testInstance, testProjectPath)
	if strings.Contains(path, "acme") || !strings.HasPrefix(path, env.Engine.GraphDir) {
		t.Errorf("path = %s; want a hash under the graphs dir", path)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != string(testGraphFile(t, sha('d'))) {
		t.Fatalf("file = %q, %v", b, err)
	}
	g, _ := repoGraph(t, env)
	if g.Commit != sha('d') || g.Branch != "main" || g.SizeBytes != int64(len(b)) || g.Nodes != 2 || g.Edges != 1 ||
		g.BuildState != store.GraphBuildNone || g.Error != "" {
		t.Errorf("row = %+v", g)
	}
	// The token is spent with the build.
	if out, _ := env.Engine.CompleteGraph(env.ctx, id, token, testGraphFile(t, sha('d'))); out != codegraph.Unauthorized {
		t.Errorf("a second post = %v; want unauthorized", out)
	}
	if ok, err := env.Engine.GraphTokenOK(env.ctx, id, token); err != nil || ok {
		t.Errorf("GraphTokenOK of a spent token = %v, %v; want false", ok, err)
	}
}

// A graph of another commit, a body that is not a graph, and an error are
// each a failed build in pergent.sh's words; the stored graph and its file
// stay.
func TestCompleteGraphFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func(t *testing.T) []byte
		want string
	}{
		{"another commit", func(t *testing.T) []byte { return testGraphFile(t, sha('e')) }, codegraph.MsgWrongHead},
		{"not a graph", func(*testing.T) []byte { return []byte(`{"format":"pergent-graph/v1","nodes":"x"}`) }, codegraph.MsgUnusable},
		{"free text in a name", func(t *testing.T) []byte {
			return []byte(strings.Replace(string(testGraphFile(t, sha('f'))), `"Dispatch"`, `"password = hunter2"`, 1))
		}, codegraph.MsgUnusable},
		{"known error", func(*testing.T) []byte { return []byte(`{"error":"` + codegraph.MsgGraphify + `"}`) }, codegraph.MsgGraphify},
		{"unknown error", func(*testing.T) []byte { return []byte(`{"error":"token ghs_abc in the log"}`) }, codegraph.MsgFailed},
		{"error with extra fields", func(*testing.T) []byte { return []byte(`{"error":"x","more":1}`) }, codegraph.MsgUnusable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := graphEnv(t, true)
			storeTestGraph(t, env, "main", sha('d'))
			before, err := os.ReadFile(env.Engine.graphPath(testInstance, testProjectPath))
			if err != nil {
				t.Fatal(err)
			}
			id, token := startedBuild(t, env, "main", sha('f'))
			if out, err := env.Engine.CompleteGraph(env.ctx, id, token, tc.body(t)); err != nil || out != codegraph.Stored {
				t.Fatalf("CompleteGraph = %v, %v", out, err)
			}
			g, _ := repoGraph(t, env)
			if g.Error != tc.want || g.Commit != sha('d') || g.BuildState != store.GraphBuildNone {
				t.Errorf("row = %+v; want error %q and the old graph", g, tc.want)
			}
			if after, _ := os.ReadFile(env.Engine.graphPath(testInstance, testProjectPath)); string(after) != string(before) {
				t.Errorf("the stored file changed")
			}
		})
	}
}

// A build that ends after the switch went off writes nothing.
func TestCompleteGraphAfterSwitchOff(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	id, token := startedBuild(t, env, "main", sha('d'))
	if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, testInstance, testProjectPath, false); err != nil {
		t.Fatal(err)
	}
	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, testGraphFile(t, sha('d'))); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
	if _, err := os.Stat(env.Engine.graphPath(testInstance, testProjectPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was written: %v", err)
	}
	if _, ok := repoGraph(t, env); ok {
		t.Errorf("the row is still there")
	}
}

// DropGraph deletes the row, the running build's Job and the file.
func TestDropGraph(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, _ := startedBuild(t, env, "main", sha('e'))
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: kube.GraphJobName(id), Namespace: testNamespace}}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).Create(env.ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	env.Engine.DropGraph(env.ctx, testInstance, "ACME/Widgets")
	if _, ok := repoGraph(t, env); ok {
		t.Error("the row is still there")
	}
	if _, err := os.Stat(env.Engine.graphPath(testInstance, testProjectPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is still there: %v", err)
	}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).Get(env.ctx, job.Name, metav1.GetOptions{}); err == nil {
		t.Error("the build Job is still there")
	}
}

// resultToken is the result token in the Secret of run id's Job.
func resultToken(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	s, err := env.Kube.CoreV1().Secrets(testNamespace).Get(env.ctx, kube.JobName(id)+"-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return string(s.Data["result-token"])
}

// A running review gets its own repository's graph with its result token,
// which stays usable for the result. A wrong token, the switch off, or no
// graph is codegraph.ErrNoGraph.
func TestRunGraph(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, _ := queue(env)
	dispatch(t, env)
	token := resultToken(t, env, id)

	if _, err := env.Engine.RunGraph(env.ctx, id, "wrong"); !errors.Is(err, codegraph.ErrNoGraph) {
		t.Errorf("wrong token = %v", err)
	}
	f, err := env.Engine.RunGraph(env.ctx, id, token)
	if err != nil {
		t.Fatalf("RunGraph = %v", err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != string(testGraphFile(t, sha('d'))) {
		t.Errorf("served %q", b)
	}
	if r := env.Run(id); r.State != store.Running {
		t.Errorf("run = %s; the download changed it", r.State)
	}

	if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, testInstance, testProjectPath, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Engine.RunGraph(env.ctx, id, token); !errors.Is(err, codegraph.ErrNoGraph) {
		t.Errorf("switch off = %v", err)
	}
}

// The head check reads the default branch at most every 10 minutes, queues a
// build of a new head, and the loop starts its Job, which clones that commit
// and runs graphify with no secret.
func TestGraphHeadCheckAndLaunch(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	env.Engine.checkGraphHead(env.ctx, testInstance, testProjectPath)
	g, ok := repoGraph(t, env)
	if !ok || g.BuildState != store.GraphBuildQueued || g.BuildCommit != sha('c') || g.BuildBranch != "main" {
		t.Fatalf("after the check = %+v, %v", g, ok)
	}
	reads := len(env.GitLab.Requests(http.MethodGet, "/projects/7/repository/commits/main"))
	env.Engine.checkGraphHead(env.ctx, testInstance, testProjectPath)
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/repository/commits/main")); n != reads {
		t.Errorf("a second check within 10 minutes read the head again")
	}

	env.Engine.launchGraphs(env.ctx)
	l, err := env.Kube.BatchV1().Jobs(testNamespace).List(env.ctx, metav1.ListOptions{LabelSelector: "pergent.sh/graph-build"})
	if err != nil || len(l.Items) != 1 {
		t.Fatalf("graph Jobs = %d, %v\n%s", len(l.Items), err, env.Logs())
	}
	spec := l.Items[0].Spec.Template.Spec
	clone := spec.InitContainers[0]
	var commit string
	for _, e := range clone.Env {
		if e.Name == "SCAN_COMMIT" {
			commit = e.Value
		}
	}
	if commit != sha('c') || spec.InitContainers[1].Image != testGraphImage || spec.Containers[0].Image != testScanImage {
		t.Errorf("Job = commit %s, images %s, %s", commit, spec.InitContainers[1].Image, spec.Containers[0].Image)
	}
	if g, _ := repoGraph(t, env); g.BuildState != store.GraphBuildRunning || g.BuildJob != l.Items[0].Name {
		t.Errorf("row = %+v", g)
	}
}

// A head check of a repository with the switch off makes no row and reads
// nothing.
func TestGraphHeadCheckOff(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, false)
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	env.Engine.checkGraphHead(env.ctx, testInstance, testProjectPath)
	if _, ok := repoGraph(t, env); ok {
		t.Error("a row was made")
	}
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/repository/commits/main")); n != 0 {
		t.Errorf("the head was read %d times", n)
	}
}

// A build past its deadline fails, and its Job goes.
func TestSweepGraphs(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	id, _ := startedBuild(t, env, "main", sha('d'))
	env.SetNow(env.Now().Add(2 * time.Hour))
	env.Engine.sweepGraphs(env.ctx)
	g, _ := repoGraph(t, env)
	if g.BuildState != store.GraphBuildNone || g.Error != codegraph.MsgTimedOut {
		t.Errorf("row = %+v; build %s", g, id)
	}
}

// Pausing a repository keeps its graph; removing it deletes the graph.
func TestReconcileGraphPauseAndRemove(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	serveProject(env, testProjectID, testProjectPath)
	reconcile(t, env)
	storeTestGraph(t, env, "main", sha('d'))
	path := env.Engine.graphPath(testInstance, testProjectPath)

	pause(t, env, testProjectPath, false)
	env.GitLab.Reply(http.MethodDelete, "/projects/7/hooks/31", http.StatusNoContent, nil)
	env.GitLab.Reply(http.MethodDelete, "/projects/7/deploy_tokens/42", http.StatusNoContent, nil)
	reconcile(t, env)
	if _, ok := repoGraph(t, env); !ok {
		t.Fatal("the pause deleted the graph's row")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the pause deleted the graph file: %v", err)
	}

	if found, err := env.Store.RemoveDashboardRepo(env.ctx, testInstance, testProjectPath); err != nil || !found {
		t.Fatalf("RemoveDashboardRepo = %v, %v", found, err)
	}
	reconcile(t, env)
	if _, ok := repoGraph(t, env); ok {
		t.Error("the removal kept the graph's row")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the removal kept the graph file: %v", err)
	}
}

// A graph as graphify 0.9.112 and pergent's converter really write it (of
// internal/kube, at a made-up commit) is taken and stored.
func TestCompleteGraphConverterOutput(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/graph-converted.json")
	if err != nil {
		t.Fatal(err)
	}
	env := graphEnv(t, true)
	id, token := startedBuild(t, env, "main", "0123456789abcdef0123456789abcdef01234567")
	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, b); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
	g, _ := repoGraph(t, env)
	if g.Error != "" || g.Nodes != 225 || g.Edges != 541 {
		t.Errorf("row = %+v", g)
	}
}

// A paused repository keeps its graph: a build that ends while it is paused
// still stores, a queued one is not started (and nothing is deleted), and no
// head check reads the platform.
func TestGraphWhilePaused(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, token := startedBuild(t, env, "main", sha('e'))
	pause(t, env, testProjectPath, false)
	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, testGraphFile(t, sha('e'))); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
	g, ok := repoGraph(t, env)
	if !ok || g.Commit != sha('e') {
		t.Fatalf("after a paused build = %+v, %v; want the new graph stored", g, ok)
	}
	if ok, err := env.Store.QueueGraphBuild(env.ctx, testInstance, testProjectPath, "main", sha('f'), env.Now()); err != nil || !ok {
		t.Fatalf("QueueGraphBuild = %v, %v", ok, err)
	}
	env.Engine.launchGraphs(env.ctx)
	g, ok = repoGraph(t, env)
	if !ok || g.Commit != sha('e') || g.BuildState != store.GraphBuildNone {
		t.Errorf("after a launch while paused = %+v, %v; want the graph kept, the build dropped", g, ok)
	}
	if _, err := os.Stat(env.Engine.graphPath(testInstance, testProjectPath)); err != nil {
		t.Errorf("the file is gone: %v", err)
	}
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	env.Engine.checkGraphHead(env.ctx, testInstance, testProjectPath)
	if n := len(env.GitLab.Requests(http.MethodGet, "/projects/7/repository/commits/main")); n != 0 {
		t.Errorf("a paused repository's head was read %d times", n)
	}
}

// One file is one lock: 2 spellings of a repository have the same file, as they
// have the same lock, and 2 repositories never do.
// [no database]
func TestGraphPath(t *testing.T) {
	t.Parallel()
	e := &Engine{GraphDir: "graphs"}
	if a, b := e.graphPath("main", "acme/widgets"), e.graphPath("main", "Acme/Widgets"); a != b {
		t.Errorf("2 spellings have 2 files: %s and %s", a, b)
	}
	seen := map[string]string{}
	for _, k := range [][2]string{{"main", "acme/widgets"}, {"main", "acme/gadgets"}, {"other", "acme/widgets"},
		{"main/acme", "widgets"}, {"main", "acme/widgets/x"}, {"Main", "acme/widgets"}} {
		path := e.graphPath(k[0], k[1])
		if other, ok := seen[path]; ok {
			t.Errorf("%v has the file of %s", k, other)
		}
		seen[path] = k[0] + " " + k[1]
	}
}

// The lock is asked for right before the new file takes the place of the old
// one: a pod that was stopped for minutes must not replace a newer file.
// [no database]
func TestWriteGraphFileChecksTheLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "graph.json")
	files := func() []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	content := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := writeGraphFile(path, []byte("old"), func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	gone := errors.New("the connection is dead")
	err := writeGraphFile(path, []byte("new"), func() error {
		if n := len(files()); n != 2 {
			t.Errorf("%d files when the lock is checked, want the old one and the written one", n)
		}
		return gone
	})
	if !errors.Is(err, errGraphLockLost) || !errors.Is(err, gone) {
		t.Errorf("writeGraphFile = %v, want that the lock is lost", err)
	}
	if got := content(); got != "old" {
		t.Errorf("the file holds %q, want the old graph", got)
	}
	if got := files(); !slices.Equal(got, []string{"graph.json"}) {
		t.Errorf("files = %v", got)
	}

	if err := writeGraphFile(path, []byte("new"), func() error { return nil }); err != nil || content() != "new" {
		t.Errorf("with the lock = %v, %q", err, content())
	}
	// A file that can't be written is another failure.
	err = writeGraphFile(filepath.Join(dir, "none", "graph.json"), []byte("new"), func() error { return nil })
	if err == nil || errors.Is(err, errGraphLockLost) {
		t.Errorf("in a folder that is not there = %v", err)
	}
}

// Only a file that is not there is missing: a volume that fails for a moment
// must not build every graph again.
// [no database]
func TestGraphFileMissing(t *testing.T) {
	t.Parallel()
	e := &Engine{GraphDir: t.TempDir()}
	if !e.graphFileMissing(testInstance, testProjectPath) {
		t.Error("no file = there, want missing")
	}
	if err := os.WriteFile(e.graphPath(testInstance, testProjectPath), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if e.graphFileMissing(testInstance, testProjectPath) {
		t.Error("a file = missing, want there")
	}
	// The folder is a file, so the read fails in another way.
	e.GraphDir = e.graphPath(testInstance, testProjectPath)
	if e.graphFileMissing(testInstance, testProjectPath) {
		t.Error("a read that fails = missing, want there")
	}
}

// waitForGraphLockWaiter returns once a connection waits for the lock of a
// graph. conn is one to the database of env.
func waitForGraphLockWaiter(t *testing.T, env *testEnv, conn *pgx.Conn) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting bool
		if err := conn.QueryRow(env.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%''graph/''%'
				AND pid <> pg_backend_pid())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing waits for the lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// graphFile is the stored file of acme/widgets, "" for none.
func graphFile(t *testing.T, env *testEnv) string {
	t.Helper()
	b, err := os.ReadFile(env.Engine.graphPath(testInstance, testProjectPath))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// A build that another one replaced while it waited for the lock writes
// nothing: its graph is the older one.
func TestCompleteGraphOfAnOldBuild(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, token := startedBuild(t, env, "main", sha('e'))
	body := testGraphFile(t, sha('e'))
	// Opened first: CompleteGraph does not wait long for the lock.
	conn, err := pgx.Connect(env.ctx, env.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(env.ctx)
	lock, err := env.Store.LockGraph(env.ctx, testInstance, "Acme/Widgets")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()

	type result struct {
		out codegraph.Outcome
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := env.Engine.CompleteGraph(env.ctx, id, token, body)
		done <- result{out, err}
	}()
	// It ends before the database is reset, also when the test fails.
	ended := false
	defer func() {
		if !ended {
			lock.Unlock()
			<-done
		}
	}()
	waitForGraphLockWaiter(t, env, conn)
	env.Engine.failGraph(env.ctx, id, codegraph.MsgTimedOut)
	newID, newToken := startedBuild(t, env, "main", sha('f'))
	lock.Unlock()
	r := <-done
	ended = true
	if r.err != nil || r.out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v; want stored: the Job has nothing to try again", r.out, r.err)
	}
	if graphFile(t, env) != string(testGraphFile(t, sha('d'))) {
		t.Error("the old build wrote its file")
	}
	if g, _ := repoGraph(t, env); g.Commit != sha('d') || g.BuildID != newID || g.BuildState != store.GraphBuildRunning {
		t.Errorf("row = %+v; want the graph from before, and the new build", g)
	}
	if out, err := env.Engine.CompleteGraph(env.ctx, newID, newToken, testGraphFile(t, sha('f'))); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph of the new build = %v, %v", out, err)
	}
	if graphFile(t, env) != string(testGraphFile(t, sha('f'))) {
		t.Error("the new build did not write its file")
	}
}

// Without the lock nothing changes, and the build goes on: the Job posts again.
func TestCompleteGraphWithoutTheLock(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, token := startedBuild(t, env, "main", sha('e'))
	unchanged := func(when string) {
		t.Helper()
		if graphFile(t, env) != string(testGraphFile(t, sha('d'))) {
			t.Errorf("%s: the file changed", when)
		}
		if g, _ := repoGraph(t, env); g.Commit != sha('d') || g.BuildID != id || g.BuildState != store.GraphBuildRunning || g.Error != "" {
			t.Errorf("%s: row = %+v; want the same graph and build", when, g)
		}
	}

	lock, err := env.Store.LockGraph(env.ctx, testInstance, testProjectPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	short, cancel := context.WithTimeout(env.ctx, 2*time.Second)
	defer cancel()
	if _, err := env.Engine.CompleteGraph(short, id, token, testGraphFile(t, sha('e'))); err == nil {
		t.Error("CompleteGraph = nil while another pod holds the lock")
	}
	unchanged("another pod holds the lock")
	lock.Unlock()

	gone := errors.New("the connection is dead")
	if _, err := env.Engine.completeGraphLocked(env.ctx, id, hashToken(token), testGraphFile(t, sha('e')),
		store.StoredGraph{}, func(context.Context) error { return gone }); !errors.Is(err, gone) {
		t.Errorf("with a lost lock = %v, want its error", err)
	}
	unchanged("the lock is lost")

	if out, err := env.Engine.CompleteGraph(env.ctx, id, token, testGraphFile(t, sha('e'))); err != nil || out != codegraph.Stored {
		t.Fatalf("the next post = %v, %v", out, err)
	}
	if graphFile(t, env) != string(testGraphFile(t, sha('e'))) {
		t.Error("the next post did not write the file")
	}
}

// Without the lock the file can be a newer one, so it stays. The row stays too: it
// is what the sweep finds the graph by.
func TestDropGraphWithALostLock(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	env.Engine.dropGraphLocked(env.ctx, testInstance, testProjectPath, func(context.Context) error {
		return errors.New("the connection is dead")
	})
	if graphFile(t, env) == "" {
		t.Error("the file is gone")
	}
	if g, ok := repoGraph(t, env); !ok || g.Commit != sha('d') {
		t.Errorf("row = %+v, %v; want it as it was", g, ok)
	}
}

// What must stop a drop before it deletes anything, with an engine that has no
// store: it would panic when it went on to the row.
// [no database]
func TestDropGraphStopsBeforeTheFile(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*Engine, string) {
		e := &Engine{GraphDir: t.TempDir(), Config: &config.Config{}, Log: slog.New(slog.DiscardHandler)}
		path := e.graphPath(testInstance, testProjectPath)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return e, path
	}
	wantFile := func(t *testing.T, path string) {
		t.Helper()
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the file is gone: %v", err)
		}
	}
	t.Run("the lock is lost", func(t *testing.T) {
		t.Parallel()
		e, path := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // the client went away, which says nothing about the lock
		e.dropGraphLocked(ctx, testInstance, testProjectPath, func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Error("the lock is checked with a context that has ended")
			}
			return errors.New("the connection is dead")
		})
		wantFile(t, path)
	})
	t.Run("the term is over", func(t *testing.T) {
		t.Parallel()
		e, path := setup(t)
		ctx, term, _ := testTerm(t)
		e.dropGraphLocked(ctx, testInstance, testProjectPath, func(context.Context) error {
			term.End()
			return nil
		})
		wantFile(t, path)
	})
	t.Run("the file can't be deleted", func(t *testing.T) {
		t.Parallel()
		e, path := setup(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		// A folder with a file in it.
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		e.dropGraphLocked(context.Background(), testInstance, testProjectPath, func(context.Context) error { return nil })
		wantFile(t, path)
	})
}

// A dashboard client that goes away during the drop does not leave a half of the
// graph behind.
func TestDropGraphOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	id, _ := startedBuild(t, env, "main", sha('e'))
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: kube.GraphJobName(id), Namespace: testNamespace}}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).Create(env.ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	lock, err := env.Store.LockGraph(env.ctx, testInstance, testProjectPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	env.Engine.dropGraphLocked(ctx, testInstance, testProjectPath, func(ctx context.Context) error {
		cancel()
		return lock.Held(ctx)
	})
	if graphFile(t, env) != "" {
		t.Error("the file is still there")
	}
	if g, ok := repoGraph(t, env); ok {
		t.Errorf("the row is still there: %+v", g)
	}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).Get(env.ctx, job.Name, metav1.GetOptions{}); err == nil {
		t.Error("the build Job is still there")
	}
}

// An install that keeps no graphs has no file to lock.
func TestDropGraphWithoutStorage(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	startedBuild(t, env, "main", sha('d'))
	env.Engine.GraphDir = ""
	lock, err := env.Store.LockGraph(env.ctx, testInstance, testProjectPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	env.Engine.DropGraph(env.ctx, testInstance, testProjectPath)
	if g, ok := repoGraph(t, env); ok {
		t.Errorf("the row is still there: %+v; want a drop that asks for no lock", g)
	}
}

// graphRow makes a graph row and a file for project on instance, and gives the
// path of the file.
func graphRow(t *testing.T, env *testEnv, instance, project string) string {
	t.Helper()
	if ok, err := env.Store.TakeGraphCheck(env.ctx, instance, project, env.Now(), time.Minute); err != nil || !ok {
		t.Fatalf("TakeGraphCheck(%s, %s) = %v, %v", instance, project, ok, err)
	}
	path := env.Engine.graphPath(instance, project)
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// graphIsThere reports whether project on instance has its row and its file. One
// without the other fails the test.
func graphIsThere(t *testing.T, env *testEnv, instance, project string) bool {
	t.Helper()
	_, row, err := env.Store.RepoGraph(env.ctx, instance, project)
	if err != nil {
		t.Fatal(err)
	}
	if file := !env.Engine.graphFileMissing(instance, project); file != row {
		t.Errorf("%s on %s: row %v, file %v; want both or none", project, instance, row, file)
	}
	return row
}

// A graph never outlives its switch: the sweep drops what an earlier drop left.
// It never drops a graph because it could not read the switch.
func TestSweepDropsGraphsWithNoSwitch(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	repos := []struct {
		name, instance, project string
		row, on, paused, stays  bool
	}{
		{"on", testInstance, "acme/on", true, true, false, true},
		{"paused", testInstance, "acme/paused", true, true, true, true},
		{"off", testInstance, "acme/off", true, false, false, false},
		{"paused and off", testInstance, "acme/paused-off", true, false, true, false},
		{"removed", testInstance, "acme/removed", false, false, false, false},
		{"on, of an instance this pod does not know yet", "new", "acme/on", true, true, false, true},
		{"of an instance that was removed", "gone", "acme/removed", false, false, false, false},
	}
	for _, r := range repos {
		if r.row {
			dashboardRepo(t, env, store.DashboardRepo{Instance: r.instance, Project: r.project, CreatedBy: "alice"})
			if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, r.instance, r.project, r.on); err != nil {
				t.Fatal(err)
			}
			if _, _, err := env.Store.SetDashboardRepoEnabled(env.ctx, r.instance, r.project, !r.paused); err != nil {
				t.Fatal(err)
			}
		}
		graphRow(t, env, r.instance, r.project)
	}

	ended, cancel := context.WithCancel(env.ctx)
	cancel()
	env.Engine.sweepLeftoverGraphs(ended)
	for _, r := range repos {
		if !graphIsThere(t, env, r.instance, r.project) {
			t.Errorf("%s: dropped by a sweep whose context has ended", r.name)
		}
	}

	env.Engine.sweepGraphs(env.ctx)
	for _, r := range repos {
		if got := graphIsThere(t, env, r.instance, r.project); got != r.stays {
			t.Errorf("%s: the graph is there = %v, want %v\n%s", r.name, got, r.stays, env.Logs())
		}
	}
}

// The switch is read again under the lock: one that went on after the sweep listed
// the graph, and one that can't be read, keep it.
func TestDropLeftoverGraphReadsTheSwitchAgain(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	graphRow(t, env, testInstance, testProjectPath)
	dashboardRepo(t, env, store.DashboardRepo{Instance: "new", Project: testProjectPath, CreatedBy: "alice"})
	if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, "new", testProjectPath, true); err != nil {
		t.Fatal(err)
	}
	graphRow(t, env, "new", testProjectPath)
	if on, _, err := env.Engine.graphOn(env.ctx, "new", testProjectPath); err == nil {
		t.Errorf("graphOn of an instance this pod does not know = %v, nil; want an error", on)
	}
	for _, instance := range []string{testInstance, "new"} {
		env.Engine.dropLeftoverGraph(env.ctx, instance, testProjectPath)
		if !graphIsThere(t, env, instance, testProjectPath) {
			t.Errorf("the graph on %s is gone", instance)
		}
	}
}

// A drop that does not get the lock in time is done by a later sweep.
func TestSweepDropsAGraphThatMissedItsLock(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	storeTestGraph(t, env, "main", sha('d'))
	if _, _, err := env.Store.SetDashboardRepoGraph(env.ctx, testInstance, testProjectPath, false); err != nil {
		t.Fatal(err)
	}
	lock, err := env.Store.LockGraph(env.ctx, testInstance, testProjectPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	short, cancel := context.WithTimeout(env.ctx, time.Second)
	defer cancel()
	env.Engine.DropGraph(short, testInstance, testProjectPath)
	if !graphIsThere(t, env, testInstance, testProjectPath) {
		t.Fatal("the graph is gone while another pod holds its lock")
	}
	if logs := env.Logs(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "tries again") {
		t.Errorf("no warning about the drop:\n%s", logs)
	}
	lock.Unlock()
	env.Engine.sweepGraphs(env.ctx)
	if graphIsThere(t, env, testInstance, testProjectPath) {
		t.Errorf("the sweep left the graph\n%s", env.Logs())
	}
}

// A row whose file is gone is built again: an install that moves its graphs to
// another volume starts with an empty one.
func TestAGraphWithNoFileIsBuiltAgain(t *testing.T) {
	t.Parallel()
	env := graphEnv(t, true)
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	storeTestGraph(t, env, "main", sha('c'))
	check := func() store.RepoGraph {
		t.Helper()
		env.Engine.checkGraphHead(env.ctx, testInstance, testProjectPath)
		g, _ := repoGraph(t, env)
		return g
	}
	if g := check(); g.BuildState != store.GraphBuildNone || !g.CheckedAt.Equal(env.Now()) {
		t.Fatalf("with its file = %+v; want a check and no build", g)
	}

	if err := os.Remove(env.Engine.graphPath(testInstance, testProjectPath)); err != nil {
		t.Fatal(err)
	}
	if g := check(); g.BuildState != store.GraphBuildNone {
		t.Fatalf("right after a check = %+v; want no build", g)
	}
	env.SetNow(env.Now().Add(graphCheckGap))
	g := check()
	if g.BuildState != store.GraphBuildQueued || g.BuildCommit != sha('c') || g.BuildBranch != "main" || g.Commit != sha('c') {
		t.Fatalf("with no file = %+v; want a build of the same commit", g)
	}

	// A build that fails each time does not start again before the gap is over.
	env.Engine.failGraph(env.ctx, g.BuildID, codegraph.MsgFailed)
	if g := check(); g.BuildState != store.GraphBuildNone {
		t.Errorf("right after a failed build = %+v; want no build", g)
	}
	env.SetNow(env.Now().Add(graphCheckGap))
	if g := check(); g.BuildState != store.GraphBuildQueued {
		t.Errorf("a gap later = %+v; want a build", g)
	}

	// The build stores the file, and all is as before.
	b, ok, err := env.Store.ClaimGraphBuild(env.ctx, 1, env.Now().Add(time.Hour))
	if err != nil || !ok {
		t.Fatalf("ClaimGraphBuild = %v, %v", ok, err)
	}
	token, hash, err := mintToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Store.StartGraphJob(env.ctx, b.BuildID, "job", hash, env.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if out, err := env.Engine.CompleteGraph(env.ctx, b.BuildID, token, testGraphFile(t, sha('c'))); err != nil || out != codegraph.Stored {
		t.Fatalf("CompleteGraph = %v, %v", out, err)
	}
	env.SetNow(env.Now().Add(graphCheckGap))
	if g := check(); g.BuildState != store.GraphBuildNone || graphFile(t, env) == "" {
		t.Errorf("after the build = %+v; want the file and no build", g)
	}
}
