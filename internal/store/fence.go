package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The limits of a transaction that locks the lease row: a fenced one, and the
// one of AcquireLease. fenceIdle is for a pod that freezes or loses its
// network in the middle of it. Postgres ends the transaction about that long
// after its last statement, so it delays a takeover by a few seconds at most.
// They are variables only so that a test can shorten them.
var (
	fenceIdle = 10 * time.Second
	fenceLock = 10 * time.Second
)

// fenceSQL finds the lease row only while the term is the current one, and
// locks it until the transaction ends. FOR KEY SHARE makes a takeover wait
// (it takes FOR UPDATE) but not a renew, which changes no key column: with a
// stronger lock a busy leader could lose its lease.
const fenceSQL = `SELECT set_config('idle_in_transaction_session_timeout', $3, true), set_config('lock_timeout', $4, true)
	FROM engine_lease WHERE id = 1 AND holder = $1 AND generation = $2 AND expires_at > now() FOR KEY SHARE`

// errNotFenced is the error of a pool method that has no check of the term.
var errNotFenced = errors.New("store: this pool method does not check the term: use Exec, Query, QueryRow or Begin")

// fencedPool is the pool of the store. When the context carries a term, each
// statement and each transaction first checks in Postgres, in the same
// transaction, that the term is still the current one. So a pod that lost
// the lease writes nothing, even when it does not know yet. A context with no
// term goes straight to the pool.
type fencedPool struct{ *pgxpool.Pool }

// Begin is BeginTx with the default options.
func (p *fencedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx starts a transaction that holds the lease row under a term. A
// read-only one is not checked: it can't take a row lock, and can't write.
func (p *fencedPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	term := lease.From(ctx)
	if term == nil || opts.AccessMode == pgx.ReadOnly {
		return p.Pool.BeginTx(ctx, opts)
	}
	if err := term.Err(); err != nil {
		return nil, err
	}
	tx, err := p.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := checkTerm(ctx, tx, term); err != nil {
		return nil, err
	}
	return tx, nil
}

// Exec is the Exec of the pool, fenced under a term.
func (p *fencedPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if lease.From(ctx) == nil {
		return p.Pool.Exec(ctx, sql, args...)
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return fencedExec(ctx, tx, sql, args...)
}

// Query is the Query of the pool, fenced under a term. The transaction lasts
// until the rows are read to the end or closed, and Err of the rows then also
// tells of a failed commit.
func (p *fencedPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if lease.From(ctx) == nil {
		return p.Pool.Query(ctx, sql, args...)
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		return failedRows{err}, err
	}
	return fencedQuery(ctx, tx, sql, args...)
}

// QueryRow is the QueryRow of the pool, fenced under a term. As with the
// pool, Scan must be called: it ends the transaction.
func (p *fencedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if lease.From(ctx) == nil {
		return p.Pool.QueryRow(ctx, sql, args...)
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		return failedRows{err}
	}
	return fencedQueryRow(ctx, tx, sql, args...)
}

// checkTerm runs the check in tx, and rolls tx back when it does not pass.
// Only a missing row says that the lease is lost. A failure of the database
// says nothing about it, so the term goes on.
func checkTerm(ctx context.Context, tx pgx.Tx, term *lease.Term) error {
	tag, err := tx.Exec(ctx, fenceSQL, term.Holder(), term.Generation(), milliseconds(fenceIdle), milliseconds(fenceLock))
	if err != nil {
		_ = tx.Rollback(ctx)
		return fmt.Errorf("store: check the engine lease: %w", err)
	}
	if tag.RowsAffected() == 0 {
		_ = tx.Rollback(ctx)
		term.End()
		return lease.ErrNotLeader
	}
	return nil
}

func milliseconds(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}

// fencedExec runs one statement in tx and ends tx.
func fencedExec(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgconn.CommandTag, error) {
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return tag, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

// fencedQuery runs one query in tx. The rows end tx.
func fencedQuery(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgx.Rows, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(ctx)
		return failedRows{err}, err
	}
	return &fencedRows{Rows: rows, ctx: ctx, tx: tx}, nil
}

// fencedQueryRow runs one query in tx. Scan of the row ends tx.
func fencedQueryRow(ctx context.Context, tx pgx.Tx, sql string, args ...any) pgx.Row {
	return &fencedRow{row: tx.QueryRow(ctx, sql, args...), ctx: ctx, tx: tx}
}

// fencedRows are the rows of a query that has its own transaction. The end of
// the rows ends it, however they end: an open transaction keeps the
// connection and the lock on the lease row, and no other pod could lead.
type fencedRows struct {
	pgx.Rows
	ctx       context.Context
	tx        pgx.Tx
	done      bool
	commitErr error
}

// finish commits when the query worked, also when the caller stopped reading
// early: without a fence the statement would be committed then too.
func (r *fencedRows) finish() {
	if r.done {
		return
	}
	r.done = true
	// The connection can't run the commit while it still sends rows.
	r.Rows.Close()
	if r.Rows.Err() != nil {
		_ = r.tx.Rollback(r.ctx)
		return
	}
	r.commitErr = r.tx.Commit(r.ctx)
}

func (r *fencedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.finish()
	return false
}

func (r *fencedRows) Close() { r.finish() }

func (r *fencedRows) Err() error {
	if r.commitErr != nil {
		return r.commitErr
	}
	return r.Rows.Err()
}

// Scan ends the rows when it fails, like the rows of the pool: a caller may
// return then without a Close.
func (r *fencedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.finish()
	}
	return err
}

func (r *fencedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.finish()
	}
	return values, err
}

// fencedRow is the row of a query that has its own transaction.
type fencedRow struct {
	row pgx.Row
	ctx context.Context
	tx  pgx.Tx
}

// Scan commits on ErrNoRows too: the query worked, and a CTE in it may have
// written even when it returns no row.
func (r *fencedRow) Scan(dest ...any) error {
	defer r.tx.Rollback(r.ctx) //nolint:errcheck // no-op after commit
	err := r.row.Scan(dest...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if commitErr := r.tx.Commit(r.ctx); commitErr != nil {
		return commitErr
	}
	return err
}

// The methods below are not used by the store. They are here because the
// embedded pool would offer them with no check, so a later use under a term
// would write without the fence. Under a term they refuse.

// Acquire refuses under a term.
func (p *fencedPool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if lease.From(ctx) != nil {
		return nil, errNotFenced
	}
	return p.Pool.Acquire(ctx)
}

// AcquireFunc refuses under a term.
func (p *fencedPool) AcquireFunc(ctx context.Context, f func(*pgxpool.Conn) error) error {
	if lease.From(ctx) != nil {
		return errNotFenced
	}
	return p.Pool.AcquireFunc(ctx, f)
}

// AcquireAllIdle gives no connection under a term. It has no error to return.
func (p *fencedPool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if lease.From(ctx) != nil {
		return nil
	}
	return p.Pool.AcquireAllIdle(ctx)
}

// SendBatch refuses under a term. Use Begin and the SendBatch of the
// transaction.
func (p *fencedPool) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if lease.From(ctx) != nil {
		return failedBatch{errNotFenced}
	}
	return p.Pool.SendBatch(ctx, b)
}

// CopyFrom refuses under a term. Use Begin and the CopyFrom of the
// transaction.
func (p *fencedPool) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	if lease.From(ctx) != nil {
		return 0, errNotFenced
	}
	return p.Pool.CopyFrom(ctx, table, columns, src)
}

// failedRows are the rows, or the row, of a query that did not run. The pool
// has the same, but does not export it.
type failedRows struct{ err error }

func (failedRows) Close()                                       {}
func (r failedRows) Err() error                                 { return r.err }
func (failedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (failedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (failedRows) Next() bool                                   { return false }
func (r failedRows) Scan(...any) error                          { return r.err }
func (r failedRows) Values() ([]any, error)                     { return nil, r.err }
func (failedRows) RawValues() [][]byte                          { return nil }
func (failedRows) Conn() *pgx.Conn                              { return nil }

// failedBatch is the result of a batch that was not sent.
type failedBatch struct{ err error }

func (b failedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b failedBatch) Query() (pgx.Rows, error)         { return failedRows(b), b.err }
func (b failedBatch) QueryRow() pgx.Row                { return failedRows(b) }
func (b failedBatch) Close() error                     { return b.err }
