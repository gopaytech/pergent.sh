package modelcheck

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func bodyOf(t *testing.T, r *http.Request) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNewRequestOpenAICompatible(t *testing.T) {
	req, err := NewRequest(context.Background(), "alibaba", "m", "https://llm.example.com/compatible-mode/v1/", "k")
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPost {
		t.Fatalf("method %s", req.Method)
	}
	if got := req.URL.String(); got != "https://llm.example.com/compatible-mode/v1/chat/completions" {
		t.Fatalf("url %s", got)
	}
	if req.Header.Get("Authorization") != "Bearer k" || req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", req.Header)
	}
	want := `{"model":"m","messages":[{"role":"user","content":"Reply with OK"}]}`
	if req.ContentLength != int64(len(want)) || req.GetBody == nil {
		t.Fatalf("ContentLength %d, GetBody set: %t", req.ContentLength, req.GetBody != nil)
	}
	if got := bodyOf(t, req); got != want {
		t.Fatalf("body %s", got)
	}
}

func TestNewRequestQuotedModelStaysJSON(t *testing.T) {
	req, err := NewRequest(context.Background(), "x", `a"b`, "https://llm.example.com", "k")
	if err != nil {
		t.Fatal(err)
	}
	if got := bodyOf(t, req); !strings.Contains(got, `"model":"a\"b"`) {
		t.Fatalf("body %s", got)
	}
}

func TestNewRequestAnthropic(t *testing.T) {
	req, err := NewRequest(context.Background(), "anthropic", "m", "", "k")
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://api.anthropic.com/v1/messages" {
		t.Fatalf("url %s", req.URL)
	}
	if req.Header.Get("x-api-key") != "k" || req.Header.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("headers %v", req.Header)
	}
	if req.Header.Get("Authorization") != "" {
		t.Fatal("Authorization must not be set")
	}
	if got := bodyOf(t, req); !strings.Contains(got, `"max_tokens":16`) {
		t.Fatalf("body %s", got)
	}
}

func TestNewRequestAnthropicWithBaseURL(t *testing.T) {
	req, err := NewRequest(context.Background(), "anthropic", "m", "https://llm.example.com/v1", "k")
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://llm.example.com/v1/chat/completions" {
		t.Fatalf("url %s", req.URL)
	}
	if req.Header.Get("Authorization") != "Bearer k" || req.Header.Get("x-api-key") != "" {
		t.Fatalf("headers %v", req.Header)
	}
	if strings.Contains(bodyOf(t, req), "max_tokens") {
		t.Fatal("no token limit expected")
	}
}

func TestNewRequestTable(t *testing.T) {
	cases := map[string]string{
		"openai":     "https://api.openai.com/v1",
		"google":     "https://generativelanguage.googleapis.com/v1beta/openai",
		"deepseek":   "https://api.deepseek.com/v1",
		"openrouter": "https://openrouter.ai/api/v1",
		"groq":       "https://api.groq.com/openai/v1",
		"mistral":    "https://api.mistral.ai/v1",
		"xai":        "https://api.x.ai/v1",
	}
	for p, u := range cases {
		req, err := NewRequest(context.Background(), p, "m", "", "k")
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if req.URL.String() != u+"/chat/completions" {
			t.Errorf("%s: url %s", p, req.URL)
		}
		if req.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("%s: headers %v", p, req.Header)
		}
	}
}

func TestPrepare(t *testing.T) {
	for _, c := range []struct {
		provider, base, url string
		anthropic           bool
	}{
		{"anthropic", "", "https://api.anthropic.com/v1/messages", true},
		{"anthropic", "https://llm.example.com/v1/", "https://llm.example.com/v1/chat/completions", false},
		{"openai", "", "https://api.openai.com/v1/chat/completions", false},
	} {
		req, anthropic, err := Prepare(context.Background(), c.provider, c.base, "")
		if err != nil {
			t.Fatal(err)
		}
		if req.Method != http.MethodPost || req.URL.String() != c.url || anthropic != c.anthropic || req.Body != nil {
			t.Errorf("%s %q: %s %s, anthropic %t, body %v", c.provider, c.base, req.Method, req.URL, anthropic, req.Body)
		}
		if req.Header.Values("Authorization") != nil || req.Header.Values("x-api-key") != nil {
			t.Errorf("%s %q: a key header without a key", c.provider, c.base)
		}
	}
}

func TestNewRequestNoAddress(t *testing.T) {
	_, err := NewRequest(context.Background(), "custom", "m", "", "k")
	if err != ErrNoAddress {
		t.Fatalf("err %v", err)
	}
	if ErrNoAddress.Error() != "pergent cannot test this provider without a base URL" {
		t.Fatal(ErrNoAddress.Error())
	}
}

// A query or a fragment in the base URL would let the caller pick the path
// that is sent: "/admin/purge#" sends POST /admin/purge. Nothing is built.
func TestNewRequestQueryOrFragment(t *testing.T) {
	for _, base := range []string{
		"http://llm.example.com/admin/purge?x=",
		"http://llm.example.com/v1?",
		"http://llm.example.com/v1?/",
		"http://llm.example.com/admin/purge#",
		"http://llm.example.com/v1#part",
	} {
		for _, provider := range []string{"custom", "anthropic"} {
			req, err := NewRequest(context.Background(), provider, "m", base, "k")
			if err != ErrQueryOrFragment {
				t.Errorf("%s %q: req %v, err %v", provider, base, req, err)
			}
		}
	}
	if ErrQueryOrFragment.Error() != "a base URL with a query or a fragment cannot be tested" {
		t.Fatal(ErrQueryOrFragment.Error())
	}
}

func do(t *testing.T, url, key string, ctx context.Context) Result {
	t.Helper()
	req, err := NewRequest(ctx, "custom", "m", url, key)
	if err != nil {
		t.Fatal(err)
	}
	return Run(ctx, Client(http.DefaultClient), req, key)
}

func TestRunOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Millisecond)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	r := do(t, srv.URL, "secret", context.Background())
	if !r.OK || r.Status != 200 || r.MS <= 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRunRedactsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, "bad key sk-secret-1 and again sk-secret-1")
	}))
	defer srv.Close()
	r := do(t, srv.URL, "sk-secret-1", context.Background())
	if r.OK || r.Status != 401 {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Body, "sk-secret-1") || !strings.Contains(r.Body, "[REDACTED]") {
		t.Fatalf("body %q", r.Body)
	}
}

func TestRunCutsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("a", 6*1024))
	}))
	defer srv.Close()
	r := do(t, srv.URL, "k", context.Background())
	if len(r.Body) != 4096 {
		t.Fatalf("len %d", len(r.Body))
	}
}

func TestRunNoRedirect(t *testing.T) {
	var hit int32
	mux := http.NewServeMux()
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hit, 1)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	r := do(t, srv.URL, "k", context.Background())
	if r.Status != 302 || r.OK {
		t.Fatalf("%+v", r)
	}
	if atomic.LoadInt32(&hit) != 0 {
		t.Fatal("redirect was followed")
	}
}

func TestRunCannotReach(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	r := do(t, url, "k", context.Background())
	if r.Status != 0 || r.Reason != "cannot reach the host" || r.OK || r.Body == "" {
		t.Fatalf("%+v", r)
	}
}

func TestRunErrorTextRedacted(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	// NewRequest refuses a query; a request built by hand still has the key in its URL.
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1?key=topsecret", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), Client(http.DefaultClient), req, "topsecret")
	if r.Status != 0 || strings.Contains(r.Body, "topsecret") || !strings.Contains(r.Body, "[REDACTED]") {
		t.Fatalf("%+v", r)
	}
}

func TestRunTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := do(t, srv.URL, "k", ctx)
	if r.Status != 0 || r.Reason != "no answer in 30 seconds" {
		t.Fatalf("%+v", r)
	}
}

func TestRunClientCopy(t *testing.T) {
	base := &http.Client{}
	c := Client(base)
	if c.Timeout != 30*time.Second || c.CheckRedirect == nil || base.Timeout != 0 {
		t.Fatalf("%+v %+v", c, base)
	}
}

func TestRunKeyAcrossCut(t *testing.T) {
	const key = "ZQXW-secret-key-12345"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("a", 4090)+key+strings.Repeat("b", 500))
	}))
	defer srv.Close()
	r := do(t, srv.URL, key, context.Background())
	if len(r.Body) > 4096 {
		t.Fatalf("len %d", len(r.Body))
	}
	for n := 4; n <= len(key); n++ {
		if strings.Contains(r.Body, key[:n]) {
			t.Fatalf("key prefix %q in body", key[:n])
		}
	}
}

func TestRunCutKeepsUTF8(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a"+strings.Repeat("é", 3000))
	}))
	defer srv.Close()
	r := do(t, srv.URL, "k", context.Background())
	if !utf8.ValidString(r.Body) || len(r.Body) != 4095 {
		t.Fatalf("valid=%v len=%d", utf8.ValidString(r.Body), len(r.Body))
	}
}

func TestRunErrorTextEscapedKey(t *testing.T) {
	const key = "a/b+c d&e"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base := srv.URL
	srv.Close()
	req, err := http.NewRequest(http.MethodPost, base+"/v1?key="+url.QueryEscape(key)+"&k2="+url.PathEscape(key), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), Client(http.DefaultClient), req, key)
	if r.Status != 0 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []string{key, url.QueryEscape(key), url.PathEscape(key)} {
		if strings.Contains(r.Body, bad) {
			t.Fatalf("%q in %q", bad, r.Body)
		}
	}
	if !strings.Contains(r.Body, "[REDACTED]") {
		t.Fatalf("body %q", r.Body)
	}
}

func TestRunRepeatedKeyAtLimit(t *testing.T) {
	const key = "ZQXW-secret-key-0123456789-abcdefghijklm" // 40 chars
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The read limit is 4096+40. The second copy starts 35 bytes before it.
		body := key + strings.Repeat("a", 4136-35-len(key)) + key + strings.Repeat("b", 100)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	r := do(t, srv.URL, key, context.Background())
	if len(r.Body) > 4096 {
		t.Fatalf("len %d", len(r.Body))
	}
	for n := 4; n <= len(key); n++ {
		if strings.Contains(r.Body, key[:n]) {
			t.Fatalf("key prefix %q in body", key[:n])
		}
	}
}

// Go trims a header value when it sends it, so the provider sees the key
// without its spaces and may echo it so.
func TestRunRedactsPaddedKey(t *testing.T) {
	const key = "  sk-padded-secret-9 "
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, "bad header: "+r.Header.Get("Authorization")+".")
	}))
	defer srv.Close()
	r := do(t, srv.URL, key, context.Background())
	if strings.Contains(r.Body, "sk-padded-secret-9") || !strings.Contains(r.Body, "[REDACTED]") {
		t.Fatalf("body %q", r.Body)
	}
}

// A provider may echo the key inside a JSON string: escaped as Go writes it
// (<, > and & as \u003c ...) or with "/" as "\/".
func TestRunRedactsJSONEscapedKey(t *testing.T) {
	const key = "sk/ab+cd<ef&gh"
	echoes := []string{
		`sk\/ab+cd<ef&gh`,
		`sk/ab+cd\u003cef\u0026gh`,
		`sk\/ab+cd\u003cef\u0026gh`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"bad key `+strings.Join(echoes, " ")+`"}`)
	}))
	defer srv.Close()
	r := do(t, srv.URL, key, context.Background())
	for _, bad := range append(echoes, "ab+cd") {
		if strings.Contains(r.Body, bad) {
			t.Fatalf("%q in %q", bad, r.Body)
		}
	}
	if strings.Count(r.Body, "[REDACTED]") != len(echoes) {
		t.Fatalf("body %q", r.Body)
	}
}

// A JSON-escaped copy that the read limit cut in half is dropped too. The
// first copy shrinks to [REDACTED], so the half copy falls inside 4096 bytes.
func TestRunJSONEscapedKeyAcrossCut(t *testing.T) {
	const key = "sk/ab+cd/ef-secret-77"
	echo := strings.ReplaceAll(key, "/", `\/`) // 24 bytes, the longest form
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The read limit is 4096+24. The second copy starts 20 bytes before it.
		body := echo + strings.Repeat("a", 4120-20-len(echo)) + echo + strings.Repeat("b", 100)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	r := do(t, srv.URL, key, context.Background())
	if len(r.Body) > 4096 {
		t.Fatalf("len %d", len(r.Body))
	}
	for n := 4; n <= len(echo); n++ {
		if strings.Contains(r.Body, echo[:n]) {
			t.Fatalf("key prefix %q in body", echo[:n])
		}
	}
}

// An entry that needs no key is tested with no key header at all, and its
// answer is kept as it is: an empty key redacts nothing.
func TestNoKeySendsNoKeyHeader(t *testing.T) {
	for _, tc := range []struct{ provider, baseURL string }{
		{"openai", "https://llm.example.com/v1"},
		{"anthropic", ""},
	} {
		req, err := NewRequest(context.Background(), tc.provider, "m", tc.baseURL, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{"Authorization", "x-api-key"} {
			if _, set := req.Header[http.CanonicalHeaderKey(h)]; set {
				t.Errorf("%s: header %s is set with no key: %v", tc.provider, h, req.Header)
			}
		}
	}
	if got := Redact("the answer", ""); got != "the answer" {
		t.Errorf("redact with no key = %q", got)
	}
	if got := dropKeyTail("the answer", ""); got != "the answer" {
		t.Errorf("dropKeyTail with no key = %q", got)
	}
}
