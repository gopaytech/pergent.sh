package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

func TestReason(t *testing.T) {
	t.Parallel()
	const none = "no MCP server answered at this address"
	for _, c := range []struct {
		err               *failure
		admin, saved, new string
	}{
		{&failure{kind: noConnection, detail: "dial tcp: refused"}, "cannot reach the server: dial tcp: refused", none, none},
		{&failure{kind: notMCP, status: 503}, "not an MCP server (HTTP 503)", none, none},
		{&failure{kind: notMCP, status: 200}, "not an MCP server", none, none},
		{&failure{kind: refused, status: 401}, "the server refused the header value (HTTP 401)", "the server refused the header value (HTTP 401)", none},
		{&failure{kind: refused, status: 403}, "the server refused the header value (HTTP 403)", "the server refused the header value (HTTP 403)", none},
		{&failure{kind: timedOut}, "no answer in 30 seconds", "no answer in 30 seconds", none},
		{&failure{kind: tooLarge}, "the answer is larger than 1 MiB", "the answer is larger than 1 MiB", none},
		{&failure{kind: badAddress, detail: errLinkLocal.Error()}, "link-local and cloud metadata addresses are refused",
			"link-local and cloud metadata addresses are refused", "link-local and cloud metadata addresses are refused"},
		{&failure{kind: badAddress, detail: errPublicHTTP.Error()}, "http:// works only for internal addresses",
			"http:// works only for internal addresses", "http:// works only for internal addresses"},
		{&failure{kind: serverSaid, detail: "x"}, "the server said: x", "the server said: x", "the server said: x"},
		{&failure{kind: unknownVersion, detail: "9"}, "the server speaks MCP 9, which pergent.sh does not know",
			"the server speaks MCP 9, which pergent.sh does not know", "the server speaks MCP 9, which pergent.sh does not know"},
		{&failure{kind: wantsInput}, "the server asked for more input, which a review can't give",
			"the server asked for more input, which a review can't give", "the server asked for more input, which a review can't give"},
		{&failure{kind: noText}, "the answer has no text", "the answer has no text", "the answer has no text"},
	} {
		if c.err.Error() != c.admin {
			t.Errorf("Error = %q, want %q", c.err.Error(), c.admin)
		}
		// Wrapped errors count too.
		err := fmt.Errorf("source: %w", c.err)
		for view, want := range map[View]string{ViewAdmin: c.admin, ViewSaved: c.saved, ViewNew: c.new} {
			if got := Reason(err, view); got != want {
				t.Errorf("Reason(%q, %d) = %q, want %q", c.admin, view, got, want)
			}
		}
	}
	// Errors of net/http that have no exported type. Their texts may hold bytes
	// of the server, so none is quoted.
	s := &Session{redact: redactor("")}
	const lost = "cannot reach the server: the server closed the connection"
	const goAway = "http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=\"stream error: s\""
	for _, c := range []struct{ text, want string }{
		{"http: server closed idle connection", lost},
		{"stream error: stream ID 1; INTERNAL_ERROR; received from peer", lost},
		{"connection error: PROTOCOL_ERROR", lost},
		{goAway, lost},
		{"http2: Transport received Server's graceful shutdown GOAWAY", lost},
		{"http2: client connection lost", lost},
		{`malformed HTTP response "stream error: "`, "not an MCP server"},
		{"malformed MIME header line: http: server closed idle connection", "not an MCP server"},
		{"http2: response header list larger than advertised limit", "not an MCP server"},
	} {
		for _, err := range []error{errors.New(c.text), fmt.Errorf("transport connection broken: %w", errors.New(c.text))} {
			if got := s.netError(t.Context(), err).Error(); got != c.want {
				t.Errorf("netError(%q) = %q, want %q", err, got, c.want)
			}
		}
	}
	// A context that was canceled says so, whatever the read says.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.netError(canceled, errors.New("read on closed response body")).Error(); got != "cannot reach the server: context canceled" {
		t.Errorf("canceled: %q", got)
	}

	var zero View
	if zero != ViewSaved || Reason(nil, ViewAdmin) != "" {
		t.Error("the zero View is not ViewSaved, or no error has a reason")
	}
	// An error that is not of this package may hold anything.
	if got := Reason(errors.New("internal detail"), ViewSaved); got != none {
		t.Errorf("another error = %q", got)
	}
}

func TestNeedsHeader(t *testing.T) {
	t.Parallel()
	status := func(code int) func(http.ResponseWriter, sent) {
		return func(w http.ResponseWriter, _ sent) { w.WriteHeader(code) }
	}
	jsonRPC := func(code int) func(http.ResponseWriter, sent) {
		return func(w http.ResponseWriter, m sent) { replyError(w, code, m, -32000, "no") }
	}
	type answer = func(http.ResponseWriter, sent)
	page := func(code int, body string) answer {
		return func(w http.ResponseWriter, _ sent) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	// raw answers with these bytes and ends the connection.
	raw := func(text string) answer {
		return func(w http.ResponseWriter, _ sent) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, text)
		}
	}
	const switching = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n"
	for name, c := range map[string]struct {
		discover, initialize answer // initialize nil: as discover
		needs                bool
	}{
		"401":                           {discover: status(401), needs: true},
		"403":                           {discover: status(403), needs: true},
		"302":                           {discover: status(302), needs: true},
		"404":                           {discover: status(404), needs: true},
		"307":                           {discover: status(307), needs: true},
		"400":                           {discover: status(400), needs: true},
		"405":                           {discover: status(405), needs: true},
		"400 with plain text":           {discover: page(400, "Bad Request"), needs: true},
		"404 with a page":               {discover: page(404, "<html>no</html>"), needs: true},
		"405 with JSON that is not MCP": {discover: page(405, `{"error":"no"}`), needs: true},
		"302 with a JSON-RPC error":     {discover: jsonRPC(302), needs: true},
		"400 and then 405":              {discover: status(400), initialize: status(405), needs: true},
		"503 and then 400":              {discover: status(503), initialize: status(400)},
		"200 with a page":               {discover: page(200, "<html>no</html>")},
		"502":                           {discover: status(502)},
		"a JSON-RPC error":              {discover: jsonRPC(200), needs: true},
		"a JSON-RPC error, 400":         {discover: jsonRPC(400), needs: true},
		"408":                           {discover: status(408)},
		"429":                           {discover: status(429)},
		"500":                           {discover: status(500)},
		"503":                           {discover: status(503)},
		"408 with a body":               {discover: jsonRPC(408)},
		"429 with a body":               {discover: jsonRPC(429)},
		"500 with a body":               {discover: jsonRPC(500)},
		"503 with a body":               {discover: jsonRPC(503)},
		"not MCP":                       {discover: status(200)},
		"a cut connection":              {discover: func(http.ResponseWriter, sent) { panic(http.ErrAbortHandler) }},
		"101":                           {discover: raw(switching)},
		"101 and then 404":              {discover: raw(switching), initialize: jsonRPC(404)},
		"503 and then 404":              {discover: status(503), initialize: jsonRPC(404)},
		"not HTTP and then 404":         {discover: raw("hello\r\n\r\n"), initialize: jsonRPC(404)},
		"a broken body and then 404": {
			discover:   raw("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n"),
			initialize: jsonRPC(404),
		},
		"429 and then an error": {discover: status(429), initialize: jsonRPC(200)},
		"500 and then 404":      {discover: status(500), initialize: status(404)},
		"503 and then 401":      {discover: status(503), initialize: status(401), needs: true},
		"404 and then 503":      {discover: status(404), initialize: status(503)},
		"404 and then not MCP":  {discover: status(404), initialize: status(200)},
		"404 and then a long body": {discover: status(404), initialize: func(w http.ResponseWriter, _ sent) {
			w.WriteHeader(404)
			_, _ = w.Write(make([]byte, 1<<20+1))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &mcptest.Server{Answer: func(w http.ResponseWriter, r *http.Request) bool {
				m := readSent(r)
				if m.Method == "initialize" && c.initialize != nil {
					c.initialize(w, m)
				} else {
					c.discover(w, m)
				}
				return true
			}}
			_, err := open(t, fake.Start(t), "")
			if err == nil {
				t.Fatal("Open worked")
			}
			if needs, sure := NeedsHeader(err); needs != c.needs || sure != c.needs {
				t.Errorf("NeedsHeader(%q) = %v, %v; want %v", err, needs, sure, c.needs)
			}
		})
	}
	// A reset of HTTP/2 is a lost connection: it ends Open, and initialize is
	// not asked.
	t.Run("an HTTP/2 reset", func(t *testing.T) {
		t.Parallel()
		reset := func(w http.ResponseWriter, r *http.Request) bool {
			if r.ProtoMajor != 2 {
				t.Errorf("the request came over %s", r.Proto)
			}
			panic(http.ErrAbortHandler)
		}
		fake := &mcptest.Server{Current: true, Answer: reset}
		client, url := startHTTP2(t, fake)
		_, err := client.Open(t.Context(), Endpoint{URL: url})
		const want = "cannot reach the server: the server closed the connection"
		if err == nil || err.Error() != want {
			t.Fatalf("Open: %v", err)
		}
		if needs, sure := NeedsHeader(err); needs || sure || len(fake.Requests()) != 1 {
			t.Errorf("NeedsHeader = %v, %v after %d requests", needs, sure, len(fake.Requests()))
		}
		calls := &mcptest.Server{Current: true, Answer: on("tools/call", func(http.ResponseWriter, *http.Request, sent) {
			panic(http.ErrAbortHandler)
		})}
		client, url = startHTTP2(t, calls)
		s, err := client.Open(t.Context(), Endpoint{URL: url})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if _, err := s.Call(t.Context(), "getPage", nil, nil); err == nil || err.Error() != want {
			t.Errorf("Call: %v", err)
		}
	})
	// A server may let anyone connect and check the token after that.
	t.Run("on tools/list", func(t *testing.T) {
		t.Parallel()
		fake := &mcptest.Server{Current: true, Answer: on("tools/list", func(w http.ResponseWriter, _ *http.Request, _ sent) {
			w.WriteHeader(401)
		})}
		_, err := mustOpen(t, fake.Start(t), "").Tools(t.Context())
		if needs, sure := NeedsHeader(err); !needs || !sure {
			t.Errorf("NeedsHeader(%v) = %v, %v", err, needs, sure)
		}
	})
	for _, err := range []error{
		nil, io.EOF, &net.OpError{Op: "dial", Err: errors.New("refused")},
		&failure{kind: noConnection}, &failure{kind: timedOut}, &failure{kind: tooLarge, status: 404},
		&failure{kind: badAddress}, &failure{kind: unknownVersion, status: 200},
		&failure{kind: wantsInput, status: 200}, &failure{kind: noText, status: 200},
	} {
		if needs, sure := NeedsHeader(err); needs || sure {
			t.Errorf("NeedsHeader(%v) = %v, %v", err, needs, sure)
		}
	}
}

// startHTTP2 serves fake over HTTPS with HTTP/2, and returns a client that
// trusts its certificate.
func startHTTP2(t *testing.T, fake *mcptest.Server) (*Client, string) {
	srv := httptest.NewUnstartedServer(fake)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client := NewClient("1.2.3")
	client.https.TLSClientConfig = &tls.Config{RootCAs: roots}
	return client, srv.URL
}
