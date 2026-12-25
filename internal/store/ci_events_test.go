package store

import (
	"testing"
	"time"
)

// addCIEvent reports ev, as a webhook does.
func addCIEvent(t *testing.T, s *Store, ev CIEvent) {
	t.Helper()
	if err := s.AddCIEvent(ctx, ev); err != nil {
		t.Fatalf("AddCIEvent(%+v): %v", ev, err)
	}
}

// wantNextCIEvent fails the test unless the next due event is want.
func wantNextCIEvent(t *testing.T, s *Store, want CIEvent) {
	t.Helper()
	if got, found, err := s.NextCIEvent(ctx); err != nil || !found || got != want {
		t.Fatalf("NextCIEvent = %+v, %v, %v; want %+v", got, found, err, want)
	}
}

// wantNoCIEvent fails the test when an event is due.
func wantNoCIEvent(t *testing.T, s *Store) {
	t.Helper()
	if got, found, err := s.NextCIEvent(ctx); err != nil || found {
		t.Fatalf("NextCIEvent = %+v, %v, %v; want none", got, found, err)
	}
}

// ciEventRows counts the stored events, due or not.
func ciEventRows(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ci_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCIEventIsMergedAndFinished(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	addCIEvent(t, s, CIEvent{Instance: "main", Project: "Acme/Widgets", Head: "abc"})
	addCIEvent(t, s, CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc"})
	ev := CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc", Seq: 2}
	wantNextCIEvent(t, s, ev)
	if n := ciEventRows(t, s); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}

	if err := s.FinishCIEvent(ctx, ev); err != nil {
		t.Fatalf("FinishCIEvent: %v", err)
	}
	wantNoCIEvent(t, s)
}

// The event that waits the longest comes first, and finishing it leaves the
// others: another head, a merge request, and the same head on another instance.
func TestCIEventsAreTakenInOrder(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	events := []CIEvent{
		{Instance: "main", Project: "acme/widgets", Head: "b"},
		{Instance: "main", Project: "acme/widgets", Head: "a"},
		{Instance: "main", Project: "acme/widgets", IID: 3},
		{Instance: "gh", Project: "acme/widgets", Head: "a"},
	}
	for _, ev := range events {
		addCIEvent(t, s, ev)
	}
	for _, ev := range events {
		ev.Seq = 1
		wantNextCIEvent(t, s, ev)
		if err := s.FinishCIEvent(ctx, ev); err != nil {
			t.Fatalf("FinishCIEvent: %v", err)
		}
	}
	wantNoCIEvent(t, s)
}

// An event that a webhook reports again during its check is checked again,
// whatever the check gave.
func TestCIEventThatCameAgainStays(t *testing.T) {
	t.Parallel()
	for name, settle := range map[string]func(s *Store, ev CIEvent) (bool, error){
		"finish": func(s *Store, ev CIEvent) (bool, error) { return false, s.FinishCIEvent(ctx, ev) },
		"retry":  func(s *Store, ev CIEvent) (bool, error) { return s.RetryCIEvent(ctx, ev, time.Hour, 6) },
		// The last try of the old one is not the last one of the new one.
		"last try": func(s *Store, ev CIEvent) (bool, error) { return s.RetryCIEvent(ctx, ev, time.Hour, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			ev := CIEvent{Instance: "main", Project: "acme/widgets", IID: 3, Seq: 1}
			addCIEvent(t, s, ev)
			wantNextCIEvent(t, s, ev)
			addCIEvent(t, s, ev)

			if givenUp, err := settle(s, ev); err != nil || givenUp {
				t.Fatalf("settle = %v, %v; want false and no error", givenUp, err)
			}

			ev.Seq = 2
			wantNextCIEvent(t, s, ev)
		})
	}
}

func TestCIEventIsRetriedLaterAndGivenUp(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ev := CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc", Seq: 1}
	addCIEvent(t, s, ev)
	retry := func(after time.Duration, want bool) {
		t.Helper()
		if givenUp, err := s.RetryCIEvent(ctx, ev, after, 3); err != nil || givenUp != want {
			t.Fatalf("RetryCIEvent = %v, %v; want %v", givenUp, err, want)
		}
	}

	retry(time.Hour, false)
	wantNoCIEvent(t, s)
	if n := ciEventRows(t, s); n != 1 {
		t.Fatalf("%d rows while the event waits, want 1", n)
	}
	retry(0, false)
	ev.Tries = 2
	wantNextCIEvent(t, s, ev)
	retry(0, true)
	if n := ciEventRows(t, s); n != 0 {
		t.Fatalf("%d rows after the last try, want 0", n)
	}
}

// A new report makes an event that waits due at once, with all its tries.
func TestCIEventThatWaitsIsDueWhenItComesAgain(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ev := CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc", Seq: 1}
	addCIEvent(t, s, ev)
	if _, err := s.RetryCIEvent(ctx, ev, time.Hour, 6); err != nil {
		t.Fatal(err)
	}
	wantNoCIEvent(t, s)

	addCIEvent(t, s, ev)

	ev.Seq = 2
	wantNextCIEvent(t, s, ev)
}

// Events of an instance that is not connected wait with all their tries. Those
// of the other instances, and one that comes later, are due.
func TestPostponeCIEventsCountsNoTry(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, ev := range []CIEvent{
		{Instance: "lab", Project: "acme/widgets", Head: "a"},
		{Instance: "lab", Project: "acme/widgets", IID: 3},
		{Instance: "main", Project: "acme/widgets", Head: "a"},
	} {
		addCIEvent(t, s, ev)
	}

	if err := s.PostponeCIEvents(ctx, "lab", time.Hour); err != nil {
		t.Fatalf("PostponeCIEvents: %v", err)
	}

	main := CIEvent{Instance: "main", Project: "acme/widgets", Head: "a", Seq: 1}
	wantNextCIEvent(t, s, main)
	if err := s.FinishCIEvent(ctx, main); err != nil {
		t.Fatal(err)
	}
	wantNoCIEvent(t, s)
	if n := ciEventRows(t, s); n != 2 {
		t.Fatalf("%d rows while lab's events wait, want 2", n)
	}

	addCIEvent(t, s, CIEvent{Instance: "lab", Project: "acme/widgets", Head: "a"})
	wantNextCIEvent(t, s, CIEvent{Instance: "lab", Project: "acme/widgets", Head: "a", Seq: 2})
}

// Nothing would ever check the events of an instance that is removed.
func TestDeleteInstanceDataDeletesItsCIEvents(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, inst := range []string{"lab", "main"} {
		addCIEvent(t, s, CIEvent{Instance: inst, Project: "acme/widgets", Head: "a"})
	}

	if err := s.DeleteInstanceData(ctx, "lab"); err != nil {
		t.Fatal(err)
	}

	if n := ciEventRows(t, s); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
	wantNextCIEvent(t, s, CIEvent{Instance: "main", Project: "acme/widgets", Head: "a", Seq: 1})
}

func TestAddCIEventSendsTheSignal(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)
	addCIEvent(t, s, CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc"})
	wantHeard(t, heard, Signal{Kind: SignalCI})
}
