// Package toolcall holds a conversation with a model that can call tools, in
// the OpenAI and the Anthropic format. It sends the text and the tools, returns
// the calls that the model wants, and sends their results back. It makes no
// call itself.
//
// A provider is as untrusted as an MCP server: a team types its address. Every
// connection follows the address rules of package netguard, an answer is at
// most 1 MiB, a request ends with its context, and nothing that a provider says
// goes into an error or a log.
package toolcall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/netguard"
)

const (
	dialTimeout = 30 * time.Second
	maxHeader   = 64 << 10
	maxAnswer   = 1 << 20
	// maxCalls is the most calls of one answer, in the Anthropic format with its
	// other blocks. A list of tiny calls takes far more memory than its bytes, and
	// each call also gets a result. No model asks for so many.
	maxCalls = 128
	// maxID is the most bytes of the ID of a call. The conversation holds each ID,
	// and sends it with the call and with its result.
	maxID = 256
)

// Target is the model to talk to. MaxOutput is the most tokens that it can
// write in one answer, 0 when that is not known.
type Target struct {
	Provider, Model, BaseURL string
	Key                      string `json:"-"`
	MaxOutput                int
}

// Format writes the provider and the model only, for every verb: a Target in a
// log line must not show its key.
func (t Target) Format(s fmt.State, _ rune) {
	fmt.Fprintf(s, "%s / %s", t.Provider, t.Model)
}

// Tool is one tool that the model may call. Schema is the JSON schema of its
// inputs, as the tool's server wrote it.
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}

// Call is one call that the model wants. Arguments is what the model wrote: it
// need not be JSON, and it can be empty.
type Call struct{ ID, Name, Arguments string }

// Result is what the call with this ID gave. Failed says that Text is an error;
// only the Anthropic format has a place for it.
type Result struct {
	ID, Text string
	Failed   bool
}

// Client starts conversations. It is safe to use from several goroutines.
type Client struct {
	// One transport for each scheme: the address rule of a connection depends
	// on the scheme.
	http, https *http.Transport
}

// NewClient returns a client. It allows http:// to a public address, because
// the Job of a review uses the same base URL.
func NewClient() *Client {
	return &Client{
		http:  netguard.Transport("http", true, dialTimeout, maxHeader),
		https: netguard.Transport("https", true, dialTimeout, maxHeader),
	}
}

// wire is how one kind of provider writes a conversation.
type wire interface {
	// head has the fields of a request that are the same in the whole
	// conversation, and the first messages.
	head(t Target, system, text string, tools []Tool) (fields []field, messages []json.RawMessage)
	// read reads an answer. problem is the text of an error, or empty. The
	// usage counts also when there is a problem.
	read(data []byte) (a answer, problem string)
	// results writes the messages with the results of calls.
	results(results []Result) []json.RawMessage
}

// answer is one answer of the model. message is what goes back to it.
type answer struct {
	message json.RawMessage
	calls   []Call
	usage   Usage
}

// Conversation is one conversation with a model. It is for one goroutine.
type Conversation struct {
	tr       *http.Transport // nil when the address is not http or https
	req      *http.Request   // the address and the headers of every request
	wire     wire
	head     []byte // the body up to its messages
	messages []json.RawMessage
	open     []Call // of the last answer
	usage    Usage
	asked    bool
}

// Format writes no more than what it is, for every verb: the messages hold the
// text of docs, and the headers hold the key.
func (v *Conversation) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "conversation") }

// Start prepares a conversation and sends nothing. text is the first message
// to the model. The error is modelcheck.ErrNoAddress,
// modelcheck.ErrQueryOrFragment, or an *Error for a base URL that is no URL.
func (c *Client) Start(t Target, system, text string, tools []Tool) (*Conversation, error) {
	req, isAnthropic, err := modelcheck.Prepare(context.Background(), t.Provider, t.BaseURL, t.Key)
	switch {
	case errors.Is(err, modelcheck.ErrNoAddress), errors.Is(err, modelcheck.ErrQueryOrFragment):
		return nil, err
	case err != nil:
		return nil, &Error{Text: noAnswer} // Go's error quotes the URL
	}
	v := &Conversation{req: req, wire: &openAI{used: map[string]bool{}}}
	if isAnthropic {
		v.wire = anthropic{}
	}
	switch req.URL.Scheme {
	case "http":
		v.tr = c.http
	case "https":
		v.tr = c.https
	}
	fields, messages := v.wire.head(t, system, text, tools)
	v.head, v.messages = object(fields...), messages
	return v, nil
}

// Next sends the results of the last calls, none the first time, and returns
// the calls that the model wants now. No calls means that the model stopped.
// After that, or after an error, the conversation is over.
//
// A result whose ID matches no call is dropped. A call with no result gets the
// failed text "no result", and so does a failed result with an empty text.
//
// The error is always an *Error, also when ctx ended.
func (v *Conversation) Next(ctx context.Context, results []Result) ([]Call, error) {
	if len(v.open) > 0 {
		v.messages = append(v.messages, v.wire.results(inOrder(v.open, results))...)
	}
	data, public, problem := v.send(ctx)
	if problem != "" {
		return nil, &Error{Text: problem, Public: public}
	}
	a, problem := v.wire.read(data)
	v.usage.add(a.usage)
	if problem != "" {
		return nil, &Error{Text: problem, Public: public}
	}
	v.messages, v.open = append(v.messages, a.message), a.calls
	return a.calls, nil
}

// Usage is the sum of all answers so far.
func (v *Conversation) Usage() Usage { return v.usage }

// Asked reports whether a request reached the model's provider whole, or got an
// answer.
func (v *Conversation) Asked() bool { return v.asked }

// send sends the conversation and reads the answer. public says whether the
// request reached a public address. It uses the transport and not an
// http.Client, so no redirect is followed.
func (v *Conversation) send(ctx context.Context) (data []byte, public bool, problem string) {
	if v.tr == nil {
		return nil, false, noAnswer
	}
	// The goroutine that writes the request sets sent. For a small request, Go
	// reports "written" before the first byte leaves, so a connection that is
	// reset right away counts as missing too.
	var sent atomic.Bool
	req := v.req.Clone(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			remote, err := netip.ParseAddrPort(info.Conn.RemoteAddr().String())
			public = err == nil && modelcheck.IsPublic(remote.Addr())
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) { sent.Store(info.Err == nil) },
	}))
	body := v.body()
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	resp, err := v.tr.RoundTrip(req)
	if err != nil {
		// The model may have worked on a request that it got whole.
		v.usage.Missing = v.usage.Missing || sent.Load()
		v.asked = v.asked || sent.Load()
		return nil, public, noAnswer
	}
	v.asked = true
	// The body of a 101 is the connection itself, and no context ends a read of
	// it. No status but a 2xx has a body that is read.
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, public, statusText(resp.StatusCode)
	}
	data, err = io.ReadAll(http.MaxBytesReader(nil, resp.Body, maxAnswer))
	if err != nil {
		v.usage.Missing = true
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, public, tooLarge
		}
		return nil, public, noAnswer
	}
	return data, public, ""
}

// body is the next request: the head, and the messages as its last field. The
// messages can be some MiB, so nothing copies them but the body itself.
func (v *Conversation) body() []byte {
	const messages = `,"messages":`
	var b bytes.Buffer
	b.Grow(len(v.head) + len(messages) + listSize(v.messages) + 1)
	b.Write(bytes.TrimSuffix(v.head, []byte("}")))
	b.WriteString(messages)
	writeList(&b, v.messages)
	b.WriteByte('}')
	return b.Bytes()
}

// inOrder is one result for each call, in the order of the calls: a provider
// refuses a request that leaves one out. A failed one always has a text.
func inOrder(calls []Call, results []Result) []Result {
	byID := map[string]Result{}
	for _, r := range results {
		byID[r.ID] = r
	}
	out := make([]Result, 0, len(calls))
	for _, c := range calls {
		r, ok := byID[c.ID]
		if !ok {
			r = Result{ID: c.ID, Failed: true}
		}
		if r.Failed && r.Text == "" {
			r.Text = "no result"
		}
		out = append(out, r)
	}
	return out
}

// field is one field of a JSON object.
type field struct {
	name  string
	value json.RawMessage
}

// object writes a JSON object. Unlike json.Marshal it leaves each value as it
// is, byte for byte: what a provider signed must go back unchanged.
func object(fields ...field) json.RawMessage {
	size := 2
	for _, f := range fields {
		size += len(f.name) + len(f.value) + len(`"":,`)
	}
	var b bytes.Buffer
	b.Grow(size) // a buffer that grows by itself can keep twice the bytes
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(encode(f.name))
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// array writes a JSON array, with each value as it is.
func array(values []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.Grow(listSize(values))
	writeList(&b, values)
	return b.Bytes()
}

// listSize is how many bytes writeList writes, or one more.
func listSize(values []json.RawMessage) int {
	size := 2
	for _, v := range values {
		size += len(v) + 1
	}
	return size
}

func writeList(b *bytes.Buffer, values []json.RawMessage) {
	b.WriteByte('[')
	for i, v := range values {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(v)
	}
	b.WriteByte(']')
}

// encode writes a value of our own: a text, a number or a truth value. It leaves
// <, > and & as they are: json.Marshal writes 6 bytes for each, and a text can
// come from the provider.
func encode(v any) json.RawMessage {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v) // such a value always encodes
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// isNull reports whether a field was left out, or is null.
func isNull(v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" }

// wireSchema is the schema of a tool in the form that every provider takes: an
// object with properties, without the words at its top that some of them refuse
// there. One tool that a provider refuses would make it refuse the whole
// request. The words stay inside the inputs, and the tool's own server still
// checks a call.
func wireSchema(schema json.RawMessage) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if json.Unmarshal(schema, &fields) != nil || fields == nil {
		fields = map[string]json.RawMessage{} // not an object
	}
	for _, word := range []string{"anyOf", "oneOf", "allOf", "not", "enum", "$schema"} {
		delete(fields, word)
	}
	fields["type"] = encode("object")
	if isNull(fields["properties"]) { // a tool with no inputs
		fields["properties"] = json.RawMessage("{}")
	}
	return encode(fields)
}
