package store

import (
	"testing"
	"time"
)

// updateRows counts the rows kept for a scan, also the ones SecurityUpdate
// does not return.
func updateRows(t *testing.T, s *Store, id string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM security_scan_updates WHERE scan_id = $1::uuid`,
		id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// insertUpdate puts a row received at there with plain SQL, as a release that
// does not know the table leaves one.
func insertUpdate(t *testing.T, s *Store, id string, at time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `INSERT INTO security_scan_updates (scan_id, received_at, envelope)
		VALUES ($1::uuid, $2, '{}')`, id, at); err != nil {
		t.Fatal(err)
	}
}

func putUpdate(t *testing.T, s *Store, id string, token []byte, envelope string, now time.Time) {
	t.Helper()
	if ok, err := s.PutSecurityUpdate(ctx, id, token, []byte(envelope), now); err != nil || !ok {
		t.Fatalf("PutSecurityUpdate = %v, %v; want true", ok, err)
	}
}

func wantUpdate(t *testing.T, s *Store, id, envelope string, at time.Time) {
	t.Helper()
	u, ok, err := s.SecurityUpdate(ctx, id)
	if err != nil || !ok || string(u.Envelope) != envelope || !u.ReceivedAt.Equal(at) {
		t.Errorf("SecurityUpdate = %q at %v, %v, %v; want %q at %v", u.Envelope, u.ReceivedAt, ok, err, envelope, at)
	}
}

func wantNoUpdate(t *testing.T, s *Store, id string) {
	t.Helper()
	if u, ok, err := s.SecurityUpdate(ctx, id); err != nil || ok {
		t.Errorf("SecurityUpdate(%s) = %q, %v, %v; want none", id, u.Envelope, ok, err)
	}
}

// A running scan keeps its newest update, byte for byte. Only its token
// stores one.
func TestPutSecurityUpdate(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	sc := r.start(t)
	token := r.token()
	wantNoUpdate(t, s, sc.ID)

	// The spaces, the key order and the key sent twice stay.
	first := `{"b": 2,   "a":1, "a": 3}`
	putUpdate(t, s, sc.ID, token, first, t0.Add(time.Minute))
	wantUpdate(t, s, sc.ID, first, t0.Add(time.Minute))
	second, at := "{\n  \"findings\": []\n}", t0.Add(2*time.Minute)
	putUpdate(t, s, sc.ID, token, second, at)
	wantUpdate(t, s, sc.ID, second, at)
	if n := updateRows(t, s, sc.ID); n != 1 {
		t.Errorf("rows = %d; want 1", n)
	}

	refused := func(t *testing.T, id string, token []byte) {
		t.Helper()
		if ok, err := s.PutSecurityUpdate(ctx, id, token, []byte(`{"late": true}`), t0.Add(time.Hour)); err != nil || ok {
			t.Errorf("PutSecurityUpdate(%s) = %v, %v; want false", id, ok, err)
		}
	}
	refused(t, sc.ID, hash("other"))
	refused(t, sc.ID, nil)
	refused(t, sc.ID, []byte{})
	wantUpdate(t, s, sc.ID, second, at)

	// Each keeps a token here, so only its state refuses the update.
	for project, state := range map[string]string{"acme/queued": SecurityQueued, "acme/done": SecurityComplete,
		"acme/part": SecurityPartial, "acme/failed": SecurityFailed} {
		other := queueSecurity(t, s, scanRequest("main", project), t0)
		if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET state = $2, token_hash = $3 WHERE id = $1::uuid`,
			other.ID, state, token); err != nil {
			t.Fatal(err)
		}
		refused(t, other.ID, token)
		if n := updateRows(t, s, other.ID); n != 0 {
			t.Errorf("%s scan has %d rows; want 0", state, n)
		}
	}

	refused(t, "00000000-0000-0000-0000-000000000000", token)
	refused(t, "not-a-uuid", token)
	wantNoUpdate(t, s, "00000000-0000-0000-0000-000000000000")
	wantNoUpdate(t, s, "not-a-uuid")
}

// The clock of the pod that takes an update can be behind the clock of the one
// that claimed the scan. The update is kept, with started_at as its time.
func TestPutSecurityUpdateClockBehind(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	sc := r.start(t) // started_at is r.now()
	putUpdate(t, s, sc.ID, r.token(), `{"n": 1}`, r.now().Add(-2*time.Second))
	wantUpdate(t, s, sc.ID, `{"n": 1}`, r.now())
	// Also when it replaces one.
	putUpdate(t, s, sc.ID, r.token(), `{"n": 2}`, r.now().Add(-time.Second))
	wantUpdate(t, s, sc.ID, `{"n": 2}`, r.now())
}

// An update does not spend the scan's token: the result still posts with it.
func TestSecurityUpdateKeepsTheToken(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	sc := r.start(t)
	putUpdate(t, s, sc.ID, r.token(), `{"n": 1}`, r.now())
	putUpdate(t, s, sc.ID, r.token(), `{"n": 2}`, r.now().Add(time.Second))
	if ok, err := s.FinishSecurityScan(ctx, sc.ID, r.token(), secResult(SecurityComplete, "aaa", "A"), r.now()); err != nil || !ok {
		t.Fatalf("finish after 2 updates = %v, %v; want true", ok, err)
	}
}

// The update goes when the scan ends or goes back to the queue, and when a
// Job starts. A finish that fails keeps it.
func TestSecurityUpdateDeleted(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	t.Run("finish", func(t *testing.T) {
		r := newSecRepo(s, "acme/finish")
		sc := r.start(t)
		putUpdate(t, s, sc.ID, r.token(), `{}`, r.now())
		if ok, err := s.FinishSecurityScan(ctx, sc.ID, r.token(), secResult(SecurityComplete, "aaa"), r.now()); err != nil || !ok {
			t.Fatalf("finish = %v, %v; want true", ok, err)
		}
		if n := updateRows(t, s, sc.ID); n != 0 {
			t.Errorf("rows = %d; want 0", n)
		}
	})

	t.Run("a failed finish keeps it", func(t *testing.T) {
		r := newSecRepo(s, "acme/fail")
		sc := r.start(t)
		putUpdate(t, s, sc.ID, r.token(), `{"n": 1}`, r.now())
		res := secResult(SecurityComplete, "aaa")
		// Postgres refuses a NUL byte in a text, so the finish rolls back.
		res.Usage = []ScanModelUsage{{Provider: "p", Model: "m", Usage: SkillUsage{Skill: "bad\x00skill", In: 1, Out: 1}}}
		if ok, err := s.FinishSecurityScan(ctx, sc.ID, r.token(), res, r.now()); err == nil || ok {
			t.Fatalf("finish with a bad usage row = %v, %v; want an error", ok, err)
		}
		wantUpdate(t, s, sc.ID, `{"n": 1}`, r.now())
	})

	t.Run("unclaim", func(t *testing.T) {
		r := newSecRepo(s, "acme/unclaim")
		sc := r.start(t)
		putUpdate(t, s, sc.ID, r.token(), `{}`, r.now())
		if err := s.UnclaimSecurityScan(ctx, sc.ID); err != nil {
			t.Fatal(err)
		}
		if n := updateRows(t, s, sc.ID); n != 0 {
			t.Errorf("rows = %d; want 0", n)
		}
	})

	t.Run("start of a Job", func(t *testing.T) {
		r := newSecRepo(s, "acme/start")
		sc := r.start(t)
		insertUpdate(t, s, sc.ID, r.now())
		if err := s.StartSecurityJob(ctx, sc.ID, SecurityJobStart{Runner: RunnerKubernetes, JobName: "pergent-security-1",
			TokenHash: hash("new"), Deadline: t0.Add(time.Hour)}); err != nil {
			t.Fatalf("StartSecurityJob: %v", err)
		}
		if n := updateRows(t, s, sc.ID); n != 0 {
			t.Errorf("rows = %d; want 0", n)
		}
	})
}

// An update that arrives while a finish holds the scan's row waits, and is
// refused when the scan has ended.
func TestSecurityUpdateDuringFinish(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	r := newSecRepo(s, "acme/api")
	sc := r.start(t)
	token := r.token()

	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck // committed below
	var holderPID int32
	if err := holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT 1 FROM security_scans WHERE id = $1::uuid FOR UPDATE`, sc.ID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ok  bool
		err error
	}
	got := make(chan result, 1)
	go func() {
		ok, err := s.PutSecurityUpdate(ctx, sc.ID, token, []byte(`{}`), t0)
		got <- result{ok, err}
	}()
	waitBlocked(t, s, 0, holderPID)
	if _, err := holder.Exec(ctx, `UPDATE security_scans SET state = 'complete', token_hash = NULL
		WHERE id = $1::uuid`, sc.ID); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res := <-got; res.err != nil || res.ok {
		t.Errorf("PutSecurityUpdate during a finish = %v, %v; want false", res.ok, res.err)
	}
	if n := updateRows(t, s, sc.ID); n != 0 {
		t.Errorf("rows = %d; want 0", n)
	}
}

// A release that does not know the table can leave a row behind. It does not
// show for an ended scan, for a claimed one that has no token yet, nor for a
// later run of the scan.
func TestSecurityUpdateLeftBehind(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	t.Run("ended", func(t *testing.T) {
		r := newSecRepo(s, "acme/ended")
		sc := r.start(t)
		insertUpdate(t, s, sc.ID, r.now())
		if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET state = 'failed' WHERE id = $1::uuid`, sc.ID); err != nil {
			t.Fatal(err)
		}
		wantNoUpdate(t, s, sc.ID)
	})

	t.Run("claimed, with no token yet", func(t *testing.T) {
		sc := queueSecurity(t, s, scanRequest("main", "acme/claimed"), t0)
		if claimed, ok, err := s.ClaimSecurityScan(ctx, 10, t0, t0.Add(time.Hour)); err != nil || !ok || claimed.ID != sc.ID {
			t.Fatalf("claim = %s, %v, %v; want %s", claimed.ID, ok, err, sc.ID)
		}
		insertUpdate(t, s, sc.ID, t0)
		wantNoUpdate(t, s, sc.ID)
	})

	t.Run("older than the start of this run", func(t *testing.T) {
		r := newSecRepo(s, "acme/again")
		sc := r.start(t)
		insertUpdate(t, s, sc.ID, r.now().Add(-time.Second))
		wantNoUpdate(t, s, sc.ID)
		// An update of this run replaces it, also one sent at the start.
		putUpdate(t, s, sc.ID, r.token(), `{"n": 1}`, r.now())
		wantUpdate(t, s, sc.ID, `{"n": 1}`, r.now())
	})
}
