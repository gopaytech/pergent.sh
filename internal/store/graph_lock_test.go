package store

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

// lockWait is the time a test gives a lock that it will get: long, because a CI
// machine is slow.
const lockWait = 30 * time.Second

// lockGraph takes the lock of a graph, and gives it back when the test ends.
func lockGraph(t *testing.T, s *Store, instance, project string) *GraphLock {
	t.Helper()
	lockCtx, cancel := context.WithTimeout(ctx, lockWait)
	// The lock must outlive the context it was asked for with.
	defer cancel()
	l, err := s.LockGraph(lockCtx, instance, project)
	if err != nil {
		t.Fatalf("LockGraph(%s, %s): %v", instance, project, err)
	}
	t.Cleanup(l.Unlock)
	return l
}

// graphLockResult is what LockGraph gave.
type graphLockResult struct {
	lock *GraphLock
	err  error
}

// lockGraphLater asks for a lock in the background. The test ends only after it
// has its answer, and a lock is given back then.
func lockGraphLater(t *testing.T, lockCtx context.Context, s *Store, instance, project string) <-chan graphLockResult {
	t.Helper()
	lockCtx, cancel := context.WithTimeout(lockCtx, lockWait)
	got := make(chan graphLockResult, 1)
	done := make(chan struct{})
	var lock *GraphLock
	go func() {
		defer close(done)
		l, err := s.LockGraph(lockCtx, instance, project)
		lock = l
		got <- graphLockResult{l, err}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if lock != nil {
			lock.Unlock()
		}
	})
	return got
}

// graphLockSessions counts the connections, but the one of holder, whose last
// statement asked for a graph lock. With waiting it counts only those that wait
// for it now.
func graphLockSessions(t *testing.T, s *Store, holder *GraphLock, waiting bool) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid() AND pid <> $1::int
			AND query LIKE '%pg_advisory_xact_lock(hashtextextended(''graph/''%'
			AND (NOT $2::bool OR wait_event_type = 'Lock')`,
		int32(holder.conn.PgConn().PID()), waiting).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// eventually fails the test when ok is not true in time.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not in time: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func wantGraphLock(t *testing.T, got <-chan graphLockResult) *GraphLock {
	t.Helper()
	r := <-got // LockGraph has a time limit
	if r.err != nil {
		t.Fatalf("LockGraph: %v", r.err)
	}
	return r.lock
}

func TestLockGraph(t *testing.T) {
	t.Parallel()

	t.Run("one at a time, whatever the case of the path", func(t *testing.T) {
		t.Parallel()
		a, b := twoStores(t)
		first := lockGraph(t, a, "main", "acme/widgets")
		got := lockGraphLater(t, ctx, b, "main", "Acme/Widgets")
		eventually(t, "the second one waits", func() bool { return graphLockSessions(t, a, first, true) == 1 })
		if err := first.Held(ctx); err != nil {
			t.Fatalf("Held = %v while another one waits", err)
		}
		select {
		case r := <-got:
			t.Fatalf("LockGraph = %v, %v while the lock is held", r.lock, r.err)
		default:
		}
		first.Unlock()
		second := wantGraphLock(t, got)
		if err := second.Held(ctx); err != nil {
			t.Errorf("Held = %v", err)
		}
		if err := first.Held(ctx); err == nil {
			t.Error("Held = nil after Unlock")
		}
	})

	t.Run("each repository has its own", func(t *testing.T) {
		t.Parallel()
		a, b := twoStores(t)
		lockGraph(t, a, "main", "acme/widgets")
		lockGraph(t, b, "main", "acme/gadgets")
		lockGraph(t, b, "other", "acme/widgets")
	})

	t.Run("with no free connection in the pool", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		for range s.pool.Config().MaxConns {
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck // the test is over
		}
		l := lockGraph(t, s, "main", "acme/widgets")
		if err := l.Held(ctx); err != nil {
			t.Errorf("Held = %v", err)
		}
		l.Unlock()
	})

	t.Run("limits", func(t *testing.T) {
		t.Parallel()
		l := lockGraph(t, newStore(t), "main", "acme/widgets")
		var idle string
		var lockMS int
		if err := l.tx.QueryRow(ctx, `SELECT current_setting('idle_in_transaction_session_timeout'),
			(SELECT setting::int FROM pg_settings WHERE name = 'lock_timeout')`).Scan(&idle, &lockMS); err != nil {
			t.Fatal(err)
		}
		if idle != "2min" {
			t.Errorf("idle_in_transaction_session_timeout = %s, want 2min", idle)
		}
		if limit := int(lockWait.Milliseconds()); lockMS <= 0 || lockMS >= limit {
			t.Errorf("lock_timeout = %d ms, want less than the %d ms of the context", lockMS, limit)
		}
	})

	t.Run("its time is over", func(t *testing.T) {
		t.Parallel()
		a, b := twoStores(t)
		first := lockGraph(t, a, "main", "acme/widgets")
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if l, err := b.LockGraph(short, "main", "acme/widgets"); err == nil {
			l.Unlock()
			t.Fatal("LockGraph = nil while the lock is held")
		}
		eventually(t, "its connection is gone", func() bool { return graphLockSessions(t, a, first, false) == 0 })
	})

	t.Run("its context is cancelled", func(t *testing.T) {
		t.Parallel()
		a, b := twoStores(t)
		first := lockGraph(t, a, "main", "acme/widgets")
		cancelled, cancel := context.WithCancel(ctx)
		defer cancel()
		got := lockGraphLater(t, cancelled, b, "main", "acme/widgets")
		eventually(t, "it waits", func() bool { return graphLockSessions(t, a, first, true) == 1 })
		cancel()
		if r := <-got; !errors.Is(r.err, context.Canceled) {
			t.Errorf("LockGraph = %v, want context.Canceled", r.err)
		}
		eventually(t, "its connection is gone", func() bool { return graphLockSessions(t, a, first, false) == 0 })
	})

	// The lock goes with its transaction, and the connection still answers then.
	t.Run("its transaction ends", func(t *testing.T) {
		t.Parallel()
		l := lockGraph(t, newStore(t), "main", "acme/widgets")
		if _, err := l.tx.Exec(ctx, `SELECT 1/0`); err == nil {
			t.Fatal("SELECT 1/0 = nil")
		}
		if err := l.conn.Ping(ctx); err != nil {
			t.Fatalf("Ping = %v; want a connection that answers", err)
		}
		if err := l.Held(ctx); err == nil {
			t.Error("Held = nil in a failed transaction")
		}
	})

	t.Run("its connection dies", func(t *testing.T) {
		t.Parallel()
		a, b := twoStores(t)
		first := lockGraph(t, a, "main", "acme/widgets")
		got := lockGraphLater(t, ctx, b, "main", "acme/widgets")
		if _, err := a.pool.Exec(ctx, `SELECT pg_terminate_backend($1::int)`, int32(first.conn.PgConn().PID())); err != nil {
			t.Fatal(err)
		}
		// The server ends the connection shortly after the call.
		eventually(t, "Held is an error", func() bool { return first.Held(ctx) != nil })
		wantGraphLock(t, got)
		first.Unlock()
		first.Unlock()
	})
}

// [no database]
func TestGraphLockTimeout(t *testing.T) {
	t.Parallel()
	in := func(d time.Duration) time.Duration {
		limited, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return graphLockTimeout(limited)
	}
	if got := in(time.Hour); got >= time.Hour || got < 45*time.Minute {
		t.Errorf("with an hour left = %s, want a little less than an hour", got)
	}
	// Postgres takes 0 as no limit.
	if got := in(-time.Second); got != time.Millisecond {
		t.Errorf("with no time left = %s, want 1ms", got)
	}
	if got := graphLockTimeout(ctx); got != fenceLock {
		t.Errorf("with no deadline = %s, want %s", got, fenceLock)
	}
}

// fakePostgres answers every statement, and takes any lock. After hang it gives
// no answer to a statement with that text in it.
type fakePostgres struct {
	url  string
	open atomic.Int32 // the connections that are open now
	// refuse makes it answer the ask for a lock as when lock_timeout is over.
	refuse atomic.Bool
	// status is what it says about the transaction in each later answer, or 0
	// for the truth.
	status atomic.Uint32

	mu      sync.Mutex
	hangOn  string
	queries []string
}

func (f *fakePostgres) hang(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hangOn = text
}

// answers records query and reports whether it gets an answer.
func (f *fakePostgres) answers(query string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, query)
	return f.hangOn == "" || !strings.Contains(query, f.hangOn)
}

func (f *fakePostgres) heard(text string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, q := range f.queries {
		if strings.Contains(q, text) {
			return true
		}
	}
	return false
}

func (f *fakePostgres) serve(conn net.Conn) {
	defer conn.Close()
	server := pgproto3.NewBackend(conn, conn)
	msg, err := server.ReceiveStartupMessage()
	if err != nil {
		return
	}
	if _, ok := msg.(*pgproto3.StartupMessage); !ok {
		return // it asks to cancel a statement
	}
	f.open.Add(1)
	defer f.open.Add(-1)
	server.Send(&pgproto3.AuthenticationOk{})
	server.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	server.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	status := byte('I')
	for server.Flush() == nil {
		msg, err := server.Receive()
		if err != nil {
			return
		}
		switch q := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Query:
			if !f.answers(q.String) {
				continue
			}
			switch q.String {
			case "begin":
				status = 'T'
			case "rollback":
				status = 'I'
			}
			if f.refuse.Load() && strings.Contains(q.String, "pg_advisory_xact_lock") {
				status = 'E'
				server.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "55P03", Message: "canceling statement due to lock timeout"})
			} else {
				server.Send(&pgproto3.EmptyQueryResponse{})
			}
			if s := f.status.Load(); s != 0 {
				status = byte(s)
			}
			server.Send(&pgproto3.ReadyForQuery{TxStatus: status})
		}
	}
}

// newFakePostgres starts a fakePostgres and opens a store on it, whose pool has
// one connection.
func newFakePostgres(t *testing.T) (*fakePostgres, *Store) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakePostgres{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	// With the simple protocol each statement is one message.
	s, err := Open(ctx, "postgres://test@"+ln.Addr().String()+
		"/test?sslmode=disable&pool_max_conns=1&default_query_exec_mode=simple_protocol")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return f, s
}

// A lock that is not there in time leaves no connection behind.
// [no database]
func TestLockGraphGivesUpOnASilentServer(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{"begin", "pg_advisory_xact_lock"} {
		t.Run(statement, func(t *testing.T) {
			t.Parallel()
			f, s := newFakePostgres(t)
			before := f.open.Load()
			f.hang(statement)
			short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			if _, err := s.LockGraph(short, "main", "acme/widgets"); !errors.Is(err, context.DeadlineExceeded) ||
				!strings.HasPrefix(err.Error(), "store: lock a graph: ") {
				t.Errorf("LockGraph = %v, want that its time was over", err)
			}
			eventually(t, "its connection is closed", func() bool { return f.open.Load() <= before })
		})
	}
}

// The server gives up before the context ends, and the connection still works
// then: it must be closed too.
// [no database]
func TestLockGraphRefusedByTheServer(t *testing.T) {
	t.Parallel()
	f, s := newFakePostgres(t)
	before := f.open.Load()
	f.refuse.Store(true)
	var pgErr *pgconn.PgError
	if _, err := s.LockGraph(ctx, "main", "acme/widgets"); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Errorf("LockGraph = %v, want the lock timeout of the server", err)
	}
	eventually(t, "its connection is closed", func() bool { return f.open.Load() <= before })
}

// [no database]
func TestLockGraphEndsWithItsContext(t *testing.T) {
	t.Parallel()
	f, s := newFakePostgres(t)
	before := f.open.Load()
	f.hang("pg_advisory_xact_lock")
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	got := lockGraphLater(t, cancelled, s, "main", "acme/widgets")
	eventually(t, "it asks for the lock", func() bool { return f.heard("pg_advisory_xact_lock") })
	cancel()
	if r := <-got; !errors.Is(r.err, context.Canceled) {
		t.Errorf("LockGraph = %v, want context.Canceled", r.err)
	}
	eventually(t, "its connection is closed", func() bool { return f.open.Load() <= before })
}

// [no database]
func TestGraphLockUsesTheLowerCasePath(t *testing.T) {
	t.Parallel()
	f, s := newFakePostgres(t)
	lockGraph(t, s, "main", "Acme/Widgets").Unlock()
	if !f.heard("'acme/widgets'") || f.heard("Acme") {
		t.Errorf("statements = %q", f.queries)
	}
	if !f.heard("rollback") {
		t.Error("Unlock did not end the transaction")
	}
	eventually(t, "the connection is closed", func() bool { return f.open.Load() <= 1 })
}

// A ping also works in a failed transaction, and after a pooler gave this client
// another connection to the server: the lock is gone in both.
// [no database]
func TestHeldChecksTheTransaction(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]byte{"failed": 'E', "none": 'I'} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, s := newFakePostgres(t)
			l := lockGraph(t, s, "main", "acme/widgets")
			if err := l.Held(ctx); err != nil {
				t.Fatalf("Held = %v with the lock", err)
			}
			f.status.Store(uint32(status))
			if err := l.Held(ctx); err == nil {
				t.Error("Held = nil with no transaction")
			}
		})
	}
}

// Held does not wait for ever, and Unlock works on a connection that is dead.
// Not parallel: it changes listenPingTimeout.
// [no database]
func TestGraphLockOnAServerThatStopsAnswering(t *testing.T) {
	old := listenPingTimeout
	listenPingTimeout = 200 * time.Millisecond
	t.Cleanup(func() { listenPingTimeout = old })
	f, s := newFakePostgres(t)
	l := lockGraph(t, s, "main", "acme/widgets")

	f.hang("ping")
	start := time.Now()
	if err := l.Held(ctx); err == nil {
		t.Error("Held = nil with no answer")
	}
	l.Unlock()
	l.Unlock()
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("it took %s", took)
	}
	if err := l.Held(ctx); err == nil {
		t.Error("Held = nil after Unlock")
	}
	eventually(t, "the connection is closed", func() bool { return f.open.Load() <= 1 })
}
