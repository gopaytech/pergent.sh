package knowledge

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

func TestInputValue(t *testing.T) {
	t.Parallel()
	const link = "https://a.example/browse/PROJ-1"
	e := func(n int) string { return strings.Repeat("é", n) }
	values := map[string]string{"key": "PROJ-1", "id": "42", "list": `["a"]`, "long": e(5000)}
	// An error quotes 80 characters of a value at most.
	cut := `"` + e(79) + `…"`
	const needsList = `this input needs JSON text, such as ["a", "b"]`
	const needsObject = `this input needs JSON text, such as {"a": 1}`
	for _, c := range []struct{ text, typ, want, fail string }{
		{text: "{url}", typ: "string", want: `"https://a.example/browse/PROJ-1"`},
		{text: "{key}", typ: "string", want: `"PROJ-1"`},
		{text: "{id}", typ: "integer", want: `42`},
		{text: "007", typ: "integer", want: `7`},
		{text: "{key}", typ: "integer", fail: `"PROJ-1" is not a whole number`},
		{text: "1.5", typ: "integer", fail: `"1.5" is not a whole number`},
		{text: "true", typ: "boolean", want: `true`},
		{text: "false", typ: "boolean", want: `false`},
		{text: "yes", typ: "boolean", fail: `"yes" is not true or false`},
		{text: "1.5", typ: "number", want: `1.5`},
		{text: "-2e3", typ: "number", want: `-2e3`},
		{text: "null", typ: "number", fail: `"null" is not a number`},
		{text: "NaN", typ: "number", fail: `"NaN" is not a number`},
		{text: `["a"]`, typ: "array", want: `["a"]`},
		{text: `{"a":1}`, typ: "object", want: `{"a":1}`},
		{text: "a, b", typ: "array", fail: needsList},
		{text: `{"a":1}`, typ: "array", fail: needsList},
		{text: `["a"`, typ: "array", fail: needsList},
		{text: `["a"]`, typ: "object", fail: needsObject},
		// A link never gives the shape of an argument.
		{text: "{list}", typ: "array", fail: needsList},
		{text: `{"a":1}`, typ: "string", want: `"{\"a\":1}"`},
		{text: "{ key }", typ: "string", want: `"{ key }"`},
		{text: "x-{key}", typ: "string", want: `"x-{key}"`},
		{text: "plain", typ: "", want: `"plain"`},
		{text: "{page}", typ: "string", fail: `the link has no {page}`},
		{text: e(80), typ: "integer", fail: `"` + e(80) + `" is not a whole number`},
		{text: e(81), typ: "integer", fail: cut + " is not a whole number"},
		{text: "{long}", typ: "number", fail: cut + " is not a number"},
		{text: "{long}", typ: "boolean", fail: cut + " is not true or false"},
	} {
		got, err := Input{Text: c.text, Type: c.typ}.Value(link, values)
		fail := ""
		if err != nil {
			fail = err.Error()
		}
		if string(got) != c.want || fail != c.fail {
			t.Errorf("%s as %q: %s, %q; want %s, %q", c.text, c.typ, got, fail, c.want, c.fail)
		}
	}
}

func TestOffer(t *testing.T) {
	t.Parallel()
	server := func() mcp.Tool {
		return mcp.Tool{
			Name: "getIssue", Description: "Reads one issue.", ReadOnly: true,
			Inputs: []mcp.Input{
				{Name: "cloudId", Type: "string", Required: true, Header: "Cloud"},
				{Name: "expand", Type: "boolean"},
				{Name: "format", Type: "string"},
				{Name: "issue", Type: "string", Required: true},
			},
		}
	}
	typed := func() Tool {
		return Tool{
			Name: "getIssue", Description: "from the browser",
			Patterns: []string{" https://a.example/browse/{key} ", ""},
			Inputs: map[string]Input{
				"cloudId": {Text: "c-1", Type: "number", Header: "Other"},
				"issue":   {Text: "{key}"},
				"format":  {Text: ""},
				"gone":    {Text: ""},
			},
		}
	}
	stored := Tool{
		Name: "getIssue", Description: "Reads one issue.",
		Patterns: []string{"https://a.example/browse/{key}"},
		Inputs: map[string]Input{
			"cloudId": {Text: "c-1", Type: "string", Header: "Cloud"},
			"issue":   {Text: "{key}", Type: "string"},
		},
	}
	if got, err := Offer(typed(), server()); err != nil || !reflect.DeepEqual(got, stored) {
		t.Fatalf("Offer = %+v, %v; want %+v", got, err, stored)
	}

	ticked := typed()
	ticked.Checked = true
	writes := server()
	writes.ReadOnly = false
	if got, err := Offer(ticked, writes); err != nil || !got.Checked {
		t.Errorf("a ticked tool: %+v, %v", got, err)
	}
	whole := typed()
	whole.Inputs["issue"] = Input{Text: "{url}"}
	if _, err := Offer(whole, server()); err != nil {
		t.Errorf("{url} needs no placeholder: %v", err)
	}

	// A tab and a line end are part of a fixed value, and the space around a
	// pattern is cut off.
	lines := typed()
	lines.Patterns = []string{"\thttps://a.example/browse/{key}\r\n"}
	lines.Inputs["format"] = Input{Text: "a\tb\r\nc"}
	if got, err := Offer(lines, server()); err != nil || got.Inputs["format"].Text != "a\tb\r\nc" {
		t.Errorf("tabs and line ends: %+v, %v", got, err)
	}

	for name, c := range map[string]struct {
		tool   func(*Tool)
		server func(*mcp.Tool)
		want   string
	}{
		"no pattern":     {tool: func(t *Tool) { t.Patterns = nil }, want: "add a link pattern"},
		"blank patterns": {tool: func(t *Tool) { t.Patterns = []string{" ", ""} }, want: "add a link pattern"},
		"bad pattern":    {tool: func(t *Tool) { t.Patterns = []string{"https:///x"} }, want: "a link pattern needs a host"},
		"no required input": {tool: func(t *Tool) { delete(t.Inputs, "cloudId") },
			want: `the input "cloudId" needs a value`},
		"empty required input": {tool: func(t *Tool) { t.Inputs["cloudId"] = Input{} },
			want: `the input "cloudId" needs a value`},
		"a pattern without the name": {
			tool: func(t *Tool) { t.Patterns = append(t.Patterns, "https://a.example/wiki/{page}") },
			want: "the link pattern https://a.example/wiki/{page} has no {key}",
		},
		"unknown input": {tool: func(t *Tool) { t.Inputs["x"] = Input{Text: "1"} }, want: `the server has no input "x"`},
		"wrong fixed value": {tool: func(t *Tool) { t.Inputs["expand"] = Input{Text: "yes"} },
			want: `the input "expand": "yes" is not true or false`},
		"NUL in a pattern": {tool: func(t *Tool) { t.Patterns = []string{"https://a.example/\x00/{key}"} },
			want: "the link pattern has a control character"},
		"a tab in a pattern": {tool: func(t *Tool) { t.Patterns = []string{"https://a.example/\t/{key}"} },
			want: "the link pattern has a control character"},
		"NUL in a fixed value": {tool: func(t *Tool) { t.Inputs["cloudId"] = Input{Text: "c\x001"} },
			want: `the input "cloudId" has a control character`},
		"DEL in a fixed value": {tool: func(t *Tool) { t.Inputs["format"] = Input{Text: "a\x7f"} },
			want: `the input "format" has a control character`},
		// A link never gives the shape of an argument, so such a tool can't be saved.
		"a placeholder in an array": {
			tool:   func(t *Tool) { t.Inputs["filter"] = Input{Text: "{key}"} },
			server: func(s *mcp.Tool) { s.Inputs = append(s.Inputs, mcp.Input{Name: "filter", Type: "array"}) },
			want:   `the input "filter": this input needs JSON text, such as ["a", "b"]`,
		},
		"{url} in an object": {
			tool:   func(t *Tool) { t.Inputs["filter"] = Input{Text: "{url}"} },
			server: func(s *mcp.Tool) { s.Inputs = append(s.Inputs, mcp.Input{Name: "filter", Type: "object"}) },
			want:   `the input "filter": this input needs JSON text, such as {"a": 1}`,
		},
		"destructive": {server: func(s *mcp.Tool) { s.Destructive = true }, want: "this tool can change or delete data"},
		"a problem": {server: func(s *mcp.Tool) { s.Problem = "pergent.sh can't send this tool's inputs" },
			want: "pergent.sh can't send this tool's inputs"},
		"no read-only hint": {server: func(s *mcp.Tool) { s.ReadOnly = false },
			want: `tick "I checked that this tool only reads"`},
	} {
		tool, srv := typed(), server()
		tool.Inputs = maps.Clone(tool.Inputs)
		if c.tool != nil {
			c.tool(&tool)
		}
		if c.server != nil {
			c.server(&srv)
		}
		if _, err := Offer(tool, srv); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestDistinct(t *testing.T) {
	t.Parallel()
	issue := Tool{Name: "getIssue", Patterns: []string{
		"https://a.example/browse/{key}", "https://a.example/browse/*", "https://a.example/issues/{key}",
	}}
	page := Tool{Name: "getPage", Patterns: []string{"https://a.example/pages/{id}"}}
	if err := Distinct([]Tool{issue, page}); err != nil {
		t.Errorf("patterns of one tool may overlap: %v", err)
	}
	page.Patterns = append(page.Patterns, "https://a.example/issues/**")
	const want = `"getIssue" and "getPage" can read the same link`
	if err := Distinct([]Tool{issue, page}); err == nil || err.Error() != want {
		t.Errorf("Distinct = %v, want %q", err, want)
	}
}

func TestChoose(t *testing.T) {
	t.Parallel()
	const schema = `{"properties":{"filter":{"properties":{"tags":{"type":"array"}},"type":"object"}},"type":"object"}`
	// It reads no link and it takes a list: a model writes the arguments.
	search := mcp.Tool{
		Name: "search", Description: "Finds issues.", ReadOnly: true, Schema: json.RawMessage(schema),
		Inputs: []mcp.Input{{Name: "filter", Type: "object", Required: true}},
	}
	got, err := Choose(search, false)
	want := Tool{Name: "search", Description: "Finds issues.", Schema: json.RawMessage(schema)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Choose = %+v, %v; want %+v", got, err, want)
	}

	// v0.38.0 reads what is stored: it finds no pattern and reads no doc.
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Patterns    []string         `json:"patterns"`
		Inputs      map[string]Input `json:"inputs"`
		Checked     bool             `json:"checked"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.Name != "search" || old.Description != "Finds issues." ||
		len(old.Patterns) != 0 || len(old.Inputs) != 0 || old.Checked {
		t.Errorf("as v0.38.0 reads %s: %+v, %v", b, old, err)
	}

	writes := search
	writes.ReadOnly = false
	if got, err := Choose(writes, true); err != nil || !got.Checked {
		t.Errorf("a ticked tool: %+v, %v", got, err)
	}

	destructive, broken := search, search
	destructive.Destructive = true
	broken.Problem = "its inputs are described in more than 16 KiB"
	for name, c := range map[string]struct {
		tool    mcp.Tool
		checked bool
		want    string
	}{
		"destructive":       {destructive, true, "this tool can change or delete data"},
		"a problem":         {broken, true, "its inputs are described in more than 16 KiB"},
		"no read-only hint": {writes, false, `tick "I checked that this tool only reads"`},
	} {
		if got, err := Choose(c.tool, c.checked); err == nil || err.Error() != c.want || !reflect.DeepEqual(got, Tool{}) {
			t.Errorf("%s: %+v, %v; want %q", name, got, err, c.want)
		}
	}
}

func TestToolReady(t *testing.T) {
	t.Parallel()
	const v0380 = `{"name":"getIssue","description":"Reads one issue.","patterns":["https://a.example/browse/{key}"],` +
		`"inputs":{"issue":{"text":"{key}","type":"string"}}}`
	var old Tool
	if err := json.Unmarshal([]byte(v0380), &old); err != nil || len(old.Patterns) != 1 || old.Ready() {
		t.Errorf("a tool of v0.38.0: %+v, ready %v, %v", old, old.Ready(), err)
	}

	// A tool with no inputs has the schema {}, and is ready after a round trip.
	chosen, err := Choose(mcp.Tool{Name: "list", ReadOnly: true, Schema: json.RawMessage(`{}`)}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	var stored Tool
	if err := json.Unmarshal(b, &stored); err != nil || !stored.Ready() {
		t.Errorf("a stored tool %s: ready %v, %v", b, stored.Ready(), err)
	}
}
