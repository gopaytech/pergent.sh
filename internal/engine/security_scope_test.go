package engine

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// Scan categories and Continue in the engine: Start checks the scope and the
// scan image, and queues the categories, the mode and the scan to continue
// from; the launch checks the image again, sets the categories on the Job and
// builds the Continue prior with the changed files.

const (
	scopeImage    = "example.com/pergent-security:v0.15.0"
	scopeOldImage = "example.com/pergent-security:v0.14.0"
	scopeOldText  = `Categories and Continue are off: image tag "v0.14.0" is older than v0.15.0, the first pergent that supports this`
	scopeOtherID  = "00000000-0000-4000-8000-000000000001"
)

// scopeOn gives env a scan image that reads the categories.
func scopeOn(env *testEnv) { env.Engine.SecurityImage = scopeImage }

// scopeEnded queues a scan of acme/widgets at commit, claims it and ends it
// with res (its commit is the scan's).
func scopeEnded(t *testing.T, env *testEnv, commit string, res store.SecurityResult) store.SecurityScan {
	t.Helper()
	sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{
		Instance: testInstance, Project: testProjectPath, ProjectID: testProjectID, Branch: "main", Commit: commit,
		StartedBy: "maya", TimeoutSeconds: 3600,
	}, env.Now())
	if err != nil {
		t.Fatalf("QueueSecurityScan: %v", err)
	}
	if _, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	secFinish(t, env, sc, res)
	return secScan(t, env, sc.ID)
}

// scopeNoScan checks acme/widgets has no queued or running scan.
func scopeNoScan(t *testing.T, env *testEnv) {
	t.Helper()
	if active, err := env.Store.ActiveSecurityScan(env.ctx, testInstance, testProjectPath); err != nil || active != nil {
		t.Errorf("active scan = %+v, %v; want none", active, err)
	}
}

// scopeCancel ends the queued scan sc, so the next start may queue.
func scopeCancel(t *testing.T, env *testEnv, sc store.SecurityScan) {
	t.Helper()
	if _, ok, err := env.Store.RequestSecurityCancel(env.ctx, sc.ID, env.Now()); err != nil || !ok {
		t.Fatalf("cancel = %v, %v", ok, err)
	}
}

// Start checks the scope first, then, after a busy repository, the scan image
// and the scan to continue from; it queues the categories in contract order,
// the mode and the base scan.
func TestSecurityStartScope(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	scopeOn(env)
	refused := func(t *testing.T, err error, want string) {
		t.Helper()
		var r *security.RefusedError
		if !errors.As(err, &r) || r.Reason != want {
			t.Fatalf("RequestSecurityScan = %v; want refused with %q", err, want)
		}
	}
	start := func(categories []string, mode, from string) security.Start {
		s := secMaintainer(testProjectPath)
		s.Categories, s.Mode, s.ContinueFrom = categories, mode, from
		return s
	}

	t.Run("bad key", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, start([]string{"bogus"}, "", ""))
		refused(t, err, `"bogus" is not a category key`)
		scopeNoScan(t, env)
	})
	t.Run("no base", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, start(nil, store.SecurityModeContinue, scopeOtherID))
		if !errors.Is(err, security.ErrNoContinue) {
			t.Fatalf("RequestSecurityScan = %v; want ErrNoContinue", err)
		}
		scopeNoScan(t, env)
	})
	t.Run("categories stored in contract order", func(t *testing.T) {
		sc, err := env.Engine.RequestSecurityScan(env.ctx, start([]string{"obvious", " injection"}, "", ""))
		if err != nil {
			t.Fatalf("RequestSecurityScan: %v\n%s", err, env.Logs())
		}
		if !slices.Equal(sc.Categories, []string{"injection", "obvious"}) || sc.Mode != store.SecurityModeFresh ||
			sc.ContinuedFrom != "" {
			t.Errorf("queued scan categories %v, mode %q, from %q", sc.Categories, sc.Mode, sc.ContinuedFrom)
		}
		scopeCancel(t, env, sc)
	})

	base := scopeEnded(t, env, sha('c'), store.SecurityResult{Status: store.SecurityPartial, SkillCommit: "v1",
		State: map[string]string{"coverage-ledger.json": "{}"}})
	t.Run("continue stored with its base", func(t *testing.T) {
		// The id is matched ignoring case.
		sc, err := env.Engine.RequestSecurityScan(env.ctx, start([]string{"web-auth"}, store.SecurityModeContinue,
			strings.ToUpper(base.ID)))
		if err != nil {
			t.Fatalf("RequestSecurityScan: %v\n%s", err, env.Logs())
		}
		if sc.Mode != store.SecurityModeContinue || sc.ContinuedFrom != base.ID || sc.ContinuedFromNumber != base.Number ||
			!slices.Equal(sc.Categories, []string{"web-auth"}) {
			t.Errorf("queued scan mode %q, from %q (#%d), categories %v; want continue from %s (#%d)", sc.Mode,
				sc.ContinuedFrom, sc.ContinuedFromNumber, sc.Categories, base.ID, base.Number)
		}
		scopeCancel(t, env, sc)
	})
	t.Run("not the base", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, start(nil, store.SecurityModeContinue, scopeOtherID))
		if !errors.Is(err, security.ErrContinueGone) {
			t.Fatalf("RequestSecurityScan = %v; want ErrContinueGone", err)
		}
		scopeNoScan(t, env)
	})

	env.Engine.SecurityImage = scopeOldImage
	if got := env.Engine.ScopeOff(); got != scopeOldText {
		t.Errorf("ScopeOff = %q; want %q", got, scopeOldText)
	}
	t.Run("old image refuses categories", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, start([]string{"injection"}, "", ""))
		refused(t, err, scopeOldText)
		scopeNoScan(t, env)
	})
	t.Run("old image refuses continue", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, start(nil, store.SecurityModeContinue, base.ID))
		refused(t, err, scopeOldText)
		scopeNoScan(t, env)
	})
	t.Run("old image runs a full fresh scan", func(t *testing.T) {
		sc, err := env.Engine.RequestSecurityScan(env.ctx, start(nil, "", ""))
		if err != nil || len(sc.Categories) != 0 || sc.Mode != store.SecurityModeFresh {
			t.Fatalf("RequestSecurityScan = %+v, %v; want a full fresh scan", sc, err)
		}
		scopeCancel(t, env, sc)
	})
	scopeOn(env)
	if got := env.Engine.ScopeOff(); got != "" {
		t.Errorf("ScopeOff with %s = %q; want empty", scopeImage, got)
	}
}

// A scoped scan that waits while the scan image goes back to one that
// ignores the categories fails at launch with the gate's text: it never runs
// as a full scan.
func TestSecurityLaunchScopeGate(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	scopeOn(env)
	base := scopeEnded(t, env, sha('c'), store.SecurityResult{Status: store.SecurityComplete, SkillCommit: "v1",
		State: map[string]string{"coverage-ledger.json": "{}"}})
	for _, c := range []struct {
		name  string
		start security.Start
	}{
		{"categories", security.Start{Instance: testInstance, Project: testProjectPath, Actor: "maya",
			Categories: []string{"injection"}}},
		{"continue", security.Start{Instance: testInstance, Project: testProjectPath, Actor: "maya",
			Mode: store.SecurityModeContinue, ContinueFrom: base.ID}},
	} {
		t.Run(c.name, func(t *testing.T) {
			scopeOn(env)
			sc, err := env.Engine.RequestSecurityScan(env.ctx, c.start)
			if err != nil {
				t.Fatalf("RequestSecurityScan: %v\n%s", err, env.Logs())
			}
			env.Engine.SecurityImage = scopeOldImage
			secLaunch(env)
			got := secScan(t, env, sc.ID)
			if got.State != store.SecurityFailed || got.Reason != scopeOldText {
				t.Errorf("scan = %s %q; want failed with %q", got.State, got.Reason, scopeOldText)
			}
			if secJob(t, env, sc.ID) != nil {
				t.Errorf("a scoped scan got a Job from an image that ignores the categories")
			}
		})
	}
}

// The Job of a scoped scan gets its categories in contract order; a full scan
// gets none.
func TestSecurityLaunchCategoriesEnv(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	scopeOn(env)
	s := secMaintainer(testProjectPath)
	s.Categories = []string{"obvious", "injection"}
	sc, err := env.Engine.RequestSecurityScan(env.ctx, s)
	if err != nil {
		t.Fatalf("RequestSecurityScan: %v\n%s", err, env.Logs())
	}
	secLaunch(env)
	j := secJob(t, env, sc.ID)
	if j == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	if v, ok := secEnvOf(j, "PERGENT_SCAN_CATEGORIES"); !ok || v != "injection,obvious" {
		t.Errorf("PERGENT_SCAN_CATEGORIES = %q, %v; want injection,obvious", v, ok)
	}
	secFinish(t, env, secScan(t, env, sc.ID), store.SecurityResult{Status: store.SecurityFailed, Reason: "test"})

	full, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer(testProjectPath))
	if err != nil {
		t.Fatalf("RequestSecurityScan: %v", err)
	}
	secLaunch(env)
	j = secJob(t, env, full.ID)
	if j == nil {
		t.Fatalf("no Job for the full scan\n%s", env.Logs())
	}
	if v, ok := secEnvOf(j, "PERGENT_SCAN_CATEGORIES"); ok {
		t.Errorf("PERGENT_SCAN_CATEGORIES = %q on a full scan; want none", v)
	}
}

// scopePrior is a prior file as the Job's Secret holds it: the state, and the
// continue key's raw text ("" when the file has none).
type scopePrior struct {
	State    map[string]string
	Continue map[string]json.RawMessage
	HasKey   bool
}

func scopePriorOf(t *testing.T, env *testEnv, id string) scopePrior {
	t.Helper()
	raw := secSecret(t, env, id).Data["prior"]
	var f struct {
		State    map[string]string          `json:"state"`
		Continue map[string]json.RawMessage `json:"continue"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("prior file %q: %v", raw, err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	_, has := keys["continue"]
	return scopePrior{State: f.State, Continue: f.Continue, HasKey: has}
}

// fingerprints are those of the findings in the prior file, in its order.
func (p scopePrior) fingerprints(t *testing.T) []string {
	t.Helper()
	var records []struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal([]byte(p.State["findings.json"]), &records); err != nil {
		t.Fatalf("findings.json %q: %v", p.State["findings.json"], err)
	}
	var fps []string
	for _, r := range records {
		fps = append(fps, r.Fingerprint)
	}
	return fps
}

// The prior file of a Continue scan: the base scan's state with the last
// complete scan's findings merged in, the base's skill commit, and the files
// changed since the base's commit. A compare that fails, may be partial, or
// whose base is not an ancestor gives null (unknown) with the note, never an
// empty list. A Fresh scan's file has no continue key.
func TestSecurityContinuePrior(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	scopeOn(env)
	serveChangedSince(env, "b.go", "d.go")

	// The last complete scan, at another commit, and a newer partial scan at
	// the commit the next scans run on.
	complete := scopeEnded(t, env, sha('a'), store.SecurityResult{Status: store.SecurityComplete, SkillCommit: "v1",
		State: map[string]string{"findings.json": `[{"fingerprint":"fp-a"},{"fingerprint":"fp-b"}]`,
			"coverage-ledger.json": `{"units":"complete"}`}})
	partial := scopeEnded(t, env, sha('c'), store.SecurityResult{Status: store.SecurityPartial, SkillCommit: "v2",
		State: map[string]string{"findings.json": `[{"fingerprint":"fp-b"}]`, "coverage-ledger.json": `{"units":"partial"}`}})

	// launch queues a scan at sha('c') with mode and base, launches it, and
	// ends it failed after the check, so the next one may run and the bases
	// stay as they are.
	launch := func(t *testing.T, mode, from string, check func(t *testing.T, sc store.SecurityScan)) {
		t.Helper()
		sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{
			Instance: testInstance, Project: testProjectPath, ProjectID: testProjectID, Branch: "main", Commit: sha('c'),
			StartedBy: "maya", TimeoutSeconds: 3600, Mode: mode, ContinuedFrom: from,
		}, env.Now())
		if err != nil {
			t.Fatalf("QueueSecurityScan: %v", err)
		}
		secLaunch(env)
		got := secScan(t, env, sc.ID)
		check(t, got)
		if got.State == store.SecurityRunning {
			secFinish(t, env, got, store.SecurityResult{Status: store.SecurityFailed, Reason: "test"})
		}
	}
	// changed checks a Continue's changed_files text and its note.
	changed := func(t *testing.T, sc store.SecurityScan, wantFiles, wantNote string) {
		t.Helper()
		if secJob(t, env, sc.ID) == nil {
			t.Fatalf("no Job: scan %s %q\n%s", sc.State, sc.Reason, env.Logs())
		}
		p := scopePriorOf(t, env, sc.ID)
		if !p.HasKey {
			t.Fatalf("prior file has no continue key")
		}
		if got := string(p.Continue["changed_files"]); got != wantFiles {
			t.Errorf("changed_files = %s; want %s", got, wantFiles)
		}
		if sc.ContinueNote != wantNote {
			t.Errorf("note = %q; want %q", sc.ContinueNote, wantNote)
		}
	}

	t.Run("fresh", func(t *testing.T) {
		launch(t, store.SecurityModeFresh, "", func(t *testing.T, sc store.SecurityScan) {
			if secJob(t, env, sc.ID) == nil {
				t.Fatalf("no Job\n%s", env.Logs())
			}
			p := scopePriorOf(t, env, sc.ID)
			if p.HasKey {
				t.Errorf("a Fresh prior file has a continue key: %v", p.Continue)
			}
			if p.State["coverage-ledger.json"] != `{"units":"complete"}` {
				t.Errorf("state = %v; want the last complete scan's", p.State)
			}
			if sc.ContinueNote != "" {
				t.Errorf("note = %q; want none", sc.ContinueNote)
			}
		})
	})
	t.Run("same commit", func(t *testing.T) {
		before := len(env.GitLab.Requests(http.MethodGet, mergeBaseRoute()))
		launch(t, store.SecurityModeContinue, partial.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `[]`, "")
			if got := string(scopePriorOf(t, env, sc.ID).Continue["skill_commit"]); got != `"v2"` {
				t.Errorf("skill_commit = %s; want the base's", got)
			}
		})
		if after := len(env.GitLab.Requests(http.MethodGet, mergeBaseRoute())); after != before {
			t.Errorf("%d merge base requests for the same commit; want none", after-before)
		}
	})
	t.Run("changed", func(t *testing.T) {
		launch(t, store.SecurityModeContinue, complete.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `["b.go","d.go"]`, "")
		})
	})
	t.Run("merge base fails", func(t *testing.T) {
		env.GitLab.Reply(http.MethodGet, mergeBaseRoute(), http.StatusInternalServerError, `{"message":"down"}`)
		defer serveChangedSince(env, "b.go", "d.go")
		launch(t, store.SecurityModeContinue, complete.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `null`, security.NoteChangedUnknown)
		})
	})
	t.Run("partial", func(t *testing.T) {
		env.GitLab.Reply(http.MethodGet, comparePath(), http.StatusOK, map[string]any{"compare_timeout": true,
			"diffs": []fileDiff{{OldPath: "b.go", NewPath: "b.go", Diff: "@@ -1 +1 @@\n-a\n+b\n"}}})
		defer serveChangedSince(env, "b.go", "d.go")
		launch(t, store.SecurityModeContinue, complete.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `null`, security.NoteChangedUnknown)
		})
	})
	t.Run("not ancestor", func(t *testing.T) {
		env.GitLab.Reply(http.MethodGet, mergeBaseRoute(), http.StatusOK, map[string]string{"id": sha('9')})
		defer serveChangedSince(env, "b.go", "d.go")
		launch(t, store.SecurityModeContinue, complete.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `null`, security.NoteChangedUnknown)
		})
	})
	t.Run("empty compare", func(t *testing.T) {
		// Different commits, and a compare that succeeds with no file: the
		// list is known and empty, not unknown.
		serveChangedSince(env)
		defer serveChangedSince(env, "b.go", "d.go")
		launch(t, store.SecurityModeContinue, complete.ID, func(t *testing.T, sc store.SecurityScan) {
			changed(t, sc, `[]`, "")
		})
	})
	t.Run("merged findings", func(t *testing.T) {
		launch(t, store.SecurityModeContinue, partial.ID, func(t *testing.T, sc store.SecurityScan) {
			if secJob(t, env, sc.ID) == nil {
				t.Fatalf("no Job\n%s", env.Logs())
			}
			p := scopePriorOf(t, env, sc.ID)
			if fps := p.fingerprints(t); !slices.Equal(fps, []string{"fp-b", "fp-a"}) {
				t.Errorf("findings = %v; want the base's, then the last complete scan's missing ones", fps)
			}
			if p.State["coverage-ledger.json"] != `{"units":"partial"}` {
				t.Errorf("ledger = %q; want the base's", p.State["coverage-ledger.json"])
			}
		})
	})
	t.Run("lost", func(t *testing.T) {
		failed := scopeEnded(t, env, sha('c'), store.SecurityResult{Status: store.SecurityFailed, Reason: "test"})
		launch(t, store.SecurityModeContinue, failed.ID, func(t *testing.T, sc store.SecurityScan) {
			if sc.State != store.SecurityFailed || sc.Reason != msgSecurityContinueLost {
				t.Errorf("scan = %s %q; want failed with %q", sc.State, sc.Reason, msgSecurityContinueLost)
			}
			if secJob(t, env, sc.ID) != nil {
				t.Errorf("a Continue with no state to continue from got a Job")
			}
		})
	})
}
