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
	"strings"
	"time"
)

// ErrNoAddress means the provider has no known URL and the entry has no base URL.
var ErrNoAddress = errors.New("pergent cannot test this provider without a base URL")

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

// NewRequest builds the one fixed test request for an entry.
func NewRequest(ctx context.Context, provider, model, baseURL, key string) (*http.Request, error) {
	msgs := []message{{Role: "user", Content: prompt}}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")

	if baseURL == "" && provider == "anthropic" {
		body, err := json.Marshal(anthropicBody{Model: model, Messages: msgs, MaxTokens: 16})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, anthropicURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", anthropicVer)
		return req, nil
	}

	if baseURL == "" {
		u, ok := providerURLs[provider]
		if !ok {
			return nil, ErrNoAddress
		}
		baseURL = u
	}
	body, err := json.Marshal(openAIBody{Model: model, Messages: msgs})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	return req, nil
}

// Result is the answer of one test. Reason is set only when Status is 0, and
// then Body holds the redacted error text.
type Result struct {
	OK     bool
	Status int
	MS     int64
	Body   string
	Reason string
}

// Client returns a copy of base with the test time limit and no redirects.
func Client(base *http.Client) *http.Client {
	c := *base
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func redact(text, key string) string {
	if key == "" {
		return text
	}
	return strings.ReplaceAll(text, key, "[REDACTED]")
}

// Run sends req and reports the answer. Every copy of key is replaced by
// [REDACTED] in the body and in the error text.
func Run(ctx context.Context, client *http.Client, req *http.Request, key string) Result {
	start := time.Now()
	elapsed := func() int64 {
		ms := time.Since(start).Milliseconds()
		if ms < 1 {
			ms = 1
		}
		return ms
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		reason := reasonNoReach
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			reason = reasonTimeout
		}
		return Result{MS: elapsed(), Body: redact(err.Error(), key), Reason: reason}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return Result{
		OK:     resp.StatusCode >= 200 && resp.StatusCode < 300,
		Status: resp.StatusCode,
		MS:     elapsed(),
		Body:   redact(string(data), key),
	}
}
