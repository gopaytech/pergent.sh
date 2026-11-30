package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RunDigest is a run as the dashboard lists it.
type RunDigest struct {
	ID                                          string
	MR                                          MRKey
	ProjectPath, HeadSHA, BaseSHA, TargetBranch string
	State                                       RunState
	FailureReason                               string
	// Title and WebURL fall back to the newest ones another run of the
	// merge request under the same project path has, for a run whose
	// dispatcher never read them (never from another path, which may be
	// one the reader can't see).
	Title, WebURL, SourceBranch, Author string
	// DispatchedAt and ReportedAt are zero until the run gets there.
	CreatedAt, DispatchedAt, ReportedAt time.Time
	// UpdatedAt is the latest of CreatedAt, DispatchedAt and ReportedAt.
	UpdatedAt time.Time
	// Outcome is the recorded decision's while the run is published, and
	// follows from the state otherwise (see outcomeSQL).
	Outcome string
	// OutcomeReason, DecisionStatus and Approved are the recorded
	// decision's ("", "", false before one).
	OutcomeReason, DecisionStatus string
	Approved                      bool
	// SkipReason is why a Skipped run was skipped or a Waiting run waits; ""
	// for any other run.
	SkipReason string
	// Attempts is how many attempts the review the run is one of has now,
	// the run included: 1 for a review that never fell back.
	Attempts int
}

// ReviewCursor is where a page of ReviewDigests starts: after the review
// updated at At whose newest run is ID.
type ReviewCursor struct {
	At time.Time
	ID string
}

// Visibility is which runs a reader may see: every run (All: an operator),
// or only the runs of Projects, each matched on its instance, lower-cased
// path and project ID together (see visibleCond). An empty list reads none.
type Visibility struct {
	All      bool
	Projects []VisibleProject
}

// none reports whether v lets nothing be read.
func (v Visibility) none() bool { return !v.All && len(v.Projects) == 0 }

// PathKey is a repository by its instance and lower-cased path.
type PathKey struct{ Instance, Path string }

// ReviewFilter selects the merge requests ReviewDigests lists, of the
// projects Visible lets be read.
type ReviewFilter struct {
	Visible Visibility
	// Since, when not zero, leaves out reviews last updated before it.
	Since time.Time
	// After, when not nil, starts the page after that review.
	After *ReviewCursor
	// Outcome, when not "", keeps only reviews with that outcome.
	Outcome string
	Limit   int
}

const zeroUUID = "00000000-0000-0000-0000-000000000000"

// visibleCond is the condition, ANDed to a query of runs r, that keeps the
// runs v lets be read, with its arrays as parameters $n to $n+3: "" and
// none for All. A run is read only when its instance, path and project ID
// are those of one visible project together (the last array, of
// "instance\npath\nID" keys), so a run of an earlier project at a path now
// held by another (deleted, renamed or transferred), or of a project with
// the same path or ID on another instance, stays hidden. The three lists
// before it, each matched apart, show nothing more; they let the
// per-project indexes serve the query.
func visibleCond(v Visibility, n int) (string, []any) {
	return visibleCondOn(v, n, "r.instance", "r.project_path", "r.project_id")
}

// visibleCondOn is visibleCond for rows whose instance, path and project ID
// are the columns instanceCol, pathCol and idCol.
func visibleCondOn(v Visibility, n int, instanceCol, pathCol, idCol string) (string, []any) {
	if v.All {
		return "", nil
	}
	instances := make([]string, 0, len(v.Projects))
	paths := make([]string, 0, len(v.Projects))
	ids := make([]int64, 0, len(v.Projects))
	keys := make([]string, 0, len(v.Projects))
	for _, p := range v.Projects {
		path := strings.ToLower(p.Path)
		instances, paths, ids = append(instances, p.Instance), append(paths, path), append(ids, p.ID)
		keys = append(keys, p.Instance+"\n"+path+"\n"+strconv.FormatInt(p.ID, 10))
	}
	return fmt.Sprintf(` AND %[5]s = ANY($%[1]d::text[]) AND lower(%[6]s) = ANY($%[2]d::text[])
	  AND %[7]s = ANY($%[3]d::bigint[])
	  AND (%[5]s || E'\n' || lower(%[6]s) || E'\n' || %[7]s::text) = ANY($%[4]d::text[])`,
		n, n+1, n+2, n+3, instanceCol, pathCol, idCol), []any{instances, paths, ids, keys}
}

// outcomeSQL is run r's outcome: the recorded decision's once it is
// published, otherwise what its state says. A published run without a
// recorded decision (published before decisions were recorded) is
// "unknown": nothing is guessed. A skipped run (no skills) has its own
// outcome, "skipped": it was not reviewed, and it is neither running,
// failed nor superseded. A run dropped for the next entry of its chain is
// "fell_back". A multi review waiting for its members is running.
const outcomeSQL = `(CASE r.state
	WHEN 'queued' THEN 'running'
	WHEN 'running' THEN 'running'
	WHEN 'reported' THEN CASE WHEN r.failure_reason <> '' THEN 'failed' ELSE 'running' END
	WHEN 'superseded' THEN CASE WHEN r.outcome = 'fell_back' THEN 'fell_back' ELSE 'superseded' END
	WHEN 'skipped' THEN 'skipped'
	WHEN 'waiting' THEN CASE WHEN r.skip_reason = 'review_members' THEN 'running' ELSE 'waiting' END
	WHEN 'publish_failed' THEN 'failed'
	ELSE COALESCE(NULLIF(r.outcome, ''), 'unknown') END)`

// digestColumns are a RunDigest's columns, of runs r. The attempts are the
// review's first run and the runs that point at it (runs_attempt_of_idx).
const digestColumns = `r.id::text, r.instance, r.project_id, r.mr_iid, r.project_path, r.head_sha, r.base_sha,
	r.target_branch, r.state, r.failure_reason,
	COALESCE(NULLIF(r.title, ''), (SELECT t.title FROM runs t
		WHERE t.instance = r.instance AND t.project_id = r.project_id AND t.mr_iid = r.mr_iid AND t.title <> ''
		  AND lower(t.project_path) = lower(r.project_path)
		ORDER BY t.created_at DESC, t.id DESC LIMIT 1), ''),
	COALESCE(NULLIF(r.web_url, ''), (SELECT t.web_url FROM runs t
		WHERE t.instance = r.instance AND t.project_id = r.project_id AND t.mr_iid = r.mr_iid AND t.web_url <> ''
		  AND lower(t.project_path) = lower(r.project_path)
		ORDER BY t.created_at DESC, t.id DESC LIMIT 1), ''),
	r.source_branch, r.author, r.created_at, r.dispatched_at, r.reported_at, r.updated_at,
	` + outcomeSQL + `, r.outcome_reason, r.decision_status, r.approved, r.skip_reason,
	1 + (SELECT count(*) FROM runs a WHERE a.attempt_of = COALESCE(r.attempt_of, r.id))`

// reviewDigestsSQL lists the newest run of each merge request, read through
// runs_project_updated_idx: only the runs of the visible projects (visible,
// from visibleCond with n = 6) updated in the window ($1, before the cursor
// $2/$3) are looked at, each kept when no newer run of its merge request
// exists (runs_mr_idx). A review asked for through the API is not a merge
// request's review and is left out, for any visibility. $4 is the outcome
// filter (empty for any), $5 the limit.
func reviewDigestsSQL(visible string) string {
	return `SELECT ` + digestColumns + ` FROM runs r
	WHERE r.updated_at >= $1::timestamptz AND r.kind = 'mr'` + visible + `
	  AND ($2::timestamptz IS NULL OR (r.updated_at, r.id) < ($2::timestamptz, $3::uuid))
	  AND NOT EXISTS (SELECT 1 FROM runs n
		WHERE n.instance = r.instance AND n.project_id = r.project_id AND n.mr_iid = r.mr_iid
		  AND (n.created_at, n.id) > (r.created_at, r.id))
	  AND ($4 = '' OR ` + outcomeSQL + ` = $4)
	ORDER BY r.updated_at DESC, r.id DESC
	LIMIT $5`
}

// runStatsSQL counts the runs started since $1 that were reviewed or are
// being (not superseded, skipped or waiting for a start; a multi review waiting for
// its members is being reviewed), per project, by outcome, through
// runs_project_created_idx; visible is from visibleCond with n = 2.
func runStatsSQL(visible string) string {
	return `SELECT r.instance, lower(r.project_path), count(*),
		count(*) FILTER (WHERE r.state = 'published' AND r.approved),
		count(*) FILTER (WHERE ` + outcomeSQL + ` = 'blocking'),
		count(*) FILTER (WHERE ` + outcomeSQL + ` = 'failed')
	FROM runs r
	WHERE r.created_at >= $1
	  AND (r.state NOT IN ('superseded', 'skipped', 'waiting') OR (r.state = 'waiting' AND r.skip_reason = 'review_members'))` + visible + `
	GROUP BY r.instance, lower(r.project_path)`
}

func (s *Store) queryDigests(ctx context.Context, sql string, args ...any) ([]RunDigest, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunDigest
	for rows.Next() {
		var (
			d               RunDigest
			state           string
			dispatched, rep *time.Time
		)
		if err := rows.Scan(&d.ID, &d.MR.Instance, &d.MR.ProjectID, &d.MR.IID, &d.ProjectPath, &d.HeadSHA, &d.BaseSHA,
			&d.TargetBranch, &state, &d.FailureReason, &d.Title, &d.WebURL, &d.SourceBranch, &d.Author,
			&d.CreatedAt, &dispatched, &rep, &d.UpdatedAt, &d.Outcome, &d.OutcomeReason, &d.DecisionStatus,
			&d.Approved, &d.SkipReason, &d.Attempts); err != nil {
			return nil, err
		}
		d.State = RunState(state)
		d.DispatchedAt, d.ReportedAt = deref(dispatched), deref(rep)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ReviewDigests returns the newest run of each merge request of the
// projects f.Visible lets be read, the most recently updated first (ties by
// run ID, descending), at most f.Limit of them. A merge request whose
// newest run can't be read is left out.
func (s *Store) ReviewDigests(ctx context.Context, f ReviewFilter) ([]RunDigest, error) {
	if f.Visible.none() || f.Limit <= 0 {
		return nil, nil
	}
	var afterAt *time.Time
	afterID := zeroUUID
	if f.After != nil {
		if !validUUID(f.After.ID) {
			return nil, errors.New("store: malformed review cursor")
		}
		afterAt, afterID = &f.After.At, f.After.ID
	}
	cond, args := visibleCond(f.Visible, 6)
	return s.queryDigests(ctx, reviewDigestsSQL(cond), append([]any{f.Since, afterAt, afterID, f.Outcome, f.Limit}, args...)...)
}

// RunCounts counts a project's runs by outcome.
type RunCounts struct {
	Reviews, Approved, Blocking, Failed int
}

// RunStats counts the runs v lets be read started at or after since that
// weren't superseded, skipped or waiting for a start (a multi review waiting for its
// members counts), by project. Approved counts the runs the approve bot
// approved, also when the approval was withdrawn later.
func (s *Store) RunStats(ctx context.Context, v Visibility, since time.Time) (map[PathKey]RunCounts, error) {
	out := map[PathKey]RunCounts{}
	if v.none() {
		return out, nil
	}
	cond, args := visibleCond(v, 2)
	rows, err := s.pool.Query(ctx, runStatsSQL(cond), append([]any{since}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k PathKey
			c RunCounts
		)
		if err := rows.Scan(&k.Instance, &k.Path, &c.Reviews, &c.Approved, &c.Blocking, &c.Failed); err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, rows.Err()
}

// MRRunDigests returns the runs of a merge request that v lets be read,
// oldest first: one per review, so an attempt dropped for the next entry of
// its chain is left out (Attempts lists them).
func (s *Store) MRRunDigests(ctx context.Context, mr MRKey, v Visibility) ([]RunDigest, error) {
	if v.none() {
		return nil, nil
	}
	cond, args := visibleCond(v, 4)
	return s.queryDigests(ctx, `SELECT `+digestColumns+` FROM runs r
		WHERE r.instance = $1 AND r.project_id = $2 AND r.mr_iid = $3 AND r.outcome <> 'fell_back'`+cond+`
		ORDER BY r.created_at, r.id`, append([]any{mr.Instance, mr.ProjectID, mr.IID}, args...)...)
}

// RunDigest returns run id's digest, an attempt dropped for the next entry
// of its chain included, which MRRunDigests leaves out; found is false for
// no such run. Who may read it is the caller's to check.
func (s *Store) RunDigest(ctx context.Context, id string) (RunDigest, bool, error) {
	if !validUUID(id) {
		return RunDigest{}, false, nil
	}
	ds, err := s.queryDigests(ctx, `SELECT `+digestColumns+` FROM runs r WHERE r.id = $1::uuid`, id)
	if err != nil || len(ds) == 0 {
		return RunDigest{}, false, err
	}
	return ds[0], true, nil
}

// ProjectByPath returns the stored project whose path is project (matched
// ignoring case) on instance; ok is false when there is none.
func (s *Store) ProjectByPath(ctx context.Context, instance, project string) (Project, bool, error) {
	p, err := scanProject(s.pool.QueryRow(ctx, `SELECT `+projectSelect+` FROM projects
		WHERE instance = $1 AND lower(path) = lower($2) ORDER BY project_id DESC LIMIT 1`, instance, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, false, nil
	}
	if err != nil {
		return Project{}, false, err
	}
	return p, true, nil
}

// RunProjectID returns the platform ID of the repository at project (matched
// ignoring case) on instance, as its newest stored run has it; ok is false
// when it has no run. The projects table forgets a repository that is
// removed, its runs stay: the review list still shows them.
func (s *Store) RunProjectID(ctx context.Context, instance, project string) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT project_id FROM runs
		WHERE instance = $1::text AND lower(project_path) = lower($2::text)
		ORDER BY created_at DESC LIMIT 1`, instance, project).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}
