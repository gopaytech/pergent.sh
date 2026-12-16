package engine

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// The create of a deploy token goes on when the term ends or the pod stops
// while GitLab answers: cut off, the token would live with an ID nobody knows.
func TestTheCreateOfADeployTokenFinishes(t *testing.T) {
	for _, how := range []string{"term", "shutdown"} {
		t.Run(how, func(t *testing.T) {
			gl := newFakeGitLab(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := cancel
			if how == "term" {
				term := lease.NewTerm("a", 1, time.Now(), time.Hour)
				ctx = lease.With(ctx, term)
				stop = func() { term.End(); cancel() }
			}
			gl.Handle(http.MethodPost, "/projects/7/deploy_tokens", func(w http.ResponseWriter, _ *http.Request) {
				stop()
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":42,"username":"u","token":"` + newDeployToken + `"}`))
			})
			dt, err := createDeployToken(ctx, gl.Client("t"), 7, time.Now())
			if err != nil || dt.ID != 42 || dt.Token != newDeployToken {
				t.Fatalf("createDeployToken = %+v, %v; want the token GitLab made", dt, err)
			}

			// Once it is over, no create starts.
			_, err = createDeployToken(ctx, gl.Client("t"), 7, time.Now())
			want := context.Canceled
			if how == "term" {
				want = lease.ErrNotLeader
			}
			if !errors.Is(err, want) {
				t.Errorf("createDeployToken after the end = %v; want %v", err, want)
			}
			if n := len(gl.Requests(http.MethodPost, "")); n != 1 {
				t.Errorf("%d creates were sent, want 1", n)
			}
		})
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
