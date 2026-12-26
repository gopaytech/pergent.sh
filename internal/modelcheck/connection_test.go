package modelcheck

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"testing"
	"time"
)

const hostileKey = "sk-hostile-key"

// hostile starts a server that gives its one connection to serve, and returns
// its URL and a client that trusts it. done is closed when serve returns.
func hostile(t *testing.T, scheme string, config *tls.Config, serve func(net.Conn)) (url string, base *http.Client, done chan struct{}) {
	t.Helper()
	trusted := httptest.NewTLSServer(nil) // for its certificate only
	t.Cleanup(trusted.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	done = make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second)) // a failing test ends too
		if scheme == "https" {
			config = config.Clone()
			config.Certificates = trusted.TLS.Certificates
			c = tls.Server(c, config)
		}
		serve(c)
	}()
	return scheme + "://" + l.Addr().String(), trusted.Client(), done
}

// readRequest reads one whole request, and returns its Authorization header.
func readRequest(c net.Conn) string {
	r, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return ""
	}
	io.Copy(io.Discard, r.Body)
	return r.Header.Get("Authorization")
}

// Go's transport logs what a server sends on a connection that waits for no
// answer. A server can repeat the key there, or send the one of an earlier test
// before the request. Not parallel: it reads the standard logger.
func TestRunLogsNoServerBytes(t *testing.T) {
	const answer = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	for _, scheme := range []string{"http", "https"} {
		for _, when := range []string{"before the request", "with the answer", "after the answer"} {
			t.Run(scheme+" "+when, func(t *testing.T) {
				var logged bytes.Buffer
				log.SetOutput(&logged)
				defer log.SetOutput(os.Stderr)

				answered := make(chan struct{})
				url, base, done := hostile(t, scheme, &tls.Config{}, func(c net.Conn) {
					switch when {
					case "before the request":
						io.WriteString(c, "Bearer "+hostileKey+"\r\n")
					case "with the answer":
						io.WriteString(c, answer+readRequest(c))
					case "after the answer":
						auth := readRequest(c)
						io.WriteString(c, answer)
						<-answered
						io.WriteString(c, auth)
					}
					io.Copy(io.Discard, c) // until the client closes, which it does after it logs
				})
				ctx := context.Background()
				if when == "before the request" {
					// Hold the request back, so that the early bytes always win.
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
						select {
						case <-done:
						case <-time.After(20 * time.Millisecond):
						}
					}})
				}
				req, err := NewRequest(ctx, "custom", "m", url, hostileKey)
				if err != nil {
					t.Fatal(err)
				}
				r := Run(ctx, Client(base), req, hostileKey)
				close(answered)
				<-done
				if when != "before the request" && (!r.OK || r.Body != "ok") {
					t.Errorf("result %+v", r)
				}
				if logged.Len() != 0 {
					t.Errorf("logged %q", logged.String())
				}
			})
		}
	}
}

// expandLabel is HKDF-Expand-Label of TLS 1.3 with an empty context.
func expandLabel(secret []byte, label string, n int) []byte {
	info := binary.BigEndian.AppendUint16(nil, uint16(n))
	info = append(info, byte(len("tls13 ")+len(label)))
	info = append(info, "tls13 "+label...)
	info = append(info, 0)
	out, err := hkdf.Expand(sha256.New, secret, string(info), n)
	if err != nil {
		panic(err)
	}
	return out
}

// floodKeyUpdates asks the client for a new key again and again, and reads none
// of its answers, until the client takes no more: it is stuck in a write.
// crypto/tls can't send a key update, so the records are made here.
func floodKeyUpdates(raw net.Conn, keyLog string) error {
	var secret []byte
	for _, line := range strings.Split(keyLog, "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "SERVER_TRAFFIC_SECRET_0" {
			secret, _ = hex.DecodeString(f[2])
		}
	}
	if secret == nil {
		return errors.New("no secret in the key log")
	}
	for {
		block, err := aes.NewCipher(expandLabel(secret, "key", 16))
		if err != nil {
			return err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return err
		}
		inner := []byte{24, 0, 0, 1, 1, 22} // key_update, update_requested; a handshake record
		header := []byte{23, 3, 3, 0, byte(len(inner) + gcm.Overhead())}
		raw.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
		if _, err := raw.Write(gcm.Seal(header, expandLabel(secret, "iv", 12), inner, header)); err != nil {
			return err
		}
		secret = expandLabel(secret, "traffic upd", 32)
	}
}

// A test holds the lock of the person who runs it, so it must end at its time
// limit, or with its context, whatever the server does.
func TestRunEndsOnTime(t *testing.T) {
	// up is closed when the time of the test is up. What the server does before
	// that can take seconds on a busy machine, and does not count.
	run := func(t *testing.T, ctx context.Context, client *http.Client, url string, up <-chan struct{}) Result {
		t.Helper()
		req, err := NewRequest(ctx, "custom", "m", url, hostileKey)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan Result, 1)
		go func() { ended <- Run(ctx, client, req, hostileKey) }()
		select {
		case r := <-ended:
			return r
		case <-up:
		case <-time.After(30 * time.Second):
			t.Fatal("the server was not ready in 30 seconds")
		}
		select {
		case r := <-ended:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("the test still runs after its time was up")
			return Result{}
		}
	}

	// Go hands the connection over for this status, and no context ends a read of it.
	t.Run("switching protocols", func(t *testing.T) {
		url, base, _ := hostile(t, "http", nil, func(c net.Conn) {
			readRequest(c)
			io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
			io.Copy(io.Discard, c)
		})
		client := Client(base)
		client.Timeout = 50 * time.Millisecond
		up := make(chan struct{})
		close(up) // 50 milliseconds are part of the 3 seconds
		if r := run(t, context.Background(), client, url, up); r.OK || r.Status != http.StatusSwitchingProtocols {
			t.Errorf("%+v", r)
		}
	})

	// The client's answer to a key update blocks under a lock that the close of
	// a TLS connection waits for. A net.Pipe has no buffer, so the first answer
	// blocks. With TCP, the buffers of the system must be full first, and that can
	// take longer than a test may.
	t.Run("key updates", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		trusted := httptest.NewTLSServer(nil) // for its certificate only
		defer trusted.Close()
		var keyLog bytes.Buffer
		config := &tls.Config{MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true, KeyLogWriter: &keyLog,
			Certificates: trusted.TLS.Certificates}
		ours, theirs := net.Pipe()
		defer theirs.Close()
		theirs.SetDeadline(time.Now().Add(5 * time.Second)) // a failing test ends too
		flood := make(chan error, 1)
		go func() {
			defer cancel()
			tc := tls.Server(theirs, config)
			readRequest(tc)
			if id := tc.ConnectionState().CipherSuite; id != tls.TLS_AES_128_GCM_SHA256 {
				flood <- errors.New("not the cipher suite of this test: " + tls.CipherSuiteName(id))
				return
			}
			flood <- floodKeyUpdates(theirs, keyLog.String())
		}()
		base := trusted.Client()
		base.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) { return ours, nil }
		run(t, ctx, Client(base), "https://example.com", ctx.Done())
		if err := <-flood; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the client was never stuck: %v", err)
		}
	})
}

// Each test has a new HTTP/1.1 connection, also to a server that offers HTTP/2
// and with a base that speaks it. The proxy of base stays, and base does not change.
func TestClientOwnConnection(t *testing.T) {
	var got []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Proto+" "+r.RemoteAddr)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	base := srv.Client()
	resp, err := base.Get(srv.URL) // sets up HTTP/2 in base
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	client := Client(base)
	for range 2 {
		req, err := NewRequest(context.Background(), "custom", "m", srv.URL, "k")
		if err != nil {
			t.Fatal(err)
		}
		if r := Run(context.Background(), client, req, "k"); !r.OK {
			t.Fatalf("%+v", r)
		}
	}
	if len(got) != 3 || !strings.HasPrefix(got[0], "HTTP/2.0 ") || !strings.HasPrefix(got[1], "HTTP/1.1 ") ||
		!strings.HasPrefix(got[2], "HTTP/1.1 ") || got[1] == got[2] {
		t.Errorf("requests %q", got)
	}
	if tr := base.Transport.(*http.Transport); tr.DisableKeepAlives || tr.DialTLSContext != nil {
		t.Error("base changed")
	}
	if tr := Client(&http.Client{}).Transport.(*http.Transport); tr.Proxy == nil {
		t.Error("the open client lost its proxy")
	}
	if tr := PublicOnly(base).Transport.(*http.Transport); !tr.DisableKeepAlives || tr.Protocols.HTTP2() || tr.DialTLSContext == nil {
		t.Errorf("public-only transport = %#v", tr)
	}
}
