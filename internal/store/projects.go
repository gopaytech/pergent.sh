package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Project is a repository the service reviews, with the hook and deploy token
// it created there.
type Project struct {
	Instance              string
	ProjectID             int64
	Path, HTTPURLToRepo   string
	HookID, DeployTokenID int64
	DeployTokenUsername   string
	DeployTokenSealed     []byte
	DeployTokenExpiresAt  time.Time
	// CloneSeconds is the last measured checkout time, 0 when unknown.
	CloneSeconds int
	// InstallationID is the GitHub review App's installation that reaches
	// the repository; 0 on GitLab.
	InstallationID int64
	// ApproveAvailable is whether the approve side can reach the repository
	// (the GitHub approve App is installed on it). A GitLab project
	// (UpsertProject, InstallationID 0) is always stored with true: its
	// approve bot is a user that can always approve.
	ApproveAvailable bool
	// InlineAvailable is whether the review App may post inline threads in
	// the repository (it has Pull requests: Read and write). A GitLab
	// project (UpsertProject, InstallationID 0) is always stored with true.
	InlineAvailable bool
	// ProtectionReadable is whether the review App may read the repository's
	// classic branch protection (it has Administration: Read). A GitLab
	// project (UpsertProject, InstallationID 0) is always stored with true.
	ProtectionReadable bool
	// ActionsReadable is whether the review App may read the repository's
	// Actions (workflow runs, jobs, artifacts), and CheckRunEvents whether it
	// receives check_run events, both as of the last reconcile. Nil: not known
	// yet (GitLab, or not reconciled since they were added).
	ActionsReadable, CheckRunEvents *bool
	// ReviewFrom is the time from which the missed-push check may start a
	// review for the project. Nil means the check is paused for it.
	// PushesCheckedAt is how far the check got; nil means not checked yet.
	// Only the sweep methods write them, never UpsertProject.
	ReviewFrom, PushesCheckedAt *time.Time
}

const projectColumns = `instance, project_id, path, http_url_to_repo, hook_id, deploy_token_id,
	deploy_token_username, deploy_token_sealed, deploy_token_expires_at, clone_seconds,
	installation_id, approve_available, inline_available, protection_readable`

// projectSelect is projectColumns and the columns only reconcile writes
// (SetProjectCIAccess), for a read: an upsert writes projectColumns and leaves
// those as they are.
const projectSelect = projectColumns + `, actions_readable, check_run_events,
	review_from, pushes_checked_at`

func scanProject(row pgx.Row) (Project, error) {
	var (
		p       Project
		expires *time.Time
	)
	err := row.Scan(&p.Instance, &p.ProjectID, &p.Path, &p.HTTPURLToRepo, &p.HookID, &p.DeployTokenID,
		&p.DeployTokenUsername, &p.DeployTokenSealed, &expires, &p.CloneSeconds,
		&p.InstallationID, &p.ApproveAvailable, &p.InlineAvailable, &p.ProtectionReadable,
		&p.ActionsReadable, &p.CheckRunEvents, &p.ReviewFrom, &p.PushesCheckedAt)
	p.DeployTokenExpiresAt = deref(expires)
	return p, err
}

// Project returns one project; ok is false when it is not stored.
func (s *Store) Project(ctx context.Context, instance string, projectID int64) (Project, bool, error) {
	p, err := scanProject(s.pool.QueryRow(ctx, `SELECT `+projectSelect+` FROM projects
		WHERE instance = $1 AND project_id = $2`, instance, projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, false, nil
	}
	if err != nil {
		return Project{}, false, err
	}
	return p, true, nil
}

// Projects returns every stored project ordered by instance and id.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectSelect+` FROM projects ORDER BY instance, project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpsertProject inserts or updates a GitLab project. An update keeps the
// stored CloneSeconds, which only SetCloneSeconds changes. A project without
// an installation (GitLab) is stored with ApproveAvailable and
// InlineAvailable and ProtectionReadable true whatever p says, so a GitLab row
// built without the fields never reads as missing its approve side, unable to
// post inline or unable to read branch protection.
// GitHub rows go through UpsertGitHubProject.
func (s *Store) UpsertProject(ctx context.Context, p Project) error {
	gitlab := p.InstallationID == 0
	return s.upsertProject(ctx, p, p.ApproveAvailable || gitlab, p.InlineAvailable || gitlab, p.ProtectionReadable || gitlab)
}

// UpsertGitHubProject inserts or updates a GitHub repository like
// UpsertProject, storing ApproveAvailable, InlineAvailable and
// ProtectionReadable exactly as given, also when the review App isn't installed (InstallationID 0).
func (s *Store) UpsertGitHubProject(ctx context.Context, p Project) error {
	return s.upsertProject(ctx, p, p.ApproveAvailable, p.InlineAvailable, p.ProtectionReadable)
}

func (s *Store) upsertProject(ctx context.Context, p Project, approveAvailable, inlineAvailable, protectionReadable bool) error {
	var expires *time.Time
	if !p.DeployTokenExpiresAt.IsZero() {
		expires = &p.DeployTokenExpiresAt
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO projects (`+projectColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (instance, project_id) DO UPDATE SET
			path = EXCLUDED.path, http_url_to_repo = EXCLUDED.http_url_to_repo, hook_id = EXCLUDED.hook_id,
			deploy_token_id = EXCLUDED.deploy_token_id, deploy_token_username = EXCLUDED.deploy_token_username,
			deploy_token_sealed = EXCLUDED.deploy_token_sealed, deploy_token_expires_at = EXCLUDED.deploy_token_expires_at,
			installation_id = EXCLUDED.installation_id, approve_available = EXCLUDED.approve_available,
			inline_available = EXCLUDED.inline_available, protection_readable = EXCLUDED.protection_readable`,
		p.Instance, p.ProjectID, p.Path, p.HTTPURLToRepo, p.HookID, p.DeployTokenID,
		p.DeployTokenUsername, p.DeployTokenSealed, expires, p.CloneSeconds,
		p.InstallationID, approveAvailable, inlineAvailable, protectionReadable)
	return err
}

// DeleteProject removes a project and the dismissals, commands, inline
// threads and finding fates of its merge requests; deleting one that is not there is not an error.
func (s *Store) DeleteProject(ctx context.Context, instance string, projectID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	for _, q := range []string{
		`DELETE FROM dismissals WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM commands WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM inline_threads WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM finding_fates WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM fate_jobs WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM fate_checks WHERE instance = $1 AND project_id = $2`,
		`DELETE FROM projects WHERE instance = $1 AND project_id = $2`,
	} {
		if _, err := tx.Exec(ctx, q, instance, projectID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetProjectApproveAvailable records whether the approve side reaches a
// project. It changes no other field. A project that is not stored is left
// alone.
func (s *Store) SetProjectApproveAvailable(ctx context.Context, instance string, projectID int64, available bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET approve_available = $3 WHERE instance = $1 AND project_id = $2`,
		instance, projectID, available)
	return err
}

// SetCloneSeconds records the last measured checkout time of a project.
func (s *Store) SetCloneSeconds(ctx context.Context, instance string, projectID int64, seconds int) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET clone_seconds = $3 WHERE instance = $1 AND project_id = $2`,
		instance, projectID, seconds)
	return err
}

// ProjectsToSweep returns the projects the missed-push check covers (review_from
// is set), the one that waited longest first: by pushes_checked_at, or by
// review_from when it was never checked.
func (s *Store) ProjectsToSweep(ctx context.Context) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectSelect+` FROM projects
		WHERE review_from IS NOT NULL
		ORDER BY COALESCE(pushes_checked_at, review_from), instance, project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetPushesChecked records how far the missed-push check got for a project.
func (s *Store) SetPushesChecked(ctx context.Context, instance string, projectID int64, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET pushes_checked_at = $3 WHERE instance = $1 AND project_id = $2`,
		instance, projectID, at)
	return err
}

// MarkSweepPaused pauses the missed-push check for a project: both columns
// become NULL, so the project leaves ProjectsToSweep.
func (s *Store) MarkSweepPaused(ctx context.Context, instance string, projectID int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE projects SET review_from = NULL, pushes_checked_at = NULL
		WHERE instance = $1 AND project_id = $2`, instance, projectID)
	return err
}

// MarkSweepResumed resumes the check for a paused project: both columns become
// now, so pushes made while it was paused are not reviewed. It returns true when
// it did that. A project that is not paused is left alone and gives false.
func (s *Store) MarkSweepResumed(ctx context.Context, instance string, projectID int64, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE projects SET review_from = $3, pushes_checked_at = $3
		WHERE instance = $1 AND project_id = $2 AND review_from IS NULL`, instance, projectID, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
