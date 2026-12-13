package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const (
	actorName  = "pergent-review-0123456789ab"
	actorToken = "actor-token-value"
)

var actorTime = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

// fakeActors is the store and the backend. It writes each step to log.
type fakeActors struct {
	substrate.ActorStore // the calls that no test makes: a nil pointer panic

	runs   map[string]store.ActorRun
	owners map[string]store.ActorOwner
	log    []string
	asked  int // how often ActorRun was called
	stored []store.ActorStatus
	hash   []byte // of the last PutActorStatus

	runErr, ownerErr, putErr, bundleErr, removeErr, stopErr error
	// ctxErr is the state of the context that RemoveGit got.
	ctxErr   error
	deadline time.Duration
}

func newFakeActors() *fakeActors {
	hash := sha256.Sum256([]byte(actorToken))
	return &fakeActors{
		runs:   map[string]store.ActorRun{actorName: {Name: actorName, Kind: "review", TokenHash: hash[:]}},
		owners: map[string]store.ActorOwner{actorName: {Recorded: true, Running: true, RunID: "r1"}},
	}
}

func (f *fakeActors) ActorRun(_ context.Context, name string) (store.ActorRun, bool, error) {
	f.asked++
	a, ok := f.runs[name]
	return a, ok, f.runErr
}

func (f *fakeActors) ActorOwner(_ context.Context, name string) (store.ActorOwner, error) {
	f.log = append(f.log, "owner "+name)
	return f.owners[name], f.ownerErr
}

func (f *fakeActors) PutActorStatus(_ context.Context, name string, tokenHash []byte, st store.ActorStatus) (store.ActorStatus, error) {
	f.log = append(f.log, "put "+name+" "+st.Step)
	if f.putErr != nil {
		return store.ActorStatus{}, f.putErr
	}
	for _, have := range f.stored { // as the SQL: the first one stays
		if have.Step == st.Step {
			return have, nil
		}
	}
	f.hash, f.stored = tokenHash, append(f.stored, st)
	return st, nil
}

func (f *fakeActors) Bundle(_ context.Context, name string) ([]byte, error) {
	f.log = append(f.log, "bundle "+name)
	return []byte(`{"version":1}`), f.bundleErr
}

func (f *fakeActors) RemoveGit(ctx context.Context, a store.ActorRun) error {
	f.log = append(f.log, "remove "+a.Name)
	f.ctxErr = ctx.Err()
	if at, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(at)
	}
	return f.removeErr
}

func (f *fakeActors) StopGitNotRemoved(_ context.Context, a store.ActorRun, _ error) error {
	f.log = append(f.log, "stop "+a.Name)
	return f.stopErr
}

// handler serves the 2 routes, and logs to the returned buffer.
func (f *fakeActors) handler() (http.Handler, *bytes.Buffer) {
	var logs bytes.Buffer
	mux := http.NewServeMux()
	(&actorHandler{backend: f, store: f, now: func() time.Time { return actorTime },
		log: slog.New(slog.NewTextHandler(&logs, nil))}).routes(mux)
	return mux, &logs
}

func actorRequest(method, name, endpoint, auth string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, "/actors/"+name+"/"+endpoint, body)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func getBundle(h http.Handler, name, token string) *httptest.ResponseRecorder {
	return serve(h, actorRequest(http.MethodGet, name, "bundle", "Bearer "+token, nil))
}

func postStatus(h http.Handler, body string) *httptest.ResponseRecorder {
	return serve(h, actorRequest(http.MethodPost, actorName, "status", "Bearer "+actorToken, strings.NewReader(body)))
}

// waitOf reads the answer of a status as the client does.
func waitOf(t *testing.T, rec *httptest.ResponseRecorder) int {
	t.Helper()
	var out struct {
		WaitSeconds *int `json:"wait_seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.WaitSeconds == nil {
		t.Fatalf("answer %d %q: %v", rec.Code, rec.Body, err)
	}
	return *out.WaitSeconds
}

// countedBody counts what is read of it.
type countedBody struct {
	io.Reader
	read int
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

// The token comes first, on both endpoints: nothing is read or done without it.
func TestBundleAndStatusToken(t *testing.T) {
	t.Parallel()
	const closed, other = "pergent-review-closed", "pergent-review-other"
	for _, c := range []struct {
		name, auth string
		want       int
	}{
		{actorName, "", 401},
		{"pergent-review-unknown", "", 401}, // the same: it does not tell which names exist
		{closed, "", 401},
		{actorName, "Basic " + actorToken, 401},
		{actorName, "Bearer ", 401},
		{actorName, "Bearer wrong", 401},
		{closed, "Bearer wrong", 401},
		{other, "Bearer " + actorToken, 401},                    // the token of another actor
		{"pergent-review-unknown", "Bearer " + actorToken, 401}, // and not with a made-up token
		{closed, "Bearer " + actorToken, 410},
	} {
		for endpoint, method := range map[string]string{"bundle": http.MethodGet, "status": http.MethodPost} {
			f := newFakeActors()
			gone := f.runs[actorName]
			gone.Name, gone.Closed = closed, true
			f.runs[closed] = gone
			f.runs[other] = store.ActorRun{Name: other, Kind: "review", TokenHash: bytes.Repeat([]byte{1}, sha256.Size)}
			h, _ := f.handler()
			body := &countedBody{Reader: strings.NewReader(`{"step":"checkout","exit_code":0}`)}
			if rec := serve(h, actorRequest(method, c.name, endpoint, c.auth, body)); rec.Code != c.want {
				t.Errorf("%s of %s with %q = %d, want %d", endpoint, c.name, c.auth, rec.Code, c.want)
			}
			if len(f.log) != 0 || body.read != 0 {
				t.Errorf("%s of %s with %q did %v and read %d bytes", endpoint, c.name, c.auth, f.log, body.read)
			}
		}
	}
}

// What can't be the name of an actor is an unknown name, and no query sees it.
// The answer is the one of a wrong token, to the byte.
func TestBundleAndStatusBadName(t *testing.T) {
	t.Parallel()
	for endpoint, method := range map[string]string{"bundle": http.MethodGet, "status": http.MethodPost} {
		f := newFakeActors()
		h, logs := f.handler()
		wrong := serve(h, actorRequest(method, actorName, endpoint, "Bearer wrong", nil))
		unknown := serve(h, actorRequest(method, "pergent-review-unknown", endpoint, "Bearer wrong", nil))
		if f.asked != 2 {
			t.Fatalf("%d queries, want 2", f.asked)
		}
		answers := map[string]*httptest.ResponseRecorder{"unknown": unknown}
		for _, name := range []string{"%00", "%ff", "a%00b", "a%2Fb", "Upper", "a.b", "a_b", "-a", "%20", strings.Repeat("a", 64)} {
			answers[name] = serve(h, actorRequest(method, name, endpoint, "Bearer "+actorToken, nil))
		}
		for name, rec := range answers {
			if rec.Code != 401 || rec.Body.String() != wrong.Body.String() || len(rec.Header()) != len(wrong.Header()) {
				t.Errorf("%s of %q = %d %q, want the answer of a wrong token", endpoint, name, rec.Code, rec.Body)
			}
		}
		if f.asked != 2 || logs.Len() != 0 {
			t.Errorf("%s: %d queries, log %q", endpoint, f.asked, logs)
		}
	}
}

// With no Substrate both routes are a 404, also when the dashboard's app serves
// every other path.
func TestBundleAndStatusNoBackend(t *testing.T) {
	t.Parallel()
	app := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "dashboard") })
	mux := Routes(dashboardDeps("https://pergent.example.com", app))
	for endpoint, method := range map[string]string{"bundle": http.MethodGet, "status": http.MethodPost} {
		for _, auth := range []string{"", "Bearer " + actorToken} {
			if rec := serve(mux, actorRequest(method, actorName, endpoint, auth, strings.NewReader("{}"))); rec.Code != http.StatusNotFound {
				t.Errorf("%s with %q = %d, want 404", endpoint, auth, rec.Code)
			}
		}
	}
}

// With a backend the routes are registered.
func TestBundleAndStatusRoutes(t *testing.T) {
	t.Parallel()
	d := dashboardDeps("", nil)
	d.Actors = newFakeActors()
	mux := Routes(d)
	for endpoint, method := range map[string]string{"bundle": http.MethodGet, "status": http.MethodPost} {
		if rec := serve(mux, actorRequest(method, actorName, endpoint, "", nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", endpoint, rec.Code)
		}
		rec := serve(mux, actorRequest(http.MethodPut, actorName, endpoint, "", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != method {
			t.Errorf("PUT %s = %d, Allow %q", endpoint, rec.Code, rec.Header().Get("Allow"))
		}
	}
}

func TestBundleOK(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	h, _ := f.handler()
	rec := getBundle(h, actorName, actorToken)
	if rec.Code != 200 || rec.Body.String() != `{"version":1}` || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("got %d %q %v", rec.Code, rec.Body, rec.Header())
	}
}

// The actor asks again on a 409 only.
func TestBundle409BeforeRecorded(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	clear(f.owners)
	h, _ := f.handler()
	if rec := getBundle(h, actorName, actorToken); rec.Code != http.StatusConflict || slices.Contains(f.log, "bundle "+actorName) {
		t.Errorf("got %d after %v", rec.Code, f.log)
	}
}

func TestBundle410AfterFinish(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	f.owners[actorName] = store.ActorOwner{Recorded: true, RunID: "r1"}
	h, _ := f.handler()
	if rec := getBundle(h, actorName, actorToken); rec.Code != http.StatusGone || slices.Contains(f.log, "bundle "+actorName) {
		t.Errorf("got %d after %v", rec.Code, f.log)
	}
}

func TestBundleWrongToken(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	h, logs := f.handler()
	if rec := getBundle(h, actorName, "wrong-token-value"); rec.Code != http.StatusUnauthorized || len(f.log) != 0 {
		t.Errorf("got %d after %v", rec.Code, f.log)
	}
	if strings.Contains(logs.String(), "wrong-token-value") {
		t.Error("the token is in the log")
	}
}

// An error is a 500 that says nothing more.
func TestBundleAndStatusErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom-detail")
	for name, c := range map[string]struct {
		set  func(*fakeActors)
		post bool
	}{
		"bundle, actor run": {func(f *fakeActors) { f.runErr = boom }, false},
		"bundle, owner":     {func(f *fakeActors) { f.ownerErr = boom }, false},
		"bundle, backend":   {func(f *fakeActors) { f.bundleErr = boom }, false},
		"status, actor run": {func(f *fakeActors) { f.runErr = boom }, true},
		"status, store":     {func(f *fakeActors) { f.putErr = boom }, true}, // the actor posts again
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeActors()
			c.set(f)
			h, logs := f.handler()
			rec := getBundle(h, actorName, actorToken)
			if c.post {
				rec = postStatus(h, `{"step":"checkout","exit_code":0,"log_tail":"a-log-line"}`)
			}
			if rec.Code != 500 || strings.Contains(rec.Body.String(), "boom") {
				t.Errorf("got %d %q", rec.Code, rec.Body)
			}
			if !strings.Contains(logs.String(), "boom-detail") || strings.Contains(logs.String(), "a-log-line") || strings.Contains(logs.String(), actorToken) {
				t.Errorf("log = %q", logs)
			}
		})
	}
}

// The credential goes first, then the status is stored, then the wait is
// answered. The actor may post again.
func TestStatusCheckout(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	h, _ := f.handler()
	for range 2 {
		rec := postStatus(h, `{"step":"checkout","exit_code":0,"log_tail":"cloned"}`)
		if rec.Code != 200 || waitOf(t, rec) != 15 {
			t.Errorf("got %d %q", rec.Code, rec.Body)
		}
	}
	once := []string{"remove " + actorName, "put " + actorName + " checkout"}
	if want := append(once, once...); !slices.Equal(f.log, want) {
		t.Errorf("steps = %v, want %v", f.log, want)
	}
	if want := (store.ActorStatus{Step: "checkout", LogTail: "cloned", UpdatedAt: actorTime}); f.stored[0] != want {
		t.Errorf("stored %+v, want %+v", f.stored[0], want)
	}
	if !bytes.Equal(f.hash, f.runs[actorName].TokenHash) {
		t.Error("stored with another token hash")
	}
	if f.deadline <= 0 || f.deadline > 22*time.Second {
		t.Errorf("the removal has %v; the actor waits 30 s", f.deadline)
	}
}

// The first status of a step stays, and the answer of a checkout follows it.
func TestStatusRepeated(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stored     store.ActorStatus
		body       string
		code, wait int
	}{
		"exit":                        {store.ActorStatus{Step: "exit", ExitCode: 1}, `{"step":"exit","exit_code":0}`, 200, 0},
		"checkout":                    {store.ActorStatus{Step: "checkout"}, `{"step":"checkout","exit_code":0}`, 200, 15},
		"a failure after the success": {store.ActorStatus{Step: "checkout"}, `{"step":"checkout","exit_code":1}`, 200, 0},
		"a failure again":             {store.ActorStatus{Step: "checkout", ExitCode: 1}, `{"step":"checkout","exit_code":1}`, 200, 0},
		"success after a failure":     {store.ActorStatus{Step: "checkout", ExitCode: 128}, `{"step":"checkout","exit_code":0}`, 409, 0},
		// The 409 was lost, and the actor posts again.
		"after pergent.sh's own failure": {store.ActorStatus{Step: "checkout", ExitCode: 1000}, `{"step":"checkout","exit_code":0}`, 409, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeActors()
			c.stored.LogTail, c.stored.UpdatedAt = "first", actorTime.Add(-time.Minute)
			f.stored = []store.ActorStatus{c.stored}
			h, _ := f.handler()
			rec := postStatus(h, c.body)
			if rec.Code != c.code || c.code == 200 && waitOf(t, rec) != c.wait || c.code != 200 && strings.Contains(rec.Body.String(), "wait") {
				t.Errorf("got %d %q, want %d and %d seconds", rec.Code, rec.Body, c.code, c.wait)
			}
			if !slices.Equal(f.stored, []store.ActorStatus{c.stored}) {
				t.Errorf("stored %+v, want only %+v", f.stored, c.stored)
			}
		})
	}
}

// What needs no removal answers 0 and leaves the egress policy alone.
func TestStatusNoWait(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ kind, body, step string }{
		"failed checkout":    {"review", `{"step":"checkout","exit_code":128}`, "checkout"},
		"signal":             {"review", `{"step":"checkout","exit_code":-1}`, "checkout"},
		"bundle":             {"review", `{"step":"bundle","exit_code":70}`, "bundle"},
		"exit":               {"review", `{"step":"exit","exit_code":0}`, "exit"},
		"checkout of a scan": {string(substrate.KindSecurity), `{"step":"checkout","exit_code":0}`, "checkout"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeActors()
			a := f.runs[actorName]
			a.Kind = c.kind
			f.runs[actorName] = a
			h, _ := f.handler()
			rec := postStatus(h, c.body)
			if rec.Code != 200 || waitOf(t, rec) != 0 || !slices.Equal(f.log, []string{"put " + actorName + " " + c.step}) {
				t.Errorf("got %d %q after %v", rec.Code, rec.Body, f.log)
			}
		})
	}
}

// The actor must not go on: never a wait, and no 5xx, which it would post again.
func TestStatusRemoveGitFails(t *testing.T) {
	t.Parallel()
	refused := errors.New("update refused")
	for name, c := range map[string]struct {
		remove, stop error
		want         int
		log          []string
	}{
		"stopped":            {refused, nil, 409, []string{"remove " + actorName, "stop " + actorName}},
		"not stopped either": {refused, errors.New("delete failed"), 409, []string{"remove " + actorName, "stop " + actorName}},
		"closed meanwhile":   {refused, store.ErrActorClosed, 410, []string{"remove " + actorName, "stop " + actorName}},
		"closed before":      {store.ErrActorClosed, nil, 410, []string{"remove " + actorName}},
		"unknown":            {store.ErrActorUnknown, nil, 401, []string{"remove " + actorName}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeActors()
			f.removeErr, f.stopErr = c.remove, c.stop
			h, _ := f.handler()
			rec := postStatus(h, `{"step":"checkout","exit_code":0}`)
			if rec.Code != c.want || !slices.Equal(f.log, c.log) || strings.Contains(rec.Body.String(), "wait_seconds") {
				t.Errorf("got %d %q after %v; want %d after %v", rec.Code, rec.Body, f.log, c.want, c.log)
			}
		})
	}
}

// An actor that hangs up posts again. Its first post must not fail the run.
func TestStatusHangUp(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	h, _ := f.handler()
	r := actorRequest(http.MethodPost, actorName, "status", "Bearer "+actorToken, nil)
	ctx, cancel := context.WithCancel(r.Context())
	r.Body = io.NopCloser(&countedBody{Reader: io.MultiReader(strings.NewReader(`{"step":"checkout","exit_code":0}`), hangUp(cancel))})
	r.ContentLength = -1
	serve(h, r.WithContext(ctx))
	if f.ctxErr != nil || len(f.stored) != 1 {
		t.Errorf("the removal got %v, stored %v", f.ctxErr, f.stored)
	}
}

// hangUp is the end of a body, where the client leaves.
type hangUp context.CancelFunc

func (h hangUp) Read([]byte) (int, error) { h(); return 0, io.EOF }

// The run has its result already, and the actor's exit comes after it.
func TestStatusAfterResult(t *testing.T) {
	t.Parallel()
	f := newFakeActors()
	f.owners[actorName] = store.ActorOwner{Recorded: true, RunID: "r1"}
	h, _ := f.handler()
	if rec := postStatus(h, `{"step":"exit","exit_code":0,"log_tail":"done"}`); rec.Code != 200 || len(f.stored) != 1 {
		t.Errorf("got %d, stored %v", rec.Code, f.stored)
	}
}

// The actor was closed after its token was checked.
func TestStatusAfterClose(t *testing.T) {
	t.Parallel()
	for want, err := range map[int]error{410: store.ErrActorClosed, 401: store.ErrActorUnknown} {
		f := newFakeActors()
		f.putErr = err
		h, _ := f.handler()
		if rec := postStatus(h, `{"step":"checkout","exit_code":0}`); rec.Code != want {
			t.Errorf("%v = %d %q, want %d", err, rec.Code, rec.Body, want)
		}
	}
}

func TestStatusBadStep(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"", "null", "{}", "[]", `{"step":"exit"`, `{"step":"review","exit_code":0}`, `{"exit_code":0}`,
		`{"step":"Checkout","exit_code":0}`,
		`{"step":"exit"}`, // no code is not a code of 0
		`{"step":"exit","exit_code":"0"}`, `{"step":"exit","exit_code":1.5}`,
		`{"step":"exit","exit_code":256}`, `{"step":"exit","exit_code":-2}`,
		`{"step":"checkout","exit_code":1000}`, // pergent.sh's own code
	} {
		f := newFakeActors()
		h, _ := f.handler()
		if rec := postStatus(h, body); rec.Code != http.StatusBadRequest || len(f.log) != 0 {
			t.Errorf("%q = %d after %v, want 400", body, rec.Code, f.log)
		}
	}
}

// The end of a log is what matters. It is cut on a whole character.
func TestStatusTail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ sent, want string }{
		"fits":        {strings.Repeat("a", 32768), strings.Repeat("a", 32768)},
		"cut":         {"start" + strings.Repeat("a", 32768), strings.Repeat("a", 32768)},
		"character":   {"é" + strings.Repeat("a", 32767), strings.Repeat("a", 32767)},
		"all escapes": {strings.Repeat("\x01", 32768), strings.Repeat("\x01", 32768)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeActors()
			h, _ := f.handler()
			body, err := json.Marshal(map[string]any{"step": "exit", "exit_code": 1, "log_tail": c.sent})
			if err != nil {
				t.Fatal(err)
			}
			if rec := postStatus(h, string(body)); rec.Code != 200 {
				t.Fatalf("got %d %q", rec.Code, rec.Body)
			}
			if got := f.stored[0].LogTail; got != c.want || !utf8.ValidString(got) {
				t.Errorf("stored %d bytes, want %d", len(got), len(c.want))
			}
		})
	}
}

func TestStatusTooLarge(t *testing.T) {
	t.Parallel()
	for name, length := range map[string]int64{"with a length": maxActorStatus + 1, "without one": -1} {
		f := newFakeActors()
		h, _ := f.handler()
		body := &countedBody{Reader: strings.NewReader(strings.Repeat(" ", maxActorStatus+1))}
		r := actorRequest(http.MethodPost, actorName, "status", "Bearer "+actorToken, body)
		r.ContentLength = length
		if rec := serve(h, r); rec.Code != http.StatusRequestEntityTooLarge || len(f.log) != 0 {
			t.Errorf("%s = %d after %v, want 413", name, rec.Code, f.log)
		}
		if length > 0 && body.read != 0 {
			t.Errorf("%s: %d bytes read", name, body.read)
		}
	}
}

// fakeSubstrate takes a launch and keeps the egress policy of the last actor.
type fakeSubstrate struct {
	substrate.API // the calls that no test makes: a nil pointer panic
	policy        *ateapi.EgressPolicy
	updateErr     error
	deleted       []string
}

func (s *fakeSubstrate) CreateActorTemplate(_ context.Context, in *ateapi.CreateActorTemplateRequest, _ ...grpc.CallOption) (*ateapi.ActorTemplate, error) {
	return in.ActorTemplate, nil
}

func (s *fakeSubstrate) CreateActor(_ context.Context, in *ateapi.CreateActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	return in.Actor, nil
}

func (s *fakeSubstrate) CreateActorEgressPolicy(_ context.Context, in *ateapi.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	s.policy = proto.Clone(in.EgressPolicy).(*ateapi.EgressPolicy)
	s.policy.Metadata.Uid, s.policy.Metadata.Version = "uid-1", 1
	return s.policy, nil
}

func (s *fakeSubstrate) ResumeActor(context.Context, *ateapi.ResumeActorRequest, ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	return &ateapi.ResumeActorResponse{}, nil
}

func (s *fakeSubstrate) GetActorEgressPolicy(context.Context, *ateapi.GetActorEgressPolicyRequest, ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	return s.policy, nil
}

func (s *fakeSubstrate) UpdateActorEgressPolicy(_ context.Context, in *ateapi.UpdateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	if s.updateErr != nil {
		return nil, s.updateErr
	}
	if m := in.EgressPolicy.Metadata; m.Uid != s.policy.Metadata.Uid || m.Version != s.policy.Metadata.Version {
		return nil, grpcstatus.Error(codes.Aborted, "EgressPolicy version conflict")
	}
	s.policy = in.EgressPolicy
	return s.policy, nil
}

func (s *fakeSubstrate) DeleteActor(_ context.Context, in *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	s.deleted = append(s.deleted, in.Actor.Name)
	return &ateapi.Actor{}, nil
}

// launchStore is a fakeActors that a real Runner can launch on.
type launchStore struct{ *fakeActors }

func (s launchStore) SubstrateSettings(context.Context) (store.SubstrateSettings, error) {
	return store.SubstrateSettings{Atespace: "pergent", CallbackURL: "http://pergent-sh.pergent.svc:8080"}, nil
}

func (s launchStore) OpenActor(_ context.Context, a store.ActorRun, _ time.Time) error {
	s.runs[a.Name], s.owners[a.Name] = a, store.ActorOwner{Recorded: true, Running: true}
	return nil
}

var runnerSecrets = kube.Secrets{GitToken: "git-token-value", LLMKey: "llm-key-value", ResultToken: "result-token-value"}

const (
	runnerBase  = "https://pergent.example.com/base"
	runnerImage = "ghcr.io/example/pergent:v0.16.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// runnerEnv is the endpoints on a real substrate.Runner with fakes below it.
func runnerEnv() (*substrate.Runner, *fakeSubstrate, *fakeActors, *fake.Clientset, http.Handler) {
	f, api, cs := newFakeActors(), &fakeSubstrate{}, fake.NewClientset()
	runner := &substrate.Runner{
		Clients: func(context.Context, string) (substrate.API, error) { return api, nil },
		Kube:    cs, Namespace: "reviews", CallbackURL: runnerBase, Store: launchStore{f},
		Now: func() time.Time { return actorTime }, Log: slog.New(slog.DiscardHandler),
	}
	mux := http.NewServeMux()
	(&actorHandler{backend: runner, store: f, log: slog.New(slog.DiscardHandler)}).routes(mux)
	return runner, api, f, cs, mux
}

func runnerReview() kube.JobParams {
	const id = "7f3a9c12-0b4d-4e5f-8a6b-1c2d3e4f5a6b"
	return kube.JobParams{
		Name: kube.JobName(id), RunID: id, Image: runnerImage,
		Timeout: 10 * time.Minute, CloneAllowance: 2 * time.Minute, Concurrency: 4, MaxTurns: 40,
		RepoURL: "https://gitlab.example.com/acme/widgets.git", ChangeRef: "refs/merge-requests/42/head",
		TargetBranch: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		GitUsername: "deploy", ResultURL: runnerBase + "/runs/" + id + "/result",
		LLM:          config.LLM{Provider: "anthropic", Model: "claude-sonnet-4"},
		Inputs:       &inputs.Inputs{Skills: map[string][]byte{"security": []byte("# security\n")}, Instructions: []byte("be kind <&>")},
		LinkedClones: []kube.LinkedClone{{Dir: "linked-1", CloneURL: "https://git.example.org/acme/api.git"}},
		GraphURL:     runnerBase + "/runs/" + id + "/graph", GraphImage: "ghcr.io/example/pergent.sh:v1.0.0",
	}
}

// runnerLaunches are a launch of each kind of run. Each returns its name.
var runnerLaunches = map[string]func(context.Context, *substrate.Runner) (string, error){
	"review": func(ctx context.Context, r *substrate.Runner) (string, error) {
		p := runnerReview()
		return p.Name, r.Launch(ctx, p, runnerSecrets)
	},
	"judge": func(ctx context.Context, r *substrate.Runner) (string, error) {
		p := runnerReview()
		p.Reviewer = kube.ReviewerJudge
		p.Judge = &kube.JudgeParams{BaseURL: runnerBase + "/runs/" + p.RunID + "/reviewers", Reviewers: []int{1, 2}}
		return p.Name, r.Launch(ctx, p, runnerSecrets)
	},
	"API review": func(ctx context.Context, r *substrate.Runner) (string, error) {
		p := runnerReview()
		p.RepoURL, p.ChangeRef, p.TargetBranch, p.GitUsername = "", "", "", ""
		p.LinkedClones, p.GraphURL, p.GraphImage = nil, "", ""
		p.Import, p.APIClient = []byte("blob\nmark :1\ndata 2\nhi\n"), "ci"
		return p.Name, r.Launch(ctx, p, runnerSecrets)
	},
	"security": func(ctx context.Context, r *substrate.Runner) (string, error) {
		const id = "9b1e7c20-4d3a-4f8b-a5c6-0e2d1f3a4b5c"
		p := kube.SecurityJobParams{
			Name: kube.SecurityJobName(id), ScanID: id, Image: runnerImage, Commit: strings.Repeat("c", 40),
			SourceURL: runnerBase + "/security-scans/" + id + "/source",
			ResultURL: runnerBase + "/security-scans/" + id + "/result",
			LLM:       config.LLM{Provider: "openai", Model: "gpt-5", BaseURL: "https://llm.example.com/v1"},
			Timeout:   90 * time.Minute, Deadline: 100 * time.Minute,
			Proxy: "http://user:proxy-password@proxy.example.com:3128", Prior: []byte(`{"version":1}`),
		}
		return p.Name, r.LaunchSecurity(ctx, p, runnerSecrets.LLMKey, runnerSecrets.ResultToken)
	},
}

// clientBundle is the Bundle of `pergent actor-run`, field by field.
type clientBundle struct {
	Version int               `json:"version"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Files   []struct {
		Path string `json:"path"`
		Mode uint32 `json:"mode"`
		Data []byte `json:"data"`
	} `json:"files"`
	Downloads []struct {
		URL      string `json:"url"`
		Path     string `json:"path"`
		Optional bool   `json:"optional"`
	} `json:"downloads"`
	Checkout *struct {
		Script string            `json:"script"`
		Env    map[string]string `json:"env"`
		Dir    string            `json:"dir"`
	} `json:"checkout"`
}

// No bundle holds a secret: not as it is, not in base64, and not in a file.
func TestBundleNoSecrets(t *testing.T) {
	t.Parallel()
	secrets := []string{runnerSecrets.GitToken, runnerSecrets.LLMKey, runnerSecrets.ResultToken, "proxy-password"}
	for name, launch := range runnerLaunches {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, _, _, cs, h := runnerEnv()
			job, err := launch(t.Context(), runner)
			if err != nil {
				t.Fatal(err)
			}
			// The run does have them, where only the gateway reads.
			sec, err := cs.CoreV1().Secrets("reviews").Get(t.Context(), kube.SecretName(job), metav1.GetOptions{})
			if err != nil || string(sec.Data["result-token"]) != runnerSecrets.ResultToken || string(sec.Data["llm-api-key"]) != runnerSecrets.LLMKey {
				t.Fatalf("the credential Secret is not as expected: %v", err)
			}
			rec := getBundle(h, job, runnerSecrets.ResultToken)
			if rec.Code != 200 {
				t.Fatalf("got %d %q", rec.Code, rec.Body)
			}
			var b clientBundle
			if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
			texts := map[string]string{"the answer": rec.Body.String()}
			for _, f := range b.Files {
				texts[f.Path] = string(f.Data)
			}
			for where, text := range texts {
				for _, s := range secrets {
					for _, form := range []string{s, base64.StdEncoding.EncodeToString([]byte(s)),
						strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(s)), "="),
						base64.StdEncoding.EncodeToString([]byte("deploy:" + s))} {
						if strings.Contains(text, form) {
							t.Errorf("%s holds the secret %s", where, s)
						}
					}
				}
			}
		})
	}
}

// The client decodes each bundle and accepts it: its own checks are here too.
func TestBundleClientDecodes(t *testing.T) {
	t.Parallel()
	const base = "http://pergent-sh.pergent.svc:8080"
	for name, want := range map[string]struct {
		arg       string
		files     []string
		downloads map[string]bool // the path, and whether it is optional
		checkout  bool
	}{
		"review":     {"agent", []string{"/in/instructions.md", "/in/skills/security.md"}, map[string]bool{kube.GraphFile: true}, true},
		"judge":      {"agent", nil, nil, true},
		"API review": {"agent", []string{"/files/import", "/in/instructions.md", "/in/skills/security.md"}, nil, true},
		"security":   {"scan", []string{"/in/prior.json"}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, _, _, _, h := runnerEnv()
			job, err := runnerLaunches[name](t.Context(), runner)
			if err != nil {
				t.Fatal(err)
			}
			rec := getBundle(h, job, runnerSecrets.ResultToken)
			var b clientBundle
			dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
			dec.DisallowUnknownFields() // a field the client does not know is a mistake
			if err := dec.Decode(&b); err != nil {
				t.Fatalf("%d: %v", rec.Code, err)
			}
			if b.Version != 1 || len(b.Args) == 0 || b.Args[0] != want.arg || len(b.Env) == 0 {
				t.Errorf("version %d, args %v, %d env", b.Version, b.Args, len(b.Env))
			}
			if (b.Checkout != nil) != want.checkout || b.Checkout != nil && (b.Checkout.Script == "" || b.Checkout.Dir != "/workspace" || b.Checkout.Env["HEAD_SHA"] == "") {
				t.Errorf("checkout = %+v", b.Checkout)
			}
			var files []string
			for _, f := range b.Files {
				files = append(files, f.Path)
				wantMode := uint32(0o644)
				if f.Path == "/files/import" || name == "security" { // from a Secret
					wantMode = 0o444
				}
				if !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || f.Mode != wantMode {
					t.Errorf("file %s has mode %o, want %o", f.Path, f.Mode, wantMode)
				}
				if f.Path == "/in/instructions.md" && string(f.Data) != "be kind <&>" {
					t.Errorf("instructions = %q", f.Data)
				}
			}
			slices.Sort(files)
			if want.files != nil && !slices.Equal(files, want.files) {
				t.Errorf("files = %v, want %v", files, want.files)
			}
			for _, d := range b.Downloads {
				if !strings.HasPrefix(d.URL, base+"/") || path.Clean(d.Path) != d.Path {
					t.Errorf("download %+v is not on the server of the actor", d)
				}
				if opt, ok := want.downloads[d.Path]; want.downloads != nil && (!ok || opt != d.Optional) {
					t.Errorf("download %+v, want %v", d, want.downloads)
				}
				if name == "judge" && d.Optional {
					t.Errorf("the result of a reviewer is optional: %+v", d)
				}
			}
			if name == "judge" && len(b.Downloads) != 2 || name == "review" && len(b.Downloads) != 1 {
				t.Errorf("downloads = %+v", b.Downloads)
			}
		})
	}
}

// The whole way, from the actor's post to the policy that Substrate holds.
func TestStatusCheckoutRemovesGit(t *testing.T) {
	t.Parallel()
	runner, api, f, _, h := runnerEnv()
	job, err := runnerLaunches["review"](t.Context(), runner)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(api.policy.String(), substrate.KeyGitBasic) {
		t.Fatal("the launch gave no git rule")
	}
	rules := len(api.policy.Rules)
	rec := serve(h, actorRequest(http.MethodPost, job, "status", "Bearer "+runnerSecrets.ResultToken, strings.NewReader(`{"step":"checkout","exit_code":0}`)))
	if rec.Code != 200 || waitOf(t, rec) != 15 {
		t.Errorf("got %d %q", rec.Code, rec.Body)
	}
	// The git host and the linked one go, the callback and the model stay.
	if strings.Contains(api.policy.String(), substrate.KeyGitBasic) || rules != 4 || len(api.policy.Rules) != 2 {
		t.Errorf("%d rules before, %d after: %v", rules, len(api.policy.Rules), api.policy)
	}
	if len(f.stored) != 1 || len(api.deleted) != 0 {
		t.Errorf("stored %v, deleted %v", f.stored, api.deleted)
	}
}

func TestStatusCheckoutNotRemoved(t *testing.T) {
	t.Parallel()
	runner, api, f, cs, h := runnerEnv()
	job, err := runnerLaunches["review"](t.Context(), runner)
	if err != nil {
		t.Fatal(err)
	}
	api.updateErr = grpcstatus.Error(codes.PermissionDenied, "no")
	rec := serve(h, actorRequest(http.MethodPost, job, "status", "Bearer "+runnerSecrets.ResultToken, strings.NewReader(`{"step":"checkout","exit_code":0}`)))
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d %q", rec.Code, rec.Body)
	}
	if !slices.Equal(api.deleted, []string{job}) || len(f.stored) != 1 || f.stored[0].Step != "checkout" || f.stored[0].ExitCode == 0 {
		t.Errorf("deleted %v, stored %+v", api.deleted, f.stored)
	}
	// The engine ends the run and deletes the rest: it needs the objects.
	if _, err := cs.CoreV1().Secrets("reviews").Get(t.Context(), kube.SecretName(job), metav1.GetOptions{}); err != nil || f.runs[job].Closed {
		t.Errorf("the rest of the run is gone: %v", err)
	}
}
