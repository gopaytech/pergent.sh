package store

import (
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
// of its rule, and the previous release still inserts both after 0057.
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

	applyUpTo(t, s, 57)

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
			t.Fatalf("previous release's finding insert after 0057: %v", err)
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
		if err := s.StartSecurityJob(ctx, queued.ID, SecurityJobStart{JobName: "pergent-security-2",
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
