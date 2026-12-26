// Package mcp is the client that reads through MCP servers. It connects, lists
// the tools and calls one, and it is the only code that talks to those servers.
//
// Anyone who adds a source types its URL, so the server behind it may be
// hostile. Every connection is checked against the address rules (see package
// netguard), no redirect or proxy is used, an answer is at most 1 MiB and
// takes at most 30 seconds, and no text that leaves the package holds the
// header value.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gopaytech/pergent.sh/internal/jsonlist"
	"github.com/gopaytech/pergent.sh/internal/netguard"
)

const (
	currentVersion = "2026-07-28"
	// olderVersion is the one that initialize asks for.
	olderVersion   = "2025-11-25"
	requestTimeout = 30 * time.Second
	closeTimeout   = 2 * time.Second
	maxAnswer      = 1 << 20
	maxHeader      = 64 << 10
	// maxVersions is the most versions that are read of what a server supports.
	// MCP has a handful.
	maxVersions = 1000
)

// olderVersions are the revisions with initialize that the client can speak.
var olderVersions = []string{olderVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

// Endpoint is where a server is, and the one header that it wants. With an
// empty HeaderValue no header is sent.
type Endpoint struct{ URL, HeaderName, HeaderValue string }

// ServerInfo is what a server says about itself.
type ServerInfo struct{ Name, Version, Instructions string }

// Client opens sessions. It is safe to use from several goroutines.
type Client struct {
	version string
	// One transport for each scheme: the address rule of a connection depends
	// on the scheme.
	http, https *http.Transport
}

// NewClient returns a client that names itself pergent.sh with this version.
func NewClient(version string) *Client {
	return &Client{version: version, http: transport("http"), https: transport("https")}
}

// transport refuses http:// to a public address: the header value would go over
// the internet in plain text.
func transport(scheme string) *http.Transport {
	return netguard.Transport(scheme, false, requestTimeout, maxHeader)
}

// Session is one connection to a server. Once it is open, it is safe to use
// from several goroutines.
type Session struct {
	endpoint Endpoint
	tr       *http.Transport
	info     map[string]string // of the client
	redact   func(string) string
	ids      atomic.Int64

	// Open sets these, and nothing changes them after it.
	current   bool
	protocol  string // the agreed version of an older server
	sessionID string // of an older server
	server    ServerInfo
}

// Server is what the server said about itself in Open.
func (s *Session) Server() ServerInfo { return s.server }

// Open connects to the server. It asks in the form of 2026-07-28 first, and
// falls back to initialize for an older server.
func (c *Client) Open(ctx context.Context, e Endpoint) (*Session, error) {
	u, err := url.Parse(e.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// The URL itself may hold a secret, so the text does not quote it.
		return nil, &failure{kind: noConnection, detail: "the URL is not an http or https address"}
	}
	s := &Session{
		endpoint: e, tr: c.http, current: true, redact: Redactor(e.HeaderValue),
		info: map[string]string{"name": "pergent.sh", "version": c.version},
	}
	if u.Scheme == "https" {
		s.tr = c.https
	}

	first := s.discover(ctx)
	if first == nil {
		return s, nil
	}
	var f *failure
	if !errors.As(first, &f) || f.ends() {
		return nil, first
	}
	s.current = false
	if err := s.initialize(ctx); err != nil {
		// The first answer may be lost for a moment only, and the server a
		// current one, which does not know initialize. What it says to
		// initialize then tells nothing about the header, unless it refuses
		// the request outright.
		var second *failure
		if f.momentary() && errors.As(err, &second) && second.kind != refused {
			second.unsure = true
		}
		return nil, err
	}
	return s, nil
}

// discover asks a server of the current form what it is. It returns nil for
// such a server.
func (s *Session) discover(ctx context.Context) error {
	result, _, err := s.request(ctx, "server/discover", map[string]any{}, "", nil)
	if err != nil {
		return err
	}
	var d struct {
		SupportedVersions json.RawMessage `json:"supportedVersions"`
		Instructions      string          `json:"instructions"`
		Meta              struct {
			Server ServerInfo `json:"io.modelcontextprotocol/serverInfo"`
		} `json:"_meta"`
	}
	bad := json.Unmarshal(result, &d) != nil
	current, count := false, 0
	err = jsonlist.Each(d.SupportedVersions, func(version string) bool {
		current = version == currentVersion
		count++
		return !current && count < maxVersions
	})
	if bad || err != nil || !current {
		return &failure{kind: notMCP, status: http.StatusOK}
	}
	s.setServer(d.Meta.Server.Name, d.Meta.Server.Version, d.Instructions)
	return nil
}

// initialize opens a session with an older server.
func (s *Session) initialize(ctx context.Context) error {
	result, header, err := s.request(ctx, "initialize", map[string]any{
		"protocolVersion": olderVersion, "capabilities": map[string]any{}, "clientInfo": s.info,
	}, "", nil)
	if err != nil {
		return err
	}
	var res struct {
		ProtocolVersion string     `json:"protocolVersion"`
		Server          ServerInfo `json:"serverInfo"`
		Instructions    string     `json:"instructions"`
	}
	bad := json.Unmarshal(result, &res) != nil || res.ProtocolVersion == ""
	s.protocol, s.sessionID = res.ProtocolVersion, header.Get("Mcp-Session-Id")
	switch {
	case bad:
		err = &failure{kind: notMCP, status: http.StatusOK}
	case !slices.Contains(olderVersions, s.protocol):
		err = &failure{kind: unknownVersion, status: http.StatusOK, detail: s.oneLine(s.protocol)}
	default:
		s.setServer(res.Server.Name, res.Server.Version, res.Instructions)
		err = s.notify(ctx, "notifications/initialized")
	}
	if err != nil {
		s.Close()
	}
	return err
}

func (s *Session) setServer(name, version, instructions string) {
	s.server = ServerInfo{Name: Shorten(s.plain(name, ""), maxName), Version: Shorten(s.plain(version, ""), maxName),
		Instructions: Shorten(s.plain(instructions, "\n\t"), maxInstructions)}
}

// Close ends the session of an older server, as far as the server lets it.
func (s *Session) Close() {
	if s.current || s.sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	req, err := s.newRequest(ctx, http.MethodDelete, nil)
	if err != nil {
		return
	}
	if resp, err := s.tr.RoundTrip(req); err == nil {
		resp.Body.Close()
	}
}

// newRequest builds a request with the headers that every request of the
// session has.
func (s *Session) newRequest(ctx context.Context, method string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.endpoint.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if s.endpoint.HeaderValue != "" {
		req.Header.Set(s.endpoint.HeaderName, s.endpoint.HeaderValue)
	}
	if !s.current {
		if s.protocol != "" {
			req.Header.Set("MCP-Protocol-Version", s.protocol)
		}
		if s.sessionID != "" {
			req.Header.Set("Mcp-Session-Id", s.sessionID)
		}
	}
	return req, nil
}

// post sends one message. tool and mirrored are of a tools/call. It uses the
// transport and not an http.Client, so no redirect is followed.
func (s *Session) post(ctx context.Context, method string, message map[string]any, tool string, mirrored map[string]string) (*http.Response, error) {
	body, err := json.Marshal(message)
	if err != nil {
		return nil, &failure{kind: noConnection, detail: "the request is not valid JSON"}
	}
	req, err := s.newRequest(ctx, http.MethodPost, body)
	if err != nil {
		return nil, &failure{kind: noConnection, detail: "the URL is not an http or https address"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if s.current {
		req.Header.Set("MCP-Protocol-Version", currentVersion)
		req.Header.Set("Mcp-Method", method)
		if tool != "" {
			req.Header.Set("Mcp-Name", headerValue(tool))
		}
		for name, value := range mirrored {
			req.Header.Set("Mcp-Param-"+name, headerValue(value))
		}
	}
	resp, err := s.tr.RoundTrip(req)
	if err != nil {
		return nil, s.netError(ctx, err)
	}
	// Go hands the raw connection over for 101 Switching Protocols, and no
	// context ends a read of it. No 1xx status is an answer.
	if resp.StatusCode < http.StatusOK {
		resp.Body.Close()
		return nil, &failure{kind: notMCP, status: resp.StatusCode, unsure: true}
	}
	return resp, nil
}

// headerValue is v as a header carries it: as it is when it is visible ASCII,
// and else in base64. A value that looks like base64 of this kind is encoded
// too, so that the server does not decode it.
func headerValue(v string) string {
	const start, end = "=?base64?", "?="
	hidden := strings.ContainsFunc(v, func(r rune) bool { return r < '!' || r > '~' })
	if !hidden && !(strings.HasPrefix(v, start) && strings.HasSuffix(v, end)) {
		return v
	}
	return start + base64.StdEncoding.EncodeToString([]byte(v)) + end
}

// request sends one request and returns the result of its answer, and the
// headers of the answer.
func (s *Session) request(ctx context.Context, method string, params map[string]any, tool string, mirrored map[string]string) (json.RawMessage, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	id := s.ids.Add(1)
	if s.current {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    currentVersion,
			"io.modelcontextprotocol/clientInfo":         s.info,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	resp, err := s.post(ctx, method, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, tool, mirrored)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	result, err := s.result(ctx, resp, id)
	return result, resp.Header, err
}

// notify sends a notification, which has no answer.
func (s *Session) notify(ctx context.Context, method string) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := s.post(ctx, method, map[string]any{"jsonrpc": "2.0", "method": method}, "", nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &failure{kind: refused, status: resp.StatusCode}
	case resp.StatusCode/100 != 2:
		return &failure{kind: notMCP, status: resp.StatusCode}
	}
	return nil
}

// message is one JSON-RPC message of a server.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// result reads the answer to the request id, at most 1 MiB of it. The body of
// an answer that is not MCP goes into no error.
func (s *Session) result(ctx context.Context, resp *http.Response, id int64) (json.RawMessage, error) {
	status := resp.StatusCode
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, &failure{kind: refused, status: status}
	}
	body := http.MaxBytesReader(nil, resp.Body, maxAnswer)
	var m message
	var found bool
	var err error
	if media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); media == "text/event-stream" && status/100 == 2 {
		m, found, err = readStream(body, id)
	} else {
		var data []byte
		if data, err = io.ReadAll(body); err == nil {
			m, found = parseAnswer(data, id, true)
		}
	}
	if err != nil {
		f := s.netError(ctx, err)
		f.status, f.unsure = status, true // the answer did not come whole
		return nil, f
	}
	switch {
	case found && m.Error != nil && status/100 != 3:
		text := m.Error.Message
		if text == "" {
			text = "error " + strconv.Itoa(m.Error.Code)
		}
		return nil, &failure{kind: serverSaid, status: status, detail: s.oneLine(text)}
	case !found || status/100 != 2:
		return nil, &failure{kind: notMCP, status: status}
	}
	var r struct {
		ResultType string `json:"resultType"`
	}
	if json.Unmarshal(m.Result, &r) != nil {
		return nil, &failure{kind: notMCP, status: status}
	}
	if r.ResultType != "" && r.ResultType != "complete" {
		return nil, &failure{kind: wantsInput, status: status}
	}
	return m.Result, nil
}

// parseAnswer reads data as the answer to the request id: a result or an
// error. A notification or a request of the server has neither. An error with
// no id counts only when data is the whole body: a server that could not read
// the request does not know its id.
func parseAnswer(data []byte, id int64, whole bool) (message, bool) {
	var m message
	if json.Unmarshal(data, &m) != nil || m.JSONRPC != "2.0" {
		return m, false
	}
	own := string(m.ID) == strconv.FormatInt(id, 10)
	if m.Error != nil {
		return m, own || whole && (len(m.ID) == 0 || string(m.ID) == "null")
	}
	return m, own && m.Result != nil
}

// readStream reads an event stream until the answer to the request id. All
// else is skipped: empty events, notifications and requests of the server. A
// line ends with CR, LF or both.
func readStream(r io.Reader, id int64) (message, bool, error) {
	br := bufio.NewReader(r)
	var line, data []byte
	afterCR := false
	for {
		b, err := br.ReadByte()
		if err == io.EOF {
			return message{}, false, nil
		}
		if err != nil {
			return message{}, false, err
		}
		if b == '\n' && afterCR {
			afterCR = false
			continue
		}
		afterCR = b == '\r'
		switch {
		case b != '\r' && b != '\n':
			line = append(line, b)
		case len(line) > 0:
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = append(append(data, bytes.TrimPrefix(value, []byte(" "))...), '\n')
			}
			line = line[:0]
		default: // an empty line ends the event
			if m, ok := parseAnswer(data, id, false); ok {
				return m, true, nil
			}
			data = data[:0]
		}
	}
}
