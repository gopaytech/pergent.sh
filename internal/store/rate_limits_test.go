package store

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countOK runs f 40 times at once, half of them on each store, and returns how
// many were allowed.
func countOK(t *testing.T, a, b *Store, f func(s *Store) (bool, error)) int {
	t.Helper()
	var (
		wg sync.WaitGroup
		n  atomic.Int32
	)
	for i := range 40 {
		s := a
		if i%2 == 1 {
			s = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := f(s)
			if err != nil {
				t.Error(err)
			}
			if ok {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	return int(n.Load())
}

// The attempts of all pods count together, also when they come at once. Only
// the clock of Postgres counts, so the test moves the stored times.
func TestLoginAttemptAcrossPods(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	const (
		client = "203.0.113.7"
		limit  = 20
		window = 5 * time.Minute
	)
	rows := func(want int) {
		t.Helper()
		var n int
		if err := a.pool.QueryRow(ctx, `SELECT count(*) FROM login_attempts WHERE client = $1`, client).Scan(&n); err != nil || n != want {
			t.Errorf("stored attempts = %d, %v; want %d", n, err, want)
		}
	}

	if n := countOK(t, a, b, func(s *Store) (bool, error) { return s.LoginAttempt(ctx, client, limit, window) }); n != limit {
		t.Fatalf("%d of 40 attempts at once were allowed, want %d", n, limit)
	}
	rows(limit)
	for _, s := range []*Store{a, b} {
		if ok, err := s.LoginAttempt(ctx, client, limit, window); ok || err != nil {
			t.Errorf("an attempt over the limit = %v, %v; want false, nil", ok, err)
		}
	}
	rows(limit) // a refused attempt is not counted
	if ok, err := b.LoginAttempt(ctx, "2001:db8::1", limit, window); !ok || err != nil {
		t.Errorf("another client = %v, %v; want true, nil", ok, err)
	}

	// One attempt leaves the window: there is room for one, and only one.
	if _, err := a.pool.Exec(ctx, `UPDATE login_attempts SET at = at - interval '5 minutes'
		WHERE ctid = (SELECT ctid FROM login_attempts WHERE client = $1 LIMIT 1)`, client); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.LoginAttempt(ctx, client, limit, window); !ok || err != nil {
		t.Errorf("after one left the window = %v, %v; want true, nil", ok, err)
	}
	if ok, err := a.LoginAttempt(ctx, client, limit, window); ok || err != nil {
		t.Errorf("a second one after one left the window = %v, %v; want false, nil", ok, err)
	}

	if _, err := a.pool.Exec(ctx, `UPDATE login_attempts SET at = at - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.LoginAttempt(ctx, client, limit, window); !ok || err != nil {
		t.Errorf("5 minutes later = %v, %v; want true, nil", ok, err)
	}
}

// An attempt over the limit does not wait for the lock of its client, so a flood
// does not hold the connections of the pool. One under the limit does wait.
func TestLoginAttemptOverTheLimitDoesNotWait(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	const full, free = "203.0.113.7", "203.0.113.8"
	if ok, err := a.LoginAttempt(ctx, full, 1, 5*time.Minute); !ok || err != nil {
		t.Fatalf("the first attempt = %v, %v; want true, nil", ok, err)
	}
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	for _, client := range []string{full, free} {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('login/' || $1::text, 0))`, client); err != nil {
			t.Fatal(err)
		}
	}

	// The lock is held until the commit below: one that waits gets the deadline.
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ok, err := a.LoginAttempt(short, full, 1, 5*time.Minute); ok || err != nil {
		t.Errorf("over the limit, with the lock held = %v, %v; want false, nil at once", ok, err)
	}

	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := a.LoginAttempt(ctx, free, 1, 5*time.Minute)
		done <- result{ok, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("under the limit, with the lock held = %v, %v; want it to wait", r.ok, r.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; !r.ok || r.err != nil {
		t.Errorf("under the limit, after the lock = %v, %v; want true, nil", r.ok, r.err)
	}
}

func TestPruneLoginAttempts(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO login_attempts (client, at) VALUES
		('203.0.113.7', now() - interval '5 minutes'), ('2001:db8::1', now() - interval '1 hour'),
		('203.0.113.7', now() - interval '4 minutes')`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneLoginAttempts(ctx, 5*time.Minute); n != 2 || err != nil {
		t.Errorf("PruneLoginAttempts = %d, %v; want 2, nil", n, err)
	}
	var left int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM login_attempts WHERE at > now() - interval '5 minutes'`).Scan(&left); err != nil || left != 1 {
		t.Errorf("new attempts left = %d, %v; want 1", left, err)
	}
	if n, err := s.PruneLoginAttempts(ctx, 5*time.Minute); n != 0 || err != nil {
		t.Errorf("a second PruneLoginAttempts = %d, %v; want 0, nil", n, err)
	}
}

func TestTakeAPIRequest(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	client := newAPIClient(t, a, "gateway")
	key := func(prefix string) int64 {
		t.Helper()
		return newAPIKey(t, a, client.ID, "key "+prefix, prefix).ID
	}
	allowed := func(what string, s *Store, id int64, perHour int) {
		t.Helper()
		if ok, wait, err := s.TakeAPIRequest(ctx, id, perHour); !ok || wait != 0 || err != nil {
			t.Fatalf("%s: TakeAPIRequest = %v, %v, %v; want true, 0, nil", what, ok, wait, err)
		}
	}
	// refused checks that the wait is at most longest, and less than a minute
	// shorter.
	refused := func(what string, s *Store, id int64, perHour int, longest time.Duration) time.Duration {
		t.Helper()
		ok, wait, err := s.TakeAPIRequest(ctx, id, perHour)
		if ok || err != nil || wait <= longest-time.Minute || wait > longest {
			t.Errorf("%s: TakeAPIRequest = %v, %v, %v; want refused for about %v", what, ok, wait, err, longest)
		}
		return wait
	}
	back := func(id int64, by string) {
		t.Helper()
		tag, err := a.pool.Exec(ctx, `UPDATE api_rate_limits SET full_at = full_at - $2::text::interval WHERE key_id = $1`, id, by)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the time: %v, %d rows", err, tag.RowsAffected())
		}
	}

	one := key("00000001")
	allowed("request 1", a, one, 3)
	allowed("request 2", b, one, 3)
	allowed("request 3", b, one, 3)
	wait := refused("request 4", a, one, 3, 20*time.Minute)
	// A refusal spends nothing.
	if again := refused("a second refusal", b, one, 3, 20*time.Minute); again > wait {
		t.Errorf("a second refusal waits %v, longer than the %v of the first", again, wait)
	}
	allowed("another key", a, key("00000002"), 3)

	back(one, "20 minutes")
	allowed("20 minutes later", b, one, 3)
	refused("20 minutes give one request, not two", a, one, 3, 20*time.Minute)

	// Quiet hours fill the allowance and no more.
	back(one, "5 hours")
	for range 3 {
		allowed("after quiet hours", a, one, 3)
	}
	refused("request 4 after quiet hours", b, one, 3, 20*time.Minute)

	zero := key("00000003")
	allowed("no limit set counts as 1", a, zero, 0)
	refused("the second request at 1 an hour", b, zero, 0, time.Hour)

	// A limit an admin lowers takes effect on the next request.
	lowered := key("00000004")
	allowed("at 60 an hour", a, lowered, 60)
	refused("lowered to 1 an hour", b, lowered, 1, time.Minute)

	// 40 at once, with 3 minutes for each request to come back.
	busy := key("00000005")
	if n := countOK(t, a, b, func(s *Store) (bool, error) {
		ok, _, err := s.TakeAPIRequest(ctx, busy, 20)
		return ok, err
	}); n != 20 {
		t.Errorf("%d of 40 requests at once were allowed, want 20", n)
	}

	// A key that is gone has no allowance.
	if ok, _, err := a.TakeAPIRequest(ctx, busy+1000, 3); ok || err == nil {
		t.Errorf("an unknown key = %v, %v; want an error", ok, err)
	}
	if _, _, err := a.DeleteAPIKey(ctx, client.ID, one); err != nil {
		t.Errorf("deleting a key that has a limit row: %v", err)
	}
}
