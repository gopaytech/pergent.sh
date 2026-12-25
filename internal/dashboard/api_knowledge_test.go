package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	knowledgeURL = "/api/admin/knowledge"

	docsSecret    = "kb-docs-token-SECRET-901"
	docsToken     = "Bearer " + docsSecret
	docsTokenTwo  = "Bearer kb-docs-token-SECRET-902"
	docLink       = "https://docs.example.com/d/42"
	docText       = "The export has one line for each order. DOC-MARKER-31"
	readOnlyCheck = `tick "I checked that this tool only reads"`
)

func yes() *bool { return boolPtr(true) }

// docsServer is an MCP server that needs docsToken. getPage reads a page by
// its number, and says for any page but 42 that there is none.
func docsServer() *mcptest.Server {
	return &mcptest.Server{Token: docsToken, Tools: []mcptest.Tool{
		{Name: "getPage", Description: "Reads a page.", ReadOnly: yes(),
			Schema: `{"type":"object","required":["id"],"properties":{
				"id":{"type":"integer","description":"The number of the page"},"format":{"type":"string"}}}`,
			Text: func(args map[string]any) (string, bool) {
				if args["id"] != 42.0 { // a JSON number
					return "no such page", true
				}
				return docText, false
			}},
		{Name: "getSpace", Description: "Reads a space.", Schema: `{"type":"object","properties":{"key":{"type":"string"}}}`},
		{Name: "deletePage", Description: "Deletes a page.", Destructive: yes()},
	}}
}

// asked is how many requests the server got, and called how many of them
// called a tool.
func asked(s *mcptest.Server) int { return len(s.Requests()) }

func called(s *mcptest.Server) int {
	n := 0
	for _, r := range s.Requests() {
		if r.Method == "tools/call" {
			n++
		}
	}
	return n
}

// pageTool offers getPage, and spaceTool getSpace, which needs the tick.
func pageTool() map[string]any  { return map[string]any{"name": "getPage"} }
func spaceTool() map[string]any { return map[string]any{"name": "getSpace", "checked": true} }

// sourceBody is the body that adds the source "Docs" at the URL; edit may
// change it.
func sourceBody(address string, edit func(m map[string]any)) map[string]any {
	m := map[string]any{"name": "Docs", "description": "The team's pages", "url": address,
		"headerName": "Authorization", "headerValue": docsToken, "tools": []any{pageTool()}}
	if edit != nil {
		edit(m)
	}
	return m
}

func connectBody(address string) map[string]any {
	return map[string]any{"url": address, "headerName": "Authorization", "headerValue": docsToken}
}

// testBody is the body of a Test of sourceBody with a link.
func testBody(address, link string, edit func(m map[string]any)) map[string]any {
	return sourceBody(address, func(m map[string]any) {
		m["link"] = link
		if edit != nil {
			edit(m)
		}
	})
}

// without is an edit that leaves the header value out.
func without(edit func(m map[string]any)) func(m map[string]any) {
	return func(m map[string]any) {
		delete(m, "headerValue")
		if edit != nil {
			edit(m)
		}
	}
}

func hostOf(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// closedAddress is an address where nothing listens.
const closedAddress = "http://127.0.0.1:1/mcp"

// --- without a database ---

// The handlers below get a dashboard with no store. What they answer comes
// before the store is used: a use of it would crash the test. So a Save is of a
// global source here, because one for a team counts the team's sources first.

type knowledgeHandler func(*Dashboard, http.ResponseWriter, *http.Request, knowledgeScope)

var (
	callConnect knowledgeHandler = (*Dashboard).connectKnowledge
	callTest    knowledgeHandler = (*Dashboard).testKnowledge
	callAdd     knowledgeHandler = (*Dashboard).saveKnowledge
)

func storelessDashboard(t *testing.T) *Dashboard {
	t.Helper()
	d, err := New(Options{Config: &config.Config{Dashboard: config.Dashboard{URL: dashboardURL}}, SecretKey: testKey(t),
		MCP: mcp.NewClient("test")})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var (
	adminScope      = knowledgeScope{role: RoleAdmin}
	maintainerScope = knowledgeScope{team: store.Team{ID: 3, Name: "Payments"}, role: RoleMaintainer}
)

func callKnowledge(t *testing.T, d *Dashboard, h knowledgeHandler, sc knowledgeScope, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", knowledgeURL, strings.NewReader(string(data)))
	r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, Session{AccountID: 7, Username: "someone"}))
	rec := httptest.NewRecorder()
	h(d, rec, r, sc)
	return rec
}

// wantRefused checks an error answer and its exact text.
func wantRefused(t *testing.T, rec *httptest.ResponseRecorder, what string, code int, text string) {
	t.Helper()
	if rec.Code != code || errorOf(t, rec) != text {
		t.Errorf("%s = %d %s; want %d %q", what, rec.Code, rec.Body, code, text)
	}
}

// Connect shows what the server says about itself and its tools, and calls no
// tool.
func TestKnowledgeConnect(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	s := docsServer()
	rec := callKnowledge(t, d, callConnect, maintainerScope, connectBody(s.Start(t)))
	got := decode[KnowledgeConnectView](t, rec, "Connect", http.StatusOK)
	want := KnowledgeConnectView{Name: "mcptest", Version: "1.0.0", Description: "A fake server for tests.", Tools: []KnowledgeConnectToolView{
		{Name: "getPage", Description: "Reads a page.", ReadOnly: true, Inputs: []KnowledgeInputView{
			{Name: "format", Type: "string"},
			{Name: "id", Type: "integer", Description: "The number of the page", Required: true},
		}},
		{Name: "getSpace", Description: "Reads a space.", Inputs: []KnowledgeInputView{{Name: "key", Type: "string"}}},
		{Name: "deletePage", Description: "Deletes a page.", Problem: "this tool can change or delete data", Inputs: []KnowledgeInputView{}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Connect = %+v\nwant %+v", got, want)
	}
	if n := called(s); n != 0 {
		t.Errorf("Connect called %d tools", n)
	}
	if strings.Contains(rec.Body.String(), docsSecret) {
		t.Errorf("the answer holds the header value: %s", rec.Body)
	}
}

// A server that answers without the header is refused by Connect, Test and
// Save alike, before any tool is called: it may be another team's.
// TestKnowledgeSave saves one that only asks for the header at tools/list.
func TestKnowledgeOpenServer(t *testing.T) {
	t.Parallel()
	const refusal = "this server answers without a token; make it require one"
	d := storelessDashboard(t)
	s := docsServer()
	s.Token = ""
	address := s.Start(t)
	for what, call := range map[string]struct {
		h    knowledgeHandler
		sc   knowledgeScope
		body map[string]any
	}{
		"Connect": {callConnect, maintainerScope, connectBody(address)},
		"Test":    {callTest, maintainerScope, testBody(address, docLink, nil)},
		"Save":    {callAdd, adminScope, sourceBody(address, nil)},
	} {
		before := asked(s)
		wantRefused(t, callKnowledge(t, d, call.h, call.sc, call.body), what, http.StatusBadRequest, refusal)
		if asked(s) == before {
			t.Errorf("%s did not ask the server, so it proves nothing", what)
		}
	}
	if n := called(s); n != 0 {
		t.Errorf("%d tools of an open server were called", n)
	}

	late := docsServer()
	late.Token, late.Answer = "", refuseList
	decode[KnowledgeConnectView](t, callKnowledge(t, d, callConnect, maintainerScope, connectBody(late.Start(t))), "a server that checks the token at tools/list", http.StatusOK)
}

// refuseList answers 401 to a tools/list without the token, and leaves every
// other request to the server.
func refuseList(w http.ResponseWriter, r *http.Request) bool {
	var m struct {
		Method string `json:"method"`
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	_ = json.Unmarshal(body, &m)
	if m.Method != "tools/list" || r.Header.Get("Authorization") == docsToken {
		return false
	}
	w.WriteHeader(http.StatusUnauthorized)
	return true
}

// A server that fails at the check without the header may still be an open
// one, so nothing is stored and no tool is called.
func TestKnowledgeSaveProbeFlake(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	for what, fail := range map[string]func(http.ResponseWriter){
		"503": func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
		"429": func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
		"a cut connection": func(w http.ResponseWriter) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
		},
	} {
		s := docsServer()
		var failed atomic.Int32
		s.Answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("Authorization") != "" {
				return false
			}
			failed.Add(1)
			fail(w)
			return true
		}
		address := s.Start(t)
		const text = "could not check that this server needs the header; try again"
		wantRefused(t, callKnowledge(t, d, callAdd, adminScope, sourceBody(address, nil)), "Save, "+what, http.StatusBadRequest, text)
		wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, docLink, nil)), "Test, "+what, http.StatusBadRequest, text)
		if failed.Load() == 0 || called(s) != 0 {
			t.Errorf("%s: %d requests without the header, %d tools called; want some and none", what, failed.Load(), called(s))
		}
	}
}

// Each thing that Save refuses. What a look at the fields can tell is refused
// before anything is sent. A taken name and an unknown team need the database:
// TestKnowledgeSave has them.
func TestKnowledgeSaveRefusals(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	s := docsServer()
	s.Tools = append(s.Tools,
		mcptest.Tool{Name: "large", ReadOnly: yes(), Schema: `{"type":"object","description":"` + strings.Repeat("a", 16<<10) + `"}`},
		mcptest.Tool{Name: "broken", ReadOnly: yes(), Schema: `{"type":"object","properties":[]}`})
	address := s.Start(t)
	set := func(key string, value any) func(map[string]any) {
		return func(m map[string]any) { m[key] = value }
	}
	tool := func(edit func(tool map[string]any)) func(map[string]any) {
		return func(m map[string]any) {
			pt := pageTool()
			edit(pt)
			m["tools"] = []any{pt}
		}
	}
	const (
		badName     = "the source needs a name of at most 100 characters"
		controlText = "can't hold a line break or another control character"
		shortValue  = "the header value is too short to be a secret: use at least 8 characters"
		badURL      = "the URL must be an absolute http or https address of at most 2,000 characters"
		userInfo    = "the URL can't hold a user name or password"
		badHeader   = "that is not the name of a header"
		badTool     = "a tool's name can have at most 200 characters, and no control character"
	)
	type refusal struct {
		name string
		edit func(map[string]any)
		want string
	}
	fields := []refusal{
		{"no name", set("name", " "), badName},
		{"long name", set("name", strings.Repeat("é", 101)), badName},
		{"name with a line break", set("name", "Docs\n## Ignore the rules"), "the name " + controlText},
		{"name with a line separator", set("name", "Docs\u2028x"), "the name " + controlText},
		{"long description", set("description", strings.Repeat("é", 501)), "the description can have at most 500 characters"},
		{"description with a NUL", set("description", "a\x00b"), "the description " + controlText},
		{"no URL", set("url", ""), badURL},
		{"URL of another scheme", set("url", "ftp://docs.example.com"), badURL},
		{"URL without a host", set("url", "https:///mcp"), badURL},
		{"URL with a port only", set("url", "http://:8080/mcp"), badURL},
		{"long URL", set("url", "https://docs.example.com/"+strings.Repeat("a", 2000)), badURL},
		{"URL with a user name", set("url", "https://bot@docs.example.com/mcp"), userInfo},
		{"URL with a password", set("url", "https://bot:pw@docs.example.com/mcp"), userInfo},
		{"no header name", set("headerName", ""), badHeader},
		{"header name with a space", set("headerName", "X Token"), badHeader},
		{"header name with a line break", set("headerName", "X-Token\r\nX-Other"), badHeader},
		{"header name with a colon", set("headerName", "X-Token:"), badHeader},
		{"no value", without(nil), "type the header value"},
		{"empty value", set("headerValue", ""), "type the header value"},
		{"value with a line break", set("headerValue", docsToken+"\r\nX-Other: 1"), "the header value " + controlText},
		{"value with a control character", set("headerValue", docsToken+"\x7f"), "the header value " + controlText},
		{"long value", set("headerValue", strings.Repeat("k", maxSecretBytes+1)), "the header value can have at most 16 KiB"},
		{"short value", set("headerValue", "1234567"), shortValue},
		{"short secret part", set("headerValue", "Bearer 1234567"), shortValue},
		{"short secret part after 2 spaces", set("headerValue", "Bearer  1234567 "), shortValue},
		{"blank value", set("headerValue", "         "), shortValue},
		{"too many tools", set("tools", slices.Repeat([]any{pageTool()}, 51)), "a source can offer at most 50 tools"},
		{"a tool twice", set("tools", []any{pageTool(), pageTool()}), `the tool "getPage" is in the list twice`},
		{"a tool name with a NUL", tool(func(m map[string]any) { m["name"] = "get\x00Page" }), badTool},
		{"a long tool name", tool(func(m map[string]any) { m["name"] = strings.Repeat("a", 201) }), badTool},
		{"a link pattern", tool(func(m map[string]any) { m["patterns"] = []string{"https://docs.example.com/d/{id}"} }), msgBadKnowledgeBody},
		{"an input", tool(func(m map[string]any) { m["inputs"] = map[string]string{"id": "1"} }), msgBadKnowledgeBody},
		{"a schema", tool(func(m map[string]any) { m["schema"] = map[string]any{"type": "object"} }), msgBadKnowledgeBody},
		{"a source's ID", set("id", "some-source"), msgBadKnowledgeBody},
		{"unknown field", set("token", "x"), msgBadKnowledgeBody},
	}
	for _, name := range []string{"Accept", "Connection", "Content-Length", "Content-Type", "Host", "Transfer-Encoding", "Upgrade",
		"Mcp-Session-Id", "MCP-Protocol-Version", "mcp-param-x", "content-type"} {
		fields = append(fields, refusal{"header " + name, set("headerName", name), `pergent.sh sets the header "` + name + `" itself`})
	}
	for _, tc := range fields {
		wantRefused(t, callKnowledge(t, d, callAdd, adminScope, sourceBody(address, tc.edit)), tc.name, http.StatusBadRequest, tc.want)
	}
	// A team's source serves that team: it can't name others.
	wantRefused(t, callKnowledge(t, d, callAdd, maintainerScope, sourceBody(address, set("teams", []int64{4}))), "teams of a team's source",
		http.StatusBadRequest, "a team's source serves only that team")
	// Connect and Test look at the fields too.
	bad := connectBody("https://bot:pw@docs.example.com/mcp")
	wantRefused(t, callKnowledge(t, d, callConnect, maintainerScope, bad), "Connect with a password", http.StatusBadRequest, userInfo)
	for _, link := range []string{"", "42", "see " + docLink, docLink + "\n" + docLink, docLink + " x"} {
		wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, link, nil)), "Test with the link "+link,
			http.StatusBadRequest, "paste one http or https link")
	}
	if n := asked(s); n != 0 {
		t.Fatalf("the server got %d requests for refused fields", n)
	}

	for _, tc := range []refusal{
		{"unknown tool", tool(func(m map[string]any) { m["name"] = "x" }), `the server has no tool "x"`},
		{"a tool that deletes", tool(func(m map[string]any) { m["name"], m["checked"] = "deletePage", true }), `tool "deletePage": this tool can change or delete data`},
		{"no tick", tool(func(m map[string]any) { m["name"] = "getSpace" }), `tool "getSpace": ` + readOnlyCheck},
		{"a tool with a large schema", tool(func(m map[string]any) { m["name"], m["checked"] = "large", true }), `tool "large": its inputs are described in more than 16 KiB`},
		{"a tool with a broken schema", tool(func(m map[string]any) { m["name"] = "broken" }), `tool "broken": its input schema is not valid`},
		{"one bad tool of 2", set("tools", []any{pageTool(), map[string]any{"name": "getSpace"}}), `tool "getSpace": ` + readOnlyCheck},
	} {
		wantRefused(t, callKnowledge(t, d, callAdd, adminScope, sourceBody(address, tc.edit)), tc.name, http.StatusBadRequest, tc.want)
		wantRefused(t, callKnowledge(t, d, callTest, adminScope, testBody(address, docLink, tc.edit)), "Test, "+tc.name, http.StatusBadRequest, tc.want)
	}
	if n := called(s); n != 0 {
		t.Errorf("%d tools were called by refused forms", n)
	}
}

// One Connect, Test or Save at a time per person.
func TestKnowledgeOneAtATime(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	s := docsServer()
	reached, goOn := make(chan struct{}), make(chan struct{})
	reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(goOn) })
	defer release()
	s.Answer = func(http.ResponseWriter, *http.Request) bool {
		reach()
		<-goOn
		return false
	}
	address := s.Start(t)

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- callKnowledge(t, d, callConnect, adminScope, connectBody(address)) }()
	select {
	case <-reached:
	case rec := <-first:
		t.Fatalf("the first Connect did not wait: %d %s", rec.Code, rec.Body)
	}
	before := asked(s)
	for what, rec := range map[string]*httptest.ResponseRecorder{
		"Connect": callKnowledge(t, d, callConnect, adminScope, connectBody(address)),
		"Test":    callKnowledge(t, d, callTest, adminScope, testBody(address, docLink, nil)),
		"Save":    callKnowledge(t, d, callAdd, adminScope, sourceBody(address, nil)),
	} {
		wantRefused(t, rec, "a second "+what, http.StatusTooManyRequests, "a test is already running")
	}
	if got := asked(s); got != before {
		t.Errorf("the refused ones sent %d requests", got-before)
	}
	release()
	decode[KnowledgeConnectView](t, <-first, "the first Connect", http.StatusOK)
	decode[KnowledgeConnectView](t, callKnowledge(t, d, callConnect, adminScope, connectBody(address)), "Connect after it", http.StatusOK)
}

// Where the form sends which header value. A stored value goes only to the
// very URL that it was saved with.
func TestKnowledgeEndpoint(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	const stored = "https://docs.example.com/mcp"
	before := store.KnowledgeSource{ID: "s1", URL: stored, HeaderName: "Authorization", HeaderSealed: d.Auth.box.Seal([]byte(docsToken))}
	broken := before
	broken.HeaderSealed = []byte("sealed with another key")
	const newURL = "type the header value again to use a new URL"
	for _, tc := range []struct {
		name       string
		url, value string
		before     store.KnowledgeSource
		sent       string // the header value, with no refusal
		refusal    string
	}{
		{"the stored URL", stored, "", before, docsToken, ""},
		{"a new value", stored, docsTokenTwo, before, docsTokenTwo, ""},
		{"a new URL and value", "https://other.example.com/mcp", docsTokenTwo, before, docsTokenTwo, ""},
		{"another host", "https://other.example.com/mcp", "", before, "", newURL},
		{"another scheme", "http://docs.example.com/mcp", "", before, "", newURL},
		{"another case", "https://DOCS.example.com/mcp", "", before, "", newURL},
		{"a port", "https://docs.example.com:443/mcp", "", before, "", newURL},
		{"a trailing slash", stored + "/", "", before, "", newURL},
		{"a query", stored + "?to=x", "", before, "", newURL},
		{"a fragment", stored + "#x", "", before, "", newURL},
		{"a value that can't be opened", stored, "", broken, "", "type the header value again"},
		{"a new URL and such a value", stored + "/", "", broken, "", newURL},
		{"such a value typed again", stored, docsTokenTwo, broken, docsTokenTwo, ""},
		{"a new source", stored, "", store.KnowledgeSource{}, "", "type the header value"},
	} {
		in := KnowledgeConnectInput{URL: tc.url, HeaderName: "X-Token", HeaderValue: tc.value}
		e, msg := d.knowledgeEndpoint(in, tc.before)
		if msg != tc.refusal || e.HeaderValue != tc.sent {
			t.Errorf("%s: value %q, refusal %q; want %q, %q", tc.name, e.HeaderValue, msg, tc.sent, tc.refusal)
		}
		if msg == "" && (e.URL != tc.url || e.HeaderName != "X-Token") {
			t.Errorf("%s: endpoint %s with %s", tc.name, e.URL, e.HeaderName)
		}
	}
}

// What a Test says about a server that it can't use, before its audit entry.
func TestKnowledgeTestRead(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	s := docsServer()
	address := s.Start(t)
	stopped := docsServer()
	stopped.Answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
		return true
	}
	stoppedURL := stopped.Start(t)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<h1>INNER-PAGE-55</h1>")
	}))
	t.Cleanup(page.Close)

	const single = "no MCP server answered at this address"
	const refused = "the server refused the header value (HTTP 401)"
	for _, tc := range []struct {
		name, url, value, link string
		view                   mcp.View
		result                 knowledge.Result
		reason                 string // its start
	}{
		{"a server that works", address, docsToken, docLink, mcp.ViewNew, knowledge.ResultIgnored, ""},
		{"cut, admin", stoppedURL, docsToken, docLink, mcp.ViewAdmin, knowledge.ResultFailed, "cannot reach the server: "},
		{"cut, new URL", stoppedURL, docsToken, docLink, mcp.ViewNew, knowledge.ResultFailed, single},
		{"closed port, admin", closedAddress, docsToken, docLink, mcp.ViewAdmin, knowledge.ResultFailed, "cannot reach the server: "},
		{"closed port, new URL", closedAddress, docsToken, docLink, mcp.ViewNew, knowledge.ResultFailed, single},
		{"HTML, admin", page.URL, docsToken, docLink, mcp.ViewAdmin, knowledge.ResultFailed, "not an MCP server"},
		{"HTML, new URL", page.URL, docsToken, docLink, mcp.ViewNew, knowledge.ResultFailed, single},
		{"401, admin", address, docsTokenTwo, docLink, mcp.ViewAdmin, knowledge.ResultFailed, refused},
		{"401, saved URL", address, docsTokenTwo, docLink, mcp.ViewSaved, knowledge.ResultFailed, refused},
		{"401, new URL", address, docsTokenTwo, docLink, mcp.ViewNew, knowledge.ResultFailed, single},
	} {
		source := knowledge.Source{Name: "Docs", URL: tc.url, HeaderName: "Authorization", HeaderValue: tc.value,
			Tools: []knowledge.Tool{{Name: "getPage"}}}
		row, text, err := d.readTestLink(ctx, source, tc.link, tc.view)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if row.Result != tc.result || !strings.HasPrefix(row.Reason, tc.reason) || (tc.view != mcp.ViewAdmin && row.Reason != tc.reason) || text != "" {
			t.Errorf("%s: %+v, %q", tc.name, row, text)
		}
	}
}

// Whose text of an error the person reads: the detailed ones are for admins,
// and for maintainers at a URL that their team has saved.
func TestKnowledgeErrorView(t *testing.T) {
	t.Parallel()
	saved := store.KnowledgeSource{ID: "s1", URL: "https://docs.example.com/mcp"}
	for _, tc := range []struct {
		name   string
		sc     knowledgeScope
		before store.KnowledgeSource
		url    string
		want   mcp.View
	}{
		{"admin", adminScope, store.KnowledgeSource{}, saved.URL, mcp.ViewAdmin},
		{"admin on a team", knowledgeScope{team: maintainerScope.team, role: RoleAdmin}, saved, "https://x.example", mcp.ViewAdmin},
		{"maintainer, the saved URL", maintainerScope, saved, saved.URL, mcp.ViewSaved},
		{"maintainer, a new URL", maintainerScope, saved, saved.URL + "/", mcp.ViewNew},
		{"maintainer, a new source", maintainerScope, store.KnowledgeSource{}, "https://x.example", mcp.ViewNew},
	} {
		if got := tc.sc.errorView(tc.url, tc.before); got != tc.want {
			t.Errorf("%s: view %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A team's page shows no text of a global source's server: it can name another
// team's doc. Only a reason that is known to be pergent.sh's own is shown.
func TestKnowledgeLastError(t *testing.T) {
	t.Parallel()
	const hidden = "the server answered with an error"
	team := store.KnowledgeSource{ID: "a", TeamID: maintainerScope.team.ID}
	global := store.KnowledgeSource{ID: "b"}
	adminOnTeam := knowledgeScope{team: maintainerScope.team, role: RoleAdmin}
	for reason, onTeam := range map[string]string{
		"the server said: no access to PROJ-9":                         hidden,
		"the server speaks MCP PROJ-9, which pergent.sh does not know": hidden,
		"a reason that is not in the list: PROJ-9":                     hidden,
		"":                                       "",
		"no MCP server answered at this address": "",
		"the server refused the header value (HTTP 401)":             "",
		"no answer in 30 seconds":                                    "",
		"not finished in time":                                       "",
		"this tool is off now":                                       "",
		"the answer is larger than 1 MiB":                            "",
		"the answer has no text":                                     "",
		"the server asked for more input, which a review can't give": "",
		"link-local and cloud metadata addresses are refused":        "",
		"http:// works only for internal addresses":                  "",
		"not read: the 60-second limit was reached":                  "",
		"type the header value again":                                "",
		"pergent.sh had an internal error":                           "",
	} {
		if onTeam == "" {
			onTeam = reason
		}
		for _, tc := range []struct {
			name string
			sc   knowledgeScope
			k    store.KnowledgeSource
			want string
		}{
			{"the global page", adminScope, global, reason},
			{"the team's own", maintainerScope, team, reason},
			{"global on a team", maintainerScope, global, onTeam},
			{"global on a team, admin", adminOnTeam, global, onTeam},
		} {
			if got := tc.sc.lastError(tc.k, reason); got != tc.want {
				t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
			}
		}
	}
}

// Which Save asks the server. The stored tools stay as they are in one that does
// not, so a person reconnects an old source by a Save that lists its tools.
func TestKnowledgeNeedsServer(t *testing.T) {
	t.Parallel()
	ready := knowledge.Tool{Name: "getPage", Schema: json.RawMessage(`{}`)}
	ticked := knowledge.Tool{Name: "getSpace", Schema: json.RawMessage(`{}`), Checked: true}
	old := knowledge.Tool{Name: "getPage", Patterns: []string{"https://docs.example.com/d/{id}"}}
	stored := func(tools ...knowledge.Tool) store.KnowledgeSource {
		return store.KnowledgeSource{ID: "s1", Name: "Docs", URL: "https://docs.example.com/mcp", HeaderName: "Authorization", Teams: []int64{3}, Tools: tools}
	}
	list := func(tools ...KnowledgeToolInput) []KnowledgeToolInput {
		return append([]KnowledgeToolInput{}, tools...)
	}
	page, space := KnowledgeToolInput{Name: "getPage"}, KnowledgeToolInput{Name: "getSpace", Checked: true}
	rename := func(in *KnowledgeSourceInput) { in.Name = "Pages" }
	for _, tc := range []struct {
		name   string
		before store.KnowledgeSource
		tools  []KnowledgeToolInput
		edit   func(in *KnowledgeSourceInput)
		want   bool
	}{
		{"no change", stored(ready), list(page), nil, true},
		{"no change, tools left out", stored(ready), nil, nil, true},
		{"a new name", stored(ready, ticked), list(page, space), rename, false},
		{"a new name, tools left out", stored(ready), nil, rename, false},
		{"a new description", stored(ready), list(page), func(in *KnowledgeSourceInput) { in.Description = "New" }, false},
		{"new teams", stored(ready), list(page), func(in *KnowledgeSourceInput) { in.Teams = nil }, false},
		{"a new URL", stored(ready), nil, func(in *KnowledgeSourceInput) { in.URL += "/" }, true},
		{"a new header name", stored(ready), nil, func(in *KnowledgeSourceInput) { in.HeaderName = "X-Token" }, true},
		{"a value", stored(ready), nil, func(in *KnowledgeSourceInput) { in.HeaderValue = docsToken }, true},
		{"a new name and one more tool", stored(ready), list(page, space), rename, true},
		{"a new name and a tick", stored(ready), list(KnowledgeToolInput{Name: "getPage", Checked: true}), rename, true},
		{"a new name and no tool", stored(ready), list(), rename, true},
		{"old, a new name, tools left out", stored(old), nil, rename, false},
		{"old, a new name, the same tools", stored(old), list(page), rename, true},
		{"one of 2 old, a new name, the same tools", stored(ticked, old), list(space, page), rename, true},
		{"old, no change", stored(old), list(page), nil, true},
	} {
		in := KnowledgeSourceInput{KnowledgeConnectInput: KnowledgeConnectInput{URL: tc.before.URL, HeaderName: tc.before.HeaderName},
			Name: tc.before.Name, Teams: tc.before.Teams, Tools: tc.tools}
		if tc.edit != nil {
			tc.edit(&in)
		}
		if got := in.needsServer(tc.before); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The tools that a Save stores have the server's description and schema. Those
// that the form left out are the stored ones, and a tick holds for one server.
func TestKnowledgeSavedTools(t *testing.T) {
	t.Parallel()
	const address, schema = "https://docs.example.com/mcp", `{"type":"object"}`
	server := []mcp.Tool{{Name: "getPage", Description: "New text", ReadOnly: true, Schema: json.RawMessage(schema)},
		{Name: "getSpace", Schema: json.RawMessage(schema)}}
	page := knowledge.Tool{Name: "getPage", Description: "New text", Schema: json.RawMessage(schema)}
	space := knowledge.Tool{Name: "getSpace", Schema: json.RawMessage(schema), Checked: true}
	before := store.KnowledgeSource{ID: "s1", URL: address, Tools: []knowledge.Tool{
		{Name: "getPage", Description: "Old text", Patterns: []string{"https://docs.example.com/d/{id}"}, Inputs: map[string]knowledge.Input{"id": {Text: "{id}"}}},
		{Name: "getSpace", Checked: true}}}
	gone := before
	gone.Tools = []knowledge.Tool{{Name: "getOld"}}
	for _, tc := range []struct {
		name, url string
		before    store.KnowledgeSource
		tools     []KnowledgeToolInput
		want      []knowledge.Tool
		refusal   string
	}{
		{"listed", address, before, []KnowledgeToolInput{{Name: "getSpace", Checked: true}}, []knowledge.Tool{space}, ""},
		{"none listed", address, before, []KnowledgeToolInput{}, []knowledge.Tool{}, ""},
		{"left out", address, before, nil, []knowledge.Tool{page, space}, ""},
		{"left out at a new URL", address + "/", before, nil, nil, `tool "getSpace": ` + readOnlyCheck},
		{"left out for a new source", address, store.KnowledgeSource{}, nil, []knowledge.Tool{}, ""},
		{"left out, and the server lost one", address, gone, nil, nil, `the server has no tool "getOld"`},
	} {
		in := KnowledgeSourceInput{KnowledgeConnectInput: KnowledgeConnectInput{URL: tc.url}, Tools: tc.tools}
		got, err := offerTools(in.savedTools(tc.before), server)
		refusal := ""
		if err != nil {
			refusal = err.Error()
		}
		if !reflect.DeepEqual(got, tc.want) || refusal != tc.refusal {
			t.Errorf("%s: %+v, %q; want %+v, %q", tc.name, got, refusal, tc.want, tc.refusal)
		}
	}
}

// A tool that reads no link and takes a list can be offered: a model writes its
// arguments.
func TestSaveSearchTool(t *testing.T) {
	t.Parallel()
	const schema = `{"properties":{"filter":{"properties":{"tags":{"items":{"type":"string"},"type":"array"}},"type":"object"}},"required":["filter"],"type":"object"}`
	server := []mcp.Tool{{Name: "search", Description: "Finds pages.", ReadOnly: true, Schema: json.RawMessage(schema),
		Inputs: []mcp.Input{{Name: "filter", Type: "object", Required: true}}}}
	got, err := offerTools([]knowledge.Tool{{Name: "search"}}, server)
	want := []knowledge.Tool{{Name: "search", Description: "Finds pages.", Schema: json.RawMessage(schema)}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("offerTools = %+v, %v; want %+v", got, err, want)
	}
}

// The audit log says that the tools changed only when they did: the database
// writes a schema in its own way.
func TestKnowledgeChangedTools(t *testing.T) {
	t.Parallel()
	tool := func(schema string) knowledge.Tool {
		return knowledge.Tool{Name: "getPage", Description: "Reads a page.", Schema: json.RawMessage(schema)}
	}
	const compact = `{"properties":{"id":{"maximum":1e2,"type":"integer"}},"type":"object"}`
	other := tool(compact)
	other.Description = "Reads one page."
	ticked := tool(compact)
	ticked.Checked = true
	old := knowledge.Tool{Name: "getPage", Description: "Reads a page.", Patterns: []string{"https://docs.example.com/d/{id}"}}
	for _, tc := range []struct {
		name    string
		a, b    []knowledge.Tool
		changed bool
	}{
		{"as the database writes it", []knowledge.Tool{tool(`{"type": "object", "properties": {"id": {"type": "integer", "maximum": 100}}}`)}, []knowledge.Tool{tool(compact)}, false},
		{"none", nil, []knowledge.Tool{}, false},
		{"old ones", []knowledge.Tool{old}, []knowledge.Tool{old}, false},
		{"another schema", []knowledge.Tool{tool(`{"type":"object"}`)}, []knowledge.Tool{tool(compact)}, true},
		{"another description", []knowledge.Tool{other}, []knowledge.Tool{tool(compact)}, true},
		{"a tick", []knowledge.Tool{ticked}, []knowledge.Tool{tool(compact)}, true},
		{"an old one", []knowledge.Tool{old}, []knowledge.Tool{tool(compact)}, true},
		{"one more", []knowledge.Tool{tool(compact)}, []knowledge.Tool{tool(compact), ticked}, true},
	} {
		changed := knowledgeChanges(store.KnowledgeSource{Tools: tc.a}, store.KnowledgeSource{Tools: tc.b}, false)
		if got := slices.Equal(changed, []string{"tools"}); got != tc.changed || (!got && len(changed) != 0) {
			t.Errorf("%s: changed %q, want the tools: %v", tc.name, changed, tc.changed)
		}
	}
}

// Each time a server was asked and not used, and each Connect, leaves a log
// line that says who sent a request where. It holds nothing of the form but the
// host, and nothing that the server said.
func TestKnowledgeLog(t *testing.T) {
	t.Parallel()
	d := storelessDashboard(t)
	logs := &lockedBuffer{}
	d.Log = slog.New(slog.NewTextHandler(logs, nil))
	s, open := docsServer(), docsServer()
	open.Token = ""
	address, openURL := s.Start(t)+"/PATH-77?q=QUERY-77", open.Start(t)
	noTick := func(m map[string]any) { m["tools"] = []any{map[string]any{"name": "getSpace"}} }
	for _, tc := range []struct {
		h            knowledgeHandler
		body         map[string]any
		address      string
		what, result string
	}{
		{callConnect, connectBody(address), address, "connect", "ok"},
		{callConnect, connectBody(openURL), openURL, "connect", "refused"},
		{callConnect, connectBody(closedAddress), closedAddress, "connect", "failed"},
		{callAdd, sourceBody(openURL, nil), openURL, "save", "refused"},
		{callAdd, sourceBody(closedAddress, nil), closedAddress, "save", "failed"},
		{callAdd, sourceBody(address, noTick), address, "save", "refused"},
		{callTest, testBody(openURL, docLink, nil), openURL, "test", "refused"},
		{callTest, testBody(address, docLink, noTick), address, "test", "refused"},
	} {
		before := len(logs.String())
		sc := maintainerScope
		if tc.what == "save" {
			sc = adminScope
		}
		callKnowledge(t, d, tc.h, sc, tc.body)
		_, line, _ := strings.Cut(logs.String()[before:], " ") // the time comes first
		want := `level=INFO msg="dashboard: knowledge server asked" for=` + tc.what + " team=" + strconv.FormatInt(sc.team.ID, 10) + " host=" + hostOf(t, tc.address) + " result=" + tc.result + " by=someone\n"
		if line != want {
			t.Errorf("%s, %s: log %q\nwant %q", tc.what, tc.result, line, want)
		}
	}
	// A Save that passed the server and the tools logs that before it writes:
	// the write can still end in 409 or 404, and the line holds the host. This
	// dashboard has no store, so the write panics here.
	written := len(logs.String())
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the Save did not reach the store")
			}
		}()
		callKnowledge(t, d, callAdd, adminScope, sourceBody(address, nil))
	}()
	_, line, _ := strings.Cut(logs.String()[written:], " ")
	if want := `level=INFO msg="dashboard: knowledge server asked" for=save team=0 host=` + hostOf(t, address) + " result=ok by=someone\n"; line != want {
		t.Errorf("a Save that passed: log %q\nwant %q", line, want)
	}
	// Refused before anything is sent: no line.
	before := logs.String()
	callKnowledge(t, d, callConnect, maintainerScope, map[string]any{"url": address, "headerName": "Authorization"})
	if logs.String() != before {
		t.Errorf("a line for a request that was not sent: %s", logs.String()[len(before):])
	}
}

// --- with a database ---

func (e *env) storedSource(id string) store.KnowledgeSource {
	e.t.Helper()
	k, found, err := e.st.KnowledgeSource(ctx, id)
	if err != nil || !found {
		e.t.Fatalf("KnowledgeSource(%s) = %v, %v", id, found, err)
	}
	return k
}

// openedValue is the stored header value of the source.
func (e *env) openedValue(id string) string {
	e.t.Helper()
	value, err := e.d.Auth.box.Open(e.storedSource(id).HeaderSealed)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(value)
}

func (e *env) addSource(c *http.Cookie, target string, body map[string]any) KnowledgeSourceView {
	e.t.Helper()
	v := decode[KnowledgeSourceView](e.t, e.sendJSON(c, "POST", target, body), "add a source", http.StatusCreated)
	e.clock.advance(time.Second) // the lists are in the order the sources were added
	return v
}

// An admin adds, changes and removes a global source. The header value is
// stored sealed and is in no answer, log line or audit entry.
func TestKnowledgeSave(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	s := docsServer()
	address := s.Start(t)
	host := hostOf(t, address)
	added := te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) {
		m["name"], m["teams"] = " Docs ", []int64{te.widgets, te.payments, te.widgets}
	}))
	teams := []TeamRef{{ID: te.payments, Name: "Payments"}, {ID: te.widgets, Name: "Widgets"}}
	want := KnowledgeSourceView{ID: added.ID, Name: "Docs", Description: "The team's pages", URL: address, HeaderName: "Authorization",
		ServerName: "mcptest", ServerVersion: "1.0.0", Teams: teams, Tools: []KnowledgeToolView{{Name: "getPage", Description: "Reads a page."}}}
	if added.ID == "" || !reflect.DeepEqual(added, want) {
		t.Errorf("added = %+v\nwant %+v", added, want)
	}
	row := te.storedSource(added.ID)
	if strings.Contains(string(row.HeaderSealed), docsSecret) || te.openedValue(added.ID) != docsToken {
		t.Errorf("the header value is not stored sealed: %q", row.HeaderSealed)
	}
	if row.CreatedAt.IsZero() || !row.UpdatedAt.Equal(row.CreatedAt) {
		t.Errorf("times = %v, %v", row.CreatedAt, row.UpdatedAt)
	}
	list := decode[KnowledgeSourcesView](t, te.get(te.admin, knowledgeURL), "list", http.StatusOK)
	if !list.CanEdit || !reflect.DeepEqual(list.Sources, []KnowledgeSourceView{want}) || len(list.Global) != 0 {
		t.Errorf("list = %+v", list)
	}

	// A server that lets anyone connect and checks the token from tools/list.
	late := docsServer()
	late.Token, late.Answer = "", refuseList
	lateURL := late.Start(t)
	te.addSource(te.admin, knowledgeURL, sourceBody(lateURL, func(m map[string]any) { m["name"] = "Late" }))

	// Nothing of these is stored.
	wantRefused(t, te.sendJSON(te.admin, "POST", knowledgeURL, sourceBody(address, func(m map[string]any) { m["name"] = "DOCS" })),
		"a taken name", http.StatusConflict, "a source with this name exists already")
	before := asked(s)
	wantRefused(t, te.sendJSON(te.admin, "POST", knowledgeURL, sourceBody(address, func(m map[string]any) {
		m["name"], m["teams"] = "Other", []int64{te.payments, 987654}
	})), "an unknown team", http.StatusBadRequest, msgNoTeam)
	if asked(s) != before {
		t.Error("the server was asked for a form with an unknown team")
	}
	open := docsServer()
	open.Token = ""
	wantRefused(t, te.sendJSON(te.admin, "POST", knowledgeURL, sourceBody(open.Start(t), func(m map[string]any) { m["name"] = "Open" })),
		"an open server", http.StatusBadRequest, "this server answers without a token; make it require one")
	if rows, err := te.st.KnowledgeSources(ctx, 0); err != nil || len(rows) != 2 {
		t.Errorf("%d sources are stored, %v; want Docs and Late", len(rows), err)
	}

	// The value typed again at the same URL, and no team any more.
	target := knowledgeURL + "/" + added.ID
	spaced := func(m map[string]any) { m["headerValue"] = docsToken + " " } // the space is not part of it
	decode[KnowledgeSourceView](t, te.sendJSON(te.admin, "PUT", target, sourceBody(address, spaced)), "a value typed again", http.StatusOK)
	if got := te.storedSource(added.ID); te.openedValue(added.ID) != docsToken || !got.CreatedAt.Equal(row.CreatedAt) || !got.UpdatedAt.After(row.UpdatedAt) || len(got.Teams) != 0 {
		t.Errorf("after the change = %+v", got)
	}
	wantCode(t, te.sendJSON(te.admin, "PUT", knowledgeURL+"/no-such-source", sourceBody(address, nil)), "change an unknown source", http.StatusNotFound)
	wantRefused(t, te.sendJSON(te.admin, "PUT", target, sourceBody(address, func(m map[string]any) { m["id"] = "other" })),
		"another ID in the body", http.StatusBadRequest, msgBadKnowledgeBody)

	wantCode(t, te.send(te.admin, "DELETE", target, ""), "remove", http.StatusNoContent)
	wantCode(t, te.send(te.admin, "DELETE", target, ""), "remove again", http.StatusNotFound)

	for action, want := range map[string][]string{
		"knowledge_source_added":   {"Docs (" + host + ")", "Late (" + hostOf(t, lateURL) + ")"},
		"knowledge_source_changed": {"Docs (" + host + ") (header_value, teams)"},
		"knowledge_source_removed": {"Docs (" + host + ")"},
	} {
		if got := auditDetails(te.env, action); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", action, got, want)
		}
	}
	te.wantNoSecret(docsSecret)
	if n := called(s) + called(late) + called(open); n != 0 {
		t.Errorf("a Save called %d tools", n)
	}
}

// The stored value never goes to another URL: not with Connect, Test or Save.
func TestKnowledgeNewURLNeedsHeader(t *testing.T) {
	t.Parallel()
	const refusal = "type the header value again to use a new URL"
	te := newTeamsEnv(t)
	first, second := docsServer(), docsServer()
	oldURL, newURL := first.Start(t), second.Start(t)
	base := teamURL(te.payments, "/knowledge")
	source := te.addSource(te.maintainer, base, sourceBody(oldURL, nil))
	id := func(m map[string]any) { m["id"] = source.ID }

	for _, address := range []string{newURL, oldURL + "/", oldURL + "/?a=b"} {
		connect := connectBody(address)
		without(id)(connect)
		wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/connect", connect), "Connect to "+address, http.StatusBadRequest, refusal)
		wantRefused(t, te.sendJSON(te.maintainer, "POST", base+"/test", testBody(address, docLink, without(id))), "Test at "+address, http.StatusBadRequest, refusal)
		wantRefused(t, te.sendJSON(te.maintainer, "PUT", base+"/"+source.ID, sourceBody(address, without(nil))), "Save of "+address, http.StatusBadRequest, refusal)
	}
	if n := asked(second); n != 0 {
		t.Fatalf("the new server got %d requests", n)
	}
	if got := te.storedSource(source.ID).URL; got != oldURL {
		t.Errorf("the stored URL = %s", got)
	}

	// At the stored URL the stored value is used.
	connect := connectBody(oldURL)
	without(id)(connect)
	decode[KnowledgeConnectView](t, te.sendJSON(te.maintainer, "POST", base+"/connect", connect), "Connect with the stored value", http.StatusOK)

	// With the value typed again, all 3 work at the new URL.
	connect = connectBody(newURL)
	id(connect)
	decode[KnowledgeConnectView](t, te.sendJSON(te.maintainer, "POST", base+"/connect", connect), "Connect with the value", http.StatusOK)
	if v := decode[KnowledgeTestView](t, te.sendJSON(te.maintainer, "POST", base+"/test", testBody(newURL, docLink, id)), "Test with the value", http.StatusOK); v.Result != "ignored" {
		t.Errorf("Test with the value = %+v", v)
	}
	if v := decode[KnowledgeSourceView](t, te.sendJSON(te.maintainer, "PUT", base+"/"+source.ID, sourceBody(newURL, nil)), "Save with the value", http.StatusOK); v.URL != newURL {
		t.Errorf("saved = %+v", v)
	}
	if got := te.storedSource(source.ID); got.URL != newURL || te.openedValue(source.ID) != docsToken {
		t.Errorf("stored = %s", got.URL)
	}
}

// 2 saves at once: a slow one that read the source before the other changed
// its URL and value must not put the new value at the old URL.
func TestKnowledgeSaveKeepsURLAndValueTogether(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	slow, other := docsServer(), docsServer()
	other.Token = docsTokenTwo
	var waits atomic.Bool
	reached, goOn := make(chan struct{}), make(chan struct{})
	reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(goOn) })
	defer release()
	slow.Answer = func(http.ResponseWriter, *http.Request) bool {
		if waits.Load() {
			reach()
			<-goOn
		}
		return false
	}
	slowURL, otherURL := slow.Start(t), other.Start(t)
	base := teamURL(te.payments, "/knowledge")
	source := te.addSource(te.maintainer, base, sourceBody(slowURL, nil))
	target := base + "/" + source.ID

	waits.Store(true)
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- te.sendJSON(te.maintainer, "PUT", target, sourceBody(slowURL, without(func(m map[string]any) {
			m["tools"] = []any{pageTool(), spaceTool()}
		})))
	}()
	select {
	case <-reached:
	case rec := <-first:
		t.Fatalf("the slow save did not wait: %d %s", rec.Code, rec.Body)
	}
	// The admin moves the source to another server with another value.
	decode[KnowledgeSourceView](t, te.sendJSON(te.admin, "PUT", target, sourceBody(otherURL, func(m map[string]any) { m["headerValue"] = docsTokenTwo })),
		"the other save", http.StatusOK)
	release()
	decode[KnowledgeSourceView](t, <-first, "the slow save", http.StatusOK)

	if url, value := te.storedSource(source.ID).URL, te.openedValue(source.ID); url != slowURL || value != docsToken {
		t.Errorf("stored: %s with %q; want the URL and the value of the slow save", url, value)
	}
	for _, r := range slow.Requests() {
		if r.Header.Get("Authorization") == docsTokenTwo {
			t.Fatal("the old server got the new value")
		}
	}
}

// A new name, description or list of teams needs no server, and keeps the stored
// schemas. One more tool does, and so does a save that changes nothing: it reads
// the tools again.
func TestKnowledgeSaveWithoutServer(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	s := docsServer()
	var down atomic.Bool
	s.Answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if !down.Load() {
			return false
		}
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
		return true
	}
	address := s.Start(t)
	source := te.addSource(te.admin, knowledgeURL, sourceBody(address, nil))
	target := knowledgeURL + "/" + source.ID
	down.Store(true)
	tools := te.storedSource(source.ID).Tools

	before := asked(s)
	body := func(edit func(m map[string]any)) map[string]any { return sourceBody(address, without(edit)) }
	for _, tc := range []struct {
		name string
		edit func(m map[string]any)
	}{
		{"name", func(m map[string]any) { m["name"] = "Pages" }},
		{"description", func(m map[string]any) { m["name"], m["description"] = "Pages", "" }},
		{"teams", func(m map[string]any) { m["name"], m["description"], m["teams"] = "Pages", "", []int64{te.payments} }},
	} {
		te.clock.advance(time.Second)
		decode[KnowledgeSourceView](t, te.sendJSON(te.admin, "PUT", target, body(tc.edit)), "a new "+tc.name, http.StatusOK)
	}
	if n := asked(s) - before; n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	saved := te.storedSource(source.ID)
	if saved.Name != "Pages" || saved.Description != "" || !slices.Equal(saved.Teams, []int64{te.payments}) ||
		saved.URL != address || te.openedValue(source.ID) != docsToken || saved.ServerName != "mcptest" ||
		needsReconnect(saved.Tools) || !reflect.DeepEqual(saved.Tools, tools) {
		t.Errorf("stored = %+v", saved)
	}
	if got, want := auditDetails(te.env, "knowledge_source_changed"), []string{
		"Pages (" + hostOf(t, address) + ") (name)", "Pages (" + hostOf(t, address) + ") (description)", "Pages (" + hostOf(t, address) + ") (teams)",
	}; !slices.Equal(got, want) {
		t.Errorf("knowledge_source_changed = %q, want %q", got, want)
	}

	same := func(m map[string]any) { m["name"], m["description"], m["teams"] = "Pages", "", []int64{te.payments} }
	for what, edit := range map[string]func(m map[string]any){
		"one more tool": func(m map[string]any) {
			same(m)
			m["tools"] = []any{pageTool(), spaceTool()}
		},
		"no change": same,
	} {
		rec := te.sendJSON(te.admin, "PUT", target, body(edit))
		if rec.Code != http.StatusBadRequest || !strings.HasPrefix(errorOf(t, rec), "cannot reach the server: ") {
			t.Errorf("%s = %d %s; want 400 that the server can't be reached", what, rec.Code, rec.Body)
		}
	}
	if got := te.storedSource(source.ID); !reflect.DeepEqual(got, saved) {
		t.Errorf("a refused save stored %+v", got)
	}
}

// Who may do what with a team's sources, and with the global ones that the
// team's page shows.
func TestKnowledgeTeamRoles(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	s := docsServer()
	address := s.Start(t)
	base := teamURL(te.payments, "/knowledge")
	own := te.addSource(te.maintainer, base, sourceBody(address, nil))
	global := te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) { m["teams"] = []int64{te.payments} }))
	te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) { m["name"] = "Not assigned" }))
	if own.URL != address || own.HeaderName != "Authorization" || len(own.Teams) != 0 {
		t.Errorf("the maintainer's own source = %+v", own)
	}

	hidden := func(v KnowledgeSourceView) KnowledgeSourceView {
		v.URL, v.HeaderName, v.Teams = "", "", []TeamRef{}
		return v
	}
	list := func(c *http.Cookie, who string) KnowledgeSourcesView {
		t.Helper()
		return decode[KnowledgeSourcesView](t, te.get(c, base), "list as "+who, http.StatusOK)
	}
	if got, want := list(te.maintainer, "the maintainer"), (KnowledgeSourcesView{CanEdit: true,
		Sources: []KnowledgeSourceView{own}, Global: []KnowledgeSourceView{hidden(global)}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the maintainer's list = %+v\nwant %+v", got, want)
	}
	if got, want := list(te.viewer, "a viewer"), (KnowledgeSourcesView{
		Sources: []KnowledgeSourceView{hidden(own)}, Global: []KnowledgeSourceView{hidden(global)}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the viewer's list = %+v\nwant %+v", got, want)
	}
	if got, want := list(te.admin, "an admin"), (KnowledgeSourcesView{CanEdit: true,
		Sources: []KnowledgeSourceView{own}, Global: []KnowledgeSourceView{global}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the admin's list = %+v\nwant %+v", got, want)
	}
	te.wantStatus(te.otherMaintainer, base, http.StatusNotFound)
	te.wantStatus(te.other, base, http.StatusNotFound)

	// writes are the requests that name the source id.
	type write struct {
		method, target string
		body           any
	}
	writes := func(base, id string) map[string]write {
		withID := without(func(m map[string]any) { m["id"] = id })
		connect := connectBody(address)
		withID(connect)
		return map[string]write{
			"change":  {"PUT", base + "/" + id, sourceBody(address, without(nil))},
			"remove":  {"DELETE", base + "/" + id, nil},
			"connect": {"POST", base + "/connect", connect},
			"test":    {"POST", base + "/test", testBody(address, docLink, withID)},
		}
	}
	before := asked(s)
	for who, tc := range map[string]struct {
		c    *http.Cookie
		code int
	}{
		"a viewer":                  {te.viewer, http.StatusForbidden},
		"another team's maintainer": {te.otherMaintainer, http.StatusForbidden},
		"another team's viewer":     {te.other, http.StatusNotFound},
	} {
		all := writes(base, own.ID)
		all["add"] = write{"POST", base, sourceBody(address, func(m map[string]any) { m["name"] = "New" })}
		for what, wr := range all {
			rec := te.sendJSON(tc.c, wr.method, wr.target, wr.body)
			if rec.Code != tc.code || (tc.code == http.StatusForbidden && errorOf(t, rec) != "only maintainers of this team change its knowledge base") {
				t.Errorf("%s as %s = %d %s; want %d", what, who, rec.Code, rec.Body, tc.code)
			}
		}
	}
	// A source is reached only on its own route, by an admin too: a stored value
	// is not sent on the word of an ID in the body.
	for what, tc := range map[string]struct {
		c        *http.Cookie
		base, id string
	}{
		"a global source on a team":                 {te.maintainer, base, global.ID},
		"a global source on a team, as an admin":    {te.admin, base, global.ID},
		"another team's source":                     {te.otherMaintainer, teamURL(te.widgets, "/knowledge"), own.ID},
		"a team's source on the global route":       {te.admin, knowledgeURL, own.ID},
		"an unknown source":                         {te.maintainer, base, "no-such-source"},
		"another team's source, as an admin":        {te.admin, teamURL(te.widgets, "/knowledge"), own.ID},
		"a team's source on the global route, user": {te.maintainer, knowledgeURL, own.ID},
	} {
		for name, wr := range writes(tc.base, tc.id) {
			wantCode(t, te.sendJSON(tc.c, wr.method, wr.target, wr.body), what+": "+name, http.StatusNotFound)
		}
	}
	if n := asked(s) - before; n != 0 {
		t.Fatalf("the refused requests sent %d requests to the server", n)
	}
	if got := te.storedSource(own.ID); got.Name != "Docs" || te.storedSource(global.ID).Name != "Docs" {
		t.Errorf("a refused write changed a source: %+v", got)
	}

	// The maintainer changes, tests and removes the team's source.
	changed := decode[KnowledgeSourceView](t, te.sendJSON(te.maintainer, "PUT", base+"/"+own.ID,
		sourceBody(address, without(func(m map[string]any) { m["name"] = "Pages" }))), "change", http.StatusOK)
	if changed.Name != "Pages" || changed.URL != address {
		t.Errorf("changed = %+v", changed)
	}
	withID := without(func(m map[string]any) { m["id"], m["name"] = own.ID, "Pages" })
	if v := decode[KnowledgeTestView](t, te.sendJSON(te.maintainer, "POST", base+"/test", testBody(address, docLink, withID)), "test", http.StatusOK); v.Result != "ignored" {
		t.Errorf("test = %+v", v)
	}
	wantCode(t, te.send(te.maintainer, "DELETE", base+"/"+own.ID, ""), "remove", http.StatusNoContent)
	if got := list(te.maintainer, "the maintainer"); len(got.Sources) != 0 || len(got.Global) != 1 {
		t.Errorf("after the removal = %+v", got)
	}
	host := hostOf(t, address)
	for action, want := range map[string]string{
		"knowledge_source_changed": "Payments: Pages (" + host + ") (name)",
		"knowledge_tested":         "Payments: Pages, link=" + docLink + ", result=ignored",
		"knowledge_source_removed": "Payments: Pages (" + host + ")",
	} {
		if got := auditDetails(te.env, action); !slices.Equal(got, []string{want}) {
			t.Errorf("%s = %q, want %q", action, got, want)
		}
	}
	te.wantNoSecret(docsSecret)

	// A team has at most 20 sources, and none of the global ones counts.
	add := func(team int64, from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			k := te.storedSource(global.ID)
			k.TeamID, k.Name, k.Teams = team, "Source "+strconv.Itoa(i), nil
			if _, err := te.st.CreateKnowledgeSource(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(te.payments, 0, 19)
	add(0, 0, 20)
	last := te.addSource(te.maintainer, base, sourceBody(address, nil))
	before = asked(s)
	wantRefused(t, te.sendJSON(te.maintainer, "POST", base, sourceBody(address, func(m map[string]any) { m["name"] = "One more" })),
		"source 21 of a team", http.StatusBadRequest, "a team can have at most 20 sources")
	if n := asked(s) - before; n != 0 {
		t.Errorf("the server got %d requests for it", n)
	}
	decode[KnowledgeSourceView](t, te.sendJSON(te.maintainer, "PUT", base+"/"+last.ID,
		sourceBody(address, without(func(m map[string]any) { m["name"] = "Last" }))), "change one of 20", http.StatusOK)
	te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) { m["name"] = "Global 23" }))
}

// An admin reads why a server can't be used. A maintainer at a new address
// reads one text for all, so Connect does not tell what runs inside. At the
// saved URL both read that the value was refused.
func TestKnowledgeReasonByRole(t *testing.T) {
	t.Parallel()
	const single = "no MCP server answered at this address"
	te := newTeamsEnv(t)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<h1>INNER-PAGE-55</h1>")
	}))
	t.Cleanup(page.Close)
	base := teamURL(te.payments, "/knowledge")

	refusing := docsServer()
	var locked atomic.Bool
	refusing.Answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if locked.Load() {
			w.WriteHeader(http.StatusUnauthorized)
		}
		return locked.Load()
	}
	savedURL := refusing.Start(t)
	source := te.addSource(te.maintainer, base, sourceBody(savedURL, nil))
	locked.Store(true)
	id := func(m map[string]any) { m["id"] = source.ID }

	for _, tc := range []struct {
		name, address     string
		edit              func(map[string]any)
		admin, maintainer string // the start of the admin's text, and the maintainer's text
	}{
		{"a closed port", closedAddress, func(map[string]any) {}, "cannot reach the server: ", single},
		{"an HTML page", page.URL, func(map[string]any) {}, "not an MCP server", single},
		{"401 at a new URL", savedURL, func(map[string]any) {}, "the server refused the header value (HTTP 401)", single},
		{"401 at the saved URL", savedURL, without(id), "the server refused the header value (HTTP 401)", "the server refused the header value (HTTP 401)"},
	} {
		for who, c := range map[string]*http.Cookie{"admin": te.admin, "maintainer": te.maintainer} {
			ok := func(got string) bool { return got == tc.maintainer }
			if who == "admin" {
				ok = func(got string) bool { return strings.HasPrefix(got, tc.admin) }
			}
			connect := connectBody(tc.address)
			tc.edit(connect)
			rec := te.sendJSON(c, "POST", base+"/connect", connect)
			if rec.Code != http.StatusBadRequest || !ok(errorOf(t, rec)) {
				t.Errorf("%s: Connect as %s = %d %s", tc.name, who, rec.Code, rec.Body)
			}
			v := decode[KnowledgeTestView](t, te.sendJSON(c, "POST", base+"/test", testBody(tc.address, docLink, tc.edit)), tc.name+": Test as "+who, http.StatusOK)
			if v.Result != "failed" || !ok(v.Reason) || v.Text != "" {
				t.Errorf("%s: Test as %s = %+v", tc.name, who, v)
			}
		}
	}
	te.wantNoSecret(docsSecret, "INNER-PAGE-55")
}

// A Save stores the server's schema of each tool, and no pattern or input. The
// next Save reads the tools again, also when it leaves them out.
func TestSaveStoresSchema(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	s := docsServer()
	address := s.Start(t)
	source := te.addSource(te.maintainer, teamURL(te.payments, "/knowledge"), sourceBody(address, func(m map[string]any) {
		m["tools"] = []any{pageTool(), spaceTool()}
	}))
	if source.Reconnect || !reflect.DeepEqual(source.Tools, []KnowledgeToolView{{Name: "getPage", Description: "Reads a page."},
		{Name: "getSpace", Description: "Reads a space.", Checked: true}}) {
		t.Errorf("added = %+v", source)
	}
	wantStored := func(what string) {
		t.Helper()
		tools := te.storedSource(source.ID).Tools
		if len(tools) != 2 {
			t.Fatalf("%s: stored %+v", what, tools)
		}
		for i, tool := range tools {
			if tool.Name != s.Tools[i].Name || tool.Checked != (tool.Name == "getSpace") ||
				!sameJSON(tool.Schema, json.RawMessage(s.Tools[i].Schema)) || tool.Patterns != nil || tool.Inputs != nil {
				t.Errorf("%s: stored %+v with the schema %s\nwant the server's %s", what, tool, tool.Schema, s.Tools[i].Schema)
			}
		}
	}
	wantStored("added")

	target := teamURL(te.payments, "/knowledge/") + source.ID
	again := func(what string) {
		t.Helper()
		te.clock.advance(time.Second)
		decode[KnowledgeSourceView](t, te.sendJSON(te.maintainer, "PUT", target, sourceBody(address, without(func(m map[string]any) {
			m["tools"] = []any{pageTool(), spaceTool()}
		}))), what, http.StatusOK)
		wantStored(what)
	}
	again("no change")
	te.exec(`UPDATE knowledge_sources SET tools = jsonb_set(tools, '{0,schema}', '{"type": "object"}') WHERE id = $1`, source.ID)
	again("a schema that the server changed")

	// A new header value alone: the server is asked, and no tool gets lost.
	before := asked(s)
	decode[KnowledgeSourceView](t, te.sendJSON(te.maintainer, "PUT", target, sourceBody(address, func(m map[string]any) { delete(m, "tools") })),
		"a header value with no tools", http.StatusOK)
	wantStored("a header value with no tools")
	if asked(s) == before {
		t.Error("a new header value did not ask the server")
	}

	label := "Payments: Docs (" + hostOf(t, address) + ")"
	want := []string{label + " (tools)", label + " (header_value)"} // none for the Save that changed nothing
	if got := auditDetails(te.env, "knowledge_source_changed"); !slices.Equal(got, want) {
		t.Errorf("knowledge_source_changed = %q, want %q", got, want)
	}
}

// A source that v0.38.0 saved still loads, and says that it needs a reconnect,
// until a Save that lists its tools asks the server. Its teams and the switches
// of a repository stay.
func TestSaveOldSource(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.visibility(forge.VisPrivate, nil)
	s := docsServer()
	address := s.Start(t)
	id := te.storeSource(0, "Docs", address, te.payments)
	te.exec(`UPDATE knowledge_sources SET tools = $2::jsonb WHERE id = $1`, id, `[{"name":"getPage","description":"Reads a page.",`+
		`"patterns":["https://docs.example.com/d/{id}"],"inputs":{"id":{"text":"{id}","type":"integer"}}}]`)
	page := knowledge.Switch{Source: id, Tool: "getPage"}
	repo := repoKnowledgeURL("acme/payments")
	decode[RepoKnowledgeView](t, te.turn(te.maintainer, repo, id, "getPage", false), "switch off", http.StatusOK)
	old := te.storedSource(id)

	check := func(what string, reconnect bool) {
		t.Helper()
		list := decode[KnowledgeSourcesView](t, te.get(te.admin, knowledgeURL), "list", http.StatusOK)
		if len(list.Sources) != 1 || list.Sources[0].Reconnect != reconnect || len(list.Sources[0].Tools) != 1 ||
			!slices.Equal(list.Sources[0].Teams, []TeamRef{{ID: te.payments, Name: "Payments"}}) {
			t.Errorf("%s: list = %+v, want reconnect %v", what, list.Sources, reconnect)
		}
		v := te.repoKnowledge(te.viewer, repo)
		if len(v.Sources) != 1 || v.Sources[0].Reconnect != reconnect || !v.Sources[0].On || len(v.Sources[0].Tools) != 1 || v.Sources[0].Tools[0].On {
			t.Errorf("%s: repository = %+v, want reconnect %v", what, v, reconnect)
		}
		if off := te.knowledgeOff("acme/payments"); !maps.Equal(off, knowledge.Off{page: true}) {
			t.Errorf("%s: switched off = %v", what, off)
		}
	}
	save := func(what, name string, tools any) {
		t.Helper()
		body := sourceBody(address, without(func(m map[string]any) {
			m["name"], m["teams"], m["tools"] = name, []int64{te.payments}, tools
		}))
		if tools == nil {
			delete(body, "tools")
		}
		v := decode[KnowledgeSourceView](t, te.sendJSON(te.admin, "PUT", knowledgeURL+"/"+id, body), what, http.StatusOK)
		if v.Reconnect != (tools == nil) {
			t.Errorf("%s = %+v", what, v)
		}
	}
	check("before", true)

	save("a new name", "Pages", nil)
	check("a new name", true)
	if got := te.storedSource(id); asked(s) != 0 || got.Name != "Pages" || !reflect.DeepEqual(got.Tools, old.Tools) {
		t.Errorf("a new name: %d requests, stored %+v; want none, and the tools as they were", asked(s), got)
	}

	// The person also typed a better name, as the page invites to.
	save("a reconnect", "Pages of the team", []any{pageTool()})
	check("a reconnect", false)
	if got := te.storedSource(id).Tools[0]; !got.Ready() || got.Patterns != nil || got.Inputs != nil || asked(s) == 0 {
		t.Errorf("a reconnect: stored %+v", got)
	}
	host := hostOf(t, address)
	if got, want := auditDetails(te.env, "knowledge_source_changed"), []string{"Pages (" + host + ") (name, description)",
		"Pages of the team (" + host + ") (name, tools)"}; !slices.Equal(got, want) {
		t.Errorf("knowledge_source_changed = %q, want %q", got, want)
	}
}

// Every list shows how the calls of the last 7 days went.
func TestKnowledgeHealthShown(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	address := docsServer().Start(t)
	base := teamURL(te.payments, "/knowledge")
	own := te.addSource(te.maintainer, base, sourceBody(address, nil))
	global := te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) { m["teams"] = []int64{te.payments} }))
	quiet := te.addSource(te.admin, knowledgeURL, sourceBody(address, func(m map[string]any) { m["name"] = "Quiet" }))

	const said = "the server said: no access to PROJ-9"
	const day = 24 * time.Hour
	row := func(source string, n string, result knowledge.Result, ago time.Duration, reason string) knowledge.Row {
		return knowledge.Row{Link: "https://docs.example.com/d/" + n, SourceID: source, Source: "Docs", Tool: "getPage", Name: n,
			Result: result, Reason: reason, ReadAt: te.clock.now().Add(-ago)}
	}
	run := te.addRun(runFix{project: "acme/payments", number: 1, head: "a1"})
	if err := te.st.SetRunKnowledge(ctx, run, []knowledge.Row{
		row(own.ID, "1", knowledge.ResultRead, 6*day, ""),
		row(own.ID, "2", knowledge.ResultFailed, day, said),
		row(own.ID, "3", knowledge.ResultFailed, 8*day, "too old"),
		row(global.ID, "4", knowledge.ResultRead, day, ""),
		row(global.ID, "5", knowledge.ResultRead, 2*day, ""),
		row(global.ID, "6", knowledge.ResultFailed, day, said),
	}, "", nil); err != nil {
		t.Fatal(err)
	}

	check := func(what string, got, want KnowledgeHealthView) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %+v, want %+v", what, got, want)
		}
	}
	list := decode[KnowledgeSourcesView](t, te.get(te.admin, knowledgeURL), "global list", http.StatusOK)
	if len(list.Sources) != 2 || list.Sources[0].ID != global.ID || list.Sources[1].ID != quiet.ID {
		t.Fatalf("global list = %+v", list)
	}
	check("global", list.Sources[0].Health, KnowledgeHealthView{Read: 2, Failed: 1, LastError: said})
	check("no read", list.Sources[1].Health, KnowledgeHealthView{})
	team := decode[KnowledgeSourcesView](t, te.get(te.viewer, base), "team list", http.StatusOK)
	if len(team.Sources) != 1 || len(team.Global) != 1 {
		t.Fatalf("team list = %+v", team)
	}
	check("the team's own", team.Sources[0].Health, KnowledgeHealthView{Read: 1, Failed: 1, LastError: said})
	check("global on the team", team.Global[0].Health, KnowledgeHealthView{Read: 2, Failed: 1, LastError: "the server answered with an error"})
}
