package dashboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/password"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	wrongCredentialsBody = `{"error":"wrong username or password"}`
	tooManyAttemptsBody  = `{"error":"too many sign-in attempts, try again later"}`
)

// doJSON serves one request with body as its JSON body (nil: none) and
// records the response.
func (e *env) doJSON(method, target string, cookies []*http.Cookie, header map[string]string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.mu.Lock()
	e.responses = append(e.responses, rec)
	e.mu.Unlock()
	return rec
}

// loginCSRF fetches the sign-in form's CSRF cookie and token.
func (e *env) loginCSRF() (*http.Cookie, string) {
	e.t.Helper()
	rec := e.do("GET", "/auth/csrf", nil, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET /auth/csrf = %d %s", rec.Code, rec.Body)
	}
	var body struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		e.t.Fatal(err)
	}
	c := cookie(rec, loginCSRFCookieName)
	if c == nil {
		e.t.Fatal("GET /auth/csrf set no cookie")
	}
	return c, body.CSRFToken
}

// passwordSignIn posts username and pw with a fresh login CSRF token, from
// the client IP ip ("" for the request's default address).
func (e *env) passwordSignIn(username, pw, ip string) *httptest.ResponseRecorder {
	e.t.Helper()
	c, token := e.loginCSRF()
	header := map[string]string{CSRFHeader: token}
	if ip != "" {
		header["X-Forwarded-For"] = ip
	}
	return e.doJSON("POST", "/auth/password", []*http.Cookie{c}, header,
		map[string]string{"username": username, "password": pw})
}

// signInPassword signs username in with pw and returns the session cookie.
func (e *env) signInPassword(username, pw string) *http.Cookie {
	e.t.Helper()
	rec := e.passwordSignIn(username, pw, "")
	if rec.Code != http.StatusNoContent {
		e.t.Fatalf("POST /auth/password = %d %s", rec.Code, rec.Body)
	}
	c := cookie(rec, SessionCookieName)
	if c == nil {
		e.t.Fatal("password sign-in set no session cookie")
	}
	return c
}

// addPasswordAccount stores a password account with password pw.
func (e *env) addPasswordAccount(username, pw string, mustChange bool) store.Account {
	e.t.Helper()
	h, err := password.Hash(pw)
	if err != nil {
		e.t.Fatal(err)
	}
	a, err := e.st.CreatePasswordAccount(ctx, username, h, mustChange, e.clock.now())
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

// audits returns the audit log's actions, oldest first, as "actor action".
func (e *env) audits() []string {
	e.t.Helper()
	entries, err := e.st.AuditLog(ctx, 0, 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		out = append(out, entries[i].Actor+" "+entries[i].Action)
	}
	return out
}

func body(rec *httptest.ResponseRecorder) string { return strings.TrimSpace(rec.Body.String()) }

func TestBootstrapFromEnv(t *testing.T) {
	e := newEnv(t, nil)
	e.cfg.Dashboard.AdminPasswordEnv = "PERGENT_TEST_ADMIN_PASSWORD"
	t.Setenv("PERGENT_TEST_ADMIN_PASSWORD", "first-admin-password-1")
	logs := &lockedBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	if err := Bootstrap(ctx, e.st, e.cfg, e.clock.now(), log); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if strings.Contains(logs.String(), "first-admin-password-1") || strings.Contains(logs.String(), "initial admin password") {
		t.Errorf("Bootstrap logged the password from the environment: %s", logs)
	}
	a, found, err := e.st.PasswordAccount(ctx, "admin")
	if err != nil || !found || !a.MustChangePassword {
		t.Fatalf("admin account = %+v, %v, %v; want one that must change its password", a, found, err)
	}
	c := e.signInPassword("admin", "first-admin-password-1")
	if code, m := e.me(c); code != 200 || m.Username != "admin" || !m.MustChangePassword {
		t.Errorf("/api/me = %d %+v, want admin with mustChangePassword", code, m)
	}
	// A later change of the variable does nothing.
	t.Setenv("PERGENT_TEST_ADMIN_PASSWORD", "another-admin-password")
	if err := Bootstrap(ctx, e.st, e.cfg, e.clock.now(), log); err != nil {
		t.Fatalf("second Bootstrap: %v", err)
	}
	if rec := e.passwordSignIn("admin", "another-admin-password", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("sign-in with the changed variable = %d, want 401", rec.Code)
	}
}

func TestBootstrapGenerated(t *testing.T) {
	for name, envName := range map[string]string{"no variable": "", "empty variable": "PERGENT_TEST_ADMIN_PASSWORD"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.cfg.Dashboard.AdminPasswordEnv = envName
			t.Setenv("PERGENT_TEST_ADMIN_PASSWORD", "")
			logs := &lockedBuffer{}
			log := slog.New(slog.NewJSONHandler(logs, nil))
			if err := Bootstrap(ctx, e.st, e.cfg, e.clock.now(), log); err != nil {
				t.Fatalf("Bootstrap: %v", err)
			}
			var lines []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if !strings.Contains(line, "initial admin password") {
					continue
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(line), &m); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, m)
			}
			if len(lines) != 1 {
				t.Fatalf("%d log lines hold the initial admin password, want 1: %s", len(lines), logs)
			}
			pw, _ := lines[0]["password"].(string)
			if lines[0]["level"] != "WARN" || lines[0]["msg"] != "initial admin password" || len(pw) < 24 {
				t.Errorf("log line = %v, want a Warn with a password of 24+ characters", lines[0])
			}
			c := e.signInPassword("admin", pw)
			if code, m := e.me(c); code != 200 || !m.MustChangePassword {
				t.Errorf("/api/me = %d %+v, want mustChangePassword", code, m)
			}

			before := logs.String()
			if err := Bootstrap(ctx, e.st, e.cfg, e.clock.now(), log); err != nil {
				t.Fatalf("second Bootstrap: %v", err)
			}
			if logs.String() != before {
				t.Errorf("second Bootstrap logged %q", strings.TrimPrefix(logs.String(), before))
			}
			if n, err := e.st.CountPasswordAccounts(ctx); err != nil || n != 1 {
				t.Errorf("password accounts = %d, %v; want 1", n, err)
			}
		})
	}
}

func TestLoginCSRFCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	rec := e.do("GET", "/auth/csrf", nil, nil)
	c := cookie(rec, loginCSRFCookieName)
	if rec.Code != 200 || c == nil {
		t.Fatalf("GET /auth/csrf = %d, cookie %v", rec.Code, c)
	}
	if c.Name != "__Host-pergent_login_csrf" || c.Path != "/" || c.MaxAge != 600 || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteStrictMode || c.Domain != "" {
		t.Errorf("login CSRF cookie = %+v", c)
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(raw) != 32 {
		t.Errorf("login CSRF token %q is not 32 random bytes", c.Value)
	}
	if body(rec) != `{"csrfToken":"`+c.Value+`"}` {
		t.Errorf("body = %s, want the cookie's token", rec.Body)
	}
	if _, other := e.loginCSRF(); other == c.Value {
		t.Error("two GET /auth/csrf gave the same token")
	}
}

func TestPasswordSignIn(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	creds := map[string]string{"username": "ops", "password": "ops-password-123"}

	c, token := e.loginCSRF()
	other, otherToken := e.loginCSRF()
	for name, req := range map[string]struct {
		cookies []*http.Cookie
		header  map[string]string
	}{
		"no cookie":        {nil, map[string]string{CSRFHeader: token}},
		"no header":        {[]*http.Cookie{c}, nil},
		"wrong header":     {[]*http.Cookie{c}, map[string]string{CSRFHeader: otherToken}},
		"another's cookie": {[]*http.Cookie{other}, map[string]string{CSRFHeader: token}},
	} {
		rec := e.doJSON("POST", "/auth/password", req.cookies, req.header, creds)
		if rec.Code != http.StatusForbidden || !strings.Contains(body(rec), `"code":"csrf"`) {
			t.Errorf("%s: POST /auth/password = %d %s, want 403 csrf", name, rec.Code, rec.Body)
		}
		if cookie(rec, SessionCookieName) != nil {
			t.Errorf("%s: a session cookie was set", name)
		}
	}
	if rec := e.doJSON("POST", "/auth/password", []*http.Cookie{c}, map[string]string{CSRFHeader: token}, "not an object"); rec.Code != http.StatusBadRequest {
		t.Errorf("a malformed body = %d, want 400", rec.Code)
	}

	rec := e.doJSON("POST", "/auth/password", []*http.Cookie{c}, map[string]string{CSRFHeader: token}, creds)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /auth/password = %d %s, want 204", rec.Code, rec.Body)
	}
	sc := cookie(rec, SessionCookieName)
	if sc == nil || sc.Path != "/" || !sc.HttpOnly || !sc.Secure || sc.SameSite != http.SameSiteLaxMode ||
		sc.MaxAge != int(MaxSessionAge/time.Second) {
		t.Fatalf("session cookie = %+v", sc)
	}
	code, m := e.me(sc)
	if code != 200 || m.Kind != "password" || m.Username != "ops" || !m.Admin || m.Role != "admin" || m.SignIn != "password" || m.Waiting || m.MustChangePassword ||
		m.CSRFToken == "" {
		t.Errorf("/api/me = %d %+v", code, m)
	}
	se, found := e.storedSession(sc)
	acc, _, _ := e.st.PasswordAccount(ctx, "ops")
	if !found || se.AccountID != acc.ID || se.TokenSealed != nil || se.Instance != "" {
		t.Errorf("stored session = %+v, %v; want ops's, with no token", se, found)
	}
	if acc.LastSignInAt == nil {
		t.Error("the sign-in was not recorded on the account")
	}
	if got := e.audits(); len(got) != 1 || got[0] != "ops (password) sign_in" {
		t.Errorf("audit = %q, want [ops (password) sign_in]", got)
	}
	// An SSO user's /api/me says so.
	if code, m := e.me(e.aliceSession()); code != 200 || m.Kind != "sso" || m.MustChangePassword {
		t.Errorf("SSO /api/me = %d %+v", code, m)
	}

	// Signing in again ends the session the browser came with.
	c2, token2 := e.loginCSRF()
	rec = e.doJSON("POST", "/auth/password", []*http.Cookie{c2, sc}, map[string]string{CSRFHeader: token2}, creds)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second sign-in = %d", rec.Code)
	}
	if _, found := e.storedSession(sc); found {
		t.Error("the session the browser came with is still there")
	}
	for _, r := range e.responses {
		if strings.Contains(r.Body.String(), "ops-password-123") {
			t.Errorf("a response holds the password: %s", r.Body)
		}
	}
	if strings.Contains(e.logs.String(), "ops-password-123") {
		t.Error("the log holds the password")
	}
}

func TestPasswordGuessing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	attempts := 0
	try := func(username, pw, ip string) *httptest.ResponseRecorder {
		t.Helper()
		attempts++
		return e.passwordSignIn(username, pw, ip)
	}
	for i := range 5 {
		if rec := try("ops", "wrong-password-"+string(rune('a'+i)), ""); rec.Code != 401 || body(rec) != wrongCredentialsBody {
			t.Fatalf("wrong password %d = %d %s", i+1, rec.Code, rec.Body)
		}
	}
	if rec := try("ops", "ops-password-123", ""); rec.Code != 401 || body(rec) != wrongCredentialsBody {
		t.Errorf("the right password while locked = %d %s, want 401 %s", rec.Code, rec.Body, wrongCredentialsBody)
	}
	if rec := try("OPS", "ops-password-123", ""); rec.Code != 401 || body(rec) != wrongCredentialsBody {
		t.Errorf("the right password, other case, while locked = %d %s", rec.Code, rec.Body)
	}
	if rec := try("nobody", "whatever-password", ""); rec.Code != 401 || body(rec) != wrongCredentialsBody {
		t.Errorf("an unknown username = %d %s, want 401 %s", rec.Code, rec.Body, wrongCredentialsBody)
	}
	var accounts int
	if err := e.db.QueryRow(ctx, `SELECT count(*) FROM accounts`).Scan(&accounts); err != nil || accounts != 1 {
		t.Errorf("accounts = %d, %v; want only ops", accounts, err)
	}
	got := e.audits()
	want := []string{"ops (password) sign_in_failed", "ops (password) sign_in_failed", "ops (password) sign_in_failed", "ops (password) sign_in_failed",
		"ops (password) sign_in_failed", "ops (password) locked", "ops (password) sign_in_failed", "ops (password) sign_in_failed"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("audit = %q, want %q", got, want)
	}
	if strings.Contains(e.logs.String(), "nobody") {
		t.Error("the log names the unknown username")
	}

	// 20 attempts per IP in 5 minutes: the 21st is refused.
	for attempts < 20 {
		if rec := try("nobody", "whatever-password", ""); rec.Code != 401 {
			t.Fatalf("attempt %d = %d %s, want 401", attempts, rec.Code, rec.Body)
		}
	}
	if rec := try("ops", "ops-password-123", ""); rec.Code != http.StatusTooManyRequests || body(rec) != tooManyAttemptsBody {
		t.Errorf("attempt 21 = %d %s, want 429 %s", rec.Code, rec.Body, tooManyAttemptsBody)
	}
	// The limit is per IP: the last X-Forwarded-For entry is the client.
	if rec := try("nobody", "whatever-password", "192.0.2.1, 198.51.100.7"); rec.Code != 401 {
		t.Errorf("another IP = %d %s, want 401", rec.Code, rec.Body)
	}
	if rec := try("nobody", "whatever-password", "198.51.100.7, 192.0.2.1"); rec.Code != 429 {
		t.Errorf("the limited IP behind a proxy = %d, want 429", rec.Code)
	}

	// The lock is on the pod's clock, the attempts are on the one of Postgres.
	e.clock.advance(15 * time.Minute)
	if _, err := e.db.Exec(ctx, `UPDATE login_attempts SET at = at - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	c := e.signInPassword("ops", "ops-password-123")
	if code, m := e.me(c); code != 200 || m.Username != "ops" {
		t.Errorf("/api/me after the lock = %d %+v", code, m)
	}
	if acc, _, _ := e.st.PasswordAccount(ctx, "ops"); acc.FailedAttempts != 0 || acc.LockedUntil != nil {
		t.Errorf("after a good sign-in the account = %+v, want no failures or lock", acc)
	}
}

func TestClientIP(t *testing.T) {
	for _, tc := range []struct{ remote, xff, want string }{
		{"192.0.2.1:1234", "", "192.0.2.1"},
		{"[2001:db8::1]:443", "", "2001:db8::1"},
		{"192.0.2.1:1234", "198.51.100.7", "198.51.100.7"},
		{"192.0.2.1:1234", "203.0.113.5, 198.51.100.7 ", "198.51.100.7"},
		{"192.0.2.1", "", "192.0.2.1"},
	} {
		r := httptest.NewRequest("POST", "/auth/password", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := clientIP(r); got != tc.want {
			t.Errorf("clientIP(%q, XFF %q) = %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}

func TestLimitKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":           "203.0.113.7",
		"::ffff:203.0.113.7":    "203.0.113.7",
		"2001:DB8::1":           "2001:db8::1",
		"2001:db8:0:0:0:0:0:1":  "2001:db8::1",
		"fe80::1%eth0":          "fe80::1",
		"::ffff:203.0.113.7%x1": "203.0.113.7",
		// A zone can be any text: it must not give a new key, or be stored.
		"2001:db8::1%" + strings.Repeat("z", 10000): "2001:db8::1",
	} {
		if got := limitKey(in); got != want {
			t.Errorf("limitKey(%.40q) = %.80q, want %q", in, got, want)
		}
	}
	hashed := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	seen := map[string]bool{}
	for _, in := range []string{"unknown", "", "203.0.113.7:443", "\x00\xff", strings.Repeat("a", 10000)} {
		got := limitKey(in)
		if !hashed.MatchString(got) {
			t.Errorf("limitKey(%.40q) = %.80q, want sha256: and 64 hex digits", in, got)
		}
		if got != limitKey(in) || seen[got] {
			t.Errorf("limitKey(%.40q) = %q, want the same key each time and another one for other text", in, got)
		}
		seen[got] = true
	}
}

// attemptRequests are the two requests that count as a password attempt, from
// the client in X-Forwarded-For, with the answer each gives when the limit can't
// be read.
func attemptRequests(client string) map[string]struct {
	serve   func(a *Auth) http.HandlerFunc
	req     *http.Request
	failure string
} {
	signIn := httptest.NewRequest("POST", "/auth/password", strings.NewReader(`{"username":"ops","password":"ops-password-123"}`))
	signIn.AddCookie(&http.Cookie{Name: loginCSRFCookieName, Value: "token"})
	signIn.Header.Set(CSRFHeader, "token")
	change := httptest.NewRequest("POST", "/auth/password/change", strings.NewReader(`{"current":"ops-password-123","new":"new-password-456"}`))
	change = change.WithContext(context.WithValue(change.Context(), sessionKey{}, Session{AccountID: 1, Kind: store.AccountPassword}))
	signIn.Header.Set("X-Forwarded-For", client)
	change.Header.Set("X-Forwarded-For", client)
	return map[string]struct {
		serve   func(a *Auth) http.HandlerFunc
		req     *http.Request
		failure string
	}{
		"sign-in": {func(a *Auth) http.HandlerFunc { return a.passwordSignIn }, signIn, `{"error":"sign-in failed, please try again"}`},
		"change":  {func(a *Auth) http.HandlerFunc { return a.changePassword }, change, `{"error":"could not change the password"}`},
	}
}

// authWithoutStore is an Auth as New makes it, with no store: what goes on after
// the limit panics. Checking a password fails the test.
func authWithoutStore(t *testing.T, logs *lockedBuffer) *Auth {
	t.Helper()
	a, err := newAuth(Options{SecretKey: testKey(t), Now: time.Now, Log: slog.New(slog.NewTextHandler(logs, nil))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.verify = func(string, string) bool { t.Error("the password was checked"); return true }
	return a
}

// A limit that can't be read, or that is reached, ends the request before
// anything else is done: this Auth has no store, so any later step panics.
func TestSignInRefusesWhenTheLimitCantBeRead(t *testing.T) {
	client := strings.Repeat("not-an-address", 100)
	for _, limit := range []struct {
		name string
		err  error
	}{{"can't be read", errors.New("database down")}, {"is reached", nil}} {
		for name, tc := range attemptRequests(client) {
			t.Run(name+", the limit "+limit.name, func(t *testing.T) {
				logs := &lockedBuffer{}
				asked := 0
				a := authWithoutStore(t, logs)
				a.attempt = func(_ context.Context, key string, n int, window time.Duration) (bool, error) {
					asked++
					if key != limitKey(client) || n != 20 || window != 5*time.Minute {
						t.Errorf("attempt(%.80q, %d, %v), want the key of the client, 20 and 5m", key, n, window)
					}
					return false, limit.err
				}
				rec := httptest.NewRecorder()
				tc.serve(a)(rec, tc.req)
				code, want := http.StatusTooManyRequests, tooManyAttemptsBody
				if limit.err != nil {
					code, want = http.StatusInternalServerError, tc.failure
				}
				if rec.Code != code || body(rec) != want {
					t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body, code, want)
				}
				if asked != 1 {
					t.Errorf("the limit was asked %d times, want 1", asked)
				}
				if got := strings.Contains(logs.String(), "database down"); got != (limit.err != nil) {
					t.Errorf("the log names the failure: %v; logs: %s", got, logs)
				}
				if strings.Contains(logs.String(), "not-an-address") || strings.Contains(logs.String(), limitKey(client)) {
					t.Errorf("the log holds the client: %s", logs)
				}
			})
		}
	}
}

// However many sign-ins and changes come at once, 2 of them at most use the
// database to count, so they never take the whole pool. The others get a 503.
func TestAttemptSlots(t *testing.T) {
	logs := &lockedBuffer{}
	a := authWithoutStore(t, logs)
	a.slotWait = 50 * time.Millisecond
	var inside, most atomic.Int32
	entered, release := make(chan struct{}, 20), make(chan struct{})
	a.attempt = func(context.Context, string, int, time.Duration) (bool, error) {
		n := inside.Add(1)
		defer inside.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		entered <- struct{}{}
		<-release
		return false, nil
	}
	answers := make(chan *httptest.ResponseRecorder, 20)
	for range 10 {
		for _, tc := range attemptRequests("203.0.113.7") {
			go func() {
				rec := httptest.NewRecorder()
				tc.serve(a)(rec, tc.req)
				answers <- rec
			}()
		}
	}
	answer := func(code int) {
		t.Helper()
		select {
		case rec := <-answers:
			if rec.Code != code || body(rec) != tooManyAttemptsBody {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body, code, tooManyAttemptsBody)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no answer; want %d", code)
		}
	}
	for range 18 {
		answer(http.StatusServiceUnavailable)
	}
	close(release)
	for range 2 {
		answer(http.StatusTooManyRequests)
	}
	if len(entered) != 2 || most.Load() != 2 {
		t.Errorf("%d attempts were counted, %d at once; want 2 and 2", len(entered), most.Load())
	}
	if logs.String() != "" {
		t.Errorf("the refusals were logged: %s", logs)
	}

	// The slots are free again, also right after an attempt that is allowed:
	// the password check must not hold one.
	a.attempt = func(context.Context, string, int, time.Duration) (bool, error) { return true, nil }
	for name, tc := range attemptRequests("203.0.113.7") {
		rec := httptest.NewRecorder()
		if !a.allowAttempt(rec, tc.req, name, "failed") || rec.Body.Len() != 0 {
			t.Errorf("%s after the release = %d %s, want it allowed", name, rec.Code, rec.Body)
		}
		if n := len(a.attemptSlots); n != 0 {
			t.Errorf("%s holds %d slots after the count", name, n)
		}
	}
}

// A count that panics gives its slot back. The HTTP server goes on after a panic,
// and with every slot gone no password sign-in would work until a restart.
func TestAttemptSlotOutlivesAPanic(t *testing.T) {
	a := authWithoutStore(t, &lockedBuffer{})
	a.attempt = func(context.Context, string, int, time.Duration) (bool, error) { panic("the store is broken") }
	for name, tc := range attemptRequests("203.0.113.7") {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: the panic did not reach the HTTP server", name)
				}
			}()
			a.allowAttempt(httptest.NewRecorder(), tc.req, name, "failed")
		}()
		if n := len(a.attemptSlots); n != 0 {
			t.Errorf("%s holds %d slots after the panic", name, n)
		}
	}
}

// The slot is free before the answer is written: a client that reads slowly must
// not hold one.
func TestAttemptSlotIsFreeBeforeTheAnswer(t *testing.T) {
	for name, count := range map[string]func() (bool, error){
		"refused": func() (bool, error) { return false, nil },
		"failed":  func() (bool, error) { return false, errors.New("database down") },
	} {
		a := authWithoutStore(t, &lockedBuffer{})
		a.attempt = func(context.Context, string, int, time.Duration) (bool, error) { return count() }
		for request, tc := range attemptRequests("203.0.113.7") {
			held := -1
			a.allowAttempt(writeHook{httptest.NewRecorder(), func() { held = len(a.attemptSlots) }}, tc.req, request, "failed")
			if held != 0 {
				t.Errorf("%s, %s: %d slots held at the answer, want 0 (-1 is no answer)", request, name, held)
			}
		}
	}
}

// writeHook calls before each time that a part of the answer is written.
type writeHook struct {
	http.ResponseWriter
	before func()
}

func (w writeHook) WriteHeader(code int) { w.before(); w.ResponseWriter.WriteHeader(code) }

// A client that goes away does not cancel the count: pgx would close the
// connection. So the count has a time limit of its own.
func TestAttemptContext(t *testing.T) {
	for name, tc := range attemptRequests("203.0.113.7") {
		t.Run(name, func(t *testing.T) {
			a := authWithoutStore(t, &lockedBuffer{})
			reqCtx, cancel := context.WithCancel(tc.req.Context())
			defer cancel()
			asked := false
			a.attempt = func(ctx context.Context, _ string, _ int, _ time.Duration) (bool, error) {
				asked = true
				cancel()
				if err := ctx.Err(); err != nil {
					t.Errorf("the count ended with the request: %v", err)
				}
				if until, ok := ctx.Deadline(); !ok || time.Until(until) > 5*time.Second {
					t.Errorf("the deadline = %v, %v; want one within 5 s", until, ok)
				}
				return false, nil
			}
			tc.serve(a)(httptest.NewRecorder(), tc.req.WithContext(reqCtx))
			if !asked {
				t.Error("the attempt was not counted")
			}
		})
	}
}

// With the real store: a sign-in and a change while only the attempts can't be read.
func TestSignInRefusesWithoutTheAttempts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	verifies := 0
	e.d.Auth.verify = func(string, string) bool { verifies++; return true }
	rename := func(from, to string) {
		t.Helper()
		if _, err := e.db.Exec(ctx, `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("login_attempts", "login_attempts_gone")
	t.Cleanup(func() { rename("login_attempts_gone", "login_attempts") })

	rec := e.passwordSignIn("ops", "ops-password-123", "")
	if rec.Code != http.StatusInternalServerError || body(rec) != `{"error":"sign-in failed, please try again"}` || cookie(rec, SessionCookieName) != nil {
		t.Errorf("sign-in = %d %s, want 500 and no session", rec.Code, rec.Body)
	}
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != http.StatusInternalServerError ||
		body(rec) != `{"error":"could not change the password"}` {
		t.Errorf("change = %d %s, want 500", rec.Code, rec.Body)
	}
	if verifies != 0 {
		t.Errorf("the password was checked %d times", verifies)
	}
}

// flushHook is a recorder that calls onFlush when the handler flushes.
type flushHook struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (f *flushHook) Flush() {
	f.onFlush()
	f.ResponseRecorder.Flush()
}

// A wrong password is answered, and the answer flushed, before the failure
// is recorded (the database writes), so a known username takes no longer to
// answer than an unknown one. The failure is recorded all the same.
func TestWrongPasswordAnsweredBeforeRecorded(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	acc := e.addPasswordAccount("ops", "ops-password-123", false)
	failures := func() int {
		a, _, _ := e.st.Account(ctx, acc.ID)
		return a.FailedAttempts
	}
	c, token := e.loginCSRF()
	data, _ := json.Marshal(map[string]string{"username": "ops", "password": "not-the-password"})
	req := httptest.NewRequest("POST", "/auth/password", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(CSRFHeader, token)
	req.AddCookie(c)

	atFlush, flushed := -1, false
	rec := &flushHook{ResponseRecorder: httptest.NewRecorder()}
	rec.onFlush = func() { atFlush, flushed = failures(), true }
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || body(rec.ResponseRecorder) != wrongCredentialsBody {
		t.Fatalf("wrong password = %d %s", rec.Code, rec.Body)
	}
	if !flushed || atFlush != 0 {
		t.Errorf("flushed = %v with %d failures recorded at that point; want flushed before any was recorded", flushed, atFlush)
	}
	if n := failures(); n != 1 {
		t.Errorf("failures after the request = %d; want 1", n)
	}
	if got := e.audits(); len(got) != 1 || got[0] != "ops (password) sign_in_failed" {
		t.Errorf("audit = %q; want the failure", got)
	}
}

// meCSRF returns the session's CSRF token.
func (e *env) meCSRF(c *http.Cookie) string {
	e.t.Helper()
	code, m := e.me(c)
	if code != 200 {
		e.t.Fatalf("/api/me = %d", code)
	}
	return m.CSRFToken
}

func (e *env) changePassword(c *http.Cookie, current, next string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.doJSON("POST", "/auth/password/change", []*http.Cookie{c}, map[string]string{CSRFHeader: e.meCSRF(c)},
		map[string]string{"current": current, "new": next})
}

func TestMustChangePassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("admin", "first-password-123", true)
	a := e.signInPassword("admin", "first-password-123")
	b := e.signInPassword("admin", "first-password-123")

	rec := e.do("GET", "/api/overview", []*http.Cookie{a}, nil)
	if rec.Code != http.StatusForbidden ||
		body(rec) != `{"code":"password_change_required","error":"change your password first"}` {
		t.Errorf("GET /api/overview before the change = %d %s", rec.Code, rec.Body)
	}
	if code, m := e.me(a); code != 200 || !m.MustChangePassword {
		t.Errorf("/api/me = %d %+v, want mustChangePassword", code, m)
	}

	if rec := e.changePassword(a, "first-password-123", "second-password-456"); rec.Code != http.StatusNoContent {
		t.Fatalf("POST /auth/password/change = %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/api/overview", []*http.Cookie{a}, nil); rec.Code != 200 {
		t.Errorf("GET /api/overview after the change = %d %s, want 200", rec.Code, rec.Body)
	}
	if code, m := e.me(a); code != 200 || m.MustChangePassword {
		t.Errorf("/api/me after the change = %d %+v", code, m)
	}
	if code, _ := e.me(b); code != http.StatusUnauthorized {
		t.Errorf("the account's other session = %d, want 401", code)
	}
	if rec := e.passwordSignIn("admin", "first-password-123", ""); rec.Code != 401 {
		t.Errorf("the old password = %d, want 401", rec.Code)
	}
	e.signInPassword("admin", "second-password-456")
	got := e.audits()
	if len(got) != 5 || got[2] != "admin (password) password_changed" {
		t.Errorf("audit = %q, want sign-ins, password_changed, a failure and a sign-in", got)
	}
	// Logging out works while a change is due.
	e.addPasswordAccount("ops", "first-password-123", true)
	c := e.signInPassword("ops", "first-password-123")
	if rec := e.do("POST", "/auth/logout", []*http.Cookie{c}, map[string]string{CSRFHeader: e.meCSRF(c)}); rec.Code != http.StatusNoContent {
		t.Errorf("POST /auth/logout = %d %s", rec.Code, rec.Body)
	}
}

func TestChangePasswordRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")

	if rec := e.changePassword(c, "ops-password-123", "elevenchars"); rec.Code != http.StatusBadRequest {
		t.Errorf("an 11-character password = %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := e.changePassword(c, "ops-password-123", "ops-password-123"); rec.Code != http.StatusBadRequest {
		t.Errorf("the same password = %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := e.changePassword(c, "not-the-password", "new-password-456"); rec.Code != http.StatusUnauthorized ||
		body(rec) != `{"error":"wrong password"}` {
		t.Errorf("a wrong current password = %d %s, want 401", rec.Code, rec.Body)
	}
	if rec := e.doJSON("POST", "/auth/password/change", []*http.Cookie{c}, nil,
		map[string]string{"current": "ops-password-123", "new": "new-password-456"}); rec.Code != http.StatusForbidden ||
		!strings.Contains(body(rec), `"code":"csrf"`) {
		t.Errorf("a change without the CSRF token = %d %s, want 403 csrf", rec.Code, rec.Body)
	}
	// 12 characters, counted as characters, not bytes.
	if rec := e.changePassword(c, "ops-password-123", "ééééééééééé"); rec.Code != http.StatusBadRequest {
		t.Errorf("11 two-byte characters = %d, want 400", rec.Code)
	}
	if rec := e.changePassword(c, "ops-password-123", "éééééééééééé"); rec.Code != http.StatusNoContent {
		t.Errorf("12 two-byte characters = %d %s, want 204", rec.Code, rec.Body)
	}
	// An SSO account has no password to change.
	e.aliceOn("main", store.RoleViewer)
	pc := e.aliceSession()
	rec := e.changePassword(pc, "x", "new-password-456")
	if rec.Code != http.StatusForbidden || !strings.Contains(body(rec), "only password accounts") {
		t.Errorf("an SSO account's change = %d %s, want 403 about password accounts", rec.Code, rec.Body)
	}
}

func TestDeletedAccountEndsSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("admin", "admin-password-123", false)
	ops := e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	if code, _ := e.me(c); code != 200 {
		t.Fatalf("/api/me = %d", code)
	}
	if _, err := e.st.DeleteAccount(ctx, ops.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.me(c); code != http.StatusUnauthorized {
		t.Errorf("/api/me after the account was deleted = %d, want 401", code)
	}

	pc := e.aliceSession()
	se, _ := e.storedSession(pc)
	if _, err := e.st.DeleteAccount(ctx, se.AccountID); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.me(pc); code != http.StatusUnauthorized {
		t.Errorf("an SSO session after its account was deleted = %d, want 401", code)
	}
}

func TestResetPassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	for range 5 {
		e.passwordSignIn("ops", "wrong-password-123", "")
	}
	pw, err := ResetPassword(ctx, e.st, "OPS", e.clock.now())
	if err != nil || len(pw) < 24 {
		t.Fatalf("ResetPassword = %q, %v", pw, err)
	}
	if code, _ := e.me(c); code != http.StatusUnauthorized {
		t.Errorf("a session from before the reset = %d, want 401", code)
	}
	c = e.signInPassword("ops", pw) // the lock is gone
	if code, m := e.me(c); code != 200 || !m.MustChangePassword {
		t.Errorf("/api/me after the reset = %d %+v, want mustChangePassword", code, m)
	}
	if got := e.audits(); !strings.Contains(strings.Join(got, ","), "cli password_reset") {
		t.Errorf("audit = %q, want a cli password_reset", got)
	}

	e.alice() // an SSO account has no password to reset
	for _, name := range []string{aliceEmail, "nobody"} {
		if _, err := ResetPassword(ctx, e.st, name, e.clock.now()); !errors.Is(err, ErrNotPasswordAccount) {
			t.Errorf("ResetPassword(%s) = %v, want ErrNotPasswordAccount", name, err)
		}
	}
}

func TestBootstrapShortEnvPassword(t *testing.T) {
	e := newEnv(t, nil)
	e.cfg.Dashboard.AdminPasswordEnv = "PERGENT_TEST_ADMIN_PASSWORD"
	t.Setenv("PERGENT_TEST_ADMIN_PASSWORD", "elevenchars")
	err := Bootstrap(ctx, e.st, e.cfg, e.clock.now(), slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "PERGENT_TEST_ADMIN_PASSWORD") || !strings.Contains(err.Error(), "12") ||
		strings.Contains(err.Error(), "elevenchars") {
		t.Errorf("Bootstrap = %v, want an error naming the variable and the minimum, not the value", err)
	}
	if n, _ := e.st.CountPasswordAccounts(ctx); n != 0 {
		t.Errorf("password accounts = %d, want none", n)
	}
}

// A lock set by failures that land between reading the account and
// recording the sign-in still refuses the right password, and stays.
func TestSignInRaceWithLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	acc := e.addPasswordAccount("ops", "ops-password-123", false)
	e.d.Auth.afterVerify = func() {
		e.d.Auth.afterVerify = nil
		for range 5 {
			if _, err := e.st.RecordFailedSignIn(ctx, acc.ID, e.clock.now(), 5, 15*time.Minute); err != nil {
				t.Error(err)
			}
		}
	}
	rec := e.passwordSignIn("ops", "ops-password-123", "")
	if rec.Code != http.StatusUnauthorized || body(rec) != wrongCredentialsBody || cookie(rec, SessionCookieName) != nil {
		t.Fatalf("the right password, locked meanwhile = %d %s, want 401 and no session", rec.Code, rec.Body)
	}
	got, _, _ := e.st.Account(ctx, acc.ID)
	if got.LockedUntil == nil || !got.LockedUntil.After(e.clock.now()) || got.LastSignInAt != nil {
		t.Errorf("account = %+v, want it still locked and no sign-in", got)
	}
	if a := e.audits(); len(a) != 1 || a[0] != "ops (password) sign_in_failed" {
		t.Errorf("audit = %q, want one sign_in_failed", a)
	}
}

// With every argon2id slot taken, a sign-in answers 503 without checking
// the password, and works again once a slot is free.
func TestHashSlotsFull(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	verifies := 0
	e.d.Auth.verify = func(hash, pw string) bool { verifies++; return password.Verify(hash, pw) }
	e.d.Auth.slotWait = 20 * time.Millisecond
	for range cap(e.d.Auth.slots) {
		e.d.Auth.slots <- struct{}{}
	}
	if rec := e.passwordSignIn("ops", "ops-password-123", ""); rec.Code != http.StatusServiceUnavailable || body(rec) != tooManyAttemptsBody {
		t.Errorf("sign-in with the slots taken = %d %s, want 503 %s", rec.Code, rec.Body, tooManyAttemptsBody)
	}
	if rec := e.passwordSignIn("nobody", "whatever-password", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("an unknown username with the slots taken = %d, want 503", rec.Code)
	}
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a change with the slots taken = %d, want 503", rec.Code)
	}
	if verifies != 0 {
		t.Errorf("Verify ran %d times with no slot free", verifies)
	}
	if a := e.audits(); len(a) != 1 {
		t.Errorf("audit = %q, want only the first sign-in", a)
	}
	<-e.d.Auth.slots
	e.signInPassword("ops", "ops-password-123")
	if verifies != 1 {
		t.Errorf("Verify ran %d times, want 1", verifies)
	}
}

// While the account is locked, a change with the right current password
// is refused without hashing the new one: it costs no more than a wrong
// one.
func TestChangePasswordLockedHashesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	acc := e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	hashes := 0
	e.d.Auth.hash = func(pw string) (string, error) { hashes++; return password.Hash(pw) }
	for range 5 {
		if _, err := e.st.RecordFailedSignIn(ctx, acc.ID, e.clock.now(), 5, 15*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the right current password while locked = %d %s, want 401", rec.Code, rec.Body)
	}
	if hashes != 0 {
		t.Errorf("the new password was hashed %d times while locked", hashes)
	}
	e.clock.advance(15 * time.Minute)
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != http.StatusNoContent {
		t.Fatalf("the change after the lock = %d %s, want 204", rec.Code, rec.Body)
	}
	if hashes != 1 {
		t.Errorf("the new password was hashed %d times, want 1", hashes)
	}
}

// Wrong passwords that land at once past the limit record the lock once.
func TestConcurrentFailuresAuditLockOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addPasswordAccount("ops", "ops-password-123", false)
	for i := range 4 {
		if rec := e.passwordSignIn("ops", "wrong-password-"+string(rune('a'+i)), ""); rec.Code != 401 {
			t.Fatalf("wrong password %d = %d", i+1, rec.Code)
		}
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.passwordSignIn("ops", "wrong-password-x"+string(rune('a'+i)), "")
		}()
	}
	wg.Wait()
	locks := 0
	for _, a := range e.audits() {
		if a == "ops (password) locked" {
			locks++
		}
	}
	if locks != 1 {
		t.Errorf("the lock was audited %d times, want 1: %q", locks, e.audits())
	}
	if n := strings.Count(e.logs.String(), "account locked after"); n != 1 {
		t.Errorf("the lock was logged %d times, want 1", n)
	}
}

// A wrong current password at a change counts towards the lock; while
// locked, even the right one is refused.
func TestChangePasswordCountsTowardsLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	acc := e.addPasswordAccount("ops", "ops-password-123", false)
	c := e.signInPassword("ops", "ops-password-123")
	for i := range 5 {
		if rec := e.changePassword(c, "not-the-password", "new-password-456"); rec.Code != 401 || body(rec) != `{"error":"wrong password"}` {
			t.Fatalf("wrong current password %d = %d %s", i+1, rec.Code, rec.Body)
		}
	}
	if got, _, _ := e.st.Account(ctx, acc.ID); got.LockedUntil == nil {
		t.Fatalf("after 5 wrong current passwords = %+v, want locked", got)
	}
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != 401 || body(rec) != `{"error":"wrong password"}` {
		t.Errorf("the right current password while locked = %d %s, want 401", rec.Code, rec.Body)
	}
	if got, _, _ := e.st.Account(ctx, acc.ID); !password.Verify(got.PasswordHash, "ops-password-123") {
		t.Error("the password changed while locked")
	}
	if a := e.audits(); !strings.Contains(strings.Join(a, ","), "ops (password) locked") {
		t.Errorf("audit = %q, want the lock", a)
	}
	e.clock.advance(15 * time.Minute)
	if rec := e.changePassword(c, "ops-password-123", "new-password-456"); rec.Code != http.StatusNoContent {
		t.Errorf("the change after the lock = %d %s, want 204", rec.Code, rec.Body)
	}
}
