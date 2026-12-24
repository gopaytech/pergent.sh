package mcp

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

const token = "Bearer s3cret"

// open opens a session with the header value on the server at url.
func open(t *testing.T, url, value string) (*Session, error) {
	return NewClient("1.2.3").Open(t.Context(), Endpoint{URL: url, HeaderName: "Authorization", HeaderValue: value})
}

func mustOpen(t *testing.T, url, value string) *Session {
	t.Helper()
	s, err := open(t, url, value)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

// sent is one request as a test server reads it.
type sent struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name   string `json:"name"`
		Cursor string `json:"cursor"`
	} `json:"params"`
}

func readSent(r *http.Request) sent {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var m sent
	_ = json.Unmarshal(body, &m)
	return m
}

// on takes over the requests with that method.
func on(method string, f func(w http.ResponseWriter, r *http.Request, m sent)) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		m := readSent(r)
		if m.Method != method {
			return false
		}
		f(w, r, m)
		return true
	}
}

func reply(w http.ResponseWriter, m sent, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
}

func replyError(w http.ResponseWriter, status int, m sent, code int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": code, "message": text},
	})
}

func textPart(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// hold waits until the client gives up, and never for long.
func hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
}

func methods(requests []mcptest.Request) []string {
	var out []string
	for _, r := range requests {
		out = append(out, r.Method)
	}
	return out
}

func decode(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	return v
}

func checkHeaders(t *testing.T, what string, got http.Header, want map[string]string) {
	t.Helper()
	for name, value := range want {
		if got.Get(name) != value {
			t.Errorf("%s: header %s = %q, want %q", what, name, got.Get(name), value)
		}
	}
}

func TestOpenCurrent(t *testing.T) {
	t.Parallel()
	fake := &mcptest.Server{Token: token, Current: true, Older: true, Tools: []mcptest.Tool{{
		Name: "getPage",
		Text: func(args map[string]any) (string, bool) { return "page " + args["id"].(string), false },
	}}}
	s := mustOpen(t, fake.Start(t), token)

	got := fake.Requests()
	if !slices.Equal(methods(got), []string{"server/discover"}) {
		t.Fatalf("requests of Open: %q", methods(got))
	}
	meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "pergent.sh", "version": "1.2.3"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	checkHeaders(t, "discover", got[0].Header, map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "server/discover",
		"Authorization": token, "Mcp-Name": "", "Mcp-Session-Id": "",
	})
	if p := decode(t, got[0].Params); !reflect.DeepEqual(p, map[string]any{"_meta": meta}) {
		t.Errorf("discover params = %v", p)
	}
	want := ServerInfo{Name: "mcptest", Version: "1.0.0", Instructions: "A fake server for tests."}
	if s.Server() != want {
		t.Errorf("Server = %+v, want %+v", s.Server(), want)
	}

	text, err := s.Call(t.Context(), "getPage", map[string]json.RawMessage{"id": json.RawMessage(`"7"`)},
		map[string]string{"Region": "eu", "Title": "é", "Note": "a\nb"})
	if err != nil || text != "page 7" {
		t.Fatalf("Call = %q, %v", text, err)
	}
	s.Close()
	got = fake.Requests()
	if !slices.Equal(methods(got), []string{"server/discover", "tools/call"}) {
		t.Fatalf("requests: %q", methods(got))
	}
	checkHeaders(t, "call", got[1].Header, map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "getPage",
		"Mcp-Param-Region": "eu", "Mcp-Param-Title": "=?base64?w6k=?=", "Mcp-Param-Note": "=?base64?YQpi?=",
		"Authorization": token, "Mcp-Session-Id": "",
	})
	call := map[string]any{"name": "getPage", "arguments": map[string]any{"id": "7"}, "_meta": meta}
	if p := decode(t, got[1].Params); !reflect.DeepEqual(p, call) {
		t.Errorf("call params = %v", p)
	}

	// A value that looks encoded is encoded too, and so is such a tool name.
	const lookalike = "=?base64?eA==?="
	wrapped := "=?base64?" + base64.StdEncoding.EncodeToString([]byte(lookalike)) + "?="
	_, _ = s.Call(t.Context(), lookalike, nil, map[string]string{"Region": lookalike, "Start": "=?base64?x", "End": "x?="})
	got = fake.Requests()
	checkHeaders(t, "lookalike", got[len(got)-1].Header, map[string]string{
		"Mcp-Name": wrapped, "Mcp-Param-Region": wrapped, "Mcp-Param-Start": "=?base64?x", "Mcp-Param-End": "x?=",
	})

	// An https server that offers HTTP/2 is spoken to over HTTP/1.1.
	secure := &mcptest.Server{Current: true, Tools: []mcptest.Tool{{Name: "getPage", Text: func(map[string]any) (string, bool) { return "a page", false }}},
		Answer: func(_ http.ResponseWriter, r *http.Request) bool {
			if r.ProtoMajor != 1 {
				t.Errorf("the request came over %s", r.Proto)
			}
			return false
		}}
	client, url := startHTTP2(t, secure)
	over, err := client.Open(t.Context(), Endpoint{URL: url})
	if err != nil {
		t.Fatalf("Open over https: %v", err)
	}
	if text, err := over.Call(t.Context(), "getPage", nil, nil); err != nil || text != "a page" {
		t.Errorf("Call over https = %q, %v", text, err)
	}
	for _, tr := range []*http.Transport{client.http, client.https} {
		if p := tr.Protocols; p == nil || !p.HTTP1() || p.HTTP2() || p.UnencryptedHTTP2() {
			t.Errorf("Protocols = %v, want HTTP/1 only", p)
		}
	}

	// The certificate is checked, and so is its name.
	byName := strings.Replace(url, "127.0.0.1", "localhost", 1)
	for url, c := range map[string]*Client{url: NewClient("1.2.3"), byName: client} {
		_, err := c.Open(t.Context(), Endpoint{URL: url})
		const want = "cannot reach the server: tls: failed to verify certificate"
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("Open(%s): %v, want %q", url, err, want)
		}
	}

	// Without a header value no header is sent.
	bare := &mcptest.Server{}
	mustOpen(t, bare.Start(t), "")
	if h := bare.Requests()[0].Header; h.Values("Authorization") != nil {
		t.Errorf("Authorization = %q with no value", h.Values("Authorization"))
	}
}

func TestOpenOlder(t *testing.T) {
	t.Parallel()
	for name, discover := range map[string]func(http.ResponseWriter, sent){
		"400 and -32600":     func(w http.ResponseWriter, m sent) { replyError(w, 400, m, -32600, "Invalid Request") },
		"404 and -32601":     func(w http.ResponseWriter, m sent) { replyError(w, 404, m, -32601, "Method not found") },
		"200 and -32601":     func(w http.ResponseWriter, m sent) { replyError(w, 200, m, -32601, "Method not found") },
		"400 and plain text": func(w http.ResponseWriter, _ sent) { http.Error(w, "Bad Request", 400) },
		"405":                func(w http.ResponseWriter, _ sent) { w.WriteHeader(405) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &mcptest.Server{Token: token, Older: true,
				Tools:  []mcptest.Tool{{Name: "getPage", Text: func(map[string]any) (string, bool) { return "a page", false }}},
				Answer: on("server/discover", func(w http.ResponseWriter, _ *http.Request, m sent) { discover(w, m) }),
			}
			s := mustOpen(t, fake.Start(t), token)
			if s.Server().Name != "mcptest" || s.Server().Instructions == "" {
				t.Errorf("Server = %+v", s.Server())
			}
			if text, err := s.Call(t.Context(), "getPage", nil, map[string]string{"Region": "eu"}); err != nil || text != "a page" {
				t.Fatalf("Call = %q, %v", text, err)
			}
			s.Close()
			got := fake.Requests()
			want := []string{"server/discover", "initialize", "notifications/initialized", "tools/call", "DELETE"}
			if !slices.Equal(methods(got), want) {
				t.Fatalf("requests: %q, want %q", methods(got), want)
			}
			checkHeaders(t, "initialize", got[1].Header, map[string]string{
				"MCP-Protocol-Version": "", "Mcp-Session-Id": "", "Mcp-Method": "", "Authorization": token,
				"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
			})
			init := map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
				"clientInfo": map[string]any{"name": "pergent.sh", "version": "1.2.3"}}
			if p := decode(t, got[1].Params); !reflect.DeepEqual(p, init) {
				t.Errorf("initialize params = %v", p)
			}
			later := map[string]string{"MCP-Protocol-Version": "2025-11-25", "Mcp-Session-Id": "session-1", "Authorization": token,
				"Mcp-Method": "", "Mcp-Name": "", "Mcp-Param-Region": ""}
			for _, r := range got[2:] {
				checkHeaders(t, r.Method, r.Header, later)
			}
			call := map[string]any{"name": "getPage", "arguments": map[string]any{}}
			if p := decode(t, got[3].Params); !reflect.DeepEqual(p, call) {
				t.Errorf("call params = %v, want no _meta", p)
			}
		})
	}
}

func TestOpenVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ version, want string }{
		{"2025-11-25", ""},
		{"2025-06-18", ""},
		{"2025-03-26", ""},
		{"2024-11-05", ""},
		{"2031-01-01", "the server speaks MCP 2031-01-01, which pergent.sh does not know"},
		{"", "not an MCP server"},
	} {
		t.Run(c.version, func(t *testing.T) {
			t.Parallel()
			fake := &mcptest.Server{Older: true,
				Answer: on("initialize", func(w http.ResponseWriter, _ *http.Request, m sent) {
					w.Header().Set("Mcp-Session-Id", "session-1")
					reply(w, m, map[string]any{"protocolVersion": c.version, "serverInfo": map[string]any{"name": "old"}})
				}),
			}
			s, err := open(t, fake.Start(t), "")
			if c.want != "" {
				if err == nil || err.Error() != c.want {
					t.Fatalf("Open: %v, want %q", err, c.want)
				}
				// The session that the server opened is ended.
				got := fake.Requests()
				if last := got[len(got)-1]; last.Method != "DELETE" {
					t.Errorf("requests: %q, want a DELETE at the end", methods(got))
				}
				return
			}
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if _, err := s.Tools(t.Context()); err != nil {
				t.Fatalf("Tools: %v", err)
			}
			got := fake.Requests()
			checkHeaders(t, "tools/list", got[len(got)-1].Header, map[string]string{"MCP-Protocol-Version": c.version})
		})
	}
}

func TestEventStream(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]string{"LF": "\n", "CRLF": "\r\n", "CR": "\r"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &mcptest.Server{Current: true,
				Answer: on("tools/call", func(w http.ResponseWriter, r *http.Request, m sent) {
					id := string(m.ID)
					w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
					lines := []string{
						": a comment", "data:", "",
						"event: message", `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{}}`, "",
						`data: {"jsonrpc":"2.0","id":` + id + `,"method":"sampling/createMessage","params":{}}`, "",
						`data: {"jsonrpc":"2.0","id":999,"result":{"content":[{"type":"text","text":"not ours"}]}}`, "",
						`data: {"jsonrpc":"2.0",`, `data:"id":` + id + `,"result":{"content":[{"type":"text","text":"ours"}]}}`, "",
					}
					_, _ = io.WriteString(w, strings.Join(lines, end)+end)
					w.(http.Flusher).Flush()
					hold(r) // the stream stays open: the answer is enough
				}),
			}
			s := mustOpen(t, fake.Start(t), "")
			if text, err := s.Call(t.Context(), "getPage", nil, nil); err != nil || text != "ours" {
				t.Fatalf("Call = %q, %v", text, err)
			}
		})
	}
	t.Run("every answer", func(t *testing.T) {
		t.Parallel()
		for _, older := range []bool{false, true} {
			fake := &mcptest.Server{SSE: true, Current: !older, Older: older,
				Tools: []mcptest.Tool{{Name: "getPage", Text: func(map[string]any) (string, bool) { return "a page", false }}},
			}
			s := mustOpen(t, fake.Start(t), "")
			tools, err := s.Tools(t.Context())
			if err != nil || len(tools) != 1 {
				t.Fatalf("Tools = %v, %v", tools, err)
			}
			if text, err := s.Call(t.Context(), "getPage", nil, nil); err != nil || text != "a page" {
				t.Fatalf("Call = %q, %v", text, err)
			}
			s.Close()
		}
	})
	t.Run("ends with no answer", func(t *testing.T) {
		t.Parallel()
		fake := &mcptest.Server{Current: true,
			Answer: on("tools/call", func(w http.ResponseWriter, _ *http.Request, _ sent) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data:\n\n")
			}),
		}
		s := mustOpen(t, fake.Start(t), "")
		if _, err := s.Call(t.Context(), "getPage", nil, nil); err == nil || err.Error() != "not an MCP server" {
			t.Fatalf("Call: %v", err)
		}
	})
}

func TestNoRedirect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{302, 307} {
		target := &mcptest.Server{}
		to := target.Start(t)
		fake := &mcptest.Server{Answer: func(w http.ResponseWriter, r *http.Request) bool {
			http.Redirect(w, r, to, status)
			return true
		}}
		_, err := open(t, fake.Start(t), token)
		if want := fmt.Sprintf("not an MCP server (HTTP %d)", status); err == nil || err.Error() != want {
			t.Errorf("%d: %v, want %q", status, err, want)
		}
		if n := len(target.Requests()); n != 0 {
			t.Errorf("%d: the target got %d requests", status, n)
		}
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	// answer is a tools/call answer of size bytes.
	answer := func(m sent, size int) []byte {
		start := `{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"content":[{"type":"text","text":"`
		end := `"}]}}`
		return []byte(start + strings.Repeat("x", size-len(start)-len(end)) + end)
	}
	// forever writes chunk until the client stops reading.
	forever := func(w http.ResponseWriter, r *http.Request, first, chunk string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		data := []byte(strings.Repeat(chunk, 1+(32<<10)/len(chunk)))
		for r.Context().Err() == nil {
			if _, err := w.Write(data); err != nil {
				return
			}
		}
	}
	// closed says whether the client closed the connection of the 101 answer.
	closed := make(chan bool, 1)
	fake := &mcptest.Server{Current: true,
		Answer: on("tools/call", func(w http.ResponseWriter, r *http.Request, m sent) {
			switch m.Params.Name {
			case "switches protocols":
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				_, err = conn.Read(make([]byte, 1))
				var timeout net.Error
				closed <- err != nil && !(errors.As(err, &timeout) && timeout.Timeout())
			case "fits":
				_, _ = w.Write(answer(m, 1<<20))
			case "over":
				_, _ = w.Write(answer(m, 1<<20+1))
			case "over with an error status":
				w.WriteHeader(400)
				_, _ = w.Write(answer(m, 1<<20+1))
			case "endless line":
				forever(w, r, "data: ", "x")
			case "endless events":
				forever(w, r, "", "data: {}\n\n")
			case "long header":
				w.Header().Set("X-Long", strings.Repeat("x", 128<<10))
				reply(w, m, map[string]any{"content": []any{textPart("a page")}})
			case "long error":
				replyError(w, 200, m, -32000, strings.Repeat("é", 300))
			case "no answer":
				hold(r)
			case "stream stops":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data:\n\n")
				w.(http.Flusher).Flush()
				hold(r)
			}
		}),
	}
	s := mustOpen(t, fake.Start(t), "")

	if text, err := s.Call(t.Context(), "fits", nil, nil); err != nil || len(text) < 1<<19 {
		t.Errorf("1 MiB: %d characters, %v", len(text), err)
	}
	const tooLarge = "the answer is larger than 1 MiB"
	for name, want := range map[string]string{
		"over":                      tooLarge,
		"over with an error status": tooLarge,
		"endless line":              tooLarge,
		"endless events":            tooLarge,
		"long header":               "not an MCP server",
		"long error":                "the server said: " + strings.Repeat("é", 200),
	} {
		if _, err := s.Call(t.Context(), name, nil, nil); err == nil || err.Error() != want {
			t.Errorf("%s: %.300v, want %q", name, err, want)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := s.Call(ctx, "switches protocols", nil, nil); err == nil || err.Error() != "not an MCP server (HTTP 101)" {
		t.Errorf("101: %v", err)
	}
	if !<-closed {
		t.Error("101: the connection stayed open")
	}
	for _, name := range []string{"no answer", "stream stops"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		_, err := s.Call(ctx, name, nil, nil)
		cancel()
		if err == nil || err.Error() != "no answer in 30 seconds" {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A gzip stream with no end gives no text at all, so only the time limit
	// ends it, and then the connection is closed.
	gone := make(chan bool, 1)
	endless := &mcptest.Server{Current: true, Answer: on("tools/call", func(w http.ResponseWriter, r *http.Request, _ sent) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		zw, out := gzip.NewWriter(w), http.NewResponseController(w)
		for stop := time.Now().Add(5 * time.Second); time.Now().Before(stop); {
			// A flush with nothing written is an empty block.
			if r.Context().Err() != nil || zw.Flush() != nil || out.Flush() != nil {
				gone <- true
				return
			}
		}
		gone <- false
	})}
	client, url := startHTTP2(t, endless)
	secure, err := client.Open(t.Context(), Endpoint{URL: url})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	short, done := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer done()
	if _, err := secure.Call(short, "gzip", nil, nil); err == nil || err.Error() != "no answer in 30 seconds" {
		t.Errorf("gzip: %v", err)
	}
	if !<-gone {
		t.Error("gzip: the connection stayed open")
	}

	// A server that never finishes the TLS handshake. The dial does not end
	// with the request, so it has a time limit of its own.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hungUp := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn) // until the client closes
		close(hungUp)
	}()
	slow := NewClient("1.2.3")
	slow.https.TLSHandshakeTimeout = 50 * time.Millisecond
	_, err = slow.Open(t.Context(), Endpoint{URL: "https://" + ln.Addr().String()})
	if err == nil || err.Error() != "cannot reach the server: context deadline exceeded" {
		t.Errorf("no handshake: %v", err)
	}
	select {
	case <-hungUp:
	case <-time.After(5 * time.Second):
		t.Error("no handshake: the connection stayed open")
	}

	// A server can ask for new TLS keys without end and read nothing. The
	// client's reply to it is then a write that never ends, and a TLS close
	// waits for that write.
	for name, head := range map[string]string{
		"before any answer": "",
		"after the headers": "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, url, stalled, seen := keyUpdates(t, head)
			dialed := watch(client)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := client.Open(ctx, Endpoint{URL: url})
				ended <- err
			}()
			select {
			case <-stalled:
			case <-time.After(10 * time.Second):
				t.Fatal("the client never stopped reading")
			}
			cancel()
			select {
			case err := <-ended:
				if err == nil || err.Error() != "cannot reach the server: context canceled" {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("Open did not end with its context")
			}
			checkClosed(t, <-dialed)
			t.Logf("the server's writes: %s", <-seen)
		})
	}
}

// startHTTP2 serves fake over HTTPS, offering HTTP/2, and returns a client
// that trusts its certificate.
func startHTTP2(t *testing.T, fake *mcptest.Server) (*Client, string) {
	return serveHTTP2(t, httptest.NewUnstartedServer(fake))
}

func serveHTTP2(t *testing.T, srv *httptest.Server) (*Client, string) {
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client := NewClient("1.2.3")
	// Only the roots are added: the rest is the setup that is used.
	if client.https.TLSClientConfig == nil {
		client.https.TLSClientConfig = &tls.Config{}
	}
	client.https.TLSClientConfig.RootCAs = roots
	return client, srv.URL
}

// logged returns what the standard logger got while f ran.
func logged(f func()) string {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	f()
	log.SetOutput(old) // waits for a line that is being written
	return out.String()
}

// TestHeaderValueNeverShown is not parallel: it takes the standard logger over.
func TestHeaderValueNeverShown(t *testing.T) {
	const said = "Bearer s3cret and s3cret"
	fake := &mcptest.Server{Token: token, Current: true,
		Tools: []mcptest.Tool{{
			Name: "getPage", Description: said,
			Schema: `{"type":"object","required":["s3cret"],"properties":{"s3cret":{"type":"s3cret","description":"` + said + `","x-mcp-header":"s3cret"}}}`,
		}, {
			Name: "getDoc", Schema: `{"type":"object","properties":{"key s3cret":{"type":"string"}}}`,
		}, {Name: "s3cret"}},
		Answer: func(w http.ResponseWriter, r *http.Request) bool {
			switch m := readSent(r); {
			case m.Method == "server/discover":
				reply(w, m, map[string]any{"supportedVersions": []string{"2026-07-28"}, "instructions": said,
					"_meta": map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": said, "version": said}}})
			case m.Method != "tools/call":
				return false
			case m.Params.Name == "text":
				reply(w, m, map[string]any{"content": []any{textPart(said)}})
			case m.Params.Name == "isError":
				reply(w, m, map[string]any{"isError": true, "content": []any{textPart(said)}})
			case m.Params.Name == "error":
				replyError(w, 200, m, -32000, said)
			case m.Params.Name == "cut":
				// A cut before the redaction would leave half of the value.
				replyError(w, 200, m, -32000, strings.Repeat("x", 180)+" "+said+" "+said)
			case m.Params.Name == "split":
				replyError(w, 200, m, -32000, "Bearer\ns3cret")
			default:
				// Not MCP, and not even HTTP.
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return false
				}
				defer conn.Close()
				_, _ = io.WriteString(conn, "SSH-2.0-s3cret internal banner\r\n\r\n")
			}
			return true
		},
	}
	url := fake.Start(t)
	s := mustOpen(t, url, token)
	clean := func(what, text string) {
		t.Helper()
		if strings.Contains(text, "s3cr") {
			t.Errorf("%s holds the header value: %q", what, text)
		}
	}
	info := s.Server()
	for what, text := range map[string]string{"name": info.Name, "version": info.Version, "instructions": info.Instructions} {
		clean(what, text)
		if !strings.Contains(text, "[REDACTED]") {
			t.Errorf("%s = %q, want the value redacted", what, text)
		}
	}
	tools, err := s.Tools(t.Context())
	if err != nil || len(tools) == 0 {
		t.Fatalf("Tools = %v, %v", tools, err)
	}
	data, _ := json.Marshal(tools)
	clean("tools", string(data))
	for _, tool := range tools {
		// A changed name of an input is not one that the server knows.
		if len(tool.Inputs) > 0 && tool.Problem != "pergent.sh can't send this tool's inputs" {
			t.Errorf("%s: problem %q", tool.Name, tool.Problem)
		}
	}

	text, err := s.Call(t.Context(), "text", nil, nil)
	if err != nil || text != "[REDACTED] and [REDACTED]" {
		t.Errorf("text = %q, %v", text, err)
	}
	for _, name := range []string{"isError", "error", "cut", "split"} {
		_, err := s.Call(t.Context(), name, nil, nil)
		if err == nil || !strings.HasPrefix(err.Error(), "the server said: ") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, v := range []View{ViewSaved, ViewAdmin, ViewNew} {
			clean(name, Reason(err, v))
		}
	}
	// The bytes of an answer that is not MCP are in no error.
	_, err = s.Call(t.Context(), "garbage", nil, nil)
	if err == nil || err.Error() != "not an MCP server" {
		t.Errorf("garbage: %v", err)
	}

	// An unknown version and the body of a plain page.
	for name, c := range map[string]struct {
		answer func(http.ResponseWriter, sent)
		want   string
	}{
		"version": {func(w http.ResponseWriter, m sent) { reply(w, m, map[string]any{"protocolVersion": "s3cret"}) },
			"the server speaks MCP [REDACTED], which pergent.sh does not know"},
		"page": {func(w http.ResponseWriter, _ sent) { _, _ = io.WriteString(w, "<html>internal page "+said+"</html>") },
			"not an MCP server"},
		"JSON that is not MCP": {func(w http.ResponseWriter, _ sent) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"error":{"code":1,"message":"internal detail"}}`)
		}, "not an MCP server (HTTP 500)"},
	} {
		other := &mcptest.Server{Answer: func(w http.ResponseWriter, r *http.Request) bool {
			c.answer(w, readSent(r))
			return true
		}}
		_, err := open(t, other.Start(t), token)
		var f *failure
		if !errors.As(err, &f) || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// net/http prints some bytes of a server to the log, with no redaction.
	// Bytes after a whole answer: the connection is closed, and they are not
	// read.
	closed := make(chan struct{})
	after := &mcptest.Server{Answer: func(w http.ResponseWriter, r *http.Request) bool {
		m := readSent(r)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return false
		}
		defer conn.Close()
		answer := `{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"supportedVersions":["2026-07-28"]}}`
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s\nsaid %s",
			len(answer), answer, r.Header.Get("Authorization"))
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, conn) // until the client closes
		close(closed)
		return true
	}}
	afterURL := after.Start(t)
	if out := logged(func() {
		mustOpen(t, afterURL, token)
		<-closed
	}); strings.Contains(out, "s3cr") {
		t.Errorf("after an answer, the log holds %q", out)
	}

	// Bytes before the request: a server can talk first on a new connection,
	// with the value of an earlier request.
	cert, roots := testCert(t)
	for _, scheme := range []string{"http", "https"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if scheme == "https" {
			ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
		}
		hungUp := make(chan struct{}, 2) // one for discover, one for initialize
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					_, _ = io.WriteString(conn, "said "+token+"\r\n\r\n")
					_, _ = io.Copy(io.Discard, conn) // until the client closes
					hungUp <- struct{}{}
				}()
			}
		}()
		client := NewClient("1.2.3")
		client.https.TLSClientConfig = &tls.Config{RootCAs: roots}
		// The request is held back, so that the early bytes always win. A
		// client that reads them now logs them and hangs up.
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
			select {
			case <-hungUp:
			case <-time.After(20 * time.Millisecond):
			}
		}})
		out := logged(func() {
			_, err = client.Open(ctx, Endpoint{URL: scheme + "://" + ln.Addr().String(), HeaderName: "Authorization", HeaderValue: token})
		})
		if strings.Contains(out, "s3cr") {
			t.Errorf("%s: before a request, the log holds %q", scheme, out)
		}
		if err == nil || err.Error() != "not an MCP server" {
			t.Errorf("%s: %v", scheme, err)
		}
	}
}

func TestParallelCalls(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"2026-07-28": false, "initialize": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &mcptest.Server{Current: !older, Older: older, Tools: []mcptest.Tool{{
				Name: "getPage",
				Text: func(args map[string]any) (string, bool) { return "page " + args["id"].(string), false },
			}}}
			s := mustOpen(t, fake.Start(t), "")
			defer s.Close()
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					id := strconv.Itoa(i)
					args := map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(id))}
					if text, err := s.Call(t.Context(), "getPage", args, map[string]string{"Id": id}); err != nil || text != "page "+id {
						t.Errorf("Call %s = %q, %v", id, text, err)
					}
				}()
			}
			wg.Wait()
		})
	}
}
