package callback

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/security"
)

// fakeSecurityResults is one scan with one token: the first result is
// stored, a later one conflicts, any other token is unauthorized. An update
// gets the outcome and the error set here.
type fakeSecurityResults struct {
	token    string
	done     bool
	authErr  error // SecurityTokenOK's error
	calls    int   // CompleteSecurityScan calls
	stored   []byte
	tooLarge []string

	updates       [][]byte // the bodies UpdateSecurityScan got
	updateOutcome security.Outcome
	updateErr     error
}

func (f *fakeSecurityResults) SecurityTokenOK(_ context.Context, _, token string) (bool, error) {
	return token == f.token, f.authErr
}

func (f *fakeSecurityResults) CompleteSecurityScan(_ context.Context, _, token string, body []byte) (security.Outcome, error) {
	f.calls++
	switch {
	case token != f.token:
		return security.Unauthorized, nil
	case f.done:
		return security.Conflict, nil
	}
	f.done, f.stored = true, body
	return security.Stored, nil
}

func (f *fakeSecurityResults) UpdateSecurityScan(_ context.Context, _, _ string, body []byte) (security.Outcome, error) {
	f.updates = append(f.updates, body)
	return f.updateOutcome, f.updateErr
}

func (f *fakeSecurityResults) SecurityTooLarge(_ context.Context, _, token string) error {
	f.tooLarge = append(f.tooLarge, token)
	return nil
}

func postSecurity(h http.Handler, method, token string, body []byte) *httptest.ResponseRecorder {
	return callSecurity(h, "result", method, token, body)
}

// callSecurity calls the route /security-scans/s1/<route> of h.
func callSecurity(h http.Handler, route, method, token string, body []byte) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle("/security-scans/{id}/"+route, h)
	req := httptest.NewRequest(method, "/security-scans/s1/"+route, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// The result route takes one result per token: GET is 405, no or a wrong
// token 401, a body over security.MaxBodyBytes 413 (and the scan fails at
// once), the first post 204 and a second 409. The log never holds the token.
func TestSecurityHandler(t *testing.T) {
	t.Parallel()
	const token = "scan-token-1234567890"
	f := &fakeSecurityResults{token: token}
	var logs bytes.Buffer
	h := &SecurityHandler{Scans: f, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	body := []byte(`{"kind":"security"}`)

	if rec := postSecurity(h, http.MethodGet, token, nil); rec.Code != http.StatusMethodNotAllowed ||
		rec.Header().Get("Allow") != http.MethodPost {
		t.Errorf("GET = %d, Allow %q; want 405, POST", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := postSecurity(h, http.MethodPost, "", body); rec.Code != http.StatusUnauthorized {
		t.Errorf("no bearer = %d; want 401", rec.Code)
	}
	big := []byte(strings.Repeat("x", security.MaxBodyBytes+1))
	if rec := postSecurity(h, http.MethodPost, token, big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("over 12 MiB = %d; want 413", rec.Code)
	}
	if len(f.tooLarge) != 1 || f.tooLarge[0] != token || f.done {
		t.Errorf("SecurityTooLarge calls = %d, stored %v; want one with the token, nothing stored", len(f.tooLarge), f.done)
	}
	if rec := postSecurity(h, http.MethodPost, "wrong", body); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d; want 401", rec.Code)
	}
	if rec := postSecurity(h, http.MethodPost, token, body); rec.Code != http.StatusNoContent {
		t.Fatalf("first post = %d; want 204", rec.Code)
	}
	if !bytes.Equal(f.stored, body) {
		t.Errorf("stored %q; want the posted body", f.stored)
	}
	if rec := postSecurity(h, http.MethodPost, token, body); rec.Code != http.StatusConflict {
		t.Errorf("second post = %d; want 409", rec.Code)
	}
	if strings.Contains(logs.String(), token) {
		t.Errorf("the log holds the token: %s", logs.String())
	}
}

// The update route answers by what became of the update: 204, 409, 422 or 401.
// A body over the limit is 413 and does not end the scan. An error is a 500
// that says nothing of it. The log never holds the token.
func TestSecurityUpdateHandler(t *testing.T) {
	t.Parallel()
	const token = "scan-token-1234567890"
	body := []byte(`{"kind":"security","status":"partial"}`)
	big := bytes.Repeat([]byte("x"), security.MaxBodyBytes+1)
	for _, c := range []struct {
		name, method, token string
		body                []byte
		outcome             security.Outcome
		err                 error
		code                int
		text                string
		updates             int
	}{
		{name: "stored", outcome: security.Stored, code: http.StatusNoContent, updates: 1},
		{name: "the scan ended", outcome: security.Conflict, code: http.StatusConflict, updates: 1},
		{name: "can't be used", outcome: security.Invalid, code: http.StatusUnprocessableEntity,
			text: "the update can't be used", updates: 1},
		{name: "the token was spent since", outcome: security.Unauthorized, code: http.StatusUnauthorized, updates: 1},
		{name: "no token", token: "-", code: http.StatusUnauthorized},
		{name: "wrong token", token: "wrong", code: http.StatusUnauthorized},
		{name: "over 12 MiB", body: big, code: http.StatusRequestEntityTooLarge},
		{name: "GET", method: http.MethodGet, code: http.StatusMethodNotAllowed},
		{name: "error", err: errors.New("database down"), code: http.StatusInternalServerError, text: "internal error",
			updates: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeSecurityResults{token: token, updateOutcome: c.outcome, updateErr: c.err}
			var logs bytes.Buffer
			h := &SecurityUpdateHandler{Scans: f, Log: slog.New(slog.NewTextHandler(&logs, nil))}
			method, bearer, sent := http.MethodPost, token, body
			if c.method != "" {
				method = c.method
			}
			if c.token != "" {
				bearer = strings.TrimPrefix(c.token, "-")
			}
			if c.body != nil {
				sent = c.body
			}

			rec := callSecurity(h, "update", method, bearer, sent)
			if rec.Code != c.code {
				t.Errorf("answer = %d %q; want %d", rec.Code, rec.Body, c.code)
			}
			if got := strings.TrimSpace(rec.Body.String()); c.text != "" && got != c.text {
				t.Errorf("text = %q; want %q", got, c.text)
			}
			if len(f.updates) != c.updates || (c.updates == 1 && !bytes.Equal(f.updates[0], body)) {
				t.Errorf("updates = %q; want %d, the body as posted", f.updates, c.updates)
			}
			if f.calls != 0 || len(f.tooLarge) != 0 {
				t.Errorf("%d results and %d too large; want no call that ends the scan", f.calls, len(f.tooLarge))
			}
			if strings.Contains(logs.String(), token) {
				t.Errorf("the log holds the token: %s", logs.String())
			}
		})
	}
}
