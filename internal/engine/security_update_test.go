package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// A running scan's Job sends the findings it has so far. pergent.sh checks an
// update as it checks a result and keeps the newest good one.

// secUpdateBody is secBody as pergent sends it while the scan runs.
func secUpdateBody(t *testing.T, commit string, edit func(e *security.Envelope)) []byte {
	t.Helper()
	return secBody(t, commit, func(e *security.Envelope) {
		e.Status, e.Reason = "partial", "the scan is still running: 2 of 3 parts are done"
		if edit != nil {
			edit(e)
		}
	})
}

// secRawBody is an update with the text raw in place of the SARIF: secBody
// would encode it again.
func secRawBody(t *testing.T, raw string) []byte {
	t.Helper()
	body := secUpdateBody(t, sha('c'), func(e *security.Envelope) { e.SARIF = json.RawMessage(`"@sarif@"`) })
	return bytes.Replace(body, []byte(`"@sarif@"`), []byte(raw), 1)
}

// secBigSARIF is a SARIF with 1 finding, a few bytes under the limit. The rest
// is short values: as jsonb writes them, with a space after each comma, it is
// over the limit.
func secBigSARIF(t *testing.T) string {
	t.Helper()
	const item = `"a",`
	head := strings.TrimSuffix(string(secSARIF(t, secHit("fp1", "SQL built from input"))), "}") + `,"short":[`
	tail := `"a"]}`
	return head + strings.Repeat(item, (security.MaxSARIFBytes-len(head)-len(tail))/len(item)) + tail
}

// The pure part: which updates are taken, and why the others are not. why is
// always one of pergent.sh's own texts, never text of the body.
func TestSecurityUpdateCheck(t *testing.T) {
	t.Parallel()
	const key = "sk-held-llm-key-0123456789"
	asked := time.Unix(1_700_000_000, 0)
	full := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	scoped := full
	scoped.Categories = []string{"injection", "crypto-secrets"}
	cancelled := full
	cancelled.CancelRequestedAt = &asked
	// 8 MiB of spaces that go when the envelope is encoded again.
	spaces := strings.Repeat(" ", security.MaxSARIFBytes)
	// Go writes this character as 6 bytes and pergent could send it as 3.
	wide := strings.Repeat("\u2028", (7<<20)/3)

	for _, c := range []struct {
		name string
		sc   store.SecurityScan
		body []byte
		why  string
	}{
		{"good", full, secUpdateBody(t, sha('c'), nil), ""},
		{"good, its categories", scoped, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Categories = []string{"crypto-secrets", "injection"}
		}), ""},
		{"a cancel was asked for", cancelled, secUpdateBody(t, sha('c'), nil), ""},
		{"coverage up to the limit", full, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Coverage = &security.Coverage{Done: math.MaxInt32, Planned: math.MaxInt32}
		}), ""},
		{"coverage over the limit", full, bytes.Replace(secUpdateBody(t, sha('c'), nil), []byte(`"planned":3`),
			[]byte(`"planned":2147483648`), 1), msgUpdateUnreadable},
		{"status complete", full, secBody(t, sha('c'), nil), msgUpdateStatus},
		{"status failed", full, secUpdateBody(t, sha('c'), func(e *security.Envelope) { e.Status = "failed" }), msgUpdateStatus},
		{"another commit", full, secUpdateBody(t, sha('d'), nil), msgUpdateCommit},
		{"wrong categories", scoped, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Categories = []string{"injection"}
		}), msgUpdateCategories},
		{"a full scan with categories", full, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Categories = []string{"injection"}
		}), msgUpdateCategories},
		{"SARIF of another version", full, secRawBody(t, `{"version":"text of the body"}`), msgUpdateUnusable},
		{"SARIF of another shape", full, secRawBody(t, `{"version":12345}`), msgUpdateUnusable},
		{"SARIF over the limit only by its spaces", full, secRawBody(t, `{"version":"2.1.0",`+spaces+`"runs":[],"x":"`+key+`"}`),
			msgUpdateSARIFLarge},
		{"over the limit once encoded again", full, bytes.Replace(secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Skill.Name = "@skill@"
		}), []byte("@skill@"), []byte(wide), 1), msgUpdateUnusable},
		{"not JSON", full, []byte("text of the body"), msgUpdateUnreadable},
		{"not an envelope", full, []byte(`{"kind":"review"}`), msgUpdateUnreadable},
		{"a number that does not fit", full, []byte(`{"kind":12345}`), msgUpdateUnreadable},
		{"not UTF-8", full, secRawBody(t, "{\"version\":\"2.1.0\",\"x\":\"\xff\"}"), msgUpdateUnreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stored, _, why := securityUpdateOf(c.sc, c.body, []string{key})
			if why != c.why || (stored != nil) != (c.why == "") {
				t.Errorf("why = %q, %d bytes to store; want %q", why, len(stored), c.why)
			}
		})
	}
}

// What is stored holds no secret, wherever the body had it: nothing takes one
// out later. The rest of the update stays.
func TestSecurityUpdateWithholds(t *testing.T) {
	t.Parallel()
	const key = "sk-held-llm-key 0123456789"
	sc := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	// A reason is shown as one line, and only then does it hold the key.
	broken := strings.Replace(key, " ", "\n", 1)
	stored, withheld, why := securityUpdateOf(sc, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
		e.Reason, e.ContinueIgnored = "stopped "+broken, "no state for "+key
		e.State = map[string]string{"findings.json": "[]", "notes.md": "key " + key}
		e.SARIF = secSARIF(t, secHit("fp1", "SQL built from "+key), secHit("fp2", "a clean title"))
	}), []string{key})
	if why != "" {
		t.Fatalf("why = %q; want the update taken", why)
	}
	if withheld != 2 {
		t.Errorf("withheld %d; want 2 (state file, message)", withheld)
	}
	if strings.Contains(string(stored), "0123456789") {
		t.Errorf("stored holds the key: %s", stored)
	}

	res, _, in := securityResultOf(sc, stored, nil)
	if in.unusable != "" || res.Status != store.SecurityPartial || len(res.Findings) != 2 {
		t.Fatalf("read again = %s, %d findings, unusable %q; want partial, 2", res.Status, len(res.Findings), in.unusable)
	}
	if res.Findings[0].Title != security.Withheld || res.Findings[1].Title != "a clean title" {
		t.Errorf("titles = %q, %q", res.Findings[0].Title, res.Findings[1].Title)
	}
	if res.Reason != security.Withheld || res.ContinueNote != "continue ignored: "+security.Withheld {
		t.Errorf("reason %q, note %q; want both withheld", res.Reason, res.ContinueNote)
	}
	if want := map[string]string{"findings.json": "[]"}; !reflect.DeepEqual(res.State, want) {
		t.Errorf("state = %v; want %v", res.State, want)
	}
}

// The stored bytes give the same result as the body, now and each time they
// are read, and they are never bigger for a body full of characters that HTML
// escapes.
func TestSecurityUpdateRoundTrip(t *testing.T) {
	t.Parallel()
	full := store.SecurityScan{ID: "s1", Commit: sha('c'), Provider: "acme", Model: "big"}
	scoped := full
	scoped.Categories = []string{"injection"}
	same := func(t *testing.T, sc store.SecurityScan, body []byte) []byte {
		t.Helper()
		stored, _, why := securityUpdateOf(sc, body, nil)
		if why != "" {
			t.Fatalf("why = %q; want the update taken", why)
		}
		want, wantUsage, _ := securityResultOf(sc, body, nil)
		got, gotUsage, in := securityResultOf(sc, stored, nil)
		if in.unusable != "" || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotUsage, wantUsage) {
			t.Errorf("read again = %+v, usage %+v, unusable %q; want %+v, usage %+v", got, gotUsage, in.unusable, want, wantUsage)
		}
		again, _, why := securityUpdateOf(sc, stored, nil)
		if why != "" || !bytes.Equal(again, stored) {
			t.Errorf("the stored bytes change when they are taken again (why %q)", why)
		}
		return stored
	}

	t.Run("every field", func(t *testing.T) {
		same(t, scoped, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Reason = "the scan is still\x00 running"
			e.Categories = []string{"injection"}
			e.ContinueIgnored = "the skill changed"
			e.Compaction = &security.Compaction{Count: 3, Unread: true}
			e.Usage.Models[0].Tokens.Input = 1<<62 + 1
			e.State = map[string]string{"a\x00.json": "x\x00y \\u0000 \u2028 <&>", "big.json": strings.Repeat("x", 600<<10)}
			e.SARIF = secSARIF(t, secHit("fp\x001", "a <b> & c\x00 \\u0000 \u2028"))
		}))
	})
	t.Run("only what must be there", func(t *testing.T) {
		stored := same(t, full, []byte(`{"kind":"security","status":"partial","commit":"`+sha('c')+`","usage":{"source":"stats"}}`))
		env, err := security.ParseEnvelope(stored)
		if err != nil || env.Skill != nil || env.Coverage != nil || env.State != nil || env.Categories != nil ||
			env.Compaction != nil {
			t.Errorf("envelope = %+v, %v; want what was absent absent", env, err)
		}
	})
	t.Run("empty lists", func(t *testing.T) {
		stored := same(t, full, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
			e.Categories, e.State = []string{}, map[string]string{}
		}))
		env, err := security.ParseEnvelope(stored)
		if err != nil || env.Categories == nil || env.State == nil {
			t.Errorf("categories %v, state %v, %v; want empty, not absent", env.Categories, env.State, err)
		}
	})
	t.Run("short values up to the limit", func(t *testing.T) {
		same(t, full, secRawBody(t, secBigSARIF(t)))
	})
	t.Run("does not grow", func(t *testing.T) {
		// 7 MiB of these characters is 42 MiB when each is escaped.
		html := strings.Repeat("<&>", (7<<20)/3)
		body := secRawBody(t, `{"version":"2.1.0","runs":[{"results":[{"message":{"text":"`+html+`"}}]}]}`)
		if stored := same(t, full, body); len(stored) > len(body) {
			t.Errorf("stored %d bytes of a body of %d", len(stored), len(body))
		}
	})
}

// An update is stored and changes nothing else: the scan runs on and its token
// still works. A bad one keeps the last good one. After the result, an update
// is refused.
func TestUpdateSecurityScan(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)
	send := func(t *testing.T, token string, body []byte, want security.Outcome) {
		t.Helper()
		if out, err := env.Engine.UpdateSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != want {
			t.Fatalf("UpdateSecurityScan = %v, %v; want %v\n%s", out, err, want, env.Logs())
		}
	}
	// kept checks that the scan only runs and its update has the title.
	kept := func(t *testing.T, title string) {
		t.Helper()
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityRunning || got.Reason != "" || got.NewCount != 0 || got.HasSARIF ||
			got.CoverageDone != nil || got.UsageSource != "" {
			t.Errorf("scan = %+v; want it running, with no result", got)
		}
		if f := secFindings(t, env); len(f) != 0 {
			t.Errorf("findings = %+v; want none while the scan runs", f)
		}
		if !secUsageRows(t, env, sc, 0) {
			t.Errorf("usage rows: want none while the scan runs")
		}
		u, ok, err := env.Store.SecurityUpdate(env.ctx, sc.ID)
		if err != nil || !ok {
			t.Fatalf("SecurityUpdate = %v, %v; want one", ok, err)
		}
		res, _, in := securityResultOf(got, u.Envelope, nil)
		if in.unusable != "" || len(res.Findings) != 1 || res.Findings[0].Title != title {
			t.Errorf("update = %+v, unusable %q; want the finding %q", res.Findings, in.unusable, title)
		}
		if strings.Contains(string(u.Envelope), token) {
			t.Errorf("the stored update holds the token")
		}
	}
	titled := func(title string) func(e *security.Envelope) {
		return func(e *security.Envelope) { e.SARIF = secSARIF(t, secHit("fp1", title)) }
	}

	send(t, "wrong", secUpdateBody(t, sha('c'), nil), security.Unauthorized)
	send(t, token, secUpdateBody(t, sha('c'), titled("the first title")), security.Stored)
	kept(t, "the first title")
	send(t, token, secUpdateBody(t, sha('c'), titled("sent with "+token)), security.Stored)
	kept(t, security.Withheld)
	if logs := env.Logs(); strings.Count(logs, "texts that held a secret were withheld") != 1 || !strings.Contains(logs, "count=1") {
		t.Errorf("logs = %s; want one line, for the one text withheld", logs)
	}

	send(t, token, secUpdateBody(t, sha('d'), titled("of another commit")), security.Invalid)
	send(t, token, secBody(t, sha('c'), titled("complete")), security.Invalid)
	kept(t, security.Withheld)
	if logs := env.Logs(); !strings.Contains(logs, msgUpdateCommit) || !strings.Contains(logs, msgUpdateStatus) ||
		strings.Contains(logs, "of another commit") || strings.Contains(logs, token) {
		t.Errorf("logs = %s; want why, with no title and no token", logs)
	}

	// The scan still runs after a cancel, so its update is taken.
	if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID); err != nil {
		t.Fatalf("CancelSecurityScan: %v", err)
	}
	send(t, token, secUpdateBody(t, sha('c'), titled("after the cancel")), security.Stored)
	kept(t, "after the cancel")

	if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), nil)); err != nil ||
		out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v; want Stored", out, err)
	}
	if f := secFindings(t, env); len(f) != 1 || f[0].Title != "SQL built from input" {
		t.Errorf("findings = %+v; want the result's", f)
	}
	send(t, token, secUpdateBody(t, sha('c'), nil), security.Conflict)
}

// The scan changes after its token was checked and before the update is
// stored: nothing is stored, and the answer says what changed.
func TestUpdateSecurityScanThatChanges(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, set string
		want      security.Outcome
	}{
		{"it ended", `state = 'failed', token_hash = NULL`, security.Conflict},
		{"it has another token", `token_hash = '\x00'`, security.Unauthorized},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := newSecurityEnv(t)
			sc, token := secRunning(t, env)
			cfg, err := pgx.ParseConfig(env.dbURL)
			if err != nil {
				t.Fatal(err)
			}
			cfg.RuntimeParams["search_path"] = env.schema
			conn, err := pgx.ConnectConfig(env.ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(env.ctx)
			tx, err := conn.Begin(env.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(env.ctx) //nolint:errcheck // committed below
			var pid int32
			if err := tx.QueryRow(env.ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(env.ctx, `UPDATE security_scans SET `+c.set+` WHERE id = $1::uuid`, sc.ID); err != nil {
				t.Fatal(err)
			}

			type result struct {
				out security.Outcome
				err error
			}
			got := make(chan result, 1)
			go func() {
				out, err := env.Engine.UpdateSecurityScan(env.ctx, sc.ID, token, secUpdateBody(t, sha('c'), nil))
				got <- result{out, err}
			}()
			eventually(t, "the update to wait for the scan's row", func() bool {
				return querySQL(t, env, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE %d = ANY (pg_blocking_pids(pid)))`, pid))
			})
			if err := tx.Commit(env.ctx); err != nil {
				t.Fatal(err)
			}
			if res := <-got; res.err != nil || res.out != c.want {
				t.Errorf("UpdateSecurityScan = %v, %v; want %v", res.out, res.err, c.want)
			}
			if !querySQL(t, env, `SELECT NOT EXISTS (SELECT 1 FROM security_scan_updates)`) {
				t.Errorf("an update was stored")
			}
		})
	}
}

// secEnd is an end of a scan that pergent.sh decides itself, with no result.
type secEnd struct {
	name      string
	substrate bool
	end       func(t *testing.T, env *testEnv, sc store.SecurityScan)
	// How the scan ends without an update, and the reason with one.
	state, reason, updated string
}

var secEnds = []secEnd{
	{"the Job failed", false, func(t *testing.T, env *testEnv, sc store.SecurityScan) { secFailJob(t, env, sc) },
		store.SecurityFailed, "the scan Job ended without a result",
		"the scan Job ended without a result; the findings are from the last update"},
	{"out of memory", false, func(t *testing.T, env *testEnv, sc store.SecurityScan) {
		at := env.Now()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: sc.JobName + "-abcde", Namespace: testNamespace,
				Labels: map[string]string{"job-name": sc.JobName}, CreationTimestamp: metav1.NewTime(at.Add(-time.Minute))},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
				terminatedStatus("pergent", 137, "OOMKilled", at.Add(-time.Minute), at)}},
		}
		if _, err := env.Kube.CoreV1().Pods(testNamespace).Create(env.ctx, pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		secFailJob(t, env, sc)
	}, store.SecurityFailed, "the scan ran out of memory",
		"the scan ran out of memory; the findings are from the last update"},
	{"past the deadline", false, func(_ *testing.T, env *testEnv, sc store.SecurityScan) { secPassDeadline(env, sc) },
		store.SecurityFailed, "the scan took longer than its timeout",
		"the scan took longer than its timeout; the findings are from the last update"},
	{"cancelled, nothing sent", false, secCancelUnanswered, store.SecurityPartial, "cancelled", "cancelled"},
	{"cancelled on Substrate", true, func(t *testing.T, env *testEnv, sc store.SecurityScan) {
		secCancel(t, env, sc)
		env.Engine.stopCancelledScans(env.ctx)
	}, store.SecurityPartial, "cancelled", "cancelled"},
}

// secFailJob makes the Job of sc fail now. The scan waits for a post until the
// grace time has passed.
func secFailJob(t *testing.T, env *testEnv, sc store.SecurityScan) {
	t.Helper()
	j := secJob(t, env, sc.ID)
	j.Status.Conditions = []batchv1.JobCondition{jobCond(batchv1.JobFailed, "BackoffLimitExceeded", env.Now())}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).UpdateStatus(env.ctx, j, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	secSweep(env)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning {
		t.Fatalf("scan = %s %q in the grace time; want it running", got.State, got.Reason)
	}
	env.SetNow(env.Now().Add(securityCancelGrace))
	secSweep(env)
}

func secPassDeadline(env *testEnv, sc store.SecurityScan) {
	env.SetNow(sc.Deadline.Add(time.Second))
	secSweep(env)
}

func secCancel(t *testing.T, env *testEnv, sc store.SecurityScan) {
	t.Helper()
	if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID); err != nil {
		t.Fatalf("CancelSecurityScan: %v", err)
	}
}

// secCancelUnanswered cancels sc, whose Job then posts nothing in the grace time.
func secCancelUnanswered(t *testing.T, env *testEnv, sc store.SecurityScan) {
	t.Helper()
	secCancel(t, env, sc)
	env.SetNow(env.Now().Add(securityCancelGrace + time.Second))
	secSweep(env)
}

// start gives a new environment with a scan that has run for a minute, and
// the token of the scan.
func (c secEnd) start(t *testing.T) (*testEnv, store.SecurityScan, string) {
	t.Helper()
	if !c.substrate {
		env := newSecurityEnv(t)
		serveLog(env, "scanning\n")
		sc, token := secRunning(t, env)
		env.SetNow(env.Now().Add(time.Minute))
		return env, sc, token
	}
	env, f := secSubstrate(t)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityRunning || got.Runner != store.RunnerSubstrate {
		t.Fatalf("scan = %s %q on %q; want it running on Substrate\n%s", got.State, got.Reason, got.Runner, env.Logs())
	}
	env.SetNow(env.Now().Add(time.Minute))
	return env, got, f.tokens[got.JobName]
}

// secSendUpdate sends an update that must be taken.
func secSendUpdate(t *testing.T, env *testEnv, sc store.SecurityScan, token string, body []byte) {
	t.Helper()
	if out, err := env.Engine.UpdateSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
		t.Fatalf("UpdateSecurityScan = %v, %v; want Stored\n%s", out, err, env.Logs())
	}
}

// secEnded checks how the scan id ended and that no update is left, and
// returns the scan.
func secEnded(t *testing.T, env *testEnv, id, state, reason string) store.SecurityScan {
	t.Helper()
	got := secScan(t, env, id)
	if got.State != state || got.Reason != reason {
		t.Fatalf("scan = %s %q; want %s %q\n%s", got.State, got.Reason, state, reason, env.Logs())
	}
	if !querySQL(t, env, `SELECT NOT EXISTS (SELECT 1 FROM security_scan_updates)`) {
		t.Errorf("an update is left after the scan ended")
	}
	return got
}

// secNothingKept checks that the scan ended with no finding, no usage and
// nothing to continue from.
func secNothingKept(t *testing.T, env *testEnv, sc store.SecurityScan) {
	t.Helper()
	if sc.NewCount != 0 || sc.HasSARIF || sc.CoverageDone != nil || sc.UsageSource != "" || !secUsageRows(t, env, sc, 0) {
		t.Errorf("scan = %+v; want nothing kept", sc)
	}
	if f := secFindings(t, env); len(f) != 0 {
		t.Errorf("findings = %+v; want none", f)
	}
	if base, err := env.Store.ContinueBase(env.ctx, testInstance, testProjectPath); err != nil || base != nil {
		t.Errorf("ContinueBase = %+v, %v; want none", base, err)
	}
}

// secEntryUsage reports whether the only usage row of sc has the tokens in and
// out, on the entry of the scan.
func secEntryUsage(t *testing.T, env *testEnv, sc store.SecurityScan, in, out int) bool {
	t.Helper()
	return querySQL(t, env, fmt.Sprintf(`SELECT count(*) = 1 AND COALESCE(bool_and(skill = '%s'
			AND provider = 'anthropic' AND model = 'claude-sonnet-4' AND tokens_in = %d AND tokens_out = %d), false)
		FROM run_usage WHERE run_id = '%s'::uuid`, security.UsageSkill, in, out, sc.RunID))
}

// A scan that pergent.sh ends itself keeps the last update: it is partial,
// with the findings, the coverage, the state and the tokens of the update.
func TestSecurityEndKeepsUpdate(t *testing.T) {
	t.Parallel()
	for _, c := range secEnds {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env, sc, token := c.start(t)
			secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
				e.Coverage = &security.Coverage{Done: 2, Planned: 5}
				e.State = map[string]string{"findings.json": `["early"]`}
				// Tokens with no model count on the scan's own entry.
				e.Usage.Models, e.Usage.Tokens = nil, security.Tokens{Input: 321, Output: 45}
			}))
			c.end(t, env, sc)

			got := secEnded(t, env, sc.ID, store.SecurityPartial, c.updated)
			if got.NewCount != 1 || got.FixedCount != 0 || !got.HasSARIF || got.UsageSource != "stats" ||
				got.SkillName != "security-audit" {
				t.Errorf("scan = %+v; want what the update has", got)
			}
			if got.CoverageDone == nil || *got.CoverageDone != 2 || got.CoveragePlanned == nil || *got.CoveragePlanned != 5 {
				t.Errorf("coverage = %v of %v; want 2 of 5", got.CoverageDone, got.CoveragePlanned)
			}
			if f := secFindings(t, env); len(f) != 1 || f[0].Fingerprint != "fp1" || f[0].State != "open" ||
				f[0].FirstScanID != sc.ID {
				t.Errorf("findings = %+v; want fp1, open, new in this scan", f)
			}
			if !secEntryUsage(t, env, sc, 321, 45) {
				t.Errorf("usage: want 1 row with the tokens of the update")
			}
			base, err := env.Store.ContinueBase(env.ctx, testInstance, testProjectPath)
			if err != nil || base == nil || base.ID != sc.ID {
				t.Errorf("ContinueBase = %+v, %v; want this scan", base, err)
			}
			state, ok, err := env.Store.SecurityScanState(env.ctx, sc.ID)
			if want := map[string]string{"findings.json": `["early"]`}; err != nil || !ok || !reflect.DeepEqual(state, want) {
				t.Errorf("state = %v, %v, %v; want %v", state, ok, err, want)
			}
			if logs := env.Logs(); !strings.Contains(logs, "state=partial") || !strings.Contains(logs, "update=true") ||
				strings.Contains(logs, "SQL built from input") {
				t.Errorf("logs = %s; want the stored state and that an update was used, with no title", logs)
			}
		})
	}
}

// With no update, a scan that pergent.sh ends itself keeps nothing.
func TestSecurityEndWithNoUpdate(t *testing.T) {
	t.Parallel()
	for _, c := range secEnds {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env, sc, _ := c.start(t)
			c.end(t, env, sc)
			secNothingKept(t, env, secEnded(t, env, sc.ID, c.state, c.reason))
			if logs := env.Logs(); !strings.Contains(logs, "state="+c.state) || !strings.Contains(logs, "update=false") {
				t.Errorf("logs = %s; want the state, and that no update was used", logs)
			}
		})
	}
}

// An update never fixes a finding, also when the scan ends with it.
func TestSecurityEndFixesNothing(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	first, token := secRunning(t, env)
	if out, err := env.Engine.CompleteSecurityScan(env.ctx, first.ID, token, secBody(t, sha('c'), func(e *security.Envelope) {
		e.SARIF = secSARIF(t, secHit("old", "an old finding"))
	})); err != nil || out != security.Stored {
		t.Fatalf("CompleteSecurityScan = %v, %v; want Stored", out, err)
	}

	sc, token := secRunning(t, env)
	secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), nil))
	secPassDeadline(env, sc)
	got := secEnded(t, env, sc.ID, store.SecurityPartial, "the scan took longer than its timeout; the findings are from the last update")
	if got.NewCount != 1 || got.FixedCount != 0 {
		t.Errorf("new %d, fixed %d; want 1, 0", got.NewCount, got.FixedCount)
	}
	states := map[string]string{}
	for _, f := range secFindings(t, env) {
		states[f.Fingerprint] = f.State
	}
	if want := map[string]string{"old": "open", "fp1": "open"}; !reflect.DeepEqual(states, want) {
		t.Errorf("findings = %v; want %v", states, want)
	}
}

// A Continue of a scan that died with its last update, or of a scoped one, gets
// the findings of the scans before it too, back to a complete full one, so a
// complete scan does not mark them fixed by mistake.
func TestSecurityContinueChain(t *testing.T) {
	t.Parallel()
	// next launches a Continue of the scan from, a full one with no categories,
	// and returns it with its token.
	next := func(t *testing.T, env *testEnv, from store.SecurityScan, categories ...string) (store.SecurityScan, string) {
		t.Helper()
		sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{
			Instance: testInstance, Project: testProjectPath, ProjectID: testProjectID, Branch: "main", Commit: sha('c'),
			StartedBy: "maya", TimeoutSeconds: 3600, Mode: store.SecurityModeContinue, ContinuedFrom: from.ID,
			Categories: categories,
		}, env.Now())
		if err != nil {
			t.Fatalf("QueueSecurityScan: %v", err)
		}
		secLaunch(env)
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityRunning || secJob(t, env, sc.ID) == nil {
			t.Fatalf("scan = %s %q with no Job\n%s", got.State, got.Reason, env.Logs())
		}
		return got, string(secSecret(t, env, sc.ID).Data["result-token"])
	}
	// found makes an envelope with the findings fps, in the SARIF and in the
	// state, and a ledger of its own. fp-y is of web-auth, the others are of
	// injection.
	found := func(t *testing.T, ledger string, fps ...string) func(e *security.Envelope) {
		t.Helper()
		return func(e *security.Envelope) {
			var hits []map[string]any
			var records []string
			for _, fp := range fps {
				hit := secHit(fp, "the finding "+fp)
				hit["ruleId"] = "ATTACK-CLASSES.md#Injection"
				if fp == "fp-y" {
					hit["ruleId"] = "WEB-PROTOCOL-AND-AUTH.md#Session"
				}
				hits = append(hits, hit)
				records = append(records, `{"fingerprint":"`+fp+`"}`)
			}
			e.SARIF = secSARIF(t, hits...)
			e.State = map[string]string{"findings.json": "[" + strings.Join(records, ",") + "]", "coverage-ledger.json": ledger}
		}
	}
	complete := func(t *testing.T, env *testEnv, sc store.SecurityScan, token string, body []byte) store.SecurityScan {
		t.Helper()
		if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, body); err != nil || out != security.Stored {
			t.Fatalf("CompleteSecurityScan = %v, %v; want Stored\n%s", out, err, env.Logs())
		}
		return secScan(t, env, sc.ID)
	}
	// dies ends the running scan sc with an update that has only fp-y.
	dies := func(t *testing.T, env *testEnv, sc store.SecurityScan, token string) store.SecurityScan {
		t.Helper()
		secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), found(t, `{"of":"B"}`, "fp-y")))
		secPassDeadline(env, sc)
		return secEnded(t, env, sc.ID, store.SecurityPartial,
			"the scan took longer than its timeout; the findings are from the last update")
	}
	// prior checks the findings, the ledger and the note of the Continue sc.
	prior := func(t *testing.T, env *testEnv, sc store.SecurityScan, want ...string) {
		t.Helper()
		p := scopePriorOf(t, env, sc.ID)
		if got := p.fingerprints(t); !reflect.DeepEqual(got, want) {
			t.Errorf("findings of the prior = %v; want %v", got, want)
		}
		if !p.HasKey || p.State["coverage-ledger.json"] != `{"of":"B"}` || sc.ContinueNote != "" {
			t.Errorf("prior = %+v, note %q; want a Continue with the base's ledger and no note", p, sc.ContinueNote)
		}
	}
	// open checks that the findings are fp-x and fp-y, both open.
	open := func(t *testing.T, env *testEnv, when string) {
		t.Helper()
		states := map[string]string{}
		for _, f := range secFindings(t, env) {
			states[f.Fingerprint] = f.State
		}
		if want := map[string]string{"fp-x": "open", "fp-y": "open"}; !reflect.DeepEqual(states, want) {
			t.Errorf("findings after %s = %v; want %v", when, states, want)
		}
	}
	// ends completes the full scan sc with fp-x and fp-y, which stay open.
	ends := func(t *testing.T, env *testEnv, sc store.SecurityScan, token string) {
		t.Helper()
		sc = complete(t, env, sc, token, secBody(t, sha('c'), found(t, `{"of":"C"}`, "fp-x", "fp-y")))
		if sc.State != store.SecurityComplete || len(sc.Categories) != 0 || sc.FixedCount != 0 {
			t.Errorf("scan C = %s %q, categories %v, fixed %d; want complete, full, 0", sc.State, sc.Reason, sc.Categories, sc.FixedCount)
		}
		open(t, env, "scan C")
	}

	t.Run("after a partial scan", func(t *testing.T) {
		t.Parallel()
		env := newSecurityEnv(t)
		scopeOn(env)
		a, token := secRunning(t, env)
		a = complete(t, env, a, token, secUpdateBody(t, sha('c'), found(t, `{"of":"A"}`, "fp-x")))
		if a.State != store.SecurityPartial {
			t.Fatalf("scan A = %s %q; want partial", a.State, a.Reason)
		}
		b, token := next(t, env, a)
		b = dies(t, env, b, token)

		c, token := next(t, env, b)
		prior(t, env, c, "fp-y", "fp-x")
		ends(t, env, c, token)
	})
	t.Run("through a complete scoped scan", func(t *testing.T) {
		t.Parallel()
		env := newSecurityEnv(t)
		scopeOn(env)
		a, token := secRunning(t, env)
		a = complete(t, env, a, token, secUpdateBody(t, sha('c'), found(t, `{"of":"A"}`, "fp-x")))
		if a.State != store.SecurityPartial {
			t.Fatalf("scan A = %s %q; want partial", a.State, a.Reason)
		}
		// It does not look at the category of fp-x, so that one stays open.
		b, token := next(t, env, a, "web-auth")
		b = complete(t, env, b, token, secBody(t, sha('c'), func(e *security.Envelope) {
			found(t, `{"of":"B"}`, "fp-y")(e)
			e.Categories = []string{"web-auth"}
		}))
		if b.State != store.SecurityComplete || len(b.Categories) != 1 || b.FixedCount != 0 {
			t.Fatalf("scan B = %s %q, categories %v, fixed %d; want complete, scoped, 0", b.State, b.Reason, b.Categories, b.FixedCount)
		}
		open(t, env, "scan B")

		c, token := next(t, env, b)
		prior(t, env, c, "fp-y", "fp-x")
		ends(t, env, c, token)
	})
	t.Run("stops at a complete full scan", func(t *testing.T) {
		t.Parallel()
		env := newSecurityEnv(t)
		scopeOn(env)
		old, token := secRunning(t, env)
		old = complete(t, env, old, token, secUpdateBody(t, sha('c'), found(t, `{"of":"old"}`, "fp-old")))
		// It does not list fp-old, so that one is fixed.
		a, token := next(t, env, old)
		a = complete(t, env, a, token, secBody(t, sha('c'), found(t, `{"of":"A"}`, "fp-x")))
		if a.State != store.SecurityComplete || len(a.Categories) != 0 || a.FixedCount != 1 {
			t.Fatalf("scan A = %s %q, categories %v, fixed %d; want complete, full, 1", a.State, a.Reason, a.Categories, a.FixedCount)
		}
		b, token := next(t, env, a)
		b = dies(t, env, b, token)

		c, _ := next(t, env, b)
		prior(t, env, c, "fp-y", "fp-x")
	})
}

// A result that arrives ends the scan, whatever the update has. One that can't
// be used fails the scan, and the update does not replace it.
func TestSecurityResultBeatsUpdate(t *testing.T) {
	t.Parallel()
	post := func(edit func(e *security.Envelope)) func(t *testing.T, env *testEnv, sc store.SecurityScan, token string) {
		return func(t *testing.T, env *testEnv, sc store.SecurityScan, token string) {
			t.Helper()
			if out, err := env.Engine.CompleteSecurityScan(env.ctx, sc.ID, token, secBody(t, sha('c'), edit)); err != nil ||
				out != security.Stored {
				t.Fatalf("CompleteSecurityScan = %v, %v; want Stored", out, err)
			}
		}
	}
	for _, c := range []struct {
		name          string
		post          func(t *testing.T, env *testEnv, sc store.SecurityScan, token string)
		state, reason string
		findings      []string
	}{
		{"a good result", post(nil), store.SecurityComplete, "", []string{"fp1"}},
		{"one that can't be used", post(func(e *security.Envelope) { e.SARIF = json.RawMessage(`{"version":"2.0.0","runs":[]}`) }),
			store.SecurityFailed, `pergent sent a result pergent.sh couldn't use: the SARIF version must be 2.1.0, got "2.0.0"`, nil},
		{"one over 12 MiB", func(t *testing.T, env *testEnv, sc store.SecurityScan, token string) {
			t.Helper()
			if err := env.Engine.SecurityTooLarge(env.ctx, sc.ID, token); err != nil {
				t.Fatal(err)
			}
		}, store.SecurityFailed, "the scan Job sent a result over 12 MiB", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := newSecurityEnv(t)
			sc, token := secRunning(t, env)
			secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), func(e *security.Envelope) {
				e.SARIF = secSARIF(t, secHit("early", "only in the update"))
			}))
			c.post(t, env, sc, token)
			secEnded(t, env, sc.ID, c.state, c.reason)
			var got []string
			for _, f := range secFindings(t, env) {
				got = append(got, f.Fingerprint)
			}
			if !reflect.DeepEqual(got, c.findings) {
				t.Errorf("findings = %v; want %v", got, c.findings)
			}
		})
	}
}

// An update as big as it can be is still good at the end.
func TestSecurityEndBigUpdate(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)
	secSendUpdate(t, env, sc, token, secRawBody(t, secBigSARIF(t)))
	secPassDeadline(env, sc)
	got := secEnded(t, env, sc.ID, store.SecurityPartial, "the scan took longer than its timeout; the findings are from the last update")
	if got.NewCount != 1 || !got.HasSARIF {
		t.Errorf("new %d, SARIF %v; want 1, and the SARIF", got.NewCount, got.HasSARIF)
	}
}

// An update that can't be read again, or that can't be stored as a result, does
// not keep the scan running: it ends as with no update.
func TestSecurityEndUnusableUpdate(t *testing.T) {
	t.Parallel()
	// Half of a character: json takes it, and jsonb refuses it.
	surrogate := secRawBody(t, `{"version":"2.1.0","runs":[{"results":[{"message":{"text":"SQL half \ud800"}}]}]}`)
	// Each count is good, and the sum for the model is below 0.
	overflow := secUpdateBody(t, sha('c'), func(e *security.Envelope) {
		m := security.ModelUsage{Provider: "acme", Model: "big", Tokens: security.Tokens{Input: math.MaxInt64}}
		e.Usage.Models = []security.ModelUsage{m, m}
	})
	const (
		unread   = "the last update can't be used"
		unstored = "ending the scan with its last update failed"
		tooLong  = "the scan took longer than its timeout"
	)
	timedOut := func(_ *testing.T, env *testEnv, sc store.SecurityScan) { secPassDeadline(env, sc) }
	for _, c := range []struct {
		name          string
		sent          []byte
		replace       string // stored in place of the update that was sent
		end           func(t *testing.T, env *testEnv, sc store.SecurityScan)
		state, reason string
		log, sqlstate string // the sqlstate is a prefix
		times         int    // of log
	}{
		{"half of a character", surrogate, "", timedOut, store.SecurityFailed, tooLong, unstored, "22", 2},
		{"half of a character, cancelled", surrogate, "", secCancelUnanswered, store.SecurityPartial, "cancelled", unstored, "22", 2},
		{"tokens that overflow", overflow, "", timedOut, store.SecurityFailed, tooLong, unstored, "23514", 2},
		{"not an envelope", secUpdateBody(t, sha('c'), nil), `{"kind":"SQL half"}`, timedOut, store.SecurityFailed, tooLong,
			unread, "", 1},
		{"coverage over the limit", secUpdateBody(t, sha('c'), nil), `{"kind":"security","status":"partial","commit":"` + sha('c') +
			`","usage":{"source":"stats"},"coverage":{"done":1,"planned":5000000000}}`, timedOut, store.SecurityFailed, tooLong,
			unread, "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := newSecurityEnv(t)
			sc, token := secRunning(t, env)
			secSendUpdate(t, env, sc, token, c.sent)
			if c.replace != "" {
				execSQL(t, env, `UPDATE security_scan_updates SET envelope = '`+c.replace+`'`)
			}
			c.end(t, env, sc)
			secNothingKept(t, env, secEnded(t, env, sc.ID, c.state, c.reason))
			logs := env.Logs()
			if strings.Count(logs, c.log) != c.times || !strings.Contains(logs, "update=false") || strings.Contains(logs, "SQL") {
				t.Errorf("logs = %s; want %q %d times, and no text of the update", logs, c.log, c.times)
			}
			if c.sqlstate != "" && strings.Count(logs, "sqlstate="+c.sqlstate) != c.times {
				t.Errorf("logs = %s; want the sqlstate %s %d times", logs, c.sqlstate, c.times)
			}
		})
	}
}

// secFailEnds makes the next n ends of a scan fail in the database. A sequence
// counts them, because a rollback does not undo it.
func secFailEnds(t *testing.T, env *testEnv, n int) {
	t.Helper()
	execSQL(t, env, `CREATE SEQUENCE scan_ends`)
	execSQL(t, env, fmt.Sprintf(`CREATE FUNCTION fail_scan_end() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('scan_ends') <= %d THEN RAISE EXCEPTION 'text of the error'; END IF;
			RETURN NEW;
		END $$`, n))
	execSQL(t, env, `CREATE TRIGGER fail_scan_end BEFORE UPDATE ON security_scans FOR EACH ROW
		WHEN (OLD.state = 'running' AND NEW.state <> 'running') EXECUTE FUNCTION fail_scan_end()`)
}

// An end with the update that fails is tried once more, and then the scan ends
// without it. When that fails too, the scan runs on with its update, and the
// next sweep ends it.
func TestSecurityEndTriesAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fails   int
		running bool // after the first sweep
		found   int
	}{
		{fails: 1, found: 1},
		{fails: 2, found: 0},
		{fails: 3, running: true, found: 1},
	} {
		t.Run(fmt.Sprintf("%d fail", c.fails), func(t *testing.T) {
			t.Parallel()
			env := newSecurityEnv(t)
			sc, token := secRunning(t, env)
			secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), nil))
			secFailEnds(t, env, c.fails)
			secCancelUnanswered(t, env, sc)
			if got := secScan(t, env, sc.ID); (got.State == store.SecurityRunning) != c.running {
				t.Fatalf("scan = %s %q; want it running %v\n%s", got.State, got.Reason, c.running, env.Logs())
			}
			// Only an end without the update logs the text of its error.
			if logs := env.Logs(); strings.Count(logs, "sqlstate=P0001") != min(c.fails, 2) ||
				strings.Contains(logs, "text of the error") != c.running {
				t.Errorf("logs = %s; want the code of each failed try with the update, not its text", logs)
			}
			secSweep(env)
			if got := secEnded(t, env, sc.ID, store.SecurityPartial, "cancelled"); got.NewCount != c.found {
				t.Errorf("new = %d; want %d", got.NewCount, c.found)
			}
		})
	}
}

// When the update can't be read, the scan runs on, and the next sweep ends it
// with the update.
func TestSecurityEndReadsAgain(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, token := secRunning(t, env)
	secSendUpdate(t, env, sc, token, secUpdateBody(t, sha('c'), nil))
	execSQL(t, env, "ALTER TABLE security_scan_updates RENAME TO gone")
	secCancelUnanswered(t, env, sc)
	execSQL(t, env, "ALTER TABLE gone RENAME TO security_scan_updates")
	if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning {
		t.Fatalf("scan = %s %q; want it running\n%s", got.State, got.Reason, env.Logs())
	}
	secSweep(env)
	if got := secEnded(t, env, sc.ID, store.SecurityPartial, "cancelled"); got.NewCount != 1 {
		t.Errorf("new = %d; want the finding of the update", got.NewCount)
	}
}

// A launch that fails can leave a Job that ran and sent an update. Its tokens
// count on the entry the Job got.
func TestSecurityEndOfAFailedLaunch(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.PermissionDenied, "refused"))
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	body := secUpdateBody(t, sha('c'), func(e *security.Envelope) {
		e.Usage.Models, e.Usage.Tokens = nil, security.Tokens{Input: 321, Output: 45}
	})
	f.during = func(string) {
		execSQL(t, env, fmt.Sprintf(`INSERT INTO security_scan_updates (scan_id, received_at, envelope)
			VALUES ('%s', '%s', '%s')`, sc.ID, env.Now().Format(time.RFC3339), body))
	}
	secLaunch(env)
	secEnded(t, env, sc.ID, store.SecurityPartial, msgSecurityStart+"; the findings are from the last update")
	if !secEntryUsage(t, env, sc, 321, 45) {
		t.Errorf("usage: want 1 row on the scan's entry")
	}
}
