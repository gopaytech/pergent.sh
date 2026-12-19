package engine

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// lead makes the environment the leader in the database and returns a context
// with its term.
func (e *testEnv) lead(t *testing.T) (context.Context, *lease.Term) {
	t.Helper()
	sent := time.Now()
	gen, ok, err := e.Store.AcquireLease(e.ctx, "test-pod", time.Hour)
	if err != nil || !ok {
		t.Fatalf("AcquireLease = %v, %v", ok, err)
	}
	term := lease.NewTerm("test-pod", gen, sent, time.Hour)
	return lease.With(e.ctx, term), term
}

// parsePackage parses the files of internal/name that are not tests, by
// "name/file.go".
func parsePackage(t *testing.T, name string) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", name, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset, files := token.NewFileSet(), map[string]*ast.File{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[name+"/"+filepath.Base(p)] = f
	}
	if len(files) == 0 {
		t.Fatalf("no source files in internal/%s", name)
	}
	return fset, files
}

// importedAs is the name f uses for the package at path, or "".
func importedAs(f *ast.File, path string) string {
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err != nil || p != path {
			continue
		}
		if im.Name != nil {
			return im.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// selects says whether n is pkg.name for one of names.
func selects(n ast.Node, pkg string, names ...string) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok || pkg == "" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != pkg {
		return false
	}
	for _, name := range names {
		if sel.Sel.Name == name {
			return true
		}
	}
	return false
}

// A context made from nothing has no term, so what runs on it goes on after the
// pod lost the lease. The two uses that are allowed are shared by callers with
// and without a term.
func TestNoBackgroundContextInTheEngine(t *testing.T) {
	got := map[string]int{}
	for _, pkg := range []string{"engine", "substrate", "kube"} {
		_, files := parsePackage(t, pkg)
		for name, f := range files {
			ctxName := importedAs(f, "context")
			ast.Inspect(f, func(n ast.Node) bool {
				if selects(n, ctxName, "Background", "TODO") {
					got[name]++
				}
				return true
			})
		}
	}
	want := map[string]int{"engine/attention.go": 1, "substrate/client.go": 1}
	if !maps.Equal(got, want) {
		t.Errorf("context.Background and context.TODO are used in %v, want only %v: take the caller's context, which carries the term", got, want)
	}
}

// Each request of these packages must go through lease.Do, which checks the
// term. A sync.Once has a Do too: it takes a function literal, and no
// http.Client does.
func TestNoDirectHTTPRequestInTheEngine(t *testing.T) {
	guarded := map[string]int{}
	for _, pkg := range []string{"gitlab", "github", "engine"} {
		fset, files := parsePackage(t, pkg)
		for _, f := range files {
			leaseName := importedAs(f, "github.com/gopaytech/pergent.sh/internal/lease")
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Do" {
					return true
				}
				if selects(sel, leaseName, "Do") {
					guarded[pkg]++
					return true
				}
				if len(call.Args) == 1 {
					if _, once := call.Args[0].(*ast.FuncLit); once {
						return true
					}
				}
				t.Errorf("%s: a direct Do: use lease.Do, so that a pod that lost the lease sends nothing", fset.Position(call.Pos()))
				return true
			})
		}
		if guarded[pkg] == 0 {
			t.Errorf("internal/%s: no lease.Do found, so the test proves nothing", pkg)
		}
	}
}

// A token that GitLab made and the store refused is revoked, also when the pod
// may do nothing else any more.
func TestAnUnstoredDeployTokenIsRevokedAfterTheTerm(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"term", "shutdown"} {
		t.Run(how, func(t *testing.T) {
			env := newTestEnv(t)
			env.SeedProject(func(p *store.Project) { p.DeployTokenExpiresAt = env.Now().Add(24 * time.Hour) })
			serveProject(env, testProjectID, testProjectPath)

			ctx, cancel := context.WithCancel(env.ctx)
			defer cancel()
			stop, want := func() { cancel() }, context.Canceled
			if how == "term" {
				var term *lease.Term
				ctx, term = env.lead(t)
				stop, want = term.End, lease.ErrNotLeader
			}
			env.GitLab.Handle(http.MethodPost, "/projects/7/deploy_tokens", func(w http.ResponseWriter, _ *http.Request) {
				stop()
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":42,"username":"` + newDeployUser + `","token":"` + newDeployToken + `"}`))
			})
			env.GitLab.Reply(http.MethodDelete, "/projects/7/deploy_tokens/42", http.StatusNoContent, nil)

			if err := env.Engine.Reconcile(ctx); !errors.Is(err, want) {
				t.Fatalf("Reconcile = %v; want %v", err, want)
			}

			reqs := env.GitLab.Requests("", "")
			created := -1
			for i, r := range reqs {
				if r.Method == http.MethodPost && r.Path == "/projects/7/deploy_tokens" {
					created = i
				}
			}
			if created < 0 {
				t.Fatal("no deploy token was created, so the test proves nothing")
			}
			after := reqs[created+1:]
			if len(after) != 1 || after[0].Method != http.MethodDelete || after[0].Path != "/projects/7/deploy_tokens/42" {
				t.Errorf("after the create GitLab got %+v; want only the DELETE of the new token", after)
			}
			if p, _ := project(t, env, testProjectID); p.DeployTokenID != 12 {
				t.Errorf("project token id = %d, want the old 12 kept", p.DeployTokenID)
			}
			if strings.Contains(env.Logs(), newDeployToken) {
				t.Errorf("the token reached the log:\n%s", env.Logs())
			}
		})
	}
}

// onLog runs do when a line with this message is logged.
type onLog struct {
	slog.Handler
	message string
	do      func()
}

func (h onLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.message {
		h.do()
	}
	return h.Handler.Handle(ctx, r)
}

// A token that the store has just replaced is revoked, also when the pod may do
// nothing else any more: the store has forgotten it.
func TestAReplacedDeployTokenIsRevokedAfterTheTerm(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"term", "shutdown"} {
		t.Run(how, func(t *testing.T) {
			env := newTestEnv(t)
			env.SeedProject(func(p *store.Project) { p.DeployTokenExpiresAt = env.Now().Add(24 * time.Hour) })
			serveProject(env, testProjectID, testProjectPath)
			env.GitLab.Reply(http.MethodDelete, "/projects/7/deploy_tokens/12", http.StatusNoContent, nil)
			ctx, cancel := context.WithCancel(env.ctx)
			defer cancel()
			stop := func() { cancel() }
			if how == "term" {
				var term *lease.Term
				ctx, term = env.lead(t)
				stop = term.End
			}
			stopped := false
			// The line comes between the store of the new token and the revoke.
			env.Engine.Log = slog.New(onLog{env.Engine.Log.Handler(), "deploy token created", func() { stopped = true; stop() }})

			_ = env.Engine.Reconcile(ctx) // what comes after the end is cut off

			if !stopped {
				t.Fatalf("no deploy token was created, so the test proves nothing:\n%s", env.Logs())
			}
			if p, _ := project(t, env, testProjectID); p.DeployTokenID != newDeployTokenID {
				t.Fatalf("project token id = %d, want the new one", p.DeployTokenID)
			}
			if n := len(env.GitLab.Requests(http.MethodDelete, "/projects/7/deploy_tokens/12")); n != 1 {
				t.Errorf("the old token was revoked %d times, want once", n)
			}
		})
	}
}

// The revoke of such a token is sent after the term and in a shutdown.
// [no database]
func TestRevokeUnknownTokenGoesOnAfterTheTerm(t *testing.T) {
	t.Parallel()
	for name, end := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			revoked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/projects/7/deploy_tokens/12") {
					revoked++
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			gl := gitlab.New(srv.URL, "t", srv.Client())
			ctx, term, cancel := testTerm(t)
			end(term, cancel)
			if err := gl.DeleteDeployToken(ctx, 7, 12); err == nil || revoked != 0 {
				t.Fatalf("the plain delete: %v, sent %d times; want it refused, or the test proves nothing", err, revoked)
			}

			if err := revokeUnknownToken(ctx, gl, 7, 12); err != nil || revoked != 1 {
				t.Errorf("revoke = %v, sent %d times; want it sent once", err, revoked)
			}
		})
	}
}
