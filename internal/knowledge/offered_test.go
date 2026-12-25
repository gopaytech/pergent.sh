package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestTooManyTools(t *testing.T) {
	t.Parallel()
	// tools returns n tools whose names and schemas have size bytes together
	// with the name and the description of their source.
	tools := func(n, size int) []Source {
		const schema = `{"type":"object"}`
		s := Source{ID: "s", Name: "S", Description: "About S"}
		for i := range n {
			tool := Tool{Name: fmt.Sprintf("tool%02d", i), Schema: json.RawMessage(schema)}
			size -= len(s.Name) + len(s.Description) + len(tool.Name) + len(schema)
			s.Tools = append(s.Tools, tool)
		}
		s.Tools[0].Description = strings.Repeat("x", max(size, 0))
		return []Source{s}
	}
	for name, c := range map[string]struct {
		sources []Source
		want    error
	}{
		"64 tools":             {tools(64, 0), nil},
		"65 tools":             {tools(65, 0), ErrTooManyTools},
		"128 KiB":              {tools(2, 128<<10), nil},
		"128 KiB and one byte": {tools(2, 128<<10+1), ErrTooManyTools},
	} {
		o, err := NewOffered(c.sources, nil)
		if !errors.Is(err, c.want) || o.Empty() != (c.want != nil) {
			t.Errorf("%s: %v, empty %v", name, err, o.Empty())
		}
	}
	if got := ErrTooManyTools.Error(); got != "Too many tools are on: switch some off" {
		t.Errorf("the note is %q", got)
	}
	// The database adds spaces to a schema: they don't count.
	spaced := tools(2, 128<<10)
	spaced[0].Tools[1].Schema = json.RawMessage(`{ "type" : "object" }`)
	if _, err := NewOffered(spaced, nil); err != nil {
		t.Errorf("spaces in a schema: %v", err)
	}
	// A tool that is off does not count.
	if _, err := NewOffered(tools(65, 0), Off{{Source: "s", Tool: "tool07"}: true}); err != nil {
		t.Errorf("one of 65 is off: %v", err)
	}
}

func TestOfferedSkipsOld(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(issueSchema)
	sources := []Source{
		{ID: "1", Name: "Old", Tools: []Tool{{Name: "old"}}},
		{ID: "2", Name: "New", Tools: []Tool{{Name: "old"}, {Name: "one", Schema: schema}, {Name: "two", Schema: schema}}},
		{ID: "3", Name: "Off", Tools: []Tool{{Name: "three", Schema: schema}}},
	}
	off := Off{{Source: "2", Tool: "one"}: true, {Source: "3"}: true}
	o, err := NewOffered(sources, off)
	if err != nil {
		t.Fatal(err)
	}
	tools := o.request()
	if len(tools) != 2 || tools[0].Name != "t1" || tools[0].Description != "Source: New\nTool: two" || tools[1].Name != "hand_over" {
		t.Errorf("tools = %+v", tools)
	}
	if o, err := NewOffered(sources[:1], nil); err != nil || !o.Empty() {
		t.Errorf("only old tools: empty %v, %v", o.Empty(), err)
	}
}

func TestOfferedKey(t *testing.T) {
	t.Parallel()
	base := Text{Title: "Retry", Description: "See PROJ-1", Branch: "retry"}
	source := func(change func(*Source)) Source {
		s := Source{ID: "1", Name: "Jira", Description: "Tickets", URL: "https://a.example", HeaderValue: docsHeader, Tools: []Tool{
			{Name: "getIssue", Description: "Reads", Schema: json.RawMessage(issueSchema)},
			{Name: "search", Description: "Finds", Schema: json.RawMessage(searchSchema)},
		}}
		if change != nil {
			change(&s)
		}
		return s
	}
	key := offer(t, source(nil)).Key(base)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(key) {
		t.Fatalf("key = %q", key)
	}
	for name, c := range map[string]struct {
		text   Text
		change func(*Source)
		off    Off
		same   bool
	}{
		"nothing":              {text: base, same: true},
		"the header value":     {text: base, change: func(s *Source) { s.HeaderValue = "Bearer new-example" }, same: true},
		"the address":          {text: base, change: func(s *Source) { s.URL = "https://b.example" }},
		"the source's ID":      {text: base, change: func(s *Source) { s.ID = "2" }},
		"spaces in a schema":   {text: base, change: func(s *Source) { s.Tools[1].Schema = json.RawMessage(" " + searchSchema) }, same: true},
		"a hidden comment":     {text: Text{Title: "Retry", Description: "See<!-- x -->PROJ-1", Branch: "retry"}, same: true},
		"the title":            {text: Text{Title: "Retry 2", Description: "See PROJ-1", Branch: "retry"}},
		"the description":      {text: Text{Title: "Retry", Description: "See PROJ-2", Branch: "retry"}},
		"the branch":           {text: Text{Title: "Retry", Description: "See PROJ-1", Branch: "retry-2"}},
		"a switch":             {text: base, off: Off{{Source: "1", Tool: "search"}: true}},
		"the source's words":   {text: base, change: func(s *Source) { s.Description = "Issues" }},
		"the source's name":    {text: base, change: func(s *Source) { s.Name = "Tracker" }},
		"a tool's description": {text: base, change: func(s *Source) { s.Tools[0].Description = "Gets" }},
		"a schema":             {text: base, change: func(s *Source) { s.Tools[0].Schema = json.RawMessage(searchSchema) }},
	} {
		o, err := NewOffered([]Source{source(c.change)}, c.off)
		if err != nil {
			t.Fatal(err)
		}
		if got := o.Key(c.text); (got == key) != c.same {
			t.Errorf("%s changed: the same key %v, want %v", name, got == key, c.same)
		}
	}
}
