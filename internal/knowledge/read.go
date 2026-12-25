package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

const (
	readLimit   = 60 * time.Second // the Limit of a Reader that has none
	maxDocChars = 10000
	cutNote     = "[The rest of this document was cut.]"

	reasonInternal = "pergent.sh had an internal error"
	reasonHeader   = "type the header value again"
)

// Reader reads the links of a plan.
type Reader struct {
	MCP *mcp.Client
	Now func() time.Time // nil is time.Now
	// View is whose error texts the rows get; a review uses the zero value.
	View  mcp.View
	Limit time.Duration // for all links together; zero is 60 seconds
	// Redact removes the secrets that the caller knows from the whole text of a
	// doc, before it is cut. Several goroutines call it. Nil changes nothing.
	Redact func(string) string
}

// Doc is a doc that was read. Its text is never stored.
type Doc struct {
	Row  Row
	Text string
}

// Read reads the plan's links in parallel and sets their rows' results. It
// returns the docs that were read, in the order of the links. It stops reading
// after Limit, and closing the sessions can then take 2 seconds more. A panic
// of a read fails only its own rows.
func (r *Reader) Read(ctx context.Context, p *Plan) []Doc {
	ctx, cancel := context.WithTimeout(ctx, r.limit())
	defer cancel()
	texts := make([]string, len(p.rows)) // by row; each read writes its own
	var wg sync.WaitGroup
	for _, source := range p.reads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.readSource(ctx, p, source, texts)
		}()
	}
	wg.Wait()

	var docs []Doc
	for i, row := range p.rows {
		if row.Result == ResultRead {
			docs = append(docs, Doc{Row: row, Text: texts[i]})
		}
	}
	return docs
}

// readSource reads the links of one source over one session.
func (r *Reader) readSource(ctx context.Context, p *Plan, source sourceReads, texts []string) {
	// It runs in its own goroutine, so no caller can recover its panic. The
	// panic value is dropped: it may hold text of the server.
	defer func() {
		if recover() == nil {
			return
		}
		for _, l := range source.links {
			if row := &p.rows[l.row]; row.Result == "" {
				row.Result, row.Reason = ResultFailed, reasonInternal
			}
		}
	}()
	fail := func(reason string) {
		for _, l := range source.links {
			at := r.now()
			row := &p.rows[l.row]
			row.Result, row.Reason, row.ReadAt = ResultFailed, reason, at
		}
	}
	if source.broken {
		fail(reasonHeader)
		return
	}
	session, err := r.MCP.Open(ctx, source.endpoint)
	if err != nil {
		fail(r.reason(ctx, err))
		return
	}
	defer session.Close()

	var wg sync.WaitGroup
	for _, link := range source.links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			texts[link.row] = r.readLink(ctx, session, &p.rows[link.row], link)
		}()
	}
	wg.Wait()
}

// readLink calls the tool for one link and sets its row.
func (r *Reader) readLink(ctx context.Context, session *mcp.Session, row *Row, link linkRead) (text string) {
	defer func() {
		if recover() != nil {
			row.Result, row.Reason, row.Chars = ResultFailed, reasonInternal, 0
		}
	}()
	redact := r.Redact
	if redact == nil {
		redact = func(text string) string { return text }
	}
	text, chars, err := callTool(ctx, session, row.Tool, link.args, link.headers, redact)
	row.ReadAt = r.now()
	if err != nil {
		row.Result, row.Reason = ResultFailed, r.reason(ctx, err)
		return ""
	}
	row.Result, row.Chars = ResultRead, chars
	return text
}

// callTool calls a tool and returns its text as a review gets it: without what
// redact removes, and cut (cutDoc).
func callTool(ctx context.Context, session *mcp.Session, tool string, args map[string]json.RawMessage, headers map[string]string, redact func(string) string) (text string, chars int, err error) {
	text, err = session.Call(ctx, tool, args, headers)
	if err != nil {
		return "", 0, err
	}
	text, chars = cutDoc(redact(clean(text)))
	return text, chars, nil
}

func (r *Reader) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Reader) limit() time.Duration {
	if r.Limit == 0 {
		return readLimit
	}
	return r.Limit
}

// reason is why a read failed, as the row keeps it. When the time is over, it
// names Limit, also when the caller's own deadline came first.
func (r *Reader) reason(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("not read: the %g-second limit was reached", r.limit().Seconds())
	}
	return clean(mcp.Reason(err, r.View))
}

// cutDoc keeps the first 10,000 characters of a doc, and says so when it cut.
// chars is how many characters of the doc are left. The header value of the
// source (mcp) and the keys that the caller knows are gone before the text comes
// here, so no cut leaves half of one of these. The clone token of a run is not
// known here. The engine removes it later from the whole file, and that does not find a
// part that a cut left.
func cutDoc(text string) (out string, chars int) {
	if n := utf8.RuneCountInString(text); n <= maxDocChars {
		return text, n
	}
	end := 0
	for range maxDocChars {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	return text[:end] + "\n\n" + cutNote, maxDocChars
}

// File is knowledge-base.md, nil without a doc. It leaves out what a model wrote
// about a doc, but for its name: the arguments and the reason.
func File(docs []Doc) []byte {
	if len(docs) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("# Documents this change refers to\n")
	for _, d := range docs {
		b.WriteString("\n## " + d.Row.Name + "\n\n")
		b.WriteString("Source: " + d.Row.Source + "\n")
		b.WriteString("Tool: " + d.Row.Tool + "\n")
		b.WriteString("Read: " + d.Row.ReadAt.UTC().Format("2006-01-02 15:04") + " UTC\n\n")
		b.WriteString(strings.TrimRight(d.Text, "\n") + "\n")
	}
	return []byte(b.String())
}
