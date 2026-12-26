package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SetReconciled records that a full reconcile finished now, on a pod with this
// setup. It replaces the record of the one before, whatever its setup was.
func (s *Store) SetReconciled(ctx context.Context, setup string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO last_reconcile (id, finished_at, setup)
		VALUES (1, clock_timestamp(), $1)
		ON CONFLICT (id) DO UPDATE SET finished_at = EXCLUDED.finished_at, setup = EXCLUDED.setup`, setup)
	if err != nil {
		return fmt.Errorf("store: set the last reconcile: %w", err)
	}
	return nil
}

// ReconciledAgo returns how long ago the last full reconcile finished, on any
// pod. ok is false when none counts: there was none, a pod with another setup
// did it, or it did not finish after since. since must come from Now, because
// only the clock of Postgres is compared. When that clock went back and the time
// is in the future, it does not tell the age, so ok is false too.
func (s *Store) ReconciledAgo(ctx context.Context, setup string, since time.Time) (ago time.Duration, ok bool, err error) {
	var seconds float64
	err = s.pool.QueryRow(ctx, `SELECT extract(epoch FROM clock_timestamp() - finished_at)::float8
		FROM last_reconcile WHERE id = 1 AND setup = $1 AND finished_at > $2`, setup, since).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read the last reconcile: %w", err)
	}
	if seconds < 0 {
		return 0, false, nil
	}
	return time.Duration(seconds * float64(time.Second)), true, nil
}
