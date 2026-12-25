package knowledge

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// readRow is the row of a doc of an earlier review.
func readRow(key string, result Result) Row {
	r := issueRow(key, result, 1)
	r.Name, r.Reason, r.ReadAt = "Doc "+key, "why "+key, readTime.Add(-time.Hour)
	return r
}

func TestRepeat(t *testing.T) {
	t.Parallel()
	// again is the row of the same doc now.
	again := func(key string) Row {
		r := readRow(key, ResultRead)
		r.Chars, r.ReadAt = len("Text of "+key), readTime
		return r
	}
	failed := func(r Row, reason string) Row {
		r.Result, r.Reason, r.Chars, r.ReadAt = ResultFailed, reason, 0, readTime
		return r
	}
	other := func(change func(*Row)) Row {
		r := readRow("A-3", ResultRead)
		change(&r)
		return r
	}
	gone := other(func(r *Row) { r.Tool = "getPage" })
	removed := other(func(r *Row) { r.SourceID = "" })
	changed := other(func(r *Row) { r.Arguments = `{"id":"A-3"}` })

	for name, c := range map[string]struct {
		docs  []Row
		rows  []Row
		calls int
		note  string
	}{
		"all work": {docs: []Row{readRow("A-1", ResultRead), readRow("A-2", ResultDropped)},
			rows: []Row{again("A-1"), again("A-2")}, calls: 2, note: "Same docs as the review before, read again"},
		"one fails": {docs: []Row{readRow("GONE-1", ResultRead), readRow("A-2", ResultRead)},
			rows: []Row{failed(readRow("GONE-1", ResultRead), "the server said: no such issue"), again("A-2")}, calls: 2},
		"a tool, a source and an input are gone": {docs: []Row{gone, readRow("A-1", ResultRead), removed, changed},
			rows: []Row{failed(gone, "this tool is off now"), again("A-1"), failed(removed, "this tool is off now"),
				failed(changed, `the tool has no input "id"`)}, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t)
			got := e.lookup.Repeat(t.Context(), c.docs, offer(t, e.source))

			var docs []Doc
			for _, r := range c.rows {
				if r.Result == ResultRead {
					docs = append(docs, Doc{Row: r, Text: "Text of " + strings.TrimPrefix(r.Name, "Doc ")})
				}
			}
			if !slices.Equal(got.Rows, c.rows) || !slices.Equal(got.Docs, docs) {
				t.Errorf("rows = %+v\nwant %+v\ndocs = %+v", got.Rows, c.rows, got.Docs)
			}
			if got.Note != c.note || got.Ended != (c.note != "") || got.Asked || got.Usage != used(0) || e.model.requests() != 0 {
				t.Errorf("outcome = %+v", got)
			}
			if n := count(e.docs); n["tools/call"] != c.calls || n["initialize"] != 1 {
				t.Errorf("requests to the source: %v", n)
			}
		})
	}
}

// The docs that were read before the limit stay: the model chose them earlier.
func TestRepeatTimeLimit(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		docs []Row
		read int
		note string
	}{
		"one was read":  {[]Row{readRow("A-1", ResultRead), readRow("A-2", ResultRead)}, 1, ""},
		"none was read": {[]Row{readRow("A-2", ResultRead)}, 0, "No doc was read: the 120-second limit was reached"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLookup(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := make(chan struct{}) // closed when A-1 was read
			e.lookup.Redact = func(s string) string {
				if s == "Text of A-1" {
					close(first)
				}
				return s
			}
			e.docs.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if !strings.Contains(string(body), "A-2") {
					return false
				}
				if c.read == 1 {
					select {
					case <-first:
					case <-time.After(5 * time.Second):
					}
				}
				cancel()
				hold(r)
				return true
			}
			got := e.lookup.Repeat(ctx, c.docs, offer(t, e.source))
			last := got.Rows[len(got.Rows)-1]
			if len(got.Docs) != c.read || got.Note != c.note || got.Ended || last.Result != ResultFailed ||
				last.Reason != "not finished in time" || last.Name != "Doc A-2" {
				t.Errorf("outcome = %+v", got)
			}
		})
	}
}

func TestRepeatPanics(t *testing.T) {
	t.Parallel()
	e := newLookup(t)
	e.lookup.Redact = func(s string) string {
		if s == "Text of A-2" {
			panic("boom")
		}
		return s
	}
	off := readRow("A-3", ResultRead)
	off.Tool = "getPage"
	got := e.lookup.Repeat(t.Context(), []Row{off, readRow("A-1", ResultRead), readRow("A-2", ResultRead)}, offer(t, e.source))

	// The review gets no doc, so no row says that it read one.
	off.Result, off.Reason, off.Chars, off.ReadAt = ResultFailed, "this tool is off now", 0, readTime
	worked, failed := issueRow("A-1", Searched, len("Text of A-1")), issueRow("A-2", ResultFailed, 0)
	worked.Name, failed.Name = "Doc A-1", "Doc A-2"
	failed.Reason, failed.ReadAt = "pergent.sh had an internal error", time.Time{}
	if !slices.Equal(got.Rows, []Row{off, worked, failed}) || got.Note != NoteInternal || got.Ended || len(got.Docs) != 0 {
		t.Errorf("outcome = %+v", got)
	}
}

func TestRepeatable(t *testing.T) {
	t.Parallel()
	read, dropped := readRow("A-1", ResultRead), readRow("A-2", ResultDropped)
	searched, failed := readRow("A-3", Searched), readRow("A-4", ResultFailed)
	redacted := readRow("A-5", ResultRead)
	redacted.Redacted = true
	hidden := redacted // a search is never repeated, so its arguments don't matter
	hidden.Result = Searched
	old := Row{Link: "https://docs.example.com/d/1", SourceID: "s1", Source: "Jira", Tool: "getIssue", Result: ResultRead}
	for name, c := range map[string]struct {
		rows, docs []Row
		ok         bool
	}{
		"read, searched and dropped": {[]Row{read, searched, dropped, failed, hidden}, []Row{read, dropped}, true},
		"one is redacted":            {[]Row{read, redacted}, []Row{read}, false},
		"one is old":                 {[]Row{old, read}, []Row{read}, false},
		"only a search":              {[]Row{searched}, nil, true},
		"none":                       {nil, nil, true},
	} {
		docs, ok := Repeatable(c.rows)
		if !slices.Equal(docs, c.docs) || ok != c.ok {
			t.Errorf("%s: %+v, %v", name, docs, ok)
		}
	}
}
