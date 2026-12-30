package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/callback"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// A scan Job's two calls back: it downloads the source of its commit, then
// posts its envelope. Both need the scan's own token while it runs; the
// result is taken once, with every text that holds a secret withheld.

// secHit is one SARIF result with fingerprint fp and message text.
func secHit(fp, text string) map[string]any {
	return map[string]any{
		"ruleId": "injection", "message": map[string]any{"text": text},
		"fingerprints": map[string]any{"security-audit/v1": fp},
		"properties":   map[string]any{"severity": "high"},
		"locations": []any{map[string]any{"physicalLocation": map[string]any{
			"artifactLocation": map[string]any{"uri": "db/q.go"}, "region": map[string]any{"startLine": 12}}}},
	}
}

// secSARIF is a SARIF 2.1.0 log of the skill security-audit with results.
func secSARIF(t *testing.T, results ...map[string]any) json.RawMessage {
	t.Helper()
	if results == nil {
		results = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{"version": "2.1.0", "runs": []any{map[string]any{
		"tool":    map[string]any{"driver": map[string]any{"name": "security-audit", "version": "abc123"}},
		"results": results,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// secBody is a complete envelope of commit with one finding (fp1) and one
// model's usage; edit, when not nil, changes it first.
func secBody(t *testing.T, commit string, edit func(env *security.Envelope)) []byte {
	t.Helper()
	tokens := security.Tokens{Input: 1000, Output: 200, Reasoning: 10, CacheRead: 500, CacheWrite: 50}
	env := security.Envelope{
		Kind: "security", Status: "complete", Commit: commit,
		Skill: &security.Skill{Name: "security-audit", Commit: "abc123"},
		Usage: security.Usage{Source: "stats", Sessions: 1, Steps: 40, Tokens: tokens,
			Models: []security.ModelUsage{{Provider: "acme", Model: "big", Steps: 40, Tokens: tokens}}},
		Coverage: &security.Coverage{Done: 3, Planned: 3},
		State:    map[string]string{"findings.json": "[]"},
		SARIF:    secSARIF(t, secHit("fp1", "SQL built from input")),
	}
	if edit != nil {
		edit(&env)
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The pure part: what is kept of a body, with no database.
func TestWithholdSecurity(t *testing.T) {
	t.Parallel()
	const key = "sk-held-llm-key-0123456789"
	secrets := []string{key}

	t.Run("nothing held", func(t *testing.T) {
		raw := json.RawMessage(`{"version":"2.1.0","runs":[{"results":[{"message":{"text":"a < b"}}]}]}`)
		env := security.Envelope{Reason: "ok", State: map[string]string{"a": "b"}, SARIF: raw}
		if n := withholdSecurity(&env, secrets); n != 0 {
			t.Errorf("withheld %d; want 0", n)
		}
		if !bytes.Equal(env.SARIF, raw) || env.Reason != "ok" || env.State["a"] != "b" {
			t.Errorf("envelope changed: %+v", env)
		}
	})
	t.Run("held", func(t *testing.T) {
		raw := json.RawMessage(`{"version":"2.1.0","runs":[{"results":[{"message":{"text":"leaked ` + key + `"},
			"properties":{"` + key + `":"v","confidence":0.9,"nested":["x","` + key + `"]}}]}]}`)
		env := security.Envelope{
			Reason: "boom " + key, Skill: &security.Skill{Name: key, Commit: "c"},
			State: map[string]string{"ok.json": "[]", "bad.json": "has " + key, key: "x"},
			SARIF: raw,
		}
		if n := withholdSecurity(&env, secrets); n != 7 {
			t.Errorf("withheld %d; want 7 (reason, skill, 2 state files, message, key, list item)", n)
		}
		if env.Reason != security.Withheld || env.Skill.Name != security.Withheld {
			t.Errorf("reason %q, skill %q; want withheld", env.Reason, env.Skill.Name)
		}
		if len(env.State) != 1 || env.State["ok.json"] != "[]" {
			t.Errorf("state = %v; want only ok.json", env.State)
		}
		if strings.Contains(string(env.SARIF), key) {
			t.Fatalf("the SARIF still holds the key: %s", env.SARIF)
		}
		var doc map[string]any
		if err := json.Unmarshal(env.SARIF, &doc); err != nil {
			t.Fatalf("re-encoded SARIF: %v", err)
		}
		res := doc["runs"].([]any)[0].(map[string]any)["results"].([]any)[0].(map[string]any)
		props := res["properties"].(map[string]any)
		if res["message"].(map[string]any)["text"] != security.Withheld || props[security.Withheld] != "v" ||
			props["confidence"] != 0.9 || props["nested"].([]any)[1] != security.Withheld {
			t.Errorf("SARIF result = %v", res)
		}
	})
}

// An object that repeats a key can hide a secret: the check decodes the SARIF,
// where the last value of a key stays, and the bytes still have the others.
// None of them is kept, in a result or in an update.
func TestWithholdSecurityRepeatedKey(t *testing.T) {
	t.Parallel()
	const key = "sk-held-llm-key-0123456789"
	secrets := []string{key}
	sc := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	hit := func(message string) string {
		return `{"version":"2.1.0","runs":[{"results":[{"ruleId":"injection",` + message + `}]}]}`
	}

	for _, c := range []struct{ name, sarif, title string }{
		{"a text", hit(`"message":{"text":"` + key + `","text":"clean"}`), "clean"},
		{"an object", hit(`"message":{"text":"` + key + `"},"message":{}`), ""},
		{"written with an escape", hit(`"message":{"te\u0078t":"` + key + `","text":"clean"}`), "clean"},
		{"deep in a list", hit(`"message":{"text":"clean"},"x":[1,[{"a":[{"k":"` + key + `","k":[]}]}]]`), "clean"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			check := func(t *testing.T, body []byte) {
				t.Helper()
				res, _, in := securityResultOf(sc, body, secrets)
				if in.unusable != "" || len(res.Findings) != 1 || res.Findings[0].Title != c.title {
					t.Errorf("findings = %+v, unusable %q; want one with the title %q", res.Findings, in.unusable, c.title)
				}
				if strings.Contains(string(res.SARIF), key) {
					t.Errorf("the SARIF holds the key: %s", res.SARIF)
				}
			}
			body := secRawBody(t, c.sarif)
			check(t, body)
			stored, _, why := securityUpdateOf(sc, body, secrets)
			if why != "" || strings.Contains(string(stored), key) {
				t.Fatalf("stored = %s, why %q; want it taken without the key", stored, why)
			}
			check(t, stored)
		})
	}

	// With no secret at all, only a SARIF with a repeated key changes.
	for _, c := range []struct{ name, sarif, want string }{
		{"repeated", `{"b": 1, "a": 2, "b": 3}`, `{"a":2,"b":3}`},
		{"one key in many objects", `{"b": [{"a": 1}, {"a": 1}], "a": {"a": "<"}}`, ""},
		{"text that looks like a key", `{"b": "\"a\": {\\", "a": ": \":", "": ":"}`, ""},
		{"keys that differ in case", `{"a": 1, "A": 1}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			want := c.want
			if want == "" {
				want = c.sarif
			}
			env := security.Envelope{SARIF: json.RawMessage(c.sarif)}
			if n := withholdSecurity(&env, secrets); n != 0 || string(env.SARIF) != want {
				t.Errorf("withheld %d, SARIF %s; want 0, %s", n, env.SARIF, want)
			}
		})
	}
}

func TestSecurityResultOf(t *testing.T) {
	t.Parallel()
	const key = "sk-held-llm-key-0123456789"
	asked := time.Unix(1_700_000_000, 0)
	running := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	cancelled := running
	cancelled.CancelRequestedAt = &asked
	many := make([]map[string]any, security.MaxFindings+1)
	for i := range many {
		many[i] = secHit(fmt.Sprintf("fp%d", i), "finding")
	}
	big := strings.Repeat("x", 600<<10)

	cases := []struct {
		name                 string
		sc                   store.SecurityScan
		body                 []byte
		status, reason       string
		findings, usage      int
		unusable, stateFiles int
	}{
		{name: "complete", sc: running, body: secBody(t, sha('c'), nil), status: "complete", findings: 1, usage: 1,
			stateFiles: 1},
		{name: "kind review", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) { e.Kind = "review" }),
			status: "failed", reason: `pergent sent a result pergent.sh couldn't use: kind must be "security"`, unusable: 1},
		{name: "not JSON", sc: running, body: []byte("{"), status: "failed", unusable: 1},
		{name: "SARIF 2.0.0", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.SARIF = json.RawMessage(`{"version":"2.0.0","runs":[]}`)
		}), status: "failed", reason: `pergent sent a result pergent.sh couldn't use: the SARIF version must be 2.1.0, got "2.0.0"`,
			usage: 1, unusable: 1},
		{name: "capped", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) { e.SARIF = secSARIF(t, many...) }),
			status: "partial", reason: "more than 5000 findings: the first 5000 are kept", findings: security.MaxFindings,
			usage: 1, stateFiles: 1},
		{name: "cancelled", sc: cancelled, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.Status, e.Reason = "partial", "terminated"
		}), status: "partial", reason: "cancelled", findings: 1, usage: 1, stateFiles: 1},
		{name: "cancelled and failed", sc: cancelled, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.Status, e.Reason = "failed", "the model failed"
		}), status: "failed", reason: "cancelled", findings: 1, usage: 1, stateFiles: 1},
		{name: "reason one line", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.Status, e.Reason = "partial", "line one\nline two "+strings.Repeat("y", 600)
		}), status: "partial", reason: "line one line two " + strings.Repeat("y", 500-len("line one line two ")),
			findings: 1, usage: 1, stateFiles: 1},
		{name: "reason with a secret", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.Status, e.Reason = "failed", "boom "+key
		}), status: "failed", reason: security.Withheld, findings: 1, usage: 1, stateFiles: 1},
		{name: "big state file", sc: running, body: secBody(t, sha('c'), func(e *security.Envelope) {
			e.State = map[string]string{"big.json": big, "small.json": "[]"}
		}), status: "complete", findings: 1, usage: 1, stateFiles: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, usage, in := securityResultOf(c.sc, c.body, []string{key})
			if res.Status != c.status || (c.reason != "" && res.Reason != c.reason) {
				t.Errorf("result = %s %q; want %s %q", res.Status, res.Reason, c.status, c.reason)
			}
			if len(res.Findings) != c.findings || len(usage) != c.usage || len(res.State) != c.stateFiles {
				t.Errorf("findings %d, usage rows %d, state files %d; want %d, %d, %d",
					len(res.Findings), len(usage), len(res.State), c.findings, c.usage, c.stateFiles)
			}
			if (in.unusable != "") != (c.unusable == 1) {
				t.Errorf("unusable = %q; want unusable %v", in.unusable, c.unusable == 1)
			}
			if c.status == "failed" && c.unusable == 1 && (res.SARIF != nil || len(res.Findings) != 0 || res.State != nil) {
				t.Errorf("an unusable result kept SARIF, findings or state")
			}
			if res.Commit == "" {
				t.Errorf("no commit: the store would take it for another commit's")
			}
			if err := store.CheckSecurityResult(res); err != nil {
				t.Errorf("the store refuses it: %v", err)
			}
		})
	}
	if _, _, in := securityResultOf(running, secBody(t, sha('c'), func(e *security.Envelope) {
		e.State = map[string]string{"big.json": big}
	}), nil); in.stateDropped != 1 {
		t.Errorf("stateDropped = %d; want 1", in.stateDropped)
	}
}

// The envelope's categories must be the scan's, as a set. Only a complete or
// partial envelope is checked: a failed one keeps its own reason.
func TestSecurityResultCategories(t *testing.T) {
	t.Parallel()
	scoped := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big",
		Categories: []string{"injection", "crypto-secrets"}}
	full := scoped
	full.Categories = nil
	body := func(cats []string, edit func(e *security.Envelope)) []byte {
		return secBody(t, sha('c'), func(e *security.Envelope) {
			e.Categories = cats
			if edit != nil {
				edit(e)
			}
		})
	}
	failedKept := func(t *testing.T, res store.SecurityResult, usage []store.ScanModelUsage, reason string) {
		t.Helper()
		if res.Status != store.SecurityFailed || res.Reason != reason {
			t.Errorf("result = %s %q; want failed %q", res.Status, res.Reason, reason)
		}
		if len(usage) != 1 || res.UsageSource != "stats" {
			t.Errorf("usage rows %d, source %q; want 1, stats", len(usage), res.UsageSource)
		}
		if len(res.Findings) != 0 || res.State != nil || res.SARIF != nil {
			t.Errorf("a failed check kept findings, state or SARIF")
		}
		if err := store.CheckSecurityResult(res); err != nil {
			t.Errorf("the store refuses it: %v", err)
		}
	}

	t.Run("same set, other order", func(t *testing.T) {
		res, _, _ := securityResultOf(scoped, body([]string{"crypto-secrets", "injection"}, nil), nil)
		if res.Status != store.SecurityComplete || len(res.Findings) != 1 {
			t.Errorf("result = %s %q, %d findings; want stored complete", res.Status, res.Reason, len(res.Findings))
		}
	})
	t.Run("differ", func(t *testing.T) {
		res, usage, _ := securityResultOf(scoped, body([]string{"injection"}, nil), nil)
		failedKept(t, res, usage, msgSecurityIgnoredCategories)
	})
	t.Run("absent", func(t *testing.T) {
		res, usage, _ := securityResultOf(scoped, body(nil, nil), nil)
		failedKept(t, res, usage, msgSecurityIgnoredCategories)
	})
	t.Run("partial envelope is checked too", func(t *testing.T) {
		res, usage, _ := securityResultOf(scoped, body([]string{"injection"}, func(e *security.Envelope) {
			e.Status, e.Reason = "partial", "terminated"
		}), nil)
		failedKept(t, res, usage, msgSecurityIgnoredCategories)
	})
	t.Run("full scan, empty list", func(t *testing.T) {
		res, _, _ := securityResultOf(full, body([]string{}, nil), nil)
		if res.Status != store.SecurityComplete || len(res.Findings) != 1 {
			t.Errorf("result = %s %q; want stored complete", res.Status, res.Reason)
		}
	})
	t.Run("full scan, scoped envelope", func(t *testing.T) {
		res, usage, _ := securityResultOf(full, body([]string{"injection"}, nil), nil)
		failedKept(t, res, usage, msgSecurityUnaskedCategories)
	})
	t.Run("failed envelope keeps its reason", func(t *testing.T) {
		res, usage, _ := securityResultOf(scoped, body([]string{}, func(e *security.Envelope) {
			e.Status, e.Reason = "failed", "the input was bad"
		}), nil)
		if res.Status != store.SecurityFailed || res.Reason != "the input was bad" {
			t.Errorf("result = %s %q; want failed with the envelope's reason", res.Status, res.Reason)
		}
		if len(usage) != 1 {
			t.Errorf("usage rows = %d; want 1", len(usage))
		}
	})
	t.Run("continue ignored", func(t *testing.T) {
		res, _, _ := securityResultOf(full, body([]string{}, func(e *security.Envelope) {
			e.ContinueIgnored = "the skill changed"
		}), nil)
		if res.ContinueNote != "continue ignored: the skill changed" {
			t.Errorf("note = %q", res.ContinueNote)
		}
		if res.Status != store.SecurityComplete {
			t.Errorf("status = %s; want complete", res.Status)
		}
	})
	t.Run("continue ignored on a failed check", func(t *testing.T) {
		res, _, _ := securityResultOf(scoped, body(nil, func(e *security.Envelope) {
			e.ContinueIgnored = "the skill changed"
		}), nil)
		if res.Status != store.SecurityFailed || res.ContinueNote != "continue ignored: the skill changed" {
			t.Errorf("result = %s, note %q", res.Status, res.ContinueNote)
		}
	})
}

// Every envelope that was read passes on how often the context was compacted,
// also when the rest of the result can't be used: like the usage, it is a fact
// of the run. An envelope that says nothing, or can't be read, gives nil.
func TestSecurityResultCompaction(t *testing.T) {
	t.Parallel()
	sc := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	two := &security.Compaction{Count: 2}
	for _, tc := range []struct {
		name   string
		in     *security.Compaction
		edit   func(e *security.Envelope)
		status string
		count  int // -1 for nil
		unread bool
	}{
		{"complete", two, func(*security.Envelope) {}, "complete", 2, false},
		{"partial", two, func(e *security.Envelope) { e.Status, e.Reason = "partial", "timeout" }, "partial", 2, false},
		{"failed", two, func(e *security.Envelope) { e.Status, e.Reason = "failed", "boom" }, "failed", 2, false},
		{"unread", &security.Compaction{Count: 1, Unread: true}, func(*security.Envelope) {}, "complete", 1, true},
		{"none", &security.Compaction{}, func(*security.Envelope) {}, "complete", 0, false},
		{"not reported", nil, func(*security.Envelope) {}, "complete", -1, false},
		{"other categories", two, func(e *security.Envelope) { e.Categories = []string{"injection"} }, "failed", 2, false},
		{"bad SARIF", two, func(e *security.Envelope) { e.SARIF = json.RawMessage(`{"version":"2.0.0","runs":[]}`) },
			"failed", 2, false},
		{"bad envelope", two, func(e *security.Envelope) { e.Kind = "review" }, "failed", -1, false},
		{"too many", &security.Compaction{Count: 10001}, func(*security.Envelope) {}, "failed", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, _ := securityResultOf(sc, secBody(t, sha('c'), func(e *security.Envelope) {
				e.Compaction = tc.in
				tc.edit(e)
			}), nil)
			count := -1
			if res.Compactions != nil {
				count = *res.Compactions
			}
			if res.Status != tc.status || count != tc.count || res.CompactionUnread != tc.unread {
				t.Errorf("result = %s, count %d, unread %v; want %s, %d, %v", res.Status, count, res.CompactionUnread,
					tc.status, tc.count, tc.unread)
			}
		})
	}
}

// secRunning starts a scan of acme/widgets and returns it with its Job's
// result token.
func secRunning(t *testing.T, env *testEnv) (store.SecurityScan, string) {
	t.Helper()
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityRunning || secJob(t, env, sc.ID) == nil {
		t.Fatalf("scan = %s %q with no Job\n%s", got.State, got.Reason, env.Logs())
	}
	return got, string(secSecret(t, env, sc.ID).Data["result-token"])
}

// secUsageRows reports whether scan sc's hidden run has n run_usage rows.
func secUsageRows(t *testing.T, env *testEnv, sc store.SecurityScan, n int) bool {
	t.Helper()
	return querySQL(t, env, fmt.Sprintf(`SELECT count(*) = %d FROM run_usage WHERE run_id = '%s'::uuid`, n, sc.RunID))
}

func secFindings(t *testing.T, env *testEnv) []store.SecurityFinding {
	t.Helper()
	rows, _, err := env.Store.SecurityFindings(env.ctx, testInstance, testProjectPath, store.SecurityFindingFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// A complete result is taken once: its findings and usage are stored and the
// token is spent. A review run's token is refused, and the scan's token does
// not post a review's result on its hidden run.
func TestCompleteSecurityScan(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)

	// A running review's token.
	env.Dispatched(1, sha('a'))
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, "seed-token", secBody(t, sha('c'), nil)); err != nil ||
		out != security.Unauthorized {
		t.Errorf("a review's token = %v, %v; want Unauthorized", out, err)
	}
	// The scan's token on its hidden run, through the review route.
	mux := http.NewServeMux()
	mux.Handle("POST /runs/{id}/result", &callback.Handler{Results: env.Store, Now: env.Now})
	req := httptest.NewRequest(http.MethodPost, "/runs/"+sc.RunID+"/result", strings.NewReader(`{"status":"completed"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("the scan's token on its hidden run = %d; want 401", rec.Code)
	}

	out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), nil))
	if err != nil || out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityComplete || got.NewCount != 1 || got.SkillName != "security-audit" || !got.HasSARIF {
		t.Errorf("scan = %+v", got)
	}
	if f := secFindings(t, env); len(f) != 1 || f[0].Fingerprint != "fp1" || f[0].State != "open" {
		t.Errorf("findings = %+v", f)
	}
	if !secUsageRows(t, env, sc, 1) {
		t.Errorf("usage rows: want 1")
	}
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), nil)); err != nil ||
		out != security.Conflict {
		t.Errorf("second post = %v, %v; want Conflict", out, err)
	}
	if strings.Contains(env.Logs(), token) {
		t.Errorf("the log holds the token")
	}
}

// Every text holding a secret is withheld before it is stored: a held LLM
// key in the reason and a SARIF message, the deploy token in a SARIF
// property key and in a state file (dropped), and the scan's own token in a
// SARIF value.
func TestSecurityWithholdsSecrets(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)
	hit := secHit("fp1", "SQL built from input "+testLLMKey)
	props := hit["properties"].(map[string]any)
	props[testDeployToken] = "v"
	props["exploit_scenario"] = "send " + token
	body := secBody(t, sha('c'), func(e *security.Envelope) {
		e.Status, e.Reason = "partial", "stopped: "+testLLMKey
		e.State = map[string]string{"findings.json": "[]", "notes.md": "key " + testDeployToken}
		e.SARIF = secSARIF(t, hit)
	})
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v\n%s", out, err, env.Logs())
	}
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityPartial || got.Reason != security.Withheld {
		t.Errorf("scan = %s %q; want partial, withheld", got.State, got.Reason)
	}
	sarif, _, err := env.Store.SecurityScanSARIF(env.ctx, sc.ID)
	for _, s := range []string{testLLMKey, testDeployToken, token} {
		if err != nil || strings.Contains(string(sarif), s) {
			t.Errorf("stored SARIF holds %q (%v): %s", s, err, sarif)
		}
	}
	if !strings.Contains(string(sarif), security.Withheld) {
		t.Errorf("stored SARIF = %s; want the withheld mark", sarif)
	}
	f := secFindings(t, env)
	if len(f) != 1 || f[0].Title != security.Withheld || f[0].Description != security.Withheld ||
		f[0].Exploit != security.Withheld {
		t.Errorf("findings = %+v; want the title, description and exploit withheld", f)
	}
	if querySQL(t, env, `SELECT state_files ? 'notes.md' OR position('`+testDeployToken+`' in state_files::text) > 0
		FROM security_scans WHERE id = '`+sc.ID+`'::uuid`) {
		t.Errorf("the state file with the deploy token was kept")
	}
	if !querySQL(t, env, `SELECT state_files ? 'findings.json' FROM security_scans WHERE id = '`+sc.ID+`'::uuid`) {
		t.Errorf("the clean state file was dropped")
	}
	if strings.Contains(env.Logs(), testLLMKey) || strings.Contains(env.Logs(), token) {
		t.Errorf("the log holds the key or the token")
	}
}

// A result pergent.sh can't use ends the scan failed, with no findings, and
// is still taken (204), so pergent does not post it again.
func TestSecurityUnusableResult(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	cases := []struct {
		name   string
		edit   func(e *security.Envelope)
		reason string
		usage  int
	}{
		{"SARIF 2.0.0", func(e *security.Envelope) { e.SARIF = json.RawMessage(`{"version":"2.0.0","runs":[]}`) },
			`pergent sent a result pergent.sh couldn't use: the SARIF version must be 2.1.0, got "2.0.0"`, 1},
		{"kind review", func(e *security.Envelope) { e.Kind = "review" },
			`pergent sent a result pergent.sh couldn't use: kind must be "security"`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc, token := secRunning(t, env)
			out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), c.edit))
			if err != nil || out != security.Stored {
				t.Fatalf("CompleteSecurityScan = %v, %v; want Stored", out, err)
			}
			got := secScan(t, env, sc.ID)
			if got.State != store.SecurityFailed || got.Reason != c.reason || got.NewCount != 0 || got.HasSARIF {
				t.Errorf("scan = %s %q, new %d, SARIF %v; want failed %q, nothing kept", got.State, got.Reason,
					got.NewCount, got.HasSARIF, c.reason)
			}
			if !secUsageRows(t, env, sc, c.usage) {
				t.Errorf("usage rows: want %d", c.usage)
			}
		})
	}
	if f := secFindings(t, env); len(f) != 0 {
		t.Errorf("findings = %d; want none", len(f))
	}
}

// A partial post after a cancel is stored partial, cancelled, whatever
// reason pergent gave.
func TestSecurityCancelledPost(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)
	if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID); err != nil {
		t.Fatalf("CancelSecurityScan: %v", err)
	}
	body := secBody(t, sha('c'), func(e *security.Envelope) { e.Status, e.Reason = "partial", "terminated" })
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v", out, err)
	}
	if got := secScan(t, env, sc.ID); got.State != store.SecurityPartial || got.Reason != "cancelled" {
		t.Errorf("scan = %s %q; want partial, cancelled", got.State, got.Reason)
	}
}

// More than 5000 findings: the first 5000 are kept, the scan is partial, and
// a partial scan fixes nothing.
func TestSecurityCappedIsPartial(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	first, token := secRunning(t, env)
	old := secBody(t, sha('c'), func(e *security.Envelope) { e.SARIF = secSARIF(t, secHit("old", "an old finding")) })
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, first.ID, token, old); err != nil || out != security.Stored {
		t.Fatalf("first scan = %v, %v", out, err)
	}

	sc, token := secRunning(t, env)
	many := make([]map[string]any, security.MaxFindings+1)
	for i := range many {
		many[i] = secHit(fmt.Sprintf("fp%d", i), "finding")
	}
	body := secBody(t, sha('c'), func(e *security.Envelope) { e.SARIF = secSARIF(t, many...) })
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v", out, err)
	}
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityPartial || got.Reason != "more than 5000 findings: the first 5000 are kept" ||
		got.NewCount != security.MaxFindings || got.FixedCount != 0 {
		t.Errorf("scan = %s %q, new %d, fixed %d", got.State, got.Reason, got.NewCount, got.FixedCount)
	}
	open, _, err := env.Store.SecurityFindings(env.ctx, testInstance, testProjectPath,
		store.SecurityFindingFilter{State: "open", Query: "an old finding"})
	if err != nil || len(open) != 1 {
		t.Errorf("the old finding = %d rows, %v; want still open", len(open), err)
	}
}

// The envelope's commit and usage source are stored; 2 models give 2 usage
// rows; a state file over 512 KiB is not kept, the others are.
func TestSecurityResultFields(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)

	t.Run("fields", func(t *testing.T) {
		sc, token := secRunning(t, env)
		body := secBody(t, sha('c'), func(e *security.Envelope) {
			e.Usage.Source = "stream"
			e.Usage.Models = append(e.Usage.Models, security.ModelUsage{Provider: "acme", Model: "small", Steps: 2,
				Tokens: security.Tokens{Input: 10, Output: 2}})
			e.State = map[string]string{"big.json": strings.Repeat("x", 600<<10), "findings.json": "[]"}
		})
		if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
			t.Fatalf("CompleteSecurityScan = %v, %v", out, err)
		}
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityComplete || got.UsageSource != "stream" || got.CoverageDone == nil ||
			*got.CoverageDone != 3 {
			t.Errorf("scan = %+v", got)
		}
		if !secUsageRows(t, env, sc, 2) {
			t.Errorf("usage rows: want 2")
		}
		state, ok, err := env.Store.LastCompleteSecurityState(env.ctx, testInstance, testProjectPath)
		if err != nil || !ok || len(state) != 1 || state["findings.json"] != "[]" {
			t.Errorf("state = %d files, %v, %v; want only findings.json", len(state), ok, err)
		}
	})
	t.Run("another commit", func(t *testing.T) {
		sc, token := secRunning(t, env)
		if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('d'), nil)); err != nil ||
			out != security.Stored {
			t.Fatalf("CompleteSecurityScan = %v, %v", out, err)
		}
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityFailed ||
			got.Reason != "pergent sent a result pergent.sh couldn't use: the result is for another commit" {
			t.Errorf("scan = %s %q", got.State, got.Reason)
		}
	})
	t.Run("too large", func(t *testing.T) {
		sc, token := secRunning(t, env)
		// The callback's pre-check, before it reads the body.
		if ok, err := env.Engine.SecurityTokenOK(env.ctx, sc.ID, "wrong"); err != nil || ok {
			t.Errorf("SecurityTokenOK of a wrong token = %v, %v; want false", ok, err)
		}
		if ok, err := env.Engine.SecurityTokenOK(env.ctx, sc.ID, token); err != nil || !ok {
			t.Errorf("SecurityTokenOK of the scan's token = %v, %v; want true", ok, err)
		}
		if err := env.Engine.SecurityTooLarge(env.ctx, sc.ID, "wrong"); err != nil {
			t.Fatal(err)
		}
		if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning {
			t.Fatalf("a wrong token ended the scan: %s", got.State)
		}
		if err := env.Engine.SecurityTooLarge(env.ctx, sc.ID, token); err != nil {
			t.Fatal(err)
		}
		if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed ||
			got.Reason != "the scan Job sent a result over 12 MiB" {
			t.Errorf("scan = %s %q", got.State, got.Reason)
		}
		if ok, err := env.Engine.SecurityTokenOK(env.ctx, sc.ID, token); err != nil || ok {
			t.Errorf("SecurityTokenOK of an ended scan's token = %v, %v; want false", ok, err)
		}
	})
}

// The source is the platform's archive of the scan's own commit, read with
// the review bot or App; only the running scan's token opens it. A source
// over the limit fails the scan and deletes its Job.
func TestOpenSecuritySource(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	gh := addGitHub(t, env, false)
	env.Engine.Archives = func(instance string) (forge.ArchiveReader, bool) {
		p, ok := env.Engine.Platforms.Get(instance)
		if !ok {
			return nil, false
		}
		r, ok := p.Forge.(forge.ArchiveReader)
		return r, ok
	}
	// The review bot reads the repository by its path.
	env.GitLab.Reply(http.MethodGet, "/projects/acme%2Fwidgets", http.StatusOK,
		map[string]any{"id": testProjectID, "path_with_namespace": testProjectPath})
	env.GitLab.Handle(http.MethodGet, projectPath()+"/repository/archive.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sha") != sha('c') {
			http.Error(w, "wrong commit", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "gitlab-archive")
	})
	read := func(t *testing.T, rc io.ReadCloser) string {
		t.Helper()
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("GitLab", func(t *testing.T) {
		sc, token := secRunning(t, env)
		rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
		if err != nil || out != security.Stored {
			t.Fatalf("OpenSecuritySource = %v, %v\n%s", out, err, env.Logs())
		}
		if got := read(t, rc); got != "gitlab-archive" {
			t.Errorf("archive = %q", got)
		}
		env.Dispatched(2, sha('a'))
		if _, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, "seed-token"); err != nil ||
			out != security.Unauthorized {
			t.Errorf("a review's token = %v, %v; want Unauthorized", out, err)
		}
		if _, out, err := env.Engine.OpenSecuritySource(env.ctx, "not-a-scan", token); err != nil || out != security.Unauthorized {
			t.Errorf("no such scan = %v, %v; want Unauthorized", out, err)
		}

		// Over the limit: the scan fails and its Job goes.
		if err := env.Engine.SecuritySourceTooLarge(env.ctx, sc.ID, token); err != nil {
			t.Fatal(err)
		}
		if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed || got.Reason != "the source is over the size limit" {
			t.Errorf("scan = %s %q", got.State, got.Reason)
		}
		if secJob(t, env, sc.ID) != nil {
			t.Errorf("the Job of a scan with too much source was not deleted")
		}
		if _, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token); err != nil || out != security.Conflict {
			t.Errorf("after it ended = %v, %v; want Conflict", out, err)
		}
	})
	t.Run("GitLab can't read it", func(t *testing.T) {
		sc, token := secRunning(t, env)
		env.GitLab.Reply(http.MethodGet, projectPath()+"/repository/archive.tar.gz", http.StatusNotFound, `{"message":"404"}`)
		_, _, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
		if !errors.Is(err, security.ErrNoSource) || !errors.Is(err, forge.ErrSourceNotFound) {
			t.Errorf("err = %v; want ErrNoSource and ErrSourceNotFound", err)
		}
		if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning {
			t.Errorf("scan = %s; want still running (pergent ends it)", got.State)
		}
		secFinish(t, env, sc, store.SecurityResult{Status: store.SecurityFailed})
	})
	t.Run("GitHub", func(t *testing.T) {
		sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{Instance: ghInstance, Project: ghRepoPath,
			ProjectID: ghRepoID, Branch: "main", Commit: sha('e'), StartedBy: "maya", TimeoutSeconds: 3600}, env.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Hour)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		const token = "gh-scan-token"
		if err := env.Store.StartSecurityJob(env.ctx, sc.ID, store.SecurityJobStart{Runner: store.RunnerKubernetes, JobName: "j", TokenHash: hashToken(token),
			Deadline: env.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "github-archive")
		}))
		defer download.Close()
		gh.Handle(http.MethodGet, "/repos/"+ghRepoPath+"/tarball/"+sha('e'), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, download.URL+"/a.tar.gz", http.StatusFound)
		})
		rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
		if err != nil || out != security.Stored {
			t.Fatalf("OpenSecuritySource = %v, %v\n%s", out, err, env.Logs())
		}
		if got := read(t, rc); got != "github-archive" {
			t.Errorf("archive = %q", got)
		}
	})
}

// sourceTimes changes the times of a hold for a test, which must not run in
// parallel.
func sourceTimes(t *testing.T, hold, every time.Duration) {
	t.Helper()
	oldHold, oldEvery := sourceHold, sourceKeepEvery
	t.Cleanup(func() { sourceHold, sourceKeepEvery = oldHold, oldEvery })
	sourceHold, sourceKeepEvery = hold, every
}

// within fails the test when ch gives nothing for a long time.
func within[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("waited 30 s for %s", what)
	}
}

// closeNote is an archive that notes its Close.
type closeNote struct {
	io.Reader
	close func() error
}

func (c closeNote) Close() error { return c.close() }

// The hold is kept until Close, also when the request ended before, and when the
// database fails. Close closes the archive, waits for the goroutine and ends
// the hold, once. [no database]
func TestSourceDownloadHoldLastsUntilClose(t *testing.T) {
	sourceTimes(t, time.Minute, time.Millisecond)
	var logs lockedWriter
	e := &Engine{Config: &config.Config{}, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	req, endRequest := context.WithCancel(context.Background())
	defer endRequest()

	var (
		steps   []string // written by the goroutine, then by Close, which waits for it
		n       int
		kept    = make(chan struct{})
		blocked = make(chan struct{})
	)
	keep := func(ctx context.Context) (bool, error) {
		if left, ok := ctxLeft(ctx); !ok || left > sourceHold/2 {
			t.Errorf("a keep has %v left (a limit: %v); want a limit well under the hold", left, ok)
		}
		switch n++; {
		case n == 1:
			return false, errors.New("database down")
		case n < 5:
			kept <- struct{}{}
			return true, nil
		case n == 5:
			close(blocked)
		}
		// A database that does not answer. On a machine that stops for longer than
		// sourceKeepTimeout the try ends by itself, and another one comes here.
		<-ctx.Done()
		if ctx.Err() == context.Canceled {
			steps = append(steps, "keep cut off")
		}
		return false, ctx.Err()
	}
	end := func(ctx context.Context) error {
		if _, ok := ctxLeft(ctx); ctx.Err() != nil || !ok {
			t.Errorf("the end of the hold runs with context error %v, a limit: %v; want none, and a limit", ctx.Err(), ok)
		}
		steps = append(steps, "hold ended")
		return errors.New("the end failed")
	}
	download, done := e.holdSource(req, e.log(), keep, end)
	closeErr := errors.New("close failed")
	rc := &gatedSource{done: done, ReadCloser: closeNote{strings.NewReader("x"), func() error {
		if download.Err() == nil {
			t.Error("the request ended, and the context of the archive did not")
		}
		return closeErr
	}}}

	within(t, kept, "a keep after one that failed")
	if err := download.Err(); err != nil {
		t.Errorf("a database error ended the download: %v", err)
	}
	endRequest()
	within(t, kept, "a keep after the request ended")
	within(t, kept, "one more keep after the request ended")
	within(t, blocked, "the keep that blocks")

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		if err := rc.Close(); err != closeErr {
			t.Errorf("Close = %v; want the error of the archive", err)
		}
		if err := rc.Close(); err != nil {
			t.Errorf("a second Close = %v; want nil", err)
		}
	}()
	within(t, closed, "Close")
	// Close cut the keep off, and did not wait until its limit.
	if want := []string{"keep cut off", "hold ended"}; !slices.Equal(steps, want) {
		t.Errorf("Close did %q; want %q", steps, want)
	}
	timedOut := strings.Count(logs.String(), context.DeadlineExceeded.Error())
	for text, want := range map[string]int{"database down": 1, "the end failed": 1, "level=WARN": 2 + timedOut, context.Canceled.Error(): 0} {
		if got := strings.Count(logs.String(), text); got != want {
			t.Errorf("%q is %d times in the log; want %d:\n%s", text, got, want, logs.String())
		}
	}
}

// ctxLeft is the time that ctx still has; ok is false when it has no limit.
func ctxLeft(ctx context.Context) (left time.Duration, ok bool) {
	d, ok := ctx.Deadline()
	return time.Until(d), ok
}

// A lost hold ends the download, not only its goroutine, and is logged once.
// [no database]
func TestSourceDownloadLostHoldCutsIt(t *testing.T) {
	sourceTimes(t, time.Minute, time.Millisecond)
	var logs lockedWriter
	e := &Engine{}
	log := slog.New(slog.NewTextHandler(&logs, nil)).With("scan", "scan-1")
	keeps, ends := 0, 0
	download, done := e.holdSource(context.Background(), log,
		func(context.Context) (bool, error) { keeps++; return false, nil },
		func(context.Context) error { ends++; return nil })

	within(t, download.Done(), "the end of the download")
	time.Sleep(20 * time.Millisecond) // time for a second keep, which must not come
	done()

	if keeps != 1 || ends != 1 {
		t.Errorf("%d keeps and %d ends; want 1 and 1", keeps, ends)
	}
	if got := logs.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "scan=scan-1") {
		t.Errorf("the log = %q; want one warning with the scan's id", got)
	}
}

// Without a lost hold, the context of the archive ends at Close. [no database]
func TestSourceDownloadContextEndsAtClose(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	download, done := e.holdSource(context.Background(), e.log(),
		func(context.Context) (bool, error) { return true, nil },
		func(context.Context) error { return nil })
	rc := &gatedSource{done: done, ReadCloser: closeNote{strings.NewReader("x"), func() error {
		if err := download.Err(); err != nil {
			t.Errorf("the context of the archive ended before the archive was closed: %v", err)
		}
		return nil
	}}}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if download.Err() == nil {
		t.Error("the context of the archive is still open after Close")
	}
}

// panicOf runs f and returns what it panicked with, nil when it did not.
func panicOf(f func()) (p any) {
	defer func() { p = recover() }()
	f()
	return nil
}

// A panic while the platform is asked goes on to the caller, which has no archive
// to close. The goroutine stops and the hold ends all the same. [no database]
func TestSourceDownloadPanicEndsTheHold(t *testing.T) {
	sourceTimes(t, time.Minute, time.Millisecond)
	e := &Engine{Config: &config.Config{}}
	var keeps, ends atomic.Int32
	first := make(chan struct{})
	var archive context.Context

	p := panicOf(func() {
		_, _ = e.openHeld(context.Background(), e.log(),
			func(context.Context) (bool, error) {
				if keeps.Add(1) == 1 {
					close(first)
				}
				return true, nil
			},
			func(context.Context) error { ends.Add(1); return nil },
			func(ctx context.Context) (io.ReadCloser, error) {
				archive = ctx
				within(t, first, "the first keep")
				panic("archive panic")
			})
	})

	if p != "archive panic" {
		t.Errorf("the caller got the panic %v; want the one of the archive", p)
	}
	if ends.Load() != 1 || archive.Err() == nil {
		t.Errorf("the hold ended %d times, the context of the archive: %v; want once, and ended", ends.Load(), archive.Err())
	}
	before := keeps.Load()
	time.Sleep(50 * time.Millisecond)
	if after := keeps.Load(); after != before {
		t.Errorf("%d more keeps after the panic; want the goroutine gone", after-before)
	}
}

// A panic in the Close of the archive ends the hold too, once. [no database]
func TestSourceDownloadClosePanicEndsTheHold(t *testing.T) {
	t.Parallel()
	var steps []string
	rc := &gatedSource{
		ReadCloser: closeNote{strings.NewReader("x"), func() error { steps = append(steps, "archive closed"); panic("close panic") }},
		done:       func() { steps = append(steps, "hold ended") },
	}
	if p := panicOf(func() { _ = rc.Close() }); p != "close panic" {
		t.Errorf("the caller got the panic %v; want the one of the archive", p)
	}
	if err := rc.Close(); err != nil {
		t.Errorf("a second Close = %v; want nil", err)
	}
	if want := []string{"archive closed", "hold ended"}; !slices.Equal(steps, want) {
		t.Errorf("Close did %q; want %q", steps, want)
	}
}

// Postgres can store a take whose answer is lost. Its hold is ended, also when the
// request is over, so that the next try of the Job is not refused. A take that
// was refused ends nothing. [no database]
func TestSourceDownloadTakeWithALostAnswer(t *testing.T) {
	t.Parallel()
	lost := errors.New("connection reset")
	for _, c := range []struct {
		name               string
		ok                 bool
		takeErr, endErr    error
		wantEnds, wantWarn int
	}{
		{"the answer is lost", false, lost, nil, 1, 0},
		{"and the end fails too", false, lost, errors.New("database down"), 1, 1},
		{"taken", true, nil, nil, 0, 0},
		{"refused", false, nil, nil, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs lockedWriter
			e := &Engine{Config: &config.Config{}}
			req, endRequest := context.WithCancel(context.Background())
			defer endRequest()
			ends := 0
			ok, err := e.takeSource(req, slog.New(slog.NewTextHandler(&logs, nil)),
				func(context.Context) (bool, error) { endRequest(); return c.ok, c.takeErr },
				func(ctx context.Context) error {
					ends++
					if _, limit := ctxLeft(ctx); ctx.Err() != nil || !limit {
						t.Errorf("the end runs with context error %v, a limit: %v; want none, and a limit", ctx.Err(), limit)
					}
					return c.endErr
				})
			if ok != c.ok || err != c.takeErr {
				t.Errorf("takeSource = %v, %v; want %v, %v", ok, err, c.ok, c.takeErr)
			}
			if n := strings.Count(logs.String(), "level=WARN"); ends != c.wantEnds || n != c.wantWarn {
				t.Errorf("%d ends and %d warnings; want %d and %d\n%s", ends, n, c.wantEnds, c.wantWarn, logs.String())
			}
		})
	}
}

// After a panic of the platform's client the next download of the scan works.
func TestSourceDownloadAfterAPanic(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	broken := true
	env.Engine.Archives = func(string) (forge.ArchiveReader, bool) {
		return archiveFunc(func(context.Context, string, string) (io.ReadCloser, error) {
			if broken {
				panic("archive panic")
			}
			return io.NopCloser(strings.NewReader("archive")), nil
		}), true
	}
	sc, token := secRunning(t, env)
	if p := panicOf(func() { _, _, _ = env.Engine.OpenSecuritySource(env.ctx, sc.ID, token) }); p != "archive panic" {
		t.Fatalf("the caller got the panic %v; want the one of the archive", p)
	}
	broken = false
	rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("after the panic = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
	_ = rc.Close()
}

// A download that takes longer than one hold keeps every other one out, on any
// pod and also after its request ended. After Close the next one works.
func TestSourceDownloadIsKept(t *testing.T) {
	// 20 keeps in one hold: a slow machine can miss many of them.
	sourceTimes(t, 2*time.Second, 100*time.Millisecond)
	env := newSecurityEnv(t)
	other := env.newEngine(env.Engine.Config, env.Engine.Launcher)
	var archive context.Context
	archives := func(string) (forge.ArchiveReader, bool) {
		return archiveFunc(func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			archive = ctx
			return io.NopCloser(strings.NewReader("archive")), nil
		}), true
	}
	env.Engine.Archives, other.Archives = archives, archives
	sc, token := secRunning(t, env)

	req, endRequest := context.WithCancel(env.ctx)
	defer endRequest()
	rc, out, err := env.Engine.OpenSecuritySource(req, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("OpenSecuritySource = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
	defer rc.Close()
	if err := archive.Err(); err != nil {
		t.Errorf("the context of the archive ended when OpenSecuritySource returned: %v", err)
	}
	endRequest()
	for start := time.Now(); time.Since(start) < 3*time.Second; time.Sleep(100 * time.Millisecond) {
		if _, out, err := other.OpenSecuritySource(env.ctx, sc.ID, token); err != nil || out != security.Busy {
			t.Fatalf("a second download after %v = %v, %v; want Busy\n%s", time.Since(start), out, err, env.Logs())
		}
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	next, out, err := other.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("after Close = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
	if err := next.Close(); err != nil {
		t.Error(err)
	}
}

// When another pod has the hold, this download ends, and its Close leaves the
// hold of the other one alone.
func TestSourceDownloadStopsWhenItsHoldIsLost(t *testing.T) {
	sourceTimes(t, time.Minute, 50*time.Millisecond)
	env := newSecurityEnv(t)
	var archive context.Context
	env.Engine.Archives = func(string) (forge.ArchiveReader, bool) {
		return archiveFunc(func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			archive = ctx
			return io.NopCloser(strings.NewReader("archive")), nil
		}), true
	}
	sc, token := secRunning(t, env)
	rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("OpenSecuritySource = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
	defer rc.Close()

	execSQL(t, env, `UPDATE security_scans SET source_holder = 'another pod', source_until = clock_timestamp() + interval '1 hour'`)
	within(t, archive.Done(), "the end of the download")
	if err := rc.Close(); err != nil {
		t.Error(err)
	}

	if !querySQL(t, env, `SELECT source_holder = 'another pod' AND source_until > clock_timestamp() FROM security_scans`) {
		t.Error("the Close of the lost download changed the hold of the other pod")
	}
	if n := strings.Count(env.Logs(), "lost its hold"); n != 1 {
		t.Errorf("the lost hold is %d times in the log; want once\n%s", n, env.Logs())
	}
}

// When the tries can't be counted, the download is refused with an error that is
// not the platform's, and the platform is not asked.
func TestSourceDownloadNeedsTheDatabase(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	asked := 0
	env.Engine.Archives = func(string) (forge.ArchiveReader, bool) {
		return archiveFunc(func(context.Context, string, string) (io.ReadCloser, error) {
			asked++
			return io.NopCloser(strings.NewReader("archive")), nil
		}), true
	}
	sc, token := secRunning(t, env)
	execSQL(t, env, `ALTER TABLE security_scans RENAME COLUMN source_tries TO source_tries_gone`)
	rc, _, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	execSQL(t, env, `ALTER TABLE security_scans RENAME COLUMN source_tries_gone TO source_tries`)
	if rc != nil || err == nil || errors.Is(err, security.ErrNoSource) || asked != 0 {
		t.Fatalf("with no count = archive %v, error %v, the platform asked %d times; want an error of our own and no request",
			rc != nil, err, asked)
	}
	rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("when the database works again = %v, %v; want Stored", out, err)
	}
	_ = rc.Close()
}

// The engine keeps one download of a scan's source at a time, and 3 in all,
// a failed one counted too: a second download while one is open, or a 4th,
// is security.Busy, and the platform is not asked.
func TestOpenSecuritySourceOnceAtATime(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	asked := 0
	fail := true
	var archive context.Context
	env.Engine.Archives = func(string) (forge.ArchiveReader, bool) {
		return archiveFunc(func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			asked++
			archive = ctx
			if fail {
				return nil, errors.New("platform down")
			}
			return io.NopCloser(strings.NewReader("archive")), nil
		}), true
	}
	sc, token := secRunning(t, env)
	if _, _, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token); !errors.Is(err, security.ErrNoSource) {
		t.Fatalf("first try = %v; want ErrNoSource", err)
	}
	if archive.Err() == nil {
		t.Error("the context of an archive that the platform refused is still open")
	}
	fail = false
	rc, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("second try = %v, %v; want Stored", out, err)
	}
	if _, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token); err != nil || out != security.Busy {
		t.Errorf("a try while one is open = %v, %v; want Busy", out, err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	rc, out, err = env.Engine.OpenSecuritySource(env.ctx, sc.ID, token)
	if err != nil || out != security.Stored {
		t.Fatalf("third try = %v, %v; want Stored", out, err)
	}
	_ = rc.Close()
	if _, out, err := env.Engine.OpenSecuritySource(env.ctx, sc.ID, token); err != nil || out != security.Busy {
		t.Errorf("a 4th try = %v, %v; want Busy", out, err)
	}
	if asked != 3 {
		t.Errorf("the platform was asked %d times; want 3", asked)
	}
	// A wrong token takes no try. A repository runs one scan at a time, so
	// the first scan ends before the second one starts.
	secFinish(t, env, sc, store.SecurityResult{Status: store.SecurityFailed, UsageSource: "stats", Reason: "test"})
	other, otherToken := secRunning(t, env)
	for range securitySourceTries + 1 {
		if _, out, _ := env.Engine.OpenSecuritySource(env.ctx, other.ID, "wrong"); out != security.Unauthorized {
			t.Fatalf("wrong token = %v; want Unauthorized", out)
		}
	}
	if rc, out, err := env.Engine.OpenSecuritySource(env.ctx, other.ID, otherToken); err != nil || out != security.Stored {
		t.Errorf("after wrong tokens = %v, %v; want Stored", out, err)
	} else {
		_ = rc.Close()
	}
}

// archiveFunc is a forge.ArchiveReader from a function.
type archiveFunc func(ctx context.Context, project, commit string) (io.ReadCloser, error)

func (f archiveFunc) Archive(ctx context.Context, project, commit string) (io.ReadCloser, error) {
	return f(ctx, project, commit)
}
