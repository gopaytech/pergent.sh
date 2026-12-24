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
	for _, c := range []struct{ address, http, https string }{
		{"169.254.169.254:80", linkLocal, linkLocal},
		{"[fe80::1]:443", linkLocal, linkLocal},
		{"[fe80::1%eth0]:443", linkLocal, linkLocal},
		{"[::ffff:169.254.1.1]:443", linkLocal, linkLocal},
		{"100.100.100.200:80", linkLocal, linkLocal},
		{"[::ffff:100.100.100.200]:80", linkLocal, linkLocal},
		{"[fd00:ec2::254]:80", linkLocal, linkLocal},
		{"[fd00:ec2::254%eth0]:80", linkLocal, linkLocal},
		{"[fd20:ce::254]:80", linkLocal, linkLocal},
		{"[fd00:c1::a9fe:a9fe]:80", linkLocal, linkLocal},
		// A NAT64 address is judged by the IPv4 address in it.
		{"[64:ff9b::a9fe:a9fe]:80", linkLocal, linkLocal},
		{"[64:ff9b::6464:64c8]:80", linkLocal, linkLocal},
		{"[64:ff9b::a9fe:a9fe%eth0]:80", linkLocal, linkLocal},
		{"[64:ff9b::5db8:d822]:80", public, ""},
		{"[64:ff9b::a00:5]:8080", "", ""},
		{"not an address", linkLocal, linkLocal},
		{"93.184.216.34:80", public, ""},
		{"[::ffff:93.184.216.34]:80", public, ""},
		{"10.0.0.5:8080", "", ""},
		{"127.0.0.1:1234", "", ""},
		{"[::1]:1234", "", ""},
	} {
		for scheme, want := range map[string]string{"http": c.http, "https": c.https} {
			err := checkAddress(scheme, c.address)
			if (err == nil) != (want == "") || (err != nil && err.Error() != want) {
				t.Errorf("%s %s: %v, want %q", scheme, c.address, err, want)
			}
		}
	}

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
