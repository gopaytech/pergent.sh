package store

import (
	"context"
	"time"
)

// securityScansEnabledSQL reads the switch: NULL, or no repo_defaults row, is
// on.
const securityScansEnabledSQL = `SELECT COALESCE((SELECT security_scans_enabled FROM repo_defaults WHERE id = 1), true)`

// SecurityScansEnabled is whether security scans may start. It is true when
// the switch was never set.
func (s *Store) SecurityScansEnabled(ctx context.Context) (bool, error) {
	var on bool
	err := s.pool.QueryRow(ctx, securityScansEnabledSQL).Scan(&on)
	return on, err
}

// SetSecurityScansEnabled turns security scans on or off for every
// repository. changed is false when the switch already had that value (NULL counts
// as on); nothing is written then. Turning it off fails every queued scan with
// reason and finished_at now, and failed is how many; running scans are left
// to end. It is one transaction that holds the lock ClaimSecurityScan takes,
// so a claim cannot run between the write and the failing.
func (s *Store) SetSecurityScansEnabled(ctx context.Context, on bool, reason string, now time.Time) (changed bool, failed int, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(securityScanLock)); err != nil {
		return false, 0, err
	}
	var current bool
	if err := tx.QueryRow(ctx, securityScansEnabledSQL).Scan(&current); err != nil {
		return false, 0, err
	}
	if current == on {
		return false, 0, nil
	}
	// A conflict updates only the switch, so the other defaults stay.
	if _, err := tx.Exec(ctx, `INSERT INTO repo_defaults (id, security_scans_enabled, updated_at) VALUES (1, $1, $2)
		ON CONFLICT (id) DO UPDATE SET security_scans_enabled = EXCLUDED.security_scans_enabled`, on, now); err != nil {
		return false, 0, err
	}
	if !on {
		tag, err := tx.Exec(ctx, `UPDATE security_scans SET state = 'failed', reason = $1, finished_at = $2
			WHERE state = 'queued'`, reason, now)
		if err != nil {
			return false, 0, err
		}
		failed = int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, err
	}
	return true, failed, nil
}
