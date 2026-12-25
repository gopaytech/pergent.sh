package store

import (
	"testing"
	"time"
)

// Only the clock of Postgres counts, so the test moves the stored time and not a
// clock.
func TestReconciledAgo(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	now, err := s.Now(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := now.Add(-time.Minute)
	set := func(setup string) {
		t.Helper()
		if err := s.SetReconciled(ctx, setup); err != nil {
			t.Fatalf("SetReconciled(%s): %v", setup, err)
		}
	}
	move := func(finishedAt string) {
		t.Helper()
		tag, err := s.pool.Exec(ctx, `UPDATE last_reconcile SET finished_at = `+finishedAt)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the time: %v, %d rows", err, tag.RowsAffected())
		}
	}
	// want checks that the last reconcile was at least ago, and less than 5
	// seconds more.
	want := func(what, setup string, since time.Time, ago time.Duration) {
		t.Helper()
		got, ok, err := s.ReconciledAgo(ctx, setup, since)
		if err != nil || !ok || got < ago || got > ago+5*time.Second {
			t.Errorf("%s: ReconciledAgo = %v, %v, %v; want about %v, true, nil", what, got, ok, err, ago)
		}
	}
	wantNone := func(what, setup string, since time.Time) {
		t.Helper()
		if got, ok, err := s.ReconciledAgo(ctx, setup, since); err != nil || ok || got != 0 {
			t.Errorf("%s: ReconciledAgo = %v, %v, %v; want 0, false, nil", what, got, ok, err)
		}
	}

	wantNone("no reconcile yet", "a", time.Time{})

	set("a")
	want("just now", "a", before, 0)
	want("a zero since", "a", time.Time{}, 0)
	wantNone("another setup", "b", before)
	after, err := s.Now(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantNone("a process that started after it", "a", after)

	move(`clock_timestamp() - interval '30 minutes'`)
	want("30 minutes ago", "a", now.Add(-time.Hour), 30*time.Minute)
	wantNone("30 minutes ago, before the start", "a", before)

	// The clock of Postgres stepped back.
	move(`clock_timestamp() + interval '30 minutes'`)
	wantNone("in the future", "a", before)

	set("b")
	want("the new setup", "b", before, 0)
	wantNone("the setup before", "a", before)
}
