package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/jsonlist"
)

const (
	// maxTools is the most items of one list, the ones that can't be read too.
	maxTools = 1000
	// maxPages stops a list of empty pages, each with a new cursor.
	maxPages = 1000
	// maxList is the most bytes of all pages of one list. Each page has its own
	// limit, and this one stops many large pages.
	maxList = 8 << 20

	// The most characters of a server's texts. A source stores them, and they
	// are loaded with it, so they are cut where they enter. A name is sent back
	// to the server as it is: a longer one is a Problem.
	maxName             = 200 // also of a version
	maxType             = 20  // of the type of an input: the known ones have at most 7
	maxInstructions     = 2000
	maxToolDescription  = 1000
	maxInputDescription = 500
	maxInputs           = 100
	// maxSchema is the most bytes of a tool's compacted input schema,
	// maxSchemaDepth the most objects and lists inside one another, and
	// maxNumber the most characters of a number in it.
	maxSchema      = 16 << 10
	maxSchemaDepth = 100
	// maxRawSchema is the most bytes of a schema that is decoded, without its
	// spaces. Escapes are the longest thing that the cleaning makes shorter, 6
	// bytes to 1, so a larger one is over maxSchema too.
	maxRawSchema = 8 * maxSchema
	maxNumber    = 400

	headerKey          = "x-mcp-header"
	problemHeader      = "pergent.sh can't send this tool's inputs (x-mcp-header)"
	problemInput       = "pergent.sh can't send this tool's inputs"
	problemDestructive = "this tool can change or delete data"
	problemName        = "this tool's name has more than 200 characters"
	problemInputs      = "this tool has more than 100 inputs"
	problemInputName   = "this tool has an input name of more than 200 characters"
	problemSchema      = "its inputs are described in more than 16 KiB"
	problemNotValid    = "its input schema is not valid"
)

// Tool is one tool of a server.
type Tool struct {
	Name, Description string
	// ReadOnly and Destructive are the server's hints, true only when it says
	// so.
	ReadOnly, Destructive bool
	// Schema is the input schema, compacted: an object, {} when the server gave
	// none.
	Schema  json.RawMessage
	Inputs  []Input // by name
	Problem string  // why the tool can't be offered, or empty
}

// Input is one input of a tool.
type Input struct {
	Name, Type, Description string
	Required                bool
	Header                  string // its x-mcp-header name
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    bool `json:"readOnlyHint"`
		DestructiveHint bool `json:"destructiveHint"`
	} `json:"annotations"`
}

// Tools lists the tools of the server. A tool that can't be read is left out. A
// list that does not end within 1,000 tools, 1,000 pages and 8 MiB is an error:
// nobody would see that a part of it is missing.
func (s *Session) Tools(ctx context.Context) ([]Tool, error) {
	var tools []Tool
	cursor, size, count := "", 0, 0
	seen := map[string]bool{"": true} // no next cursor is the end too
	for pages := 1; ; pages++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		result, _, err := s.request(ctx, "tools/list", params, "", nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      json.RawMessage `json:"tools"`
			NextCursor string          `json:"nextCursor"`
		}
		if json.Unmarshal(result, &page) != nil || len(page.Tools) == 0 || string(page.Tools) == "null" {
			return nil, &failure{kind: notMCP, status: http.StatusOK}
		}
		// Each tool is decoded on its own: one bad tool is left out alone.
		err = jsonlist.Each(page.Tools, func(raw json.RawMessage) bool {
			if count++; count > maxTools {
				return false
			}
			var w wireTool
			if json.Unmarshal(raw, &w) != nil {
				return true
			}
			if t, ok := s.tool(w); ok {
				tools = append(tools, t)
			}
			return true
		})
		if err != nil {
			return nil, &failure{kind: notMCP, status: http.StatusOK}
		}
		cursor, size = page.NextCursor, size+len(result)
		switch {
		case count > maxTools:
			return nil, &failure{kind: longList, status: http.StatusOK}
		case seen[cursor]:
			return tools, nil
		case size > maxList || pages == maxPages:
			return nil, &failure{kind: longList, status: http.StatusOK}
		}
		seen[cursor] = true
	}
}

// property is what the client reads of the schema of one input.
type property struct {
	Type        json.RawMessage `json:"type"`
	Description string          `json:"description"`
	AnyOf       []struct {
		Type json.RawMessage `json:"type"`
	} `json:"anyOf"`
	Header json.RawMessage `json:"x-mcp-header"`
}

// jsonType is the type of the input that is not "null", from type (a name or a
// list) or from anyOf.
func (p property) jsonType() string {
	types := []json.RawMessage{p.Type}
	for _, a := range p.AnyOf {
		types = append(types, a.Type)
	}
	for _, raw := range types {
		var one string
		var list []string
		if json.Unmarshal(raw, &one) == nil {
			list = []string{one}
		} else {
			_ = json.Unmarshal(raw, &list)
		}
		for _, t := range list {
			if t != "" && t != "null" {
				return t
			}
		}
	}
	return ""
}

// tool is w as it leaves the package. It is false for a tool whose name can't
// be shown as it is, because it could not be called by the shown name. A name
// that is too long is cut, but only for a tool with a Problem. Such a tool has
// only its first 100 inputs.
func (s *Session) tool(w wireTool) (Tool, bool) {
	t := Tool{
		Name: Shorten(s.plain(w.Name, ""), maxName), Description: Shorten(s.plain(w.Description, "\n\t"), maxToolDescription),
		ReadOnly: w.Annotations.ReadOnlyHint, Destructive: w.Annotations.DestructiveHint,
	}
	if t.Name == "" || !s.shown(w.Name) {
		return Tool{}, false
	}
	var problem string
	t.Schema, t.Inputs, problem = s.parseSchema(w.InputSchema)
	switch {
	case t.Destructive:
		t.Problem = problemDestructive
	case utf8.RuneCountInString(w.Name) > maxName:
		t.Problem = problemName
	default:
		t.Problem = problem
	}
	return t, true
}

// ParseSchema reads the input schema of a tool: its first 100 inputs, by name,
// and why a tool with this schema can't be offered, or "". Any text can be
// given to it.
func ParseSchema(schema json.RawMessage) (inputs []Input, problem string) {
	_, inputs, problem = (&Session{redact: Redactor("")}).parseSchema(schema)
	return inputs, problem
}

// parseSchema is ParseSchema for the schema as the server wrote it, and also
// returns the schema as it leaves the package. Of a schema over maxRawSchema it
// gives no input: decoded, a server's list of tiny items can take 50 times its
// bytes.
func (s *Session) parseSchema(raw json.RawMessage) (clean json.RawMessage, inputs []Input, problem string) {
	if len(raw) > maxRawSchema {
		var compact bytes.Buffer
		if json.Compact(&compact, raw) == nil && compact.Len() > maxRawSchema {
			return json.RawMessage("{}"), nil, problemSchema
		}
	}
	// A schema that is not as expected gives the parts that can be read.
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	_ = json.Unmarshal(raw, &schema)
	// The check comes first: the cleaning changes the lists of the tree.
	tree, decoded := decodeSchema(raw)
	valid := decoded && validSchema(tree)
	clean = s.cleanSchema(tree)
	headers := map[string]bool{}
	badInput, longInput, badHeader := false, false, false
	names := slices.Sorted(maps.Keys(schema.Properties))
	for _, name := range names[:min(len(names), maxInputs)] {
		var p property
		_ = json.Unmarshal(schema.Properties[name], &p) // a schema may be just true
		in := Input{
			Name: Shorten(s.plain(name, ""), maxName), Type: Shorten(s.plain(p.jsonType(), ""), maxType),
			Description: Shorten(s.plain(p.Description, "\n\t"), maxInputDescription), Required: slices.Contains(schema.Required, name),
		}
		// The server knows the input by its own name only.
		badInput = badInput || !s.shown(name)
		longInput = longInput || utf8.RuneCountInString(name) > maxName
		if p.Header != nil {
			var header string
			_ = json.Unmarshal(p.Header, &header)
			key := strings.ToLower(header)
			sendable := in.Type == "string" || in.Type == "integer" || in.Type == "boolean"
			if !sendable || !isToken(header) || len(header) > maxName || s.plain(header, "") != header || headers[key] {
				badHeader = true
			} else {
				in.Header, headers[key] = header, true
			}
		}
		inputs = append(inputs, in)
	}
	switch {
	case len(names) > maxInputs:
		problem = problemInputs
	case longInput:
		problem = problemInputName
	case badInput:
		problem = problemInput
	case badHeader || nestedHeader(raw):
		problem = problemHeader
	case !valid:
		problem = problemNotValid
	case len(clean) > maxSchema:
		problem = problemSchema
	}
	return clean, inputs, problem
}

// decodeSchema is raw as a tree, with each number as it is written. The tree
// of a schema that is missing or null is nil. ok is false for a broken one.
func decodeSchema(raw json.RawMessage) (tree any, ok bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if !json.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&tree)
	return tree, err == nil
}

// validSchema reports whether a later step can use a decoded schema: it is
// missing, or an object whose properties and required have the shape that JSON
// Schema gives them, and a database can store it.
func validSchema(node any) bool {
	if node == nil {
		return true
	}
	root, ok := node.(map[string]any)
	if !ok {
		return false
	}
	if below := root["properties"]; below != nil {
		properties, ok := below.(map[string]any)
		if !ok {
			return false
		}
		for _, p := range properties {
			switch p.(type) {
			case map[string]any, bool:
			default:
				return false
			}
		}
	}
	if below := root["required"]; below != nil {
		names, ok := below.([]any)
		if !ok || slices.ContainsFunc(names, func(name any) bool { _, ok := name.(string); return !ok }) {
			return false
		}
	}
	return storable(root, maxSchemaDepth)
}

// storable reports whether a database can store a decoded JSON value: no text
// or name in it holds U+0000, no number is too large for a float64 or too long,
// and it has at most levels objects and lists inside one another.
func storable(node any, levels int) bool {
	switch node := node.(type) {
	case string:
		return !strings.ContainsRune(node, 0)
	case json.Number:
		_, err := node.Float64()
		return len(node) <= maxNumber && err == nil
	case map[string]any:
		if levels == 0 {
			return false
		}
		for name, below := range node {
			if !storable(name, 0) || !storable(below, levels-1) {
				return false
			}
		}
	case []any:
		return levels > 0 && !slices.ContainsFunc(node, func(below any) bool { return !storable(below, levels-1) })
	}
	return true
}

// cleanSchema is a decoded schema as it leaves the package: a compacted object
// with every text made safe, so that a database can store it, and with each
// name of an object once, in sorted order. It is {} for a schema that is missing
// or is not an object.
func (s *Session) cleanSchema(tree any) json.RawMessage {
	root, ok := tree.(map[string]any)
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if !ok || e.Encode(s.clean(root)) != nil {
		return json.RawMessage("{}")
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// clean is plain for every text of a decoded JSON value, the names in it too.
// So an enum text or nested name with a control character changes, on purpose.
func (s *Session) clean(node any) any {
	switch node := node.(type) {
	case string:
		return s.plain(node, "\n\t")
	case json.Number:
		if s.redact(node.String()) != node.String() {
			return s.redact(node.String())
		}
		// A database can't store a number such as 1e-1000000 as it is written.
		if f, err := node.Float64(); err == nil && f == 0 {
			return json.Number("0")
		}
	case map[string]any:
		out := make(map[string]any, len(node))
		// In order: of two names that become the same, the last one stays.
		for _, name := range slices.Sorted(maps.Keys(node)) {
			out[s.plain(name, "")] = s.clean(node[name])
		}
		return out
	case []any:
		for i := range node {
			node[i] = s.clean(node[i])
		}
	}
	return node
}

// isToken reports whether s can be a part of a header name.
func isToken(s string) bool {
	return s != "" && strings.Trim(s, "!#$%&'*+-.^_`|~0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
}

// nestedHeader reports an x-mcp-header anywhere but on an input at the top
// level.
func nestedHeader(schema json.RawMessage) bool {
	var root map[string]any
	_ = json.Unmarshal(schema, &root)
	for key, below := range root {
		inputs, ok := below.(map[string]any)
		if key != "properties" || !ok {
			if holdsHeader(map[string]any{key: below}) {
				return true
			}
			continue
		}
		for _, input := range inputs {
			fields, _ := input.(map[string]any)
			for field, v := range fields {
				if field != headerKey && holdsHeader(map[string]any{field: v}) {
					return true
				}
			}
		}
	}
	return false
}

// holdsHeader reports whether a part of a schema holds x-mcp-header at any
// depth.
func holdsHeader(node any) bool {
	switch node := node.(type) {
	case map[string]any:
		for key, below := range node {
			if key == headerKey {
				return true
			}
			switch key {
			case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
				// The keys below are names that the server chose, not keywords.
				if named, ok := below.(map[string]any); ok {
					below = slices.Collect(maps.Values(named))
				}
			}
			if holdsHeader(below) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(node, holdsHeader)
	}
	return false
}

// Call calls a tool and returns its text: the text parts of the answer, and of
// the resources in it, with a blank line between them. headers holds the
// arguments that a current server also wants as headers, by their
// x-mcp-header names.
func (s *Session) Call(ctx context.Context, tool string, args map[string]json.RawMessage, headers map[string]string) (string, error) {
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	result, _, err := s.request(ctx, "tools/call", map[string]any{"name": tool, "arguments": args}, tool, headers)
	if err != nil {
		return "", err
	}
	var out struct {
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"isError"`
	}
	type part struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Resource struct {
			Text string `json:"text"`
		} `json:"resource"`
	}
	bad := json.Unmarshal(result, &out) != nil
	// Only the texts are kept: they are never larger than the answer.
	var parts []string
	err = jsonlist.Each(out.Content, func(p part) bool {
		switch {
		case p.Type == "text" && p.Text != "":
			parts = append(parts, p.Text)
		case p.Type == "resource" && p.Resource.Text != "":
			parts = append(parts, p.Resource.Text)
		}
		return true
	})
	if bad || err != nil {
		return "", &failure{kind: notMCP, status: http.StatusOK}
	}
	text := s.redact(strings.Join(parts, "\n\n"))
	switch {
	case out.IsError:
		if text == "" {
			text = "the tool failed"
		}
		return "", &failure{kind: serverSaid, status: http.StatusOK, detail: s.oneLine(text)}
	case text == "":
		return "", &failure{kind: noText, status: http.StatusOK}
	}
	return text, nil
}
