package store

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/store/storetest"
)

// twoStores opens 2 stores on the same database, like 2 pods.
func twoStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	url := storetest.PoolURL(storetest.URL(t, OpenInSchema))
	var out [2]*Store
	for i := range out {
		s, err := OpenInSchema(ctx, url, storetest.Schema)
		if err != nil {
			t.Fatalf("OpenInSchema: %v", err)
		}
		t.Cleanup(s.Close)
		out[i] = s
	}
	return out[0], out[1]
}

func TestLeaseIsTakenOnce(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	if gen, ok, err := a.AcquireLease(ctx, "a", time.Minute); gen != 1 || !ok || err != nil {
		t.Fatalf("a Acquire = %d, %v, %v; want 1, true, nil", gen, ok, err)
	}
	if gen, ok, err := b.AcquireLease(ctx, "b", time.Minute); gen != 0 || ok || err != nil {
		t.Fatalf("b Acquire while a holds = %d, %v, %v; want 0, false, nil", gen, ok, err)
	}
	if err := a.ReleaseLease(ctx, "a", 1); err != nil {
		t.Fatal(err)
	}
	if gen, ok, err := b.AcquireLease(ctx, "b", time.Minute); gen != 2 || !ok || err != nil {
		t.Fatalf("b Acquire after release = %d, %v, %v; want 2, true, nil", gen, ok, err)
	}
}

// The small pool of the lease does the three statements on the same row as the
// pool of the engine, with the settings of its URL.
func TestOpenForLease(t *testing.T) {
	t.Parallel()
	url := storetest.PoolURL(storetest.URL(t, OpenInSchema))
	s, err := OpenInSchema(ctx, url, storetest.Schema)
	if err != nil {
		t.Fatalf("OpenInSchema: %v", err)
	}
	t.Cleanup(s.Close)
	// OpenForLease takes no schema. The tables are in no other one, so without
	// this setting the statements would fail.
	sep := " "
	if strings.Contains(url, "://") {
		sep = "&" // PoolURL has put a "?" in it
	}
	l, err := OpenForLease(ctx, url+sep+"search_path="+storetest.Schema)
	if err != nil {
		t.Fatalf("OpenForLease: %v", err)
	}
	t.Cleanup(l.Close)
	wantLease := func(after string, live, long bool) {
		t.Helper()
		var (
			holder         string
			generation     int64
			isLive, isLong bool
		)
		if err := s.pool.QueryRow(ctx, `SELECT holder, generation, expires_at > now(), expires_at > now() + interval '30 minutes'
			FROM engine_lease WHERE id = 1`).Scan(&holder, &generation, &isLive, &isLong); err != nil {
			t.Fatal(err)
		}
		if holder != "a" || generation != 1 || isLive != live || isLong != long {
			t.Errorf("after the %s: holder %q, generation %d, live %v, for over 30 minutes %v; want a, 1, %v, %v",
				after, holder, generation, isLive, isLong, live, long)
		}
	}

	if gen, ok, err := l.AcquireLease(ctx, "a", 10*time.Minute); gen != 1 || !ok || err != nil {
		t.Fatalf("Acquire = %d, %v, %v; want 1, true, nil", gen, ok, err)
	}
	wantLease("acquire", true, false)
	if ok, err := l.RenewLease(ctx, "a", 1, time.Hour); !ok || err != nil {
		t.Fatalf("Renew = %v, %v; want true", ok, err)
	}
	wantLease("renew", true, true)
	if err := l.ReleaseLease(ctx, "a", 1); err != nil {
		t.Fatalf("Release: %v", err)
	}
	wantLease("release", false, false)
}

func TestLeaseRenew(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	gen, ok, err := s.AcquireLease(ctx, "a", time.Minute)
	if gen != 1 || !ok || err != nil {
		t.Fatalf("Acquire = %d, %v, %v", gen, ok, err)
	}
	if ok, err := s.RenewLease(ctx, "a", gen, time.Minute); !ok || err != nil {
		t.Fatalf("Renew by the holder = %v, %v; want true", ok, err)
	}
	if ok, err := s.RenewLease(ctx, "b", gen, time.Minute); ok || err != nil {
		t.Fatalf("Renew by another holder = %v, %v; want false", ok, err)
	}
	if ok, err := s.RenewLease(ctx, "a", 0, time.Minute); ok || err != nil {
		t.Fatalf("Renew with generation 0 = %v, %v; want false", ok, err)
	}
	if ok, err := s.RenewLease(ctx, "a", gen+1, time.Minute); ok || err != nil {
		t.Fatalf("Renew with another generation = %v, %v; want false", ok, err)
	}
}

// A renew that stalled in Postgres writes after a newer one, with an older
// now(). The short ttl gives it the earlier expiry that it would have.
func TestALateRenewDoesNotShortenTheLease(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	expiry := func() (at time.Time) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT expires_at FROM engine_lease WHERE id = 1`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	gen, ok, err := s.AcquireLease(ctx, "a", time.Minute)
	if gen != 1 || !ok || err != nil {
		t.Fatalf("Acquire = %d, %v, %v", gen, ok, err)
	}
	acquired := expiry()
	if ok, err := s.RenewLease(ctx, "a", gen, time.Hour); !ok || err != nil {
		t.Fatalf("Renew = %v, %v; want true", ok, err)
	}
	renewed := expiry()
	if !renewed.After(acquired) {
		t.Fatalf("a renew moved the expiry from %s to %s; want it later", acquired, renewed)
	}
	// Still true: the lease is theirs, so the term goes on.
	if ok, err := s.RenewLease(ctx, "a", gen, time.Minute); !ok || err != nil {
		t.Fatalf("late Renew = %v, %v; want true", ok, err)
	}
	if got := expiry(); !got.Equal(renewed) {
		t.Errorf("a late renew moved the expiry from %s to %s; want no change", renewed, got)
	}
}

func TestAnExpiredLeaseIsNotRenewed(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	gen, ok, err := s.AcquireLease(ctx, "a", 50*time.Millisecond)
	if gen != 1 || !ok || err != nil {
		t.Fatalf("Acquire = %d, %v, %v", gen, ok, err)
	}
	time.Sleep(100 * time.Millisecond)
	if ok, err := s.RenewLease(ctx, "a", gen, time.Minute); ok || err != nil {
		t.Fatalf("Renew of an expired lease = %v, %v; want false", ok, err)
	}
	if gen, ok, err := s.AcquireLease(ctx, "b", time.Minute); gen != 2 || !ok || err != nil {
		t.Fatalf("b Acquire after expiry = %d, %v, %v; want 2, true, nil", gen, ok, err)
	}
}

func TestReleaseByAnOldHolderChangesNothing(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if gen, ok, err := s.AcquireLease(ctx, "a", 50*time.Millisecond); gen != 1 || !ok || err != nil {
		t.Fatalf("a Acquire = %d, %v, %v", gen, ok, err)
	}
	time.Sleep(100 * time.Millisecond)
	if gen, ok, err := s.AcquireLease(ctx, "b", time.Minute); gen != 2 || !ok || err != nil {
		t.Fatalf("b Acquire = %d, %v, %v", gen, ok, err)
	}
	if err := s.ReleaseLease(ctx, "a", 1); err != nil {
		t.Fatalf("Release by an old holder: %v", err)
	}
	if ok, err := s.RenewLease(ctx, "b", 2, time.Minute); !ok || err != nil {
		t.Fatalf("Renew by b after a's release = %v, %v; want true", ok, err)
	}
}

// A pod that stops between the lock and the commit of AcquireLease. The test
// changes a package variable, so it is not parallel.
func TestAnAcquireThatFreezesBlocksNobody(t *testing.T) {
	a, b := twoStores(t)
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // only to end it
	was := fenceIdle
	fenceIdle = time.Second
	free, err := lockFreeLease(ctx, tx)
	fenceIdle = was // the Acquire below uses it too, and must not be ended
	if !free || err != nil {
		t.Fatalf("lockFreeLease = %v, %v; want true, nil", free, err)
	}

	// Less than the real fenceIdle, so only the short limit can free the row.
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if gen, ok, err := b.AcquireLease(soon, "b", time.Minute); gen != 1 || !ok || err != nil {
		t.Fatalf("b Acquire = %d, %v, %v; want 1, true, nil", gen, ok, err)
	}
	if err := tx.Commit(ctx); err == nil {
		t.Fatal("the commit of the frozen acquire worked")
	}
}

func TestManyAcquireOneWins(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	stores := [2]*Store{a, b}
	const n = 8
	var (
		wins, errs atomic.Int32
		start      = make(chan struct{})
		wg         sync.WaitGroup
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, ok, err := stores[i%2].AcquireLease(ctx, string(rune('a'+i)), time.Minute)
			if err != nil {
				errs.Add(1)
			}
			if ok {
				wins.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if errs.Load() != 0 {
		t.Fatalf("%d Acquire calls failed", errs.Load())
	}
	if wins.Load() != 1 {
		t.Fatalf("%d Acquire calls won; want exactly 1", wins.Load())
	}
}
