package knowledge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

// A secret in the arguments is stored removed, also when a JSON escape hides
// it, and the call still gets the arguments as the model wrote them.
func TestLookupArguments(t *testing.T) {
	t.Parallel()
	const other, digits = "other-key-example", "1357924680" // keys that only Lookup.Redact knows
	// escaped is a text with its first letter as a JSON escape.
	escaped := func(s string) string {
		return `\u00` + string("0123456789abcdef"[s[0]>>4]) + string("0123456789abcdef"[s[0]&15]) + s[1:]
	}
	for name, c := range map[string]struct {
		arguments, stored string
		redacted          bool
	}{
		"nothing to hide":        {`{ "key": "A-1" }`, `{ "key": "A-1" }`, false},
		"a redacted text":        {`{"key":"[REDACTED] ***"}`, `{"key":"[REDACTED] ***"}`, false},
		"the header value":       {`{"key":"x ` + docsHeader + `"}`, `{"key":"x [REDACTED]"}`, true},
		"its token":              {`{"key":"` + docsToken + `"}`, `{"key":"[REDACTED]"}`, true},
		"the model key":          {`{"key":"` + modelKey + `"}`, `{"key":"[REDACTED]"}`, true},
		"another key":            {`{"key":"` + other + `"}`, `{"key":"***"}`, true},
		"an escaped token":       {`{"key":"` + escaped(docsToken) + `"}`, `{"key":"[REDACTED]"}`, true},
		"an escaped other key":   {`{"key":"a \"` + escaped(other) + `\" <b>","fields":"x"}`, `{"key":"a \"***\" <b>","fields":"x"}`, true},
		"in a name below":        {`{"key":{"` + escaped(modelKey) + `":1}}`, `{"key":{"[REDACTED]":1}}`, true},
		"behind an equal name":   {`{"key":{"a":"` + escaped(modelKey) + `","a":1}}`, `{"key":{"a":"[REDACTED]","a":1}}`, true},
		"a key that is a number": {`{"key":` + digits + `}`, `{"key":***}`, true},
		"not valid UTF-8 or NUL": {"{\"key\":\"a\xffb\\u0000\"}", "{\"key\":\"a\uFFFDb\\u0000\"}", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t, wants(call{"t1", c.arguments}), wants(handOver("a1")))
			e.lookup.Redact = func(s string) string { return strings.NewReplacer(other, "***", digits, "***").Replace(s) }
			var sent atomic.Value
			e.docs.Tools[0].Text = func(args map[string]any) (string, bool) { sent.Store(args); return "text", false }
			got := e.ask(t.Context(), t)

			if len(got.Rows) != 1 || got.Rows[0].Arguments != c.stored || got.Rows[0].Redacted != c.redacted ||
				got.Rows[0].Result != ResultRead {
				t.Fatalf("rows = %+v\nwant the arguments %s", got.Rows, c.stored)
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(c.arguments), &want); err != nil {
				t.Fatal(err)
			}
			gotSent, _ := json.Marshal(sent.Load())
			if wantSent, _ := json.Marshal(want); string(gotSent) != string(wantSent) {
				t.Errorf("the server got %s, want %s", gotSent, wantSent)
			}
		})
	}
}

// The Anthropic format hands the arguments over as the provider's bytes, and the
// database takes only valid UTF-8.
func TestCallArgumentsAreValidText(t *testing.T) {
	t.Parallel()
	o := offer(t, Source{ID: "s1", Name: "Jira", Tools: []Tool{{Name: "getIssue", Schema: json.RawMessage(issueSchema)}}})
	c := (&Lookup{}).newCalls(o, "")
	call, problem := c.add(o.tools[0], "{\"key\":\"a\xffb\"}")
	if want := "{\"key\":\"a\uFFFDb\"}"; problem != "" || c.rows[0].Arguments != want || string(call.args["key"]) != "\"a\uFFFDb\"" {
		t.Errorf("arguments = %q, sent %q, problem %q", c.rows[0].Arguments, call.args["key"], problem)
	}
}

// A name has at most 100 characters and a reason 300, and no part of a key is
// left where they are cut.
func TestHandOverWords(t *testing.T) {
	t.Parallel()
	e := func(n int) string { return strings.Repeat("é", n) }
	o := offer(t, Source{ID: "s1", Name: "Jira", HeaderValue: docsHeader,
		Tools: []Tool{{Name: "getIssue", Schema: json.RawMessage(issueSchema)}}})
	for name, c := range map[string]struct{ name, reason, wantName, wantReason string }{
		"at the limit":     {e(100), e(300), e(100), e(300)},
		"one more":         {e(101), e(301), e(99) + "…", e(299) + "…"},
		"a key at the cut": {e(95) + docsToken, e(295) + docsToken, e(95) + "[RED…", e(295) + "[RED…"},
		"no reason":        {"Doc", "", "Doc", ""},
	} {
		made := (&Lookup{}).newCalls(o, "")
		if _, problem := made.add(o.tools[0], `{"key":"A-1"}`); problem != "" {
			t.Fatal(problem)
		}
		made.rows[0].Result = Searched
		arguments, _ := json.Marshal(map[string]any{"documents": []any{
			map[string]string{"answer": "a1", "name": c.name, "reason": c.reason}}})
		docs, problem := made.handOver(string(arguments))
		if len(docs) != 1 || docs[0].Row.Name != c.wantName || docs[0].Row.Reason != c.wantReason {
			t.Errorf("%s: %+v, %q", name, docs, problem)
		}
	}
}

// The arguments of a hand_over can be as large as the answer of the model, and a
// decoded list of tiny documents takes far more memory. Not parallel: the memory
// is that of the whole process, and no parallel test runs beside this one.
func TestHandOverMemory(t *testing.T) {
	c := (&Lookup{}).newCalls(Offered{}, "")
	arguments := `{"documents":[` + strings.TrimSuffix(strings.Repeat("{},", (1<<20)/3), ",") + `]}`
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	docs, problem := c.handOver(arguments)
	runtime.ReadMemStats(&after)
	if len(docs) != 0 || problem != "there is no answer " {
		t.Errorf("docs %v, problem %q", docs, problem)
	}
	if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 16 {
		t.Errorf("a hand_over of %d bytes took %d MiB", len(arguments), mib)
	}
}

// The value goes over the wire as it is written: a number is not made a float.
func TestLookupSendsHeaders(t *testing.T) {
	t.Parallel()
	e := newLookup(t,
		wants(call{"t1", `{"site":"main","page":12345678901234567890,"draft":false,"space":null}`}), wants(handOver("a1")))
	current := &mcptest.Server{Current: true, Tools: []mcptest.Tool{{
		Name: "getPage", Text: func(map[string]any) (string, bool) { return "text", false }}}}
	e.source.URL = current.Start(t)
	e.source.Tools = []Tool{{Name: "getPage", Schema: json.RawMessage(`{"type":"object","properties":{
		"site":{"type":"string","x-mcp-header":"Site"},"page":{"type":"integer","x-mcp-header":"Page"},
		"draft":{"type":"boolean","x-mcp-header":"Draft"},"space":{"type":"string","x-mcp-header":"Space"}}}`)}}
	if got := e.ask(t.Context(), t); len(got.Docs) != 1 {
		t.Fatalf("outcome = %+v", got)
	}
	request := current.Requests()[len(current.Requests())-1]
	for name, want := range map[string]string{"Site": "main", "Page": "12345678901234567890", "Draft": "false"} {
		if got := request.Header.Get("Mcp-Param-" + name); got != want {
			t.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	if _, there := request.Header["Mcp-Param-Space"]; there {
		t.Error("a null is sent as a header")
	}
	if !strings.Contains(string(request.Params), `"page":12345678901234567890`) {
		t.Errorf("params = %s", request.Params)
	}
}

// What a server sends, an error too, is cleaned of the keys before the model
// or a row gets it.
func TestLookupRedactsAnswers(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1"), issue("A-2"), call{"t1", `{"key":"` + modelKey + `"}`}),
		wants(call{"hand_over", `{"documents":[{"answer":"a1","name":"` + docsToken + `","reason":"see model\u200b-key-example"}]}`}))
	e.docs.Tools[0].Text = func(args map[string]any) (string, bool) {
		if args["key"] == "A-1" {
			return strings.Repeat("x", maxDocChars-3) + modelKey, false
		}
		return "no access for " + modelKey, true
	}
	got := e.ask(t.Context(), t)

	if len(got.Rows) != 3 || len(got.Docs) != 1 {
		t.Fatalf("outcome = %+v", got)
	}
	// The key is gone before the cut, so no part of it is left.
	if want := strings.Repeat("x", maxDocChars-3) + "[RE\n\n" + cutNote; got.Docs[0].Text != want {
		t.Errorf("the doc ends with %q", got.Docs[0].Text[maxDocChars-10:])
	}
	if r := got.Rows[0]; r.Name != "[REDACTED]" || r.Reason != "see [REDACTED]" || r.Chars != maxDocChars {
		t.Errorf("name %q, reason %q, %d characters", r.Name, r.Reason, r.Chars)
	}
	if r := got.Rows[1]; r.Reason != "the server said: no access for [REDACTED]" {
		t.Errorf("reason = %q", r.Reason)
	}
	// The error can quote a part of the key that the arguments held.
	if r := got.Rows[2]; r.Reason != "***" || !r.Redacted {
		t.Errorf("row = %+v", r)
	}
	results := e.model.results(t, 1)
	if len(results) != 3 || results[0] != "Answer a1\n"+got.Docs[0].Text || results[1] != got.Rows[1].Reason || results[2] != "***" {
		t.Errorf("the model got %.100q", results)
	}
}

// A session that did not open fails all calls that needed it, once, and the
// next answer tries again.
func TestLookupOpensAgain(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1"), issue("A-2")), wants(issue("A-3")), wants(handOver("a3")))
	var asked atomic.Int32
	e.docs.Answer = func(w http.ResponseWriter, _ *http.Request) bool {
		// The first 2 requests are one try to open: the current form, and the
		// older one.
		if asked.Add(1) > 2 {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	}
	got := e.ask(t.Context(), t)
	var results []Result
	for _, r := range got.Rows {
		results = append(results, r.Result)
	}
	if !slices.Equal(results, []Result{ResultFailed, ResultFailed, ResultRead}) || len(got.Docs) != 1 {
		t.Errorf("outcome = %+v", got)
	}
	if n := count(e.docs); n["initialize"] != 2 {
		t.Errorf("%d tries to open, want 2", n["initialize"])
	}
	if reason := got.Rows[0].Reason; reason != "no MCP server answered at this address" {
		t.Errorf("reason = %q", reason)
	}
}

// An admin reads the exact error of a server. It can name a host inside the
// network, so the provider of the model gets the text for everyone.
func TestLookupHidesErrorsFromTheModel(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1")), wants(handOver()))
	e.lookup.View, e.source.URL = mcp.ViewAdmin, "http://127.0.0.1:1"
	got := e.ask(t.Context(), t)
	if len(got.Rows) != 1 || !strings.Contains(got.Rows[0].Reason, "127.0.0.1:1") {
		t.Errorf("rows = %+v, want the exact error", got.Rows)
	}
	if results := e.model.results(t, 1); !slices.Equal(results, []string{"no MCP server answered at this address"}) {
		t.Errorf("the model got %q", results)
	}
}

// When the time ends, the sessions close at the same time as one that is half
// open: together they take no longer than one.
func TestLookupClosesAtOnce(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1")), wants(call{"t3", `{"key":"A-2"}`}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	closed := make(chan struct{}) // the open session
	e.docs.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete {
			close(closed)
		}
		return false
	}
	var together atomic.Bool
	half := &mcptest.Server{Older: true, Answer: func(_ http.ResponseWriter, r *http.Request) bool {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		switch {
		case strings.Contains(string(body), "notifications/initialized"):
			cancel()
			hold(r)
			return true
		case r.Method == http.MethodDelete:
			select {
			case <-closed:
				together.Store(true)
			case <-r.Context().Done(): // the client gave up after 2 seconds
			}
		}
		return false
	}}
	second := e.source
	second.ID, second.URL = "s2", half.Start(t)
	got := e.lookup.Ask(ctx, Text{}, offer(t, e.source, second), e.target, false)
	if got.Note != NoteLimit || len(got.Rows) != 2 || !together.Load() {
		t.Errorf("closed together: %v, outcome = %+v", together.Load(), got)
	}
}

func TestLookupBrokenHeader(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1")), wants(handOver()))
	e.source.HeaderBroken = true
	got := e.ask(t.Context(), t)
	row := issueRow("A-1", ResultFailed, 0)
	row.Reason = "type the header value again"
	if !slices.Equal(got.Rows, []Row{row}) || len(e.docs.Requests()) != 0 || got.Note != NoteNoDoc {
		t.Errorf("outcome = %+v", got)
	}
}
