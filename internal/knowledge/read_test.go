package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

var readTime = time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)

func reader(now func() time.Time) *Reader {
	return &Reader{MCP: mcp.NewClient("test"), Now: now}
}

// pageSource is a source whose tool getPage reads https://<id>.example/d/{id}.
func pageSource(id, url string) Source {
	return Source{ID: id, Name: "Source " + id, URL: url, HeaderName: "Authorization", Tools: []Tool{{
		Name: "getPage", Patterns: []string{"https://" + id + ".example/d/{id}"},
		Inputs: map[string]Input{"id": {Text: "{id}", Type: "integer"}},
	}}}
}

// count returns how often each method came.
func count(s *mcptest.Server) map[string]int {
	n := map[string]int{}
	for _, r := range s.Requests() {
		n[r.Method]++
	}
	return n
}

func TestRead(t *testing.T) {
	t.Parallel()
	const cut = "[The rest of this document was cut.]"
	// An older server has a session, so the test sees it open and close.
	docs := &mcptest.Server{Older: true, Token: "Bearer right", Tools: []mcptest.Tool{{
		Name: "getPage",
		Text: func(args map[string]any) (string, bool) {
			switch args["id"] { // the number of the link, as a JSON number
			case 1.0:
				return "page\x00one", false
			case 2.0:
				return strings.Repeat("é", 10001), false
			}
			return "no page " + strings.Repeat("x", 300), true
		},
	}}}
	locked := &mcptest.Server{Current: true, Token: "Bearer right"}
	closed := &mcptest.Server{}

	a, b, c := pageSource("a", docs.Start(t)), pageSource("b", locked.Start(t)), pageSource("c", closed.Start(t))
	a.HeaderValue, b.HeaderValue = "Bearer right", "Bearer wrong"
	c.HeaderBroken = true
	p := NewPlan([]string{
		"https://a.example/d/1", "https://b.example/d/1", "https://a.example/d/2",
		"https://c.example/d/1", "https://a.example/d/3",
	}, []Source{a, b, c}, nil)
	if p.Reads() != 5 {
		t.Fatalf("reads = %d", p.Reads())
	}
	got := reader(func() time.Time { return readTime }).Read(t.Context(), p)

	row := func(source, id string, result Result, chars int, reason string) Row {
		return Row{
			Link: "https://" + source + ".example/d/" + id, SourceID: source, Source: "Source " + source,
			Tool: "getPage", Name: id, Result: result, Chars: chars, Reason: reason, ReadAt: readTime,
		}
	}
	long := p.Rows()[4].Reason
	if !strings.HasPrefix(long, "the server said: no page x") || len(long) != len("the server said: ")+200 {
		t.Errorf("a tool error: %q", long)
	}
	want := []Row{
		row("a", "1", ResultRead, 8, ""),
		row("b", "1", ResultFailed, 0, "the server refused the header value (HTTP 401)"),
		row("a", "2", ResultRead, 10000, ""),
		row("c", "1", ResultFailed, 0, "type the header value again"),
		row("a", "3", ResultFailed, 0, long),
	}
	if rows := p.Rows(); !slices.Equal(rows, want) {
		t.Errorf("rows = %+v\nwant %+v", rows, want)
	}
	wantDocs := []Doc{
		{Row: want[0], Text: "page\uFFFDone"},
		{Row: want[2], Text: strings.Repeat("é", 10000) + "\n\n" + cut},
	}
	if !slices.Equal(got, wantDocs) {
		t.Errorf("docs = %d, %+v", len(got), got)
	}
	if n := count(docs); n["initialize"] != 1 || n["tools/call"] != 3 || n[http.MethodDelete] != 1 {
		t.Errorf("one session for one source, and closed: %v", n)
	}
	if n := closed.Requests(); len(n) != 0 {
		t.Errorf("a header value that can't be opened: %d requests", len(n))
	}

	// A current server wants some arguments as headers too.
	current := &mcptest.Server{Current: true, Tools: []mcptest.Tool{{
		Name: "getPage", Text: func(map[string]any) (string, bool) { return "text", false },
	}}}
	d := pageSource("d", current.Start(t))
	d.Tools[0].Inputs = map[string]Input{
		"id":    {Text: "{id}", Type: "integer", Header: "Page"},
		"site":  {Text: "main", Type: "string", Header: "Site"},
		"draft": {Text: "false", Type: "boolean", Header: "Draft"},
	}
	p = NewPlan([]string{"https://d.example/d/7"}, []Source{d}, nil)
	if got := reader(nil).Read(t.Context(), p); len(got) != 1 || got[0].Row.ReadAt.IsZero() {
		t.Fatalf("docs = %+v, rows = %+v", got, p.Rows())
	}
	call := current.Requests()[len(current.Requests())-1]
	for name, value := range map[string]string{"Mcp-Param-Page": "7", "Mcp-Param-Site": "main", "Mcp-Param-Draft": "false"} {
		if call.Header.Get(name) != value {
			t.Errorf("header %s = %q, want %q", name, call.Header.Get(name), value)
		}
	}
	var sent struct {
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(call.Params, &sent); err != nil || sent.Arguments["id"] != 7.0 ||
		sent.Arguments["site"] != "main" || sent.Arguments["draft"] != false {
		t.Errorf("arguments = %v, %v", sent.Arguments, err)
	}
}

func TestReadRedacts(t *testing.T) {
	t.Parallel()
	const value, secret = "Bearer s3cret-token", "s3cret-token"
	// The server repeats what it got, also where a cut would leave half of it.
	fake := &mcptest.Server{Current: true, Token: value, Tools: []mcptest.Tool{{
		Name: "getPage",
		Text: func(args map[string]any) (string, bool) {
			if args["id"] == 1.0 {
				return value + " " + secret + strings.Repeat("x", 9962) + value, false
			}
			return "you sent " + value + " " + strings.Repeat("x", 160) + secret, true
		},
	}}}
	a := pageSource("a", fake.Start(t))
	a.HeaderValue = value
	p := NewPlan([]string{"https://a.example/d/1", "https://a.example/d/2"}, []Source{a}, nil)
	docs := reader(nil).Read(t.Context(), p)

	rows := p.Rows()
	if len(docs) != 1 || rows[0].Result != ResultRead || rows[1].Result != ResultFailed ||
		!strings.Contains(docs[0].Text, "[REDACTED]") || !strings.Contains(rows[1].Reason, "[REDACTED]") {
		t.Fatalf("rows = %+v, %d docs", rows, len(docs))
	}
	// No part of the secret: a cut must not leave the start of it.
	all := fmt.Sprintf("%+v %+v %s", rows, docs, File(docs))
	if strings.Contains(all, "s3c") {
		t.Errorf("the header value got out: %s", all)
	}
}

// A key that Redact knows is gone before the text is cut, so no part of it is
// left at the end of a long doc. Its characters are not counted.
func TestReadRedactsBeforeTheCut(t *testing.T) {
	t.Parallel()
	const key = "not-a-real-key-example"
	fake := &mcptest.Server{Current: true, Tools: []mcptest.Tool{{
		Name: "getPage",
		Text: func(map[string]any) (string, bool) { return strings.Repeat("x", 9990) + key + "yy", false },
	}}}
	p := NewPlan([]string{"https://a.example/d/1"}, []Source{pageSource("a", fake.Start(t))}, nil)
	r := reader(nil)
	r.Redact = func(s string) string { return strings.ReplaceAll(s, key, "***") }
	docs := r.Read(t.Context(), p)

	if want := strings.Repeat("x", 9990) + "***yy"; len(docs) != 1 || docs[0].Text != want || docs[0].Row.Chars != len(want) {
		t.Fatalf("rows = %+v, %d docs; want the text without the key", p.Rows(), len(docs))
	}
}

// hold waits until the client gives up, and never for long.
func hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
}

func TestReadDeadline(t *testing.T) {
	t.Parallel()
	// One server never answers at all, and one only never answers a call.
	silent := &mcptest.Server{Answer: func(_ http.ResponseWriter, r *http.Request) bool {
		hold(r)
		return true
	}}
	stuck := &mcptest.Server{Current: true, Answer: func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Mcp-Method") != "tools/call" {
			return false
		}
		hold(r)
		return true
	}}
	sources := []Source{pageSource("a", silent.Start(t)), pageSource("b", stuck.Start(t))}
	const short = 50 * time.Millisecond
	for name, c := range map[string]struct {
		limit, caller time.Duration // caller: the deadline of the caller, 0 for none
		reason        string
	}{
		"the caller ends first":        {caller: short, reason: "not read: the 60-second limit was reached"},
		"the caller ends before Limit": {limit: 30 * time.Second, caller: short, reason: "not read: the 30-second limit was reached"},
		"Limit is the deadline":        {limit: short, reason: "not read: the 0.05-second limit was reached"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if c.caller != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, c.caller)
				defer cancel()
			}
			p := NewPlan([]string{"https://a.example/d/1", "https://b.example/d/1"}, sources, nil)
			r := reader(func() time.Time { return readTime })
			r.Limit = c.limit
			if got := r.Read(ctx, p); len(got) != 0 {
				t.Errorf("docs = %+v", got)
			}
			for _, row := range p.Rows() {
				if row.Result != ResultFailed || row.Reason != c.reason || row.ReadAt != readTime {
					t.Errorf("row = %+v", row)
				}
			}
		})
	}
}

func TestReadPanics(t *testing.T) {
	t.Parallel()
	fake := &mcptest.Server{Current: true, Tools: []mcptest.Tool{{
		Name: "getPage", Text: func(map[string]any) (string, bool) { return "text", false },
	}}}
	const reason = "pergent.sh had an internal error"
	p := NewPlan([]string{"https://a.example/d/1", "https://a.example/d/2"},
		[]Source{pageSource("a", fake.Start(t))}, nil)
	var calls atomic.Int32
	got := reader(func() time.Time {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return readTime
	}).Read(t.Context(), p)
	var failed, read int
	for _, r := range p.Rows() {
		switch {
		case r.Result == ResultFailed && r.Reason == reason && r.Chars == 0:
			failed++
		case r.Result == ResultRead:
			read++
		}
	}
	if failed != 1 || read != 1 || len(got) != 1 || got[0].Row.Result != ResultRead {
		t.Errorf("one panic: rows = %+v, docs = %+v", p.Rows(), got)
	}

	// A panic before any call, on the path that opens no session.
	broken := pageSource("b", "")
	broken.HeaderBroken = true
	p = NewPlan([]string{"https://b.example/d/1", "https://b.example/d/2"}, []Source{broken}, nil)
	got = reader(func() time.Time { panic("boom") }).Read(t.Context(), p)
	for _, r := range p.Rows() {
		if r.Result != ResultFailed || r.Reason != reason {
			t.Errorf("row = %+v", r)
		}
	}
	if len(got) != 0 {
		t.Errorf("docs = %+v", got)
	}
}

func TestFile(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	got := string(File([]Doc{{Row: Row{Name: "PROJ-1", Source: "Jira", Tool: "getIssue",
		Link: "https://a.example/browse/PROJ-1", ReadAt: at}, Text: "Retry 3 times."}}))
	want := `# Documents linked from this change's description

## PROJ-1

Source: Jira
Tool: getIssue
Link: https://a.example/browse/PROJ-1
Read: 2026-12-24 09:30 UTC

Retry 3 times.
`
	if got != want || File(nil) != nil {
		t.Errorf("File =\n%s", got)
	}
	// Each doc is its own section, and the time is shown in UTC.
	two := string(File([]Doc{
		{Row: Row{Name: "a", ReadAt: at}, Text: "one\n\n"},
		{Row: Row{Name: "b", ReadAt: at.In(time.FixedZone("x", 3600))}, Text: "two"},
	}))
	if !strings.Contains(two, "\n\none\n\n## b\n\n") || !strings.HasSuffix(two, "Read: 2026-12-24 09:30 UTC\n\ntwo\n") {
		t.Errorf("two docs =\n%s", two)
	}
}
