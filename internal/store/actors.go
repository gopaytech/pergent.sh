package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrActorOpen is returned by OpenActor for a name whose actor is not
	// closed yet.
	ErrActorOpen = errors.New("store: actor is open already")
	// ErrActorClosed is returned by PutActorStatus for an actor that was
	// closed, or whose token hash is not the stored one any more (the name
	// was opened again for a new actor).
	ErrActorClosed = errors.New("store: actor is closed")
	// ErrActorUnknown is returned by PutActorStatus for a name that no actor
	// was opened with.
	ErrActorUnknown = errors.New("store: no such actor")
)

// ActorRun is one actor pergent.sh created on Substrate. Name is the Job name
// the engine picked. Kind is "review" or "security". TokenHash is the SHA-256
// of the actor's result token: the token itself is never stored. Closed is
// set on read; OpenActor ignores it.
type ActorRun struct {
	Name, Kind, Address, Atespace string
	TokenHash                     []byte
	Closed                        bool
}

// OpenActor records the actor a, created at now, and takes its name: while the
// actor is open, OpenActor of the same name changes nothing and returns
// ErrActorOpen. Of any number of callers at the same time, one gets the name.
// The row of a closed actor is replaced: every field is overwritten, created_at
// is now, closed_at is cleared and the old status rows of that name are
// deleted, in one transaction, so a launch again never sees the statuses of the
// actor before.
func (s *Store) OpenActor(ctx context.Context, a ActorRun, now time.Time) error {
	if a.Name == "" {
		return errors.New("store: actor name is empty")
	}
	if len(a.TokenHash) == 0 {
		return errors.New("store: actor token hash is empty")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The conflict branch locks the row, so a PutActorStatus or a CloseActor
	// on the old actor waits for this transaction and then sees the new one.
	tag, err := tx.Exec(ctx, `INSERT INTO actor_runs (name, kind, token_hash, address, atespace, created_at, closed_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULL)
		ON CONFLICT (name) DO UPDATE SET kind = EXCLUDED.kind, token_hash = EXCLUDED.token_hash,
			address = EXCLUDED.address, atespace = EXCLUDED.atespace, created_at = EXCLUDED.created_at, closed_at = NULL
			WHERE actor_runs.closed_at IS NOT NULL`,
		a.Name, a.Kind, a.TokenHash, a.Address, a.Atespace, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrActorOpen // the row is there and it is open
	}
	if _, err := tx.Exec(ctx, `DELETE FROM actor_status WHERE name = $1`, a.Name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CloseActor marks the actor closed at now. A closed actor takes no more
// status. Closing an actor that is closed already, or that is unknown, is not
// an error and changes nothing.
func (s *Store) CloseActor(ctx context.Context, name string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE actor_runs SET closed_at = $2 WHERE name = $1 AND closed_at IS NULL`, name, now)
	return err
}

// ActorRun returns the actor name. found is false when there is none.
func (s *Store) ActorRun(ctx context.Context, name string) (a ActorRun, found bool, err error) {
	var closed *time.Time
	err = s.pool.QueryRow(ctx, `SELECT name, kind, token_hash, address, atespace, closed_at FROM actor_runs WHERE name = $1`, name).
		Scan(&a.Name, &a.Kind, &a.TokenHash, &a.Address, &a.Atespace, &closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorRun{}, false, nil
	}
	if err != nil {
		return ActorRun{}, false, err
	}
	a.Closed = closed != nil
	return a, true, nil
}

// ActorOwner says which row of the store owns an actor, found by its Job
// name. Recorded is true when a run, a review member or a security scan has
// that name. Running is true when one of them is in the state the engine
// still waits for: a run or a scan in state running, or a member in state
// running whose review still waits for its members. A row that was postponed,
// queued again, ended or superseded does not count. RunID is the run, or the
// review's first run for a member; ScanID is the scan. Both are empty when
// nothing is recorded.
type ActorOwner struct {
	Recorded, Running bool
	RunID, ScanID     string
}

// ActorOwner looks the Job name up in runs (the judge of a multi review is a
// run), review_members and security_scans. When more than one row has the
// name, a row that is running wins.
func (s *Store) ActorOwner(ctx context.Context, name string) (ActorOwner, error) {
	if name == "" {
		return ActorOwner{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT 'run', id::text, state = 'running' FROM runs WHERE job_name = $1 AND job_name <> ''
		UNION ALL
		SELECT 'member', m.run_id::text, m.state = 'running' AND `+reviewMemberRunWaitsSQL+` FROM review_members m WHERE m.job_name = $1 AND m.job_name <> ''
		UNION ALL
		SELECT 'scan', id::text, state = 'running' FROM security_scans WHERE job_name = $1 AND job_name <> ''`, name)
	if err != nil {
		return ActorOwner{}, err
	}
	defer rows.Close()
	var out ActorOwner
	for rows.Next() {
		var kind, id string
		var running bool
		if err := rows.Scan(&kind, &id, &running); err != nil {
			return ActorOwner{}, err
		}
		if out.Recorded && (out.Running || !running) {
			continue // keep the first running row, or the first row
		}
		out.Recorded, out.Running = true, running
		out.RunID, out.ScanID = "", ""
		switch kind {
		case "scan":
			out.ScanID = id
		default:
			out.RunID = id
		}
	}
	if err := rows.Err(); err != nil {
		return ActorOwner{}, err
	}
	return out, nil
}

// ActorStatus is the first status an actor reported for one step ("bundle",
// "checkout" or "exit").
type ActorStatus struct {
	Step      string
	ExitCode  int
	LogTail   string
	UpdatedAt time.Time
}

// PutActorStatus stores st for the actor name and returns the status that is
// stored for its step. The first one of a step stays: a second one changes
// nothing, not its time either, and the first is returned. Else an agent could
// post again and again to look as if its run just ended, or change how its
// checkout ended. tokenHash must be the hash stored for the actor now: the caller
// checked the token against it, and a name that was opened again since has
// another hash, so a status of the old actor is never written to the new one.
// It is one statement that takes a share lock on the actor's row while it
// checks that the actor is open and the hash matches. CloseActor needs a
// stronger lock, so it waits for the write, and a write that starts after the
// close finds the actor closed. A closed actor, or a hash that does not match,
// is ErrActorClosed; a name that is not known is ErrActorUnknown. The log
// tail is cleaned (CleanText) so Postgres accepts it.
func (s *Store) PutActorStatus(ctx context.Context, name string, tokenHash []byte, st ActorStatus) (ActorStatus, error) {
	// The update sets nothing new. It is there because DO NOTHING returns no
	// row, and RETURNING then gives the row that was there.
	stored := ActorStatus{Step: st.Step}
	var code int32
	err := s.pool.QueryRow(ctx, `WITH live AS (SELECT name FROM actor_runs WHERE name = $1 AND closed_at IS NULL AND token_hash = $6 FOR SHARE)
		INSERT INTO actor_status (name, step, exit_code, log_tail, updated_at)
		SELECT live.name, $2::text, $3::integer, $4::text, $5::timestamptz FROM live
		ON CONFLICT (name, step) DO UPDATE SET step = EXCLUDED.step
		RETURNING exit_code, log_tail, updated_at`,
		name, st.Step, int32(st.ExitCode), CleanText(st.LogTail), st.UpdatedAt, tokenHash).
		Scan(&code, &stored.LogTail, &stored.UpdatedAt)
	if err == nil {
		stored.ExitCode = int(code)
		return stored, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ActorStatus{}, err
	}
	// Nothing was written: say why. An actor that is open but has another
	// hash was opened again, so it is closed for this call.
	var exists bool
	err = s.pool.QueryRow(ctx, `SELECT true FROM actor_runs WHERE name = $1`, name).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorStatus{}, fmt.Errorf("%w: %q", ErrActorUnknown, name)
	}
	if err != nil {
		return ActorStatus{}, err
	}
	return ActorStatus{}, ErrActorClosed
}

// ActorStatuses returns the statuses stored for the actor name, by step. It
// is empty, never nil, when there are none.
func (s *Store) ActorStatuses(ctx context.Context, name string) (map[string]ActorStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT step, exit_code, log_tail, updated_at FROM actor_status WHERE name = $1`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ActorStatus{}
	for rows.Next() {
		var st ActorStatus
		var code int32
		if err := rows.Scan(&st.Step, &code, &st.LogTail, &st.UpdatedAt); err != nil {
			return nil, err
		}
		st.ExitCode = int(code)
		out[st.Step] = st
	}
	return out, rows.Err()
}

// OpenActorsOlderThan returns the names of the actors that are not closed and
// were opened before the given time, oldest first. It is nil when there are
// none.
func (s *Store) OpenActorsOlderThan(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM actor_runs WHERE closed_at IS NULL AND created_at < $1
		ORDER BY created_at, name`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// openActorSQL is the condition of a run, a review member or a security scan
// whose actor is not closed yet. It names the empty job_name so the partial
// indexes on job_name can be used.
const openActorSQL = `runner = 'substrate' AND job_name <> ''
	AND job_name IN (SELECT a.name FROM actor_runs a WHERE a.closed_at IS NULL)`

// EndedRunsWithActor returns the runs that have a result or a failure and whose
// actor is still open, oldest report first. The actor of a superseded run goes
// with its cleanup (RunsToCleanUp). One that is marked cleaned up gets none, as a
// published run that a new review of the same head replaced, so it is here too.
// A reported run whose API client was removed may be in neither list: its actor
// goes with the sweep.
func (s *Store) EndedRunsWithActor(ctx context.Context) ([]Run, error) {
	return s.queryRuns(ctx, `SELECT `+runColumns+` FROM runs
		WHERE (state IN ('reported', 'published', 'publish_failed') OR (state = 'superseded' AND cleaned_up))
		  AND `+openActorSQL+`
		ORDER BY reported_at, id`)
}

// EndedReviewMembersWithActor is EndedRunsWithActor for review members, oldest
// member first (see ReviewMembersToCleanUp for the superseded ones).
func (s *Store) EndedReviewMembersWithActor(ctx context.Context) ([]ReviewMember, error) {
	return s.queryReviewMembers(ctx, `SELECT `+reviewMemberColumns+` FROM review_members
		WHERE state IN ('reported', 'done', 'failed', 'fell_back') AND `+openActorSQL)
}

// EndedSecurityScansWithActor is EndedRunsWithActor for security scans, the one
// that ended first at the front.
func (s *Store) EndedSecurityScansWithActor(ctx context.Context) ([]SecurityScan, error) {
	return s.querySecurityScans(ctx, `SELECT `+securityColumns+` FROM security_scans
		WHERE state IN ('complete', 'partial', 'failed') AND `+openActorSQL+`
		ORDER BY finished_at, id`)
}
