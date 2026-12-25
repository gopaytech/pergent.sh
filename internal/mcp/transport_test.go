package mcp

import (
	"context"
	"testing"
	"time"
)

func TestAddressRules(t *testing.T) {
	t.Parallel()
	const linkLocal = "link-local and cloud metadata addresses are refused"
	const public = "http:// works only for internal addresses"
	// Both transports use the check. The rule refuses these addresses before a
	// connection starts, so nothing goes over the network: fe80::1 with no zone
	// can't be sent anywhere, and 192.0.2.1 is for documents only.
	client := NewClient("1.2.3")
	for url, want := range map[string]string{
		"http://[fe80::1]/mcp":  linkLocal,
		"https://[fe80::1]/mcp": linkLocal,
		"http://192.0.2.1/mcp":  public,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		_, err := client.Open(ctx, Endpoint{URL: url})
		cancel()
		if err == nil || err.Error() != want {
			t.Errorf("Open(%s): %v, want %q", url, err, want)
		}
	}
	for _, url := range []string{"ftp://a.example/mcp", "a.example/mcp", "http://", "http://a b"} {
		if _, err := client.Open(t.Context(), Endpoint{URL: url}); err == nil || err.Error() != "cannot reach the server: the URL is not an http or https address" {
			t.Errorf("Open(%s): %v", url, err)
		}
	}
}

func TestNoProxy(t *testing.T) {
	t.Parallel()
	c := NewClient("1.2.3")
	if c.http == c.https {
		t.Error("http and https share a transport")
	}
	// Go reads the proxy environment once per process, so only the field can
	// show that no proxy is used.
	if c.http.Proxy != nil || c.https.Proxy != nil {
		t.Error("a transport has a proxy")
	}
}
