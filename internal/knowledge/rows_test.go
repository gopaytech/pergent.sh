package knowledge

import (
	"slices"
	"strings"
	"testing"
)

func TestCleanName(t *testing.T) {
	t.Parallel()
	e := func(n int) string { return strings.Repeat("é", n) }
	for name, c := range map[string]struct{ text, want string }{
		"as it is":        {"Payment PRD", "Payment PRD"},
		"control dropped": {"a\x00b\nc\x7f\u2028d", "abcd"},
		"nothing left":    {"\x00", ""},
		"only a space":    {" ", ""},
		"only zero-width": {"\u200b", ""},
		"not valid UTF-8": {"a\xff", "a\uFFFD"},
		"right-to-left":   {"a\u202eb\u200dc", "abc"},
		"space around":    {" \u00a0a b\u200b ", "a b"},
		"at the limit":    {e(80), e(80)},
		"one more":        {e(81), e(79) + "…"},
	} {
		if got := cleanName(c.text, 80); got != c.want {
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

// A key that the arguments, or the link of an old row, hold is not left in a
// row, also not a part of it: a name and a reason are cut before anyone can
// redact them.
func TestRedact(t *testing.T) {
	t.Parallel()
	const h = "https://a.example"
	// Clearly fake, and longer than what a name keeps.
	key := "not-a-real-key-" + strings.Repeat("example-", 12)
	part := key[:80]
	redact := func(s string) string { return strings.ReplaceAll(s, key, "***") }
	rows := []Row{
		// Calls of a model: its words and the server's can hold a part of a key
		// of the arguments. A JSON escape hides no key.
		{Arguments: `{"in":"` + key + `"}`, Name: part, Result: ResultRead, Reason: part},
		{Arguments: `{"in":"\u006e` + key[1:] + `"}`, Result: ResultFailed, Reason: part},
		{Arguments: `{"in":"x"}`, Name: "Doc", Result: ResultRead, Reason: "why " + key},
		{Arguments: `{"in":"***"}`, Redacted: true, Name: "Doc", Result: ResultRead, Reason: "why"},
		// Rows of v0.38.0. Only the reason of a failed read is made from the link.
		{Link: h + "/wiki/" + key, SourceID: "1", Source: "Docs", Tool: "getWiki", Name: part, Result: ResultRead},
		{Link: h + "/pages/" + key, SourceID: "1", Source: "Docs", Tool: "getPage", Name: part, Result: ResultFailed, Reason: part},
		{Link: h + "/other/" + key, Result: ResultIgnored}, // no tool, so no name
		{Link: h + "/wiki/" + key, Result: ResultOff, Reason: NotePublic},
		{Link: h + "/browse/PROJ-1", Tool: "getIssue", Name: "PROJ-1", Result: ResultRead},
		{Link: h + "/x", Name: key, Result: ResultFailed, Reason: "the server said: " + key},
	}
	before := slices.Clone(rows)

	got := Redact(rows, redact)

	want := []Row{
		{Arguments: `{"in":"***"}`, Redacted: true, Name: "***", Result: ResultRead, Reason: "***"},
		{Arguments: `{"in":"***"}`, Redacted: true, Result: ResultFailed, Reason: "***"},
		{Arguments: `{"in":"x"}`, Name: "Doc", Result: ResultRead, Reason: "why ***"},
		{Arguments: `{"in":"***"}`, Redacted: true, Name: "Doc", Result: ResultRead, Reason: "why"},
		{Link: h + "/wiki/***", SourceID: "1", Source: "Docs", Tool: "getWiki", Name: "***", Result: ResultRead},
		{Link: h + "/pages/***", SourceID: "1", Source: "Docs", Tool: "getPage", Name: "***", Result: ResultFailed, Reason: "***"},
		{Link: h + "/other/***", Result: ResultIgnored},
		{Link: h + "/wiki/***", Result: ResultOff, Reason: NotePublic},
		{Link: h + "/browse/PROJ-1", Tool: "getIssue", Name: "PROJ-1", Result: ResultRead},
		{Link: h + "/x", Name: "***", Result: ResultFailed, Reason: "the server said: ***"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Redact = %+v\nwant %+v", got, want)
	}
	// The rows of a lookup are shared between the runs of a review.
	if !slices.Equal(rows, before) {
		t.Errorf("the rows changed: %+v", rows)
	}
}
