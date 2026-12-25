package knowledge

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

const (
	maxReads     = 5    // links of one review that are read
	maxListed    = 50   // links that get a row
	maxLinkChars = 2000 // a longer link is not read, and a row keeps no more
	maxNameChars = 80   // of a name that comes from a link
	// maxCommentName is how much of a name the review's comment shows: its line
	// is never shortened.
	maxCommentName = 60
)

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

// Plan is what will be read for the links of a change.
type Plan struct {
	rows  []Row
	reads []sourceReads
}

// sourceReads is what one source reads, over one connection.
type sourceReads struct {
	endpoint mcp.Endpoint
	broken   bool // the header value can't be opened
	links    []linkRead
}

// linkRead is one call of a tool, for one row.
type linkRead struct {
	row     int
	args    map[string]json.RawMessage
	headers map[string]string
}

// NewPlan matches links with sources, which are in the order they win. A tool
// that is on wins over an earlier one that is off.
func NewPlan(links []string, sources []Source, off Off) *Plan {
	p := &Plan{}
	tools := offered(sources)
	reads := make([]sourceReads, len(sources))
	matched := 0
	for _, link := range links[:min(len(links), maxListed)] {
		// Anyone can write a huge link, so the row keeps only its start. The
		// match and the read use the whole link.
		row := Row{Link: mcp.Shorten(clean(link), maxLinkChars)}
		if utf8.RuneCountInString(link) > maxLinkChars {
			row.Result, row.Reason = ResultIgnored, "the link is longer than 2,000 characters"
			p.rows = append(p.rows, row)
			continue
		}
		m, on := match(tools, sources, link, off)
		if m == nil {
			row.Result = ResultIgnored
			p.rows = append(p.rows, row)
			continue
		}
		source := sources[m.source]
		row.SourceID, row.Source, row.Tool = source.ID, source.Name, m.tool.Name
		row.Name = docName(m.pattern, link, m.values)
		switch {
		case !on:
			row.Result = ResultOff
		case matched == maxReads:
			row.Result = ResultOverLimit
		default:
			matched++
			read, err := arguments(m.tool, link, m.values)
			if err != nil {
				row.Result, row.Reason = ResultFailed, clean(err.Error())
				break
			}
			read.row = len(p.rows)
			reads[m.source].links = append(reads[m.source].links, read)
		}
		p.rows = append(p.rows, row)
	}
	for i, r := range reads {
		if len(r.links) > 0 {
			s := sources[i]
			r.endpoint = mcp.Endpoint{URL: s.URL, HeaderName: s.HeaderName, HeaderValue: s.HeaderValue}
			r.broken = s.HeaderBroken
			p.reads = append(p.reads, r)
		}
	}
	return p
}

// Rows returns a row for each listed link, in the order of the links. Call it
// only after Read has returned, or when Reads is 0: before that the Result of a
// link to read is empty, and Read writes the rows while it runs.
func (p *Plan) Rows() []Row { return slices.Clone(p.rows) }

// Reads is how many links Read will read.
func (p *Plan) Reads() int {
	n := 0
	for _, r := range p.reads {
		n += len(r.links)
	}
	return n
}

// offeredTool is one pattern of one tool of a source.
type offeredTool struct {
	source  int // in the sources
	tool    Tool
	pattern Pattern
}

// offered returns every pattern of every tool, in the order they win. A stored
// pattern that can't be parsed matches nothing.
func offered(sources []Source) []offeredTool {
	var out []offeredTool
	for i, s := range sources {
		for _, t := range s.Tools {
			for _, text := range t.Patterns {
				if p, err := ParsePattern(text); err == nil {
					out = append(out, offeredTool{source: i, tool: t, pattern: p})
				}
			}
		}
	}
	return out
}

type matchedTool struct {
	offeredTool
	values map[string]string
}

// match returns the first tool that is on and matches the link. With none, it
// returns the first switched-off one, and on is false.
func match(tools []offeredTool, sources []Source, link string, off Off) (m *matchedTool, on bool) {
	for _, t := range tools {
		values, ok := t.pattern.Match(link)
		if !ok {
			continue
		}
		id := sources[t.source].ID
		if !off[Switch{Source: id}] && !off[Switch{Source: id, Tool: t.tool.Name}] {
			return &matchedTool{t, values}, true
		}
		if m == nil {
			m = &matchedTool{t, values}
		}
	}
	return m, false
}

// arguments is what the tool gets for the link.
func arguments(t Tool, link string, values map[string]string) (linkRead, error) {
	read := linkRead{args: map[string]json.RawMessage{}, headers: map[string]string{}}
	for _, name := range slices.Sorted(maps.Keys(t.Inputs)) {
		in := t.Inputs[name]
		value, err := in.Value(link, values)
		if err != nil {
			return linkRead{}, err
		}
		read.args[name] = value
		if in.Header != "" {
			read.headers[in.Header] = headerText(value)
		}
	}
	return read, nil
}

// headerText is an argument as a header carries it: a string without its quotes.
func headerText(value json.RawMessage) string {
	var s string
	if json.Unmarshal(value, &s) == nil {
		return s
	}
	return string(value)
}

// docName is the name of the doc behind a link that p matched: the value of the
// first placeholder, or else the last part of the path (cleanName). With nothing
// left, as for a link without a path, it is the host.
func docName(p Pattern, link string, values map[string]string) string {
	_, host, path, _ := splitLink(link)
	var name string
	if names := p.Names(); len(names) > 0 {
		name = values[names[0]]
	} else if parts := splitPath(path); len(parts) > 0 {
		name = unescape(parts[len(parts)-1])
	}
	if name = cleanName(name, maxNameChars); name == "" {
		name = mcp.Shorten(clean(host), maxNameChars)
	}
	return name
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
