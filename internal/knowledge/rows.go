package knowledge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

// maxCommentName is how much of a name the review's comment shows: its line is
// never shortened.
const maxCommentName = 60

// Source is one knowledge source: a server and the tools it offers.
type Source struct {
	ID, Name, Description        string
	URL, HeaderName, HeaderValue string
	HeaderBroken                 bool // the stored value can't be opened
	Tools                        []Tool
}

// Switch is a source or one of its tools, by the ID of the source and the name
// of the tool. Tool "" is the whole source.
type Switch struct{ Source, Tool string }

// Off holds what a repository has switched off.
type Off map[Switch]bool

// Result is what became of a call, or of a link, as it is stored.
type Result string

// The results. Off, over the limit and ignored are of links only.
const (
	ResultRead      Result = "read"
	ResultFailed    Result = "failed"
	ResultOff       Result = "off"
	ResultOverLimit Result = "over_limit"
	ResultIgnored   Result = "ignored"
	ResultDropped   Result = "dropped"
	// Searched is a call that worked and whose answer the review did not get.
	Searched Result = "searched"
)

// NotePublic is why no doc is read in a public repository, as a review and the
// repository's page say it.
const NotePublic = "Knowledge base is off for public repositories"

// Row is what a review keeps about one call, or, before models made the calls,
// about one link. It never holds the text of a doc.
type Row struct {
	Link, SourceID, Source, Tool, Name string // Link: of old rows only
	// Arguments is the JSON object that the tool got, without the known keys.
	// Redacted says that one was removed: the call can't be made again.
	Arguments string
	Redacted  bool
	Result    Result // empty until the call has ended
	Chars     int
	// Reason is the error of a failed row. In a read one it is the model's
	// sentence that says why the change refers to the doc.
	Reason string
	ReadAt time.Time
}

// CommentLine is the line of the review's comment that names the docs the
// review read. It is "" when no call was made and no link was read, failed, over
// the limit or dropped.
func CommentLine(rows []Row) string {
	var names []string
	count := map[Result]int{}
	for _, r := range rows {
		count[r.Result]++
		if r.Result == ResultRead {
			names = append(names, codeSpan(r.Name))
		}
	}
	var rest string
	for _, part := range []struct {
		result Result
		words  string
	}{
		{ResultFailed, "failed"},
		{ResultOverLimit, "over the limit"},
		{ResultDropped, "dropped: the review inputs are too large"},
	} {
		if n := count[part.result]; n > 0 {
			rest += fmt.Sprintf(" %d %s.", n, part.words)
		}
	}
	switch len(names) {
	case 0:
		if rest == "" && count[Searched] == 0 {
			return ""
		}
		return "Knowledge base: read no doc." + rest
	case 1:
		return "Knowledge base: read 1 doc: " + names[0] + "." + rest
	}
	return fmt.Sprintf("Knowledge base: read %d docs: %s.", len(names), strings.Join(names, ", ")) + rest
}

// codeSpan is a doc's name as a code span of the comment. The name comes from
// outside: in a code span it can't mention anyone or add a link or HTML, and
// without the characters that are not seen it can't turn the text around.
// pergent keeps the spans of a line only without a "$" and with every backtick
// in a pair, so a name has neither.
func codeSpan(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '`' || r == '$' || unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, name)
	// One line, and no space at an end: a span can't start or end with one.
	if name = strings.Join(strings.Fields(name), " "); name == "" {
		name = "doc"
	}
	return "`" + mcp.Shorten(name, maxCommentName) + "`"
}

// Redact is a copy of rows with redact applied to what came from outside: the
// link, the arguments, the name and the reason. Call it before a row is stored,
// shown or audited. A name, a quoted value and an error of a server are cut, so
// they can hold a part of a key that redact can't find: when redact changes the
// link, the name, and the reason of a failed read, become "***". When it changes
// the arguments, the name and any reason do.
func Redact(rows []Row, redact func(string) string) []Row {
	out := slices.Clone(rows)
	for i := range out {
		r := &out[i]
		link := redact(r.Link)
		arguments, inArguments := redactJSON(r.Arguments, redact)
		r.Name, r.Reason = redact(r.Name), redact(r.Reason)
		if link == r.Link && !inArguments {
			continue
		}
		r.Link, r.Arguments, r.Redacted = link, arguments, r.Redacted || inArguments
		if r.Name != "" {
			r.Name = "***"
		}
		if (r.Result == ResultFailed || inArguments) && r.Reason != "" {
			r.Reason = "***"
		}
	}
	return out
}

// headerText is an argument as a header carries it: a string without its quotes.
func headerText(value json.RawMessage) string {
	var s string
	if json.Unmarshal(value, &s) == nil {
		return s
	}
	return string(value)
}

// cleanName is text as one line of at most n characters, without the characters
// that are not seen or that turn the text around.
func cleanName(text string, n int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "\uFFFD"))
	return mcp.Shorten(strings.TrimSpace(text), n)
}

// clean makes a text safe to store: valid UTF-8 without NUL.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}
