package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testCert is the certificate of Go's test server, and the roots that trust it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return srv.TLS.Certificates[0], roots
}

// records writes TLS 1.3 records of TLS_AES_128_GCM_SHA256 by hand, from the
// server's traffic secret: crypto/tls can't ask a client for new keys.
type records struct {
	secret, iv []byte
	aead       cipher.AEAD
	seq        uint64
}

// expand is HKDF-Expand-Label of TLS 1.3, with no context.
func expand(secret []byte, label string, n int) []byte {
	info := []byte{0, byte(n), byte(len("tls13 ") + len(label))}
	info = append(append(info, "tls13 "+label...), 0)
	out, err := hkdf.Expand(sha256.New, secret, string(info), n)
	if err != nil {
		panic(err)
	}
	return out
}

func (r *records) use(secret []byte) {
	block, _ := aes.NewCipher(expand(secret, "key", 16))
	r.aead, _ = cipher.NewGCM(block)
	r.secret, r.iv, r.seq = secret, expand(secret, "iv", 12), 0
}

func (r *records) record(kind byte, data []byte) []byte {
	n := len(data) + 1 + r.aead.Overhead()
	head := []byte{23, 3, 3, byte(n >> 8), byte(n)}
	nonce := bytes.Clone(r.iv)
	var seq [8]byte
	binary.BigEndian.PutUint64(seq[:], r.seq)
	for i, b := range seq {
		nonce[4+i] ^= b
	}
	r.seq++
	return r.aead.Seal(head, nonce, append(bytes.Clone(data), kind), bytes.Clone(head))
}

// keyUpdate asks the client for new keys, and changes the server's own.
func (r *records) keyUpdate() []byte {
	out := r.record(22, []byte{24, 0, 0, 1, 1})
	r.use(expand(r.secret, "traffic upd", 32))
	return out
}

// keyUpdates serves one request over HTTPS: it sends head, then asks for new
// keys without end and reads nothing. stalled is closed when the client stops
// reading too. seen then says what the server's writes got.
//
// seen is for the log only. With the buffers of both sides full, whether a
// server learns of a close depends on its system. checkClosed tests the close.
func keyUpdates(t *testing.T, head string) (client *Client, url string, stalled chan struct{}, seen chan string) {
	cert, roots := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	stalled, seen = make(chan struct{}), make(chan string, 1)
	over := t.Context().Done()
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		_ = raw.(*net.TCPConn).SetReadBuffer(8 << 10) // the client stops sooner
		var secrets bytes.Buffer
		conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}, KeyLogWriter: &secrets,
			SessionTicketsDisabled: true, MinVersion: tls.VersionTLS13})
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		if suite := conn.ConnectionState().CipherSuite; suite != tls.TLS_AES_128_GCM_SHA256 {
			t.Errorf("the test writes no records of %s", tls.CipherSuiteName(suite))
			return
		}
		var r records
		for line := range strings.Lines(secrets.String()) {
			if f := strings.Fields(line); len(f) == 3 && f[0] == "SERVER_TRAFFIC_SECRET_0" {
				secret, _ := hex.DecodeString(f[2])
				r.use(secret)
			}
		}
		write := func(data []byte, limit time.Duration) error {
			_ = raw.SetWriteDeadline(time.Now().Add(limit))
			_, err := raw.Write(data)
			return err
		}
		if head != "" {
			_ = write(r.record(23, []byte(head)), time.Second)
		}
		for err := error(nil); err == nil; {
			var batch []byte
			for range 200 {
				batch = append(batch, r.keyUpdate()...)
			}
			err = write(batch, 200*time.Millisecond) // fails when the client takes no more
		}
		close(stalled)
		start := time.Now()
		for time.Since(start) < 500*time.Millisecond {
			err = write([]byte{0}, 20*time.Millisecond)
			if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
		}
		seen <- fmt.Sprintf("after %v: %v", time.Since(start).Round(time.Millisecond), err)
		<-over // a close by the server would end the client's reads and writes
	}()
	client = NewClient("1.2.3")
	if client.https.TLSClientConfig == nil {
		client.https.TLSClientConfig = &tls.Config{}
	}
	client.https.TLSClientConfig.RootCAs = roots
	return client, "https://" + ln.Addr().String(), stalled, seen
}

// watched is a connection of the client, as net/http holds it.
type watched struct {
	net.Conn
	running atomic.Int32 // reads and writes that have not returned
}

func (w *watched) Read(b []byte) (int, error) {
	w.running.Add(1)
	defer w.running.Add(-1)
	return w.Conn.Read(b)
}

func (w *watched) Write(b []byte) (int, error) {
	w.running.Add(1)
	defer w.running.Add(-1)
	return w.Conn.Write(b)
}

// watch hands out each HTTPS connection that client dials.
func watch(client *Client) <-chan *watched {
	dialed := make(chan *watched, 1)
	dial := client.https.DialTLSContext
	client.https.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		w := &watched{Conn: c}
		dialed <- w
		return w, nil
	}
	return dialed
}

// checkClosed fails the test unless the client closes the network connection
// of w, and every read and write of w returns, within 5 seconds.
func checkClosed(t *testing.T, w *watched) {
	t.Helper()
	limit := time.After(5 * time.Second)
	for {
		// A closed net.Conn takes no deadline, and TLS passes a deadline on.
		open := !errors.Is(w.SetDeadline(time.Time{}), net.ErrClosed)
		running := w.running.Load()
		if !open && running == 0 {
			return
		}
		select {
		case <-limit:
			if open {
				t.Error("the client did not close its connection")
			}
			if running != 0 {
				t.Errorf("reads and writes of the client that have not returned: %d", running)
			}
			return
		case <-time.After(time.Millisecond):
		}
	}
}
