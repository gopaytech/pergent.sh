package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

const (
	// testText is what a person types in a Test.
	testText = "Implements page 42. TEXT-MARKER-64"
	// docName is what the fake model calls the doc that it hands over.
	docName = "NAME-MARKER-65"
	// providerWords are in every error of the fake model.
	providerWords = "PROVIDER-MARKER-66"

	pageCall = `{"id":42}`

	noTestEntry    = "there is no model entry to test with"
	overLimit      = "the test needs the model, and a limit is reached: "
	testRunning    = "a test is already running"
	noAnswer       = "No doc was read: the model did not answer"
	refusedKey     = "No doc was read: the model refused the key (HTTP 401)"
	noToolNote     = "No tool can be used here: switch one on, or connect and save its source again"
	badTestText    = "type what an MR description would say, at most 16 KiB"
	noServerAnswer = "no MCP server answered at this address"
)

// lookupModel is a model provider in the OpenAI format that looks up a doc: it
// calls the first tool with arguments, and then hands over what that read, or
// nothing when it failed. An answer costs 100 tokens in and 10 out.
type lookupModel struct {
	url       string
	arguments string // "" is pageCall
	status    int    // not 0: every request gets this error
	// before runs before request n, from 0, is answered.
	before func(n int, r *http.Request)

	mu     sync.Mutex
	bodies []string
	keys   []string
}

func (m *lookupModel) start(t *testing.T) *lookupModel {
	t.Helper()
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *lookupModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	n := len(m.bodies)
	m.bodies = append(m.bodies, string(body))
	m.keys = append(m.keys, r.Header.Get("Authorization"))
	m.mu.Unlock()
	if m.before != nil {
		m.before(n, r)
	}
	if m.status != 0 {
		http.Error(w, providerWords, m.status)
		return
	}
	var in struct {
		Messages []struct {
			Role, Content string
		}
	}
	_ = json.Unmarshal(body, &in)
	name, arguments := "t1", m.arguments
	if arguments == "" {
		arguments = pageCall
	}
	for _, message := range in.Messages {
		if message.Role != "tool" {
			continue
		}
		name, arguments = "hand_over", `{"documents":[]}`
		if strings.HasPrefix(message.Content, "Answer a1") {
			arguments = `{"documents":[{"answer":"a1","name":"` + docName + `","reason":"The text names it."}]}`
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"tool_calls": []any{map[string]any{"id": "call-1", "type": "function",
			"function": map[string]string{"name": name, "arguments": arguments}}}}}},
		"usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
	})
}

// body is request n.
func (m *lookupModel) body(t *testing.T, n int) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if n >= len(m.bodies) {
		t.Fatalf("the model got no request %d", n)
	}
	return m.bodies[n]
}

// requests is how often the model was asked.
func (m *lookupModel) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// description is the message of request 0 that says what a person typed.
func (m *lookupModel) description(t *testing.T) string {
	t.Helper()
	body := m.body(t, 0)
	var in struct {
		Messages []struct {
			Role, Content string
		}
	}
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	for _, message := range in.Messages {
		if message.Role == "user" {
			return message.Content
		}
	}
	t.Fatalf("no message of a user in %s", body)
	return ""
}

// readPage is the call of a Test that worked, and readPageDoc its doc.
var (
	readPage = RunKnowledgeCallView{Source: "Docs", Tool: "getPage", Arguments: pageCall, Name: docName, Result: "read",
		Chars: len(docText), Reason: "The text names it."}
	readPageDoc = KnowledgeTestDocView{Name: docName, Source: "Docs", Tool: "getPage", Text: docText}
)

// readView is the answer of a Test that worked, without the time it took.
func readView(entry string) KnowledgeTestView {
	return KnowledgeTestView{Entry: entry, Calls: []RunKnowledgeCallView{readPage}, Docs: []KnowledgeTestDocView{readPageDoc},
		Tokens: &UsageTokensView{In: 200, Out: 20, Prompt: 200, Output: 20, Total: 220}}
}

// noteView is the answer of a Test that asked no model.
func noteView(note string) KnowledgeTestView {
	return KnowledgeTestView{Note: note, Calls: []RunKnowledgeCallView{}, Docs: []KnowledgeTestDocView{}}
}

func wantView(t *testing.T, what string, got, want KnowledgeTestView) {
	t.Helper()
	got.MS = 0
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Errorf("%s = %s\nwant %s", what, a, b)
	}
}

// --- without a database ---

// deadlines is a response that keeps the deadlines that a handler asks for.
type deadlines struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (d *deadlines) SetReadDeadline(at time.Time) error  { d.read = at; return nil }
func (d *deadlines) SetWriteDeadline(at time.Time) error { d.write = at; return nil }

// A Test takes more time than the server gives: 130 seconds for the connection.
// Connect does not.
func TestKnowledgeTestDeadline(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	for what, tc := range map[string]struct {
		h    knowledgeHandler
		body map[string]any
		want time.Duration
	}{
		"Test":    {callTest, testBody(closedAddress, testText, nil), 130 * time.Second},
		"Connect": {callConnect, connectBody(closedAddress), 0},
	} {
		w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		tc.h(d, w, knowledgeRequest(t, tc.body), adminScope)
		if w.Code != http.StatusBadRequest || !strings.HasPrefix(errorOf(t, w.ResponseRecorder), "cannot reach the server: ") {
			t.Fatalf("%s = %d %s", what, w.Code, w.Body)
		}
		for which, at := range map[string]time.Time{"read": w.read, "write": w.write} {
			if tc.want == 0 && at.IsZero() {
				continue
			}
			if left := at.Sub(start); left < tc.want || left > tc.want+5*time.Second {
				t.Errorf("%s: the %s deadline is after %v, want %v", what, which, left, tc.want)
			}
		}
	}

	r, cancel := d.longTest(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	defer cancel()
	if end, ok := r.Context().Deadline(); !ok || time.Until(end) > 120*time.Second || time.Until(end) < 115*time.Second {
		t.Errorf("the Test ends in %v, want 120 seconds", time.Until(end))
	}
}

// On a real server the answer of a long Test arrives. A route beside it keeps
// the time of the server.
func TestKnowledgeTestConnection(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	const limit = 20 * time.Millisecond
	late := func(w http.ResponseWriter, _ *http.Request) {
		over, cancel := context.WithTimeout(context.Background(), 2*limit)
		defer cancel()
		<-over.Done()
		_, _ = io.WriteString(w, "an answer")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /test", func(w http.ResponseWriter, r *http.Request) {
		r, cancel := d.longTest(w, r)
		defer cancel()
		late(w, r)
	})
	mux.HandleFunc("POST /other", late)
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.WriteTimeout = limit
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.Start()
	t.Cleanup(srv.Close)
	post := func(path string) (string, error) {
		res, err := srv.Client().Post(srv.URL+path, "application/json", strings.NewReader("{}"))
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return string(body), err
	}
	if got, err := post("/test"); err != nil || got != "an answer" {
		t.Errorf("a long Test = %q, %v", got, err)
	}
	if got, err := post("/other"); err == nil && got != "" {
		t.Errorf("the route beside it = %q, want no answer after the limit", got)
	}
}

// When pergent.sh stops, a running Test ends at once, and its tokens are stored.
func TestKnowledgeTestStops(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	d.stopping = stopping
	model := (&lookupModel{before: func(_ int, r *http.Request) {
		stop()
		<-r.Context().Done() // the Test ends the request
	}}).start(t)
	var stored []store.LookupUsage
	d.addLookupUsage = func(ctx context.Context, u store.LookupUsage) error {
		if end, ok := ctx.Deadline(); ctx.Err() != nil || !ok || time.Until(end) > 5*time.Second {
			t.Errorf("the tokens are stored with %v and the end %v", ctx.Err(), end)
		}
		stored = append(stored, u)
		return nil
	}

	r, cancel := d.longTest(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	defer cancel()
	start := time.Now()
	out, _, refusal, err := d.lookUpTest(r.Context(), knowledgeTest{text: testText, offered: pageOffer(t, closedAddress),
		model: func(context.Context) (testModel, string, error) {
			return testModel{entry: entryAt(store.SourceTeam, model.url), usage: store.LookupUsage{Team: 3}}, "", nil
		}})
	if err != nil || refusal != "" || !out.Asked || out.Ended {
		t.Errorf("a stopped Test = %+v, %q, %v", out, refusal, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the Test ended after %v", took)
	}
	if len(stored) != 1 || stored[0].Team != 3 || stored[0].Entry.ID != "e" || !stored[0].Usage.Missing {
		t.Errorf("stored %+v, want one row that misses a report", stored)
	}
}

// Why a Test in a repository asks no model. As in a review, the platform is
// asked for the visibility last.
func TestKnowledgeTestNotes(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	d.sources = syncmap.New[RepoSource](nil)
	team := store.Team{ID: 3, Name: "Payments"}
	one := []store.KnowledgeSource{{ID: "s1", TeamID: 3, Name: "Docs", Tools: []knowledge.Tool{storedTool("getPage")}}}
	for _, tc := range []struct {
		name  string
		rs    repoSources
		vis   forge.Visibility
		note  string
		asked bool
	}{
		{"no owner team", repoSources{}, forge.VisPublic, noOwnerNote, false},
		{"no source", repoSources{team: team}, forge.VisPublic, "This repository has no source", false},
		{"the source is off", repoSources{team: team, sources: one, off: knowledge.Off{{Source: "s1"}: true}}, forge.VisPublic, noToolNote, false},
		{"65 tools", repoSources{team: team, sources: []store.KnowledgeSource{{ID: "s1", Tools: storedTools("a", 65)}}}, forge.VisPublic, tooManyTools, false},
		{"public", repoSources{team: team, sources: one}, forge.VisPublic, publicNote, true},
		{"private", repoSources{team: team, sources: one}, forge.VisPrivate, "", true},
	} {
		src := &visSource{vis: tc.vis}
		d.sources.Set("main", src)
		offered, note := d.repoTestOffer(ctx, settings.Effective{Instance: "main", Project: "acme/payments"}, tc.rs)
		if note != tc.note || (src.repo != "") != tc.asked || (note == "" && offered.Empty()) {
			t.Errorf("%s: note %q, asked for the visibility: %v; want %q, %v", tc.name, note, src.repo != "", tc.note, tc.asked)
		}
	}
}

// The text is all that a person types: 1 to 16 KiB. The body of an older page,
// with a link, is refused. Nothing is sent for any of these.
func TestKnowledgeTestText(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	s := docsServer()
	address := s.Start(t)
	const largest = 16 << 10
	for name, tc := range map[string]struct{ text, want string }{
		"empty":        {"", badTestText},
		"only spaces":  {" \n\t ", badTestText},
		"too long":     {strings.Repeat("a", largest+1), badTestText},
		"the largest":  {strings.Repeat("a", largest), ""},
		"2-byte chars": {strings.Repeat("é", largest/2+1), badTestText},
		"one word":     {"x", ""},
	} {
		if got := checkTestText(tc.text); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if tc.want != "" {
			wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, tc.text, nil)), name, http.StatusBadRequest, tc.want)
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"a link":           func(m map[string]any) { delete(m, "text"); m["link"] = "https://docs.example.com/d/42" },
		"an unknown field": func(m map[string]any) { m["model"] = "a-model" },
	} {
		wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, testText, edit)), name, http.StatusBadRequest,
			`the body must be {"id": ..., "name": ..., "description": ..., "url": ..., "headerName": ..., "headerValue": ..., "tools": [...], "teams": [...], "text": ...}`)
	}
	wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, testText, func(m map[string]any) { m["tools"] = []any{} })),
		"no tool", http.StatusBadRequest, "tick at least one tool to test")
	if n := asked(s); n != 0 {
		t.Errorf("the server got %d requests", n)
	}

	// JSON can write a character with 6 bytes. The largest text still fits.
	body, err := json.Marshal(RepoKnowledgeTestInput{Text: strings.Repeat("\x01", largest)})
	if err != nil {
		t.Fatal(err)
	}
	var in RepoKnowledgeTestInput
	if err := decodeStrictLimit(httptest.NewRequest("POST", "/", strings.NewReader(string(body))), &in, maxRepoTestBody); err != nil || len(in.Text) != largest {
		t.Errorf("the largest body: %v, %d bytes", err, len(in.Text))
	}
}

// Why a server can't be used, for who asks. A maintainer at a new address reads
// one text for all.
func TestKnowledgeTestServer(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	address := docsServer().Start(t)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<h1>INNER-PAGE-55</h1>")
	}))
	t.Cleanup(page.Close)
	wrong := func(m map[string]any) { m["headerValue"] = docsTokenTwo }
	for _, tc := range []struct {
		name, url string
		edit      func(map[string]any)
		admin     string // its start
	}{
		{"a closed port", closedAddress, nil, "cannot reach the server: "},
		{"an HTML page", page.URL, nil, "not an MCP server"},
		{"401", address, wrong, "the server refused the header value (HTTP 401)"},
	} {
		body := testBody(tc.url, testText, tc.edit)
		rec := callKnowledge(t, d, callTest, adminScope, body)
		if got := errorOf(t, rec); rec.Code != http.StatusBadRequest || !strings.HasPrefix(got, tc.admin) {
			t.Errorf("%s, admin = %d %q, want %q", tc.name, rec.Code, got, tc.admin)
		}
		wantRefused(t, callKnowledge(t, d, callTest, maintainerScope, body), tc.name+", maintainer", http.StatusBadRequest, noServerAnswer)
	}
}

// A Test takes the first entry that is there and works. It is refused when
// there is none, or when a limit stops one before it: a review would go on to
// the next entry.
func TestKnowledgeTestPick(t *testing.T) {
	t.Parallel()
	one := store.EntryRef{Source: store.SourceGlobal, ID: "one"}
	two := store.EntryRef{Source: store.SourceGlobal, ID: "two"}
	own := store.EntryRef{Source: store.SourceTeam, ID: "own"}
	removed := store.EntryRef{Source: store.SourceGlobal, ID: "removed"}
	keyless := store.EntryRef{Source: store.SourceGlobal, ID: "keyless"}
	entries := map[store.EntryRef]instances.Model{
		one: {ID: "one", Key: "k"}, two: {ID: "two", Key: "k"}, own: {ID: "own", Key: "k", TeamID: 3}, keyless: {ID: "keyless"},
	}
	limited := func(refs ...store.EntryRef) map[store.EntryRef]bool {
		out := map[store.EntryRef]bool{}
		for _, ref := range refs {
			out[ref] = true
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		in      chain.Input
		want    store.EntryRef
		refusal string
	}{
		{"the first", chain.Input{Refs: []store.EntryRef{one, two}}, one, ""},
		{"the first is removed", chain.Input{Refs: []store.EntryRef{removed, two}}, two, ""},
		{"the first is marked", chain.Input{Refs: []store.EntryRef{one, two}, Marks: map[store.EntryRef]store.Mark{one: {Ref: one, Class: store.ClassAuth}}}, two, ""},
		{"the first has no key", chain.Input{Refs: []store.EntryRef{keyless, two}}, two, ""},
		{"the model limit, the second is free", chain.Input{Refs: []store.EntryRef{one, two}, ModelLimitUsedUp: limited(one)}, store.EntryRef{}, overLimit + "model limit used up"},
		{"the team limit, the second is free", chain.Input{Refs: []store.EntryRef{own, two}, OwnerTeam: 3, TeamLimitUsedUp: limited(own)}, store.EntryRef{}, overLimit + "team limit used up"},
		{"the instance's quota, the second is free", chain.Input{Refs: []store.EntryRef{one, own}, OwnerTeam: 3, InstanceQuotaUsedUp: true}, store.EntryRef{}, overLimit + "instance quota used up"},
		{"removed, then a limit, the third is free", chain.Input{Refs: []store.EntryRef{removed, one, two}, ModelLimitUsedUp: limited(one)}, store.EntryRef{}, overLimit + "model limit used up"},
		{"the second is over its limit", chain.Input{Refs: []store.EntryRef{one, two}, ModelLimitUsedUp: limited(two)}, one, ""},
		{"no chain", chain.Input{}, store.EntryRef{}, noTestEntry},
		{"all removed", chain.Input{Refs: []store.EntryRef{removed}}, store.EntryRef{}, noTestEntry},
		{"another team's", chain.Input{Refs: []store.EntryRef{own}, OwnerTeam: 4}, store.EntryRef{}, noTestEntry},
		{"the model limit", chain.Input{Refs: []store.EntryRef{one}, ModelLimitUsedUp: limited(one)}, store.EntryRef{}, overLimit + "model limit used up"},
		{"the team limit", chain.Input{Refs: []store.EntryRef{own}, OwnerTeam: 3, TeamLimitUsedUp: limited(own)}, store.EntryRef{}, overLimit + "team limit used up"},
		{"the instance's quota", chain.Input{Refs: []store.EntryRef{one}, InstanceQuotaUsedUp: true}, store.EntryRef{}, overLimit + "instance quota used up"},
		{"the instance's quota, a team's entry", chain.Input{Refs: []store.EntryRef{own}, OwnerTeam: 3, InstanceQuotaUsedUp: true}, own, ""},
		{"removed, then a limit", chain.Input{Refs: []store.EntryRef{removed, one}, ModelLimitUsedUp: limited(one)}, store.EntryRef{}, overLimit + "model limit used up"},
	} {
		tc.in.Entries = entries
		got, refusal := testEntry(tc.in)
		if refusal != tc.refusal || (refusal == "" && got.Ref != tc.want) {
			t.Errorf("%s: %+v, %q; want %+v, %q", tc.name, got.Ref, refusal, tc.want, tc.refusal)
		}
	}
}

// pageOffer offers getPage of the source Docs at address.
func pageOffer(t *testing.T, address string) knowledge.Offered {
	t.Helper()
	o, err := knowledge.NewOffered([]knowledge.Source{{ID: "s1", Name: "Docs", URL: address, HeaderName: "Authorization", HeaderValue: docsToken,
		Tools: []knowledge.Tool{storedTool("getPage")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// entryAt is a decision for an entry of source, at the address of a provider.
func entryAt(source, address string) chain.Decision {
	return chain.Decision{Ref: store.EntryRef{Source: source, ID: "e"}, Entry: instances.Model{ID: "e", Name: "entry-one", Key: teamKeyOne,
		LLM: config.LLM{Provider: "openai", Model: "a-model", BaseURL: address}}}
}

// The model gets the text as the description of a change, and the answer shows
// what a review would get. Nothing of it is in a log line.
func TestKnowledgeTestAsks(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	logs := &lockedBuffer{}
	d.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	model := (&lookupModel{}).start(t)
	s := docsServer()
	entry := entryAt(store.SourceTeam, model.url)

	out := d.askTest(ctx, testText, pageOffer(t, s.Start(t)), entry, mcp.ViewSaved)
	wantView(t, "a Test", d.knowledgeTestView(out, entryLabel(entry.Entry), false), readView("entry-one"))
	if got, want := model.description(t), "Title: \nSource branch: \n\nDescription:\n"+testText; got != want {
		t.Errorf("the model got %q, want %q", got, want)
	}
	if model.keys[0] != "Bearer "+teamKeyOne || called(s) != 1 {
		t.Errorf("the model got the key %q, and %d tools were called", model.keys[0], called(s))
	}
	if logs.String() != "" {
		t.Errorf("logged %s", logs.String())
	}

	// The tool of a server that is down: the row says why, for who asks.
	for view, want := range map[mcp.View]string{mcp.ViewSaved: noServerAnswer, mcp.ViewAdmin: "cannot reach the server: "} {
		out := d.askTest(ctx, testText, pageOffer(t, closedAddress), entry, view)
		got := d.knowledgeTestView(out, "", false)
		if len(got.Calls) != 1 || got.Calls[0].Result != "failed" || !strings.HasPrefix(got.Calls[0].Reason, want) ||
			(view != mcp.ViewAdmin && got.Calls[0].Reason != want) || len(got.Docs) != 0 || got.Note != "The lookup found no doc to give to the review" {
			t.Errorf("view %v: %+v, want the reason %q", view, got, want)
		}
	}
}

// A team can type any address for its entry, so only an admin reads what is
// there, and then also the tokens, which tell that something answered.
func TestKnowledgeTestRoles(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	model := (&lookupModel{status: http.StatusUnauthorized}).start(t)
	offered := pageOffer(t, closedAddress)
	none := &UsageTokensView{}
	for _, tc := range []struct {
		name   string
		source string
		admin  bool
		note   string
		tokens *UsageTokensView
	}{
		{"a team's entry, maintainer", store.SourceTeam, false, noAnswer, nil},
		{"a team's entry, admin", store.SourceTeam, true, refusedKey, none},
		{"a global entry, maintainer", store.SourceGlobal, false, refusedKey, none},
		{"a global entry, admin", store.SourceGlobal, true, refusedKey, none},
	} {
		want := noteView(tc.note)
		want.Entry, want.Tokens = "entry-one", tc.tokens
		out := d.askTest(ctx, testText, offered, entryAt(tc.source, model.url), mcp.ViewSaved)
		wantView(t, tc.name, d.knowledgeTestView(out, "entry-one", tc.admin), want)
	}

	// Tokens that nobody reported tell the same.
	hidden := knowledge.Outcome{Note: noAnswer, Admin: "exact", Asked: true, Usage: toolcall.Usage{Missing: true}}
	want := noteView(noAnswer)
	wantView(t, "no report, maintainer", d.knowledgeTestView(hidden, "", false), want)
	want.Note, want.Tokens, want.TokensMissing = "exact", &UsageTokensView{Unknown: 1}, true
	wantView(t, "no report, admin", d.knowledgeTestView(hidden, "", true), want)
	// With no request to the model there are no tokens to show.
	wantView(t, "not asked", d.knowledgeTestView(knowledge.Outcome{Note: "why"}, "", true), noteView("why"))
}

// No part of a known key is left where a long doc is cut, nor in the name that
// the model gave to it.
func TestKnowledgeTestCutsNoKey(t *testing.T) {
	const key = "not-a-real-key-example"
	t.Setenv("KNOWLEDGE_TEST_LLM_KEY", key)
	d := storelessDashboard(t)
	d.cfg.LLM = config.LLM{APIKeyEnv: "KNOWLEDGE_TEST_LLM_KEY"}
	s := docsServer()
	s.Tools[0].Text = func(map[string]any) (string, bool) {
		return strings.Repeat("x", 9995) + key + strings.Repeat("y", 50), false
	}
	model := (&lookupModel{}).start(t)

	got := d.knowledgeTestView(d.askTest(ctx, testText, pageOffer(t, s.Start(t)), entryAt(store.SourceGlobal, model.url), mcp.ViewAdmin), "", true)
	want := strings.Repeat("x", 9995) + "***yy\n\n[The rest of this document was cut.]"
	if len(got.Docs) != 1 || got.Docs[0].Text != want {
		t.Errorf("the docs = %.200q\nwant the text without the key", got.Docs)
	}

	row := knowledge.Row{Source: "Docs", Tool: "getPage", Name: key, Result: knowledge.ResultRead, Reason: "see " + key, Arguments: `{"id":"` + key + `"}`}
	view, err := json.Marshal(d.knowledgeTestView(knowledge.Outcome{Rows: []knowledge.Row{row}, Docs: []knowledge.Doc{{Row: row, Text: key}}}, "", true))
	if err != nil || strings.Contains(string(view), key) {
		t.Errorf("the answer holds the key: %s, %v", view, err)
	}
}

// The audit entry has the sources, the tools and the results. It has not what
// was asked, nor what a doc is called.
func TestKnowledgeTestDetail(t *testing.T) {
	t.Parallel()
	label := func(id string) string { return map[string]string{"s1": "Payments: Docs", "s2": "Wiki"}[id] }
	rows := []knowledge.Row{
		{SourceID: "s2", Source: "Wiki", Tool: "search", Arguments: `{"q":"refunds"}`, Result: knowledge.Searched},
		{SourceID: "s1", Source: "Docs", Tool: "getPage", Arguments: pageCall, Name: docName, Reason: "why", Result: knowledge.ResultRead},
		{SourceID: "s1", Source: "Docs", Tool: "getPage", Arguments: `{"id":7}`, Reason: "the server said: no such page", Result: knowledge.ResultFailed},
	}
	const want = "Wiki tool=search result=searched, Payments: Docs tool=getPage result=read, Payments: Docs tool=getPage result=failed"
	if got := testDetail(rows, label); got != want {
		t.Errorf("detail = %q\nwant %q", got, want)
	}
}

// --- with a database ---

// modelAt adds an entry of team, or with 0 a global one, that sends to address,
// and returns how a chain names it. The key is teamKeyOne.
func (te *teamsEnv) modelAt(team int64, name, address string) store.EntryRef {
	te.t.Helper()
	target := modelsURL
	if team != 0 {
		target = teamURL(team, "/models")
	}
	v := decode[struct {
		ID string `json:"id"`
	}](te.t, te.sendJSON(te.admin, "POST", target, map[string]any{"name": name, "provider": "openai", "model": "gpt-" + name,
		"baseURL": address, "apiKey": teamKeyOne}), "add the model "+name, http.StatusCreated)
	te.clock.advance(time.Second) // the lists are in the order the entries were added
	if team != 0 {
		return store.EntryRef{Source: store.SourceTeam, ID: v.ID}
	}
	return store.EntryRef{Source: store.SourceGlobal, ID: v.ID}
}

// chainFor stores the review models of team, or with 0 those of main/acme/payments.
func (te *teamsEnv) chainFor(team int64, refs ...store.EntryRef) {
	te.t.Helper()
	c := store.Chain{Scope: store.ScopeTeam, TeamID: team, Entries: refs}
	if team == 0 {
		c = store.Chain{Scope: store.ScopeRepo, Instance: "main", Project: "acme/payments", SavedByAdmin: true, Entries: refs}
	}
	if err := te.st.SaveChain(ctx, c, te.clock.now()); err != nil {
		te.t.Fatal(err)
	}
}

// lookupRow is a row of lookup_usage. The entry of a Test has no run.
type lookupRow struct {
	Run                 bool
	Instance            string
	ProjectID, Number   int64
	Path, Source, Entry string
	EntryTeam, Owner    int64
	Provider, Model     string
	In, Out             int64
	Missing             bool
}

func (e *env) lookupRows() []lookupRow {
	e.t.Helper()
	rows, err := e.db.Query(ctx, `SELECT run_id IS NOT NULL, instance, project_id, mr_iid, project_path, source, entry_id,
		COALESCE(team_id, 0), COALESCE(owner_team_id, 0), provider, model, tokens_in, tokens_out, missing FROM lookup_usage ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []lookupRow
	for rows.Next() {
		var r lookupRow
		if err := rows.Scan(&r.Run, &r.Instance, &r.ProjectID, &r.Number, &r.Path, &r.Source, &r.Entry, &r.EntryTeam, &r.Owner,
			&r.Provider, &r.Model, &r.In, &r.Out, &r.Missing); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// sourceTest is a Test of the source form for team, or with 0 for a global
// source.
func (te *teamsEnv) sourceTest(c *http.Cookie, team int64, address string, edit func(map[string]any)) *httptest.ResponseRecorder {
	te.t.Helper()
	target := knowledgeURL
	if team != 0 {
		target = teamURL(team, "/knowledge")
	}
	return te.sendJSON(c, "POST", target+"/test", testBody(address, testText, edit))
}

// paymentsTest is a Test on main/acme/payments.
func (te *teamsEnv) paymentsTest(c *http.Cookie) *httptest.ResponseRecorder {
	te.t.Helper()
	return te.sendJSON(c, "POST", repoKnowledgeURL("acme/payments")+"/test", RepoKnowledgeTestInput{Text: testText})
}

// newTestEnv is a teamsEnv whose repository main/acme/payments is private and
// stored, with the source Docs of Payments at the returned server.
func newTestEnv(t *testing.T, mutate func(*config.Config)) (te *teamsEnv, docs *mcptest.Server, address string) {
	t.Helper()
	te = newTeamsEnvWith(t, mutate)
	te.visibility(forge.VisPrivate, nil)
	te.storeProjects("acme/payments")
	docs = docsServer()
	address = docs.Start(t)
	te.storeSource(te.payments, "Docs", address)
	return te, docs, address
}

// Which entry a Test uses: a repository the first of its chain in effect, a
// team's source the team's first, or else the first global one, which a global
// source uses too.
func TestKnowledgeTestEntry(t *testing.T) {
	t.Parallel()
	te, docs, address := newTestEnv(t, nil)
	refused := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		wantRefused(t, rec, what+" with no entry", http.StatusConflict, noTestEntry)
	}
	refused("a repository", te.paymentsTest(te.maintainer))
	refused("a team's source", te.sourceTest(te.maintainer, te.payments, address, nil))
	refused("a global source", te.sourceTest(te.admin, 0, address, nil))
	if n := called(docs); n != 0 || len(te.lookupRows()) != 0 || len(auditDetails(te.env, "knowledge_tested")) != 0 {
		t.Errorf("the refused Tests called %d tools, or left a row or an audit entry", n)
	}

	model := (&lookupModel{}).start(t)
	uses := func(what string, rec *httptest.ResponseRecorder, entry string) {
		t.Helper()
		wantView(t, what, decode[KnowledgeTestView](t, rec, what, http.StatusOK), readView(entry))
	}
	te.modelAt(0, "global-one", model.url) // the first is the default
	other := te.modelAt(0, "global-two", model.url)
	own := te.modelAt(te.payments, "own", model.url)
	uses("a repository on the global chain", te.paymentsTest(te.maintainer), "global-one")
	uses("a source of a team with no chain", te.sourceTest(te.maintainer, te.payments, address, nil), "global-one")
	uses("a global source", te.sourceTest(te.admin, 0, address, nil), "global-one")

	te.chainFor(te.payments, own, other)
	uses("a repository on its team's chain", te.paymentsTest(te.maintainer), "own")
	uses("a source of a team with a chain", te.sourceTest(te.maintainer, te.payments, address, nil), "own")
	uses("a source of another team", te.sourceTest(te.otherMaintainer, te.widgets, address, nil), "global-one")
	uses("a global source beside a team's chain", te.sourceTest(te.admin, 0, address, nil), "global-one")

	te.chainFor(0, other)
	uses("a repository on its own chain", te.paymentsTest(te.maintainer), "global-two")
	uses("a source beside a repository's chain", te.sourceTest(te.maintainer, te.payments, address, nil), "own")
}

// A Test needs the model, so a limit that is reached refuses it, for an admin
// too, before anything goes to the model.
func TestKnowledgeTestOverLimit(t *testing.T) {
	t.Parallel()
	te, docs, address := newTestEnv(t, func(c *config.Config) {
		c.GitLab[0].MonthlyTokenQuota = ptr(int64(1000))
		c.Repositories[1].MonthlyTokenQuota = ptr(int64(2000)) // acme/payments
	})
	model := (&lookupModel{}).start(t)
	global, own := te.modelAt(0, "global", model.url), te.modelAt(te.payments, "own", model.url)
	use := func(ref store.EntryRef, entryTeam int64, project string, tokens int64) {
		t.Helper()
		u := store.LookupUsage{Entry: ref, Provider: "openai", Model: "m", EntryTeam: entryTeam, Team: entryTeam, At: te.clock.now(),
			Usage: toolcall.Usage{In: tokens}}
		if project != "" {
			u.MR, u.ProjectPath = store.MRKey{Instance: "main", ProjectID: testID(project)}, project
		}
		if err := te.st.AddLookupUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	limit := func(ref store.EntryRef, team int64) {
		t.Helper()
		if err := te.st.SetModelLimit(ctx, store.ModelLimit{Ref: ref, TeamID: team, MonthlyTokens: 10, UpdatedAt: te.clock.now(), UpdatedBy: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, rec *httptest.ResponseRecorder, why string) {
		t.Helper()
		wantRefused(t, rec, what, http.StatusConflict, overLimit+why)
	}

	limit(global, 0)
	use(global, 0, "", 10)
	refused("a repository at the model limit", te.paymentsTest(te.maintainer), "model limit used up")
	refused("a team's source at the model limit", te.sourceTest(te.maintainer, te.payments, address, nil), "model limit used up")
	refused("a global source at the model limit", te.sourceTest(te.admin, 0, address, nil), "model limit used up")

	te.chainFor(te.payments, own)
	limit(own, te.payments)
	use(own, te.payments, "", 10)
	refused("a repository at the team limit", te.paymentsTest(te.maintainer), "team limit used up")
	refused("a repository at the team limit, admin", te.paymentsTest(te.admin), "team limit used up")
	refused("a team's source at the team limit", te.sourceTest(te.maintainer, te.payments, address, nil), "team limit used up")

	te.chainFor(te.payments, own, te.modelAt(te.payments, "free", model.url)) // a review would go on to the second
	refused("a repository with a free second entry", te.paymentsTest(te.maintainer), "team limit used up")
	refused("a team's source with a free second entry", te.sourceTest(te.maintainer, te.payments, address, nil), "team limit used up")

	// The quota of the instance stops global entries, and that of the repository
	// every entry. A source has neither.
	other := te.modelAt(0, "other", model.url)
	te.chainFor(0, other)
	use(other, 0, "acme/widgets", 1000)
	refused("a repository at the instance's quota", te.paymentsTest(te.maintainer), "instance quota used up")
	use(own, te.payments, "acme/payments", 2000)
	refused("a repository at its own quota", te.paymentsTest(te.maintainer), "repository quota used up")

	if n := model.requests() + called(docs); n != 0 {
		t.Errorf("the refused Tests sent %d requests", n)
	}
	if rows, audits := te.lookupRows(), auditDetails(te.env, "knowledge_tested"); len(rows) != 4 || len(audits) != 0 {
		t.Errorf("the refused Tests left %d rows more, and the audit entries %q", len(rows)-4, audits)
	}

	if _, _, err := te.st.ClearModelLimit(ctx, global, 0); err != nil {
		t.Fatal(err)
	}
	decode[KnowledgeTestView](t, te.sourceTest(te.admin, 0, address, nil), "a source when the instance's quota is used up", http.StatusOK)
}

// The tokens of a Test are stored once, on the entry it used and for whom it
// was made. A browser that goes away changes nothing.
func TestKnowledgeTestCounts(t *testing.T) {
	t.Parallel()
	te, _, address := newTestEnv(t, nil)
	model := (&lookupModel{}).start(t)
	global, own := te.modelAt(0, "global", model.url), te.modelAt(te.payments, "own", model.url)
	te.chainFor(te.payments, own)

	row := lookupRow{Source: "team", Entry: own.ID, EntryTeam: te.payments, Owner: te.payments, Provider: "openai", Model: "gpt-own", In: 200, Out: 20}
	repo := row
	repo.Instance, repo.ProjectID, repo.Path = "main", testID("acme/payments"), "acme/payments"
	admins := lookupRow{Source: "global", Entry: global.ID, Provider: "openai", Model: "gpt-global", In: 200, Out: 20}

	decode[KnowledgeTestView](t, te.paymentsTest(te.maintainer), "a repository", http.StatusOK)
	decode[KnowledgeTestView](t, te.sourceTest(te.maintainer, te.payments, address, nil), "a team's source", http.StatusOK)
	decode[KnowledgeTestView](t, te.sourceTest(te.admin, 0, address, nil), "a global source", http.StatusOK)
	want := []lookupRow{repo, row, admins}
	if got := te.lookupRows(); !slices.Equal(got, want) {
		t.Fatalf("rows = %+v\nwant %+v", got, want)
	}

	// The browser goes away while the model works on its first answer: the model
	// got the request, so its tokens are not known.
	gone, leave := context.WithCancel(ctx)
	defer leave()
	model.before = func(_ int, r *http.Request) {
		leave()
		<-r.Context().Done() // the Test ends the request
	}
	data, err := json.Marshal(RepoKnowledgeTestInput{Text: testText})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", repoKnowledgeURL("acme/payments")+"/test", strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(CSRFHeader, te.meCSRF(te.maintainer))
	r.AddCookie(te.maintainer)
	te.h.ServeHTTP(httptest.NewRecorder(), r.WithContext(gone))
	repo.In, repo.Out, repo.Missing = 0, 0, true
	if got := te.lookupRows(); !slices.Equal(got, append(want, repo)) {
		t.Errorf("after a browser that went away: rows = %+v\nwant one more, %+v", got, repo)
	}
	if got := auditDetails(te.env, "knowledge_tested"); len(got) != 4 || got[3] != "no call" {
		t.Errorf("knowledge_tested = %q, want an entry for each Test", got)
	}
	// And pergent.sh stops while the model works.
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	te.d.stopping = stopping
	model.before = func(_ int, r *http.Request) {
		stop()
		<-r.Context().Done()
	}
	wantRefused(t, te.paymentsTest(te.maintainer), "a Test that is stopped", http.StatusServiceUnavailable, "pergent.sh is restarting: run the test again in a minute")
	if got := te.lookupRows(); !slices.Equal(got, append(want, repo, repo)) {
		t.Errorf("after a stop: rows = %+v\nwant one more, %+v", got, repo)
	}
	// The tokens are stored before the next Test may start.
	release, ok := te.d.startModelTest(te.accountID("maintainer@example.com"))
	if !ok {
		t.Fatal("the Test is still marked as running")
	}
	release()
}

// A repository's Test takes longer than the server gives to an answer, and its
// answer arrives. A route beside it keeps the time of the server.
func TestKnowledgeTestLongAnswer(t *testing.T) {
	t.Parallel()
	te, _, _ := newTestEnv(t, nil)
	const limit = time.Second
	slow := func(int, *http.Request) {
		over, cancel := context.WithTimeout(ctx, limit+200*time.Millisecond)
		defer cancel()
		<-over.Done()
	}
	model := (&lookupModel{before: func(n int, r *http.Request) {
		if n == 0 {
			slow(n, r)
		}
	}}).start(t)
	te.chainFor(te.payments, te.modelAt(te.payments, "own", model.url))
	other := (&lookupModel{before: slow}).start(t)
	beside := te.modelAt(0, "beside", other.url)

	srv := httptest.NewUnstartedServer(te.h)
	srv.Config.WriteTimeout, srv.Config.ReadTimeout = limit, limit
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.Start()
	t.Cleanup(srv.Close)
	post := func(c *http.Cookie, token, path string, body any) (int, []byte, error) {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r, err := http.NewRequest("POST", srv.URL+path, strings.NewReader(string(data)))
		if err != nil {
			return 0, nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(CSRFHeader, token)
		r.AddCookie(c)
		res, err := srv.Client().Do(r)
		if err != nil {
			return 0, nil, err
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		return res.StatusCode, got, err
	}

	// Both at the same time, each by another person.
	token := te.meCSRF(te.admin)
	answered := make(chan bool, 1)
	go func() {
		_, body, err := post(te.admin, token, savedTestURL(beside.ID), nil)
		answered <- err == nil && len(body) > 0
	}()
	code, body, err := post(te.maintainer, te.meCSRF(te.maintainer), repoKnowledgeURL("acme/payments")+"/test", RepoKnowledgeTestInput{Text: testText})
	if err != nil || code != http.StatusOK {
		t.Fatalf("the Test = %d %s, %v", code, body, err)
	}
	var got KnowledgeTestView
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	wantView(t, "the Test", got, readView("own"))
	if <-answered {
		t.Error("the model Test beside it got its answer after the time of the server")
	}
}

// A team can type any address for its entry. A maintainer reads one text for
// whatever is there, and an admin the exact one.
func TestKnowledgeTestHides(t *testing.T) {
	t.Parallel()
	te, _, address := newTestEnv(t, nil)
	model := (&lookupModel{status: http.StatusUnauthorized}).start(t)
	te.chainFor(te.payments, te.modelAt(te.payments, "own", model.url))
	for who, tc := range map[string]struct {
		c      *http.Cookie
		note   string
		tokens *UsageTokensView
	}{
		"a maintainer": {te.maintainer, noAnswer, nil},
		"an admin":     {te.admin, refusedKey, &UsageTokensView{}},
	} {
		want := noteView(tc.note)
		want.Entry, want.Tokens = "own", tc.tokens
		for what, rec := range map[string]*httptest.ResponseRecorder{
			"a repository":    te.paymentsTest(tc.c),
			"a team's source": te.sourceTest(tc.c, te.payments, address, nil),
		} {
			wantView(t, what+" as "+who, decode[KnowledgeTestView](t, rec, what, http.StatusOK), want)
		}
	}
	if n := model.requests(); n != 4 {
		t.Errorf("the model got %d requests, want 4", n)
	}
	te.wantNoSecret(teamKeyOne, docsSecret, providerWords, "TEXT-MARKER-64")
}

// The audit entry has the source or the repository, the tools and the results.
func TestKnowledgeTestAudit(t *testing.T) {
	t.Parallel()
	te, _, address := newTestEnv(t, nil)
	model := (&lookupModel{}).start(t)
	te.modelAt(0, "global", model.url)

	decode[KnowledgeTestView](t, te.paymentsTest(te.maintainer), "a repository", http.StatusOK)
	decode[KnowledgeTestView](t, te.sourceTest(te.maintainer, te.payments, address, nil), "a team's source", http.StatusOK)
	decode[KnowledgeTestView](t, te.sourceTest(te.admin, 0, address, nil), "a global source", http.StatusOK)
	model.arguments = `{"id":"ARGUMENT-MARKER-67"}`
	decode[KnowledgeTestView](t, te.sourceTest(te.admin, 0, address, nil), "a call that fails", http.StatusOK)

	want := []string{
		"Payments: Docs tool=getPage result=read",
		"Payments: Docs tool=getPage result=read",
		"Docs tool=getPage result=read",
		"Docs tool=getPage result=failed",
	}
	if got := auditDetails(te.env, "knowledge_tested"); !slices.Equal(got, want) {
		t.Errorf("knowledge_tested = %q\nwant %q", got, want)
	}
	entries := te.auditOf("knowledge_tested") // the newest first
	for i, entry := range entries {
		instance, project := "", ""
		if i == len(entries)-1 {
			instance, project = "main", "acme/payments"
		}
		if entry.Instance != instance || entry.Project != project {
			t.Errorf("%q is on %q/%q, want %q/%q", entry.Detail, entry.Instance, entry.Project, instance, project)
		}
	}
	for _, entry := range te.auditEntries() {
		for _, marker := range []string{"TEXT-MARKER-64", docName, "ARGUMENT-MARKER-67", "DOC-MARKER-31"} {
			if strings.Contains(entry.Detail, marker) {
				t.Errorf("an audit entry holds %s: %q", marker, entry.Detail)
			}
		}
	}
	for _, marker := range []string{"TEXT-MARKER-64", docName, "ARGUMENT-MARKER-67", "DOC-MARKER-31", teamKeyOne, docsSecret} {
		if strings.Contains(te.logs.String(), marker) {
			t.Errorf("a log line holds %s", marker)
		}
	}
}

// The form is tested as it is now, not as it is stored, and only after the
// checks of the server that a Save makes.
func TestKnowledgeTestFormTools(t *testing.T) {
	t.Parallel()
	te, _, _ := newTestEnv(t, nil)
	s := docsServer()
	s.Tools[1].Text = func(map[string]any) (string, bool) { return "the space", false }
	address := s.Start(t)
	model := (&lookupModel{}).start(t)
	te.modelAt(0, "global", model.url)
	base := teamURL(te.payments, "/knowledge")
	source := te.addSource(te.maintainer, base, sourceBody(address, func(m map[string]any) { m["name"] = "Pages" }))
	stored := te.storedSource(source.ID)

	model.arguments = `{"key":"A"}` // an input of getSpace, not of getPage
	got := decode[KnowledgeTestView](t, te.sourceTest(te.maintainer, te.payments, address, without(func(m map[string]any) {
		m["id"], m["name"], m["tools"] = source.ID, "New name", []any{spaceTool()}
	})), "another tool", http.StatusOK)
	want := readView("global")
	want.Calls[0].Source, want.Calls[0].Tool, want.Calls[0].Arguments, want.Calls[0].Chars = "New name", "getSpace", `{"key":"A"}`, len("the space")
	want.Docs[0] = KnowledgeTestDocView{Name: docName, Source: "New name", Tool: "getSpace", Text: "the space"}
	wantView(t, "another tool", got, want)
	if after := te.storedSource(source.ID); after.Name != "Pages" || !sameTools(after.Tools, stored.Tools) || !after.UpdatedAt.Equal(stored.UpdatedAt) {
		t.Errorf("a Test stored %+v", after)
	}

	requests, calls, rows := model.requests(), called(s), len(te.lookupRows())
	open := docsServer()
	open.Token = ""
	wantRefused(t, te.sourceTest(te.maintainer, te.payments, open.Start(t), nil), "an open server", http.StatusBadRequest,
		"this server answers without a token; make it require one")
	wantRefused(t, te.sourceTest(te.maintainer, te.payments, address, func(m map[string]any) { m["tools"] = []any{map[string]any{"name": "getSpace"}} }),
		"no tick", http.StatusBadRequest, `tool "getSpace": `+readOnlyCheck)
	te.exec(`UPDATE knowledge_sources SET header_sealed = $2 WHERE id = $1`, source.ID, []byte("sealed with another key"))
	wantRefused(t, te.sourceTest(te.maintainer, te.payments, address, without(func(m map[string]any) { m["id"] = source.ID })),
		"a value that can't be opened", http.StatusBadRequest, "type the header value again")
	if model.requests() != requests || called(s) != calls || called(open) != 0 || len(te.lookupRows()) != rows {
		t.Error("a refused form reached the model or a tool")
	}
}

// A repository's Test uses the sources and the switches that a review would. It
// needs no new Job image.
func TestRepoKnowledgeTest(t *testing.T) {
	t.Parallel()
	te := newTeamsEnvWith(t, func(c *config.Config) { c.Jobs.Image = oldImage })
	te.visibility(forge.VisPrivate, nil)
	te.storeProjects("acme/payments")
	model := (&lookupModel{}).start(t)
	te.modelAt(0, "global", model.url)
	s, foreign := docsServer(), docsServer()
	docs := te.storeSource(te.payments, "Docs", s.Start(t))
	te.storeSource(te.widgets, "Widgets docs", foreign.Start(t))
	base := repoKnowledgeURL("acme/payments")
	turn := func(source, tool string, on bool) {
		t.Helper()
		decode[RepoKnowledgeView](t, te.turn(te.maintainer, base, source, tool, on), "a switch", http.StatusOK)
	}

	wantView(t, "an old image", te.repoTest(te.maintainer, base), readView("global"))
	if strings.Contains(model.body(t, 0), "Widgets docs") || asked(foreign) != 0 {
		t.Error("the source of another team is used")
	}

	requests := model.requests()
	turn(docs, "getPage", false)
	wantView(t, "the tool off", te.repoTest(te.maintainer, base), noteView(noToolNote))
	turn(docs, "getPage", true)
	turn(docs, "", false)
	wantView(t, "the source off", te.repoTest(te.maintainer, base), noteView(noToolNote))
	if n := model.requests(); n != requests {
		t.Errorf("the model got %d requests for what is off", n-requests)
	}

	// Beside a source that is off, the model gets only the tools of the other.
	down := te.storeSource(te.payments, "Down", closedAddress)
	for who, tc := range map[string]struct {
		c      *http.Cookie
		reason string // its start
	}{"a maintainer": {te.maintainer, noServerAnswer}, "an admin": {te.admin, "cannot reach the server: "}} {
		calls := called(s)
		got := te.repoTest(tc.c, base)
		if len(got.Calls) != 1 || got.Calls[0].Source != "Down" || got.Calls[0].Result != "failed" || !strings.HasPrefix(got.Calls[0].Reason, tc.reason) ||
			(who == "a maintainer" && got.Calls[0].Reason != tc.reason) || len(got.Docs) != 0 {
			t.Errorf("no server, %s = %+v, want the reason %q", who, got, tc.reason)
		}
		if called(s) != calls {
			t.Errorf("%s: a tool of the source that is off was called", who)
		}
	}
	te.exec(`UPDATE knowledge_sources SET header_sealed = $2 WHERE id = $1`, down, []byte("sealed with another key"))
	if got := te.repoTest(te.maintainer, base); len(got.Calls) != 1 || got.Calls[0].Reason != "type the header value again" {
		t.Errorf("a value that can't be opened = %+v", got)
	}

	for name, body := range map[string]map[string]any{
		"an unknown field": {"text": testText, "url": closedAddress},
		"an old page":      {"link": "https://docs.example.com/d/42"},
	} {
		wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", body), name, http.StatusBadRequest, `the body must be {"text": ...}`)
	}

	// Its tokens could not count toward the quota of the repository.
	te.exec(`DELETE FROM projects WHERE instance = 'main' AND path = 'acme/payments'`)
	requests = model.requests()
	wantRefused(t, te.paymentsTest(te.admin), "a repository that is not stored", http.StatusConflict,
		"this repository is not set up yet: switch it on, or try again in a minute")
	if n := model.requests(); n != requests {
		t.Error("the model was asked for a repository that is not stored")
	}
}
