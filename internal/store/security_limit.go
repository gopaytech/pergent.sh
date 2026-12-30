package store

import (
	"context"
	"time"
)

const securityMaxRunningSQL = `SELECT COALESCE((SELECT security_max_running FROM repo_defaults WHERE id = 1), 0)`

// SecurityMaxRunning is how many security scans an admin lets run at the same
// time. It is 0 when no admin set it: the config file's value counts then.
func (s *Store) SecurityMaxRunning(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, securityMaxRunningSQL).Scan(&n)
	return n, err
}

// SetSecurityMaxRunning saves how many security scans may run at the same
// time; 0 goes back to the config file's value. before is the value it had.
// Running scans are left to end, also when more run than n.
func (s *Store) SetSecurityMaxRunning(ctx context.Context, n int, now time.Time) (before int, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(securityScanLock)); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, securityMaxRunningSQL).Scan(&before); err != nil {
		return 0, err
	}
	if before == n {
		return before, nil
	}
	// A conflict updates only the limit, so the other defaults stay.
	if _, err := tx.Exec(ctx, `INSERT INTO repo_defaults (id, security_max_running, updated_at) VALUES (1, NULLIF($1::integer, 0), $2)
		ON CONFLICT (id) DO UPDATE SET security_max_running = EXCLUDED.security_max_running`, n, now); err != nil {
		return 0, err
	}
	return before, tx.Commit(ctx)
}
