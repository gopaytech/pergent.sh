package mcp

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
// reading too. gone then says whether the client closed the connection.
func keyUpdates(t *testing.T, head string) (client *Client, url string, stalled chan struct{}, gone chan bool) {
	cert, roots := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	stalled, gone = make(chan struct{}), make(chan bool, 1)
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
		// write reports whether the connection is still there, and whether the
		// client took the bytes.
		write := func(b []byte, limit time.Duration) (open, taken bool) {
			_ = raw.SetWriteDeadline(time.Now().Add(limit))
			_, err := raw.Write(b)
			var timeout net.Error
			return err == nil || errors.As(err, &timeout) && timeout.Timeout(), err == nil
		}
		if head != "" {
			write(r.record(23, []byte(head)), time.Second)
		}
		for open, taken := true, true; open && taken; {
			var batch []byte
			for range 200 {
				batch = append(batch, r.keyUpdate()...)
			}
			open, taken = write(batch, 200*time.Millisecond)
		}
		close(stalled)
		for stop := time.Now().Add(5 * time.Second); time.Now().Before(stop); {
			if open, _ := write([]byte{0}, 20*time.Millisecond); !open {
				gone <- true
				return
			}
		}
		gone <- false
	}()
	client = NewClient("1.2.3")
	if client.https.TLSClientConfig == nil {
		client.https.TLSClientConfig = &tls.Config{}
	}
	client.https.TLSClientConfig.RootCAs = roots
	return client, "https://" + ln.Addr().String(), stalled, gone
}
