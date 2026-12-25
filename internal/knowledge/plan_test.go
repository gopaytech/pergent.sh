package knowledge

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestNewPlan(t *testing.T) {
	t.Parallel()
	const h = "https://a.example"
	own := Source{ID: "1", Name: "Own", Tools: []Tool{
		{Name: "getIssue", Patterns: []string{h + "/browse/{key}"},
			Inputs: map[string]Input{"key": {Text: "{key}", Type: "string"}}},
		{Name: "getPage", Patterns: []string{h + "/pages/{id}"},
			Inputs: map[string]Input{"id": {Text: "{id}", Type: "integer"}}},
	}}
	global := Source{ID: "2", Name: "Global", Tools: []Tool{
		{Name: "getAny", Patterns: []string{h + "/**"},
			Inputs: map[string]Input{"url": {Text: "{url}", Type: "string"}}},
	}}
	issue := h + "/browse/PROJ-1"
	mine := Row{Link: issue, SourceID: "1", Source: "Own", Tool: "getIssue", Name: "PROJ-1"}
	theirs := Row{Link: issue, SourceID: "2", Source: "Global", Tool: "getAny", Name: "PROJ-1"}
	with := func(r Row, result Result, reason string) Row {
		r.Result, r.Reason = result, reason
		return r
	}
	// long returns a link of n characters. The é is 2 bytes and 1 character.
	long := func(n int) string { return h + "/x/" + strings.Repeat("é", n-len(h+"/x/")) }
	tooLong := "the link is longer than 2,000 characters"
	// stored is what a row keeps of a link that is too long.
	stored := func(link string) string { return string([]rune(link)[:1999]) + "…" }

	for name, c := range map[string]struct {
		link  string
		off   Off
		want  Row
		reads int
	}{
		"the first source wins": {link: issue, want: mine, reads: 1},
		"an on tool wins over an earlier off one": {
			link: issue, off: Off{{Source: "1", Tool: "getIssue"}: true}, want: theirs, reads: 1},
		"a source that is off": {link: issue, off: Off{{Source: "1"}: true}, want: theirs, reads: 1},
		"only switched-off tools": {
			link: issue, off: Off{{Source: "1", Tool: "getIssue"}: true, {Source: "2"}: true},
			want: with(mine, ResultOff, "")},
		"nothing matches": {link: "https://b.example/x",
			want: Row{Link: "https://b.example/x", Result: ResultIgnored}},
		"an input can't be converted": {link: h + "/pages/abc",
			want: Row{Link: h + "/pages/abc", SourceID: "1", Source: "Own", Tool: "getPage", Name: "abc",
				Result: ResultFailed, Reason: `"abc" is not a whole number`}},
		"2,001 characters": {link: long(2001),
			want: Row{Link: stored(long(2001)), Result: ResultIgnored, Reason: tooLong}},
		"a huge link": {link: long(100000),
			want: Row{Link: stored(long(100000)), Result: ResultIgnored, Reason: tooLong}},
		"2,000 characters": {link: long(2000),
			want:  Row{Link: long(2000), SourceID: "2", Source: "Global", Tool: "getAny", Name: strings.Repeat("é", 79) + "…"},
			reads: 1},
		"not valid text": {link: "https://b.example/\xff\x00",
			want: Row{Link: "https://b.example/\uFFFD\uFFFD", Result: ResultIgnored}},
	} {
		p := NewPlan([]string{c.link}, []Source{own, global}, c.off)
		if got := p.Rows(); !slices.Equal(got, []Row{c.want}) || p.Reads() != c.reads {
			t.Errorf("%s: %+v with %d reads; want %+v with %d", name, got, p.Reads(), c.want, c.reads)
		}
	}

	var links []string
	for i := range 6 {
		links = append(links, fmt.Sprintf("%s/browse/P-%d", h, i))
	}
	p := NewPlan(links, []Source{own}, nil)
	rows := p.Rows()
	if len(rows) != 6 || p.Reads() != 5 || rows[4].Result != "" || rows[5].Result != ResultOverLimit ||
		rows[5].Tool != "getIssue" || rows[5].Name != "P-5" {
		t.Errorf("6 matches: %d reads, %+v", p.Reads(), rows)
	}

	links = nil
	for i := range 50 {
		links = append(links, fmt.Sprintf("https://b.example/%d", i))
	}
	p = NewPlan(append(links, issue), []Source{own}, nil)
	if rows := p.Rows(); len(rows) != 50 || p.Reads() != 0 || rows[49].Link != links[49] {
		t.Errorf("51 links: %d rows, %d reads", len(rows), p.Reads())
	}
}

func TestDocName(t *testing.T) {
	t.Parallel()
	const h = "https://a.example"
	e := func(n int) string { return strings.Repeat("é", n) }
	for name, c := range map[string]struct{ pattern, link, want string }{
		"placeholder":       {h + "/browse/{key}", h + "/browse/PROJ-1", "PROJ-1"},
		"the first one":     {h + "/{space}/pages/{id}", h + "/ENG/pages/12", "ENG"},
		"last part":         {h + "/wiki/**", h + "/wiki/12/Payment%20PRD/?v=2", "Payment PRD"},
		"control dropped":   {h + "/wiki/**", h + "/wiki/a%00b%0Ac%7F%E2%80%A8d", "abcd"},
		"nothing left":      {h + "/wiki/**", h + "/wiki/%00", "a.example"},
		"no path":           {h, h, "a.example"},
		"not valid UTF-8":   {h + "/wiki/**", h + "/wiki/a%FF", "a\uFFFD"},
		"only a space":      {h + "/d/{id}", h + "/d/%20", "a.example"},
		"only zero-width":   {h + "/d/{id}", h + "/d/%E2%80%8B", "a.example"},
		"right-to-left":     {h + "/wiki/**", h + "/wiki/a%E2%80%AEb%E2%80%8Dc", "abc"},
		"space around":      {h + "/wiki/**", h + "/wiki/%20%C2%A0a%20b%E2%80%8B%20", "a b"},
		"80 characters":     {h + "/d/{id}", h + "/d/" + e(80), e(80)},
		"81 characters":     {h + "/d/{id}", h + "/d/" + e(81), e(79) + "…"},
		"81 in a last part": {h + "/d/*", h + "/d/" + e(81), e(79) + "…"},
	} {
		p := mustParse(t, c.pattern)
		values, ok := p.Match(c.link)
		if !ok {
			t.Fatalf("%s: %s does not match %s", name, c.pattern, c.link)
		}
		if got := docName(p, c.link, values); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestCommentLine(t *testing.T) {
	t.Parallel()
	read := func(name string) Row { return Row{Name: name, Result: ResultRead} }
	other := func(result Result) Row { return Row{Name: "PROJ-9", Result: result} }
	e := func(n int) string { return strings.Repeat("é", n) }
	// named is the line about one doc that was read.
	named := func(name string) string { return "Knowledge base: read 1 doc: `" + name + "`." }

	for name, c := range map[string]struct {
		rows []Row
		want string
	}{
		"read and failed": {[]Row{read("PROJ-123"), other(ResultFailed)},
			"Knowledge base: read 1 doc: `PROJ-123`. 1 failed."},
		"2 read": {[]Row{read("PROJ-123"), read("Payments PRD")},
			"Knowledge base: read 2 docs: `PROJ-123`, `Payments PRD`."},
		"none read": {[]Row{other(ResultFailed), other(ResultOverLimit), other(ResultFailed)},
			"Knowledge base: read no doc. 2 failed. 1 over the limit."},
		"dropped": {[]Row{other(ResultDropped), other(ResultDropped)},
			"Knowledge base: read no doc. 2 dropped: the review inputs are too large."},
		"every result": {[]Row{other(ResultDropped), other(ResultIgnored), other(ResultOverLimit), read("PROJ-1"), other(ResultOff), other(ResultFailed)},
			"Knowledge base: read 1 doc: `PROJ-1`. 1 failed. 1 over the limit. 1 dropped: the review inputs are too large."},
		"off and ignored": {[]Row{other(ResultOff), other(ResultIgnored)}, ""},
		"only searched":   {[]Row{other(Searched), other(Searched)}, "Knowledge base: read no doc."},
		"searched and read": {[]Row{other(Searched), read("PROJ-1"), other(Searched), other(ResultFailed)},
			"Knowledge base: read 1 doc: `PROJ-1`. 1 failed."},
		"no rows": {nil, ""},

		"backticks and dollars": {[]Row{read("cost $5 `now`")}, named("cost 5 now")},
		"nothing left":          {[]Row{read("`$`")}, named("doc")},
		"only spaces":           {[]Row{read(" \u00a0 ")}, named("doc")},
		"newlines and controls": {[]Row{read("\n a\r\nb\tc\x00d\u2028e \n")}, named("a b c d e")},
		"60 characters":         {[]Row{read(e(60))}, named(e(60))},
		"61 characters":         {[]Row{read(e(61))}, named(e(59) + "…")},
		"invisible characters":  {[]Row{read("a\u202eb\u200bc\u2066d\ufeff")}, named("abcd")},
	} {
		if got := CommentLine(c.rows); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A key that a link holds is not left in a row, also not a part of it: a name
// and a quoted value are cut before anyone can redact them.
func TestRedact(t *testing.T) {
	t.Parallel()
	const h = "https://a.example"
	// Clearly fake, and longer than what a name or a quoted value keeps.
	key := "not-a-real-key-" + strings.Repeat("example-", 12)
	const part = "example-example-"
	redact := func(s string) string { return strings.ReplaceAll(s, key, "***") }
	tool := func(name, pattern, input, typ string) Tool {
		return Tool{Name: name, Patterns: []string{h + pattern}, Inputs: map[string]Input{"in": {Text: input, Type: typ}}}
	}
	sources := []Source{{ID: "1", Name: "Docs", Tools: []Tool{
		tool("getWiki", "/wiki/**", "{url}", "string"),
		tool("getIssue", "/browse/{id}", "{id}", "string"),
		tool("getPage", "/pages/{id}", "{id}", "integer"),
	}}}
	rows := NewPlan([]string{h + "/wiki/" + key, h + "/browse/" + key, h + "/pages/" + key, h + "/other/" + key, h + "/browse/PROJ-1"}, sources, nil).Rows()
	// What the plan makes does hold parts of the key, which redact can't find.
	for _, cut := range []string{rows[0].Name, rows[1].Name, rows[2].Name, rows[2].Reason} {
		if !strings.Contains(cut, part) || strings.Contains(cut, key) {
			t.Fatalf("%q is not a cut key", cut)
		}
	}
	rows = append(rows,
		// A link with no key: the rest is redacted as it is.
		Row{Link: h + "/x", Name: key, Result: ResultFailed, Reason: "the server said: " + key},
		// Only the reason of a failed read is made from the link.
		Row{Link: h + "/wiki/" + key, Result: ResultOff, Reason: NotePublic},
		// Calls of a model: its words and the server's can hold a part of a key
		// of the arguments. A JSON escape hides no key.
		Row{Arguments: `{"in":"` + key + `"}`, Name: key[:80], Result: ResultRead, Reason: key[:80]},
		Row{Arguments: `{"in":"\u006e` + key[1:] + `"}`, Result: ResultFailed, Reason: key[:80]},
		Row{Arguments: `{"in":"x"}`, Name: "Doc", Result: ResultRead, Reason: "why " + key},
		Row{Arguments: `{"in":"***"}`, Redacted: true, Name: "Doc", Result: ResultRead, Reason: "why"})
	before := slices.Clone(rows)

	got := Redact(rows, redact)

	of := func(path, tool, name string) Row {
		return Row{Link: h + path, SourceID: "1", Source: "Docs", Tool: tool, Name: name}
	}
	failed := of("/pages/***", "getPage", "***")
	failed.Result, failed.Reason = ResultFailed, "***"
	want := []Row{
		of("/wiki/***", "getWiki", "***"),
		of("/browse/***", "getIssue", "***"),
		failed,
		{Link: h + "/other/***", Result: ResultIgnored}, // no tool, so no name
		of("/browse/PROJ-1", "getIssue", "PROJ-1"),
		{Link: h + "/x", Name: "***", Result: ResultFailed, Reason: "the server said: ***"},
		{Link: h + "/wiki/***", Result: ResultOff, Reason: NotePublic},
		{Arguments: `{"in":"***"}`, Redacted: true, Name: "***", Result: ResultRead, Reason: "***"},
		{Arguments: `{"in":"***"}`, Redacted: true, Result: ResultFailed, Reason: "***"},
		{Arguments: `{"in":"x"}`, Name: "Doc", Result: ResultRead, Reason: "why ***"},
		{Arguments: `{"in":"***"}`, Redacted: true, Name: "Doc", Result: ResultRead, Reason: "why"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Redact = %+v\nwant %+v", got, want)
	}
	// The rows of a read are shared between the runs of a review.
	if !slices.Equal(rows, before) {
		t.Errorf("the rows changed: %+v", rows)
	}
}
