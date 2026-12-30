package security

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const goodCommit = "0123456789abcdef0123456789abcdef01234567"

// sha256Commit is a commit of a SHA-256 repository.
const sha256Commit = goodCommit + "89abcdef0123456789abcdef"

// body makes a small valid envelope; edit replaces text in it.
func body(edit ...string) []byte {
	s := `{"kind":"security","status":"complete","commit":"` + goodCommit + `","usage":{"source":"stats","tokens":{"input":1}},"sarif":{"version":"2.1.0","runs":[]}}`
	for i := 0; i+1 < len(edit); i += 2 {
		s = strings.Replace(s, edit[0+i], edit[1+i], 1)
	}
	return []byte(s)
}

func TestParseEnvelope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    []byte
		status  string
		source  string
		skill   string
		commit  string // goodCommit when empty
		wantErr bool
	}{
		{name: "complete", body: fixture(t, "complete.json"), status: "complete", source: "stats", skill: "security-audit"},
		{name: "partial", body: fixture(t, "partial.json"), status: "partial", source: "stats_poll", skill: "security-audit"},
		{name: "failed with an empty skill", body: fixture(t, "failed.json"), status: "failed", source: "stream", skill: ""},
		{name: "unknown top-level field", body: body(`"kind"`, `"extra":1,"kind"`), status: "complete", source: "stats"},
		{name: "no skill key", body: body(), status: "complete", source: "stats"},
		{name: "kind review", body: body(`"security"`, `"review"`), wantErr: true},
		{name: "status done", body: body(`"complete"`, `"done"`), wantErr: true},
		{name: "source other", body: body(`"stats"`, `"other"`), wantErr: true},
		{name: "short commit", body: body(goodCommit, "0123abc"), wantErr: true},
		{name: "upper-case commit", body: body(goodCommit, strings.ToUpper(goodCommit)), wantErr: true},
		{name: "SHA-256 commit", body: body(goodCommit, sha256Commit), status: "complete", source: "stats", commit: sha256Commit},
		{name: "41-hex commit", body: body(goodCommit, goodCommit+"a"), wantErr: true},
		{name: "65-hex commit", body: body(goodCommit, sha256Commit+"a"), wantErr: true},
		{name: "negative input", body: body(`"input":1`, `"input":-1`), wantErr: true},
		{name: "negative steps", body: body(`"source":"stats"`, `"source":"stats","steps":-2`), wantErr: true},
		{name: "negative coverage", body: body(`"sarif"`, `"coverage":{"done":-1,"planned":2},"sarif"`), wantErr: true},
		{name: "coverage up to the limit", body: body(`"sarif"`, `"coverage":{"done":2147483647,"planned":2147483647},"sarif"`),
			status: "complete", source: "stats"},
		{name: "coverage done over the limit", body: body(`"sarif"`, `"coverage":{"done":2147483648,"planned":2},"sarif"`), wantErr: true},
		{name: "coverage planned over the limit", body: body(`"sarif"`, `"coverage":{"done":1,"planned":2147483648},"sarif"`), wantErr: true},
		{name: "negative model tokens", body: body(`"source":"stats"`, `"source":"stats","models":[{"provider":"a","model":"b","steps":1,"tokens":{"output":-3}}]`), wantErr: true},
		{name: "not json", body: []byte("nope"), wantErr: true},
		{name: "too big", body: append(body(), make([]byte, MaxBodyBytes)...), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, err := ParseEnvelope(tc.body)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %+v", env)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantCommit := tc.commit
			if wantCommit == "" {
				wantCommit = goodCommit
			}
			if env.Status != tc.status || env.Usage.Source != tc.source || env.Commit != wantCommit {
				t.Fatalf("got %+v", env)
			}
			got := ""
			if env.Skill != nil {
				got = env.Skill.Name
			}
			if got != tc.skill {
				t.Fatalf("skill = %q, want %q", got, tc.skill)
			}
		})
	}
}

func TestParseEnvelopeFields(t *testing.T) {
	t.Parallel()
	env, err := ParseEnvelope(fixture(t, "complete.json"))
	if err != nil {
		t.Fatal(err)
	}
	if env.Coverage == nil || env.Coverage.Done != 3 || env.Coverage.Planned != 3 {
		t.Fatalf("coverage = %+v", env.Coverage)
	}
	u := env.Usage
	if u.Subagents != 2 || u.Steps != 40 || u.Tokens.CacheRead != 500 || u.Tokens.CacheWrite != 50 || len(u.Models) != 1 || u.Models[0].Tokens.Reasoning != 10 {
		t.Fatalf("usage = %+v", u)
	}
	if env.State["findings.json"] != "[]" || env.Skill.Commit != "abc123" || len(env.SARIF) == 0 {
		t.Fatalf("env = %+v", env)
	}
}

func TestParseEnvelopeStripsNUL(t *testing.T) {
	t.Parallel()
	b := body(`"complete"`, `"partial","reason":"a\u0000b"`, `"sarif"`, `"state":{"k\u0000":"v\u0000w"},"skill":{"name":"s\u0000n","commit":"c"},"sarif"`,
		`"runs":[]`, `"runs":[{"x":"p\u0000q","y":"\\u0000z"}]`)
	env, err := ParseEnvelope(b)
	if err != nil {
		t.Fatal(err)
	}
	if env.Reason != "ab" || env.State["k"] != "vw" || env.Skill.Name != "sn" {
		t.Fatalf("env = %+v", env)
	}
	// The raw SARIF reaches a jsonb column: no \u0000 escape may stay, and an
	// escaped backslash before "u0000" must stay a valid string.
	raw := string(env.SARIF)
	if strings.Contains(raw, `"p\u0000q"`) || !strings.Contains(raw, `"pq"`) || !strings.Contains(raw, `"\\u0000z"`) {
		t.Fatalf("sarif = %s", raw)
	}
}

func TestParseEnvelopeDropsBigState(t *testing.T) {
	t.Parallel()
	// "a" is over the file cap. "b" and "c" fit alone but not together with
	// "b" in front (sorted order), so "c" is dropped and "d" stays. The findings stay.
	half := strings.Repeat("x", MaxStateBytes/2)
	b := body(`"sarif"`, `"state":{"c":"`+half+`","a":"`+strings.Repeat("x", MaxStateBytes+1)+`","b":"`+half+`","d":"ok"},"sarif"`,
		`"runs":[]`, `"runs":[{"tool":{"driver":{"name":"s"}},"results":[{"message":{"text":"t"}}]}]`)
	env, err := ParseEnvelope(b)
	if err != nil {
		t.Fatal(err)
	}
	// Sorted walk: a is over the file cap, b fits, c would pass the total, d fits.
	if _, a := env.State["a"]; len(env.State) != 2 || env.State["b"] == "" || env.State["d"] != "ok" || a {
		t.Fatalf("state keys = %d", len(env.State))
	}
	if env.StateDropped != 2 {
		t.Errorf("StateDropped = %d; want 2 (a and c)", env.StateDropped)
	}
	if p, err := ReadSARIF(env.SARIF); err != nil || len(p.Findings) != 1 {
		t.Fatalf("findings = %v %v", p.Findings, err)
	}
}

func TestParseEnvelopeScope(t *testing.T) {
	t.Parallel()
	parse := func(edit ...string) Envelope {
		t.Helper()
		env, err := ParseEnvelope(body(edit...))
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	if env := parse(); env.Categories != nil || env.ContinueIgnored != "" {
		t.Fatalf("absent: %+v", env)
	}
	if env := parse(`"sarif"`, `"categories":[],"sarif"`); env.Categories == nil || len(env.Categories) != 0 {
		t.Fatalf("empty: %#v", env.Categories)
	}
	env := parse(`"sarif"`, `"categories":["obvious"],"continue_ignored":"too old","sarif"`)
	if len(env.Categories) != 1 || env.Categories[0] != "obvious" || env.ContinueIgnored != "too old" {
		t.Fatalf("read: %+v", env)
	}
	env = parse(`"sarif"`, `"categories":["obv\u0000ious"],"continue_ignored":"to\u0000o old","sarif"`)
	if len(env.Categories) != 1 || env.Categories[0] != "obvious" || env.ContinueIgnored != "too old" {
		t.Fatalf("NUL: %+v", env)
	}
}

// The compaction of an envelope is optional, and its count has limits.
func TestParseEnvelopeCompaction(t *testing.T) {
	t.Parallel()
	const refused = "compaction.count must be from 0 to 10000"
	for _, tc := range []struct {
		name, field string
		want        *Compaction
		err         string // a part of the error; "" for none
	}{
		{name: "absent"},
		{name: "null", field: `"compaction":null,`},
		{name: "read", field: `"compaction":{"count":2,"unread":false},`, want: &Compaction{Count: 2}},
		{name: "unread", field: `"compaction":{"count":1,"unread":true},`, want: &Compaction{Count: 1, Unread: true}},
		{name: "none", field: `"compaction":{"count":0,"unread":false},`, want: &Compaction{}},
		{name: "the most", field: `"compaction":{"count":10000,"unread":false},`, want: &Compaction{Count: 10000}},
		{name: "below 0", field: `"compaction":{"count":-1,"unread":false},`, err: refused},
		{name: "over the most", field: `"compaction":{"count":10001,"unread":false},`, err: refused},
		{name: "not a number", field: `"compaction":{"count":"2"},`, err: "the body is not a valid envelope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, err := ParseEnvelope(body(`"sarif"`, tc.field+`"sarif"`))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v; want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(env.Compaction, tc.want) {
				t.Errorf("compaction = %+v; want %+v", env.Compaction, tc.want)
			}
		})
	}
}
