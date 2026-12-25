package mcp

import (
	"bytes"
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
		// A tool with no schema has no inputs.
		none := json.RawMessage(`{}`)
		if want := []Tool{{Name: "a", Schema: none}, {Name: "d", Schema: none}}; err != nil || !reflect.DeepEqual(tools, want) {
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
		for i := range tools {
			tools[i].Schema = nil // TestToolSchema
		}
		if err != nil || !reflect.DeepEqual(tools, want) {
			got, _ := json.Marshal(tools)
			t.Errorf("Tools = %s, %v", got, err)
		}
	})
}

// A server's texts are cut where they enter, so nobody has to store or load a
// long one.
func TestServerTextsAreCut(t *testing.T) {
	t.Parallel()
	const token = "secret-token-12345"
	s := &Session{redact: redactor("Bearer " + token)}
	input := func(schema map[string]any) Input {
		raw, err := json.Marshal(map[string]any{"properties": map[string]any{"a": schema}})
		if err != nil {
			t.Fatal(err)
		}
		tool, ok := s.tool(wireTool{Name: "t", InputSchema: raw})
		if !ok || len(tool.Inputs) != 1 {
			t.Fatalf("tool = %+v, %v", tool, ok)
		}
		return tool.Inputs[0]
	}
	for name, c := range map[string]struct {
		limit int
		read  func(text string) string
	}{
		"server name":    {200, func(text string) string { s.setServer(text, "", ""); return s.Server().Name }},
		"server version": {200, func(text string) string { s.setServer("", text, ""); return s.Server().Version }},
		"instructions":   {2000, func(text string) string { s.setServer("", "", text); return s.Server().Instructions }},
		"tool description": {1000, func(text string) string {
			tool, _ := s.tool(wireTool{Name: "t", Description: text})
			return tool.Description
		}},
		"input description": {500, func(text string) string { return input(map[string]any{"description": text}).Description }},
		"input type":        {20, func(text string) string { return input(map[string]any{"type": text}).Type }},
	} {
		a := func(n int) string { return strings.Repeat("a", n) }
		for what, text := range map[string][2]string{
			"at the limit":               {strings.Repeat("é", c.limit), strings.Repeat("é", c.limit)},
			"one over":                   {strings.Repeat("é", c.limit+1), strings.Repeat("é", c.limit-1) + "…"},
			"4 bytes at the limit":       {a(c.limit-1) + "😀", a(c.limit-1) + "😀"},
			"4 bytes over the limit":     {a(c.limit) + "😀", a(c.limit-1) + "…"},
			"4 bytes before the cut":     {a(c.limit-2) + "😀bb", a(c.limit-2) + "😀…"},
			"the token on the edge":      {a(c.limit-5) + token + "b", a(c.limit-5) + "[RED…"},
			"the token before the limit": {a(c.limit-10) + token, a(c.limit-10) + "[REDACTED]"},
		} {
			if got := c.read(text[0]); got != text[1] {
				t.Errorf("%s, %s: %d characters, ending in %q; want %d", name, what, len([]rune(got)), got[max(0, len(got)-20):], len([]rune(text[1])))
			}
		}
	}
}

// A name is sent back to the server as it is, so a long one is a problem and
// not cut and used. What is shown of it is short.
func TestLongNames(t *testing.T) {
	t.Parallel()
	s := &Session{redact: redactor("")}
	schema := func(inputs map[string]any) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"type": "object", "properties": inputs})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	inputs := func(n int) map[string]any {
		out := map[string]any{}
		for i := range n {
			out[fmt.Sprintf("i%03d", i)] = true
		}
		return out
	}
	long := func(n int) string { return strings.Repeat("é", n) }
	header := func(n int) map[string]any {
		return map[string]any{"a": map[string]any{"type": "string", "x-mcp-header": strings.Repeat("h", n)}}
	}
	for name, c := range map[string]struct {
		tool    wireTool
		problem string
		inputs  int
	}{
		"tool name at the limit":   {wireTool{Name: long(200)}, "", 0},
		"long tool name":           {wireTool{Name: long(201)}, "this tool's name has more than 200 characters", 0},
		"100 inputs":               {wireTool{Name: "t", InputSchema: schema(inputs(100))}, "", 100},
		"101 inputs":               {wireTool{Name: "t", InputSchema: schema(inputs(101))}, "this tool has more than 100 inputs", 100},
		"input name at the limit":  {wireTool{Name: "t", InputSchema: schema(map[string]any{long(200): true})}, "", 1},
		"long input name":          {wireTool{Name: "t", InputSchema: schema(map[string]any{long(201): true})}, "this tool has an input name of more than 200 characters", 1},
		"header name at the limit": {wireTool{Name: "t", InputSchema: schema(header(200))}, "", 1},
		"long header name":         {wireTool{Name: "t", InputSchema: schema(header(201))}, problemHeader, 1},
	} {
		tool, ok := s.tool(c.tool)
		if !ok || tool.Problem != c.problem || len(tool.Inputs) != c.inputs {
			t.Errorf("%s: %v, problem %q, %d inputs; want %q, %d", name, ok, tool.Problem, len(tool.Inputs), c.problem, c.inputs)
		}
		texts := []string{tool.Name}
		for _, in := range tool.Inputs {
			texts = append(texts, in.Name, in.Header)
		}
		for _, text := range texts {
			if len([]rune(text)) > 200 {
				t.Errorf("%s: a text of %d characters is left", name, len([]rune(text)))
			}
		}
	}
}

// The schema of a tool goes to the database and to a model: whole, compacted
// and with no copy of the header value.
func TestToolSchema(t *testing.T) {
	t.Parallel()
	t.Run("listed", func(t *testing.T) {
		t.Parallel()
		cases := map[string]struct{ schema, want string }{
			"nested": {`{
				"type": "object", "required": ["filter"], "$schema": "https://json-schema.org/draft/2020-12/schema",
				"properties": {"filter": {"type": "object", "properties": {"tags": {"type": "array", "items":
					{"anyOf": [{"type": "string", "enum": ["a<b&c>d"]}, {"type": "null"}]}}}}},
				"additionalProperties": false, "maximum": 9007199254740993
			}`, `{"$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,"maximum":9007199254740993,` +
				`"properties":{"filter":{"properties":{"tags":{"items":{"anyOf":[{"enum":["a<b&c>d"],"type":"string"},{"type":"null"}]},"type":"array"}},"type":"object"}},` +
				`"required":["filter"],"type":"object"}`},
			"null":          {`null`, `{}`},
			"a list":        {`[{"type":"object"}]`, `{}`},
			"a text":        {`"object"`, `{}`},
			"a name twice":  {`{"properties":{"a":{"type":"string"}},"properties":{"b":{"type":"string","type":"integer"}}}`, `{"properties":{"b":{"type":"integer"}}}`},
			"a NUL in text": {`{"description":"a\u0000b\nc","pattern":"d\ud800"}`, "{\"description\":\"a b\\nc\",\"pattern\":\"d\ufffd\"}"},
		}
		fake := &mcptest.Server{}
		for name, c := range cases {
			fake.Tools = append(fake.Tools, mcptest.Tool{Name: name, Schema: c.schema})
		}
		tools, err := mustOpen(t, fake.Start(t), "").Tools(t.Context())
		if err != nil || len(tools) != len(cases) {
			t.Fatalf("%d tools, %v", len(tools), err)
		}
		for _, tool := range tools {
			if got := string(tool.Schema); got != cases[tool.Name].want {
				t.Errorf("%s: schema %s, want %s", tool.Name, got, cases[tool.Name].want)
			}
			// The lookup reads the stored schema as the list did. Not so for a
			// name that was there twice: the list merges the two, and the stored
			// schema has the last one.
			inputs, problem := ParseSchema(tool.Schema)
			if tool.Name != "a name twice" && (!reflect.DeepEqual(inputs, tool.Inputs) || problem != tool.Problem) {
				t.Errorf("%s: ParseSchema = %+v, %q; the list has %+v, %q", tool.Name, inputs, problem, tool.Inputs, tool.Problem)
			}
		}
	})

	t.Run("no copy of the header value", func(t *testing.T) {
		t.Parallel()
		s := &Session{redact: redactor("Bearer 1234567890")}
		tool, _ := s.tool(wireTool{Name: "t", InputSchema: json.RawMessage(
			`{"description":"send Bearer 1234567890","default":1234567890,"1234567890":["\u0031234567890"]}`)})
		want := `{"[REDACTED]":["[REDACTED]"],"default":"[REDACTED]","description":"send [REDACTED]"}`
		if string(tool.Schema) != want {
			t.Errorf("schema %s, want %s", tool.Schema, want)
		}
	})

	// The server wrote the schema, so anything can be in it.
	t.Run("odd input", func(t *testing.T) {
		t.Parallel()
		deep := func(open, close string, n int) string { return strings.Repeat(open, n) + strings.Repeat(close, n) }
		for name, c := range map[string]struct {
			schema  string
			inputs  []Input
			problem string
		}{
			"nothing":                     {schema: ""},
			"null":                        {schema: "null"},
			"a number":                    {schema: "5"},
			"broken":                      {schema: `{"properties":{"a":`},
			"two values":                  {schema: `{} {}`},
			"deeper than JSON is read":    {schema: deep("[", "]", 100_000)},
			"very deep":                   {schema: `{"x":` + deep("[", "]", 9000) + `}`, problem: "its inputs are described in more than 16 KiB"},
			"properties is not an object": {schema: `{"properties":[1],"required":{"a":1}}`},
			"odd properties": {schema: `{"properties":{"":5,"a":null},"required":["",5]}`,
				inputs: []Input{{Name: "", Required: true}, {Name: "a"}}},
			"a line break in a name": {schema: `{"properties":{"a\nb":{}}}`,
				inputs: []Input{{Name: "a b"}}, problem: "pergent.sh can't send this tool's inputs"},
		} {
			inputs, problem := ParseSchema(json.RawMessage(c.schema))
			if !reflect.DeepEqual(inputs, c.inputs) || problem != c.problem {
				t.Errorf("%s: %+v, %q; want %+v, %q", name, inputs, problem, c.inputs, c.problem)
			}
		}
	})
}

func TestToolSchemaTooLarge(t *testing.T) {
	t.Parallel()
	const tooLarge = "its inputs are described in more than 16 KiB"
	s := &Session{redact: redactor("")}
	// sized is a schema of n bytes when compacted, with one input. A < is one
	// byte there, and not the six of \u003c.
	sized := func(n int) string {
		const head, tail = `{"properties":{"a":{"description":"`, `","type":"string"}}}`
		return head + strings.Repeat("<", n-len(head)-len(tail)) + tail
	}
	spaced := func(schema string) string {
		var out bytes.Buffer
		if err := json.Indent(&out, []byte(schema), "  ", "    "); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for name, c := range map[string]struct {
		schema, problem string
	}{
		"16 KiB":            {sized(16 << 10), ""},
		"16 KiB and spaces": {spaced(sized(16 << 10)), ""}, // as a database gives it back
		"one byte more":     {sized(16<<10 + 1), tooLarge},
	} {
		tool, _ := s.tool(wireTool{Name: "t", InputSchema: json.RawMessage(c.schema)})
		inputs, problem := ParseSchema(json.RawMessage(c.schema))
		if tool.Problem != c.problem || problem != c.problem {
			t.Errorf("%s: problem %q and %q, want %q", name, tool.Problem, problem, c.problem)
		}
		// The page still shows the inputs of a tool that is too large.
		if len(tool.Inputs) != 1 || len(inputs) != 1 {
			t.Errorf("%s: inputs %+v and %+v", name, tool.Inputs, inputs)
		}
	}

	// An older problem of a tool stays the one that is shown.
	large := json.RawMessage(sized(16<<10 + 1))
	destructive := wireTool{Name: "t", InputSchema: large}
	destructive.Annotations.DestructiveHint = true
	header := json.RawMessage(`{"x-mcp-header":"X","description":"` + strings.Repeat("a", 16<<10) + `"}`)
	for want, w := range map[string]wireTool{
		problemDestructive: destructive,
		problemName:        {Name: strings.Repeat("a", 201), InputSchema: large},
		problemHeader:      {Name: "t", InputSchema: header},
	} {
		if tool, _ := s.tool(w); tool.Problem != want {
			t.Errorf("problem %q, want %q", tool.Problem, want)
		}
	}
}
