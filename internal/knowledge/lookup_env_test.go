package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

const (
	docsToken  = "docs-token-example"
	docsHeader = "Bearer " + docsToken
	modelKey   = "model-key-example"

	issueSchema  = `{"type":"object","properties":{"key":{"type":"string"},"fields":{"type":"string"}},"required":["key"]}`
	searchSchema = `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`
)

// reply is one answer of the fake model: a text or some calls, or an HTTP
// status that is an error.
type reply struct {
	status int
	text   string
	calls  []call
	finish string // why the model stopped
}

// call is one call that the fake model wants.
type call struct{ tool, arguments string }

// wants is an answer with calls.
func wants(calls ...call) reply { return reply{calls: calls} }

// issue is a call of t1, the tool getIssue of the source.
func issue(key string) call { return call{"t1", `{"key":"` + key + `"}`} }

// handOver is a call of hand_over with one document for each answer. It has the
// name "Doc a1" and the reason "why a1".
func handOver(answers ...string) call {
	documents := []map[string]string{}
	for _, a := range answers {
		documents = append(documents, map[string]string{"answer": a, "name": "Doc " + a, "reason": "why " + a})
	}
	data, _ := json.Marshal(map[string]any{"documents": documents})
	return call{"hand_over", string(data)}
}

// fakeModel is a provider in the OpenAI format. It gives its replies in order.
// Every answer costs 100 tokens in and 10 out.
type fakeModel struct {
	url     string
	replies []reply
	// before runs before request n, from 0, is answered.
	before func(n int, r *http.Request)

	mu     sync.Mutex
	bodies []string
}

func (m *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	n := len(m.bodies)
	m.bodies = append(m.bodies, string(body))
	m.mu.Unlock()
	if m.before != nil {
		m.before(n, r)
	}
	if n >= len(m.replies) {
		http.Error(w, "no reply left", http.StatusTeapot)
		return
	}
	reply := m.replies[n]
	if reply.status != 0 {
		http.Error(w, "the words of the provider", reply.status)
		return
	}
	calls := []any{}
	for i, c := range reply.calls {
		calls = append(calls, map[string]any{"id": fmt.Sprintf("call-%d-%d", n, i), "type": "function",
			"function": map[string]string{"name": c.tool, "arguments": c.arguments}})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"finish_reason": reply.finish, "message": map[string]any{"content": reply.text, "tool_calls": calls}}},
		"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
	})
}

// requests is how often the model was asked.
func (m *fakeModel) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

type wireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// messages are the messages of request n.
func (m *fakeModel) messages(t *testing.T, n int) []wireMessage {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if n >= len(m.bodies) {
		t.Fatalf("there was no request %d", n)
	}
	var body struct {
		Messages []wireMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(m.bodies[n]), &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

// results are the results of the last answer's calls that request n brought.
func (m *fakeModel) results(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for _, message := range m.messages(t, n) {
		if message.Role == "tool" {
			out = append(out, message.Content)
		} else {
			out = nil
		}
	}
	return out
}

// lookupEnv is a lookup with a fake model and one source, Jira, with the tools
// getIssue (t1) and search (t2).
type lookupEnv struct {
	model  *fakeModel
	docs   *mcptest.Server
	source Source
	lookup *Lookup
	target toolcall.Target
}

func newLookup(t *testing.T, replies ...reply) *lookupEnv {
	t.Helper()
	e := &lookupEnv{
		model: &fakeModel{replies: replies},
		// An older server has a session, so a test sees it open and close.
		docs: &mcptest.Server{Older: true, Token: docsHeader, Tools: []mcptest.Tool{
			{Name: "getIssue", Text: func(args map[string]any) (string, bool) {
				if args["key"] == "GONE-1" {
					return "no such issue", true
				}
				return fmt.Sprintf("Text of %v", args["key"]), false
			}},
			{Name: "search", Text: func(map[string]any) (string, bool) { return "PROJ-123, PROJ-124", false }},
		}},
	}
	srv := httptest.NewServer(e.model)
	t.Cleanup(srv.Close)
	e.model.url = srv.URL
	e.source = Source{
		ID: "s1", Name: "Jira", Description: "Tickets of a team", URL: e.docs.Start(t),
		HeaderName: "Authorization", HeaderValue: docsHeader,
		Tools: []Tool{
			{Name: "getIssue", Description: "Reads an issue", Schema: json.RawMessage(issueSchema)},
			{Name: "search", Description: "Finds issues", Schema: json.RawMessage(searchSchema)},
		},
	}
	e.lookup = &Lookup{Models: toolcall.NewClient(), MCP: mcp.NewClient("test"),
		Now: func() time.Time { return readTime }, Log: slog.New(slog.DiscardHandler)}
	e.target = toolcall.Target{Provider: "openai", Model: "a-model", BaseURL: srv.URL, Key: modelKey}
	return e
}

// offer is what the sources offer.
func offer(t *testing.T, sources ...Source) Offered {
	t.Helper()
	o, err := NewOffered(sources, nil)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (e *lookupEnv) ask(ctx context.Context, t *testing.T) Outcome {
	t.Helper()
	return e.lookup.Ask(ctx, Text{Title: "Retry", Description: "implements PROJ-123", Branch: "retry"},
		offer(t, e.source), e.target, false)
}

// issueRow is the row of a call of getIssue as Ask leaves it.
func issueRow(key string, result Result, chars int) Row {
	return Row{SourceID: "s1", Source: "Jira", Tool: "getIssue", Arguments: `{"key":"` + key + `"}`,
		Result: result, Chars: chars, ReadAt: readTime}
}

func used(requests int64) toolcall.Usage {
	return toolcall.Usage{In: 100 * requests, Out: 10 * requests}
}

// toolCalls is how many calls of a tool the server got.
func toolCalls(s *mcptest.Server) int { return count(s)["tools/call"] }
