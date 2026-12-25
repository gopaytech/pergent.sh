package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

func TestLookupReads(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("PROJ-123")), wants(call{"hand_over",
		`{"documents":[{"answer":"a1","name":" PROJ-123\u0000\u200b ","reason":"The change implements it."}]}`}))
	got := e.ask(t.Context(), t)

	row := issueRow("PROJ-123", ResultRead, len("Text of PROJ-123"))
	row.Name, row.Reason = "PROJ-123", "The change implements it."
	if !slices.Equal(got.Rows, []Row{row}) || !slices.Equal(got.Docs, []Doc{{Row: row, Text: "Text of PROJ-123"}}) {
		t.Errorf("rows = %+v\ndocs = %+v\nwant the row %+v", got.Rows, got.Docs, row)
	}
	if got.Note != "" || got.Admin != "" || !got.Ended || !got.Asked || got.Usage != used(2) {
		t.Errorf("outcome = %+v", got)
	}
	if results := e.model.results(t, 1); !slices.Equal(results, []string{"Answer a1\nText of PROJ-123"}) {
		t.Errorf("the model got %q", results)
	}
}

func TestLookupSearchThenRead(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(call{"t2", `{"query":"retry"}`}), wants(issue("PROJ-124")), wants(handOver("a2")))
	got := e.ask(t.Context(), t)

	if len(got.Rows) != 2 || got.Rows[0].Tool != "search" || got.Rows[0].Result != Searched ||
		got.Rows[0].Name != "" || got.Rows[0].Reason != "" || got.Rows[1].Result != ResultRead || !got.Ended {
		t.Errorf("outcome = %+v", got)
	}
	file := string(File(got.Docs))
	if !strings.Contains(file, "## Doc a2\n") || !strings.Contains(file, "Text of PROJ-124") || strings.Contains(file, "PROJ-123") {
		t.Errorf("file =\n%s", file)
	}
	// One session serves all calls of a source, and it is closed.
	if n := count(e.docs); n["initialize"] != 1 || n["tools/call"] != 2 || n[http.MethodDelete] != 1 {
		t.Errorf("requests to the source: %v", n)
	}
}

func TestLookupRequest(t *testing.T) {
	t.Parallel()
	e := newLookup(t, reply{text: "no"})
	// The é is 2 bytes, and the limit is in the middle of the last one.
	head := "<!-- hidden -->Implements PROJ-1234"
	fits := " Implements PROJ-1234" // the comment leaves a space
	text := Text{Title: "Retry the export", Branch: "feat/PROJ-123",
		Description: head + strings.Repeat("é", 16<<10)}
	e.lookup.Ask(t.Context(), text, offer(t, e.source), e.target, false)

	messages := e.model.messages(t, 0)
	if len(messages) != 2 || messages[0].Role != "system" || messages[0].Content != systemPrompt || messages[1].Role != "user" {
		t.Fatalf("messages = %+v", messages)
	}
	for _, rule := range []string{"You prepare a code review.", "Never search on a guess.", "End with one call to hand_over."} {
		if !strings.Contains(systemPrompt, rule) {
			t.Errorf("the prompt has no %q", rule)
		}
	}
	cut := fits + strings.Repeat("é", (16<<10-len(fits))/2)
	if len(cut) != 16<<10-1 {
		t.Fatalf("the test wants a cut in the middle of a character, not %d bytes", len(cut))
	}
	want := "Title: Retry the export\nSource branch: feat/PROJ-123\n\nDescription:\n" + cut
	if messages[1].Content != want {
		t.Errorf("the text has %d bytes and starts with %.120q, want %d bytes", len(messages[1].Content), messages[1].Content, len(want))
	}

	var body struct {
		Tools []struct {
			Function struct {
				Name, Description string
				Parameters        json.RawMessage
			}
		}
	}
	if err := json.Unmarshal([]byte(e.model.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	type tool struct{ name, description string }
	var tools []tool
	for _, f := range body.Tools {
		tools = append(tools, tool{f.Function.Name, f.Function.Description})
	}
	if len(tools) != 3 || tools[2].name != "hand_over" || !slices.Equal(tools[:2], []tool{
		{"t1", "Source: Jira\nAbout the source: Tickets of a team\nTool: getIssue\nReads an issue"},
		{"t2", "Source: Jira\nAbout the source: Tickets of a team\nTool: search\nFinds issues"},
	}) {
		t.Fatalf("tools = %+v", tools)
	}
	if !strings.Contains(string(body.Tools[0].Function.Parameters), `"required":["key"]`) {
		t.Errorf("schema of t1 = %s", body.Tools[0].Function.Parameters)
	}
	if !strings.Contains(string(body.Tools[2].Function.Parameters), `"required":["answer","name","reason"]`) {
		t.Errorf("schema of hand_over = %s", body.Tools[2].Function.Parameters)
	}
	for _, secret := range []string{docsToken, e.source.URL, modelKey, "hidden"} {
		if strings.Contains(e.model.bodies[0], secret) {
			t.Errorf("the request holds %q", secret)
		}
	}
}

func TestLookupOddAnswers(t *testing.T) {
	t.Parallel()
	const never = "never called"
	big := func(n int) string { // arguments of n bytes
		return `{"key":"` + strings.Repeat("x", n-len(`{"key":""}`)) + `"}`
	}
	repeat := func(n int, c call) []call { return slices.Repeat([]call{c}, n) }
	six := []call{issue("A-1"), issue("A-2"), issue("A-3"), issue("A-4"), issue("A-5"), issue("A-6")}
	type want struct {
		// results are the results of each answer's calls, from the first
		// answer on.
		results  [][]string
		rows     []Result
		docs     []string // the names
		note     string
		notEnded bool
	}
	// refused is what a lookup of after gives: the first call is refused with this
	// text, and it takes no number and no row from the good call that follows.
	refused := func(text string) want {
		return want{results: [][]string{{text}, {"Answer a1\nText of A-1"}}, rows: []Result{ResultRead}, docs: []string{"Doc a1"}}
	}
	after := func(c call) []reply { return []reply{wants(c), wants(issue("A-1")), wants(handOver("a1"))} }
	const badList = `the arguments need the list "documents", each with an answer, a name and a reason as texts`

	for name, c := range map[string]struct {
		replies []reply
		want
	}{
		"an unknown tool":      {after(call{"t9", `{}`}), refused("there is no tool t9")},
		"a huge tool name":     {after(call{strings.Repeat("x", 200), `{}`}), refused("there is no tool " + strings.Repeat("x", 79) + "…")},
		"broken JSON":          {after(call{"t1", `{"key":`}), refused("the arguments are not a JSON object")},
		"a second value":       {after(call{"t1", `{"key":"A-1"} {}`}), refused("the arguments are not a JSON object")},
		"a list":               {after(call{"t1", `[]`}), refused("the arguments are not a JSON object")},
		"null":                 {after(call{"t1", `null`}), refused("the arguments are not a JSON object")},
		"4 KiB and one byte":   {after(call{"t1", big(4<<10 + 1)}), refused("the arguments are larger than 4 KiB")},
		"an unknown input":     {after(call{"t1", `{"key":"A-1","id":1}`}), refused(`the tool has no input "id"`)},
		"no required input":    {after(call{"t1", `{"fields":"all"}`}), refused(`the input "key" is missing`)},
		"no arguments":         {after(call{"t1", ``}), refused(`the input "key" is missing`)},
		"one input twice":      {after(call{"t1", `{"key":"A-1","k\u0065y":"A-2"}`}), refused(`the input "key" is there twice`)},
		"an unknown answer":    {after(handOver("a9")), refused("there is no answer a9")},
		"no list of documents": {after(call{"hand_over", `{}`}), refused(badList)},
		"an answer as number":  {after(call{"hand_over", `{"documents":[{"answer":1,"name":"x","reason":"y"}]}`}), refused(badList)},

		"4 KiB": {[]reply{wants(call{"t1", big(4 << 10)}), wants(handOver("a1"))}, want{
			results: [][]string{{"Answer a1\nText of " + strings.Repeat("x", 4<<10-len(`{"key":""}`))}},
			rows:    []Result{ResultRead}, docs: []string{"Doc a1"}}},
		"a failed answer": {[]reply{wants(issue("GONE-1"), issue("A-2")), wants(handOver("a2", "a1")), wants(handOver("a2"))}, want{
			results: [][]string{{"the server said: no such issue", "Answer a2\nText of A-2"}, {"a1 failed, so a review can't read it"}},
			rows:    []Result{ResultFailed, ResultRead}, docs: []string{"Doc a2"}}},
		"6 answers": {[]reply{wants(six...), wants(handOver("a1", "a2", "a3", "a4", "a5", "a6")), wants(handOver("a5", "a4", "a3", "a2", "a1"))}, want{
			results: [][]string{nil, {"a review reads at most 5 documents, so name fewer"}},
			rows:    []Result{ResultRead, ResultRead, ResultRead, ResultRead, ResultRead, Searched},
			docs:    []string{"Doc a5", "Doc a4", "Doc a3", "Doc a2", "Doc a1"}}},
		"an empty name": {[]reply{wants(issue("A-1")), wants(call{"hand_over", `{"documents":[{"answer":"a1","name":" \u200b\n","reason":"x"}]}`}), wants(handOver("a1"))}, want{
			results: [][]string{nil, {"a1 has no name"}}, rows: []Result{ResultRead}, docs: []string{"Doc a1"}}},
		"one answer twice": {[]reply{wants(issue("A-1"), issue("A-2")), wants(handOver("a2", "a2", "a1", "a2", "a1", "a2"))}, want{
			rows: []Result{ResultRead, ResultRead}, docs: []string{"Doc a2", "Doc a1"}}},

		"a call beside hand_over": {[]reply{wants(issue("A-1")), wants(issue(never), handOver("a1"))}, want{
			rows: []Result{ResultRead}, docs: []string{"Doc a1"}}},
		"a call beside a refused hand_over": {[]reply{wants(handOver("a1"), issue("A-1")), wants(handOver("a1"))}, want{
			results: [][]string{{"there is no answer a1", "Answer a1\nText of A-1"}},
			rows:    []Result{ResultRead}, docs: []string{"Doc a1"}}},

		"only a text":         {[]reply{{text: "Nothing to read."}}, want{note: "The lookup found nothing to read in the description"}},
		"an empty hand_over":  {[]reply{wants(handOver())}, want{note: "The lookup found nothing to read in the description"}},
		"a text after a call": {[]reply{wants(issue("A-1")), {text: "Done."}}, want{rows: []Result{Searched}, note: "The lookup found no doc to give to the review"}},
		"nothing handed over": {[]reply{wants(issue("A-1")), wants(handOver())}, want{rows: []Result{Searched}, note: "The lookup found no doc to give to the review"}},
		"only refused calls":  {[]reply{wants(call{"t9", ""}), {text: "Done."}}, want{note: "The lookup found nothing to read in the description"}},
		"an 11th call": {[]reply{wants(append(repeat(9, issue("A-1")), call{"t9", `{}`}, issue("A-1"), issue(never))...), wants(issue(never)), wants(handOver("a10"))}, want{
			results: [][]string{nil, {"the limit of 10 calls is reached, call hand_over now"}},
			rows:    append(slices.Repeat([]Result{Searched}, 9), ResultRead), docs: []string{"Doc a10"}}},
		"no end after 6 requests": {append(slices.Repeat([]reply{wants(issue("A-1"))}, 5), wants(issue(never)), wants(handOver("a1"))), want{
			rows: slices.Repeat([]Result{Searched}, 5), note: "No doc was read: the model did not finish in 6 requests", notEnded: true}},
		"refused calls count as requests": {append(slices.Repeat([]reply{wants(call{"t9", ""})}, 6), wants(handOver())), want{
			note: "No doc was read: the model did not finish in 6 requests", notEnded: true}},

		"33 calls in one answer": {[]reply{wants(append(repeat(32, call{"t9", `{}`}), handOver())...), wants(handOver())}, want{
			results: [][]string{append(slices.Repeat([]string{"there is no tool t9"}, 32), "no result")},
			note:    "The lookup found nothing to read in the description"}},
		"hand_over is call 32": {[]reply{wants(append(repeat(31, issue(never)), handOver())...)}, want{
			note: "The lookup found nothing to read in the description"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t, c.replies...)
			got := e.ask(t.Context(), t)

			for i, want := range c.results {
				if want == nil {
					continue
				}
				if results := e.model.results(t, i+1); !slices.Equal(results, want) {
					t.Errorf("answer %d got %q\nwant %q", i, results, want)
				}
			}
			var rows []Result
			for _, r := range got.Rows {
				rows = append(rows, r.Result)
			}
			var docs []string
			for _, d := range got.Docs {
				docs = append(docs, d.Row.Name)
				if d.Row.Reason != "why "+strings.TrimPrefix(d.Row.Name, "Doc ") || d.Text == "" {
					t.Errorf("doc = %+v", d)
				}
			}
			if !slices.Equal(rows, c.rows) || !slices.Equal(docs, c.docs) || got.Note != c.note || got.Ended == c.notEnded {
				t.Errorf("rows %v, docs %v, note %q, ended %v\nwant %+v", rows, docs, got.Note, got.Ended, c.want)
			}
			// Every row is a real call, and nothing else reached the server.
			if n := toolCalls(e.docs); n != len(c.rows) {
				t.Errorf("%d calls over MCP, want %d", n, len(c.rows))
			}
			if n := int64(e.model.requests()); got.Usage != used(n) || n > 6 {
				t.Errorf("%d requests, usage %+v", n, got.Usage)
			}
		})
	}
}

// Two calls of one answer run at the same time: each waits for the other one.
func TestLookupCallsInParallel(t *testing.T) {
	t.Parallel()
	e := newLookup(t, wants(issue("A-1"), issue("A-2")), wants(handOver("a2", "a1")))
	var both sync.WaitGroup
	both.Add(2)
	e.docs.Tools[0].Text = func(args map[string]any) (string, bool) {
		both.Done()
		met := make(chan struct{})
		go func() { both.Wait(); close(met) }()
		select {
		case <-met:
			return fmt.Sprintf("Text of %v", args["key"]), false
		case <-time.After(5 * time.Second):
			return "alone", true
		}
	}
	got := e.ask(t.Context(), t)

	if len(got.Rows) != 2 || got.Rows[0].Arguments != `{"key":"A-1"}` || got.Rows[1].Arguments != `{"key":"A-2"}` ||
		len(got.Docs) != 2 || got.Docs[0].Text != "Text of A-2" || got.Docs[1].Text != "Text of A-1" {
		t.Errorf("outcome = %+v", got)
	}
	if results := e.model.results(t, 1); !slices.Equal(results, []string{"Answer a1\nText of A-1", "Answer a2\nText of A-2"}) {
		t.Errorf("the model got %q", results)
	}
	if n := count(e.docs); n["initialize"] != 1 {
		t.Errorf("%d sessions, want 1 for both calls", n["initialize"])
	}
}

func TestLookupTimeLimit(t *testing.T) {
	t.Parallel()
	const limit = "No doc was read: the 120-second limit was reached"

	t.Run("during a call", func(t *testing.T) {
		t.Parallel()
		e := newLookup(t, wants(issue("A-1")), wants(issue("A-2")), wants(handOver("a1")))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.docs.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			if !strings.Contains(string(body), "A-2") {
				return false
			}
			cancel()
			hold(r)
			return true
		}
		got := e.ask(ctx, t)
		open := issueRow("A-2", ResultFailed, 0)
		open.Reason = "not finished in time"
		if !slices.Equal(got.Rows, []Row{issueRow("A-1", Searched, len("Text of A-1")), open}) ||
			len(got.Docs) != 0 || got.Note != limit || got.Ended || !got.Asked || got.Usage != used(2) {
			t.Errorf("outcome = %+v", got)
		}
	})

	t.Run("while the model thinks", func(t *testing.T) {
		t.Parallel()
		e := newLookup(t, wants(issue("A-1")), wants(handOver("a1")))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.model.before = func(n int, r *http.Request) {
			if n == 1 {
				cancel()
				hold(r)
			}
		}
		got := e.ask(ctx, t)
		usage := used(1)
		usage.Missing = true
		if len(got.Rows) != 1 || got.Rows[0].Result != Searched || len(got.Docs) != 0 || got.Note != limit ||
			got.Ended || got.Usage != usage {
			t.Errorf("outcome = %+v", got)
		}
	})

	t.Run("before the first request", func(t *testing.T) {
		t.Parallel()
		e := newLookup(t, wants(handOver()))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := e.ask(ctx, t); got.Note != limit || got.Ended || got.Asked || e.model.requests() != 0 {
			t.Errorf("outcome = %+v", got)
		}
	})
}

// Who can add an entry of a team can type any address there. For one that is not
// public, only an admin can tell why the model gave no answer.
func TestLookupModelError(t *testing.T) {
	t.Parallel()
	const (
		refused  = "No doc was read: the model refused the key (HTTP 401)"
		noAnswer = "No doc was read: the model did not answer"
		limit    = "No doc was read: the 120-second limit was reached"
		blocked  = "No doc was read: the provider blocked the model's answer"
	)
	// blocks answers the second request, at a cost, with no call.
	blocks := func(e *lookupEnv, _ func()) { e.model.replies[1] = reply{finish: "content_filter"} }
	nobody := func(e *lookupEnv, _ func()) { e.target.BaseURL = "http://127.0.0.1:1" }
	closes := func(e *lookupEnv, _ func()) {
		e.model.before = func(int, *http.Request) { panic(http.ErrAbortHandler) }
	}
	// hangs answers n requests. The time is over while the next one waits.
	hangs := func(n int) func(*lookupEnv, func()) {
		return func(e *lookupEnv, timeOver func()) {
			e.model.before = func(request int, r *http.Request) {
				if request == n {
					timeOver()
					hold(r)
				}
			}
		}
	}
	query := func(e *lookupEnv, _ func()) { e.target.BaseURL += "?a=b" }
	for name, c := range map[string]struct {
		change      func(e *lookupEnv, timeOver func())
		teamEntry   bool
		note, admin string
		rows        int
		notAsked    bool
	}{
		"the instance's entry":                            {note: refused, rows: 1},
		"a team's entry on an address that is not public": {teamEntry: true, note: noAnswer, admin: refused, rows: 1},
		"a blocked answer":                                {change: blocks, note: blocked, rows: 1},
		"a blocked answer, a team's entry":                {change: blocks, teamEntry: true, note: noAnswer, admin: blocked, rows: 1},
		"nobody listens":                                  {change: nobody, note: noAnswer, notAsked: true},
		"nobody listens, a team's entry":                  {change: nobody, teamEntry: true, note: noAnswer, admin: noAnswer, notAsked: true},
		"accepts and closes":                              {change: closes, note: noAnswer},
		"accepts and closes, a team's entry":              {change: closes, teamEntry: true, note: noAnswer, admin: noAnswer},
		"accepts and hangs":                               {change: hangs(0), note: limit},
		"accepts and hangs, a team's entry":               {change: hangs(0), teamEntry: true, note: noAnswer, admin: limit},
		// It answered as a model before, so there is nothing to hide.
		"hangs after an answer, a team's entry": {change: hangs(1), teamEntry: true, note: limit, rows: 1},
		"no address": {change: func(e *lookupEnv, _ func()) { e.target.Provider, e.target.BaseURL = "made-up", "" }, teamEntry: true,
			note: "No doc was read: pergent.sh can't call this model's provider without a base URL", notAsked: true},
		"a base URL with a query":                 {change: query, note: noAnswer, notAsked: true},
		"a base URL with a query, a team's entry": {change: query, teamEntry: true, note: noAnswer, admin: noAnswer, notAsked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t, wants(issue("A-1")), reply{status: http.StatusUnauthorized})
			ctx, timeOver := context.WithCancel(t.Context())
			defer timeOver()
			if c.change != nil {
				c.change(e, timeOver)
			}
			got := e.lookup.Ask(ctx, Text{}, offer(t, e.source), e.target, c.teamEntry)
			if got.Note != c.note || got.Admin != c.admin || got.Ended || len(got.Docs) != 0 || got.Asked == c.notAsked {
				t.Errorf("outcome = %+v\nwant the notes %q and %q", got, c.note, c.admin)
			}
			// The tokens of a blocked answer count.
			if want := used(2); strings.HasPrefix(name, "a blocked answer") && got.Usage != want {
				t.Errorf("usage = %+v, want %+v", got.Usage, want)
			}
			if len(got.Rows) != c.rows || c.rows == 1 && got.Rows[0] != issueRow("A-1", Searched, len("Text of A-1")) {
				t.Errorf("rows = %+v", got.Rows)
			}
		})
	}
}

// A public address has nothing to hide, also for a team's entry.
func TestLookupModelErrorPublic(t *testing.T) {
	t.Parallel()
	err := &toolcall.Error{Text: "the model did not answer", Public: true}
	if got := modelFailed(err, true); got.Note != NoteNoAnswer || got.Admin != "" {
		t.Errorf("a failure = %+v, want no admin note", got)
	}
	if got := outOfTime(err, true, false); got.Note != NoteLimit || got.Admin != "" {
		t.Errorf("out of time = %+v, want the exact note alone", got)
	}
}

// A panic anywhere gives a note, and the tokens still count. Its value can hold
// text of a doc, so it is not logged.
func TestLookupPanics(t *testing.T) {
	t.Parallel()
	const internal = "pergent.sh had an internal error"
	worked, failed := issueRow("A-1", Searched, len("Text of A-1")), issueRow("A-2", ResultFailed, 0)
	failed.Reason, failed.ReadAt = internal, time.Time{}
	for name, c := range map[string]struct {
		breakIt func(*Lookup)
		rows    []Row
	}{
		"in a call": {func(l *Lookup) {
			l.Redact = func(s string) string {
				if s == "Text of A-2" {
					panic("text of a doc")
				}
				return s
			}
		}, []Row{worked, failed}},
		"between the calls": {func(l *Lookup) {
			l.Redact = func(s string) string {
				if s == "Doc a1" {
					panic("text of a doc")
				}
				return s
			}
		}, []Row{worked, issueRow("A-2", Searched, len("Text of A-2"))}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t, wants(issue("A-1"), issue("A-2")), wants(handOver("a1")))
			var log strings.Builder
			e.lookup.Log = slog.New(slog.NewTextHandler(&log, nil))
			c.breakIt(e.lookup)
			got := e.ask(t.Context(), t)
			if got.Note != "No doc was read: "+internal || !slices.Equal(got.Rows, c.rows) || len(got.Docs) != 0 || got.Ended ||
				!got.Asked || got.Usage != used(int64(e.model.requests())) {
				t.Errorf("outcome = %+v", got)
			}
			if !strings.Contains(log.String(), "lookup_test.go") || strings.Contains(log.String(), "text of a doc") {
				t.Errorf("log = %s", log.String())
			}
		})
	}
}
