package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

func TestCallText(t *testing.T) {
	t.Parallel()
	const input = "the server asked for more input, which a review can't give"
	image := map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"}
	cases := map[string]struct {
		result     map[string]any
		text, fail string
	}{
		"mixed": {result: map[string]any{"resultType": "complete", "content": []any{
			textPart("one"), image,
			map[string]any{"type": "resource", "resource": map[string]any{"uri": "doc://2", "text": "two"}},
			map[string]any{"type": "resource", "resource": map[string]any{"uri": "doc://3", "blob": "aGk="}},
			map[string]any{"type": "resource_link", "uri": "doc://4", "name": "four"},
			textPart(""),
		}}, text: "one\n\ntwo"},
		"image":          {result: map[string]any{"content": []any{image}}, fail: "the answer has no text"},
		"nothing":        {result: map[string]any{}, fail: "the answer has no text"},
		"isError":        {result: map[string]any{"isError": true, "content": []any{textPart("page\nnot found")}}, fail: "the server said: page not found"},
		"bare isError":   {result: map[string]any{"isError": true}, fail: "the server said: the tool failed"},
		"input_required": {result: map[string]any{"resultType": "input_required", "inputRequests": map[string]any{}}, fail: input},
		"another type":   {result: map[string]any{"resultType": "task"}, fail: input},
	}
	fake := &mcptest.Server{Current: true,
		Answer: on("tools/call", func(w http.ResponseWriter, _ *http.Request, m sent) {
			if m.Params.Name == "rpc error" {
				replyError(w, 200, m, -32602, "bad id")
				return
			}
			reply(w, m, cases[m.Params.Name].result)
		}),
	}
	s := mustOpen(t, fake.Start(t), "")
	for name, c := range cases {
		text, err := s.Call(t.Context(), name, nil, nil)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if text != c.text || got != c.fail {
			t.Errorf("%s: %q, %q; want %q, %q", name, text, got, c.text, c.fail)
		}
	}
	if _, err := s.Call(t.Context(), "rpc error", nil, nil); err == nil || err.Error() != "the server said: bad id" {
		t.Errorf("rpc error: %v", err)
	}
}

// listServer serves tools/list with the page that the cursor names.
func listServer(t *testing.T, page func(cursor string) (tools []any, next string)) (*mcptest.Server, *Session) {
	t.Helper()
	fake := &mcptest.Server{Current: true,
		Answer: on("tools/list", func(w http.ResponseWriter, _ *http.Request, m sent) {
			tools, next := page(m.Params.Cursor)
			reply(w, m, map[string]any{"tools": tools, "nextCursor": next})
		}),
	}
	return fake, mustOpen(t, fake.Start(t), "")
}

func named(prefix string, n int) []any {
	var tools []any
	for i := range n {
		tools = append(tools, map[string]any{"name": fmt.Sprintf("%s%d", prefix, i)})
	}
	return tools
}

func TestTools(t *testing.T) {
	t.Parallel()
	t.Run("pages", func(t *testing.T) {
		t.Parallel()
		next := map[string]string{"": "b", "b": "c", "c": ""}
		fake, s := listServer(t, func(cursor string) ([]any, string) { return named("tool-"+cursor+"-", 2), next[cursor] })
		tools, err := s.Tools(t.Context())
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		want := "tool--0 tool--1 tool-b-0 tool-b-1 tool-c-0 tool-c-1"
		if err != nil || strings.Join(names, " ") != want || len(fake.Requests()) != 4 {
			t.Errorf("Tools = %q, %v after %d requests", names, err, len(fake.Requests()))
		}
	})
	// A server can't make the list go on for ever.
	for name, c := range map[string]struct {
		page            func(cursor string) ([]any, string)
		tools, requests int
	}{
		"1,000 tools": {func(c string) ([]any, string) { return named("t", 600), c + "x" }, 1000, 2},
		"a cursor twice": {func(c string) ([]any, string) {
			return named("t", 1), map[string]string{"": "a", "a": "b", "b": "a"}[c]
		}, 3, 3},
		"1,000 pages": {func(c string) ([]any, string) { return []any{}, c + "x" }, 0, 1000},
		"large pages": {func(c string) ([]any, string) {
			return []any{map[string]any{"name": "t", "description": strings.Repeat("x", 900_000)}}, c + "x"
		}, 10, 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, s := listServer(t, c.page)
			tools, err := s.Tools(t.Context())
			// The first request is the one of Open.
			if err != nil || len(tools) != c.tools || len(fake.Requests()) != c.requests+1 {
				t.Errorf("%d tools, %v, %d requests", len(tools), err, len(fake.Requests())-1)
			}
		})
	}
	t.Run("no list", func(t *testing.T) {
		t.Parallel()
		fake := &mcptest.Server{Current: true, Answer: on("tools/list", func(w http.ResponseWriter, _ *http.Request, m sent) {
			reply(w, m, map[string]any{})
		})}
		s := mustOpen(t, fake.Start(t), "")
		if _, err := s.Tools(t.Context()); err == nil || err.Error() != "not an MCP server" {
			t.Errorf("Tools: %v", err)
		}
	})

	t.Run("one bad tool", func(t *testing.T) {
		t.Parallel()
		_, s := listServer(t, func(string) ([]any, string) {
			return []any{
				map[string]any{"name": "a"},
				map[string]any{"name": "b", "annotations": map[string]any{"readOnlyHint": "true"}},
				map[string]any{"name": 5},
				"not a tool", nil,
				map[string]any{"name": "c", "description": 7},
				map[string]any{"name": "d"},
				// Names that were changed when they were read.
				json.RawMessage(`{"name":"e\ud800"}`),
				json.RawMessage(`{"name":"f\ufffd"}`),
			}, ""
		})
		tools, err := s.Tools(t.Context())
		if want := []Tool{{Name: "a"}, {Name: "d"}}; err != nil || !reflect.DeepEqual(tools, want) {
			t.Errorf("Tools = %+v, %v", tools, err)
		}
	})

	const badHeader = "pergent.sh can't send this tool's inputs (x-mcp-header)"
	const destructive = "this tool can change or delete data"
	const badInput = "pergent.sh can't send this tool's inputs"
	yes, no := true, false
	object := func(properties string) string { return `{"type":"object","properties":{` + properties + `}}` }
	problems := map[string]struct {
		tool mcptest.Tool
		want string
	}{
		"nested":                               {mcptest.Tool{Schema: object(`"o":{"type":"object","properties":{"x":{"type":"string","x-mcp-header":"X"}}}`)}, badHeader},
		"in items":                             {mcptest.Tool{Schema: object(`"l":{"type":"array","items":{"type":"string","x-mcp-header":"X"}}`)}, badHeader},
		"in anyOf":                             {mcptest.Tool{Schema: object(`"a":{"anyOf":[{"type":"string","x-mcp-header":"X"}]}`)}, badHeader},
		"on the schema":                        {mcptest.Tool{Schema: `{"type":"object","x-mcp-header":"X"}`}, badHeader},
		"a space":                              {mcptest.Tool{Schema: object(`"a":{"type":"string","x-mcp-header":"A B"}`)}, badHeader},
		"an empty name":                        {mcptest.Tool{Schema: object(`"a":{"type":"string","x-mcp-header":""}`)}, badHeader},
		"not a text":                           {mcptest.Tool{Schema: object(`"a":{"type":"string","x-mcp-header":5}`)}, badHeader},
		"a number":                             {mcptest.Tool{Schema: object(`"a":{"type":"number","x-mcp-header":"A"}`)}, badHeader},
		"an object":                            {mcptest.Tool{Schema: object(`"a":{"type":"object","x-mcp-header":"A"}`)}, badHeader},
		"the same twice":                       {mcptest.Tool{Schema: object(`"a":{"type":"string","x-mcp-header":"Region"},"b":{"type":"string","x-mcp-header":"region"}`)}, badHeader},
		"a control character in an input":      {mcptest.Tool{Schema: object(`"a\u0000b":{"type":"string"}`)}, badInput},
		"a line break in an input":             {mcptest.Tool{Schema: object(`"a\nb":{"type":"string","x-mcp-header":"A B"}`)}, badInput},
		"half a surrogate pair in an input":    {mcptest.Tool{Schema: object(`"k\ud800":{"type":"string"}`)}, badInput},
		"U+FFFD in an input":                   {mcptest.Tool{Schema: object(`"k\ufffd":{"type":"string"}`)}, badInput},
		"destructive":                          {mcptest.Tool{Destructive: &yes}, destructive},
		"destructive first":                    {mcptest.Tool{Destructive: &yes, Schema: object(`"a":{"type":"string","x-mcp-header":"A B"}`)}, destructive},
		"a property named like the annotation": {mcptest.Tool{Schema: object(`"x-mcp-header":{"type":"string"},"o":{"type":"object","properties":{"x-mcp-header":{"type":"string"}}}`)}, ""},
		"integer and boolean":                  {mcptest.Tool{Schema: object(`"a":{"type":"integer","x-mcp-header":"A"},"b":{"type":["boolean","null"],"x-mcp-header":"B"}`)}, ""},
		"not destructive":                      {mcptest.Tool{Destructive: &no}, ""},
	}
	t.Run("problems", func(t *testing.T) {
		t.Parallel()
		fake := &mcptest.Server{}
		for name, c := range problems {
			c.tool.Name = name
			fake.Tools = append(fake.Tools, c.tool)
		}
		tools, err := mustOpen(t, fake.Start(t), "").Tools(t.Context())
		if err != nil || len(tools) != len(problems) {
			t.Fatalf("%d tools, %v", len(tools), err)
		}
		for _, tool := range tools {
			if tool.Problem != problems[tool.Name].want {
				t.Errorf("%s: problem %q, want %q", tool.Name, tool.Problem, problems[tool.Name].want)
			}
		}
	})

	t.Run("inputs and hints", func(t *testing.T) {
		t.Parallel()
		fake := &mcptest.Server{Tools: []mcptest.Tool{{
			Name: "getIssue", Description: "Reads an issue.\nBy its key.", ReadOnly: &yes, Destructive: &no,
			Schema: `{"type":"object","required":["key","id"],"properties":{
				"key":{"type":"string","description":"The key","x-mcp-header":"Key"},
				"id":{"type":["null","integer"]},
				"full":{"anyOf":[{"type":"null"},{"type":"boolean"}]},
				"any":true}}`,
		}, {Name: "plain"}, {Name: ""}, {Name: "a\u0000b"}}}
		tools, err := mustOpen(t, fake.Start(t), "").Tools(t.Context())
		want := []Tool{{
			Name: "getIssue", Description: "Reads an issue.\nBy its key.", ReadOnly: true,
			Inputs: []Input{
				{Name: "any"},
				{Name: "full", Type: "boolean"},
				{Name: "id", Type: "integer", Required: true},
				{Name: "key", Type: "string", Description: "The key", Required: true, Header: "Key"},
			},
		}, {Name: "plain"}} // a name that is empty or can't be kept is left out
		if err != nil || !reflect.DeepEqual(tools, want) {
			got, _ := json.Marshal(tools)
			t.Errorf("Tools = %s, %v", got, err)
		}
	})
}
