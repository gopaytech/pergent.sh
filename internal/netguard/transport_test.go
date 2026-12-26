package netguard

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestCheckAddress(t *testing.T) {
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
			for _, publicHTTP := range []bool{false, true} {
				want := want
				if publicHTTP && want == public {
					want = ""
				}
				err := checkAddress(scheme, publicHTTP, c.address)
				if (err == nil) != (want == "") || (err != nil && err.Error() != want) {
					t.Errorf("%s %s, public HTTP %t: %v, want %q", scheme, c.address, publicHTTP, err, want)
				}
			}
		}
	}
}

func TestTransportNoProxy(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"http", "https"} {
		tr := Transport(scheme, false, time.Second, 1<<10)
		// Go reads the proxy environment once per process, so only the field can
		// show that no proxy is used.
		if tr.Proxy != nil {
			t.Errorf("%s: the transport has a proxy", scheme)
		}
		if tr == http.DefaultTransport || tr.MaxResponseHeaderBytes != 1<<10 {
			t.Errorf("%s: MaxResponseHeaderBytes = %d", scheme, tr.MaxResponseHeaderBytes)
		}
	}
}

// TestPublicHTTP dials over UDP: the address check is the same as for TCP, and
// a UDP dial sends nothing. 192.0.2.1 is for documents only.
func TestPublicHTTP(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scheme     string
		publicHTTP bool
		address    string
		want       error
	}{
		{"http", false, "192.0.2.1:80", ErrPublicHTTP},
		{"http", true, "192.0.2.1:80", nil},
		{"https", false, "192.0.2.1:443", nil},
		{"http", false, "169.254.169.254:80", ErrLinkLocal},
		{"http", true, "169.254.169.254:80", ErrLinkLocal},
		{"https", true, "169.254.169.254:443", ErrLinkLocal},
	} {
		conn, err := Transport(c.scheme, c.publicHTTP, time.Second, 1<<10).DialContext(t.Context(), "udp", c.address)
		if err == nil {
			conn.Close()
		}
		// A computer with no network has no route to the allowed address.
		refused := errors.Is(err, ErrPublicHTTP) || errors.Is(err, ErrLinkLocal)
		if refused != (c.want != nil) || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s %s, public HTTP %t: %v, want %v", c.scheme, c.address, c.publicHTTP, err, c.want)
		}
	}
}
