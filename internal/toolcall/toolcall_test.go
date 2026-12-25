package toolcall

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/netguard"
)

const key = "made-up-key"

// provider is a fake model provider. It gives its answers in order and keeps
// what it was asked.
type provider struct {
	url     string
	answers []string

	mu      sync.Mutex
	bodies  [][]byte
	headers []http.Header
}

func newProvider(t *testing.T, answers ...string) *provider {
	p := &provider{answers: answers}
	p.url = serve(t, p.ServeHTTP)
	return p
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bodies, p.headers = append(p.bodies, body), append(p.headers, r.Header)
	if len(p.bodies) > len(p.answers) {
		http.Error(w, "no answer left", http.StatusTeapot)
		return
	}
	_, _ = io.WriteString(w, p.answers[len(p.bodies)-1])
}

func serve(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// request is the body of request n, from 0.
func (p *provider) request(t *testing.T, n int) map[string]json.RawMessage {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= len(p.bodies) {
		t.Fatalf("there was no request %d", n)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(p.bodies[n], &m); err != nil {
		t.Fatalf("request %d: %v: %s", n, err, p.bodies[n])
	}
	return m
}

// messages are the messages of request n, byte for byte.
func (p *provider) messages(t *testing.T, n int) []string {
	t.Helper()
	var raw []json.RawMessage
	if err := json.Unmarshal(p.request(t, n)["messages"], &raw); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range raw {
		out = append(out, string(m))
	}
	return out
}

var tools = []Tool{{Name: "t1", Description: "Reads a ticket", Schema: json.RawMessage(`{"properties":{"key":{"type":"string"}}}`)}}

// start begins a conversation with the fake at address, in the Anthropic format
// or the OpenAI one. The Anthropic format has one address, which the test
// changes.
func start(t *testing.T, anthropic bool, address string, target Target, tools []Tool) *Conversation {
	t.Helper()
	target.Model = "m"
	if target.Provider = "custom"; anthropic {
		target.Provider = "anthropic"
	} else {
		target.BaseURL = address
	}
	c := NewClient()
	v, err := c.Start(target, "the system", "the text", tools)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if anthropic {
		if v.req.URL.String() != "https://api.anthropic.com/v1/messages" || v.tr != c.https {
			t.Fatalf("the address is %s", v.req.URL)
		}
		if v.req.URL, err = url.Parse(address); err != nil {
			t.Fatal(err)
		}
		v.tr = c.http
	}
	return v
}

func next(t *testing.T, v *Conversation, results ...Result) []Call {
	t.Helper()
	calls, err := v.Next(t.Context(), results)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return calls
}

// openAIAnswer is an answer with this message.
func openAIAnswer(message string) string {
	return `{"choices":[{"index":0,"finish_reason":"stop","message":` + message + `}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
}

func anthropicAnswer(content string) string {
	return `{"type":"message","role":"assistant","stop_reason":"end_turn","content":` + content + `,"usage":{"input_tokens":1,"output_tokens":1}}`
}

func TestConversationSendsBackWhatItGot(t *testing.T) {
	t.Parallel()
	const content = `[ {"type":"thinking","thinking":"a < b & c","signature":"s=="}, {"type":"text","text":"é"},` +
		` {"type":"tool_use","id":"c1","name":"t1","input":{"key": "<1>"}}, {"type":"tool_use","id":"c2","name":"t2","input":{}} ]`
	for _, c := range []struct {
		name      string
		anthropic bool
		answer    string
		calls     []Call
		results   []Result
		want      []string // the messages after the first question
	}{
		{
			name: "OpenAI",
			answer: openAIAnswer(`{"role":"assistant","content":null,"refusal":null,"annotations":[],"reasoning":"r","reasoning_content":"r",` +
				`"tool_calls":[{"id":"c1","type":"function","function":{"name":"t1","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]}`),
			calls:   []Call{{"c1", "t1", "{}"}},
			results: []Result{{ID: "c1", Text: "a page"}},
			want: []string{
				`{"role":"assistant","content":null,"reasoning_content":"r","tool_calls":[{"id":"c1","type":"function","function":{"name":"t1","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]}`,
				`{"role":"tool","tool_call_id":"c1","content":"a page"}`,
			},
		}, {
			name: "OpenAI, every field, two calls",
			answer: openAIAnswer(`{"content":"I < read","reasoning_content":null,"reasoning_details":[{"type":"x", "data":"<"}],"extra_content":{"a":1},` +
				`"tool_calls":[{"id":"c1","function":{"name":"t1","arguments":"{\"key\":"}}, {"id":"c2","function":{"name":"t2","arguments":""}}]}`),
			calls:   []Call{{"c1", "t1", `{"key":`}, {"c2", "t2", ""}},
			results: []Result{{ID: "c2", Text: "two", Failed: true}, {ID: "c1", Text: "one"}},
			want: []string{
				`{"role":"assistant","content":"I < read","reasoning_details":[{"type":"x", "data":"<"}],"extra_content":{"a":1},` +
					`"tool_calls":[{"id":"c1","function":{"name":"t1","arguments":"{\"key\":"}}, {"id":"c2","function":{"name":"t2","arguments":""}}]}`,
				`{"role":"tool","tool_call_id":"c1","content":"one"}`,
				`{"role":"tool","tool_call_id":"c2","content":"two"}`,
			},
		}, {
			name: "Anthropic", anthropic: true,
			answer:  anthropicAnswer(content),
			calls:   []Call{{"c1", "t1", `{"key": "<1>"}`}, {"c2", "t2", "{}"}},
			results: []Result{{ID: "c2", Text: "two", Failed: true}, {ID: "c1", Text: "one"}},
			want: []string{
				`{"role":"assistant","content":` + content + `}`,
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"one"},{"type":"tool_result","tool_use_id":"c2","content":"two","is_error":true}]}`,
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			last := openAIAnswer(`{"role":"assistant","content":"done"}`)
			if c.anthropic {
				last = anthropicAnswer(`[{"type":"text","text":"done"}]`)
			}
			p := newProvider(t, c.answer, last)
			v := start(t, c.anthropic, p.url, Target{Key: key}, tools)
			if calls := next(t, v); !slices.Equal(calls, c.calls) {
				t.Fatalf("calls = %q, want %q", calls, c.calls)
			}
			if calls := next(t, v, c.results...); len(calls) != 0 {
				t.Errorf("calls at the end = %q", calls)
			}
			first, second := p.messages(t, 0), p.messages(t, 1)
			if !slices.Equal(second[:len(first)], first) {
				t.Errorf("the second request starts with %q, want %q", second[:len(first)], first)
			}
			if got := second[len(first):]; !slices.Equal(got, c.want) {
				t.Errorf("sent back\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// TestResultsWithoutText: each call gets a result with a text, unless it worked
// and gave none.
func TestResultsWithoutText(t *testing.T) {
	t.Parallel()
	results := []Result{{ID: "failed", Failed: true}, {ID: "worked"}, {ID: "unknown", Text: "dropped"}}
	for _, c := range []struct {
		name      string
		anthropic bool
		answer    string
		want      []string
	}{
		{"OpenAI", false, openAIAnswer(`{"tool_calls":[{"id":"failed","function":{"name":"t1"}},{"id":"worked","function":{"name":"t1"}},{"id":"none","function":{"name":"t1"}}]}`),
			[]string{
				`{"role":"tool","tool_call_id":"failed","content":"no result"}`,
				`{"role":"tool","tool_call_id":"worked","content":""}`,
				`{"role":"tool","tool_call_id":"none","content":"no result"}`,
			}},
		{"Anthropic", true, anthropicAnswer(`[{"type":"tool_use","id":"failed","name":"t1"},{"type":"tool_use","id":"worked","name":"t1"},{"type":"tool_use","id":"none","name":"t1"}]`),
			[]string{`{"role":"user","content":[{"type":"tool_result","tool_use_id":"failed","content":"no result","is_error":true},` +
				`{"type":"tool_result","tool_use_id":"worked","content":""},` +
				`{"type":"tool_result","tool_use_id":"none","content":"no result","is_error":true}]}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newProvider(t, c.answer, `{"choices":[{"message":{"content":"done"}}],"content":[]}`)
			v := start(t, c.anthropic, p.url, Target{}, tools)
			next(t, v)
			next(t, v, results...)
			sent := p.messages(t, 1)
			if got := sent[len(p.messages(t, 0))+1:]; !slices.Equal(got, c.want) {
				t.Errorf("results\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestConversationOverHTTPS(t *testing.T) {
	t.Parallel()
	p := &provider{answers: []string{
		openAIAnswer(`{"tool_calls":[{"id":"c1","function":{"name":"t1","arguments":"{}"}}]}`), openAIAnswer(`{"content":"done"}`),
	}}
	srv := httptest.NewTLSServer(p)
	t.Cleanup(srv.Close)
	v := start(t, false, srv.URL, Target{Key: key}, tools)
	if v.tr.TLSClientConfig == nil {
		v.tr.TLSClientConfig = &tls.Config{}
	}
	v.tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	v.tr.TLSClientConfig.RootCAs.AddCert(srv.Certificate())

	if calls := next(t, v); !slices.Equal(calls, []Call{{"c1", "t1", "{}"}}) {
		t.Fatalf("calls = %q", calls)
	}
	if calls := next(t, v, Result{ID: "c1", Text: "a page"}); len(calls) != 0 {
		t.Errorf("calls at the end = %q", calls)
	}
	sent := p.messages(t, 1)
	if want := `{"role":"tool","tool_call_id":"c1","content":"a page"}`; sent[len(sent)-1] != want {
		t.Errorf("the last message = %s, want %s", sent[len(sent)-1], want)
	}
	if got := p.headers[1].Get("Authorization"); got != "Bearer "+key {
		t.Errorf("Authorization = %q", got)
	}
	if got := v.Usage(); got != (Usage{In: 2, Out: 2}) {
		t.Errorf("usage = %s", show(got))
	}
}

func TestCallIDs(t *testing.T) {
	t.Parallel()
	call := func(id string) string {
		return `{` + id + `"type":"function","function":{"name":"t1","arguments":"{}"},"extra_content":"<s>"}`
	}
	longest := strings.Repeat("a", 256)
	turns := []struct {
		calls string
		want  []string
	}{
		{call("") + "," + call(`"id":null,`) + "," + call(`"id":"",`), []string{"call_1", "call_2", "call_3"}},
		{call(`"id":"a",`) + "," + call(`"id":"a",`), []string{"call_4", "call_5"}},
		{call(`"id":"b",`) + "," + call(`"id":"c",`), []string{"b", "c"}},
		{call(`"id":"b",`), []string{"call_6"}},      // an ID of an earlier answer
		{call(`"id":"call_7",`), []string{"call_7"}}, // the server's own
		{call(""), []string{"call_8"}},
		{call(`"id":"` + longest + `",`), []string{longest}},
		{call(`"id":"` + longest + `x",`), []string{"call_9"}},
	}
	var answers []string
	for _, turn := range turns {
		answers = append(answers, openAIAnswer(`{"content":null,"tool_calls":[`+turn.calls+`]}`))
	}
	p := newProvider(t, append(answers, openAIAnswer(`{"content":"done"}`))...)
	v := start(t, false, p.url, Target{}, tools)

	var results []Result
	var want []string // the IDs of all messages, in order
	for i, turn := range turns {
		var ids []string
		calls := next(t, v, results...)
		results = nil
		for _, c := range calls {
			ids = append(ids, c.ID)
			results = append(results, Result{ID: c.ID, Text: "a page"})
		}
		if !slices.Equal(ids, turn.want) {
			t.Fatalf("answer %d: IDs %q, want %q", i+1, ids, turn.want)
		}
		want = append(append(want, ids...), ids...)
	}
	next(t, v, results...)
	var got []string
	for _, m := range p.messages(t, len(turns)) {
		var sent struct {
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Extra    string `json:"extra_content"`
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal([]byte(m), &sent); err != nil {
			t.Fatal(err)
		}
		for _, c := range sent.ToolCalls {
			got = append(got, c.ID)
			if c.Type != "function" || c.Extra != "<s>" || c.Function.Name != "t1" || c.Function.Arguments != "{}" {
				t.Errorf("call %s lost a field: %s", c.ID, m)
			}
		}
		if sent.ToolCallID != "" {
			got = append(got, sent.ToolCallID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("IDs sent back = %q, want %q", got, want)
	}
}

func TestWithID(t *testing.T) {
	t.Parallel()
	for call, want := range map[string]string{
		`{}`:                 `{"id":"new"}`,
		` { "id" : "old" } `: `{"id":"new"}`,
		`{"a":"<\u003c", "id":null , "n": 1.0 ,"b":{"id":"in"}, "c":[1, {}],"\u0069d":"old"}`: `{"id":"new","a":"<\u003c","n": 1.0,"b":{"id":"in"},"c":[1, {}]}`,
	} {
		if got := string(withID(json.RawMessage(call), "new")); got != want {
			t.Errorf("withID(%s) = %s, want %s", call, got, want)
		}
	}
}

func TestWireSchema(t *testing.T) {
	t.Parallel()
	const deep = `{"a":{"anyOf":[{"type":"string"},{"enum":["<x>"]}],"oneOf":[],"allOf":[],"not":{},"$schema":"s"}}`
	const empty = `{"type":"object","properties":{}}`
	for in, want := range map[string]string{
		`{}`:                                     empty,
		``:                                       empty,
		`null`:                                   empty,
		`[1]`:                                    empty,
		`{"type":"object"}`:                      empty,
		`{"properties":null}`:                    empty,
		`{"type":["object","null"],"title":"T"}`: `{"title":"T","type":"object","properties":{}}`,
		`{"$schema":"s","type":"object","anyOf":[{}],"oneOf":[{}],"allOf":[{}],"not":{},"enum":[1],"required":["a"],"properties":` + deep + `}`: `{"type":"object","required":["a"],"properties":` + deep + `}`,
	} {
		var g, w any
		got := wireSchema(json.RawMessage(in))
		if err := json.Unmarshal(got, &g); err != nil {
			t.Fatalf("%s: %v: %s", in, err, got)
		}
		_ = json.Unmarshal([]byte(want), &w)
		if !reflect.DeepEqual(g, w) {
			t.Errorf("wireSchema(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	n := func(n int64) *int64 { return &n }
	for _, c := range []struct {
		name      string
		anthropic bool
		usage     string
		want      Usage
	}{
		{"OpenAI", false, `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":60},"completion_tokens":50,"completion_tokens_details":{"reasoning_tokens":20},"total_tokens":150}`,
			Usage{In: 40, Out: 30, CacheRead: n(60), Reasoning: n(20)}},
		{"OpenAI, reasoning on top", false, `{"prompt_tokens":100,"completion_tokens":50,"completion_tokens_details":{"reasoning_tokens":20},"total_tokens":170}`,
			Usage{In: 100, Out: 50, Reasoning: n(20)}},
		{"OpenAI, reasoning only in the total", false, `{"prompt_tokens":100,"completion_tokens":50,"total_tokens":170}`,
			Usage{In: 100, Out: 50, Reasoning: n(20)}},
		{"OpenAI, a huge total", false, `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":9223372036854775807}`,
			Usage{Reasoning: n(maxTokens)}},
		{"OpenAI, a total below the sum", false, `{"prompt_tokens":100,"completion_tokens":50,"total_tokens":120}`,
			Usage{In: 100, Out: 50}},
		{"OpenAI, no total", false, `{"prompt_tokens":100,"completion_tokens":50,"completion_tokens_details":{"reasoning_tokens":20}}`,
			Usage{In: 100, Out: 30, Reasoning: n(20)}},
		{"OpenAI, null details", false, `{"prompt_tokens":100,"prompt_tokens_details":null,"completion_tokens":50,"completion_tokens_details":{"reasoning_tokens":null}}`,
			Usage{In: 100, Out: 50}},
		{"OpenAI, more parts than the whole", false, `{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":60},"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":20},"total_tokens":15}`,
			Usage{CacheRead: n(60), Reasoning: n(20)}},
		{"OpenAI, below 0", false, `{"prompt_tokens":-10,"prompt_tokens_details":{"cached_tokens":-5},"completion_tokens":-5}`,
			Usage{CacheRead: n(0)}},
		{"OpenAI, too large to add up", false, `{"prompt_tokens":9223372036854775807,"completion_tokens":1}`,
			Usage{In: maxTokens, Out: 1}},
		{"OpenAI, no usage", false, `null`, Usage{Missing: true}},
		{"OpenAI, empty usage", false, `{}`, Usage{Missing: true}},
		{"OpenAI, odd usage", false, `"a lot"`, Usage{Missing: true}},
		{"Anthropic", true, `{"input_tokens":40,"cache_read_input_tokens":60,"cache_creation_input_tokens":5,"output_tokens":50,"output_tokens_details":{"thinking_tokens":20}}`,
			Usage{In: 40, Out: 30, CacheRead: n(60), CacheWrite: n(5), Reasoning: n(20)}},
		{"Anthropic, no details", true, `{"input_tokens":40,"cache_read_input_tokens":null,"output_tokens":50}`,
			Usage{In: 40, Out: 50}},
		{"Anthropic, no usage", true, `null`, Usage{Missing: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answer := `{"choices":[{"message":{"content":"x","tool_calls":[{"id":"c1","function":{"name":"t1","arguments":"{}"}}]}}],"usage":` + c.usage + `}`
			if c.anthropic {
				answer = `{"content":[{"type":"tool_use","id":"c1","name":"t1","input":{}}],"usage":` + c.usage + `}`
			}
			p := newProvider(t, answer, strings.Replace(answer, "c1", "c2", 1))
			v := start(t, c.anthropic, p.url, Target{}, tools)
			if got := v.Usage(); got != (Usage{}) {
				t.Errorf("before a request: %s", show(got))
			}
			next(t, v)
			once := v.Usage()
			if !reflect.DeepEqual(once, c.want) {
				t.Errorf("usage = %s, want %s", show(once), show(c.want))
			}
			next(t, v, Result{ID: "c1"})
			twice := Usage{In: 2 * c.want.In, Out: 2 * c.want.Out, Missing: c.want.Missing}
			for _, f := range []struct{ to, from **int64 }{
				{&twice.CacheRead, &c.want.CacheRead}, {&twice.CacheWrite, &c.want.CacheWrite}, {&twice.Reasoning, &c.want.Reasoning},
			} {
				if *f.from != nil {
					*f.to = n(2 * **f.from)
				}
			}
			if got := v.Usage(); !reflect.DeepEqual(got, twice) {
				t.Errorf("after two answers: %s, want %s", show(got), show(twice))
			}
			if !reflect.DeepEqual(once, c.want) {
				t.Errorf("an earlier Usage changed to %s", show(once))
			}
		})
	}
}

func show(u Usage) string {
	data, _ := json.Marshal(u)
	return string(data)
}

func TestNextErrors(t *testing.T) {
	t.Parallel()
	const secret = "words of the provider"
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, openAIAnswer(`{"content":"`+secret+`"}`))
		}
	}
	says := func(text string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }
	}
	// raw writes bytes that need not be HTTP, and closes the connection.
	raw := func(text string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, text)
		}
	}
	// stopped is an answer in the OpenAI format with this reason and message.
	stopped := func(reason, message string) http.HandlerFunc {
		return says(`{"choices":[{"finish_reason":"` + reason + `","message":` + message + `}],"usage":{"prompt_tokens":9}}`)
	}
	refusal := func(content string) http.HandlerFunc {
		return says(`{"stop_reason":"Refusal","content":` + content + `,"usage":{"input_tokens":9}}`)
	}
	sized := func(n int) http.HandlerFunc {
		return says(openAIAnswer(`{"content":"` + strings.Repeat("x", n-len(openAIAnswer(`{"content":""}`))) + `"}`))
	}
	const (
		unread   = "the model's answer could not be read"
		cutOff   = "the model's answer was cut off"
		blocked  = "the provider blocked the model's answer"
		noAnswer = "the model did not answer"
	)
	for _, c := range []struct {
		name      string
		anthropic bool
		handler   http.HandlerFunc
		want      string
		usage     Usage
	}{
		{"401", false, status(401), "the model refused the key (HTTP 401)", Usage{}},
		{"403", true, status(403), "the model refused the key (HTTP 403)", Usage{}},
		{"404", false, status(404), "the provider does not know this model or address (HTTP 404)", Usage{}},
		{"429", false, status(429), "the model is over its rate limit or quota (HTTP 429)", Usage{}},
		{"500", false, status(500), "the model answered with an error (HTTP 500)", Usage{}},
		{"400", true, status(400), "the model answered with an error (HTTP 400)", Usage{}},
		{"a redirect", false, status(307), "the model answered with an error (HTTP 307)", Usage{}},
		{"101", false, raw("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n" + secret),
			"the model answered with an error (HTTP 101)", Usage{}},
		{"not JSON", false, says("<html>" + secret), unread, Usage{Missing: true}},
		{"an error with status 200", false, says(`{"error":{"message":"` + secret + `"}}`), unread, Usage{Missing: true}},
		{"no message", false, says(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`), unread, Usage{In: 3, Out: 2}},
		{"a call that is a text", false, says(openAIAnswer(`{"tool_calls":["` + secret + `"]}`)), unread, Usage{In: 1, Out: 1}},
		{"a call that is null", false, says(openAIAnswer(`{"tool_calls":[null]}`)), unread, Usage{In: 1, Out: 1}},
		{"Anthropic, no content", true, says(`{"type":"error","error":{"message":"` + secret + `"}}`), unread, Usage{Missing: true}},
		{"Anthropic, content is a text", true, says(anthropicAnswer(`"` + secret + `"`)), unread, Usage{In: 1, Out: 1}},
		{"Anthropic, a call with no ID", true, says(anthropicAnswer(`[{"type":"tool_use","name":"t1","input":{}}]`)), unread, Usage{In: 1, Out: 1}},
		{"Anthropic, an ID twice", true, says(anthropicAnswer(`[{"type":"tool_use","id":"a","name":"t1"},{"type":"tool_use","id":"a","name":"t1"}]`)), unread, Usage{In: 1, Out: 1}},
		{"Anthropic, an ID of 257 bytes", true, says(anthropicAnswer(`[{"type":"tool_use","id":"` + strings.Repeat("a", 257) + `","name":"t1"}]`)), unread, Usage{In: 1, Out: 1}},
		{"1 MiB", false, sized(1 << 20), "", Usage{In: 1, Out: 1}},
		{"over 1 MiB", false, sized(1<<20 + 1), "the model's answer was too large", Usage{Missing: true}},
		{"cut off", false, says(strings.Replace(openAIAnswer(`{"content":"x"}`), `"stop"`, `"length"`, 1)), cutOff, Usage{In: 1, Out: 1}},
		{"Anthropic, cut off", true, says(strings.Replace(anthropicAnswer(`[]`), "end_turn", "max_tokens", 1)), cutOff, Usage{In: 1, Out: 1}},
		{"Anthropic, context full", true, says(strings.Replace(anthropicAnswer(`[]`), "end_turn", "model_context_window_exceeded", 1)), cutOff, Usage{In: 1, Out: 1}},
		{"content_filter", false, stopped("content_filter", `{"content":null}`), blocked, Usage{In: 9}},
		{"content_filter, no message", false, stopped("content_filter", `null`), blocked, Usage{In: 9}},
		{"refusal", false, stopped("refusal", `{"content":"`+secret+`"}`), blocked, Usage{In: 9}},
		{"error", false, stopped("ERROR", `{"content":""}`), blocked, Usage{In: 9}},
		{"malformed_function_call", false, stopped("MALFORMED_FUNCTION_CALL", `{}`), blocked, Usage{In: 9}},
		// As Gemini writes it in this format.
		{"malformed_function_call after a word", false, stopped("function_call_filter: MALFORMED_FUNCTION_CALL", `{}`), blocked, Usage{In: 9}},
		{"content_filter before a word", false, stopped("content_filter: RECITATION", `{}`), blocked, Usage{In: 9}},
		{"unknown words", false, stopped("stop: no error here", `{"content":"done"}`), "", Usage{In: 9}},
		{"the text of a refusal", false, stopped("stop", `{"content":null,"refusal":"`+secret+`"}`), blocked, Usage{In: 9}},
		{"an empty refusal", false, stopped("stop", `{"content":"done","refusal":""}`), "", Usage{In: 9}},
		{"a refusal that is no text", false, stopped("stop", `{"content":"done","refusal":false}`), "", Usage{In: 9}},
		{"an unknown reason", false, stopped("eos_token", `{"content":"done"}`), "", Usage{In: 9}},
		{"Anthropic, refusal", true, refusal(`[]`), blocked, Usage{In: 9}},
		{"Anthropic, refusal with a text", true, refusal(`[{"type":"text","text":"` + secret + `"}]`), blocked, Usage{In: 9}},
		{"Anthropic, refusal with no content", true, refusal(`null`), blocked, Usage{In: 9}},
		{"Anthropic, an unknown reason", true, says(strings.Replace(anthropicAnswer(`[]`), "end_turn", "pause_turn", 1)), "", Usage{In: 1, Out: 1}},
		{"a closed connection", false, raw(""), noAnswer, Usage{Missing: true}},
		{"half an answer", false, raw("HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n{" + secret), noAnswer, Usage{Missing: true}},
		{"not HTTP", false, raw(secret + "\r\n\r\n"), noAnswer, Usage{Missing: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v := start(t, c.anthropic, serve(t, c.handler), Target{Key: key}, tools)
			calls, err := v.Next(t.Context(), nil)
			if c.want == "" {
				if err != nil || len(calls) != 0 {
					t.Errorf("Next = %q, %v", calls, err)
				}
			} else {
				var e *Error
				if !errors.As(err, &e) || err.Error() != c.want || *e != (Error{Text: c.want}) {
					t.Errorf("Next = %q, %+v, want %q and not public", calls, err, c.want)
				}
			}
			if got := v.Usage(); got != c.usage {
				t.Errorf("usage = %s, want %s", show(got), show(c.usage))
			}
			if !v.Asked() {
				t.Error("the provider got the request, and Asked is false")
			}
		})
	}

	// Nothing is reached, so no tokens can be used. The address rule refuses fe80::1 before a connection
	// starts, and with no zone it can't be sent anywhere.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	for _, address := range []string{"http://" + ln.Addr().String(), "http://[fe80::1]", "https://[fe80::1]", "ftp://docs.example.com", "http://"} {
		v := start(t, false, address, Target{Key: key}, nil)
		_, err := v.Next(t.Context(), nil)
		var e *Error
		if !errors.As(err, &e) || *e != (Error{Text: noAnswer}) {
			t.Errorf("%s: %+v, want %q", address, err, noAnswer)
		}
		if got := v.Usage(); got != (Usage{}) || v.Asked() {
			t.Errorf("%s: usage = %s, want none missing; asked = %t", address, show(got), v.Asked())
		}
	}
}

// filled is an answer of n bytes: around with a list of items in place of %s.
func filled(around, item string, n int) []byte {
	n = (n - len(around)) / (len(item) + 1)
	return []byte(strings.Replace(around, "%s", strings.TrimSuffix(strings.Repeat(item+",", n), ","), 1))
}

// A provider can fill its answer with tiny items, and each takes far more memory
// than its bytes. Not parallel: the memory is that of the whole process, and no
// parallel test runs beside this one.
func TestAnswerMemory(t *testing.T) {
	const unread = "the model's answer could not be read"
	const message = `{"choices":[{"message":{"content":null,"tool_calls":[%s]}}]}`
	for _, c := range []struct {
		name         string
		wire         wire
		around, item string
		want         string
	}{
		{"calls", &openAI{used: map[string]bool{}}, message, `{}`, unread},
		{"calls that are null", &openAI{used: map[string]bool{}}, message, `null`, unread},
		{"choices", &openAI{used: map[string]bool{}}, `{"choices":[{"message":{"content":"done"}},%s]}`, `{}`, ""},
		{"Anthropic, blocks", anthropic{}, `{"content":[%s]}`, `{}`, unread},
		{"Anthropic, calls", anthropic{}, `{"content":[%s]}`, `{"type":"tool_use"}`, unread},
	} {
		data := filled(c.around, c.item, maxAnswer)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		a, problem := c.wire.read(data)
		runtime.ReadMemStats(&after)
		if problem != c.want || len(a.calls) != 0 {
			t.Errorf("%s: %d calls, problem %q, want %q", c.name, len(a.calls), problem, c.want)
		}
		if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 16 {
			t.Errorf("%s: an answer of %d bytes took %d MiB", c.name, len(data), mib)
		}
	}
}

// What goes back to the provider is about as large as what came from it, also
// when the provider picks the texts that grow: < and bytes that are not UTF-8
// are 6 and 3 times as long in most JSON encoders.
func TestConversationSize(t *testing.T) {
	t.Parallel()
	const unread = "the model's answer could not be read"
	const openAICall = `{"id":"%ID","function":{"name":"t1","arguments":"%FILL"}}`
	long := func(c string) string { return strings.Repeat(c, maxAnswer/128-200) }
	for _, c := range []struct {
		name      string
		anthropic bool
		// call is one of 128. %ID is unique, and %FILL is as many < as fit.
		call, want string
	}{
		{"arguments of <, no ID", false, `{"function":{"name":"t1","arguments":"%FILL"}}`, ""},
		{"another field of <, no ID", false, `{"x":["%FILL"],"function":{"name":"t1"}}`, ""},
		{"a name that is not UTF-8, no ID", false, `{"` + long("\xff") + `":0,"function":{"name":"t1"}}`, ""},
		{"long IDs of <", false, strings.Replace(openAICall, "%ID", "%ID"+long("<"), 1), ""},
		{"long IDs that are not UTF-8", false, strings.Replace(openAICall, "%ID", "%ID"+long("\xff"), 1), ""},
		{"the longest IDs", false, strings.Replace(openAICall, "%ID", "%ID"+strings.Repeat("<", 248), 1), ""},
		{"Anthropic, long IDs of <", true, `{"type":"tool_use","id":"%ID` + long("<") + `","name":"t1"}`, unread},
		{"Anthropic, the longest IDs", true, `{"type":"tool_use","id":"%ID` + strings.Repeat("<", 248) + `","name":"t1","input":{"key":"%FILL"}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answer := func(n int) string {
				wrap := openAIAnswer(`{"tool_calls":[%s]}`)
				if c.anthropic {
					wrap = anthropicAnswer(`[%s]`)
				}
				var calls []string
				for i := range 128 {
					call := strings.Replace(c.call, "%ID", fmt.Sprintf("%d-%06d", n, i), 1)
					room := (maxAnswer-len(wrap))/128 - len(call) + len("%FILL") - 1
					calls = append(calls, strings.Replace(call, "%FILL", strings.Repeat("<", max(room, 0)), 1))
				}
				return strings.Replace(wrap, "%s", strings.Join(calls, ","), 1)
			}
			var last []byte // the body of the last request
			var requests int
			v := start(t, c.anthropic, serve(t, func(w http.ResponseWriter, r *http.Request) {
				last, _ = io.ReadAll(r.Body)
				_, _ = io.WriteString(w, answer(requests))
				requests++
			}), Target{}, tools)
			for range 6 {
				calls, err := v.Next(t.Context(), nil)
				if c.want != "" {
					if err == nil || err.Error() != c.want {
						t.Errorf("%d calls, %v; want %q", len(calls), err, c.want)
					}
					return
				}
				if err != nil || len(calls) != 128 {
					t.Fatalf("%d calls, %v", len(calls), err)
				}
			}
			// 5 answers and the results of their calls, whose IDs are there again.
			const room = maxAnswer / 2
			if len(last) > 5*maxAnswer+room || !json.Valid(last) {
				t.Errorf("the last request has %d KiB, valid %v", len(last)>>10, json.Valid(last))
			}
			held := 0
			for _, m := range v.messages {
				held += cap(m)
			}
			if held > 6*maxAnswer+room {
				t.Errorf("the conversation holds %d KiB", held>>10)
			}
		})
	}
}

// A reason that is about a blocked answer does not matter when there are calls.
func TestBlockedWithCalls(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		wire   wire
		answer string
	}{
		"OpenAI": {&openAI{used: map[string]bool{}},
			`{"choices":[{"finish_reason":"error","message":{"refusal":"no","tool_calls":[{"id":"a","function":{"name":"t1"}}]}}]}`},
		"Anthropic": {anthropic{}, `{"stop_reason":"refusal","content":[{"type":"tool_use","id":"a","name":"t1"}]}`},
	} {
		if a, problem := c.wire.read([]byte(c.answer)); problem != "" || !slices.Equal(a.calls, []Call{{ID: "a", Name: "t1"}}) {
			t.Errorf("%s: calls %q, problem %q", name, a.calls, problem)
		}
	}
}

// An honest answer has a few calls, so 128 are enough for each one.
func TestMostCalls(t *testing.T) {
	t.Parallel()
	list := func(n int, item string) string {
		var items []string
		for i := range n {
			items = append(items, fmt.Sprintf(item, i))
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	for name, c := range map[string]struct {
		wire   wire
		answer func(n int) string
	}{
		"OpenAI": {&openAI{used: map[string]bool{}}, func(n int) string {
			return openAIAnswer(`{"tool_calls":` + list(n, `{"id":"c%d","function":{"name":"t1"}}`) + `}`)
		}},
		"Anthropic": {anthropic{}, func(n int) string {
			return anthropicAnswer(list(n, `{"type":"tool_use","id":"c%d","name":"t1"}`))
		}},
	} {
		if a, problem := c.wire.read([]byte(c.answer(128))); problem != "" || len(a.calls) != 128 {
			t.Errorf("%s, 128: %d calls, problem %q", name, len(a.calls), problem)
		}
		a, problem := c.wire.read([]byte(c.answer(129)))
		if problem != "the model's answer could not be read" || len(a.calls) != 0 || a.usage.Missing {
			t.Errorf("%s, 129: %d calls, problem %q, usage %s", name, len(a.calls), problem, show(a.usage))
		}
	}
}

// from is a connection that says it goes to another address.
type from struct {
	net.Conn
	remote net.Addr
}

func (f from) RemoteAddr() net.Addr { return f.remote }

func TestPublicError(t *testing.T) {
	t.Parallel()
	address := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	for ip, public := range map[string]bool{
		"192.0.2.1": true, "::ffff:192.0.2.1": true, "2001:db8::1": true, "10.0.0.5": false, "::1": false, "fd00::5": false,
	} {
		v := start(t, false, address, Target{}, nil)
		dial := v.tr.DialContext
		v.tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			return from{conn, &net.TCPAddr{IP: net.ParseIP(ip), Port: 80}}, err
		}
		_, err := v.Next(t.Context(), nil)
		var e *Error
		if !errors.As(err, &e) || e.Public != public || e.Text != "the model refused the key (HTTP 401)" {
			t.Errorf("%s: %+v, want public %t", ip, err, public)
		}
	}
}

func TestNextRequest(t *testing.T) {
	t.Parallel()
	const properties = `{"key":{"type":"string"}}`
	for _, c := range []struct {
		name      string
		anthropic bool
		target    Target
		tools     []Tool
		header    map[string]string
		want      string
	}{
		{"OpenAI", false, Target{Key: key, MaxOutput: 500}, tools,
			map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json", "X-Api-Key": ""},
			`{"model":"m","tools":[{"type":"function","function":{"name":"t1","description":"Reads a ticket","parameters":{"type":"object","properties":` + properties + `}}}],
			"messages":[{"role":"system","content":"the system"},{"role":"user","content":"the text"}]}`},
		{"OpenAI, no key and no tools", false, Target{}, nil, map[string]string{"Authorization": ""},
			`{"model":"m","messages":[{"role":"system","content":"the system"},{"role":"user","content":"the text"}]}`},
		{"Anthropic", true, Target{Key: key}, tools,
			map[string]string{"X-Api-Key": key, "Anthropic-Version": "2023-06-01", "Content-Type": "application/json", "Authorization": ""},
			`{"model":"m","max_tokens":16000,"system":"the system","tools":[{"name":"t1","description":"Reads a ticket","input_schema":{"type":"object","properties":` + properties + `}}],
			"messages":[{"role":"user","content":"the text"}]}`},
		{"Anthropic, a lower limit, no key and no tools", true, Target{MaxOutput: 8192}, nil, map[string]string{"X-Api-Key": "", "Authorization": ""},
			`{"model":"m","max_tokens":8192,"system":"the system","messages":[{"role":"user","content":"the text"}]}`},
		{"Anthropic, a higher limit", true, Target{MaxOutput: 64000}, nil, nil,
			`{"model":"m","max_tokens":16000,"system":"the system","messages":[{"role":"user","content":"the text"}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newProvider(t, `{"choices":[{"message":{"content":"x"}}],"content":[]}`)
			next(t, start(t, c.anthropic, p.url, c.target, c.tools))
			var got, want any
			_ = json.Unmarshal(p.bodies[0], &got)
			if err := json.Unmarshal([]byte(c.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("request = %s\nwant %s", p.bodies[0], c.want)
			}
			for name, value := range c.header {
				if p.headers[0].Get(name) != value {
					t.Errorf("header %s = %q, want %q", name, p.headers[0].Get(name), value)
				}
				if value == "" && p.headers[0].Values(name) != nil {
					t.Errorf("header %s is sent empty", name)
				}
			}
		})
	}
}

func TestStart(t *testing.T) {
	t.Parallel()
	c := NewClient()
	for _, r := range []struct {
		provider, base string
		want           error
	}{
		{"custom", "", modelcheck.ErrNoAddress},
		{"custom", "https://llm.example.com/v1?x=", modelcheck.ErrQueryOrFragment},
	} {
		if _, err := c.Start(Target{Provider: r.provider, BaseURL: r.base, Key: key}, "", "", nil); err != r.want {
			t.Errorf("Start(%q, %q): %v, want %v", r.provider, r.base, err, r.want)
		}
	}
	// Go's own error quotes the address.
	_, err := c.Start(Target{Provider: "custom", BaseURL: "https://llm.example.com:" + key}, "", "", nil)
	if err == nil || err.Error() != "the model did not answer" {
		t.Errorf("an address that is not one: %v", err)
	}

	// A model may be on http:// at a public address. A UDP dial runs the
	// address check and sends nothing; 192.0.2.1 is for documents only.
	for address, want := range map[string]error{"192.0.2.1:80": nil, "169.254.169.254:80": netguard.ErrLinkLocal} {
		conn, err := c.http.DialContext(t.Context(), "udp", address)
		if err == nil {
			conn.Close()
		}
		if (want != nil && !errors.Is(err, want)) || errors.Is(err, netguard.ErrPublicHTTP) {
			t.Errorf("%s: %v, want %v", address, err, want)
		}
	}
}

// reads is a connection that calls again when a Read starts after one that
// gave the headers.
type reads struct {
	net.Conn
	started atomic.Int32
	again   func()
}

func (r *reads) Read(b []byte) (int, error) {
	if r.started.Add(1) == 2 {
		r.again()
	}
	return r.Conn.Read(b)
}

// TestNextEndsWithContext has providers that never finish. The context ends
// when the client waits for the part that never comes.
func TestNextEndsWithContext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		inBody  bool // the context ends while the client reads the body
		size    int  // of the request
		missing bool // the model may have used tokens
		answer  func(w http.ResponseWriter, done <-chan struct{})
	}{
		{name: "no answer", missing: true},
		// The request is larger than the buffers, so the client's write waits:
		// the model never got it whole.
		{name: "a request that nobody reads", size: 16 << 20},
		{name: "a body that stops", inBody: true, missing: true, answer: func(w http.ResponseWriter, _ <-chan struct{}) {
			_, _ = io.WriteString(w, `{"choices":`)
			_ = http.NewResponseController(w).Flush()
		}},
		// Nothing comes out of an endless gzip of empty blocks, so the size
		// limit never ends it.
		{name: "an endless gzip", inBody: true, missing: true, answer: func(w http.ResponseWriter, done <-chan struct{}) {
			w.Header().Set("Content-Encoding", "gzip")
			zw, out := gzip.NewWriter(w), http.NewResponseController(w)
			for {
				select {
				case <-done:
					return
				default:
				}
				if zw.Flush() != nil || out.Flush() != nil {
					return
				}
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			address := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				if !c.inBody {
					cancel()
				} else {
					c.answer(w, done)
				}
				<-done
			})
			v := start(t, false, address, Target{}, nil)
			v.head = append(bytes.Repeat([]byte(" "), c.size), v.head...)
			if c.inBody {
				dial := v.tr.DialContext
				v.tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					return &reads{Conn: conn, again: cancel}, err
				}
			}
			ended := make(chan error, 1)
			go func() {
				_, err := v.Next(ctx, nil)
				ended <- err
			}()
			select {
			case err := <-ended:
				if err == nil || err.Error() != "the model did not answer" {
					t.Errorf("Next: %v", err)
				}
				if v.Usage().Missing != c.missing {
					t.Errorf("usage = %s, want missing %t", show(v.Usage()), c.missing)
				}
				if v.Asked() != c.missing {
					t.Errorf("asked = %t, want %t", v.Asked(), c.missing)
				}
			case <-time.After(5 * time.Second): // only a broken client waits for it
				t.Error("Next did not end with its context")
			}
			close(done)
		})
	}
}

// TestKeyNeverShown is not parallel: it takes the standard logger over.
func TestKeyNeverShown(t *testing.T) {
	target := Target{Provider: "custom", Model: "m", BaseURL: "https://llm.example.com", Key: key}
	c := NewClient()
	v, err := c.Start(target, "", "the text", nil)
	if err != nil {
		t.Fatal(err)
	}
	logs := func(f func()) string {
		var out bytes.Buffer
		old := log.Writer()
		log.SetOutput(&out)
		defer log.SetOutput(old)
		f()
		return out.String()
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		for _, value := range []any{target, &target, []Target{target}, v, c} {
			text := fmt.Sprintf(verb, value)
			if strings.Contains(text, key) || strings.Contains(text, fmt.Sprintf("%x", key)) || strings.Contains(text, "the text") {
				t.Errorf("%s of %T: %s", verb, value, text)
			}
		}
	}
	if data, _ := json.Marshal(target); strings.Contains(string(data), key) {
		t.Errorf("JSON: %s", data)
	}

	// The provider says the key back: in an answer that is not HTTP, in an
	// error, and after a whole answer, which net/http would log.
	whole := openAIAnswer(`{"content":"` + key + `"}`)
	for name, head := range map[string]string{
		"not HTTP":        "",
		"an error":        "HTTP/1.1 401 " + key + "\r\nX-Key: " + key + "\r\nContent-Length: 11\r\n\r\n",
		"after an answer": fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(whole), whole),
	} {
		closed := make(chan struct{})
		address := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			defer close(closed)
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, head+key+"\r\n\r\n")
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(io.Discard, conn) // until the client closes
		})
		out := logs(func() {
			_, err = start(t, false, address, Target{Key: key}, nil).Next(t.Context(), nil)
			<-closed
		})
		if (err == nil) != (name == "after an answer") || strings.Contains(fmt.Sprintf("%+v %#v", err, err), key) {
			t.Errorf("%s: %+v", name, err)
		}
		if out != "" {
			t.Errorf("%s: the log holds %q", name, out)
		}
	}
}
