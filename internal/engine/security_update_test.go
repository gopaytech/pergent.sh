package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
