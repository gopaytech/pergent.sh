package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CIEvent is a CI change of a project that a webhook reported and the engine
// has not checked yet. It names a head, or the merge request (IID) when the
// pipeline ran on a merge commit.
//
// Seq and Tries are set by the store. Seq adds 1 each time the event is
// reported again, and Tries counts the checks that failed since the last
// report.
type CIEvent struct {
	Instance, Project, Head string
	IID, Seq                int64
	Tries                   int
}

// AddCIEvent stores ev, due now, and tells every pod. An event that is stored
// already is merged into its row, with all its tries again. The case of the
// project path does not matter. The signal is part of the statement, so it goes
// out only with the row.
func (s *Store) AddCIEvent(ctx context.Context, ev CIEvent) error {
	_, err := s.pool.Exec(ctx, `WITH up AS (
			INSERT INTO ci_events (instance, project, head, mr_iid) VALUES ($1, lower($2), $3, $4)
			ON CONFLICT (instance, project, head, mr_iid)
			DO UPDATE SET seq = ci_events.seq + 1, tries = 0, next_try = now())
		SELECT pg_notify('`+signalChannel+`', '{"kind":"`+SignalCI+`"}')`,
		ev.Instance, ev.Project, ev.Head, ev.IID)
	if err != nil {
		return fmt.Errorf("store: add ci event: %w", err)
	}
	return nil
}

// NextCIEvent returns the due event that waits the longest. It stays stored
// until FinishCIEvent or RetryCIEvent, so it is not lost with the pod that
// checks it. Only the leader calls it: nothing marks the event as taken.
func (s *Store) NextCIEvent(ctx context.Context) (ev CIEvent, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT instance, project, head, mr_iid, seq, tries FROM ci_events
		WHERE next_try <= now() ORDER BY next_try LIMIT 1`).
		Scan(&ev.Instance, &ev.Project, &ev.Head, &ev.IID, &ev.Seq, &ev.Tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return CIEvent{}, false, nil
	}
	if err != nil {
		return CIEvent{}, false, fmt.Errorf("store: next ci event: %w", err)
	}
	return ev, true, nil
}

// FinishCIEvent deletes ev, as NextCIEvent gave it, after its check. An event
// that was reported again meanwhile stays: the check may have come before that
// change.
func (s *Store) FinishCIEvent(ctx context.Context, ev CIEvent) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM ci_events
		WHERE instance = $1 AND project = $2 AND head = $3 AND mr_iid = $4 AND seq = $5`,
		ev.Instance, ev.Project, ev.Head, ev.IID, ev.Seq)
	if err != nil {
		return fmt.Errorf("store: finish ci event: %w", err)
	}
	return nil
}

// RetryCIEvent counts a failed check of ev, as NextCIEvent gave it, and makes
// it due again after that time. When maxTries checks have failed, it deletes ev
// and givenUp is true. An event that was reported again meanwhile stays as it
// is, due with all its tries.
func (s *Store) RetryCIEvent(ctx context.Context, ev CIEvent, after time.Duration, maxTries int) (givenUp bool, err error) {
	err = s.pool.QueryRow(ctx, `WITH later AS (
			UPDATE ci_events SET tries = tries + 1, next_try = now() + $6::float8 * interval '1 second'
			WHERE instance = $1 AND project = $2 AND head = $3 AND mr_iid = $4 AND seq = $5 AND tries + 1 < $7),
		gone AS (
			DELETE FROM ci_events
			WHERE instance = $1 AND project = $2 AND head = $3 AND mr_iid = $4 AND seq = $5 AND tries + 1 >= $7
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM gone)`,
		ev.Instance, ev.Project, ev.Head, ev.IID, ev.Seq, after.Seconds(), maxTries).Scan(&givenUp)
	if err != nil {
		return false, fmt.Errorf("store: retry ci event: %w", err)
	}
	return givenUp, nil
}

// PostponeCIEvents makes the due events of an instance that can't be asked now
// due again after that time. It counts no try: nothing was checked.
func (s *Store) PostponeCIEvents(ctx context.Context, instance string, after time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE ci_events SET next_try = now() + $2::float8 * interval '1 second'
		WHERE instance = $1 AND next_try <= now()`, instance, after.Seconds())
	if err != nil {
		return fmt.Errorf("store: postpone ci events: %w", err)
	}
	return nil
}
