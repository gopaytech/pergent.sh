package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// listen runs Listen on s until the test ends and gives what it hears. It
// returns once the listener is ready. The test ends only after Listen
// returned: an open listener would block the reset of the database.
func listen(t *testing.T, s *Store) (heard <-chan Signal, ended <-chan error) {
	t.Helper()
	listenCtx, cancel := context.WithCancel(ctx)
	signals := make(chan Signal, 16)
	result := make(chan error, 1)
	ready := make(chan struct{})
	done := make(chan struct{})
	var readied atomic.Int32
	go func() {
		defer close(done)
		result <- s.Listen(listenCtx, func() {
			if readied.Add(1) == 1 {
				close(ready)
			} else {
				t.Error("Listen called ready twice")
			}
		}, func(sig Signal) {
			select {
			case signals <- sig:
			case <-listenCtx.Done():
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Listen ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen was not ready in time")
	}
	return signals, result
}

// wantHeard fails the test unless the next signal heard is want.
func wantHeard(t *testing.T, heard <-chan Signal, want Signal) {
	t.Helper()
	select {
	case got := <-heard:
		if got != want {
			t.Fatalf("heard %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("heard nothing, want %+v", want)
	}
}

// listenerPID gives the backend of the one listener on the database of s.
func listenerPID(t *testing.T, s *Store) int32 {
	t.Helper()
	var pid int32
	err := s.pool.QueryRow(ctx, `SELECT pid FROM pg_stat_activity
		WHERE datname = current_database() AND query = 'LISTEN pergent_sh'`).Scan(&pid)
	if err != nil {
		t.Fatalf("find the listener: %v", err)
	}
	return pid
}

func TestNotifyReachesEveryListener(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	heardA, _ := listen(t, a)
	heardB, _ := listen(t, b)

	want := Signal{Kind: SignalReconcileSoon, Instance: "main", Project: "acme/widgets", From: "pod-a"}
	if err := a.Notify(ctx, want); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	wantHeard(t, heardA, want)
	wantHeard(t, heardB, want)
}

func TestNotifyInATransactionWaitsForTheCommit(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `SELECT pg_notify('pergent_sh', '{"kind":"config"}')`); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-heard:
		t.Fatalf("heard %+v before the commit", got)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantHeard(t, heard, Signal{Kind: SignalConfig})
}

func TestListenSkipsAPayloadItCantRead(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	for _, payload := range []string{"not json", `{"kind":"later_release"}`, `{"kind":"config"}`} {
		if _, err := s.pool.Exec(ctx, `SELECT pg_notify('pergent_sh', $1)`, payload); err != nil {
			t.Fatal(err)
		}
	}
	// The caller ignores a kind it does not know: a newer release may send it.
	wantHeard(t, heard, Signal{Kind: "later_release"})
	wantHeard(t, heard, Signal{Kind: SignalConfig})
}

func TestListenEndsWhenItsConnectionDies(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	_, ended := listen(t, s)

	if _, err := s.pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, listenerPID(t, s)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("Listen = nil, want an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Listen went on without its connection")
	}
}

// Not parallel: it changes listenIdle.
func TestListenOutlivesQuietTime(t *testing.T) {
	old := listenIdle
	listenIdle = 50 * time.Millisecond
	// Added first, so it runs after the listener stopped.
	t.Cleanup(func() { listenIdle = old })
	s := newStore(t)
	heard, ended := listen(t, s)

	select {
	case err := <-ended:
		t.Fatalf("Listen ended in quiet time: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	want := Signal{Kind: SignalWake, Loop: LoopEngine}
	if err := s.Notify(ctx, want); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	wantHeard(t, heard, want)
}

func TestListenEndsWithItsContext(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	listenCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	ended := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ended <- s.Listen(listenCtx, func() { close(ready) }, func(Signal) {})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("Listen ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen was not ready in time")
	}
	pid := listenerPID(t, s)

	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Listen = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Listen did not end with its context")
	}
	// The server ends the backend shortly after the client closes.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the connection of the listener is still open")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
