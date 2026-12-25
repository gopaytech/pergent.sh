package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/knowledge"
)

// The knowledge base: the sources a review reads docs from, what a repository
// switched off and what each review read. No text of a doc is stored, and a
// header value only sealed. The lookups and their tokens are in
// knowledge_lookup.go.
//
// Locks are taken in one order: teams by ID, then sources by ID, then the
// rows that name a source. A removal of a team or a source holds it and then
// removes or changes those rows, so a write locks what it names first.

// KnowledgeSource is a knowledge source as it is stored. A team's source
// serves that team's repositories. A global one (TeamID 0) serves the
// repositories of the teams in Teams. HeaderSealed is the header value sealed
// with PERGENT_SH_SECRET_KEY.
type KnowledgeSource struct {
	ID                        string
	TeamID                    int64 // 0: global
	Name, Description, URL    string
	HeaderName                string
	HeaderSealed              []byte
	ServerName, ServerVersion string
	Tools                     []knowledge.Tool
	Teams                     []int64
	CreatedAt, UpdatedAt      time.Time
}

// Open is the source as a read takes it, with the header value opened by
// open. A value that can't be opened sets HeaderBroken.
func (k KnowledgeSource) Open(open func([]byte) ([]byte, error)) knowledge.Source {
	out := knowledge.Source{ID: k.ID, Name: k.Name, Description: k.Description, URL: k.URL, HeaderName: k.HeaderName, Tools: k.Tools}
	value, err := open(k.HeaderSealed)
	if err != nil {
		out.HeaderBroken = true
		return out
	}
	out.HeaderValue = string(value)
	return out
}

const knowledgeSourceColumns = `k.id, COALESCE(k.team_id, 0), k.name, k.description, k.url, k.header_name, k.header_sealed,
	k.server_name, k.server_version, k.tools,
	ARRAY(SELECT t.team_id FROM knowledge_source_teams t WHERE t.source_id = k.id ORDER BY t.team_id),
	k.created_at, k.updated_at`

func scanKnowledgeSource(row pgx.Row) (KnowledgeSource, error) {
	var k KnowledgeSource
	var tools []byte
	if err := row.Scan(&k.ID, &k.TeamID, &k.Name, &k.Description, &k.URL, &k.HeaderName, &k.HeaderSealed,
		&k.ServerName, &k.ServerVersion, &tools, &k.Teams, &k.CreatedAt, &k.UpdatedAt); err != nil {
		return KnowledgeSource{}, err
	}
	if err := json.Unmarshal(tools, &k.Tools); err != nil {
		return KnowledgeSource{}, fmt.Errorf("store: knowledge source %s tools: %w", k.ID, err)
	}
	return k, nil
}

func (s *Store) knowledgeSources(ctx context.Context, where string, args ...any) ([]KnowledgeSource, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+knowledgeSourceColumns+` FROM knowledge_sources k `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (KnowledgeSource, error) { return scanKnowledgeSource(row) })
}

// KnowledgeSources returns the sources of team teamID, or with 0 every global
// one, oldest first.
func (s *Store) KnowledgeSources(ctx context.Context, teamID int64) ([]KnowledgeSource, error) {
	return s.knowledgeSources(ctx, `WHERE COALESCE(k.team_id, 0) = $1 ORDER BY k.created_at, k.id`, teamID)
}

// KnowledgeSourcesFor returns the sources the repositories of team teamID
// use: the team's own, then the global ones assigned to it, oldest first in
// each. The order decides which source reads a link that 2 of them match.
func (s *Store) KnowledgeSourcesFor(ctx context.Context, teamID int64) ([]KnowledgeSource, error) {
	return s.knowledgeSources(ctx, `WHERE k.team_id = $1
		OR (k.team_id IS NULL AND EXISTS (SELECT 1 FROM knowledge_source_teams a WHERE a.source_id = k.id AND a.team_id = $1))
		ORDER BY k.team_id IS NULL, k.created_at, k.id`, teamID)
}

// KnowledgeSource returns the source id; found is false when there is none.
func (s *Store) KnowledgeSource(ctx context.Context, id string) (KnowledgeSource, bool, error) {
	k, err := scanKnowledgeSource(s.pool.QueryRow(ctx, `SELECT `+knowledgeSourceColumns+`
		FROM knowledge_sources k WHERE k.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return KnowledgeSource{}, false, nil
	}
	if err != nil {
		return KnowledgeSource{}, false, err
	}
	return k, true, nil
}

// knowledgeToolsParam is the jsonb value of a source's tools.
func knowledgeToolsParam(tools []knowledge.Tool) ([]byte, error) {
	if tools == nil {
		tools = []knowledge.Tool{}
	}
	b, err := json.Marshal(tools)
	if err != nil {
		return nil, fmt.Errorf("store: knowledge tools: %w", err)
	}
	return b, nil
}

// lockKnowledgeTeams takes KEY SHARE, by ID, on every team a write of the
// source sourceID ("" for a new one) can meet: teams, the teams it is assigned
// to now and the team that owns it. A removal of a team holds the team and then
// removes its sources and assignments. A team that isn't there is left to the
// foreign key.
func lockKnowledgeTeams(ctx context.Context, tx pgx.Tx, sourceID string, teams []int64) error {
	_, err := tx.Exec(ctx, `SELECT id FROM teams WHERE id = ANY($1)
			OR id IN (SELECT team_id FROM knowledge_source_teams WHERE source_id = $2)
			OR id IN (SELECT team_id FROM knowledge_sources WHERE id = $2)
		ORDER BY id FOR KEY SHARE`, teams, sourceID)
	return err
}

// lockKnowledgeSources takes KEY SHARE, by ID, on those of the sources ids
// that are there, and returns them. A removal of a source, also with its team,
// holds the source and then writes the rows that name it, so whoever writes
// such rows takes this first.
func lockKnowledgeSources(ctx context.Context, tx pgx.Tx, ids []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM knowledge_sources WHERE id = ANY($1) ORDER BY id FOR KEY SHARE`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// writeKnowledgeTeams assigns the source to teams; a team named twice is
// assigned once.
func writeKnowledgeTeams(ctx context.Context, tx pgx.Tx, sourceID string, teams []int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO knowledge_source_teams (source_id, team_id)
		SELECT $1::text, unnest($2::bigint[]) ON CONFLICT DO NOTHING`, sourceID, teams)
	return err
}

// CreateKnowledgeSource adds k with its teams and returns its ID; k.ID is
// ignored, and its times are stored as they are. A name that its team, or
// for a global source another global one, already uses, ignoring case, is
// ErrNameTaken.
func (s *Store) CreateKnowledgeSource(ctx context.Context, k KnowledgeSource) (id string, err error) {
	tools, err := knowledgeToolsParam(k.Tools)
	if err != nil {
		return "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := lockKnowledgeTeams(ctx, tx, "", append(slices.Clone(k.Teams), k.TeamID)); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO knowledge_sources (team_id, name, description, url, header_name, header_sealed,
			server_name, server_version, tools, created_at, updated_at)
		VALUES (NULLIF($1::bigint, 0), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id`,
		k.TeamID, k.Name, k.Description, k.URL, k.HeaderName, k.HeaderSealed,
		k.ServerName, k.ServerVersion, tools, k.CreatedAt, k.UpdatedAt).Scan(&id)
	if isUniqueViolation(err) {
		return "", ErrNameTaken
	}
	if err != nil {
		return "", err
	}
	if err := writeKnowledgeTeams(ctx, tx, id, k.Teams); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

// UpdateKnowledgeSource replaces the source k.ID and its teams with k. Its
// team and creation time never change, and with an empty HeaderSealed the
// stored value stays. found is false when there is no such source. A name
// taken is ErrNameTaken.
func (s *Store) UpdateKnowledgeSource(ctx context.Context, k KnowledgeSource) (found bool, err error) {
	tools, err := knowledgeToolsParam(k.Tools)
	if err != nil {
		return false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := lockKnowledgeTeams(ctx, tx, k.ID, k.Teams); err != nil {
		return false, err
	}
	sealed := k.HeaderSealed
	if len(sealed) == 0 {
		sealed = nil // NULL: an empty value is no value
	}
	tag, err := tx.Exec(ctx, `UPDATE knowledge_sources SET name = $2, description = $3, url = $4, header_name = $5,
			header_sealed = COALESCE($6, header_sealed), server_name = $7, server_version = $8, tools = $9, updated_at = $10
		WHERE id = $1`, k.ID, k.Name, k.Description, k.URL, k.HeaderName,
		sealed, k.ServerName, k.ServerVersion, tools, k.UpdatedAt)
	if isUniqueViolation(err) {
		return false, ErrNameTaken
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM knowledge_source_teams WHERE source_id = $1`, k.ID); err != nil {
		return false, err
	}
	if err := writeKnowledgeTeams(ctx, tx, k.ID, k.Teams); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// DeleteKnowledgeSource removes the source, with its teams and the switches
// repositories set on it. What reviews read from it stays, with its name.
// found is false when there is no such source.
func (s *Store) DeleteKnowledgeSource(ctx context.Context, id string) (found bool, err error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM knowledge_sources WHERE id = $1`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// KnowledgeHeader is the sealed header value of the source with the name Source.
type KnowledgeHeader struct {
	Source string
	Sealed []byte
}

// KnowledgeHeaders returns the sealed header value of every source.
func (s *Store) KnowledgeHeaders(ctx context.Context) ([]KnowledgeHeader, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, header_sealed FROM knowledge_sources`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[KnowledgeHeader])
}

// KnowledgeOff returns what the repository project on instance (matched
// ignoring case) switched off.
func (s *Store) KnowledgeOff(ctx context.Context, instance, project string) (knowledge.Off, error) {
	return knowledgeOff(ctx, s.pool, instance, project)
}

// knowledgeOff is KnowledgeOff on the pool or in a transaction.
func knowledgeOff(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, instance, project string) (knowledge.Off, error) {
	rows, err := q.Query(ctx, `SELECT source_id, tool FROM knowledge_repo_off
		WHERE instance = $1 AND lower(project) = lower($2)`, instance, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := knowledge.Off{}
	for rows.Next() {
		var sw knowledge.Switch
		if err := rows.Scan(&sw.Source, &sw.Tool); err != nil {
			return nil, err
		}
		out[sw] = true
	}
	return out, rows.Err()
}

// lockKnowledgeRepo takes a transaction-scoped lock on the switches of one
// repository, as lockMR does for a merge request, so 2 saves of it run one
// after the other. There is no row to lock: a repository of the config file has
// none. It is taken before the locks on the sources, and only here.
func lockKnowledgeRepo(ctx context.Context, tx pgx.Tx, instance, project string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('knowledge/' || $1::text || '/' || lower($2::text), 0))`,
		instance, project)
	return err
}

// SetKnowledgeOff replaces the switches shown, of the repository project on
// instance, with what off has for them. Every other switch stays, and those of
// a source that was removed are left out. It returns all that the repository
// switched off before and after, so that the caller can tell what this save
// changed.
func (s *Store) SetKnowledgeOff(ctx context.Context, instance, project string, shown []knowledge.Switch, off knowledge.Off) (before, after knowledge.Off, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := lockKnowledgeRepo(ctx, tx, instance, project); err != nil {
		return nil, nil, err
	}
	sources, tools := make([]string, len(shown)), make([]string, len(shown))
	for i, sw := range shown {
		sources[i], tools[i] = sw.Source, sw.Tool
	}
	there, err := lockKnowledgeSources(ctx, tx, sources)
	if err != nil {
		return nil, nil, err
	}
	if before, err = knowledgeOff(ctx, tx, instance, project); err != nil {
		return nil, nil, err
	}
	var offSources, offTools []string
	for _, sw := range shown {
		if off[sw] && slices.Contains(there, sw.Source) {
			offSources, offTools = append(offSources, sw.Source), append(offTools, sw.Tool)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM knowledge_repo_off
		WHERE instance = $1 AND lower(project) = lower($2)
			AND (source_id, tool) IN (SELECT u.source, u.tool FROM unnest($3::text[], $4::text[]) AS u(source, tool))`,
		instance, project, sources, tools); err != nil {
		return nil, nil, err
	}
	// shown may name a switch twice.
	if _, err := tx.Exec(ctx, `INSERT INTO knowledge_repo_off (instance, project, source_id, tool)
		SELECT $1::text, $2::text, u.source, u.tool FROM unnest($3::text[], $4::text[]) AS u(source, tool)
		ON CONFLICT DO NOTHING`, instance, project, offSources, offTools); err != nil {
		return nil, nil, err
	}
	if after, err = knowledgeOff(ctx, tx, instance, project); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// SetRunKnowledge replaces what run runID read, the note that says why it read
// nothing, and the record of its lookup; with a nil rec it has none. A row whose
// source was removed is stored with no source ID. An unknown run is an error.
func (s *Store) SetRunKnowledge(ctx context.Context, runID string, rows []knowledge.Row, note string, rec *LookupRecord) error {
	if !validUUID(runID) {
		return fmt.Errorf("store: run %q not found", runID)
	}
	var named []string
	for _, r := range rows {
		if r.SourceID != "" {
			named = append(named, r.SourceID)
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The lock keeps these sources until the rows that name them are stored.
	there, err := lockKnowledgeSources(ctx, tx, named)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE runs SET knowledge_note = $2 WHERE id = $1::uuid`, runID, note)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: run %s not found", runID)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM run_knowledge WHERE run_id = $1::uuid`, runID); err != nil {
		return err
	}
	for i, r := range rows {
		var sourceID *string
		if slices.Contains(there, r.SourceID) {
			sourceID = &r.SourceID
		}
		var readAt *time.Time // NULL for a row that was not read
		if !r.ReadAt.IsZero() {
			readAt = &r.ReadAt
		}
		if _, err := tx.Exec(ctx, `INSERT INTO run_knowledge (run_id, position, link, source_id, source, tool, name,
				result, chars, reason, read_at, arguments, redacted)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			runID, i, r.Link, sourceID, r.Source, r.Tool, r.Name, string(r.Result), r.Chars, r.Reason, readAt,
			r.Arguments, r.Redacted); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM knowledge_lookups WHERE run_id = $1::uuid`, runID); err != nil {
		return err
	}
	if rec != nil {
		if _, err := tx.Exec(ctx, `INSERT INTO knowledge_lookups (run_id, key, ended, admin_note, at)
			VALUES ($1::uuid, $2, $3, $4, $5)`, runID, rec.Key, rec.Ended, rec.AdminNote, rec.At); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RunKnowledge returns what run runID read, in the order of the calls, or of
// the links for an old run, and its note. An unknown run has neither.
func (s *Store) RunKnowledge(ctx context.Context, runID string) ([]knowledge.Row, string, error) {
	if !validUUID(runID) {
		return nil, "", nil
	}
	var note string
	err := s.pool.QueryRow(ctx, `SELECT knowledge_note FROM runs WHERE id = $1::uuid`, runID).Scan(&note)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	rows, err := runKnowledgeRows(ctx, s.pool, runID)
	if err != nil {
		return nil, "", err
	}
	return rows, note, nil
}

// runKnowledgeRows returns the rows of run runID by position, on the pool or in
// a transaction.
func runKnowledgeRows(ctx context.Context, q rowsQuerier, runID string) ([]knowledge.Row, error) {
	rows, err := q.Query(ctx, `SELECT link, COALESCE(source_id, ''), source, tool, name, result, chars, reason, read_at,
			arguments, redacted
		FROM run_knowledge WHERE run_id = $1::uuid ORDER BY position`, runID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (knowledge.Row, error) {
		var r knowledge.Row
		var readAt *time.Time
		err := row.Scan(&r.Link, &r.SourceID, &r.Source, &r.Tool, &r.Name, &r.Result, &r.Chars, &r.Reason, &readAt,
			&r.Arguments, &r.Redacted)
		r.ReadAt = deref(readAt)
		return r, err
	})
}

// DropRunKnowledge marks the docs run runID read as dropped: they were too
// large for the inputs of its Job.
func (s *Store) DropRunKnowledge(ctx context.Context, runID string) error {
	if !validUUID(runID) {
		return fmt.Errorf("store: run %q not found", runID)
	}
	_, err := s.pool.Exec(ctx, `UPDATE run_knowledge SET result = 'dropped' WHERE run_id = $1::uuid AND result = 'read'`, runID)
	return err
}

// KnowledgeHealth is how the calls of a source went. Read is the ones that
// worked: also a search, and a doc that was dropped later.
type KnowledgeHealth struct {
	Read, Failed int
	LastError    string // the reason of the newest failed call
}

// KnowledgeHealth returns the health of the sources ids from the calls at
// since or later. A source with no call in that time is not in the map. One
// call counts once, also when several runs stored it: a later attempt and a
// backup model store the rows of the calls they reuse.
func (s *Store) KnowledgeHealth(ctx context.Context, ids []string, since time.Time) (map[string]KnowledgeHealth, error) {
	rows, err := s.pool.Query(ctx, `SELECT source_id,
			count(DISTINCT (link, source_id, tool, arguments, read_at)) FILTER (WHERE result IN ('read', 'searched', 'dropped')),
			count(DISTINCT (link, source_id, tool, arguments, read_at)) FILTER (WHERE result = 'failed'),
			COALESCE((array_agg(reason ORDER BY read_at DESC) FILTER (WHERE result = 'failed'))[1], '')
		FROM run_knowledge WHERE source_id = ANY($1) AND read_at >= $2
		GROUP BY source_id`, ids, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]KnowledgeHealth{}
	for rows.Next() {
		var id string
		var h KnowledgeHealth
		if err := rows.Scan(&id, &h.Read, &h.Failed, &h.LastError); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// EndedRuns returns those of runIDs that need no docs any more: a newer push or
// the close of the change ended the run, or it is gone.
func (s *Store) EndedRuns(ctx context.Context, runIDs []string) ([]string, error) {
	return s.queryIDs(ctx, `SELECT u.id::text FROM unnest($1::uuid[]) AS u(id)
		WHERE NOT EXISTS (SELECT 1 FROM runs r WHERE r.id = u.id AND r.state IN ('queued', 'running', 'waiting'))`, runIDs)
}

// ReleaseKnowledgeWait makes these runs and their reviewers due at now, when
// they are queued for a later time: they waited for their docs.
func (s *Store) ReleaseKnowledgeWait(ctx context.Context, runIDs []string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// Runs before reviewers: the order of locks of a multi review.
	for _, q := range []string{
		`UPDATE runs SET not_before = $2 WHERE id = ANY($1::uuid[]) AND state = 'queued' AND not_before > $2`,
		`UPDATE review_members SET not_before = $2 WHERE run_id = ANY($1::uuid[]) AND state = 'queued' AND not_before > $2`,
	} {
		if _, err := tx.Exec(ctx, q, runIDs, now); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
