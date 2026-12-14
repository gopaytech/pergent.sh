package store

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/security/category"
)

// The SQL copy of the category map gives the same key as the Go map: for
// every rule of the category package's TestOf table, and for each rule of
// the spec table.
func TestSecurityCategorySQLMatchesGo(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	rules := []string{
		// The category package's TestOf table.
		"ATTACK-CLASSES.md#Injection",
		"  attack-classes.md#INJECTION\t",
		"ATTACK-CLASSES.md#Chained vulnerabilities and trust boundaries",
		"ATTACK-CLASSES.md#Chained vulnerabilities",
		"ATTACK-CLASSES.md# Injection",
		"ATTACK-CLASSES.md#Wildcard",
		"ATTACK-CLASSES.md",
		"CLIENT-SIDE.md#XSS",
		"client-side.md",
		"\vAI-AND-LLM.md#prompt\n",
		"MEMORY-SAFETY-AND-BINARY.md#",
		"security-audit",
		"injection",
		"",
		"\u212aey",                         // a Kelvin sign, not an ASCII K
		"ATTAC\u212a-CLASSES.md#Injection", // a Kelvin sign, not an ASCII K
		// The spec table: the 8 core rules and a rule of each of the 10 files.
		"ATTACK-CLASSES.md#Access control",
		"ATTACK-CLASSES.md#Resource and file handling",
		"ATTACK-CLASSES.md#Cryptography and secrets",
		"ATTACK-CLASSES.md#Business logic",
		"ATTACK-CLASSES.md#Feature abuse and data leakage",
		"ATTACK-CLASSES.md#Obvious things",
		"WEB-PROTOCOL-AND-AUTH.md#Session fixation",
		"CLOUD-AND-DEPLOYMENT.md#Public bucket",
		"SUPPLY-CHAIN-AND-RELEASE.md#Unpinned action",
		"AI-AND-LLM.md#Prompt injection",
		"DATA-ISOLATION-AND-LIFECYCLE.md#Tenant leak",
		"PROTOCOLS-RPC-AND-MESSAGING.md#Replay",
		"RESOURCE-EXHAUSTION-AND-AVAILABILITY.md#Unbounded read",
		"MEMORY-SAFETY-AND-BINARY.md#Use after free",
		"DESKTOP-MOBILE-AND-LOCAL-IPC.md#Open socket",
		"desktop-mobile-and-local-ipc.md#a#b",
		" \f\r\nWEB-PROTOCOL-AND-AUTH.md \v",
	}
	for _, rule := range rules {
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT security_category($1)`, rule).Scan(&got); err != nil {
			t.Fatalf("security_category(%q): %v", rule, err)
		}
		if want := category.Of(rule); got != want {
			t.Errorf("security_category(%q) = %q; category.Of = %q", rule, got, want)
		}
	}
}

// A database of the previous release gets the new columns: its scan is a
// full, fresh scan that continues from none, its finding gets the category
// of its rule, and the previous release still inserts both after it.
func TestScanScopeMigration(t *testing.T) {
	s := newStoreAt(t, 56)
	runInsert := `INSERT INTO runs (instance, project_id, mr_iid, head_sha, kind, state, usage_recorded)
		VALUES ('', 0, nextval('security_scan_numbers'), '', 'scan', 'superseded', true) RETURNING id::text`
	scanInsert := `INSERT INTO security_scans (id, run_id, number, instance, project, branch, commit, state, queued_at,
			timeout_seconds)
		VALUES (gen_random_uuid(), $1::uuid, $2, 'main', 'acme/api', 'main', $3, 'complete', $4, 3600)
		RETURNING id::text`
	findingInsert := `INSERT INTO security_findings (instance, project, fingerprint, state, rule_id, severity,
			first_scan_id, last_scan_id, updated_at)
		VALUES ('main', 'acme/api', $1, 'open', 'ATTACK-CLASSES.md#Injection', 'high', $2::uuid, $2::uuid, $3)
		RETURNING id`
	insertScan := func(t *testing.T, number int) string {
		t.Helper()
		var runID, scanID string
		if err := s.pool.QueryRow(ctx, runInsert).Scan(&runID); err != nil {
			t.Fatalf("carrier run: %v", err)
		}
		if err := s.pool.QueryRow(ctx, scanInsert, runID, number, secCommit, t0).Scan(&scanID); err != nil {
			t.Fatalf("security scan: %v", err)
		}
		return scanID
	}
	oldScan := insertScan(t, 1)
	var oldFinding int64
	if err := s.pool.QueryRow(ctx, findingInsert, "A", oldScan, t0).Scan(&oldFinding); err != nil {
		t.Fatalf("security finding: %v", err)
	}

	// This release's code reads the columns of the later migrations too (0062
	// adds the runner).
	applyUpTo(t, s, math.MaxInt)

	full := func(t *testing.T, id string) {
		t.Helper()
		sc, err := s.SecurityScan(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if sc.Categories == nil || len(sc.Categories) != 0 || sc.Mode != SecurityModeFresh || sc.ContinuedFrom != "" ||
			sc.ContinuedFromNumber != 0 || sc.ContinueNote != "" {
			t.Errorf("scan = categories %#v, mode %q, continued from %q (%d), note %q; want {}, fresh, none, \"\"",
				sc.Categories, sc.Mode, sc.ContinuedFrom, sc.ContinuedFromNumber, sc.ContinueNote)
		}
	}
	t.Run("old scan", func(t *testing.T) { full(t, oldScan) })
	t.Run("old finding", func(t *testing.T) {
		f, found, err := s.SecurityFinding(ctx, "main", "acme/api", oldFinding)
		if err != nil || !found || f.Category != "injection" {
			t.Errorf("old finding = category %q, %v, %v; want injection", f.Category, found, err)
		}
	})
	t.Run("previous release inserts", func(t *testing.T) {
		full(t, insertScan(t, 2))
		// The previous release does not set the category: its new finding
		// keeps the default until a scan of this release reports it again.
		var id int64
		if err := s.pool.QueryRow(ctx, findingInsert, "B", oldScan, t0).Scan(&id); err != nil {
			t.Fatalf("previous release's finding insert after every migration: %v", err)
		}
		f, found, err := s.SecurityFinding(ctx, "main", "acme/api", id)
		if err != nil || !found || f.Category != category.Other {
			t.Errorf("new old-style finding = category %q, %v, %v; want other", f.Category, found, err)
		}
	})
}

// A scan queued with categories, Continue and a base reads them back, with
// the base's number; a plain request is a full, fresh scan; the job start
// stores the note.
func TestSecurityScanScopeColumns(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	base := queueSecurity(t, s, scanRequest("main", "acme/api"), t0)
	if len(base.Categories) != 0 || base.Mode != SecurityModeFresh || base.ContinuedFrom != "" ||
		base.ContinuedFromNumber != 0 || base.ContinueNote != "" {
		t.Errorf("plain scan = categories %v, mode %q, continued from %q (%d), note %q; want a full, fresh scan",
			base.Categories, base.Mode, base.ContinuedFrom, base.ContinuedFromNumber, base.ContinueNote)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET state = 'partial' WHERE id = $1::uuid`, base.ID); err != nil {
		t.Fatal(err)
	}

	q := scanRequest("main", "acme/api")
	q.Categories, q.Mode, q.ContinuedFrom = []string{"injection", "obvious"}, SecurityModeContinue, base.ID
	queued := queueSecurity(t, s, q, t0.Add(time.Minute))
	check := func(t *testing.T, sc SecurityScan) {
		t.Helper()
		if !slices.Equal(sc.Categories, []string{"injection", "obvious"}) || sc.Mode != SecurityModeContinue ||
			sc.ContinuedFrom != base.ID || sc.ContinuedFromNumber != base.Number || sc.ContinueNote != "" {
			t.Errorf("scan = categories %v, mode %q, continued from %q (%d), note %q; want [injection obvious], continue, %s (%d)",
				sc.Categories, sc.Mode, sc.ContinuedFrom, sc.ContinuedFromNumber, sc.ContinueNote, base.ID, base.Number)
		}
	}
	t.Run("queued", func(t *testing.T) { check(t, queued) })
	t.Run("read back", func(t *testing.T) {
		sc, err := s.SecurityScan(ctx, queued.ID)
		if err != nil {
			t.Fatal(err)
		}
		check(t, sc)
		list, err := s.SecurityScans(ctx, "main", "acme/api", 1)
		if err != nil || len(list) != 1 {
			t.Fatalf("SecurityScans = %+v, %v", list, err)
		}
		check(t, list[0])
	})
	t.Run("job start note", func(t *testing.T) {
		if _, ok, err := s.ClaimSecurityScan(ctx, 1, t0, t0.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		note := "the changed files are unknown: nothing was skipped"
		if err := s.StartSecurityJob(ctx, queued.ID, SecurityJobStart{Runner: RunnerKubernetes, JobName: "pergent-security-2",
			TokenHash: hash("tok"), Deadline: t0.Add(3 * time.Hour), ContinueNote: note}); err != nil {
			t.Fatalf("StartSecurityJob: %v", err)
		}
		sc, err := s.SecurityScan(ctx, queued.ID)
		if err != nil || sc.ContinueNote != note || sc.JobName != "pergent-security-2" {
			t.Errorf("started scan = note %q, job %q, %v; want the note", sc.ContinueNote, sc.JobName, err)
		}
	})
}

// The Continue base is the newest complete or partial scan that keeps its
// state: not a failed scan, and not one whose state was pruned.
// SecurityScanState reads a scan's state.
func TestSecurityContinueBase(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	base := func(t *testing.T) *SecurityScan {
		t.Helper()
		sc, err := s.ContinueBase(ctx, "main", "ACME/api")
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	is := func(t *testing.T, want SecurityScan) {
		t.Helper()
		if got := base(t); got == nil || got.ID != want.ID {
			t.Errorf("ContinueBase = %+v; want scan %d", got, want.Number)
		}
	}

	t.Run("none", func(t *testing.T) {
		if got := base(t); got != nil {
			t.Errorf("ContinueBase with no scan = %+v; want nil", got)
		}
	})
	partial := r.run(t, secResult(SecurityPartial, "aaa"))
	t.Run("a partial newest", func(t *testing.T) { is(t, partial) })
	r.run(t, secResult(SecurityFailed, "aaa"))
	t.Run("a failed scan after it", func(t *testing.T) { is(t, partial) })
	complete := r.run(t, secResult(SecurityComplete, "aaa"))
	t.Run("a complete scan after that", func(t *testing.T) { is(t, complete) })
	t.Run("another repository", func(t *testing.T) {
		if sc, err := s.ContinueBase(ctx, "main", "acme/web"); err != nil || sc != nil {
			t.Errorf("ContinueBase of another repository = %+v, %v; want nil", sc, err)
		}
	})

	t.Run("state", func(t *testing.T) {
		state, found, err := s.SecurityScanState(ctx, complete.ID)
		if err != nil || !found || len(state) != 1 || state["plan.md"] != SecurityComplete {
			t.Errorf("SecurityScanState = %v, %v, %v; want the complete scan's state", state, found, err)
		}
		for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
			if state, found, err := s.SecurityScanState(ctx, id); err != nil || found || state != nil {
				t.Errorf("SecurityScanState(%s) = %v, %v, %v; want none", id, state, found, err)
			}
		}
	})

	if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET state_files = NULL WHERE id = $1::uuid`, complete.ID); err != nil {
		t.Fatal(err)
	}
	t.Run("a pruned scan is skipped", func(t *testing.T) { is(t, partial) })
	t.Run("a pruned scan has no state", func(t *testing.T) {
		if state, found, err := s.SecurityScanState(ctx, complete.ID); err != nil || found || state != nil {
			t.Errorf("SecurityScanState of a pruned scan = %v, %v, %v; want none", state, found, err)
		}
	})
}

// A finding takes the category of its rule each time a scan reports it,
// and the filter lists by category.
func TestSecurityFindingCategory(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	res := secResult(SecurityComplete, "aaa", "A", "B")
	res.Findings[0].RuleID = "CLIENT-SIDE.md#XSS"
	res.Findings[1].RuleID = "security-audit"
	r.run(t, res)
	if got := r.findings(t)["A"].Category; got != "client-side" {
		t.Errorf("A's category = %q; want client-side", got)
	}
	if got := r.findings(t)["B"].Category; got != category.Other {
		t.Errorf("B's category = %q; want other", got)
	}

	res.Findings[0].RuleID = "ATTACK-CLASSES.md#Injection"
	r.run(t, res)
	if got := r.findings(t)["A"].Category; got != "injection" {
		t.Errorf("A's category reported again = %q; want injection", got)
	}

	for _, c := range []struct {
		category string
		want     []string
	}{
		{"injection", []string{"A"}},
		{"other", []string{"B"}},
		{"client-side", nil},
	} {
		t.Run(c.category, func(t *testing.T) {
			rows, _, err := s.SecurityFindings(ctx, "main", "acme/api", SecurityFindingFilter{Category: c.category})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range rows {
				got = append(got, f.Fingerprint)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("SecurityFindings(category %s) = %v; want %v", c.category, got, c.want)
			}
		})
	}
}

// scopeRules gives each test fingerprint a rule: A and X are injection, B
// is other, C and D are client-side.
var scopeRules = map[string]string{
	"A": "ATTACK-CLASSES.md#Injection",
	"X": "ATTACK-CLASSES.md#Injection",
	"B": "security-audit",
	"C": "CLIENT-SIDE.md#XSS",
	"D": "CLIENT-SIDE.md#Open redirect",
}

// scopeResult is secResult with the rules of scopeRules.
func scopeResult(status, skill string, fps ...string) SecurityResult {
	res := secResult(status, skill, fps...)
	for i := range res.Findings {
		res.Findings[i].RuleID = scopeRules[res.Findings[i].Fingerprint]
	}
	return res
}

// scoped is a request of the repository r for a fresh scan of categories.
func (r *secRepo) scoped(categories ...string) SecurityScanRequest {
	q := scanRequest(r.instance, r.project)
	q.Categories = categories
	return q
}

// states returns the state of each fingerprint, "" when there is no such
// finding.
func (r *secRepo) states(t *testing.T, fps ...string) []string {
	t.Helper()
	all := r.findings(t)
	out := make([]string, len(fps))
	for i, fp := range fps {
		out[i] = all[fp].State
	}
	return out
}

// Only a complete scan fixes. A full scan fixes every open finding it did
// not find, other included. A scoped scan fixes only the open findings of
// its categories, also when it reported a finding of another category.
func TestSecurityFixedRuleScoped(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	want := func(t *testing.T, r *secRepo, sc SecurityScan, fixed int, fps []string, states ...string) {
		t.Helper()
		if sc.SkillUpdated || sc.FixedCount != fixed {
			t.Errorf("scan %d = skill updated %v, fixed %d; want false, %d", sc.Number, sc.SkillUpdated, sc.FixedCount,
				fixed)
		}
		if got := r.states(t, fps...); !slices.Equal(got, states) {
			t.Errorf("states of %v = %v; want %v", fps, got, states)
		}
	}

	t.Run("full fixes other", func(t *testing.T) {
		r := newSecRepo(s, "acme/full")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A", "B"))
		sc := r.run(t, scopeResult(SecurityComplete, "aaa"))
		want(t, r, sc, 2, []string{"A", "B"}, FindingFixed, FindingFixed)
		if b := r.findings(t)["B"]; b.Category != category.Other || b.FixedScanID == nil || *b.FixedScanID != sc.ID {
			t.Errorf("B = category %q, fixed by %v; want other, fixed by scan %d", b.Category, b.FixedScanID, sc.Number)
		}
	})

	t.Run("scoped fixes in scope", func(t *testing.T) {
		r := newSecRepo(s, "acme/in-scope")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A", "C"))
		sc := r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa"))
		if !slices.Equal(sc.Categories, []string{"injection"}) {
			t.Fatalf("scan categories = %v; want [injection]", sc.Categories)
		}
		want(t, r, sc, 1, []string{"A", "C"}, FindingFixed, FindingOpen)
		f := r.findings(t)
		if a := f["A"]; a.FixedScanID == nil || *a.FixedScanID != sc.ID {
			t.Errorf("A fixed by %v; want scan %d", a.FixedScanID, sc.Number)
		}
		if c := f["C"]; c.FixedScanID != nil || !slices.Equal(r.events(t, c.ID), []string{"found"}) {
			t.Errorf("C = fixed by %v, events %v; want no fix, [found]", c.FixedScanID, r.events(t, c.ID))
		}
	})

	t.Run("scoped never fixes other", func(t *testing.T) {
		r := newSecRepo(s, "acme/other")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A", "B"))
		sc := r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa"))
		want(t, r, sc, 1, []string{"A", "B"}, FindingFixed, FindingOpen)
	})

	t.Run("out of scope found", func(t *testing.T) {
		r := newSecRepo(s, "acme/out-of-scope")
		sc := r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa", "D"))
		if d := r.findings(t)["D"]; d.State != FindingOpen || d.Category != "client-side" {
			t.Errorf("D = %s, category %q; want open, client-side", d.State, d.Category)
		}
		sc = r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa"))
		want(t, r, sc, 0, []string{"D"}, FindingOpen)
	})

	t.Run("partial scoped", func(t *testing.T) {
		r := newSecRepo(s, "acme/partial")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A", "C"))
		sc := r.runWith(t, r.scoped("injection", "client-side"), scopeResult(SecurityPartial, "aaa"))
		want(t, r, sc, 0, []string{"A", "C"}, FindingOpen, FindingOpen)
	})

	t.Run("complete continue", func(t *testing.T) {
		r := newSecRepo(s, "acme/continue")
		base := r.run(t, scopeResult(SecurityComplete, "aaa", "A"))
		q := r.scoped("injection")
		q.Mode, q.ContinuedFrom = SecurityModeContinue, base.ID
		sc := r.runWith(t, q, scopeResult(SecurityComplete, "aaa", "A"))
		if sc.Mode != SecurityModeContinue || sc.ContinuedFrom != base.ID {
			t.Fatalf("scan = mode %q, continued from %q; want continue from %s", sc.Mode, sc.ContinuedFrom, base.ID)
		}
		want(t, r, sc, 0, []string{"A"}, FindingOpen)
	})
}

// The skill baseline is the last complete full scan with a skill. A scoped
// scan with another skill is SkillUpdated and fixes nothing, and it is not a
// baseline: the next full scan with the new skill is SkillUpdated too. The
// last complete scan with a skill of any scope counts too: with no complete
// full scan, and when a scan returns to the full scan's skill after a scoped
// scan with another one.
func TestSecuritySkillBaselineFull(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	t.Run("full baseline", func(t *testing.T) {
		r := newSecRepo(s, "acme/api")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A"))
		for _, c := range []struct {
			name    string
			q       SecurityScanRequest
			updated bool
			fixed   int
			state   string
		}{
			{"scoped with a new skill", r.scoped("injection"), true, 0, FindingOpen},
			{"full with the new skill", scanRequest(r.instance, r.project), true, 0, FindingOpen},
			{"full with the same skill again", scanRequest(r.instance, r.project), false, 1, FindingFixed},
		} {
			sc := r.runWith(t, c.q, scopeResult(SecurityComplete, "bbb"))
			if sc.SkillUpdated != c.updated || sc.FixedCount != c.fixed {
				t.Errorf("%s: scan %d = skill updated %v, fixed %d; want %v, %d", c.name, sc.Number, sc.SkillUpdated,
					sc.FixedCount, c.updated, c.fixed)
			}
			if got := r.states(t, "A"); got[0] != c.state {
				t.Errorf("%s: A = %s; want %s", c.name, got[0], c.state)
			}
		}
	})

	t.Run("no full scan", func(t *testing.T) {
		r := newSecRepo(s, "acme/scoped-only")
		r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa", "A"))
		sc := r.run(t, scopeResult(SecurityComplete, "bbb"))
		if !sc.SkillUpdated || sc.FixedCount != 0 {
			t.Errorf("full scan with a new skill = skill updated %v, fixed %d; want true, 0", sc.SkillUpdated,
				sc.FixedCount)
		}
		if got := r.states(t, "A"); got[0] != FindingOpen {
			t.Errorf("A = %s; want open", got[0])
		}
	})

	t.Run("back to the full scan's skill", func(t *testing.T) {
		r := newSecRepo(s, "acme/rollback")
		r.run(t, scopeResult(SecurityComplete, "aaa", "A"))
		r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "bbb", "X"))
		sc := r.runWith(t, r.scoped("injection"), scopeResult(SecurityComplete, "aaa", "A"))
		if !sc.SkillUpdated || sc.FixedCount != 0 {
			t.Errorf("scoped scan back on skill aaa = skill updated %v, fixed %d; want true, 0", sc.SkillUpdated,
				sc.FixedCount)
		}
		if got := r.states(t, "A", "X"); !slices.Equal(got, []string{FindingOpen, FindingOpen}) {
			t.Errorf("states of A, X = %v; want open, open", got)
		}
	})
}

// A result with no note keeps the note set at launch; a result with a note
// replaces it.
func TestSecurityFinishContinueNote(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	const launch = "the changed files are unknown: nothing was skipped"
	for _, c := range []struct{ name, note, want string }{
		{"no note", "", launch},
		{"a note", "continue ignored: the skill changed", "continue ignored: the skill changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := r.start(t)
			if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET continue_note = $2 WHERE id = $1::uuid`, sc.ID,
				launch); err != nil {
				t.Fatal(err)
			}
			res := scopeResult(SecurityComplete, "aaa")
			res.ContinueNote = c.note
			if ok, err := s.FinishSecurityScan(ctx, sc.ID, r.token(), res, r.now()); err != nil || !ok {
				t.Fatalf("FinishSecurityScan = %v, %v; want true", ok, err)
			}
			got, err := s.SecurityScan(ctx, sc.ID)
			if err != nil || got.ContinueNote != c.want {
				t.Errorf("note = %q, %v; want %q", got.ContinueNote, err, c.want)
			}
		})
	}
}

// The list of every repository's scans is newest first, and holds only the
// scans of the visible projects, by instance, path and ID together. State,
// Since and After narrow it. Open counts, by severity, the open findings
// whose last scan is the row.
func TestSecurityScanList(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	api, web := newSecRepo(s, "acme/api"), newSecRepo(s, "acme/web")
	webReq := scanRequest("main", "acme/web")
	webReq.ProjectID = 8

	mixed := secResult(SecurityComplete, "aaa", "f1", "f2", "f3", "f4")
	mixed.Findings[0].Severity = "critical"
	mixed.Findings[2].Severity, mixed.Findings[2].NeedsValidation = "medium", true
	mixed.Findings[3].Severity = "low"
	first := api.run(t, mixed)
	// f1 is found again: its last scan is now the second one.
	again := secResult(SecurityPartial, "aaa", "f1")
	again.Findings[0].Severity = "critical"
	second := api.run(t, again)
	other := web.runWith(t, webReq, secResult(SecurityComplete, "aaa", "w1"))
	// A dismissed finding is not open.
	api.dismiss(t, api.findings(t)["f4"].ID)
	for i, sc := range []SecurityScan{first, second, other} {
		if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET queued_at = $2 WHERE id = $1::uuid`, sc.ID,
			t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	ids := func(rows []SecurityScanListRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Scan.ID)
		}
		return out
	}
	apiOnly := Visibility{Projects: []VisibleProject{{Instance: "main", Path: "acme/api", ID: 7}}}
	all := Visibility{All: true}
	for _, c := range []struct {
		name string
		f    SecurityScanFilter
		want []string
	}{
		{"all", SecurityScanFilter{Visible: all, Limit: 10}, []string{other.ID, second.ID, first.ID}},
		{"one repository", SecurityScanFilter{Visible: apiOnly, Limit: 10}, []string{second.ID, first.ID}},
		{"the path in another case", SecurityScanFilter{Visible: Visibility{Projects: []VisibleProject{
			{Instance: "main", Path: "ACME/Api", ID: 7}}}, Limit: 10}, []string{second.ID, first.ID}},
		{"the other repository", SecurityScanFilter{Visible: Visibility{Projects: []VisibleProject{
			{Instance: "main", Path: "acme/web", ID: 8}}}, Limit: 10}, []string{other.ID}},
		{"the same path, another ID", SecurityScanFilter{Visible: Visibility{Projects: []VisibleProject{
			{Instance: "main", Path: "acme/api", ID: 99}}}, Limit: 10}, nil},
		{"the same path and ID, another instance", SecurityScanFilter{Visible: Visibility{Projects: []VisibleProject{
			{Instance: "gh", Path: "acme/api", ID: 7}}}, Limit: 10}, nil},
		{"the ID of one, the path of the other", SecurityScanFilter{Visible: Visibility{Projects: []VisibleProject{
			{Instance: "main", Path: "acme/api", ID: 8}}}, Limit: 10}, nil},
		{"nothing visible", SecurityScanFilter{Limit: 10}, nil},
		{"partial", SecurityScanFilter{Visible: all, State: SecurityPartial, Limit: 10}, []string{second.ID}},
		{"complete, one repository", SecurityScanFilter{Visible: apiOnly, State: SecurityComplete, Limit: 10},
			[]string{first.ID}},
		{"since", SecurityScanFilter{Visible: all, Since: t0.Add(30 * time.Minute), Limit: 10},
			[]string{other.ID, second.ID}},
		{"after", SecurityScanFilter{Visible: all, After: &ReviewCursor{At: t0.Add(time.Hour), ID: second.ID}, Limit: 10},
			[]string{first.ID}},
		{"limit", SecurityScanFilter{Visible: all, Limit: 1}, []string{other.ID}},
		{"no limit", SecurityScanFilter{Visible: all}, nil},
	} {
		rows, err := s.SecurityScanList(ctx, c.f)
		if err != nil {
			t.Fatalf("%s: SecurityScanList: %v", c.name, err)
		}
		if got := ids(rows); !slices.Equal(got, c.want) {
			t.Errorf("%s: scans = %v; want %v", c.name, got, c.want)
		}
	}
	if _, err := s.SecurityScanList(ctx, SecurityScanFilter{Visible: all, After: &ReviewCursor{At: t0, ID: "x"},
		Limit: 10}); err == nil {
		t.Error("a malformed cursor is not an error")
	}

	rows, err := s.SecurityScanList(ctx, SecurityScanFilter{Visible: all, Limit: 10})
	if err != nil || len(rows) != 3 {
		t.Fatalf("SecurityScanList = %d rows, %v; want 3", len(rows), err)
	}
	for _, c := range []struct {
		row  SecurityScanListRow
		want SecurityCounts
	}{
		{rows[0], SecurityCounts{High: 1}},
		{rows[1], SecurityCounts{Critical: 1}},
		{rows[2], SecurityCounts{High: 1, Medium: 1, NeedsValidation: 1}},
	} {
		if c.row.Open != c.want {
			t.Errorf("scan %s %d: open = %+v; want %+v", c.row.Scan.Project, c.row.Scan.Number, c.row.Open, c.want)
		}
	}
	if r := rows[2].Scan; r.ID != first.ID || r.Instance != "main" || r.Project != "acme/api" || r.ProjectID != 7 ||
		r.State != SecurityComplete || !r.QueuedAt.Equal(t0) {
		t.Errorf("first scan = %+v", r)
	}

	// Two scans queued at the same time: pages of 1, each after the last
	// row, bring every scan exactly once, the tie broken by ID.
	if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET queued_at = $2 WHERE id = $1::uuid`, other.ID,
		t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var paged []string
	f := SecurityScanFilter{Visible: all, Limit: 1}
	for range 5 {
		page, err := s.SecurityScanList(ctx, f)
		if err != nil {
			t.Fatalf("SecurityScanList after %v: %v", paged, err)
		}
		if len(page) == 0 {
			break
		}
		paged = append(paged, page[0].Scan.ID)
		f.After = &ReviewCursor{At: page[0].Scan.QueuedAt, ID: page[0].Scan.ID}
	}
	tied := []string{other.ID, second.ID}
	slices.Sort(tied)
	slices.Reverse(tied)
	if want := append(tied, first.ID); !slices.Equal(paged, want) {
		t.Errorf("paged by 1 with a tie = %v; want %v (the tie by ID, descending)", paged, want)
	}
}

// The last complete full scan keeps its state although it is older than the
// newest 10 and is not the last complete scan: a later full scan reads its
// findings. An older full scan loses its state.
func TestSecurityRetentionKeepsLastFull(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	if state, err := s.LastCompleteFullSecurityState(ctx, "main", "acme/api"); err != nil || state != nil {
		t.Errorf("LastCompleteFullSecurityState with no scan = %v, %v; want nil", state, err)
	}
	old := r.run(t, secResult(SecurityComplete, "aaa"))
	res := secResult(SecurityComplete, "aaa")
	res.State = map[string]string{"findings.json": `[{"fingerprint":"a"}]`}
	full := r.run(t, res)
	scoped := r.runWith(t, r.scoped("injection"), secResult(SecurityComplete, "aaa"))
	for range 11 {
		r.run(t, secResult(SecurityPartial, "aaa"))
	}
	for _, c := range []struct {
		name string
		id   string
		want bool
	}{
		{"the older full", old.ID, false},
		{"the last full", full.ID, true},
		{"the last complete", scoped.ID, true},
	} {
		var hasState bool
		if err := s.pool.QueryRow(ctx, `SELECT state_files IS NOT NULL FROM security_scans WHERE id = $1::uuid`,
			c.id).Scan(&hasState); err != nil || hasState != c.want {
			t.Errorf("%s: has state = %v, %v; want %v", c.name, hasState, err, c.want)
		}
	}
	state, err := s.LastCompleteFullSecurityState(ctx, "main", "ACME/api")
	if err != nil || len(state) != 1 || state["findings.json"] != `[{"fingerprint":"a"}]` {
		t.Errorf("LastCompleteFullSecurityState = %v, %v; want the full scan's state", state, err)
	}
	if other, err := s.LastCompleteFullSecurityState(ctx, "main", "acme/other"); err != nil || other != nil {
		t.Errorf("LastCompleteFullSecurityState of another repository = %v, %v; want nil", other, err)
	}
}
