package store

import (
	"testing"
	"time"
)

// missed is a listed change of mr1 at head on main, listed at listedAt,
// created an hour after the project's review_from and not a draft.
func missed(head string, listedAt time.Time) MissedPush {
	return MissedPush{
		MR: mr1, ProjectPath: "acme/widgets", Head: head, Target: "main",
		CreatedAt: t0.Add(time.Hour), ListedAt: listedAt, ReviewFrom: t0,
	}
}

func queueMissed(t *testing.T, s *Store, m MissedPush) (MissedOutcome, string) {
	t.Helper()
	out, id, err := s.QueueMissedPush(ctx, m)
	if err != nil {
		t.Fatalf("QueueMissedPush(%s): %v", m.Head, err)
	}
	return out, id
}

// sweepFlags reads the columns a sweep's run is told apart by.
func sweepFlags(t *testing.T, s *Store, id string) (foundBySweep bool, trigger string) {
	t.Helper()
	if err := s.pool.QueryRow(ctx, `SELECT found_by_sweep, trigger FROM runs WHERE id = $1::uuid`, id).
		Scan(&foundBySweep, &trigger); err != nil {
		t.Fatalf("read run %s: %v", id, err)
	}
	return foundBySweep, trigger
}

// redecide reads whether the run is flagged to be decided again after the
// publish under way.
func redecide(t *testing.T, s *Store, id string) bool {
	t.Helper()
	var v bool
	if err := s.pool.QueryRow(ctx, `SELECT redecide FROM runs WHERE id = $1::uuid`, id).Scan(&v); err != nil {
		t.Fatalf("read run %s: %v", id, err)
	}
	return v
}

func countRuns(t *testing.T, s *Store, mr MRKey) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM runs WHERE instance = $1 AND project_id = $2 AND mr_iid = $3`,
		mr.Instance, mr.ProjectID, mr.IID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// after is a listing time after the run was created, so no run of the merge
// request is newer than the list.
func after(t *testing.T, s *Store, id string) time.Time {
	t.Helper()
	return getRun(t, s, id).CreatedAt.Add(time.Second)
}

// A draft's review was published as "not approved: draft" and the change is
// no longer a draft, but the webhook for "marked ready" was lost: the review
// is decided again, once.
func TestQueueMissedPushRepublishesOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	id := reported(t, s, mr1, "A", `{"status":"completed"}`)
	if err := s.MarkPublished(ctx, id, RunDecision{Outcome: OutcomeDraft, Status: "success"}); err != nil {
		t.Fatal(err)
	}
	m := missed("A", after(t, s, id))

	if out, newID := queueMissed(t, s, m); out != MissedRepublished || newID != "" {
		t.Fatalf("QueueMissedPush = %v, %q; want republished and no new run", out, newID)
	}
	if r := getRun(t, s, id); r.State != Reported || r.Outcome != OutcomeDraft || redecide(t, s, id) {
		t.Fatalf("run = state %s, outcome %s, redecide %v; want reported, draft, no redecide", r.State, r.Outcome, redecide(t, s, id))
	}

	// The next sweep runs before the review is published again: the run is
	// reported, so nothing more is asked of it.
	if out, _ := queueMissed(t, s, m); out != MissedNone {
		t.Errorf("second QueueMissedPush = %v; want none", out)
	}
	if r := getRun(t, s, id); r.State != Reported || redecide(t, s, id) {
		t.Errorf("run = state %s, redecide %v; want reported, no redecide", r.State, redecide(t, s, id))
	}

	// Published again, approved: nothing to do.
	if err := s.MarkPublished(ctx, id, RunDecision{Outcome: OutcomeApproved, Status: "success", Approved: true}); err != nil {
		t.Fatal(err)
	}
	if out, _ := queueMissed(t, s, m); out != MissedNone {
		t.Errorf("QueueMissedPush after the approval = %v; want none", out)
	}
	if r := getRun(t, s, id); r.State != Published || countRuns(t, s, mr1) != 1 {
		t.Errorf("run = state %s, %d runs; want published, 1 run", r.State, countRuns(t, s, mr1))
	}
}

// The newest run is already for the listed head and target: the review is
// there, whatever its state, and a draft review of a change that is still a
// draft stays as it is.
func TestQueueMissedPushSameHead(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T, s *Store) (id string, draft bool){
		"queued": func(t *testing.T, s *Store) (string, bool) { return enqueue(t, s, mr1, "A"), false },
		"published": func(t *testing.T, s *Store) (string, bool) {
			return published(t, s, mr1, "A", "main"), false
		},
		"draft review of a draft": func(t *testing.T, s *Store) (string, bool) {
			id := reported(t, s, mr1, "A", `{"status":"completed"}`)
			if err := s.MarkPublished(ctx, id, RunDecision{Outcome: OutcomeDraft, Status: "success"}); err != nil {
				t.Fatal(err)
			}
			return id, true
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			id, draft := setup(t, s)
			before := getRun(t, s, id)
			m := missed("A", after(t, s, id))
			m.Draft = draft
			if out, newID := queueMissed(t, s, m); out != MissedNone || newID != "" {
				t.Errorf("QueueMissedPush = %v, %q; want none", out, newID)
			}
			if r := getRun(t, s, id); r.State != before.State || countRuns(t, s, mr1) != 1 {
				t.Errorf("run = state %s, %d runs; want %s, 1 run", r.State, countRuns(t, s, mr1), before.State)
			}
		})
	}
}

// A webhook for head Y came while the sweep ran (the list still showed head
// X): the sweep doesn't supersede the newer run with one of X.
func TestQueueMissedPushYieldsToALaterRun(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	y := enqueue(t, s, mr1, "Y")
	listed := getRun(t, s, y).CreatedAt.Add(-time.Second)

	if out, id := queueMissed(t, s, missed("X", listed)); out != MissedNone || id != "" {
		t.Errorf("QueueMissedPush = %v, %q; want none", out, id)
	}
	if r := getRun(t, s, y); r.State != Queued || countRuns(t, s, mr1) != 1 {
		t.Errorf("run of Y = %s, %d runs; want queued, 1 run", r.State, countRuns(t, s, mr1))
	}
}

// A change with no review that was created before the project's review_from
// is old: the sweep leaves it alone. One created after it is queued as a push
// that the sweep found. A change with a review is not old, whenever it was
// created.
func TestQueueMissedPushOldChange(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	reviewFrom := t0.Add(24 * time.Hour)

	// The old change of mr2 has a review of head A, so a lost push of B is
	// queued.
	old := published(t, s, mr2, "A", "main")
	m := missed("B", after(t, s, old))
	m.MR, m.ReviewFrom, m.CreatedAt = mr2, reviewFrom, reviewFrom.Add(-time.Hour)
	if out, id := queueMissed(t, s, m); out != MissedQueued || id == "" {
		t.Errorf("QueueMissedPush of an old change with a review = %v, %q; want queued", out, id)
	}

	// mr1 has no run at all.
	m = missed("A", time.Now().Add(time.Hour))
	m.ReviewFrom = reviewFrom
	m.CreatedAt = reviewFrom.Add(-time.Hour)
	if out, id := queueMissed(t, s, m); out != MissedNone || id != "" {
		t.Fatalf("QueueMissedPush of an old change = %v, %q; want none", out, id)
	}
	if n := countRuns(t, s, mr1); n != 0 {
		t.Fatalf("%d runs; want none", n)
	}

	m.CreatedAt = reviewFrom.Add(time.Hour)
	out, id := queueMissed(t, s, m)
	if out != MissedQueued || id == "" {
		t.Fatalf("QueueMissedPush of a new change = %v, %q; want queued", out, id)
	}
	r := getRun(t, s, id)
	if r.State != Queued || r.HeadSHA != "A" || r.TargetBranch != "main" || r.ProjectPath != "acme/widgets" {
		t.Errorf("run = %+v", r)
	}
	if found, trigger := sweepFlags(t, s, id); !found || trigger != TriggerPush {
		t.Errorf("run found_by_sweep = %v, trigger = %q; want true, push", found, trigger)
	}
}

// The sweep sees head Z while the run of head X is queued: as a push does, the
// run of X is superseded and one of Z is queued. Only the run of Z is marked
// as the sweep's.
func TestQueueMissedPushSupersedesTheOldHead(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	x := enqueue(t, s, mr1, "X")

	out, z := queueMissed(t, s, missed("Z", after(t, s, x)))
	if out != MissedQueued || z == "" || z == x {
		t.Fatalf("QueueMissedPush = %v, %q; want a new queued run", out, z)
	}
	if r := getRun(t, s, x); r.State != Superseded {
		t.Errorf("run of X = %s, want superseded", r.State)
	}
	if r := getRun(t, s, z); r.State != Queued || r.HeadSHA != "Z" || r.Trigger != TriggerPush {
		t.Errorf("run of Z = %s %s %s; want queued Z push", r.State, r.HeadSHA, r.Trigger)
	}
	if found, _ := sweepFlags(t, s, x); found {
		t.Error("the webhook's run of X is marked found_by_sweep")
	}
	if found, _ := sweepFlags(t, s, z); !found {
		t.Error("the sweep's run of Z is not marked found_by_sweep")
	}
}

// The runs the sweep queued are counted by instance, superseded or not; the
// webhook's runs are not.
func TestMetricsTotalsMissedPushes(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	x := enqueue(t, s, mr1, "X")
	if out, _ := queueMissed(t, s, missed("Y", after(t, s, x))); out != MissedQueued {
		t.Fatalf("QueueMissedPush(Y) = %v; want queued", out)
	}
	y := getRunOfHead(t, s, "Y")
	if out, _ := queueMissed(t, s, missed("Z", after(t, s, y))); out != MissedQueued {
		t.Fatalf("QueueMissedPush(Z) = %v; want queued", out)
	}
	enqueue(t, s, mr2, "A")

	got, err := s.MetricsTotals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.MissedPushes) != 1 || got.MissedPushes[0] != (MissedPushTotal{Instance: mr1.Instance, Count: 2}) {
		t.Errorf("MissedPushes = %+v; want 2 for %s", got.MissedPushes, mr1.Instance)
	}
}

// Now is the database's clock at the call, not the start of a transaction: a
// run created after it is never older, and a second read is never earlier.
// The missed-push check compares runs' created_at with it.
func TestNowIsTheDatabaseClock(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	before, err := s.Now(ctx)
	if err != nil {
		t.Fatalf("Now: %v", err)
	}
	created := getRun(t, s, enqueue(t, s, mr1, "A")).CreatedAt
	later, err := s.Now(ctx)
	if err != nil {
		t.Fatalf("Now: %v", err)
	}
	if created.Before(before) || later.Before(created) {
		t.Errorf("Now = %v, then a run created at %v, then Now = %v; want them in that order", before, created, later)
	}
	if d := time.Since(before); d < -time.Minute || d > time.Minute {
		t.Errorf("Now = %v, %v away from the test's clock; want the time of the call", before, d)
	}
}
