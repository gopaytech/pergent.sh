package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// writeForms are the 4 ways a store method writes. Each one sets the path of
// the project of fenceStore, and returns any error its caller would see.
var writeForms = map[string]func(ctx context.Context, s *Store, path string) error{
	"Exec": func(ctx context.Context, s *Store, path string) error {
		tag, err := s.pool.Exec(ctx, `UPDATE projects SET path = $1 WHERE project_id = 1`, path)
		if err == nil && tag.String() != "UPDATE 1" {
			return errors.New("command tag: " + tag.String())
		}
		return err
	},
	"Query": func(ctx context.Context, s *Store, path string) error {
		rows, err := s.pool.Query(ctx, `UPDATE projects SET path = $1 WHERE project_id = 1 RETURNING path`, path)
		if err != nil {
			return err
		}
		_, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	},
	"QueryRow": func(ctx context.Context, s *Store, path string) error {
		var got string
		return s.pool.QueryRow(ctx, `UPDATE projects SET path = $1 WHERE project_id = 1 RETURNING path`, path).Scan(&got)
	},
	"Begin": func(ctx context.Context, s *Store, path string) error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
		if _, err := tx.Exec(ctx, `UPDATE projects SET path = $1 WHERE project_id = 1`, path); err != nil {
			return err
		}
		return tx.Commit(ctx)
	},
}

// fenceStore is a store with one project, whose path is "old", and with the
// lease held by "a" at generation 1.
func fenceStore(t *testing.T) *Store {
	t.Helper()
	s := newStore(t)
	seedFence(t, s)
	return s
}

func seedFence(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `INSERT INTO projects (instance, project_id, path) VALUES ('i', 1, 'old')`); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, s, "a", 1)
}

func mustAcquire(t *testing.T, s *Store, holder string, want int64) {
	t.Helper()
	// The limit is only there so that a lock nobody gives back fails the test
	// instead of hanging it.
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if gen, ok, err := s.AcquireLease(c, holder, time.Minute); gen != want || !ok || err != nil {
		t.Fatalf("Acquire by %s = %d, %v, %v; want %d, true, nil", holder, gen, ok, err, want)
	}
}

// expireLease ends the lease in the database, as if its time was over.
func expireLease(t *testing.T, s *Store, holder string, generation int64) {
	t.Helper()
	if err := s.ReleaseLease(ctx, holder, generation); err != nil {
		t.Fatal(err)
	}
}

// underTerm is a context with a term that this pod still believes in.
func underTerm(holder string, generation int64) (context.Context, *lease.Term) {
	term := lease.NewTerm(holder, generation, time.Now(), time.Minute)
	return lease.With(ctx, term), term
}

func projectPath(t *testing.T, s *Store) string {
	t.Helper()
	var path string
	if err := s.pool.QueryRow(ctx, `SELECT path FROM projects WHERE project_id = 1`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

func termEnded(term *lease.Term) bool {
	select {
	case <-term.Done():
		return true
	default:
		return false
	}
}

// wantNothingWritten runs every form, each under a new term of holder and
// generation: the first refusal ends a term, and an ended term would stop the
// next form before it asks the database.
func wantNothingWritten(t *testing.T, s *Store, holder string, generation int64) {
	t.Helper()
	for name, write := range writeForms {
		c, term := underTerm(holder, generation)
		if err := write(c, s, "new"); !errors.Is(err, lease.ErrNotLeader) {
			t.Errorf("%s: err = %v; want ErrNotLeader", name, err)
		}
		if got := projectPath(t, s); got != "old" {
			t.Errorf("%s: path = %q; want it unchanged", name, got)
		}
		if !termEnded(term) {
			t.Errorf("%s: the term has not ended", name)
		}
	}
}

func TestAnOldTermWritesNothing(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	// The same holder wins again, so only the generation is different.
	expireLease(t, s, "a", 1)
	mustAcquire(t, s, "a", 2)
	wantNothingWritten(t, s, "a", 1)

	// A read is checked too.
	c, term := underTerm("a", 1)
	var path string
	err := s.pool.QueryRow(c, `SELECT path FROM projects WHERE project_id = 1`).Scan(&path)
	if !errors.Is(err, lease.ErrNotLeader) || !termEnded(term) {
		t.Errorf("read: err = %v, term ended = %v; want ErrNotLeader, true", err, termEnded(term))
	}
}

func TestAnotherHolderWritesNothing(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	wantNothingWritten(t, s, "b", 1)
}

func TestAnExpiredLeaseWritesNothing(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	expireLease(t, s, "a", 1)
	wantNothingWritten(t, s, "a", 1)
}

func TestACurrentTermWrites(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	c, term := underTerm("a", 1)
	for name, write := range writeForms {
		if err := write(c, s, "by "+name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := projectPath(t, s); got != "by "+name {
			t.Errorf("%s: path = %q", name, got)
		}
		if n := s.pool.Stat().AcquiredConns(); n != 0 {
			t.Errorf("%s: %d connections were not given back", name, n)
		}
	}
	if termEnded(term) {
		t.Error("the term of the leader has ended")
	}
}

func TestNoTermWritesAsBefore(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	expireLease(t, s, "a", 1)
	mustAcquire(t, s, "b", 2)
	for name, write := range writeForms {
		if err := write(ctx, s, "by "+name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := projectPath(t, s); got != "by "+name {
			t.Errorf("%s: path = %q", name, got)
		}
	}
}

func TestAFencedCTEWithNoRowsCommits(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	c, _ := underTerm("a", 1)
	var one int
	err := s.pool.QueryRow(c, `WITH w AS (UPDATE projects SET path = 'new' WHERE project_id = 1 RETURNING 1)
		SELECT 1 WHERE false`).Scan(&one)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("err = %v; want pgx.ErrNoRows", err)
	}
	if got := projectPath(t, s); got != "new" {
		t.Fatalf("path = %q; want the update to be there", got)
	}
}

func TestAFailedCommitReachesTheCaller(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	// The constraint is checked at the commit, so the statement itself works.
	if _, err := s.pool.Exec(ctx, `CREATE TABLE fence_nodes (id int PRIMARY KEY,
		parent int REFERENCES fence_nodes DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO fence_nodes (id, parent) VALUES (1, 99) RETURNING id`
	c, term := underTerm("a", 1)
	check := func(name string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Errorf("%s: err = %v; want the foreign key violation", name, err)
		}
	}

	_, err := s.pool.Exec(c, insert)
	check("Exec", err)

	var id int
	check("Scan", s.pool.QueryRow(c, insert).Scan(&id))

	rows, err := s.pool.Query(c, insert)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 1 {
		t.Errorf("%d rows; want 1, because only the commit fails", n)
	}
	check("rows.Err", rows.Err())

	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM fence_nodes`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows in the table, err %v; want 0", n, err)
	}
	if termEnded(term) {
		t.Error("a failed commit ended the term")
	}
}

func TestRenewDoesNotWaitForAFencedTransaction(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	c, _ := underTerm("a", 1)
	tx, err := s.pool.Begin(c)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // only to end it
	// Less than fenceIdle (10 s): after that Postgres ends the open transaction, and
	// a renew that waits for it would go on.
	soon, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if ok, err := s.RenewLease(soon, "a", 1, time.Minute); !ok || err != nil {
		t.Fatalf("Renew = %v, %v; want true", ok, err)
	}
}

func TestATakeoverWaitsForAFencedTransaction(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	seedFence(t, a)
	c, _ := underTerm("a", 1)
	tx, err := a.pool.Begin(c)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(c, `UPDATE projects SET path = 'new' WHERE project_id = 1`); err != nil {
		t.Fatal(err)
	}
	expireLease(t, a, "a", 1)

	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if gen, ok, err := b.AcquireLease(short, "b", time.Minute); ok || err == nil {
		t.Fatalf("Acquire during the transaction = %d, %v, %v; want an error", gen, ok, err)
	}
	if err := tx.Commit(c); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, b, "b", 2)
	if got := projectPath(t, b); got != "new" {
		t.Fatalf("path = %q; want what the old leader committed", got)
	}
}

// It changes a package variable, so it is not parallel: go test runs the
// parallel tests only after the others have ended.
func TestAnIdleFencedTransactionIsEnded(t *testing.T) {
	a, b := twoStores(t)
	seedFence(t, a)
	c, _ := underTerm("a", 1)
	was := fenceIdle
	fenceIdle = 200 * time.Millisecond
	tx, err := a.pool.Begin(c)
	fenceIdle = was // the Acquire below uses it too, and must not be ended
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // only to end it
	// The error is not checked: on a very slow machine the transaction may be
	// ended before this, and then too it must write nothing.
	_, _ = tx.Exec(c, `UPDATE projects SET path = 'new' WHERE project_id = 1`)
	expireLease(t, a, "a", 1)

	// Less than the 10 s of the usual fenceIdle, so only the short one above can
	// end the transaction in this time.
	soon, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if gen, ok, err := b.AcquireLease(soon, "b", time.Minute); gen != 2 || !ok || err != nil {
		t.Fatalf("Acquire = %d, %v, %v; want 2, true, nil", gen, ok, err)
	}
	if err := tx.Commit(c); err == nil {
		t.Fatal("the commit of the ended transaction worked")
	}
	if got := projectPath(t, b); got != "old" {
		t.Fatalf("path = %q; want it unchanged", got)
	}
}

func TestAReadOnlyTransactionIsNotFenced(t *testing.T) {
	t.Parallel()
	s := fenceStore(t)
	c, term := underTerm("a", 1)
	term.End()
	tx, err := s.pool.BeginTx(c, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	var path string
	if err := tx.QueryRow(c, `SELECT path FROM projects WHERE project_id = 1`).Scan(&path); err != nil || path != "old" {
		t.Fatalf("read = %q, %v", path, err)
	}
	if err := tx.Commit(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.BeginTx(c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("a transaction that can write: err = %v; want ErrNotLeader", err)
	}
}

// The tests from here on need no database: a fake transaction shows how each
// wrapper ends the real one.

var errFake = errors.New("fake failure")

// fakeTx notes how it was ended. Like the transaction of the pool, it ends
// once: a later Commit or Rollback does nothing and says ErrTxClosed.
type fakeTx struct {
	pgx.Tx
	tag       pgconn.CommandTag
	execErr   error
	queryErr  error
	commitErr error
	rowErr    error
	rows      *fakeRows
	ends      []string
}

func (f *fakeTx) end(how string, err error) error {
	if len(f.ends) > 0 {
		return pgx.ErrTxClosed
	}
	if f.rows != nil && !f.rows.closed {
		how += " with open rows"
	}
	f.ends = append(f.ends, how)
	return err
}

func (f *fakeTx) Commit(context.Context) error   { return f.end("commit", f.commitErr) }
func (f *fakeTx) Rollback(context.Context) error { return f.end("rollback", nil) }
func (f *fakeTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return f.tag, f.execErr
}
func (f *fakeTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return f.rows, f.queryErr
}
func (f *fakeTx) QueryRow(context.Context, string, ...any) pgx.Row { return fakeRow{f.rowErr} }

type fakeRow struct{ err error }

func (r fakeRow) Scan(...any) error { return r.err }

// fakeRows gives left rows. Like the rows of pgx, a failed Scan closes them
// and stays in Err.
type fakeRows struct {
	pgx.Rows
	left    int
	scanErr error
	err     error
	closed  bool
}

func (r *fakeRows) Next() bool {
	if r.closed || r.left == 0 {
		r.closed = true
		return false
	}
	r.left--
	return true
}

func (r *fakeRows) Scan(...any) error {
	if r.scanErr != nil {
		r.err, r.closed = r.scanErr, true
	}
	return r.scanErr
}

func (r *fakeRows) Close()     { r.closed = true }
func (r *fakeRows) Err() error { return r.err }

func wantEnd(t *testing.T, tx *fakeTx, want string) {
	t.Helper()
	if !slices.Equal(tx.ends, []string{want}) {
		t.Errorf("the transaction ended with %q; want one %s", tx.ends, want)
	}
}

func TestFencedCheck(t *testing.T) {
	t.Run("the lease is ours", func(t *testing.T) {
		c, term := underTerm("a", 1)
		tx := &fakeTx{tag: pgconn.NewCommandTag("SELECT 1")}
		if err := checkTerm(c, tx, term); err != nil || len(tx.ends) != 0 || termEnded(term) {
			t.Errorf("err %v, ends %q, term ended %v; want an open transaction", err, tx.ends, termEnded(term))
		}
	})
	t.Run("the lease is lost", func(t *testing.T) {
		c, term := underTerm("a", 1)
		tx := &fakeTx{tag: pgconn.NewCommandTag("SELECT 0")}
		if err := checkTerm(c, tx, term); !errors.Is(err, lease.ErrNotLeader) || !termEnded(term) {
			t.Errorf("err %v, term ended %v; want ErrNotLeader, true", err, termEnded(term))
		}
		wantEnd(t, tx, "rollback")
	})
	t.Run("the database fails", func(t *testing.T) {
		c, term := underTerm("a", 1)
		tx := &fakeTx{execErr: errFake}
		err := checkTerm(c, tx, term)
		if !errors.Is(err, errFake) || errors.Is(err, lease.ErrNotLeader) || termEnded(term) {
			t.Errorf("err %v, term ended %v; want the plain failure, false", err, termEnded(term))
		}
		wantEnd(t, tx, "rollback")
	})
}

func TestFencedExecEndsTheTransactionOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		tx   *fakeTx
		want error
		end  string
	}{
		{"it works", &fakeTx{}, nil, "commit"},
		{"the statement fails", &fakeTx{execErr: errFake}, errFake, "rollback"},
		{"the commit fails", &fakeTx{commitErr: errFake}, errFake, "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.tx.tag = pgconn.NewCommandTag("UPDATE 3")
			tag, err := fencedExec(ctx, tc.tx, "")
			if err != tc.want {
				t.Errorf("err = %v; want %v", err, tc.want)
			}
			if err == nil && tag.RowsAffected() != 3 {
				t.Errorf("tag = %v", tag)
			}
			wantEnd(t, tc.tx, tc.end)
		})
	}
}

func TestFencedRowEndsTheTransactionOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		tx   *fakeTx
		want error
		end  string
	}{
		{"a row", &fakeTx{}, nil, "commit"},
		{"no row", &fakeTx{rowErr: pgx.ErrNoRows}, pgx.ErrNoRows, "commit"},
		{"a failed scan", &fakeTx{rowErr: errFake}, errFake, "rollback"},
		{"a failed commit", &fakeTx{commitErr: errFake}, errFake, "commit"},
		{"no row and a failed commit", &fakeTx{rowErr: pgx.ErrNoRows, commitErr: errFake}, errFake, "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := fencedQueryRow(ctx, tc.tx, "").Scan(); err != tc.want {
				t.Errorf("err = %v; want %v", err, tc.want)
			}
			wantEnd(t, tc.tx, tc.end)
		})
	}
}

func TestFencedRowsEndTheTransactionOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		tx   *fakeTx
		read int // rows to read before Close; more than there are reads to the end
		want error
		end  string
	}{
		{"read to the end", &fakeTx{rows: &fakeRows{left: 2}}, 9, nil, "commit"},
		{"closed early", &fakeTx{rows: &fakeRows{left: 2}}, 1, nil, "commit"},
		{"a failed scan", &fakeTx{rows: &fakeRows{left: 2, scanErr: errFake}}, 9, errFake, "rollback"},
		{"a late failure", &fakeTx{rows: &fakeRows{err: errFake}}, 9, errFake, "rollback"},
		{"a failed commit at the end", &fakeTx{rows: &fakeRows{left: 2}, commitErr: errFake}, 9, errFake, "commit"},
		{"a failed commit after an early close", &fakeTx{rows: &fakeRows{left: 2}, commitErr: errFake}, 1, errFake, "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := fencedQuery(ctx, tc.tx, "")
			if err != nil {
				t.Fatal(err)
			}
			for n := 0; n < tc.read && rows.Next(); n++ {
				if len(tc.tx.ends) != 0 {
					t.Fatal("the transaction ended while there were rows")
				}
				if err := rows.Scan(); err != nil {
					// Some callers return here and never call Close.
					wantEnd(t, tc.tx, "rollback")
					break
				}
			}
			rows.Close()
			rows.Close()
			if rows.Next() {
				t.Error("Next after Close gave a row")
			}
			if err := rows.Err(); err != tc.want {
				t.Errorf("Err = %v; want %v", err, tc.want)
			}
			wantEnd(t, tc.tx, tc.end)
		})
	}

	t.Run("a failed query", func(t *testing.T) {
		tx := &fakeTx{queryErr: errFake}
		rows, err := fencedQuery(ctx, tx, "")
		if err != errFake || rows.Err() != errFake || rows.Next() {
			t.Errorf("err = %v, rows.Err = %v", err, rows.Err())
		}
		rows.Close()
		wantEnd(t, tx, "rollback")
	})
}

// The pool in these 2 tests is nil: a call that reaches it panics.

func TestFencedPoolAsksNothingUnderAnEndedTerm(t *testing.T) {
	c, term := underTerm("a", 1)
	term.End()
	for name, write := range writeForms {
		if err := write(c, &Store{pool: &fencedPool{}}, "new"); !errors.Is(err, lease.ErrNotLeader) {
			t.Errorf("%s: err = %v; want ErrNotLeader", name, err)
		}
	}
}

func TestFencedPoolRefusesWhatItDoesNotCheck(t *testing.T) {
	p := &fencedPool{}
	c, _ := underTerm("a", 1)
	_, err := p.Acquire(c)
	_, copyErr := p.CopyFrom(c, nil, nil, nil)
	batch := p.SendBatch(c, &pgx.Batch{})
	_, batchExecErr := batch.Exec()
	_, batchQueryErr := batch.Query()
	for name, err := range map[string]error{
		"Acquire":            err,
		"AcquireFunc":        p.AcquireFunc(c, func(*pgxpool.Conn) error { return nil }),
		"CopyFrom":           copyErr,
		"SendBatch Exec":     batchExecErr,
		"SendBatch Query":    batchQueryErr,
		"SendBatch QueryRow": batch.QueryRow().Scan(),
		"SendBatch Close":    batch.Close(),
	} {
		if !errors.Is(err, errNotFenced) {
			t.Errorf("%s: err = %v; want errNotFenced", name, err)
		}
	}
	if conns := p.AcquireAllIdle(c); conns != nil {
		t.Errorf("AcquireAllIdle gave %d connections", len(conns))
	}
}

// fencedPool embeds the pool, so a method that a new pgx adds to the pool is
// open to the store with no check. This test fails then: fence or refuse the
// method in fence.go, or add it here when it can't write.
func TestFencedPoolKnowsEveryMethodOfThePool(t *testing.T) {
	known := []string{
		"Begin", "BeginTx", "Exec", "Query", "QueryRow", // fenced
		"Acquire", "AcquireAllIdle", "AcquireFunc", "CopyFrom", "SendBatch", // refused
		"Close", "Config", "Ping", "Reset", "Stat", // run no SQL of the caller
	}
	pool := reflect.TypeFor[*pgxpool.Pool]()
	for i := range pool.NumMethod() {
		if name := pool.Method(i).Name; !slices.Contains(known, name) {
			t.Errorf("pgxpool.Pool has a method the fence does not know: %s", name)
		}
	}
}
