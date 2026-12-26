package store

import (
	"context"
	"fmt"
	"time"
)

// One source download of a scan runs at a time, on all pods together. The one
// that runs has the hold: its holder, and a time until when it counts as running
// if its pod dies or can't reach the database. After that time another one can
// start, also when the first still runs. Only the clock of Postgres is compared,
// and it is clock_timestamp() for the reason that rate_limits.go gives.

// TakeSecuritySource starts a source download of the scan id for holder, and
// counts it. ok is false, and nothing changes, when the scan does not run, when
// maxTries of them started before, or when another one still has the hold. The
// hold lasts for hold, unless KeepSecuritySource moves its end. holder must be
// new for each download, and not empty.
func (s *Store) TakeSecuritySource(ctx context.Context, id, holder string, maxTries int, hold time.Duration) (ok bool, err error) {
	if !fetchID.MatchString(id) {
		return false, nil
	}
	// Of two at once, the second waits for the row, and then its WHERE is
	// checked again on what the first one stored.
	tag, err := s.pool.Exec(ctx, `UPDATE security_scans SET source_tries = source_tries + 1, source_holder = $2,
			source_until = clock_timestamp() + $4::interval
		WHERE id = $1::uuid AND state = 'running' AND source_tries < $3
			AND (source_until IS NULL OR source_until <= clock_timestamp())`, id, holder, maxTries, hold)
	if err != nil {
		return false, fmt.Errorf("store: take the source download of a scan: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// KeepSecuritySource moves the end of holder's hold to hold from now. ok is false
// when holder does not have it any more. A hold that is over is kept too, while
// no other download took it. The state of the scan does not matter: one that
// ended does not cut its download.
func (s *Store) KeepSecuritySource(ctx context.Context, id, holder string, hold time.Duration) (ok bool, err error) {
	if !fetchID.MatchString(id) {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE security_scans SET source_until = clock_timestamp() + $3::interval
		WHERE id = $1::uuid AND source_holder = $2`, id, holder, hold)
	if err != nil {
		return false, fmt.Errorf("store: keep the source download of a scan: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// EndSecuritySource ends the hold of holder, so that the next download can start.
// It does nothing when holder does not have it any more. The download still
// counts as a try.
func (s *Store) EndSecuritySource(ctx context.Context, id, holder string) error {
	if !fetchID.MatchString(id) {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `UPDATE security_scans SET source_holder = '', source_until = NULL
		WHERE id = $1::uuid AND source_holder = $2`, id, holder); err != nil {
		return fmt.Errorf("store: end the source download of a scan: %w", err)
	}
	return nil
}
