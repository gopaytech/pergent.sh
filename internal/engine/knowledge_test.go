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
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
	"github.com/gopaytech/pergent.sh/internal/policy"
	"github.com/gopaytech/pergent.sh/internal/result"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

const (
	docLink   = "https://tracker.example.com/browse/PROJ-7"
	docText   = "The export must keep the old order of the columns."
	docHeader = "Bearer docs-header-example"
	// docAuthor is the GitLab user that writes the merge requests here.
	docAuthor = int64(9)
	// docsImage is the first pergent that reads knowledge-base.md.
	docsImage = "ghcr.io/gopaytech/pergent:v0.17.0"
	// docReason is why the model handed the doc over.
	docReason = "The title names it."
)

// fakeLookup is a KnowledgeLookup of a test. It finds docOutcome unless ask is
// set, reads every doc again unless again is set, and keeps what it was asked.
type fakeLookup struct {
	ask   func(ctx context.Context) knowledge.Outcome
	again func(ctx context.Context, docs []knowledge.Row) knowledge.Outcome

	mu       sync.Mutex
	seen     []askedLookup
	repeated [][]knowledge.Row
}

type askedLookup struct {
	text      knowledge.Text
	offered   knowledge.Offered
	model     toolcall.Target
	teamEntry bool
}

func (f *fakeLookup) Ask(ctx context.Context, t knowledge.Text, o knowledge.Offered, m toolcall.Target, teamEntry bool) knowledge.Outcome {
	f.mu.Lock()
	f.seen = append(f.seen, askedLookup{t, o, m, teamEntry})
	f.mu.Unlock()
	if f.ask != nil {
		return f.ask(ctx)
	}
	return docOutcome()
}

func (f *fakeLookup) Repeat(ctx context.Context, docs []knowledge.Row, _ knowledge.Offered) knowledge.Outcome {
	f.mu.Lock()
	f.repeated = append(f.repeated, docs)
	f.mu.Unlock()
	if f.again != nil {
		return f.again(ctx, docs)
	}
	return readAgain(docs)
}

// repeats is the docs that the lookup was told to read again so far.
func (f *fakeLookup) repeats() [][]knowledge.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.repeated)
}

// asked is what the lookup was asked so far.
func (f *fakeLookup) asked() []askedLookup {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

// lookupOf is an Engine.Knowledge that always gives l.
func lookupOf(l KnowledgeLookup) func(func(string) string) KnowledgeLookup {
	return func(func(string) string) KnowledgeLookup { return l }
}

// docOutcome is a lookup that searched, read one doc and used 500 tokens.
func docOutcome() knowledge.Outcome { return outcomeWith(docText) }

// outcomeWith is docOutcome with another text of the doc.
func outcomeWith(text string) knowledge.Outcome {
	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	search := knowledge.Row{Source: "Tracker", Tool: "search", Arguments: `{"query":"export"}`, Result: knowledge.Searched, ReadAt: at}
	read := knowledge.Row{Source: "Tracker", Tool: "getIssue", Arguments: `{"key":"PROJ-7"}`, Name: "PROJ-7",
		Result: knowledge.ResultRead, Chars: len(text), Reason: docReason, ReadAt: at}
	return knowledge.Outcome{Rows: []knowledge.Row{search, read}, Docs: []knowledge.Doc{{Row: read, Text: text}},
		Ended: true, Asked: true, Usage: usedTokens}
}

var usedTokens = toolcall.Usage{In: 400, Out: 100}

// The rows of docOutcome, as wantKnowledge takes them.
var docRows = []string{"searched", "read " + docReason}

// fakeProvider is a model in the OpenAI format. It gives its answers in order,
// each a list of calls. Every answer costs 100 tokens in and 10 out.
type fakeProvider struct {
	answers [][]providerCall

	mu     sync.Mutex
	keys   []string // the Authorization of each request
	bodies []string
}

type providerCall struct{ tool, arguments string }

// readsIssue is a lookup that reads the issue key and hands it over with name.
func readsIssue(key, name string) [][]providerCall {
	arguments, _ := json.Marshal(map[string]string{"key": key})
	documents, _ := json.Marshal(map[string]any{"documents": []map[string]string{{"answer": "a1", "name": name, "reason": docReason}}})
	return [][]providerCall{{{"t1", string(arguments)}}, {{"hand_over", string(documents)}}}
}

func (p *fakeProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.bodies)
	p.keys, p.bodies = append(p.keys, r.Header.Get("Authorization")), append(p.bodies, string(body))
	if n >= len(p.answers) {
		http.Error(w, "no answer left", http.StatusTeapot)
		return
	}
	calls := []any{}
	for i, c := range p.answers[n] {
		calls = append(calls, map[string]any{"id": fmt.Sprintf("call-%d-%d", n, i), "type": "function",
			"function": map[string]string{"name": c.tool, "arguments": c.arguments}})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": "", "tool_calls": calls}}},
		"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
	})
}

// got is what the provider was sent.
func (p *fakeProvider) got() (keys, bodies []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.keys), slices.Clone(p.bodies)
}

// start serves p until the end of the test and returns its base URL.
func (p *fakeProvider) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv.URL
}

// realLookup is an Engine.Knowledge as main sets it, with the clock now.
func realLookup(now func() time.Time) func(func(string) string) KnowledgeLookup {
	models, docs := toolcall.NewClient(), mcp.NewClient("test")
	return func(redact func(string) string) KnowledgeLookup {
		return &knowledge.Lookup{Models: models, MCP: docs, Now: now, Redact: redact, Log: slog.New(slog.DiscardHandler)}
	}
}

// issueTool is a tool that a model may call.
func issueTool() knowledge.Tool {
	return knowledge.Tool{Name: "getIssue", Description: "Reads an issue",
		Schema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)}
}

// ---------------------------------------------------------------------------
// Without a database

// docsForge answers the two checks before a lookup at once, from memory.
type docsForge struct {
	forge.Forge
	visibility    func() (forge.Visibility, error)
	access        forge.Access
	accessErr     error
	accessChecked bool
}

func (f *docsForge) Visibility(context.Context, string) (forge.Visibility, error) {
	return f.visibility()
}

func (f *docsForge) AccessLevel(context.Context, int64, string, int64) (forge.Access, error) {
	f.accessChecked = true
	return f.access, f.accessErr
}

func isVisible(v forge.Visibility) func() (forge.Visibility, error) {
	return func() (forge.Visibility, error) { return v, nil }
}

// docsDispatcher is a dispatcher of run-1 on an engine with no database.
func docsDispatcher(logs *strings.Builder, l KnowledgeLookup) *dispatcher {
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	e := &Engine{Config: &config.Config{}, Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(logs, nil))}
	if l != nil {
		e.Knowledge = lookupOf(l)
	}
	return &dispatcher{e: e, run: store.Run{ID: "run-1", ProjectPath: testProjectPath}, log: e.Log, secrets: []string{testDeployToken}}
}

// docQuestion asks for the docs of a change, with issueTool of a source at url.
func docQuestion(t *testing.T, url string) *knowledgeQuestion {
	t.Helper()
	offered, err := knowledge.NewOffered([]knowledge.Source{{ID: "s", Name: "Tracker", URL: url,
		HeaderName: "Authorization", HeaderValue: docHeader, Tools: []knowledge.Tool{issueTool()}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &knowledgeQuestion{text: knowledge.Text{Title: "Export", Description: "Implements PROJ-7", Branch: "export"}, offered: offered, key: "key-1"}
}

// Who waits holds a slot until the release or the deadline, and a read that is
// not done at its deadline ends there for good. [no database]
func TestKnowledgeReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	deadline := now.Add(128 * time.Second)
	var k knowledgeReads
	held := func(at time.Time, want int) {
		t.Helper()
		if got := k.held(at); got != want {
			t.Errorf("held = %d, want %d", got, want)
		}
	}
	if r, wait := k.take("run-1", "run-1", now); r != nil || !wait.IsZero() {
		t.Fatalf("take of nothing = %v, %v", r, wait)
	}

	var ended []string // the lookups that were cancelled
	add := func(review string, deadline time.Time) *knowledgeRead {
		return k.add(review, "key of "+review, review == "run-5", deadline, func() { ended = append(ended, review) })
	}
	slow, multi := add("run-1", deadline), add("run-2", deadline)
	k.wait(slow, "run-1", "run-1")
	k.wait(multi, "member-1", "run-2")
	k.wait(multi, "member-2", "run-2")
	k.wait(multi, "member-2", "run-2") // put back twice, but one slot
	held(now, 3)
	if due := k.due(); len(due) != 0 {
		t.Errorf("due before a read is done: %v", due)
	}

	// Only the lookup of a review that is over is cancelled.
	if got := slices.Compact(slices.Sorted(slices.Values(k.waitedFor()))); !slices.Equal(got, []string{"run-1", "run-2"}) {
		t.Errorf("waitedFor = %q", got)
	}
	k.cancelFor(nil)
	k.cancelFor([]string{"run-1", "run-9"})
	if !slices.Equal(ended, []string{"run-1"}) {
		t.Errorf("cancelled %q, want run-1", ended)
	}

	// Claimed early, it takes a slot of its own, and waits on to the same time.
	if r, wait := k.take("run-1", "run-1", now); r != slow || !wait.Equal(deadline) {
		t.Errorf("take of a read in progress = %v, %v; want it, to wait to %v", r, wait, deadline)
	}
	held(now, 2)
	k.wait(slow, "run-1", "run-1")

	// Done, the reviewers go on, and hold their slots until they are released.
	k.finish(multi, knowledgeResult{file: []byte("docs")}, now)
	due := k.due()
	if len(due) != 1 || !slices.Equal(due[multi], []string{"run-2"}) {
		t.Errorf("due = %v; want run-2 once", due)
	}
	held(now, 3)
	if got := k.waitedFor(); !slices.Equal(got, []string{"run-1"}) {
		t.Errorf("waitedFor = %q, want none for a lookup that is done", got)
	}
	k.released(multi)
	held(now, 1)
	if due := k.due(); len(due) != 0 {
		t.Errorf("due after the release: %v", due)
	}
	if r, wait := k.take("run-2", "member-1", now); r != multi || !wait.IsZero() || string(k.reviewerFile(r)) != "docs" {
		t.Errorf("a reviewer got %v, %v, %q", r, wait, k.reviewerFile(multi))
	}
	// A reviewer gets only what its run records and has.
	k.recorded(multi, false)
	if f := k.reviewerFile(multi); f != nil {
		t.Errorf("a reviewer got %q that its run could not record", f)
	}
	k.recorded(multi, true)
	if f := k.reviewerFile(multi); string(f) != "docs" {
		t.Errorf("a reviewer got %q after its run recorded the docs", f)
	}
	k.dropped("run-2")
	if f := k.reviewerFile(multi); f != nil {
		t.Errorf("a reviewer got %q that its run had no room for", f)
	}
	k.dropped("no-such-run")
	// A later attempt records the read again, and may have the room.
	k.recorded(multi, true)
	if f := k.reviewerFile(multi); string(f) != "docs" {
		t.Errorf("a reviewer got %q after a later attempt recorded the docs", f)
	}

	// At the deadline the slot is free, and what comes later is not used.
	held(deadline, 0)
	if r, wait := k.take("run-1", "run-1", deadline); r != slow || !wait.IsZero() {
		t.Errorf("take at the deadline = %v, %v; want it, with no wait", r, wait)
	}
	k.finish(slow, knowledgeResult{file: []byte("late")}, deadline)
	if got := k.resultOf(slow); got.file != nil || got.note != "No doc was read: the 120-second limit was reached" ||
		got.lookup == nil || *got.lookup != (store.LookupRecord{Key: "key of run-1", At: deadline}) {
		t.Errorf("after the deadline: %+v, %+v", got, got.lookup)
	}

	// Nobody knows how that lookup will end, so for a team's entry only an admin
	// reads that the time was over.
	team := add("run-5", deadline)
	k.take("run-5", "run-5", deadline)
	if got := k.resultOf(team); got.note != "No doc was read: the model did not answer" ||
		got.lookup == nil || *got.lookup != (store.LookupRecord{Key: "key of run-5", AdminNote: knowledge.NoteLimit, At: deadline}) {
		t.Errorf("a team's entry after the deadline: %+v, %+v", got, got.lookup)
	}

	// Each is forgotten an hour after its end, also one that nobody took.
	add("run-3", now.Add(time.Minute)) // never ends
	there := func(at time.Time, want ...string) {
		t.Helper()
		k.dropOld(at)
		for _, id := range []string{"run-1", "run-2", "run-3"} {
			if got := k.byReview[id] != nil; got != slices.Contains(want, id) {
				t.Errorf("at %s: %s there = %v; want only %v", at.Format(time.TimeOnly), id, got, want)
			}
		}
	}
	there(now.Add(time.Hour-time.Second), "run-1", "run-2", "run-3")
	there(now.Add(time.Hour), "run-1", "run-3")
	there(now.Add(time.Hour+time.Minute), "run-1")
	there(deadline.Add(time.Hour))

	add("run-4", deadline)
	k.forget()
	if r, _ := k.take("run-4", "run-4", now); r != nil {
		t.Error("a read outlived its term")
	}
}

// Only the comment of a review has the line about the docs, so a failure
// does not ask the store for the rows: there is none here to ask. [no database]
func TestKnowledgeLineWithoutAReview(t *testing.T) {
	t.Parallel()
	var e Engine
	run := store.Run{ID: "00000000-0000-0000-0000-000000000001"}
	for name, o := range map[string]policy.Outcome{
		"no result":       {},
		"a failed run":    {FailureReason: "the Job died"},
		"an error result": {Result: &result.Result{Status: "error", Skills: []result.Skill{{}}}},
		"unknown status":  {Result: &result.Result{Status: "new", Skills: []result.Skill{{}}}},
		"no skills":       {Result: &result.Result{Status: "completed"}},
	} {
		if got := e.knowledgeLine(context.Background(), run, o, slog.Default()); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The goroutine checks who may see a doc before it asks the model, always leaves
// a result and wakes the loop. A lookup that was made leaves a record. No text of
// a panic reaches the log. [no database]
func TestKnowledgeGoroutine(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused, token " + testDeployToken)
	for name, c := range map[string]struct {
		visibility func() (forge.Visibility, error)
		author     int64
		access     forge.Access
		accessErr  error
		panics     bool // the lookup does
		note       string
		log        string
	}{
		"internal": {visibility: isVisible(forge.VisInternal), author: 9, access: forge.AccessWrite},
		"private":  {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessMaintain},
		"public":   {visibility: isVisible(forge.VisPublic), author: 9, access: forge.AccessWrite, note: "Knowledge base is off for public repositories"},
		"no visibility": {visibility: isVisible(""), author: 9, access: forge.AccessWrite,
			note: "No doc was read: could not check the repository's visibility"},
		"visibility error": {visibility: func() (forge.Visibility, error) { return "", refused }, author: 9, access: forge.AccessWrite,
			note: "No doc was read: could not check the repository's visibility", log: "visibility can't be read"},
		"no author":   {visibility: isVisible(forge.VisPrivate), access: forge.AccessWrite, note: "No doc was read: the author has no write access"},
		"read access": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessRead, note: "No doc was read: the author has no write access"},
		"access error": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessWrite, accessErr: refused,
			note: "No doc was read: could not check the author's access", log: "access can't be read"},
		"a check panics": {visibility: func() (forge.Visibility, error) { panic(docText) }, author: 9, access: forge.AccessWrite,
			note: "No doc was read: pergent.sh had an internal error", log: "panicked"},
		"the lookup panics": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessWrite, panics: true,
			note: "No doc was read: pergent.sh had an internal error", log: "panicked"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			lookup := &fakeLookup{ask: func(context.Context) knowledge.Outcome {
				if c.panics {
					panic(docText)
				}
				out := docOutcome()
				out.Asked = false // tokens would need a database
				return out
			}}
			d := docsDispatcher(&logs, lookup)
			f := &docsForge{visibility: c.visibility, access: c.access, accessErr: c.accessErr}
			q := docQuestion(t, "https://docs.example.com/mcp")
			canceled := false
			read := d.e.knowledgeReads.add("run-1", q.key, false, d.e.now().Add(time.Minute), func() { canceled = true })

			d.startKnowledge(t.Context(), read, Platform{Forge: f}, forge.Change{Author: "dev", AuthorID: c.author}, q)
			d.e.knowledgeReads.running.Wait()

			got := d.e.knowledgeReads.resultOf(read)
			if got.note != c.note {
				t.Errorf("note = %q, want %q", got.note, c.note)
			}
			if c.note == "" {
				if !strings.Contains(string(got.file), docText) || len(got.rows) != 2 {
					t.Errorf("result = %q, %+v; want the doc and 2 rows", got.file, got.rows)
				}
			} else if got.file != nil || got.rows != nil {
				t.Errorf("result = %q, %+v; want only the note", got.file, got.rows)
			}
			switch at := d.e.now(); {
			case c.note == "":
				if want := (store.LookupRecord{Key: "key-1", Ended: true, At: at}); got.lookup == nil || *got.lookup != want {
					t.Errorf("record = %+v, want %+v", got.lookup, want)
				}
			case c.log == "panicked":
				if want := (store.LookupRecord{Key: "key-1", At: at}); got.lookup == nil || *got.lookup != want {
					t.Errorf("record = %+v, want %+v", got.lookup, want)
				}
			case got.lookup != nil:
				t.Errorf("record = %+v, but no lookup was made", got.lookup)
			}
			if want := c.note == "" || c.panics; (len(lookup.asked()) == 1) != want {
				t.Errorf("asked %d times; want a lookup: %v", len(lookup.asked()), want)
			}
			if f.accessChecked && strings.Contains(c.note, "public") {
				t.Error("the access was checked for a public repository")
			}
			if !read.done || !canceled || !woken(&testEnv{Engine: d.e}) {
				t.Errorf("done = %v, canceled = %v, and the loop must be woken", read.done, canceled)
			}
			if text := logs.String(); !strings.Contains(text, c.log) || strings.Contains(text, docText) || strings.Contains(text, testDeployToken) {
				t.Errorf("want %q and no secret or doc in the log:\n%s", c.log, text)
			}
		})
	}
}

// The model is the one of the run's entry, with the address and the key that its
// Job gets, and it is told which entries are of a team. [no database]
func TestLookupTarget(t *testing.T) {
	t.Parallel()
	llm := config.LLM{Provider: "openai", Model: "a-model", BaseURL: "https://models.example.com/v1", MaxOutput: 4096}
	want := toolcall.Target{Provider: "openai", Model: "a-model", BaseURL: "https://models.example.com/v1", Key: "entry-key-example", MaxOutput: 4096}
	for source, teamEntry := range map[string]bool{store.SourceGlobal: false, store.SourceTeam: true} {
		lookup := &fakeLookup{}
		d := docsDispatcher(&strings.Builder{}, lookup)
		d.entry = chain.Decision{Ref: store.EntryRef{Source: source, ID: "e"}, Entry: instances.Model{ID: "e", LLM: llm, Key: "entry-key-example"}}
		q := docQuestion(t, "https://docs.example.com/mcp")

		d.lookUp(t.Context(), q)

		asked := lookup.asked()
		if len(asked) != 1 || asked[0].model != want || asked[0].teamEntry != teamEntry || asked[0].text != q.text || asked[0].offered.Empty() {
			t.Errorf("%s: asked %d times with another model, text or tools", source, len(asked))
		}
	}
}

// The model reads what the tools answer, so no secret that the run or the engine
// knows is in there. [no database]
func TestLookupHidesTheRunsSecrets(t *testing.T) {
	t.Parallel()
	provider := &fakeProvider{answers: readsIssue("PROJ-7", "PROJ-7 "+testDeployToken)}
	server := &mcptest.Server{Current: true, Token: docHeader, Tools: []mcptest.Tool{{
		Name: "getIssue", Text: func(map[string]any) (string, bool) { return docText + " " + testDeployToken + " " + testLLMKey, false },
	}}}
	d := docsDispatcher(&strings.Builder{}, nil)
	d.e.Knowledge = realLookup(d.e.now)
	d.e.Config.LLM = config.LLM{APIKeyEnv: "OPENCODE_API_KEY"} // TestMain sets it
	d.entry = chain.Decision{Ref: store.EntryRef{Source: store.SourceTeam, ID: "e"}, Entry: instances.Model{ID: "e", Key: "entry-key-example",
		LLM: config.LLM{Provider: "openai", Model: "a-model", BaseURL: provider.start(t)}}}

	out := d.lookUp(t.Context(), docQuestion(t, server.Start(t)))

	keys, bodies := provider.got()
	if len(out.Docs) != 1 || len(bodies) != 2 || keys[1] != "Bearer entry-key-example" {
		t.Fatalf("note = %q, %d docs after %d requests", out.Note, len(out.Docs), len(bodies))
	}
	if !strings.Contains(bodies[1], docText+" *** ***") {
		t.Errorf("the model got no clean answer:\n%s", bodies[1])
	}
	for where, text := range map[string]string{"the request": bodies[1], "the file": string(knowledge.File(out.Docs)), "the row": fmt.Sprint(out.Rows)} {
		if strings.Contains(text, testDeployToken) || strings.Contains(text, testLLMKey) {
			t.Errorf("a secret is in %s:\n%s", where, text)
		}
	}
}

// EndTerm returns only after the lookup did, whose context ends with the term.
// [no database]
func TestKnowledgeGoroutineEnds(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	var ended error
	d := docsDispatcher(&strings.Builder{}, &fakeLookup{ask: func(ctx context.Context) knowledge.Outcome {
		close(started)
		<-ctx.Done()
		ended = ctx.Err()
		return knowledge.Outcome{Note: knowledge.NoteLimit}
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	read := d.e.knowledgeReads.add("run-1", "key-1", false, d.e.now().Add(time.Minute), cancel)
	f := &docsForge{visibility: isVisible(forge.VisPrivate), access: forge.AccessWrite}

	d.startKnowledge(ctx, read, Platform{Forge: f}, forge.Change{Author: "dev", AuthorID: 9}, docQuestion(t, "https://docs.example.com/mcp"))
	<-started
	cancel()
	d.e.EndTerm()

	if !errors.Is(ended, context.Canceled) {
		t.Errorf("EndTerm returned while the context of the lookup was at %v", ended)
	}
	// Another pod can lead for days, and only a leader drops old docs.
	if left := d.e.knowledgeReads.byReview; len(left) != 0 {
		t.Errorf("%d lookups, with the text of their docs, stay in memory after the term", len(left))
	}
}

// Nothing is looked up for a judge and without a lookup. A reviewer with nothing
// in memory does not ask either, and none of them writes to the run. A panic
// before the lookup leaves the docs out: the store here has no database, so any
// use of it panics. [no database]
func TestKnowledgeWithoutALookup(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		off    bool
		stage  stage
		panics bool
	}{
		"judge":     {stage: stageJudge},
		"no lookup": {off: true, stage: stageReview},
		"reviewer":  {stage: stageMember},
		"panic":     {stage: stageReview, panics: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			lookup := &fakeLookup{}
			d := docsDispatcher(&logs, lookup)
			if c.off {
				d.e.Knowledge = nil
			}
			d.run.KnowledgeRecorded = true
			d.stage, d.member = c.stage, store.ReviewMember{ID: "member-1", RunID: d.run.ID}
			file, waiting, err := d.knowledge(t.Context(), Platform{}, settings.Effective{}, forge.Change{Description: docLink})
			if file != nil || waiting || err != nil || len(lookup.asked()) != 0 {
				t.Errorf("knowledge = %q, %v, %v after %d lookups; want the review to go on without docs", file, waiting, err, len(lookup.asked()))
			}
			if got := strings.Contains(logs.String(), "panicked"); got != c.panics || !c.panics && logs.Len() > 0 {
				t.Errorf("panicked = %v, want %v, and else an empty log:\n%s", got, c.panics, logs.String())
			}
		})
	}
}

// A run takes back what an earlier dispatch of it recorded, and uses the store
// only when there is something. The store knows no run-1, so it refuses the write
// before it needs a database: the warning shows that the write was tried.
// [no database]
func TestClearKnowledge(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{true, false} {
		var logs strings.Builder
		d := docsDispatcher(&logs, nil)
		d.run.KnowledgeRecorded = recorded
		d.clearKnowledge(t.Context())
		if got := strings.Contains(logs.String(), "what an earlier dispatch recorded of them can't be cleared"); got != recorded {
			t.Errorf("recorded = %v, tried to clear = %v:\n%s", recorded, got, logs.String())
		}
	}
}

// ---------------------------------------------------------------------------
// With a database

// docsEnv is an environment where a team owns acme/widgets and has one source,
// and the lookup it returns. The repository is internal and docAuthor is a
// Developer.
func docsEnv(t *testing.T) (*testEnv, *fakeLookup) {
	t.Helper()
	env := newTestEnv(t)
	lookup := serveLookup(env)
	addDocs(t, env, teamOwning(t, env, "Payments"), issueTool())
	return env, lookup
}

// serveLookup makes the engine look up docs, with no source yet.
func serveLookup(env *testEnv) *fakeLookup {
	lookup := &fakeLookup{}
	env.Engine.Knowledge = lookupOf(lookup)
	env.Engine.Config.Jobs.Image = docsImage
	env.Engine.Config.Jobs.MaxRunning = 20
	serveVisibility(env, "internal")
	serveAccess(env, 30)
	return lookup
}

// addDocs adds a source with tools to team and returns its ID. Only a real
// lookup sends a request there.
func addDocs(t *testing.T, env *testEnv, team int64, tools ...knowledge.Tool) string {
	t.Helper()
	return addDocsAt(t, env, team, "Tracker", "https://docs.example.com/mcp", tools...)
}

// addDocsAt is addDocs with a name, which a team has once, and an address.
func addDocsAt(t *testing.T, env *testEnv, team int64, name, url string, tools ...knowledge.Tool) string {
	t.Helper()
	id, err := env.Store.CreateKnowledgeSource(env.ctx, store.KnowledgeSource{
		TeamID: team, Name: name, URL: url, HeaderName: "Authorization",
		HeaderSealed: env.Box.Seal([]byte(docHeader)), Tools: tools,
		CreatedAt: env.Now(), UpdatedAt: env.Now(),
	})
	if err != nil {
		t.Fatalf("CreateKnowledgeSource: %v", err)
	}
	return id
}

func serveVisibility(env *testEnv, visibility string) {
	env.GitLab.Reply(http.MethodGet, "/projects/acme%2Fwidgets", http.StatusOK,
		map[string]any{"id": testProjectID, "path_with_namespace": testProjectPath, "visibility": visibility})
}

func serveAccess(env *testEnv, level int) {
	env.GitLab.Reply(http.MethodGet, "/projects/7/members/all/9", http.StatusOK,
		map[string]any{"id": docAuthor, "access_level": level, "state": "active"})
}

// docsMR is the merge request that queueDocs serves.
func docsMR(iid int64, head string) gitlab.MergeRequest {
	mr := authoredBy(openMR(iid, head), docAuthor)
	mr.Title, mr.Description, mr.SourceBranch = "Export", docLink, "PROJ-7-export"
	return mr
}

// queueDocs serves merge request iid and queues its run.
func queueDocs(t *testing.T, env *testEnv, iid int64, head string) string {
	t.Helper()
	env.GitLab.SetMR(docsMR(iid, head))
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
	return env.Enqueue(iid, head)
}

// afterRead waits for the lookups that run, and does the first two steps of the
// pass that they woke.
func afterRead(t *testing.T, env *testEnv) {
	t.Helper()
	env.Engine.knowledgeReads.running.Wait()
	releaseDocs(t, env)
	dispatch(t, env)
}

// releaseDocs does the first step of a pass.
func releaseDocs(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.Engine.releaseKnowledge(env.ctx); err != nil {
		t.Fatalf("releaseKnowledge: %v", err)
	}
}

// docsReview runs a review of merge request iid up to its Job, and returns the
// run.
func docsReview(t *testing.T, env *testEnv, iid int64, head string) string {
	t.Helper()
	id := queueDocs(t, env, iid, head)
	dispatch(t, env)
	afterRead(t, env)
	return id
}

// wantDocsWait checks run id is back in the queue, with no Job.
func wantDocsWait(t *testing.T, env *testEnv, id string) {
	t.Helper()
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 || env.Job(id) != nil {
		t.Fatalf("run = %s after %d attempts, Job %v; want queued with none\n%s", r.State, r.Attempts, env.Job(id) != nil, env.Logs())
	}
}

// jobDocs is knowledge-base.md of the Job of the run or reviewer id, "" without
// one. It fails without a Job.
func jobDocs(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	if env.Job(id) == nil {
		t.Fatalf("no Job for %s\n%s", id, env.Logs())
	}
	file, ok := env.ConfigMap(id).Data["knowledge-base.md"]
	if path := jobEnv(env, id)["PERGENT_KNOWLEDGE_BASE"]; (path == "/in/knowledge-base.md") != ok {
		t.Errorf("file there = %v, but PERGENT_KNOWLEDGE_BASE = %q", ok, path)
	}
	return file
}

// wantKnowledge checks the note of run id and its rows, each as "result reason".
func wantKnowledge(t *testing.T, env *testEnv, id, note string, want ...string) []knowledge.Row {
	t.Helper()
	rows, gotNote, err := env.Store.RunKnowledge(env.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, strings.TrimSpace(string(r.Result)+" "+r.Reason))
	}
	if gotNote != note || !slices.Equal(got, want) {
		t.Errorf("run has the note %q and the rows %q; want %q and %q", gotNote, got, note, want)
	}
	return rows
}

// lookupRecord is the record of the lookup of run id, nil without one.
func lookupRecord(t *testing.T, env *testEnv, id string) *store.LookupRecord {
	t.Helper()
	rec, found, err := env.Store.RunLookup(env.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil
	}
	return &rec
}

// wantRecord checks that run id has the record of a lookup, which ended or not.
func wantRecord(t *testing.T, env *testEnv, id string, ended bool, adminNote string) {
	t.Helper()
	if rec := lookupRecord(t, env, id); rec == nil || rec.Key == "" || rec.Ended != ended || rec.AdminNote != adminNote || rec.At.IsZero() {
		t.Errorf("record = %+v; want one with a key and a time, ended %v and the admin note %q", rec, ended, adminNote)
	}
}

// storedTokens are the rows of lookup_usage of run id, each as the merge request,
// the entry, its team, the provider, the model and the tokens in and out.
func storedTokens(t *testing.T, env *testEnv, id string) []string {
	t.Helper()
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
	rows, err := conn.Query(env.ctx, `SELECT concat_ws(' ', instance, project_id, project_path, mr_iid, source, entry_id,
			COALESCE(team_id, 0), provider, model, tokens_in, tokens_out)
		FROM lookup_usage WHERE run_id = $1::uuid ORDER BY id`, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// usedByConfig is the row of storedTokens for a lookup of merge request iid on
// the entry of the config file.
func usedByConfig(iid, in, out int) string {
	return fmt.Sprintf("main 7 acme/widgets %d global %s 0 anthropic claude-sonnet-4 %d %d", iid, store.ConfigModelID, in, out)
}

func wantTokensOf(t *testing.T, env *testEnv, id string, want ...string) {
	t.Helper()
	if got := storedTokens(t, env, id); !slices.Equal(got, want) {
		t.Errorf("the lookup's tokens = %q, want %q", got, want)
	}
}

// The whole way, with a model and an MCP server: a review waits in the queue
// while its docs are looked up, and its Job then has the doc. The text stays out
// of the store and the log, and so do the header value and the keys.
func TestKnowledgeReview(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveLookup(env)
	env.Engine.Knowledge = realLookup(env.Now)
	provider := &fakeProvider{answers: append(readsIssue("PROJ-7", "PROJ-7"), readsIssue(testDeployToken, "PROJ-8")...)}
	env.Engine.Config.LLM = config.LLM{Provider: "openai", Model: "a-model", BaseURL: provider.start(t), APIKeyEnv: "OPENCODE_API_KEY"}
	server := &mcptest.Server{Current: true, Token: docHeader, Tools: []mcptest.Tool{{
		Name: "getIssue", Text: func(map[string]any) (string, bool) { return docText + " " + testDeployToken, false },
	}}}
	addDocsAt(t, env, teamOwning(t, env, "Payments"), "Tracker", server.Start(t), issueTool())
	id := queueDocs(t, env, 1, sha('a'))
	dispatch(t, env)
	wantDocsWait(t, env, id)

	afterRead(t, env)

	file := jobDocs(t, env, id)
	for _, want := range []string{"## PROJ-7\n", "Source: Tracker\n", "Tool: getIssue\n", docText + " ***"} {
		if !strings.Contains(file, want) {
			t.Errorf("knowledge-base.md has no %q:\n%s", want, file)
		}
	}
	rows := wantKnowledge(t, env, id, "", "read "+docReason)
	if len(rows) == 1 && (rows[0].Arguments != `{"key":"PROJ-7"}` || rows[0].Source != "Tracker" || rows[0].SourceID == "" ||
		rows[0].Tool != "getIssue" || rows[0].Name != "PROJ-7" || rows[0].Chars != len(docText+" ***") || !rows[0].ReadAt.Equal(env.Now())) {
		t.Errorf("row = %+v", rows[0])
	}
	wantRecord(t, env, id, true, "")
	wantTokensOf(t, env, id, "main 7 acme/widgets 1 global "+store.ConfigModelID+" 0 openai a-model 200 20")
	keys, bodies := provider.got()
	if len(bodies) != 2 || keys[0] != "Bearer "+testLLMKey || !strings.Contains(bodies[0], docLink) || !strings.Contains(bodies[0], "PROJ-7-export") {
		t.Errorf("%d requests to the model; want 2 with the entry's key, the description and the branch", len(bodies))
	}

	// The clone token as an argument: the tool gets it, and it is not stored.
	keyed := docsReview(t, env, 2, sha('c'))
	for _, r := range wantKnowledge(t, env, keyed, "", "read "+docReason) {
		if r.Arguments != `{"key":"***"}` || !r.Redacted {
			t.Errorf("row = %+v", r)
		}
	}
	if !slices.ContainsFunc(server.Requests(), func(r mcptest.Request) bool { return strings.Contains(string(r.Params), testDeployToken) }) {
		t.Error("the tool did not get the real argument")
	}
	kept := allRows(t, env)
	kept["the log"] = env.Logs()
	for where, text := range kept {
		if strings.Contains(text, docText) || strings.Contains(text, "docs-header-example") {
			t.Errorf("the doc or the header value is in %s", where)
		}
	}
	kept["knowledge-base.md"] = file + jobDocs(t, env, keyed)
	for where, text := range kept {
		if strings.Contains(text, testDeployToken) || strings.Contains(text, testLLMKey) {
			t.Errorf("a key is in %s", where)
		}
	}
}

// A lookup uses the entry that the run is about to start on. The next attempt of
// the review, on a backup model, uses the docs of the first and asks nobody.
func TestLookupUsesTheRunsEntry(t *testing.T) {
	t.Parallel()
	e, refs := newFallbackE2E(t, "team-a", "team-b")
	env := e.env
	lookup := serveLookup(env)
	team := ownerTeam(t, env)
	addDocs(t, env, team, issueTool())
	head := sha('a')
	servePublish(env, 1, head)
	first := docsReview(t, env, 1, head)
	wantDocs := func(id string) {
		t.Helper()
		if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
			t.Errorf("run %s has knowledge-base.md = %q", id, file)
		}
		wantKnowledge(t, env, id, "", docRows...)
		wantRecord(t, env, id, true, "")
	}
	wantDocs(first)
	asked := lookup.asked()
	if len(asked) != 1 {
		t.Fatalf("asked %d times, want once", len(asked))
	}
	if want := (toolcall.Target{Provider: "openai", Model: "gpt-team-a", Key: "key-team-a"}); asked[0].model != want || !asked[0].teamEntry {
		t.Errorf("asked %v, of a team: %v; want the first entry with its key", asked[0].model, asked[0].teamEntry)
	}
	if want := (knowledge.Text{Title: "Export", Description: docLink, Branch: "PROJ-7-export"}); asked[0].text != want {
		t.Errorf("text = %+v, want %+v", asked[0].text, want)
	}
	tokens := fmt.Sprintf("main 7 acme/widgets 1 team %s %d openai gpt-team-a 400 100", refs[0].ID, team)
	wantTokensOf(t, env, first, tokens)

	if got := e.attempt(t, "key-team-a", failedOn(t, head, "quota")); got != first {
		t.Fatalf("the Job is of run %s, want %s", got, first)
	}
	wantFellBack(t, env, first, store.ClassQuota)
	dispatch(t, env)
	next := e.newJob(t, first)
	wantDocs(next)
	if n := len(lookup.asked()); n != 1 {
		t.Errorf("asked %d times, want once", n)
	}
	wantTokensOf(t, env, first, tokens)
	wantTokensOf(t, env, next)
}

// Without a tool to offer, a review starts at its first dispatch and says
// nothing. The other reviews that may not look up say why. None sends a request
// to a model. The cases build on each other.
func TestLookupNotStarted(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	lookup := serveLookup(env)
	iid := int64(0)
	// at reviews a new merge request and returns its run. A note of a check in
	// the goroutine comes after a wait.
	at := func(name, note string, waits bool) string {
		t.Helper()
		iid++
		id := queueDocs(t, env, iid, sha("12346789acdef"[iid-1]))
		dispatch(t, env)
		if got := env.Job(id) == nil; got != waits {
			t.Errorf("%s: waited = %v, want %v", name, got, waits)
		}
		afterRead(t, env)
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("%s: the Job got a file:\n%s", name, file)
		}
		wantKnowledge(t, env, id, note)
		wantTokensOf(t, env, id)
		return id
	}
	none := func(name, note string, waits bool) {
		t.Helper()
		if rec := lookupRecord(t, env, at(name, note, waits)); rec != nil {
			t.Errorf("%s: record = %+v, but no lookup was made", name, rec)
		}
	}

	none("no owner team", "", false)
	team := teamOwning(t, env, "Payments")
	none("no source", "", false)
	old := addDocsAt(t, env, team, "Old", "https://old.example.com/mcp", knowledge.Tool{Name: "getIssue"})
	none("a tool without a schema", "", false)
	source := addDocs(t, env, team, issueTool())
	issues := knowledge.Switch{Source: source, Tool: "getIssue"}
	set := func(off bool) {
		t.Helper()
		if _, _, err := env.Store.SetKnowledgeOff(env.ctx, testInstance, testProjectPath, []knowledge.Switch{issues},
			knowledge.Off{issues: off}); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	none("every tool off", "", false)
	set(false)

	many := make([]knowledge.Tool, 64)
	for i := range many {
		many[i] = issueTool()
		many[i].Name = fmt.Sprintf("tool%d", i)
	}
	tooMany := addDocsAt(t, env, team, "Many", "https://many.example.com/mcp", many...)
	none("65 tools", "Too many tools are on: switch some off", false)
	for _, id := range []string{tooMany, old} {
		if _, err := env.Store.DeleteKnowledgeSource(env.ctx, id); err != nil {
			t.Fatal(err)
		}
	}

	env.Engine.Config.Jobs.Image = "ghcr.io/gopaytech/pergent:v0.16.0"
	none("an old image", "Knowledge base needs pergent v0.17.0 or newer", false)
	env.Engine.Config.Jobs.Image = docsImage
	serveVisibility(env, "public")
	none("a public repository", "Knowledge base is off for public repositories", true)
	serveVisibility(env, "internal")
	serveAccess(env, 20)
	none("a Reporter", "No doc was read: the author has no write access", true)
	serveAccess(env, 30)

	if n := len(lookup.asked()); n != 0 {
		t.Errorf("asked %d times, want never", n)
	}

	// The lookup itself finds that it has no address for the model.
	env.Engine.Knowledge = realLookup(env.Now)
	env.Engine.Config.LLM = config.LLM{Provider: "cohere", Model: "a-model", APIKeyEnv: "OPENCODE_API_KEY"}
	id := at("no address", "No doc was read: pergent.sh can't call this model's provider without a base URL", true)
	wantRecord(t, env, id, false, "")
}

// A run that is back in the queue with nothing in memory, as after a restart, has
// none of what its earlier dispatch recorded when this one looks up nothing. The
// cases build on each other: first no team owns the repository.
func TestKnowledgeOldRows(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	lookup := serveLookup(env)
	read := docOutcome().Rows
	// at dispatches a run that has rows, note and a record, and returns it.
	at := func(iid int64, head byte, rows []knowledge.Row, note string) string {
		t.Helper()
		id := queueDocs(t, env, iid, sha(head))
		if err := env.Store.SetRunKnowledge(env.ctx, id, rows, note, &store.LookupRecord{Key: "key", Ended: true, At: env.Now()}); err != nil {
			t.Fatal(err)
		}
		dispatch(t, env)
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("merge request %d got a file:\n%s", iid, file)
		}
		return id
	}
	cleared := func(id string) {
		t.Helper()
		wantKnowledge(t, env, id, "")
		if rec := lookupRecord(t, env, id); rec != nil {
			t.Errorf("record = %+v, want none", rec)
		}
	}

	cleared(at(1, '1', read, "")) // no owner team
	team := teamOwning(t, env, "Payments")
	cleared(at(2, '2', read, "")) // no source
	addDocs(t, env, team, knowledge.Tool{Name: "getIssue"})
	cleared(at(3, '3', read, "")) // no tool to offer
	cleared(at(4, '4', nil, knowledge.NoteLimit))
	if logs := env.Logs(); strings.Contains(logs, "reviewing without docs") {
		t.Errorf("a warning about nothing:\n%s", logs)
	}

	execSQL(t, env, "ALTER TABLE knowledge_repo_off RENAME TO knowledge_repo_off_gone")
	cleared(at(5, '6', read, ""))
	if !strings.Contains(env.Logs(), "what the repository switched off can't be read") {
		t.Errorf("no warning about the switches:\n%s", env.Logs())
	}

	// The store refuses to clear them: the review goes on, and the log says it.
	execSQL(t, env, `CREATE FUNCTION fail_clear() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE TRIGGER fail_clear BEFORE DELETE ON run_knowledge FOR EACH ROW EXECUTE FUNCTION fail_clear()`)
	wantKnowledge(t, env, at(6, '7', read, ""), "", docRows...)
	if !strings.Contains(env.Logs(), "what an earlier dispatch recorded of them can't be cleared") {
		t.Errorf("no warning about the rows:\n%s", env.Logs())
	}
	if n := len(lookup.asked()); n != 0 {
		t.Errorf("asked %d times, want never", n)
	}
}

// quickForge answers the checks before a lookup at once, so that a short limit is
// never over before the lookup starts.
type quickForge struct{ forge.Forge }

func (quickForge) Visibility(context.Context, string) (forge.Visibility, error) {
	return forge.VisInternal, nil
}

func (quickForge) AccessLevel(context.Context, int64, string, int64) (forge.Access, error) {
	return forge.AccessWrite, nil
}

// hold makes the lookup wait for release, whatever its context says, and then
// find docOutcome. started gets a value for each one.
func (f *fakeLookup) hold(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	begun, let := make(chan struct{}, 10), make(chan struct{})
	release = sync.OnceFunc(func() { close(let) })
	t.Cleanup(release)
	f.ask = func(context.Context) knowledge.Outcome {
		begun <- struct{}{}
		<-let
		return docOutcome()
	}
	return begun, release
}

// No model and no server holds a review longer than the limit.
func TestLookupStuck(t *testing.T) {
	t.Parallel()
	env, lookup := docsEnv(t)
	plat, _ := env.Engine.Platforms.Get(testInstance)
	plat.Forge = quickForge{plat.Forge}
	env.Engine.Platforms.Set(testInstance, plat)

	t.Run("a lookup that ends with its context", func(t *testing.T) {
		lookup.ask = func(ctx context.Context) knowledge.Outcome {
			<-ctx.Done()
			row := knowledge.Row{Source: "Tracker", Tool: "getIssue", Arguments: `{}`, Result: knowledge.ResultFailed, Reason: "not finished in time"}
			return knowledge.Outcome{Rows: []knowledge.Row{row}, Note: knowledge.NoteLimit, Asked: true, Usage: usedTokens}
		}
		env.Engine.knowledgeLimit = 50 * time.Millisecond

		id := docsReview(t, env, 1, sha('a'))

		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("the Job got a file:\n%s", file)
		}
		wantKnowledge(t, env, id, "No doc was read: the 120-second limit was reached", "failed not finished in time")
		wantRecord(t, env, id, false, "")
		wantTokensOf(t, env, id, usedByConfig(1, 400, 100))
	})

	// never is a lookup that ends long after the deadline of its review.
	never := func(iid int64, head, note, adminNote, tokens string) func(*testing.T) {
		return func(t *testing.T) {
			env.Engine.knowledgeLimit = 0
			started, release := lookup.hold(t)
			id := queueDocs(t, env, iid, head)
			dispatch(t, env)
			<-started
			wantDocsWait(t, env, id)

			env.SetNow(env.Now().Add(128 * time.Second))
			dispatch(t, env)

			stuck := func() {
				t.Helper()
				if file := jobDocs(t, env, id); file != "" {
					t.Errorf("the Job got a file:\n%s", file)
				}
				wantKnowledge(t, env, id, note)
				wantRecord(t, env, id, false, adminNote)
			}
			stuck()
			wantTokensOf(t, env, id)
			// Its tokens count, also when it ends too late for the review.
			release()
			env.Engine.knowledgeReads.running.Wait()
			stuck()
			wantTokensOf(t, env, id, tokens)
		}
	}
	t.Run("a lookup that never ends", never(2, sha('c'), knowledge.NoteLimit, "", usedByConfig(2, 400, 100)))

	team := ownerTeam(t, env)
	ref := addTeamModel(t, env, team, "team-a", "gpt-team-a", "key-team-a")
	saveChain(t, env, store.Chain{Scope: store.ScopeTeam, TeamID: team, Entries: []store.EntryRef{ref}})
	t.Run("a lookup that never ends, on a team's entry", never(3, sha('d'), knowledge.NoteNoAnswer, knowledge.NoteLimit,
		fmt.Sprintf("main 7 acme/widgets 3 team %s %d openai gpt-team-a 400 100", ref.ID, team)))
}

// A younger review does not take the place of one that waits for its docs, for
// as long as the lookup may take.
func TestLookupHoldsTheSlot(t *testing.T) {
	t.Parallel()
	env, lookup := docsEnv(t)
	env.Engine.Config.Jobs.MaxRunning = 1
	started, release := lookup.hold(t)
	deadline := env.Now().Add(128 * time.Second)
	older := queueDocs(t, env, 1, sha('a'))
	younger := queueDocs(t, env, 2, sha('c'))
	dispatch(t, env)
	<-started

	env.SetNow(deadline.Add(-time.Second))
	dispatch(t, env)
	wantDocsWait(t, env, older)
	wantDocsWait(t, env, younger)
	// Something makes it due too early: it waits on, to the same time.
	execSQL(t, env, "UPDATE runs SET not_before = NULL WHERE id = '"+older+"'")
	env.Engine.Config.Jobs.MaxRunning = 2 // one more slot, for the oldest run that is due
	dispatch(t, env)
	wantDocsWait(t, env, older)
	if got := env.Run(older).NotBefore; !got.Equal(deadline) {
		t.Errorf("the run waits to %s, want %s", got, deadline)
	}
	env.Engine.Config.Jobs.MaxRunning = 1

	release()
	afterRead(t, env)
	if file := jobDocs(t, env, older); !strings.Contains(file, docText) {
		t.Errorf("knowledge-base.md = %q", file)
	}
	wantDocsWait(t, env, younger)
	if n := len(lookup.asked()); n != 1 {
		t.Errorf("asked %d times, want only for the older review", n)
	}
}

// The tokens of a lookup count however it ends.
func TestCancelledLookupStoresItsTokens(t *testing.T) {
	t.Parallel()
	env, lookup := docsEnv(t)
	started := make(chan struct{}, 10)
	untilCancelled := func(ctx context.Context) knowledge.Outcome {
		started <- struct{}{}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("nobody cancelled the lookup")
		}
		return knowledge.Outcome{Note: knowledge.NoteLimit, Asked: true, Usage: usedTokens}
	}

	// The review is over, so nobody needs the docs.
	over := func(iid int64, head string, end func()) func(*testing.T) {
		return func(t *testing.T) {
			lookup.ask = untilCancelled
			id := queueDocs(t, env, iid, head)
			dispatch(t, env)
			<-started
			releaseDocs(t, env)
			wantDocsWait(t, env, id) // nothing happened yet

			end()
			releaseDocs(t, env)
			env.Engine.knowledgeReads.running.Wait()

			if r := env.Run(id); r.State != store.Superseded {
				t.Errorf("run = %s, want superseded", r.State)
			}
			wantTokensOf(t, env, id, usedByConfig(int(iid), 400, 100))
			releaseDocs(t, env)
			if n := env.Engine.knowledgeReads.held(env.Now()); n != 0 {
				t.Errorf("%d slots are held, want none", n)
			}
			execSQL(t, env, "UPDATE runs SET state = 'superseded'") // a new run is not needed
		}
	}
	t.Run("a newer push", over(1, sha('a'), func() { env.Enqueue(1, sha('c')) }))
	t.Run("the change is closed", over(6, sha('2'), func() {
		if _, err := env.Store.SupersedeMR(env.ctx, env.MRKey(6)); err != nil {
			t.Error(err)
		}
	}))

	t.Run("a stop of the engine", func(t *testing.T) {
		lookup.ask = untilCancelled
		id := queueDocs(t, env, 2, sha('d'))
		ctx, cancel := context.WithCancel(env.ctx)
		defer cancel()
		if err := env.Engine.DispatchOnce(ctx); err != nil {
			t.Fatal(err)
		}
		<-started

		cancel()
		env.Engine.EndTerm()

		wantDocsWait(t, env, id)
		wantTokensOf(t, env, id, usedByConfig(2, 400, 100))
		execSQL(t, env, "UPDATE runs SET state = 'superseded'")
	})

	t.Run("a failure", func(t *testing.T) {
		lookup.ask = func(context.Context) knowledge.Outcome {
			return knowledge.Outcome{Note: "No doc was read: the model answered with an error (HTTP 500)", Asked: true, Usage: usedTokens}
		}
		wantTokensOf(t, env, docsReview(t, env, 3, sha('e')), usedByConfig(3, 400, 100))
	})

	t.Run("no request", func(t *testing.T) {
		lookup.ask = func(context.Context) knowledge.Outcome {
			return knowledge.Outcome{Note: "No doc was read: the model did not answer"}
		}
		wantTokensOf(t, env, docsReview(t, env, 4, sha('f')))
	})

	// Another pod may lead then, so the store takes no write from this one.
	t.Run("a lost lease", func(t *testing.T) {
		lookup.ask = untilCancelled
		id := queueDocs(t, env, 5, sha('1'))
		leadCtx, term := env.lead(t)
		ctx, cancel := context.WithCancel(leadCtx)
		defer cancel()
		if err := env.Engine.DispatchOnce(ctx); err != nil {
			t.Fatal(err)
		}
		<-started

		term.End()
		cancel()
		env.Engine.EndTerm()

		wantTokensOf(t, env, id)
		if !strings.Contains(env.Logs(), "the tokens of a lookup can't be stored") {
			t.Errorf("no warning:\n%s", env.Logs())
		}
	})
}

// What a lookup left is on the run before its Job starts.
func TestLookupRecorded(t *testing.T) {
	t.Parallel()

	t.Run("outcomes", func(t *testing.T) {
		t.Parallel()
		env, lookup := docsEnv(t)
		// What the run has when its Job is created.
		type stored struct {
			rows, tokens int
			note         string
			record       bool
		}
		var before stored
		env.Kube.PrependReactor("create", "jobs", func(act k8stesting.Action) (bool, runtime.Object, error) {
			id := act.(k8stesting.CreateAction).GetObject().(*batchv1.Job).Labels["pergent.sh/run"]
			rows, note, err := env.Store.RunKnowledge(env.ctx, id)
			if err != nil {
				t.Error(err)
			}
			before = stored{len(rows), len(storedTokens(t, env, id)), note, lookupRecord(t, env, id) != nil}
			return false, nil, nil
		})
		searched := docOutcome().Rows[0]
		const silent = "No doc was read: the model did not answer"
		for i, c := range []struct {
			name      string
			out       knowledge.Outcome
			adminNote string
			rows      []string
		}{
			{name: "a doc", out: docOutcome(), rows: docRows},
			{name: "nothing to read", out: knowledge.Outcome{Note: knowledge.NoteNothing, Ended: true, Asked: true, Usage: usedTokens}},
			{name: "nothing handed over", out: knowledge.Outcome{Rows: []knowledge.Row{searched}, Note: knowledge.NoteNoDoc, Ended: true, Asked: true, Usage: usedTokens},
				rows: []string{"searched"}},
			{name: "a failure after a call", out: knowledge.Outcome{Rows: []knowledge.Row{searched}, Note: knowledge.NoteRequests, Asked: true, Usage: usedTokens},
				rows: []string{"searched"}},
			{name: "a hidden error", out: knowledge.Outcome{Note: silent, Admin: "No doc was read: refused " + testDeployToken + " " + testLLMKey, Asked: true, Usage: usedTokens},
				adminNote: "No doc was read: refused *** ***"},
		} {
			lookup.ask = func(context.Context) knowledge.Outcome { return c.out }
			before = stored{}

			id := docsReview(t, env, int64(i+1), sha("12346"[i]))

			if file := jobDocs(t, env, id); strings.Contains(file, docText) != (len(c.out.Docs) > 0) {
				t.Errorf("%s: knowledge-base.md = %q", c.name, file)
			}
			if want := (stored{len(c.rows), 1, c.out.Note, true}); before != want {
				t.Errorf("%s: before the Job the run had %+v, want %+v", c.name, before, want)
			}
			wantKnowledge(t, env, id, c.out.Note, c.rows...)
			wantRecord(t, env, id, c.out.Ended, c.adminNote)
		}
	})

	// Docs that do not fit are the first input to go, and their rows say so.
	// room makes a library skill the only one, which leaves n bytes for the
	// other inputs.
	room := func(t *testing.T, env *testEnv, n int) {
		t.Helper()
		env.AddSkill("huge", string(bytes.Repeat([]byte("x"), inputs.ConfigMapLimit-n)))
		env.SetDefaultSkills("huge")
	}
	dropped := func(t *testing.T, env *testEnv, id string) {
		t.Helper()
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("the Job got a file of %d bytes", len(file))
		}
		wantKnowledge(t, env, id, "", "searched", "dropped "+docReason)
		wantRecord(t, env, id, true, "")
		if !strings.Contains(env.Logs(), knowledgeDroppedMsg) {
			t.Errorf("no warning:\n%s", env.Logs())
		}
		if got := env.ConfigMap(id).Data["change-description.md"]; got != "Export\n\n"+docLink {
			t.Errorf("change-description.md = %q; want it still there", got)
		}
	}

	t.Run("dropped by Fit", func(t *testing.T) {
		t.Parallel()
		env, _ := docsEnv(t)
		room(t, env, 100) // the description needs 49 bytes, the doc over 150
		dropped(t, env, docsReview(t, env, 1, sha('a')))
	})

	t.Run("dropped for the linked repositories", func(t *testing.T) {
		t.Parallel()
		env, gh := linkedGitHub(t)
		lookup := serveLookup(env)
		// Longer than linked-repos.json, so that dropping it makes the room.
		out := outcomeWith(strings.Repeat("A long doc. ", 200))
		lookup.ask = func(context.Context) knowledge.Outcome { return out }
		addDocs(t, env, teamOwningRepo(t, env, "Payments", ghInstance, ghRepoPath), issueTool())
		head := sha('a')
		pr := ghPR(3, head)
		pr["title"], pr["body"], pr["user"] = "Export", docLink, map[string]any{"id": docAuthor, "login": "dev"}
		gh.ServePR(3, pr)
		gh.Reply(http.MethodGet, ghRepoAPI+"/collaborators/dev/permission", http.StatusOK,
			map[string]any{"permission": "write", "role_name": "write"})
		gh.Reply(http.MethodPost, ghRepoAPI+"/check-runs", http.StatusCreated, map[string]any{"id": 1})
		serveCompare(gh, sha('b'), head, "render/comment.go")
		// Everything fits until linked-repos.json comes.
		room(t, env, len("Export\n\n"+docLink)+len(knowledge.File(out.Docs))+10)
		id := ghEnqueue(t, env, 3, head)

		dispatch(t, env)
		afterRead(t, env)

		dropped(t, env, id)
		if len(linkedEntries(t, env, id)) != 1 {
			t.Error("the Job has no linked repository")
		}
	})
}

// A restart during a lookup leaves nothing of it, so the model is asked again. The
// tokens of both lookups count.
func TestKnowledgeRestart(t *testing.T) {
	t.Parallel()
	env, lookup := docsEnv(t)
	id := queueDocs(t, env, 1, sha('a'))
	dispatch(t, env)
	env.Engine.knowledgeReads.running.Wait()
	env.Engine.forgetLastTerm()
	afterRead(t, env)
	wantDocsWait(t, env, id) // to the deadline of the lost lookup

	env.SetNow(env.Now().Add(128 * time.Second))
	dispatch(t, env)
	wantDocsWait(t, env, id)
	afterRead(t, env)

	if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
		t.Errorf("knowledge-base.md = %q", file)
	}
	wantKnowledge(t, env, id, "", docRows...)
	if n := len(lookup.asked()); n != 2 {
		t.Errorf("asked %d times, want 2", n)
	}
	wantTokensOf(t, env, id, usedByConfig(1, 400, 100), usedByConfig(1, 400, 100))
}

// The reviewers of a multi review share the lookup of their run, on its entry,
// and the judge gets no docs. The judge's next attempt is the run people see, so
// it names the docs too. It sets config.PanelMinVersion, so it is not parallel.
func TestLookupInMultiReview(t *testing.T) {
	e := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-j", "team-j2"})
	env := e.env
	lookup := serveLookup(env)
	addDocs(t, env, ownerTeam(t, env), issueTool())
	head := sha('a')
	servePublish(env, 1, head)
	id := docsReview(t, env, 1, head)
	if r := env.Run(id); r.State != store.Waiting || r.SkipReason != store.WaitReviewers {
		t.Fatalf("run = %s/%q; want a multi review\n%s", r.State, r.SkipReason, env.Logs())
	}
	wantKnowledge(t, env, id, "", docRows...)

	dispatch(t, env)
	ms := []store.ReviewMember{memberOf(t, env, id, 1), memberOf(t, env, id, 2)}
	file := jobDocs(t, env, ms[0].ID)
	if !strings.Contains(file, docText) || jobDocs(t, env, ms[1].ID) != file {
		t.Errorf("the reviewers have %q and %q; want the same docs", file, jobDocs(t, env, ms[1].ID))
	}

	releaseReviewers(t, e, id, ms, clean(t, head), clean(t, head))
	dispatch(t, env)
	judgeJob(t, env, id)
	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the judge got a file:\n%s", file)
	}
	wantKnowledge(t, env, id, "", docRows...)

	e.postJudge(t, id, withRoleError(t, clean(t, head), "quota", roleJudge))
	publish(t, env)
	wantFellBack(t, env, id, store.ClassQuota)
	dispatch(t, env)
	next := e.nextJudge(t, id)
	judgeJob(t, env, next)
	if file := jobDocs(t, env, next); file != "" {
		t.Errorf("the second judge got a file:\n%s", file)
	}
	wantKnowledge(t, env, next, "", docRows...)
	wantRecord(t, env, next, true, "")
	if asked := lookup.asked(); len(asked) != 1 || asked[0].model.Model != "gpt-team-a" || asked[0].model.Key != "key-team-a" {
		t.Errorf("asked %d times; want once, the entry of the run", len(asked))
	}

	e.postJudge(t, next, clean(t, head))
	publish(t, env)
	if body := createdComment(t, env, 1); strings.Count(body, "_Knowledge base: read 1 doc: `PROJ-7`._") != 1 ||
		strings.Count(body, "Knowledge base") != 1 {
		t.Errorf("want the line once in the judge's comment:\n%s", body)
	}
}

// Docs that the review could not name on its page are not given to it.
func TestKnowledgeRowsNotWritten(t *testing.T) {
	t.Parallel()
	env, _ := docsEnv(t)
	execSQL(t, env, "ALTER TABLE run_knowledge ADD CHECK (false)")

	id := docsReview(t, env, 1, sha('a'))

	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the Job got a file:\n%s", file)
	}
	if !strings.Contains(env.Logs(), "reviewing without docs: what was read can't be stored") {
		t.Errorf("no warning:\n%s", env.Logs())
	}
}

// The comment of a review has one line about the docs it read, also when it is
// written again. Rows that can't be read cost the line, not the review.
func TestPublishKnowledgeLine(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	pad := strings.Repeat("a", 55)
	report := func(iid int64, head string) string {
		t.Helper()
		id := env.Report(iid, head, resultFor(t, head, skillWithFinding(t, "has_blocking_issues", "blocking")))
		servePublish(env, iid, head)
		rows := []knowledge.Row{
			{Link: docLink, Source: "Tracker", Tool: "getIssue", Name: "PROJ-7", Result: knowledge.ResultRead},
			{Link: docLink + "0", Source: "Tracker", Tool: "getIssue", Name: "PROJ-70", Result: knowledge.ResultFailed},
			// Stored with a key that the engine got to know later: the line
			// would cut it in two.
			{Link: docLink + "1", Source: "Tracker", Tool: "getIssue", Name: pad + testLLMKey, Result: knowledge.ResultRead},
		}
		if err := env.Store.SetRunKnowledge(env.ctx, id, rows, "", nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	line := "\n_Knowledge base: read 2 docs: `PROJ-7`, `" + pad + "***`. 1 failed._\n\n"

	report(1, sha('a'))
	publish(t, env)
	body := createdComment(t, env, 1)
	if strings.Count(body, line) != 1 || strings.Count(body, "Knowledge base") != 1 {
		t.Errorf("want the line %q once in:\n%s", line, body)
	}

	// Written again, as after a dismissal.
	// An unchanged comment is not written, so the one on the change differs.
	serveNote(env, 1, createdNote, "something else")
	env.GitLab.Reply(http.MethodPut, notePath(1, createdNote), http.StatusOK, `{}`)
	if ok, err := env.Store.RepublishNewest(env.ctx, env.MRKey(1)); err != nil || !ok {
		t.Fatalf("RepublishNewest = %v, %v", ok, err)
	}
	publish(t, env)
	puts := env.GitLab.Requests(http.MethodPut, notePath(1, createdNote))
	if len(puts) != 1 {
		t.Fatalf("got %d note updates, want 1\n%s", len(puts), env.Logs())
	}
	if again, _ := puts[0].JSON(t)["body"].(string); strings.Count(again, line) != 1 {
		t.Errorf("written again without the line:\n%s", again)
	}

	id := report(2, sha('c'))
	execSQL(t, env, "ALTER TABLE run_knowledge RENAME TO run_knowledge_gone")
	publish(t, env)
	if body := createdComment(t, env, 2); strings.Contains(body, "Knowledge base") {
		t.Errorf("a line with no rows to read:\n%s", body)
	}
	wantPublished(t, env, id)
	if !strings.Contains(env.Logs(), "couldn't read which docs the review read") {
		t.Errorf("no warning:\n%s", env.Logs())
	}
}
