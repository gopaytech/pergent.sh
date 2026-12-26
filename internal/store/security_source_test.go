package store

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// One source download of a scan runs at a time and a scan gets 3 of them, on
// all pods together. Only the clock of Postgres counts, so the test moves the
// stored time. A hold here is an hour, so a slow machine can't end one.
func TestTakeSecuritySourceAcrossPods(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	const tries, hold = 3, time.Hour
	take := func(what string, s *Store, id, holder string, want bool) {
		t.Helper()
		if ok, err := s.TakeSecuritySource(ctx, id, holder, tries, hold); ok != want || err != nil {
			t.Fatalf("%s: TakeSecuritySource = %v, %v; want %v, nil", what, ok, err, want)
		}
	}
	keep := func(what string, s *Store, id, holder string, hold time.Duration, want bool) {
		t.Helper()
		if ok, err := s.KeepSecuritySource(ctx, id, holder, hold); ok != want || err != nil {
			t.Errorf("%s: KeepSecuritySource = %v, %v; want %v, nil", what, ok, err, want)
		}
	}
	end := func(s *Store, id, holder string) {
		t.Helper()
		if err := s.EndSecuritySource(ctx, id, holder); err != nil {
			t.Fatalf("EndSecuritySource: %v", err)
		}
	}
	// row checks what is stored. left is about how long the hold still lasts,
	// 0 for none.
	row := func(what, id string, wantTries int, wantHolder string, wantLeft time.Duration) {
		t.Helper()
		var (
			n      int
			holder string
			left   *float64
		)
		if err := a.pool.QueryRow(ctx, `SELECT source_tries, source_holder, extract(epoch FROM source_until - clock_timestamp())::float8
			FROM security_scans WHERE id = $1::uuid`, id).Scan(&n, &holder, &left); err != nil {
			t.Fatal(err)
		}
		if n != wantTries || holder != wantHolder || (left != nil) != (wantLeft != 0) {
			t.Errorf("%s: stored %d tries, holder %q, a time %v; want %d, %q, %v", what, n, holder, left != nil,
				wantTries, wantHolder, wantLeft != 0)
			return
		}
		if left == nil {
			return
		}
		if d := time.Duration(*left * float64(time.Second)); d > wantLeft || d < wantLeft-10*time.Minute {
			t.Errorf("%s: the hold lasts %v more; want about %v", what, d, wantLeft)
		}
	}
	// podDied moves the end of the hold into the past.
	podDied := func(id string) {
		t.Helper()
		tag, err := a.pool.Exec(ctx, `UPDATE security_scans SET source_until = source_until - interval '5 hours' WHERE id = $1::uuid`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the time: %v, %d rows", err, tag.RowsAffected())
		}
	}

	api := newSecRepo(a, "acme/api")
	scan := api.start(t).ID

	// 10 at once, half of them on each pod.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		won  []string
		pods = []*Store{a, b}
	)
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			holder := fmt.Sprintf("holder-%d", i)
			ok, err := pods[i%2].TakeSecuritySource(ctx, scan, holder, tries, hold)
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				won = append(won, holder)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatalf("%d of 10 downloads at once were allowed (%q); want 1", len(won), won)
	}
	first := won[0]
	row("after 10 at once", scan, 1, first, hold)

	// Only its holder keeps it or ends it.
	keep("another holder", b, scan, "other", 3*hold, false)
	end(b, scan, "other")
	row("after another holder", scan, 1, first, hold)
	take("while one runs", b, scan, "second", false)
	keep("its holder", b, scan, first, 3*hold, true)
	row("after a keep", scan, 1, first, 3*hold)
	end(a, scan, first)
	row("after its end", scan, 1, "", 0)
	keep("a hold that ended", a, scan, first, hold, false)
	take("after the end", b, scan, "second", true)

	// The pod of the second one died: the next one comes in, and the old
	// holder has nothing to keep or to end.
	podDied(scan)
	take("after the pod died", a, scan, "third", true)
	keep("the holder before", b, scan, "second", 3*hold, false)
	end(b, scan, "second")
	row("after the holder before", scan, 3, "third", hold)

	// A hold that is over and that nobody took is kept again.
	podDied(scan)
	keep("late, and nobody took it", a, scan, "third", hold, true)
	row("kept late", scan, 3, "third", hold)

	// The tries are used up.
	end(a, scan, "third")
	row("after 3 downloads", scan, 3, "", 0)
	take("a 4th download", a, scan, "fourth", false)
	take("a 4th download on the other pod", b, scan, "fourth", false)

	// Another scan has its own count. Its end does not cut the download, but no
	// other one starts.
	web := newSecRepo(a, "acme/web").start(t).ID
	take("another scan", b, web, "w", true)
	if _, err := a.pool.Exec(ctx, `UPDATE security_scans SET state = 'complete' WHERE id = $1::uuid`, web); err != nil {
		t.Fatal(err)
	}
	keep("a scan that ended", b, web, "w", hold, true)
	end(b, web, "w")
	take("a scan that ended", b, web, "w2", false)
	row("a scan that ended", web, 1, "", 0)

	queued := queueSecurity(t, a, scanRequest("main", "acme/queued"), t0).ID
	take("a queued scan", a, queued, "q", false)
	for _, id := range []string{"00000000-0000-4000-8000-000000000001", "not-a-scan"} {
		take("no such scan "+id, a, id, "n", false)
		keep("no such scan "+id, a, id, "n", hold, false)
		end(a, id, "n")
	}
}
