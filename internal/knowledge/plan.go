package knowledge

import (
	"encoding/json"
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
	maxNameChars = 80
)

// Source is one knowledge source: a server and the tools it offers.
type Source struct {
	ID, Name                     string
	URL, HeaderName, HeaderValue string
	HeaderBroken                 bool // the stored value can't be opened
	Tools                        []Tool
}

// Switch is a source or one of its tools, by the ID of the source and the name
// of the tool. Tool "" is the whole source.
type Switch struct{ Source, Tool string }

// Off holds what a repository has switched off.
type Off map[Switch]bool

// Result is what became of a link, as it is stored.
type Result string

// The results of a link.
const (
	ResultRead      Result = "read"
	ResultFailed    Result = "failed"
	ResultOff       Result = "off"
	ResultOverLimit Result = "over_limit"
	ResultIgnored   Result = "ignored"
	ResultDropped   Result = "dropped"
)

// Row is what a review keeps about one link. It never holds the text of a doc.
type Row struct {
	Link, SourceID, Source, Tool, Name string
	Result                             Result // empty until Read has read the link
	Chars                              int
	Reason                             string
	ReadAt                             time.Time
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
		row := Row{Link: shorten(clean(link), maxLinkChars)}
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
			// A header carries a string without its quotes.
			text := string(value)
			var s string
			if json.Unmarshal(value, &s) == nil {
				text = s
			}
			read.headers[in.Header] = text
		}
	}
	return read, nil
}

// docName is the name of the doc behind a link that p matched: the value of the
// first placeholder, or else the last part of the path, without the characters
// that are not seen or that turn the text around. With nothing left, as for a
// link without a path, it is the host.
func docName(p Pattern, link string, values map[string]string) string {
	_, host, path, _ := splitLink(link)
	var name string
	if names := p.Names(); len(names) > 0 {
		name = values[names[0]]
	} else if parts := splitPath(path); len(parts) > 0 {
		name = unescape(parts[len(parts)-1])
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, "\uFFFD"))
	if name = strings.TrimSpace(name); name == "" {
		name = clean(host)
	}
	return shorten(name, maxNameChars)
}

// shorten keeps at most n characters of s. The last one is … when it was cut.
func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// clean makes a text safe to store: valid UTF-8 without NUL.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}
