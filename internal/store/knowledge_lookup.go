package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// LookupRecord is the lookup of a run, made or repeated. A later push with the
// same Key repeats it when it Ended. AdminNote is the exact text when the run's
// note can hide it: only admins may read it, and the tokens then.
type LookupRecord struct {
	Key       string
	Ended     bool
	AdminNote string
	At        time.Time
}

// RunLookup returns the lookup of run runID; found is false when it has none.
func (s *Store) RunLookup(ctx context.Context, runID string) (rec LookupRecord, found bool, err error) {
	if !validUUID(runID) {
		return LookupRecord{}, false, nil
	}
	err = s.pool.QueryRow(ctx, `SELECT key, ended, admin_note, at FROM knowledge_lookups WHERE run_id = $1::uuid`, runID).
		Scan(&rec.Key, &rec.Ended, &rec.AdminNote, &rec.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return LookupRecord{}, false, nil
	}
	if err != nil {
		return LookupRecord{}, false, err
	}
	return rec, true, nil
}

// LastLookup returns the lookup of the newest run before runID on its merge
// request that has one, with the calls in their order. That run can be an earlier
// attempt of the same review. The lookup can have failed: see Ended.
func (s *Store) LastLookup(ctx context.Context, runID string) (rec LookupRecord, rows []knowledge.Row, found bool, err error) {
	if !validUUID(runID) {
		return LookupRecord{}, nil, false, nil
	}
	// One snapshot: the calls are the ones of the record.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return LookupRecord{}, nil, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only

	var from string
	err = tx.QueryRow(ctx, `SELECT r.id::text, l.key, l.ended, l.admin_note, l.at
		FROM runs a
			JOIN runs r ON r.instance = a.instance AND r.project_id = a.project_id AND r.mr_iid = a.mr_iid
			JOIN knowledge_lookups l ON l.run_id = r.id
		WHERE a.id = $1::uuid AND (r.created_at, r.id) < (a.created_at, a.id)
		ORDER BY r.created_at DESC, r.id DESC LIMIT 1`, runID).
		Scan(&from, &rec.Key, &rec.Ended, &rec.AdminNote, &rec.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return LookupRecord{}, nil, false, nil
	}
	if err != nil {
		return LookupRecord{}, nil, false, err
	}
	if rows, err = runKnowledgeRows(ctx, tx, from); err != nil {
		return LookupRecord{}, nil, false, err
	}
	return rec, rows, true, nil
}

// LookupUsage is what one lookup, or one Test of the knowledge base, used of a
// model. A Test has no RunID, and a Test of a source no MR and no ProjectPath.
// EntryTeam is the team of a team's Entry. Team is the owner team of a team
// source's Test. Else it is 0, and the owner team is the one that the
// repository has now.
type LookupUsage struct {
	RunID           string
	MR              MRKey
	ProjectPath     string
	Entry           EntryRef
	Provider, Model string
	EntryTeam       int64
	Team            int64
	At              time.Time
	Usage           toolcall.Usage
}

// AddLookupUsage stores the tokens of a lookup or a Test. With a run that is
// gone it stores nothing, and that is no error: a run can be removed while its
// lookup runs.
//
// A provider names only some of cache_read, cache_write and reasoning: the
// OpenAI format has no cache write. When it reported its usage, a kind that it
// did not name is stored as 0. It is NULL, so not known, only when Missing says
// that the usage of a request did not come. So a lookup is in TokenSum.Unknown
// only for that.
func (s *Store) AddLookupUsage(ctx context.Context, u LookupUsage) error {
	var runID *string // NULL for a Test
	if u.RunID != "" {
		if !validUUID(u.RunID) {
			return fmt.Errorf("store: run %q not found", u.RunID)
		}
		runID = &u.RunID
	}
	part := func(n *int64) *int64 {
		if n == nil && !u.Usage.Missing {
			return new(int64)
		}
		return n
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO lookup_usage (run_id, instance, project_id, project_path, mr_iid,
			provider, model, source, team_id, entry_id, owner_team_id,
			reported_at, tokens_in, tokens_out, cache_read, cache_write, reasoning, missing)
		VALUES ($1::uuid, $2::text, $3::bigint, $4::text, $5::bigint,
			$6::text, $7::text, CASE WHEN $8::text = 'team' THEN 'team' ELSE 'global' END,
			CASE WHEN $8::text = 'team' THEN $9::bigint END, $10::text,
			COALESCE(NULLIF($11::bigint, 0), `+ownerTeamSQL("$2::text", "$4::text")+`),
			$12::timestamptz, $13::bigint, $14::bigint, $15::bigint, $16::bigint, $17::bigint, $18::boolean)`,
		runID, u.MR.Instance, u.MR.ProjectID, u.ProjectPath, u.MR.IID,
		u.Provider, u.Model, u.Entry.Source, u.EntryTeam, u.Entry.ID, u.Team,
		u.At, u.Usage.In, u.Usage.Out, part(u.Usage.CacheRead), part(u.Usage.CacheWrite), part(u.Usage.Reasoning), u.Usage.Missing)
	if isForeignKeyViolation(err) { // the only foreign key is the run
		return nil
	}
	return err
}

// RunLookupUsage returns the tokens of the lookups of run runID. missing says
// that a provider reported no usage for a request, so the real number is
// higher. found is false when no lookup of the run asked a model.
func (s *Store) RunLookupUsage(ctx context.Context, runID string) (t TokenSum, missing, found bool, err error) {
	if !validUUID(runID) {
		return TokenSum{}, false, false, nil
	}
	err = s.pool.QueryRow(ctx, `SELECT `+tokenSumColumns+`, COALESCE(bool_or(missing), false), count(*) > 0
		FROM lookup_usage WHERE run_id = $1::uuid`, runID).Scan(append(t.dests(), &missing, &found)...)
	return t, missing, found, err
}
