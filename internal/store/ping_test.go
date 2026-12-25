package store

import (
	"context"
	"errors"
	"fmt"
	"net"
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

// Each kind of failure keeps a cause that helps. [no database]
func TestPingError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a wrong password": {fmt.Errorf("server error: %w", &pgconn.PgError{Severity: "FATAL", Code: "28P01",
			Message: `password authentication failed for user "dbuser"`}), "SQLSTATE 28P01"},
		"an unknown host": {fmt.Errorf("db.example.com: %w", &net.DNSError{Err: "no such host", Name: "db.example.com", Server: "192.0.2.7:53"}),
			"no such host"},
		"no route": {fmt.Errorf("192.0.2.7:5432 (db.example.com): %w", &net.OpError{Op: "dial", Net: "tcp",
			Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5432}, Err: syscall.EHOSTUNREACH}), "dial: " + syscall.EHOSTUNREACH.Error()},
		"a timeout":       {fmt.Errorf("192.0.2.7:5432: %w", context.DeadlineExceeded), context.DeadlineExceeded.Error()},
		"another failure": {&pgconn.ConnectError{Config: &pgconn.Config{User: "dbuser", Database: "dbname"}}, "couldn't connect"},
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
