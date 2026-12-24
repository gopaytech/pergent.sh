// Package mcptest is a fake MCP server for tests.
package mcptest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// The fake speaks these two revisions of MCP, and gives this session ID to a
// client of the older one.
const (
	current   = "2026-07-28"
	older     = "2025-11-25"
	sessionID = "session-1"
)

// Tool is one tool of the fake server.
type Tool struct {
	Name, Description string
	// Schema is the input schema as JSON; empty means an object with no inputs.
	Schema string
	// ReadOnly and Destructive are the hints of the tool; nil sends none.
	ReadOnly, Destructive *bool
	// Text answers a call of the tool; nil answers with no content.
	Text func(args map[string]any) (text string, isError bool)
}

// Request is one request that the server got.
type Request struct {
	// Method is the JSON-RPC method, or the HTTP method for a request that has
	// none, such as DELETE.
	Method string
	// Tool is the name in a tools/call.
	Tool   string
	Header http.Header
	Params json.RawMessage
}

// Server is a fake MCP server. Set its fields before the first request.
type Server struct {
	// Token is the header value that every request must have; empty needs none.
	// HeaderName is the header it comes in, Authorization when empty.
	Token, HeaderName string
	// Current and Older are the forms of MCP it speaks: 2026-07-28, and the
	// one with initialize and a session. With neither it speaks both.
	Current, Older bool
	// SSE answers with an event stream in place of JSON.
	SSE   bool
	Tools []Tool
	// Answer can take over any request: it returns true when it has answered.
	// It runs before the token check.
	Answer func(http.ResponseWriter, *http.Request) bool

	mu       sync.Mutex
	requests []Request
}

// Start serves s until the end of the test and returns its URL.
func (s *Server) Start(t testing.TB) string {
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return srv.URL
}

// Requests returns the requests so far, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type params struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var m message
	_ = json.Unmarshal(body, &m) // a DELETE has no body
	var p params
	_ = json.Unmarshal(m.Params, &p)
	got := Request{Method: m.Method, Header: r.Header.Clone(), Params: m.Params}
	if got.Method == "" {
		got.Method = r.Method
	}
	if m.Method == "tools/call" {
		got.Tool = p.Name
	}
	s.mu.Lock()
	s.requests = append(s.requests, got)
	s.mu.Unlock()

	r.Body = io.NopCloser(bytes.NewReader(body))
	if s.Answer != nil && s.Answer(w, r) {
		return
	}
	name := s.HeaderName
	if name == "" {
		name = "Authorization"
	}
	if s.Token != "" && r.Header.Get(name) != s.Token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusOK)
	case r.Method != http.MethodPost:
		w.WriteHeader(http.StatusMethodNotAllowed)
	default:
		s.serve(w, r, m, p)
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, m message, p params) {
	both := !s.Current && !s.Older
	isCurrent := r.Header.Get("MCP-Protocol-Version") == current
	switch {
	case isCurrent && !s.Current && !both:
		s.fail(w, http.StatusBadRequest, m.ID, -32600, "Bad Request: the server is not initialized")
		return
	case !isCurrent && !s.Older && !both:
		s.fail(w, http.StatusNotFound, m.ID, -32601, "Method not found")
		return
	case !isCurrent && m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != sessionID:
		s.fail(w, http.StatusNotFound, m.ID, -32001, "Session not found")
		return
	}
	info := map[string]string{"name": "mcptest", "version": "1.0.0"}
	const instructions = "A fake server for tests."
	switch {
	case m.Method == "server/discover" && isCurrent:
		s.result(w, m.ID, map[string]any{
			"resultType": "complete", "supportedVersions": []string{current},
			"capabilities": map[string]any{"tools": map[string]any{}}, "instructions": instructions,
			"_meta": map[string]any{"io.modelcontextprotocol/serverInfo": info},
		})
	case m.Method == "initialize" && !isCurrent:
		w.Header().Set("Mcp-Session-Id", sessionID)
		s.result(w, m.ID, map[string]any{
			"protocolVersion": older, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": info, "instructions": instructions,
		})
	case m.Method == "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case m.Method == "tools/list":
		s.result(w, m.ID, map[string]any{"tools": s.list()})
	case m.Method == "tools/call":
		i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == p.Name })
		if i < 0 {
			s.fail(w, http.StatusOK, m.ID, -32602, "Unknown tool: "+p.Name)
			return
		}
		content, isError := []any{}, false
		if f := s.Tools[i].Text; f != nil {
			var text string
			text, isError = f(p.Arguments)
			content = append(content, map[string]string{"type": "text", "text": text})
		}
		s.result(w, m.ID, map[string]any{"content": content, "isError": isError})
	default:
		s.fail(w, http.StatusNotFound, m.ID, -32601, "Method not found")
	}
}

// list is the tools as tools/list answers them, all on one page.
func (s *Server) list() []any {
	tools := []any{}
	for _, t := range s.Tools {
		schema := t.Schema
		if schema == "" {
			schema = `{"type":"object"}`
		}
		hints := map[string]bool{}
		if t.ReadOnly != nil {
			hints["readOnlyHint"] = *t.ReadOnly
		}
		if t.Destructive != nil {
			hints["destructiveHint"] = *t.Destructive
		}
		tools = append(tools, map[string]any{
			"name": t.Name, "description": t.Description,
			"inputSchema": json.RawMessage(schema), "annotations": hints,
		})
	}
	return tools
}

func (s *Server) result(w http.ResponseWriter, id json.RawMessage, result any) {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil { // a Schema that is not JSON
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !s.SSE {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
		return
	}
	// An empty event and a notification come before the answer, as a server
	// may send them.
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data:\n\n"+
		`data: {"jsonrpc":"2.0","method":"notifications/message","params":{}}`+"\n\n"+
		"data: "+string(data)+"\n\n")
}

func (s *Server) fail(w http.ResponseWriter, status int, id json.RawMessage, code int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": text},
	})
}
