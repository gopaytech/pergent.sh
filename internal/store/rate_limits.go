package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The limits here hold for all pods together. Only the clock of Postgres is
// compared. It is clock_timestamp() and not now(): now() is the start of the
// transaction, and one that waited for a lock would work with a time from
// before the requests it waited for.

// loginRoomSQL is true while client $1 made fewer than $3 attempts in the
// window $2.
const loginRoomSQL = `(SELECT count(*) FROM login_attempts
	WHERE client = $1::text AND at > clock_timestamp() - $2::interval) < $3::bigint`

// LoginAttempt records a password attempt of client now, and reports whether it
// is within limit attempts in any window. A refused attempt is not recorded.
// client must be short, and must not be a secret: it is stored as it is.
func (s *Store) LoginAttempt(ctx context.Context, client string, limit int, window time.Duration) (ok bool, err error) {
	// First without the lock: a client over the limit is refused at once, and
	// a flood of attempts does not wait with a connection each. A client with
	// room is counted again under the lock, and that decides.
	var room bool
	if err := s.pool.QueryRow(ctx, `SELECT `+loginRoomSQL, client, window, limit).Scan(&room); err != nil {
		return false, fmt.Errorf("store: count the login attempts: %w", err)
	}
	if !room {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: count a login attempt: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	// One attempt of a client at a time, so attempts at once can't all pass.
	// A pod that freezes here must not hold up the client's next attempts, so
	// Postgres ends the transaction, as it does for the lease (fenceIdle).
	if _, err := tx.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', $2, true), set_config('lock_timeout', $3, true),
			pg_advisory_xact_lock(hashtextextended('login/' || $1::text, 0))`,
		client, milliseconds(fenceIdle), milliseconds(fenceLock)); err != nil {
		return false, fmt.Errorf("store: count a login attempt: %w", err)
	}
	// A statement of its own: it must see what was committed before the lock
	// was free.
	tag, err := tx.Exec(ctx, `INSERT INTO login_attempts (client, at) SELECT $1::text, clock_timestamp()
		WHERE `+loginRoomSQL,
		client, window, limit)
	if err != nil {
		return false, fmt.Errorf("store: count a login attempt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: count a login attempt: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// PruneLoginAttempts deletes the attempts that left the window, which count no
// more, and returns how many it deleted.
func (s *Store) PruneLoginAttempts(ctx context.Context, window time.Duration) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM login_attempts WHERE at <= now() - $1::interval`, window)
	if err != nil {
		return 0, fmt.Errorf("store: prune the login attempts: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// TakeAPIRequest takes one request from the allowance of a review API key. The
// allowance holds perHour requests and refills evenly, perHour an hour. It is
// stored as the time it is full again: each request moves that time by its part
// of the hour, and the allowance is empty when the time is an hour ahead. When
// it is empty nothing is taken: ok is false, and wait is how long until it holds
// a request again. A perHour below 1 counts as 1.
func (s *Store) TakeAPIRequest(ctx context.Context, keyID int64, perHour int) (ok bool, wait time.Duration, err error) {
	interval := time.Hour / time.Duration(max(perHour, 1))
	// interval is at most an hour, so an allowance that is full always has room.
	err = s.pool.QueryRow(ctx, `INSERT INTO api_rate_limits AS l (key_id, full_at) VALUES ($1, clock_timestamp() + $2::interval)
		ON CONFLICT (key_id) DO UPDATE SET full_at = GREATEST(l.full_at, clock_timestamp()) + $2::interval
			WHERE l.full_at + $2::interval <= clock_timestamp() + interval '1 hour'
		RETURNING true`, keyID, interval).Scan(&ok)
	if err == nil {
		return ok, 0, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, 0, fmt.Errorf("store: take an API request: %w", err)
	}
	err = s.pool.QueryRow(ctx, `SELECT full_at + $2::interval - interval '1 hour' - clock_timestamp()
		FROM api_rate_limits WHERE key_id = $1`, keyID, interval).Scan(&wait)
	if err != nil {
		return false, 0, fmt.Errorf("store: read the wait of an API request: %w", err)
	}
	// The request can come back in the moment between the two statements.
	return false, max(wait, 0), nil
}
