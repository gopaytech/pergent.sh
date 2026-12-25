package knowledge

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

const (
	maxCalls = 10 // MCP calls of one lookup

	reasonTime = "not finished in time"
	reasonOff  = "this tool is off now"
)

// calls makes the MCP calls of one lookup and keeps what they gave. Its methods
// are for one goroutine; run starts others. It holds secrets: never log one.
type calls struct {
	l       *Lookup
	offered Offered
	key     string // of the model, "" without one
	// sessions are the open ones, by the source.
	sessions []*mcp.Session
	rows     []Row
	// By row: the tool, and what a review can get of its answer.
	tools []offeredCall
	texts []string
}

func (l *Lookup) newCalls(o Offered, modelKey string) *calls {
	return &calls{l: l, offered: o, key: modelKey, sessions: make([]*mcp.Session, len(o.sources))}
}

// newCall is a call that passed the checks. It has a row, which run fills.
type newCall struct {
	row     int
	args    map[string]json.RawMessage
	headers map[string]string
}

// add checks a call and gives it a row. problem says why it can't be made; it
// then has no row.
func (c *calls) add(tool offeredCall, arguments string) (call newCall, problem string) {
	// The database takes only valid UTF-8. No arguments is an empty object.
	arguments = strings.ToValidUTF8(arguments, "\uFFFD")
	if strings.TrimSpace(arguments) == "" {
		arguments = "{}"
	}
	args, headers, problem := tool.parse(arguments)
	if problem != "" {
		return newCall{}, problem
	}
	source := c.offered.sources[tool.source]
	row := Row{SourceID: source.ID, Source: source.Name, Tool: tool.name}
	row.Arguments, row.Redacted = redactJSON(arguments, c.redactor(source))
	c.rows, c.tools, c.texts = append(c.rows, row), append(c.tools, tool), append(c.texts, "")
	return newCall{row: len(c.rows) - 1, args: args, headers: headers}, ""
}

// redactor removes the secrets that a text about a call to source can hold: its
// header value, the key of the model, and what Lookup.Redact knows. The last one
// comes before the key, which can be the start of a longer key.
func (c *calls) redactor(source Source) func(string) string {
	header := mcp.Redactor(source.HeaderValue)
	return func(text string) string {
		text = header(text)
		if c.l.Redact != nil {
			text = c.l.Redact(text)
		}
		return modelcheck.Redact(text, c.key)
	}
}

// answer makes the calls that a model wants, all at the same time, and returns a
// result for each one. It leaves hand_over out. ok is false after a panic.
func (c *calls) answer(ctx context.Context, wanted []toolcall.Call) (results []toolcall.Result, ok bool) {
	var todo []newCall
	var ids []string // of todo
	for _, w := range wanted {
		if w.Name == handOverTool {
			continue
		}
		call, problem := c.check(w)
		if problem != "" {
			results = append(results, toolcall.Result{ID: w.ID, Text: problem, Failed: true})
			continue
		}
		todo, ids = append(todo, call), append(ids, w.ID)
	}
	if !c.run(ctx, todo) {
		return nil, false
	}
	for i, call := range todo {
		result := toolcall.Result{ID: ids[i], Text: "Answer " + answerLabel(call.row) + "\n" + c.texts[call.row]}
		if row := c.rows[call.row]; row.Result == ResultFailed {
			result.Text, result.Failed = row.Reason, true
		}
		results = append(results, result)
	}
	return results, true
}

// check is add for a call of a model.
func (c *calls) check(w toolcall.Call) (newCall, string) {
	i := labelled(len(c.offered.tools), toolAlias, w.Name)
	switch {
	case i < 0:
		return newCall{}, "there is no tool " + mcp.Shorten(w.Name, maxQuoteChars)
	case len(c.rows) == maxCalls:
		return newCall{}, "the limit of 10 calls is reached, call hand_over now"
	}
	return c.add(c.offered.tools[i], w.Arguments)
}

// run makes the calls at the same time and fills their rows. It ends with ctx.
// It is false after a panic: then some rows may have no result.
func (c *calls) run(ctx context.Context, todo []newCall) bool {
	// The calls of one source share one try to open its session. When that
	// fails, the next run tries again.
	open := make([]func() (*mcp.Session, error), len(c.sessions))
	for _, call := range todo {
		source := c.tools[call.row].source
		if open[source] == nil {
			open[source] = sync.OnceValues(func() (*mcp.Session, error) { return c.open(ctx, source) })
		}
	}
	return c.l.parallel(len(todo), func(i int) { c.send(ctx, todo[i], open[c.tools[todo[i].row].source]) })
}

// open returns the session of a source, and opens it when there is none.
func (c *calls) open(ctx context.Context, source int) (*mcp.Session, error) {
	if c.sessions[source] != nil {
		return c.sessions[source], nil
	}
	s := c.offered.sources[source]
	session, err := c.l.MCP.Open(ctx, mcp.Endpoint{URL: s.URL, HeaderName: s.HeaderName, HeaderValue: s.HeaderValue})
	if err != nil {
		return nil, err
	}
	c.sessions[source] = session
	return session, nil
}

// send makes one call and fills its row.
func (c *calls) send(ctx context.Context, call newCall, open func() (*mcp.Session, error)) {
	row, tool := &c.rows[call.row], c.tools[call.row]
	source := c.offered.sources[tool.source]
	if source.HeaderBroken {
		row.Result, row.Reason, row.ReadAt = ResultFailed, reasonHeader, c.l.now()
		return
	}
	redact := c.redactor(source)
	var text string
	var chars int
	session, err := open()
	if err == nil {
		text, chars, err = callTool(ctx, session, tool.name, call.args, call.headers, redact)
	}
	row.ReadAt = c.l.now()
	switch {
	case err == nil:
		row.Result, row.Chars, c.texts[call.row] = Searched, chars, text
	case ctx.Err() != nil:
		row.Result, row.Reason = ResultFailed, reasonTime
	case row.Redacted:
		// The error can quote the arguments, and it is cut: a part of the key
		// could be left in it (Redact).
		row.Result, row.Reason = ResultFailed, "***"
	default:
		row.Result, row.Reason = ResultFailed, redact(clean(mcp.Reason(err, c.l.View)))
	}
}

// close ends the sessions. It can take 2 seconds, also after the context ended.
func (c *calls) close() {
	c.l.parallel(len(c.sessions), func(i int) {
		if c.sessions[i] != nil {
			c.sessions[i].Close()
		}
	})
}

// parallel runs f for 0 to n-1, each in its own goroutine, and waits for all. It
// is false when one panicked: nobody else could recover that.
func (l *Lookup) parallel(n int, f func(i int)) bool {
	var wg sync.WaitGroup
	var panicked atomic.Bool
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if recover() != nil {
					l.logPanic()
					panicked.Store(true)
				}
			}()
			f(i)
		}()
	}
	wg.Wait()
	return !panicked.Load()
}

// logPanic logs where a panic was, and not its value, which can hold text of a
// doc or of a server. Call it in the deferred function, for the stack.
func (l *Lookup) logPanic() {
	log := l.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error("looking up the docs panicked", "stack", string(debug.Stack()))
}
