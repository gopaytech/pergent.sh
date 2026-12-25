// Package modelcheck sends one fixed request to a model provider, to test
// that a model entry (base URL, model, key) works. Method, path, headers and
// body are fixed here; only the base URL, the model and the key come from the
// entry.
package modelcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrNoAddress means the provider has no known URL and the entry has no base URL.
var ErrNoAddress = errors.New("pergent cannot test this provider without a base URL")

// ErrQueryOrFragment means the base URL has a query or a fragment. The path
// is added after the base URL, so either one would let the base URL choose
// the path that is sent.
var ErrQueryOrFragment = errors.New("a base URL with a query or a fragment cannot be tested")

const (
	timeout       = 30 * time.Second
	maxBody       = 4096
	anthropicURL  = "https://api.anthropic.com/v1/messages"
	anthropicVer  = "2023-06-01"
	prompt        = "Reply with OK"
	reasonNoReach = "cannot reach the host"
	reasonTimeout = "no answer in 30 seconds"
)

// providerURLs holds the OpenAI-compatible base URL of each known provider.
var providerURLs = map[string]string{
	"openai":     "https://api.openai.com/v1",
	"google":     "https://generativelanguage.googleapis.com/v1beta/openai",
	"deepseek":   "https://api.deepseek.com/v1",
	"openrouter": "https://openrouter.ai/api/v1",
	"groq":       "https://api.groq.com/openai/v1",
	"mistral":    "https://api.mistral.ai/v1",
	"xai":        "https://api.x.ai/v1",
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIBody struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
}

type anthropicBody struct {
	Model     string    `json:"model"`
	Messages  []message `json:"messages"`
	MaxTokens int       `json:"max_tokens"`
}

// Prepare builds a request to an entry's provider without a body: the address
// and the headers. anthropic says that the provider speaks the Anthropic
// format, and not the OpenAI one. An empty key sends no key header at all: the
// entry needs no key.
func Prepare(ctx context.Context, provider, baseURL, key string) (req *http.Request, anthropic bool, err error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil {
			return nil, false, err
		}
		// url.Parse keeps no mark of an empty fragment ("/purge#"): look for the "#".
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(baseURL, "#") {
			return nil, false, ErrQueryOrFragment
		}
	}

	anthropic = baseURL == "" && provider == "anthropic"
	address := anthropicURL
	if !anthropic {
		if baseURL == "" {
			u, ok := providerURLs[provider]
			if !ok {
				return nil, false, ErrNoAddress
			}
			baseURL = u
		}
		address = baseURL + "/chat/completions"
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, address, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if anthropic {
		if key != "" {
			req.Header.Set("x-api-key", key)
		}
		req.Header.Set("anthropic-version", anthropicVer)
	} else if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return req, anthropic, nil
}

// NewRequest builds the one fixed test request for an entry. An empty key
// sends no key header at all: the entry needs no key.
func NewRequest(ctx context.Context, provider, model, baseURL, key string) (*http.Request, error) {
	req, anthropic, err := Prepare(ctx, provider, baseURL, key)
	if err != nil {
		return nil, err
	}
	msgs := []message{{Role: "user", Content: prompt}}
	var body []byte
	if anthropic {
		body, err = json.Marshal(anthropicBody{Model: model, Messages: msgs, MaxTokens: 16})
	} else {
		body, err = json.Marshal(openAIBody{Model: model, Messages: msgs})
	}
	if err != nil {
		return nil, err
	}
	// As http.NewRequest sets it for a body of bytes.
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	req.Body, _ = req.GetBody()
	return req, nil
}

// Result is the answer of one test. Reason is set only when Status is 0, and
// then Body holds the redacted error text. For reasonNotPublic and
// reasonNotPort, Body is empty.
type Result struct {
	OK     bool
	Status int
	MS     int64
	Body   string
	Reason string
}

// Client returns a copy of base with the test time limit and no redirects. Each
// test has a connection of its own (see ownConnection), unless base has a
// RoundTripper that is not an *http.Transport.
func Client(base *http.Client) *http.Client {
	c := *base
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.Transport == nil {
		c.Transport = http.DefaultTransport
	}
	if tr, ok := c.Transport.(*http.Transport); ok {
		tr = tr.Clone()
		ownConnection(tr)
		c.Transport = tr
	}
	return &c
}

// forms lists the forms a copy of the key may take, longest first and without
// duplicates: the key and the key without its outer spaces (Go trims a header
// value when it sends it), each also URL-escaped (as in Go error text) and
// JSON-escaped (as a provider may echo it): as Go writes it, with <, > and &
// as \u003c and so on, or without those, and either one with "/" as "\/".
func forms(key string) []string {
	var out []string
	seen := map[string]bool{"": true}
	add := func(f string) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, k := range []string{key, strings.TrimSpace(key)} {
		add(k)
		add(url.QueryEscape(k))
		add(url.PathEscape(k))
		for _, f := range []string{jsonText(k, true), jsonText(k, false)} {
			add(f)
			add(strings.ReplaceAll(f, "/", `\/`))
		}
	}
	// A form inside a longer one must not break that one up before it is replaced.
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// jsonText is s as encoding/json writes it inside a JSON string, without the
// quotes; html says whether <, > and & are escaped too.
func jsonText(s string, html bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	_ = enc.Encode(s) // a string always encodes
	t := strings.TrimSuffix(b.String(), "\n")
	return t[1 : len(t)-1]
}

// Redact replaces every copy of key in text, in the forms a copy may take, with
// [REDACTED]. An empty key changes nothing.
func Redact(text, key string) string {
	if key == "" {
		return text
	}
	for _, f := range forms(key) {
		text = strings.ReplaceAll(text, f, "[REDACTED]")
	}
	return text
}

// dropKeyTail removes the longest tail that is a prefix (4 bytes or more) of
// any form of the key. Such a tail is what is left of a copy of the key that
// the read limit cut in half, and Redact cannot see it.
func dropKeyTail(text, key string) string {
	if key == "" {
		return text
	}
	drop := 0
	for _, f := range forms(key) {
		for n := len(f) - 1; n >= 4 && n > drop; n-- {
			if strings.HasSuffix(text, f[:n]) {
				drop = n
				break
			}
		}
	}
	return text[:len(text)-drop]
}

// cut shortens text to at most n bytes, never inside a UTF-8 character.
func cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

// Run sends req and reports the answer. Every copy of key is replaced by
// [REDACTED] in the body and in the error text. It ends at the time limit of
// client, whatever the server does.
func Run(ctx context.Context, client *http.Client, req *http.Request, key string) Result {
	start := time.Now()
	elapsed := func() int64 {
		ms := time.Since(start).Milliseconds()
		if ms < 1 {
			ms = 1
		}
		return ms
	}
	var cancel context.CancelFunc
	if client.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, client.Timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel() // closes the connection
	resp, err := client.Do(req.WithContext(context.WithValue(ctx, runKey{}, ctx)))
	if err != nil {
		if errors.Is(err, errNotPublic) {
			return Result{MS: elapsed(), Reason: reasonNotPublic}
		}
		if errors.Is(err, errNotPort) {
			return Result{MS: elapsed(), Reason: reasonNotPort}
		}
		// The end of ctx closes the connection, and err may tell only of that.
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		reason := reasonNoReach
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			reason = reasonTimeout
		}
		return Result{MS: elapsed(), Body: Redact(err.Error(), key), Reason: reason}
	}
	defer resp.Body.Close()
	// Read extra bytes so a key that crosses the cut is whole when redacted.
	extra := 0
	for _, f := range forms(key) {
		if len(f) > extra {
			extra = len(f)
		}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, int64(maxBody+extra)))
	return Result{
		OK:     resp.StatusCode >= 200 && resp.StatusCode < 300,
		Status: resp.StatusCode,
		MS:     elapsed(),
		Body:   dropKeyTail(cut(Redact(string(data), key), maxBody), key),
	}
}
