package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// SecurityUpdate is the newest update a running scan's Job sent.
type SecurityUpdate struct {
	ReceivedAt time.Time
	Envelope   []byte
}

// putSecurityUpdateSQL locks the running scan $1 with the token $2 and stores
// its update. The lock makes it wait for a finish that runs, and then find the
// scan ended: without it an update could be stored after the scan ended. The
// token proves the run, so an update from a pod whose clock is behind the one
// that claimed the scan gets started_at as its time: SecurityUpdate never
// returns an older one, and the Job does not send the same update again.
const putSecurityUpdateSQL = `WITH scan AS (
		SELECT id, started_at FROM security_scans WHERE id = $1::uuid AND state = 'running' AND token_hash = $2::bytea
		FOR UPDATE
	)
	INSERT INTO security_scan_updates (scan_id, received_at, envelope)
	SELECT id, GREATEST($3::timestamptz, started_at), $4::json FROM scan
	ON CONFLICT (scan_id) DO UPDATE SET received_at = EXCLUDED.received_at, envelope = EXCLUDED.envelope`

// PutSecurityUpdate replaces the update of a running scan. ok is false, and
// nothing changes, when the scan is not running or hash is not its token. It
// does not spend the token.
func (s *Store) PutSecurityUpdate(ctx context.Context, id string, hash, envelope []byte, now time.Time) (ok bool, err error) {
	if !fetchID.MatchString(id) || len(hash) == 0 {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, putSecurityUpdateSQL, id, hash, now, string(envelope))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SecurityUpdate returns the update of a scan that is still running. A release
// that does not know the table can leave the row of an earlier run of the scan,
// so 2 more conditions keep that row out: the scan has its token, and the row
// is not older than started_at, which every claim sets.
func (s *Store) SecurityUpdate(ctx context.Context, id string) (u SecurityUpdate, ok bool, err error) {
	if !fetchID.MatchString(id) {
		return SecurityUpdate{}, false, nil
	}
	err = s.pool.QueryRow(ctx, `SELECT u.received_at, u.envelope FROM security_scan_updates u
		JOIN security_scans sc ON sc.id = u.scan_id
		WHERE u.scan_id = $1::uuid AND sc.state = 'running' AND sc.token_hash IS NOT NULL
			AND u.received_at >= sc.started_at`, id).
		Scan(&u.ReceivedAt, &u.Envelope)
	if errors.Is(err, pgx.ErrNoRows) {
		return SecurityUpdate{}, false, nil
	}
	if err != nil {
		return SecurityUpdate{}, false, err
	}
	return u, true, nil
}

// deleteSecurityUpdate drops the update of the scan id, in the transaction
// that changes the scan. That transaction holds the scan's row already, so an
// update with the old token waits for it and is then refused. After the start
// of a Job, the new token can store one again.
func deleteSecurityUpdate(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM security_scan_updates WHERE scan_id = $1::uuid`, id)
	return err
}
