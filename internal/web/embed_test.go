package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(`<!doctype html><div id="root"></div>`)},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"assets/index-abc.css": {Data: []byte("body{}")},
		"favicon.svg":          {Data: []byte("<svg/>")},
		".keep":                {},
	}
}

func get(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// Unknown paths get index.html (the router in the browser takes over); paths
// owned by the server's other routes do not.
func TestSPAFallback(t *testing.T) {
	h := newHandler(testFS())
	for _, p := range []string{"/", "/repos", "/repos/acme/widgets/reviews/12", "/index.html"} {
		rec := get(h, http.MethodGet, p)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s = %d %q, want index.html", p, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET %s content type = %q", p, ct)
		}
	}
	for _, p := range []string{"/api/", "/api/me", "/auth/login", "/auth/callback", "/webhooks/gitlab/main", "/runs/1/result", "/healthz", "/healthz/x", "/readyz", "/readyz/x"} {
		if rec := get(h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
	// A root-level path that names a file (has an extension) but isn't one is a
	// 404, not the HTML shell. Deeper paths are client routes: repository names
	// have dots (widgets.io), so they reload to the shell.
	for _, p := range []string{"/repositories/main/acme/widgets.io", "/reviews/main/org/org.github.io/12", "/repos/acme/logo.png"} {
		rec := get(h, http.MethodGet, p)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("GET %s = %d, want the shell", p, rec.Code)
		}
	}
	for _, p := range []string{"/favicon.ico", "/robots.txt", "/missing.txt", "/.keep", "/assets/gone-123.js", "/assets/sub/gone.js"} {
		if rec := get(h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
	// A missing hashed asset is a 404, not the HTML shell.
	if rec := get(h, http.MethodGet, "/assets/gone-123.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d, want 404", rec.Code)
	}
	// Real files are served as themselves.
	if rec := get(h, http.MethodGet, "/favicon.svg"); rec.Body.String() != "<svg/>" {
		t.Errorf("favicon = %q", rec.Body.String())
	}
	// Only reads.
	if rec := get(h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d, want 405", rec.Code)
	}
	if rec := get(h, http.MethodHead, "/repos"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD /repos = %d with %d body bytes", rec.Code, rec.Body.Len())
	}
}

func TestAssetCacheHeaders(t *testing.T) {
	h := newHandler(testFS())
	const immutable = "public, max-age=31536000, immutable"
	for _, p := range []string{"/assets/index-abc.js", "/assets/index-abc.css"} {
		if got := get(h, http.MethodGet, p).Header().Get("Cache-Control"); got != immutable {
			t.Errorf("%s Cache-Control = %q, want %q", p, got, immutable)
		}
	}
	for _, p := range []string{"/", "/index.html", "/repos/x"} {
		if got := get(h, http.MethodGet, p).Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s Cache-Control = %q, want no-cache", p, got)
		}
	}
	if ct := get(h, http.MethodGet, "/assets/index-abc.js").Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("js content type = %q", ct)
	}
}

// A page response that carries a session cookie (the JWT sign-in sets one in
// front of this handler) keeps the Cache-Control the wrapper gave it.
func TestPageKeepsAWrappersCacheControl(t *testing.T) {
	h := newHandler(testFS())
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		h.ServeHTTP(w, r)
	})
	if got := get(wrapped, http.MethodGet, "/repos").Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := newHandler(testFS())
	want := map[string]string{
		"Content-Security-Policy": "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
	}
	for _, p := range []string{"/", "/assets/index-abc.js", "/favicon.svg", "/repos/x"} {
		rec := get(h, http.MethodGet, p)
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("GET %s %s = %q, want %q", p, k, got, v)
			}
		}
	}
}

// index.html gets a new style nonce on every response, in its meta tag and in
// its CSP's style-src; script-src never gets one, and other files keep the
// plain CSP.
func TestPageStyleNonce(t *testing.T) {
	fsys := testFS()
	fsys["index.html"] = &fstest.MapFile{Data: []byte(`<meta name="csp-nonce" nonce="__CSP_NONCE__"><div id="root"></div>`)}
	h := newHandler(fsys)
	re := regexp.MustCompile(`nonce="([A-Za-z0-9+/=]{24})"`)
	seen := map[string]bool{}
	for _, p := range []string{"/", "/index.html", "/repos/x"} {
		rec := get(h, http.MethodGet, p)
		m := re.FindStringSubmatch(rec.Body.String())
		if m == nil {
			t.Fatalf("GET %s body %q has no nonce", p, rec.Body.String())
		}
		if seen[m[1]] {
			t.Errorf("GET %s reused nonce %s", p, m[1])
		}
		seen[m[1]] = true
		want := "default-src 'self'; img-src 'self' data:; style-src 'self' 'nonce-" + m[1] + "'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'"
		if got := rec.Header().Get("Content-Security-Policy"); got != want {
			t.Errorf("GET %s CSP = %q, want %q", p, got, want)
		}
	}
	if got := get(h, http.MethodGet, "/assets/index-abc.js").Header().Get("Content-Security-Policy"); got != csp {
		t.Errorf("asset CSP = %q, want the plain one", got)
	}
}

// The binary builds without Node: the committed fallback page is embedded.
func TestEmbeddedHandlerServesAPage(t *testing.T) {
	rec := get(Handler(), http.MethodGet, "/anything")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("embedded GET = %d %q", rec.Code, rec.Body.String())
	}
}

// Without a build (only .keep in dist/) every page is the "not built" notice,
// still with the security headers and never cached.
func TestFallbackWhenNotBuilt(t *testing.T) {
	h := newHandler(fstest.MapFS{".keep": {}})
	for _, p := range []string{"/", "/repos"} {
		rec := get(h, http.MethodGet, p)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dashboard is not built") {
			t.Errorf("GET %s = %d %q, want the fallback page", p, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q", p, got)
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("GET %s has no CSP", p)
		}
	}
	if rec := get(h, http.MethodGet, "/api/me"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/me = %d, want 404", rec.Code)
	}
	if rec := get(h, http.MethodGet, "/assets/x.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d, want 404", rec.Code)
	}
}
