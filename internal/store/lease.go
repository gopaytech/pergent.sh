package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The ttl is passed as a number of seconds and turned into an interval by
// Postgres, so the time of the lease never comes from the clock of this pod.

// AcquireLease takes the engine lease for holder when nobody holds one that
// has not expired, and returns its new generation. When another pod holds
// the lease it returns 0, false and no error; only a database failure is an
// error. A missing row also gives 0, false: it is never a won lease.
func (s *Store) AcquireLease(ctx context.Context, holder string, ttl time.Duration) (generation int64, ok bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("store: acquire lease: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	free, err := lockFreeLease(ctx, tx)
	if err != nil {
		return 0, false, fmt.Errorf("store: acquire lease: %w", err)
	}
	if !free {
		return 0, false, nil
	}
	err = tx.QueryRow(ctx, `UPDATE engine_lease
		SET holder = $1, generation = generation + 1, acquired_at = now(),
		    expires_at = now() + $2::float8 * interval '1 second'
		WHERE id = 1 RETURNING generation`, holder, ttl.Seconds()).Scan(&generation)
	if err != nil {
		return 0, false, fmt.Errorf("store: acquire lease: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("store: acquire lease: %w", err)
	}
	return generation, true, nil
}

// lockFreeLease locks the lease row until tx ends, and returns false when the
// lease has not expired.
func lockFreeLease(ctx context.Context, tx pgx.Tx) (bool, error) {
	// A pod can freeze or lose its network while it holds the row lock, and
	// then no other pod could lead until Postgres notices the dead connection.
	// With these limits Postgres ends the transaction itself. They are set
	// before the lock is taken, so there is no moment with the lock and no
	// limit, and they end with the transaction.
	if _, err := tx.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', $1, true), set_config('lock_timeout', $2, true)`,
		milliseconds(fenceIdle), milliseconds(fenceLock)); err != nil {
		return false, err
	}
	// The row is locked with SELECT ... FOR UPDATE before it is changed. An
	// UPDATE alone takes a weaker lock, which does not wait for the leader's
	// FOR KEY SHARE lock on this row, so a new leader could start while the
	// old one still writes. FOR UPDATE waits for those transactions to end.
	// The expiry is checked in the same statement, after the lock is taken.
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM engine_lease WHERE id = 1 AND expires_at <= now() FOR UPDATE`).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RenewLease extends the lease of holder and generation by ttl from now. It
// returns false, and no error, when the lease is not theirs any more or has
// expired: the caller must stop leading then. A lease that expired is not
// renewed even when nobody else took it, because another pod may have
// started to lead in the gap.
//
// A renew never shortens the lease. One that stalled in Postgres can write after
// a newer one, and its now() is the start of its own transaction, so the lease
// could run out while its leader still counts on the newer renew.
func (s *Store) RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (ok bool, err error) {
	tag, err := s.pool.Exec(ctx, `UPDATE engine_lease
		SET expires_at = GREATEST(expires_at, now() + $3::float8 * interval '1 second')
		WHERE id = 1 AND holder = $1 AND generation = $2 AND expires_at > now()`,
		holder, generation, ttl.Seconds())
	if err != nil {
		return false, fmt.Errorf("store: renew lease: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseLease ends the lease of holder and generation now, so another pod
// can take it at once. A holder or generation that is not the current one
// changes nothing and is not an error: a late release must not end the lease
// of a newer leader.
func (s *Store) ReleaseLease(ctx context.Context, holder string, generation int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE engine_lease SET expires_at = now()
		WHERE id = 1 AND holder = $1 AND generation = $2`, holder, generation)
	if err != nil {
		return fmt.Errorf("store: release lease: %w", err)
	}
	return nil
}
