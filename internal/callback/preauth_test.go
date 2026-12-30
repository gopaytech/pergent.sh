package callback

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/readiness"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/skillfetch"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// countingBody is a request body of left bytes that allocates nothing and
// counts what the handler read of it.
type countingBody struct{ left, read int64 }

func (b *countingBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), b.left)
	for i := range n {
		p[i] = '{'
	}
	b.left -= n
	b.read += n
	return int(n), nil
}

func (b *countingBody) Close() error { return nil }

// fakeFetches is one skill fetch with one token.
type fakeFetches struct {
	token    string
	authErr  error
	calls    int
	tooLarge int
}

func (f *fakeFetches) JobTokenOK(_ context.Context, _, token string) (bool, error) {
	return token == f.token, f.authErr
}

func (f *fakeFetches) CompleteJob(_ context.Context, _, token string, _ []byte) (skillfetch.JobOutcome, error) {
	f.calls++
	if token != f.token {
		return skillfetch.JobUnauthorized, nil
	}
	return skillfetch.JobStored, nil
}

func (f *fakeFetches) JobTooLarge(_ context.Context, _, token string) error {
	if token == f.token {
		f.tooLarge++
	}
	return nil
}

// preauthRoute is one Job result route, set up fresh for each check.
type preauthRoute struct {
	name    string
	pattern string
	path    string
	limit   int64
	body    string // a body the live token gets okCode for
	okCode  int
	// goesOn is set for a route where a body over the limit does not fail the
	// Job.
	goesOn bool
	// open returns the handler, with its token pre-check failing with
	// authErr, and how often the step that takes the body was reached and
	// how often the Job was failed for a body over the limit (always 0 for
	// a route that does not do that).
	open func(authErr error) (h http.Handler, reached, tooLarge func() int)
}

func preauthRoutes() []preauthRoute {
	quiet := slog.New(slog.DiscardHandler)
	zero := func() int { return 0 }
	return []preauthRoute{
		{
			name: "run result", pattern: "POST /runs/{id}/result", path: "/runs/" + runID + "/result",
			limit: maxBodyBytes, body: resultJSON(base, head), okCode: http.StatusOK,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := newFake()
				f.outcome, f.authErr = store.ResultStored, authErr
				h := &Handler{Results: f, Now: func() time.Time { return now }, Log: quiet}
				return waitUsage(h, &h.usageWork), func() int { return f.calls }, zero
			},
		},
		{
			name: "member result", pattern: "POST /runs/{id}/members/{member}/result",
			path:  "/runs/" + runID + "/members/" + memberID + "/result",
			limit: maxBodyBytes, body: resultJSON(base, head), okCode: http.StatusOK,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := newFakeMembers()
				f.authErr = authErr
				h := &MemberHandler{Members: f, Now: func() time.Time { return now }, Log: quiet}
				return waitUsage(h, &h.usageWork), func() int { return f.calls }, zero
			},
		},
		{
			name: "graph build", pattern: "POST /graphs/{id}/result", path: "/graphs/b1/result",
			limit: maxGraphBody, body: `{"error":"x"}`, okCode: http.StatusNoContent,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := &fakeGraphs{buildToken: "good", authErr: authErr}
				return &GraphHandler{Graphs: f, Log: quiet}, func() int { return f.calls }, func() int { return f.tooLarge }
			},
		},
		{
			name: "security scan", pattern: "/security-scans/{id}/result", path: "/security-scans/s1/result",
			limit: security.MaxBodyBytes, body: `{"kind":"security"}`, okCode: http.StatusNoContent,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := &fakeSecurityResults{token: "good", authErr: authErr}
				return &SecurityHandler{Scans: f, Log: quiet}, func() int { return f.calls }, func() int { return len(f.tooLarge) }
			},
		},
		{
			name: "security scan update", pattern: "/security-scans/{id}/update", path: "/security-scans/s1/update",
			limit: security.MaxBodyBytes, body: `{"kind":"security"}`, okCode: http.StatusNoContent, goesOn: true,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := &fakeSecurityResults{token: "good", authErr: authErr, updateOutcome: security.Stored}
				return &SecurityUpdateHandler{Scans: f, Log: quiet}, func() int { return len(f.updates) },
					func() int { return len(f.tooLarge) }
			},
		},
		{
			name: "readiness scan", pattern: "POST /readiness-scans/{id}/result", path: "/readiness-scans/s1/result",
			limit: readiness.MaxResultBytes, body: `{"files":[]}`, okCode: http.StatusNoContent,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := &fakeScans{token: "good", authErr: authErr}
				return &ScanHandler{Scans: f, Log: quiet}, func() int { return f.calls }, func() int { return len(f.tooLarge) }
			},
		},
		{
			name: "skill fetch", pattern: "POST /skill-fetches/{id}/result", path: "/skill-fetches/f1/result",
			limit: skillfetch.MaxFetchBytes, body: `{}`, okCode: http.StatusNoContent,
			open: func(authErr error) (http.Handler, func() int, func() int) {
				f := &fakeFetches{token: "good", authErr: authErr}
				return &FetchHandler{Fetches: f, Log: quiet}, func() int { return f.calls }, func() int { return f.tooLarge }
			},
		},
	}
}

// waitUsage serves h, then waits for the usage writes it started.
func waitUsage(h http.Handler, work interface{ Wait() }) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		work.Wait()
	})
}

// postCounted posts a body of size bytes (announced as length; -1 for none)
// on route and reports the answer and how many body bytes were read.
func postCounted(rt preauthRoute, h http.Handler, auth string, size, length int64) (int, int64) {
	mux := http.NewServeMux()
	mux.Handle(rt.pattern, h)
	body := &countingBody{left: size}
	req := httptest.NewRequest(http.MethodPost, rt.path, nil)
	req.Body, req.ContentLength = body, length
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code, body.read
}

// Every Job result route checks the token before it reads a byte of the
// body: a caller without the live token gets 401 with nothing read, so it
// can't make pergent.sh hold a body. The live token with a Content-Length
// over the route's limit gets 413, also with nothing read; with a usable
// body it is answered as before.
func TestResultRoutesCheckTheTokenBeforeTheBody(t *testing.T) {
	t.Parallel()
	for _, rt := range preauthRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			for _, auth := range []string{"", "Basic good", "Bearer ", "Bearer wrong"} {
				h, reached, tooLarge := rt.open(nil)
				code, read := postCounted(rt, h, auth, rt.limit, rt.limit)
				if code != http.StatusUnauthorized || read != 0 || reached() != 0 || tooLarge() != 0 {
					t.Errorf("auth %q = %d, %d bytes read, body step %d, too large %d; want 401 with nothing read",
						auth, code, read, reached(), tooLarge())
				}
			}
			// Without a Content-Length too: nothing is read.
			h, reached, _ := rt.open(nil)
			if code, read := postCounted(rt, h, "Bearer wrong", rt.limit, -1); code != http.StatusUnauthorized || read != 0 || reached() != 0 {
				t.Errorf("wrong token, no length = %d, %d bytes read; want 401 with nothing read", code, read)
			}

			// The pre-check failing is a 500, with nothing read.
			h, reached, _ = rt.open(errors.New("database down"))
			if code, read := postCounted(rt, h, "Bearer good", 64, 64); code != http.StatusInternalServerError || read != 0 || reached() != 0 {
				t.Errorf("pre-check error = %d, %d bytes read; want 500 with nothing read", code, read)
			}

			h, reached, tooLarge := rt.open(nil)
			code, read := postCounted(rt, h, "Bearer good", rt.limit+1, rt.limit+1)
			if code != http.StatusRequestEntityTooLarge || read != 0 || reached() != 0 {
				t.Errorf("length over the limit = %d, %d bytes read; want 413 with nothing read", code, read)
			}
			want := 0
			if rt.okCode == http.StatusNoContent && !rt.goesOn {
				want = 1
			}
			if tooLarge() != want {
				t.Errorf("length over the limit failed the Job %d times; want %d", tooLarge(), want)
			}

			h, reached, _ = rt.open(nil)
			mux := http.NewServeMux()
			mux.Handle(rt.pattern, h)
			req := httptest.NewRequest(http.MethodPost, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Authorization", "Bearer good")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != rt.okCode || reached() != 1 {
				t.Errorf("live token = %d (body step %d); want %d: %s", rec.Code, reached(), rt.okCode, rec.Body)
			}
		})
	}
}
