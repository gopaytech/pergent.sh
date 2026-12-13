package store

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func testActor(name string) ActorRun {
	return ActorRun{Name: name, Kind: "review", TokenHash: hash("tok-" + name), Address: "api.example.svc:443", Atespace: "team"}
}

func openActor(t *testing.T, s *Store, a ActorRun, now time.Time) {
	t.Helper()
	if err := s.OpenActor(ctx, a, now); err != nil {
		t.Fatalf("OpenActor(%s): %v", a.Name, err)
	}
}

// actorClosedAt reads closed_at straight from the table.
func actorClosedAt(t *testing.T, s *Store, name string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT closed_at FROM actor_runs WHERE name = $1`, name).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestActorOpenStatusClose(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := testActor("job-1")
	openActor(t, s, a, t0)

	t.Run("open", func(t *testing.T) {
		got, found, err := s.ActorRun(ctx, "job-1")
		if err != nil || !found {
			t.Fatalf("ActorRun = %+v, %v, %v", got, found, err)
		}
		if got.Name != a.Name || got.Kind != "review" || got.Address != a.Address || got.Atespace != a.Atespace ||
			!bytes.Equal(got.TokenHash, a.TokenHash) || got.Closed {
			t.Errorf("ActorRun = %+v, want %+v open", got, a)
		}
		if _, found, err := s.ActorRun(ctx, "nobody"); err != nil || found {
			t.Errorf("ActorRun(nobody) found = %v, %v; want not found", found, err)
		}
	})
	t.Run("a bad actor is refused", func(t *testing.T) {
		if err := s.OpenActor(ctx, ActorRun{Kind: "review", TokenHash: hash("x")}, t0); err == nil {
			t.Error("OpenActor with no name = nil, want an error")
		}
		if err := s.OpenActor(ctx, ActorRun{Name: "job-x", Kind: "review"}, t0); err == nil {
			t.Error("OpenActor with no token hash = nil, want an error")
		}
		if err := s.OpenActor(ctx, ActorRun{Name: "job-x", Kind: "other", TokenHash: hash("x")}, t0); err == nil {
			t.Error("OpenActor with a bad kind = nil, want an error")
		}
		if _, found, _ := s.ActorRun(ctx, "job-x"); found {
			t.Error("a refused actor was stored")
		}
	})
	t.Run("no status yet", func(t *testing.T) {
		got, err := s.ActorStatuses(ctx, "job-1")
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("ActorStatuses = %v, %v; want an empty map", got, err)
		}
	})
	t.Run("put and read", func(t *testing.T) {
		if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "bundle", ExitCode: 0, LogTail: "ok", UpdatedAt: t0.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "checkout", ExitCode: 2, LogTail: "boom", UpdatedAt: t0.Add(2 * time.Second)}); err != nil {
			t.Fatal(err)
		}
		// The same step again changes nothing, and gives back the first.
		first, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "checkout", ExitCode: 0, LogTail: "fixed", UpdatedAt: t0.Add(3 * time.Second)})
		if err != nil || first.Step != "checkout" || first.ExitCode != 2 || first.LogTail != "boom" || !first.UpdatedAt.Equal(t0.Add(2*time.Second)) {
			t.Errorf("a second checkout = %+v, %v; want the first one", first, err)
		}
		got, err := s.ActorStatuses(ctx, "job-1")
		if err != nil || len(got) != 2 {
			t.Fatalf("ActorStatuses = %v, %v; want 2 steps", got, err)
		}
		if c := got["checkout"]; c.ExitCode != 2 || c.LogTail != "boom" || !c.UpdatedAt.Equal(t0.Add(2*time.Second)) || c.Step != "checkout" {
			t.Errorf("checkout = %+v", c)
		}
		if b := got["bundle"]; b.LogTail != "ok" || b.Step != "bundle" {
			t.Errorf("bundle = %+v", b)
		}
	})
	t.Run("a log tail with NUL and a cut character is cleaned", func(t *testing.T) {
		tail := "a\x00b\xe2\x82" // a NUL byte, then the first 2 bytes of a 3-byte character
		put, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "exit", ExitCode: 1, LogTail: tail, UpdatedAt: t0.Add(4 * time.Second)})
		if err != nil || put.LogTail != "ab\uFFFD" || put.ExitCode != 1 {
			t.Fatalf("PutActorStatus = %+v, %v; want the tail cleaned and stored", put, err)
		}
		got, err := s.ActorStatuses(ctx, "job-1")
		if err != nil || got["exit"].LogTail != "ab\uFFFD" {
			t.Errorf("exit = %+v, %v; want tail %q", got["exit"], err, "ab\uFFFD")
		}
		// Put the step back to what the later subtests expect: a closed actor
		// keeps its statuses, so remove this one.
		if _, err := s.pool.Exec(ctx, `DELETE FROM actor_status WHERE name = 'job-1' AND step = 'exit'`); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a bad step is refused", func(t *testing.T) {
		if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "review", UpdatedAt: t0}); err == nil {
			t.Error("PutActorStatus with an unknown step = nil, want an error")
		}
	})
	t.Run("an unknown actor is not a closed one", func(t *testing.T) {
		_, err := s.PutActorStatus(ctx, "nobody", hash("x"), ActorStatus{Step: "bundle", UpdatedAt: t0})
		if !errors.Is(err, ErrActorUnknown) || errors.Is(err, ErrActorClosed) {
			t.Errorf("PutActorStatus(nobody) = %v, want ErrActorUnknown only", err)
		}
	})
	t.Run("close", func(t *testing.T) {
		if err := s.CloseActor(ctx, "job-1", t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		// A second close keeps the first time; an unknown name is no error.
		if err := s.CloseActor(ctx, "job-1", t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseActor(ctx, "nobody", t0); err != nil {
			t.Fatal(err)
		}
		if at := actorClosedAt(t, s, "job-1"); at == nil || !at.Equal(t0.Add(time.Minute)) {
			t.Errorf("closed_at = %v, want the first close", at)
		}
		got, _, err := s.ActorRun(ctx, "job-1")
		if err != nil || !got.Closed {
			t.Errorf("ActorRun after close = %+v, %v; want Closed", got, err)
		}
		_, err = s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "exit", ExitCode: 1, LogTail: "late", UpdatedAt: t0.Add(2 * time.Minute)})
		if !errors.Is(err, ErrActorClosed) {
			t.Errorf("PutActorStatus after close = %v, want ErrActorClosed", err)
		}
		// Also for a step that is stored: a closed actor gets no answer.
		if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "checkout", UpdatedAt: t0.Add(2 * time.Minute)}); !errors.Is(err, ErrActorClosed) {
			t.Errorf("a second checkout after close = %v, want ErrActorClosed", err)
		}
		st, err := s.ActorStatuses(ctx, "job-1")
		if err != nil || len(st) != 2 || st["exit"].Step != "" {
			t.Errorf("statuses after a refused put = %v, %v; want the 2 old ones", st, err)
		}
	})
}

// An open actor is never replaced. Once it is closed, a launch again with the
// same name is a new actor: every field is replaced, the old statuses are gone
// and it takes status again.
func TestActorReopen(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	openActor(t, s, testActor("job-1"), t0)
	if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "bundle", LogTail: "old", UpdatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	// While it is open the name is taken, and nothing of it changes.
	other := ActorRun{Name: "job-1", Kind: "security", TokenHash: hash("other"), Address: "x.example.svc:443", Atespace: "x"}
	if err := s.OpenActor(ctx, other, t0.Add(time.Second)); !errors.Is(err, ErrActorOpen) {
		t.Fatalf("OpenActor of an open actor = %v, want ErrActorOpen", err)
	}
	if got, _, err := s.ActorRun(ctx, "job-1"); err != nil || got.Closed || got.Kind != "review" || got.Atespace != "team" ||
		!bytes.Equal(got.TokenHash, hash("tok-job-1")) {
		t.Errorf("ActorRun after a refused open = %+v, %v; want the first one", got, err)
	}
	if st, err := s.ActorStatuses(ctx, "job-1"); err != nil || len(st) != 1 || st["bundle"].LogTail != "old" {
		t.Errorf("statuses after a refused open = %v, %v; want the old one", st, err)
	}
	if err := s.CloseActor(ctx, "job-1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	again := ActorRun{Name: "job-1", Kind: "security", TokenHash: hash("new"), Address: "other.example.svc:443", Atespace: "other"}
	later := t0.Add(time.Hour)
	openActor(t, s, again, later)

	got, found, err := s.ActorRun(ctx, "job-1")
	if err != nil || !found || got.Closed || got.Kind != "security" || got.Address != again.Address ||
		got.Atespace != "other" || !bytes.Equal(got.TokenHash, hash("new")) {
		t.Fatalf("ActorRun = %+v, %v, %v; want the new fields, open", got, found, err)
	}
	var created time.Time
	if err := s.pool.QueryRow(ctx, `SELECT created_at FROM actor_runs WHERE name = 'job-1'`).Scan(&created); err != nil || !created.Equal(later) {
		t.Errorf("created_at = %v, %v; want %v", created, err, later)
	}
	if st, err := s.ActorStatuses(ctx, "job-1"); err != nil || len(st) != 0 {
		t.Errorf("statuses after a reopen = %v, %v; want none", st, err)
	}
	// A status of the old actor, with the old hash, is refused and writes nothing.
	if _, err := s.PutActorStatus(ctx, "job-1", hash("tok-job-1"), ActorStatus{Step: "bundle", LogTail: "stale", UpdatedAt: later}); !errors.Is(err, ErrActorClosed) {
		t.Errorf("PutActorStatus with the old hash = %v, want ErrActorClosed", err)
	}
	if st, err := s.ActorStatuses(ctx, "job-1"); err != nil || len(st) != 0 {
		t.Errorf("statuses after a stale put = %v, %v; want none", st, err)
	}
	if _, err := s.PutActorStatus(ctx, "job-1", hash("new"), ActorStatus{Step: "bundle", LogTail: "new", UpdatedAt: later}); err != nil {
		t.Errorf("PutActorStatus after a reopen = %v", err)
	}
}

// Many launches of one name at the same time: one gets it.
func TestActorOpenRace(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	closed := testActor("job-closed")
	openActor(t, s, closed, t0)
	if err := s.CloseActor(ctx, closed.Name, t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"job-new", closed.Name} {
		const callers = 8
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a := testActor(name)
				a.TokenHash = hash(fmt.Sprint("caller-", i))
				errs[i] = s.OpenActor(ctx, a, t0.Add(time.Minute))
			}()
		}
		wg.Wait()
		winner := -1
		for i, err := range errs {
			switch {
			case err == nil && winner < 0:
				winner = i
			case err == nil:
				t.Errorf("%s: callers %d and %d both got the name", name, winner, i)
			case !errors.Is(err, ErrActorOpen):
				t.Errorf("%s: caller %d: %v, want ErrActorOpen", name, i, err)
			}
		}
		if winner < 0 {
			t.Errorf("%s: nobody got the name", name)
			continue
		}
		if got, _, err := s.ActorRun(ctx, name); err != nil || got.Closed || !bytes.Equal(got.TokenHash, hash(fmt.Sprint("caller-", winner))) {
			t.Errorf("%s: ActorRun = %+v, %v; want the row of caller %d", name, got, err, winner)
		}
	}
}

func TestOpenActorsOlderThan(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if got, err := s.OpenActorsOlderThan(ctx, t0.Add(time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("on an empty store = %v, %v", got, err)
	}
	openActor(t, s, testActor("job-b"), t0.Add(time.Minute))
	openActor(t, s, testActor("job-a"), t0)
	openActor(t, s, testActor("job-closed"), t0)
	openActor(t, s, testActor("job-new"), t0.Add(time.Hour))
	if err := s.CloseActor(ctx, "job-closed", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenActorsOlderThan(ctx, t0.Add(30*time.Minute))
	if err != nil || !slices.Equal(got, []string{"job-a", "job-b"}) {
		t.Errorf("OpenActorsOlderThan = %v, %v; want [job-a job-b] oldest first", got, err)
	}
	// The time is exclusive.
	if got, err := s.OpenActorsOlderThan(ctx, t0); err != nil || len(got) != 0 {
		t.Errorf("OpenActorsOlderThan(t0) = %v, %v; want none", got, err)
	}
}

// ActorOwner is Running only for a row the engine still waits for.
func TestActorOwner(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	t.Run("unknown name", func(t *testing.T) {
		got, err := s.ActorOwner(ctx, "job-nobody")
		if err != nil || got != (ActorOwner{}) {
			t.Errorf("ActorOwner = %+v, %v; want the zero value", got, err)
		}
		if got, err := s.ActorOwner(ctx, ""); err != nil || got != (ActorOwner{}) {
			t.Errorf("ActorOwner(\"\") = %+v, %v; want the zero value", got, err)
		}
	})
	t.Run("run", func(t *testing.T) {
		id := dispatched(t, s, mr1, "run1", "run1")
		got, err := s.ActorOwner(ctx, "job-run1")
		if err != nil || got != (ActorOwner{Recorded: true, Running: true, RunID: id}) {
			t.Fatalf("running run = %+v, %v", got, err)
		}
		// Postponed: it is queued, not waited for, though it keeps its Job name.
		if err := s.Postpone(ctx, id, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		got, err = s.ActorOwner(ctx, "job-run1")
		if err != nil || got != (ActorOwner{Recorded: true, RunID: id}) {
			t.Errorf("postponed run = %+v, %v; want recorded, not running", got, err)
		}
	})
	t.Run("finished run", func(t *testing.T) {
		id := reported(t, s, mr2, "run2", `{"status":"completed"}`)
		got, err := s.ActorOwner(ctx, "job-run2")
		if err != nil || got != (ActorOwner{Recorded: true, RunID: id}) {
			t.Errorf("reported run = %+v, %v; want recorded, not running", got, err)
		}
	})
	t.Run("member", func(t *testing.T) {
		mr := MRKey{Instance: "https://gitlab.example.com", ProjectID: 7, IID: 30}
		root := multiRun(t, s, mr, "multi1", multiSplit(2, nil))
		m := reviewerOf(t, s, root, 1)
		dispatchReviewer(t, s, m.ID, "mem1")
		got, err := s.ActorOwner(ctx, "job-mem1")
		if err != nil || got != (ActorOwner{Recorded: true, Running: true, RunID: root}) {
			t.Fatalf("running member = %+v, %v", got, err)
		}
		if err := s.PostponeReviewMember(ctx, m.ID, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		got, err = s.ActorOwner(ctx, "job-mem1")
		if err != nil || got != (ActorOwner{Recorded: true, RunID: root}) {
			t.Errorf("postponed member = %+v, %v; want recorded, not running", got, err)
		}
	})
	t.Run("member whose review no longer waits", func(t *testing.T) {
		mr := MRKey{Instance: "https://gitlab.example.com", ProjectID: 7, IID: 31}
		root := multiRun(t, s, mr, "multi2", multiSplit(2, nil))
		m := reviewerOf(t, s, root, 1)
		dispatchReviewer(t, s, m.ID, "mem2")
		if err := s.SupersedeMultiReview(ctx, root, "newer head"); err != nil {
			t.Fatal(err)
		}
		got, err := s.ActorOwner(ctx, "job-mem2")
		if err != nil || !got.Recorded || got.Running || got.RunID != root {
			t.Errorf("member of a superseded review = %+v, %v; want recorded, not running", got, err)
		}
	})
	t.Run("scan", func(t *testing.T) {
		sc := queueSecurity(t, s, scanRequest("main", "acme/owner"), t0)
		if got, err := s.ActorOwner(ctx, "pergent-security-owner"); err != nil || got.Recorded {
			t.Fatalf("queued scan with no Job = %+v, %v; want not recorded", got, err)
		}
		if _, ok, err := s.ClaimSecurityScan(ctx, 5, t0, t0.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		start := SecurityJobStart{Runner: RunnerSubstrate, JobName: "pergent-security-owner", TokenHash: hash("tok"), Deadline: t0.Add(time.Hour)}
		if err := s.StartSecurityJob(ctx, sc.ID, start); err != nil {
			t.Fatal(err)
		}
		got, err := s.ActorOwner(ctx, "pergent-security-owner")
		if err != nil || got != (ActorOwner{Recorded: true, Running: true, ScanID: sc.ID}) {
			t.Fatalf("running scan = %+v, %v", got, err)
		}
		// Unclaimed, the scan has no Job name any more.
		if err := s.UnclaimSecurityScan(ctx, sc.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := s.ActorOwner(ctx, "pergent-security-owner"); err != nil || got.Recorded {
			t.Errorf("unclaimed scan = %+v, %v; want not recorded", got, err)
		}
	})
}

// The actors to delete are the open ones whose run, member or scan is over: not
// of one that runs, not of one that is closed and not the Job of a row on
// Kubernetes.
func TestEndedRowsWithActor(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	open := func(name string) {
		t.Helper()
		if err := s.OpenActor(ctx, ActorRun{Name: name, Kind: "review", Address: "a:443", Atespace: "x", TokenHash: hash(name)}, t0); err != nil {
			t.Fatal(err)
		}
	}
	onSubstrate := func(table, id string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE `+table+` SET runner = 'substrate' WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}
	mr := func(iid int64) MRKey { return MRKey{Instance: "https://gitlab.example.com", ProjectID: 7, IID: iid} }

	over := reported(t, s, mr(40), "over", `{}`)
	onSubstrate("runs", over)
	open("job-over")
	running := dispatched(t, s, mr(41), "running", "running")
	onSubstrate("runs", running)
	open("job-running")
	closed := reported(t, s, mr(42), "closed", `{}`)
	onSubstrate("runs", closed)
	open("job-closed")
	if err := s.CloseActor(ctx, "job-closed", t0); err != nil {
		t.Fatal(err)
	}
	reported(t, s, mr(43), "job", `{}`) // on Kubernetes
	open("job-job")
	// Superseded, and its cleanup deletes the actor.
	gone := dispatched(t, s, mr(45), "gone", "gone")
	onSubstrate("runs", gone)
	open("job-gone")
	if err := s.Supersede(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if got, err := s.EndedRunsWithActor(ctx); err != nil || len(got) != 1 || got[0].ID != over {
		t.Errorf("runs = %+v, %v; want %s alone", got, err, over)
	}
	// Published, then replaced by a new review of the same head: no cleanup
	// looks at it.
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET state = 'published' WHERE id = $1::uuid`, over); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.EnqueueRerun(ctx, mr(40), "acme/widgets", "over", "main", TriggerRerun, nil, nil, false, false); err != nil || !created {
		t.Fatalf("EnqueueRerun = %v, %v", created, err)
	}
	if got, err := s.EndedRunsWithActor(ctx); err != nil || len(got) != 1 || got[0].ID != over || got[0].State != Superseded {
		t.Errorf("runs after the new review = %+v, %v; want %s alone, superseded", got, err, over)
	}

	root := multiRun(t, s, mr(44), "multi", multiSplit(2, nil))
	m := reviewerOf(t, s, root, 1)
	dispatchReviewer(t, s, m.ID, "mem")
	onSubstrate("review_members", m.ID)
	open("job-mem")
	if got, err := s.EndedReviewMembersWithActor(ctx); err != nil || len(got) != 0 {
		t.Errorf("members while it runs = %+v, %v; want none", got, err)
	}
	if ok, err := s.ReportReviewMemberFailure(ctx, m.ID, Failure{Reason: "x"}, t0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got, err := s.EndedReviewMembersWithActor(ctx); err != nil || len(got) != 1 || got[0].ID != m.ID {
		t.Errorf("members = %+v, %v; want reviewer 1", got, err)
	}

	sc := queueSecurity(t, s, scanRequest("main", "acme/ended"), t0)
	if _, ok, err := s.ClaimSecurityScan(ctx, 5, t0, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	if err := s.StartSecurityJob(ctx, sc.ID, SecurityJobStart{Runner: RunnerSubstrate, JobName: "job-scan", TokenHash: hash("tok"), Deadline: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	open("job-scan")
	if got, err := s.EndedSecurityScansWithActor(ctx); err != nil || len(got) != 0 {
		t.Errorf("scans while it runs = %+v, %v; want none", got, err)
	}
	if ok, err := s.FinishSecurityScan(ctx, sc.ID, nil, SecurityResult{Status: SecurityFailed, Reason: "x", Commit: sc.Commit}, t0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got, err := s.EndedSecurityScansWithActor(ctx); err != nil || len(got) != 1 || got[0].ID != sc.ID {
		t.Errorf("scans = %+v, %v; want the scan", got, err)
	}
}
