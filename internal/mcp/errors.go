package mcp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"unicode"

	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/netguard"
)

// maxErrorText is the most characters of a text of the server that an error
// holds.
const maxErrorText = 200

// noAnswer is what a person reads when the exact reason would tell too much
// about an address.
const noAnswer = "no MCP server answered at this address"

// kind is what went wrong.
type kind int

const (
	noConnection kind = iota + 1
	notMCP
	refused
	timedOut
	tooLarge
	badAddress
	serverSaid
	unknownVersion
	wantsInput
	noText
	longList
)

// failure is every error of this package. Its text is the one for admins.
type failure struct {
	kind   kind
	status int // of the HTTP answer, 0 without one
	// detail is safe to show: it holds no copy of the header value.
	detail string
	// unsure says that the error tells nothing about the need for the header.
	unsure bool
}

func (f *failure) Error() string {
	switch f.kind {
	case noConnection:
		return "cannot reach the server: " + f.detail
	case notMCP:
		if f.status != 0 && f.status/100 != 2 {
			return fmt.Sprintf("not an MCP server (HTTP %d)", f.status)
		}
		return "not an MCP server"
	case refused:
		return fmt.Sprintf("the server refused the header value (HTTP %d)", f.status)
	case timedOut:
		return "no answer in 30 seconds"
	case tooLarge:
		return "the answer is larger than 1 MiB"
	case badAddress:
		return f.detail
	case serverSaid:
		return "the server said: " + f.detail
	case unknownVersion:
		return "the server speaks MCP " + f.detail + ", which pergent.sh does not know"
	case wantsInput:
		return "the server asked for more input, which a review can't give"
	case longList:
		return "the server's list of tools is too long"
	default:
		return "the answer has no text"
	}
}

// View says who reads the text of an error.
type View int

const (
	// ViewSaved is for a saved source: maintainers, and what a review stores.
	ViewSaved View = iota
	// ViewAdmin is for an admin.
	ViewAdmin
	// ViewNew is for a maintainer who tries a new address.
	ViewNew
)

// Reason is the text of err for v. It is empty for no error.
func Reason(err error, v View) string {
	if err == nil {
		return ""
	}
	var f *failure
	if !errors.As(err, &f) {
		if v == ViewAdmin {
			return err.Error()
		}
		return noAnswer
	}
	switch f.kind {
	case noConnection, notMCP:
		if v != ViewAdmin {
			return noAnswer
		}
	case refused, timedOut, tooLarge:
		if v == ViewNew {
			return noAnswer
		}
	}
	return f.Error()
}

// NeedsHeader says what the error of a request without the header tells:
// whether the server needs the header, and whether that is sure. A whole answer
// that turns the request down does: an error of the server, or a 3xx or 4xx
// status with any body. A server that fails or is too busy tells nothing, and
// so does no answer.
func NeedsHeader(err error) (needs, sure bool) {
	var f *failure
	if !errors.As(err, &f) || f.unsure || transient(f.status) {
		return false, false
	}
	switch {
	case f.kind == refused, f.kind == serverSaid,
		f.kind == notMCP && f.status >= 300 && f.status < 500:
		return true, true
	}
	return false, false
}

// ends reports whether a failure of the first request ends Open: the server
// can't be asked in another way.
func (f *failure) ends() bool {
	switch f.kind {
	case noConnection, timedOut, badAddress, tooLarge:
		return true
	}
	return false
}

// momentary reports whether the failure may be of this moment only: no whole
// answer came, or one with a status that may change.
func (f *failure) momentary() bool {
	return f.unsure || f.status == 0 || transient(f.status)
}

// transient reports whether a server that answered with status may answer in
// another way a moment later.
func transient(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

// netError is the failure of a request that got no answer, or only a part of
// one. ctx is the context of that request.
func (s *Session) netError(ctx context.Context, err error) *failure {
	var large *http.MaxBytesError
	switch {
	case errors.Is(err, netguard.ErrLinkLocal):
		return &failure{kind: badAddress, detail: netguard.ErrLinkLocal.Error()}
	case errors.Is(err, netguard.ErrPublicHTTP):
		return &failure{kind: badAddress, detail: netguard.ErrPublicHTTP.Error()}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &failure{kind: timedOut}
	case ctx.Err() != nil:
		return &failure{kind: noConnection, detail: ctx.Err().Error()}
	case errors.As(err, &large):
		return &failure{kind: tooLarge}
	case isNetwork(err):
		return &failure{kind: noConnection, detail: s.oneLine(err.Error())}
	}
	// What is left is about an answer that is not HTTP. Go's text of such an
	// error holds the bytes of the answer, so none of it is kept.
	return &failure{kind: notMCP}
}

// isNetwork reports whether the error is about the connection, so its text
// holds no answer of the server. It may still hold words of the server: a
// certificate for another name quotes the names of the certificate. Only an
// admin reads them, and oneLine cleans and cuts them.
func isNetwork(err error) bool {
	var netErr net.Error
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	return errors.As(err, &netErr) || errors.As(err, &cert) || errors.As(err, &record) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, http.ErrSchemeMismatch)
}

// Redactor returns a function that puts [REDACTED] in place of every copy of
// the header value, and of its part after the first space (the token of
// "Bearer <token>").
func Redactor(value string) func(string) string {
	_, token, _ := strings.Cut(strings.TrimSpace(value), " ")
	token = strings.TrimSpace(token)
	return func(text string) string {
		return modelcheck.Redact(modelcheck.Redact(text, value), token)
	}
}

// shown reports whether a name can be shown as the server has it. A U+FFFD
// stands for what could not be read, such as half of a surrogate pair.
func (s *Session) shown(name string) bool {
	return s.plain(name, "") == name && !strings.ContainsRune(name, unicode.ReplacementChar)
}

// plain makes a text of the server safe to leave the package: no copy of the
// header value, valid UTF-8, and no control character or line break but the
// ones in keep.
func (s *Session) plain(text, keep string) string {
	text = strings.ToValidUTF8(s.redact(text), string(unicode.ReplacementChar))
	text = strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) || r == '\u2028' || r == '\u2029') && !strings.ContainsRune(keep, r) {
			return ' '
		}
		return r
	}, text)
	return s.redact(text)
}

// oneLine is plain for an error: one line of at most 200 characters. The value
// is redacted first: a cut could leave half of it, which nothing would find.
func (s *Session) oneLine(text string) string {
	text = s.plain(text, "")
	n := 0
	for i := range text {
		if n == maxErrorText {
			return text[:i]
		}
		n++
	}
	return text
}

// Shorten keeps at most n characters of text. The last one is … when it was cut.
// Remove a secret from the text first: a cut could leave half of it.
func Shorten(text string, n int) string {
	count, end := 0, 0
	for i := range text {
		if count == n {
			return text[:end] + "…"
		}
		if count == n-1 {
			end = i
		}
		count++
	}
	return text
}
