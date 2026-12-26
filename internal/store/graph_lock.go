package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// graphLockIdle is how long the lock of a graph stays with a pod that says
// nothing: one that froze or lost its network. It is much longer than fenceIdle,
// because the pod writes a whole file, or deletes a Job, between two statements.
const graphLockIdle = 2 * time.Minute

// GraphLock is the lock of one repository's graph file, for all pods. It is a
// lock of a transaction that stays open until Unlock, because one of a session
// does not work behind a pooler that gives out connections per transaction.
// Only one goroutine may use it.
type GraphLock struct {
	conn *pgx.Conn
	tx   pgx.Tx
}

// LockGraph waits for the lock of the graph of instance's repository project,
// until ctx ends. ctx should have a deadline. It is only for the wait: the lock
// stays until Unlock, which the caller must call.
//
// The lock has a connection of its own: locks that wait in the pool could take
// all its connections, and the pod that holds the lock needs one to go on.
func (s *Store) LockGraph(ctx context.Context, instance, project string) (*GraphLock, error) {
	conn, err := s.connectAlone(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: lock a graph: connect: %w", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		closeAlone(conn)
		return nil, fmt.Errorf("store: lock a graph: %w", err)
	}
	l := &GraphLock{conn: conn, tx: tx}
	// The limits come first, so there is no moment with the lock and no limit.
	// The path is made lower case here and not in SQL: the name of the file is
	// made that way too, and lower() of Postgres depends on the locale of the
	// database.
	if _, err := tx.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', $3, true), set_config('lock_timeout', $4, true),
			pg_advisory_xact_lock(hashtextextended('graph/' || $1::text || '/' || $2::text, 0))`,
		instance, strings.ToLower(project), milliseconds(graphLockIdle), milliseconds(graphLockTimeout(ctx))); err != nil {
		l.Unlock()
		return nil, fmt.Errorf("store: lock a graph: %w", err)
	}
	return l, nil
}

// graphLockTimeout is the lock_timeout of LockGraph, a little under the time ctx
// has left. The server process does not see that its client went away while it
// waits for a lock, so it must give up by itself.
func graphLockTimeout(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return fenceLock
	}
	left := time.Until(deadline)
	// Postgres takes 0 as no limit.
	return max(left-left/10, time.Millisecond)
}

// Held returns an error when the lock is gone, or when the server does not say
// in time that it is there. The lock ends with its transaction. A connection can
// answer after that: when a statement failed, or when a pooler gave this client
// another connection to the server.
func (l *GraphLock) Held(ctx context.Context) error {
	if err := ping(ctx, l.conn); err != nil {
		return fmt.Errorf("store: the lock of a graph: %w", err)
	}
	if l.conn.PgConn().TxStatus() != 'T' {
		return errors.New("store: the lock of a graph: its transaction has ended")
	}
	return nil
}

// Unlock gives the lock back and closes its connection. On a connection that is
// dead, or a second time, it does nothing.
func (l *GraphLock) Unlock() {
	ctx, cancel := context.WithTimeout(context.Background(), listenCloseTimeout)
	defer cancel()
	// The rollback ends the lock before Unlock returns. A close alone ends it a
	// moment later.
	_ = l.tx.Rollback(ctx)
	_ = l.conn.Close(ctx)
}
