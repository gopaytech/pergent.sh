package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gopaytech/pergent.sh/internal/store/storetest"
)

func TestPing(t *testing.T) {
	t.Parallel()
	s, err := OpenInSchema(ctx, storetest.PoolURL(storetest.URL(t, OpenInSchema)), storetest.Schema)
	if err != nil {
		t.Fatalf("OpenInSchema: %v", err)
	}
	t.Cleanup(s.Close)
	if err := s.Ping(ctx); err != nil {
		t.Errorf("Ping = %v", err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Ping(ended); err == nil {
		t.Error("Ping with an ended context = nil, want an error")
	}
}

// secretParts are what the error of a ping must not name.
var secretParts = []string{"dbuser", "dbpass", "dbname", "localhost", "db.example.com", "127.0.0.1", "::1", "192.0.2.7", "5432"}

func wantNoSecretParts(t *testing.T, err error) {
	t.Helper()
	for _, part := range secretParts {
		if strings.Contains(err.Error(), part) {
			t.Errorf("the error names %s: %v", part, err)
		}
	}
}

// Nothing listens on the port, so this needs no database. [no database]
func TestPingErrorDoesNotNameTheDatabase(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	pool, err := pgxpool.New(ctx, fmt.Sprintf("postgres://dbuser:dbpass@127.0.0.1:%d/dbname", port))
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: &fencedPool{pool}}
	t.Cleanup(s.Close)
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = s.Ping(limited)
	if err == nil {
		t.Fatal("Ping = nil, want an error")
	}
	wantNoSecretParts(t, err)
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("Ping = %v, want it to say that the connection was refused", err)
	}
}

// connectError is what pgx gives for a failure to connect that pingError does
// not know.
func connectError(t *testing.T) error {
	t.Helper()
	cfg, err := pgconn.ParseConfig("postgres://dbuser:dbpass@127.0.0.1:5432/dbname?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no way to db.example.com")
	}
	_, err = pgconn.ConnectConfig(ctx, cfg)
	if err == nil || !strings.Contains(err.Error(), "db.example.com") {
		t.Fatalf("ConnectConfig = %v, want the error of the dial", err)
	}
	return err
}

// Each kind of failure keeps a cause that helps. [no database]
func TestPingError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a wrong password": {fmt.Errorf("server error: %w", &pgconn.PgError{Severity: "FATAL", Code: "28P01",
			Message: `password authentication failed for user "dbuser"`}), "SQLSTATE 28P01"},
		"an unknown host": {fmt.Errorf("db.example.com: %w", &net.DNSError{Err: "no such host", Name: "db.example.com", Server: "192.0.2.7:53", IsNotFound: true}),
			"the host name is not known"},
		"a lookup that timed out": {&net.DNSError{Err: "read udp 127.0.0.1:41000->192.0.2.7:53: i/o timeout", Name: "db.example.com", IsTimeout: true},
			"the lookup of the host name timed out"},
		"a lookup that failed": {&net.DNSError{Err: "read udp 127.0.0.1:41000->192.0.2.7:53: read: connection refused", Name: "db.example.com"},
			"the lookup of the host name failed"},
		"a certificate for another host": {&tls.CertificateVerificationError{Err: x509.HostnameError{
			Certificate: &x509.Certificate{DNSNames: []string{"db.example.com"}}, Host: "localhost"}}, "the certificate of the database is not trusted"},
		"an expired certificate": {&tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Reason: x509.Expired, Detail: "db.example.com"}},
			"the certificate of the database has expired or is not valid yet"},
		"a certificate of an unknown authority": {fmt.Errorf("tls error: %w", x509.UnknownAuthorityError{}), "the certificate of the database is not trusted"},
		"no route": {fmt.Errorf("192.0.2.7:5432 (db.example.com): %w", &net.OpError{Op: "dial", Net: "tcp",
			Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5432}, Err: syscall.EHOSTUNREACH}), "dial: " + syscall.EHOSTUNREACH.Error()},
		"a timeout":       {fmt.Errorf("192.0.2.7:5432: %w", context.DeadlineExceeded), context.DeadlineExceeded.Error()},
		"another failure": {connectError(t), "couldn't connect"},
	} {
		t.Run(name, func(t *testing.T) {
			got := pingError(tc.err)
			wantNoSecretParts(t, got)
			if !strings.Contains(got.Error(), tc.want) {
				t.Errorf("pingError = %v, want %q in it", got, tc.want)
			}
		})
	}
	closed := errors.New("closed pool")
	if got := pingError(closed); !errors.Is(got, closed) {
		t.Errorf("pingError = %v, want it to keep an error that names nothing", got)
	}
	if got := pingError(nil); got != nil {
		t.Errorf("pingError(nil) = %v", got)
	}
}

// tlsDatabase is a server that answers the first message of a client that wants
// TLS with answer, and with a certificate of a test after 'S'. It returns its
// port.
func tlsDatabase(t *testing.T, answer byte) int {
	t.Helper()
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS()
	certs := web.TLS.Certificates
	web.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
				if _, err := io.ReadFull(conn, make([]byte, 8)); err != nil {
					return
				}
				if _, err := conn.Write([]byte{answer}); err != nil || answer != 'S' {
					return
				}
				_ = tls.Server(conn, &tls.Config{Certificates: certs}).Handshake()
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// The errors as pgx really gives them. [no database]
func TestPingErrorOfTLS(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer byte
		mode   string
		want   string
	}{
		"no TLS":                    {'N', "require", "the database refused TLS"},
		"a certificate not trusted": {'S', "verify-full", "the certificate of the database is not trusted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, err := pgxpool.New(ctx, fmt.Sprintf("postgres://dbuser:dbpass@127.0.0.1:%d/dbname?sslmode=%s", tlsDatabase(t, tc.answer), tc.mode))
			if err != nil {
				t.Fatal(err)
			}
			s := &Store{pool: &fencedPool{pool}}
			t.Cleanup(s.Close)
			limited, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			err = s.Ping(limited)
			if err == nil {
				t.Fatal("Ping = nil, want an error")
			}
			wantNoSecretParts(t, err)
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Ping = %v, want %q in it", err, tc.want)
			}
		})
	}
}
