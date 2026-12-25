package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DashboardRepo is a repository added in the dashboard, a row of
// dashboard_repos: switched on while Enabled, paused otherwise. A nil setting
// means "use the default"; Skills is nil for the same (an empty list is
// stored as nil). Project keeps the spelling it was stored with; lookups
// ignore case.
type DashboardRepo struct {
	Instance, Project string
	// Enabled is false for a paused repository: its row and settings stay,
	// but nothing reviews it. Only SetDashboardRepoEnabled writes it; a new
	// row is enabled.
	Enabled bool
	// GraphContext is the Code graph switch (off for a new row). Only
	// SetDashboardRepoGraph writes it.
	GraphContext bool
	Approve      *bool
	ReviewDrafts *bool
	// InlineFindings is whether findings are posted as threads on their
	// lines (nil: the default, on).
	InlineFindings *bool
	// FailureStatus is "failed" or "neutral".
	FailureStatus *string
	// BlockingStatus is "failed" or "neutral": the status of a review that
	// finds blocking issues; neutral never sets a failed status (nil: the
	// default, failed).
	BlockingStatus *string
	// RunBackend is "kubernetes" or "substrate": where this repository's
	// reviews and scans run (nil: the default, Kubernetes Jobs).
	RunBackend *string
	// Skills names library skills (nil: the default list). RepoSkills names
	// the detected repository skills (from .claude/skills and the like)
	// turned on; nil is none.
	Skills, RepoSkills []string
	JobTimeoutSeconds  *int
	// MaxTurns is the step limit of a review run (5 to 200).
	MaxTurns *int
	// JobMemory is a Kubernetes quantity such as "6Gi".
	JobMemory *string
	// RerunLimitPerMR and RerunLimitPerRepo cap the re-runs asked for per
	// merge request and per repository and day.
	RerunLimitPerMR, RerunLimitPerRepo *int
	CreatedBy                          string
	CreatedAt, UpdatedAt               time.Time
	// CommandsAuthorAndMaintainersOnly is whether only a change's author and
	// the repository's maintainers and owners can use pergent commands on it
	// (nil: the default, on).
	CommandsAuthorAndMaintainersOnly *bool
	// IncrementalReviews is whether a push reviews only the files changed
	// since the last review (nil: the default, on).
	IncrementalReviews *bool
	// LearnFromDismissals is whether later reviews are told what people with
	// write access dismissed, and why (nil: the default, on).
	LearnFromDismissals *bool
	// QuietReviews is whether a review says less (nil: the default, off).
	QuietReviews *bool
	// CheckDeleted is whether a review also reads the lines a change deletes
	// and checks what still uses deleted files and renamed files' old paths
	// (nil: the default, off).
	CheckDeleted *bool
	// CIJobs are the CI jobs a review waits for and reads: the wait and the
	// jobs (nil: off). They belong to the repository, not to the defaults.
	CIJobs *CIJobs
	// CommentLayout is the shape of the review comment, "block:state" entries
	// in order (nil: the default layout).
	CommentLayout []string
	// LinkedReposEnabled is whether the impact check across linked
	// repositories is on (nil: the default, off). While it is off the links
	// are kept and ignored.
	LinkedReposEnabled *bool
	// LinkedRepos are the repository's links, at most three, written by
	// admins only (nil: none). They belong to the repository, not to the
	// defaults.
	LinkedRepos []Link
	// RuleSets names the library rule sets the repository uses, in match
	// order (nil: the default list). BuiltInRules names the built-in rules it
	// gets (nil: none), stored in built_in_rule_names; the old switch,
	// built_in_rules, is left as it was and never read.
	RuleSets     []string
	BuiltInRules []string
	// TrustedAuthorsOnly is "on" or "off" (nil: the instance's setting).
	TrustedAuthorsOnly *string
	// TrustedAuthors is the repository's allowlist (nil: nobody).
	TrustedAuthors []TrustedAuthor
	// MonthlyTokenQuota is the repository's token budget per UTC calendar
	// month (nil: none of its own). The database refuses a value below 1.
	MonthlyTokenQuota *int64
	// ModelID names the repository's entry in the list of models, or
	// ConfigModelID (nil: follow the default). Saving it locks the entry, so
	// it can't be deleted meanwhile. A change of it rewrites the repository
	// chain to match: a custom chain of that 1 entry, or none. Kept in step
	// with the chain's first entry for the previous release.
	ModelID *string
	// ChainMode is "custom" when the repository has its own chain, "inherit"
	// otherwise. Only the chain writes set it.
	ChainMode string
}

// TrustedAuthor is one user on a repository's allowlist: the platform's user
// ID, which is what is matched, and the username it had when it was added,
// for display.
type TrustedAuthor struct {
	ID       int64  `json:"id" yaml:"id"`
	Username string `json:"username" yaml:"username"`
}

// trustedParam is the jsonb value of an allowlist; an empty list is NULL.
func trustedParam(as []TrustedAuthor) (any, error) {
	if len(as) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(as)
	if err != nil {
		return nil, fmt.Errorf("store: trusted authors: %w", err)
	}
	return b, nil
}

// readTrusted decodes a stored allowlist; NULL and an empty list are nil.
func readTrusted(b []byte) ([]TrustedAuthor, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var as []TrustedAuthor
	if err := json.Unmarshal(b, &as); err != nil {
		return nil, fmt.Errorf("store: trusted authors: %w", err)
	}
	if len(as) == 0 {
		return nil, nil
	}
	return as, nil
}

// Link is one linked repository: Target is the other repository's path
// ("owner/name"), Watched the globs of this repository's files that make the
// link count (none: every change does) and CanBlock whether a finding on the
// link may be blocking. It is plain data; the rules for what may link to what
// live in the links package.
type Link struct {
	Target   string   `json:"target"`
	Watched  []string `json:"watched"`
	CanBlock bool     `json:"can_block"`
}

// linksParam is the jsonb value of a list of links; an empty list is NULL.
// An empty Watched is stored as [], never null.
func linksParam(ls []Link) (any, error) {
	if len(ls) == 0 {
		return nil, nil
	}
	out := make([]Link, len(ls))
	for i, l := range ls {
		out[i] = l
		if out[i].Watched == nil {
			out[i].Watched = []string{}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("store: linked repositories: %w", err)
	}
	return b, nil
}

// readLinks decodes a stored jsonb list of links; NULL and an empty list are
// nil, and so is an empty Watched.
func readLinks(b []byte) ([]Link, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var ls []Link
	if err := json.Unmarshal(b, &ls); err != nil {
		return nil, fmt.Errorf("store: linked repositories: %w", err)
	}
	if len(ls) == 0 {
		return nil, nil
	}
	for i := range ls {
		if len(ls[i].Watched) == 0 {
			ls[i].Watched = nil
		}
	}
	return ls, nil
}

const dashboardRepoColumns = `instance, project, approve, review_drafts, failure_status, skills, repo_skills,
	job_timeout_seconds, max_turns, job_memory, rerun_limit_per_mr, rerun_limit_per_repo, created_by, created_at, updated_at,
	inline_findings, commands_author_and_maintainers_only, incremental_reviews, learn_from_dismissals, quiet_reviews, comment_layout,
	linked_repos_enabled, linked_repos, trusted_authors_only, trusted_authors, model_id, monthly_token_quota, check_deleted, ci_jobs, enabled, graph_context,
	chain_mode, rule_sets, built_in_rule_names, blocking_status, run_backend`

func scanDashboardRepo(row pgx.Row) (DashboardRepo, error) {
	var r DashboardRepo
	var links, trusted, ci []byte
	err := row.Scan(&r.Instance, &r.Project, &r.Approve, &r.ReviewDrafts, &r.FailureStatus, &r.Skills, &r.RepoSkills,
		&r.JobTimeoutSeconds, &r.MaxTurns, &r.JobMemory, &r.RerunLimitPerMR, &r.RerunLimitPerRepo, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		&r.InlineFindings, &r.CommandsAuthorAndMaintainersOnly, &r.IncrementalReviews, &r.LearnFromDismissals, &r.QuietReviews, &r.CommentLayout,
		&r.LinkedReposEnabled, &links, &r.TrustedAuthorsOnly, &trusted, &r.ModelID, &r.MonthlyTokenQuota, &r.CheckDeleted, &ci, &r.Enabled, &r.GraphContext,
		&r.ChainMode, &r.RuleSets, &r.BuiltInRules, &r.BlockingStatus, &r.RunBackend)
	if len(r.Skills) == 0 {
		r.Skills = nil
	}
	if len(r.CommentLayout) == 0 {
		r.CommentLayout = nil
	}
	if len(r.RepoSkills) == 0 {
		r.RepoSkills = nil
	}
	if len(r.RuleSets) == 0 {
		r.RuleSets = nil
	}
	if len(r.BuiltInRules) == 0 {
		r.BuiltInRules = nil
	}
	if err != nil {
		return r, err
	}
	if r.LinkedRepos, err = readLinks(links); err != nil {
		return r, err
	}
	if r.CIJobs, err = readCIJobs(ci); err != nil {
		return r, err
	}
	r.TrustedAuthors, err = readTrusted(trusted)
	return r, err
}

// DashboardRepos returns every dashboard repository switched on (not
// paused), ordered by instance and project (ignoring case).
func (s *Store) DashboardRepos(ctx context.Context) ([]DashboardRepo, error) {
	return s.dashboardRepos(ctx, `WHERE enabled`)
}

// AllDashboardRepos is DashboardRepos with the paused repositories too. Only
// what must show or keep a paused repository reads it: the dashboard and the
// config takeover. Nothing that reviews may.
func (s *Store) AllDashboardRepos(ctx context.Context) ([]DashboardRepo, error) {
	return s.dashboardRepos(ctx, "")
}

func (s *Store) dashboardRepos(ctx context.Context, where string) ([]DashboardRepo, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+dashboardRepoColumns+` FROM dashboard_repos `+where+`
		ORDER BY instance, lower(project)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DashboardRepo
	for rows.Next() {
		r, err := scanDashboardRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DashboardRepo returns the dashboard repository project on instance, the
// project matched ignoring case; ok is false when there is none or it is
// paused.
func (s *Store) DashboardRepo(ctx context.Context, instance, project string) (DashboardRepo, bool, error) {
	return s.dashboardRepo(ctx, instance, project, ` AND enabled`)
}

// AnyDashboardRepo is DashboardRepo that also finds a paused repository; see
// AllDashboardRepos for who may read it.
func (s *Store) AnyDashboardRepo(ctx context.Context, instance, project string) (DashboardRepo, bool, error) {
	return s.dashboardRepo(ctx, instance, project, "")
}

func (s *Store) dashboardRepo(ctx context.Context, instance, project, and string) (DashboardRepo, bool, error) {
	r, err := scanDashboardRepo(s.pool.QueryRow(ctx, `SELECT `+dashboardRepoColumns+` FROM dashboard_repos
		WHERE instance = $1 AND lower(project) = lower($2)`+and, instance, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return DashboardRepo{}, false, nil
	}
	if err != nil {
		return DashboardRepo{}, false, err
	}
	return r, true, nil
}

// UpsertDashboardRepo stores r. An existing row of the same repository
// (ignoring case) gets r's spelling and every setting of r, NULLs included;
// its CreatedBy and CreatedAt stay. UpdatedAt is the database's now. Each
// library skill r names is locked until the row is stored, so it can't be
// deleted meanwhile; one that is not in the library is ErrSkillNotFound and
// nothing is written. The model r names is locked the same way; one that is
// not in the list is ErrModelNotFound.
func (s *Store) UpsertDashboardRepo(ctx context.Context, r DashboardRepo) error {
	skills, repoSkills := nilIfEmpty(r.Skills), nilIfEmpty(r.RepoSkills)
	links, err := linksParam(r.LinkedRepos)
	if err != nil {
		return err
	}
	trusted, err := trustedParam(r.TrustedAuthors)
	if err != nil {
		return err
	}
	ci, err := ciJobsParam(r.CIJobs)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	// The stored row first, locked as UpdateDashboardRepo locks it: its
	// team: entries are not checked again.
	var (
		oldModel     *string
		storedSkills []string
	)
	err = tx.QueryRow(ctx, `SELECT model_id, skills FROM dashboard_repos WHERE instance = $1 AND lower(project) = lower($2) FOR UPDATE`,
		r.Instance, r.Project).Scan(&oldModel, &storedSkills)
	existed := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := lockNamedSkills(ctx, tx, &RepoRef{Instance: r.Instance, Project: r.Project}, skills, storedSkills); err != nil {
		return err
	}
	if err := lockNamedRuleSets(ctx, tx, r.RuleSets); err != nil {
		return err
	}
	// Only a model the save gives must be in the list: one kept may have
	// been removed since (its chain skips it).
	if !existed || !samePtr(oldModel, r.ModelID) {
		if err := lockModel(ctx, tx, r.ModelID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO dashboard_repos (instance, project, approve, review_drafts,
			failure_status, skills, repo_skills, job_timeout_seconds, max_turns, job_memory, rerun_limit_per_mr, rerun_limit_per_repo, created_by,
			inline_findings, commands_author_and_maintainers_only, incremental_reviews, learn_from_dismissals, quiet_reviews, comment_layout,
			linked_repos_enabled, linked_repos, trusted_authors_only, trusted_authors, model_id, monthly_token_quota, check_deleted, ci_jobs,
			rule_sets, built_in_rule_names, blocking_status, run_backend)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21::jsonb, $22, $23::jsonb, $24, $25, $26, $27::jsonb,
			$28, $29, $30, $31)
		ON CONFLICT (instance, lower(project)) DO UPDATE SET
			project = EXCLUDED.project, approve = EXCLUDED.approve, review_drafts = EXCLUDED.review_drafts,
			failure_status = EXCLUDED.failure_status, skills = EXCLUDED.skills, repo_skills = EXCLUDED.repo_skills,
			job_timeout_seconds = EXCLUDED.job_timeout_seconds, max_turns = EXCLUDED.max_turns, job_memory = EXCLUDED.job_memory,
			rerun_limit_per_mr = EXCLUDED.rerun_limit_per_mr, rerun_limit_per_repo = EXCLUDED.rerun_limit_per_repo,
			inline_findings = EXCLUDED.inline_findings,
			commands_author_and_maintainers_only = EXCLUDED.commands_author_and_maintainers_only,
			incremental_reviews = EXCLUDED.incremental_reviews,
			learn_from_dismissals = EXCLUDED.learn_from_dismissals,
			quiet_reviews = EXCLUDED.quiet_reviews,
			comment_layout = EXCLUDED.comment_layout,
			linked_repos_enabled = EXCLUDED.linked_repos_enabled,
			linked_repos = EXCLUDED.linked_repos,
			trusted_authors_only = EXCLUDED.trusted_authors_only, trusted_authors = EXCLUDED.trusted_authors,
			model_id = EXCLUDED.model_id, monthly_token_quota = EXCLUDED.monthly_token_quota,
			check_deleted = EXCLUDED.check_deleted, ci_jobs = EXCLUDED.ci_jobs,
			rule_sets = EXCLUDED.rule_sets, built_in_rule_names = EXCLUDED.built_in_rule_names,
			blocking_status = EXCLUDED.blocking_status, run_backend = EXCLUDED.run_backend, updated_at = now()`,
		r.Instance, r.Project, r.Approve, r.ReviewDrafts, r.FailureStatus, skills, repoSkills,
		r.JobTimeoutSeconds, r.MaxTurns, r.JobMemory, r.RerunLimitPerMR, r.RerunLimitPerRepo, r.CreatedBy, r.InlineFindings,
		r.CommandsAuthorAndMaintainersOnly, r.IncrementalReviews, r.LearnFromDismissals, r.QuietReviews, nilIfEmpty(r.CommentLayout),
		r.LinkedReposEnabled, links, r.TrustedAuthorsOnly, trusted, r.ModelID, r.MonthlyTokenQuota, r.CheckDeleted, ci,
		nilIfEmpty(r.RuleSets), nilIfEmpty(r.BuiltInRules), r.BlockingStatus, r.RunBackend); err != nil {
		return err
	}
	if existed && !samePtr(oldModel, r.ModelID) || !existed && r.ModelID != nil {
		if err := setRepoModelChain(ctx, tx, r.Instance, r.Project, r.ModelID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// samePtr reports whether a and b are both nil or point to equal strings.
func samePtr(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// nilIfEmpty is s, or nil when s is empty, so an empty list is stored as NULL.
func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// InsertDashboardRepo stores r unless the repository (ignoring case) already
// has a row, which is left as it is; created tells which. Each library skill
// r names is locked until the row is stored, so it can't be deleted
// meanwhile; one that is not in the library is ErrSkillNotFound and nothing
// is written. The model r names is locked the same way; one that is not in
// the list is ErrModelNotFound.
func (s *Store) InsertDashboardRepo(ctx context.Context, r DashboardRepo) (created bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if created, err = insertDashboardRepoTx(ctx, tx, r); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return created, nil
}

// insertDashboardRepoTx is InsertDashboardRepo inside tx, which the caller
// commits or rolls back: on an error, tx must be rolled back.
func insertDashboardRepoTx(ctx context.Context, tx pgx.Tx, r DashboardRepo) (created bool, err error) {
	skills := nilIfEmpty(r.Skills)
	links, err := linksParam(r.LinkedRepos)
	if err != nil {
		return false, err
	}
	trusted, err := trustedParam(r.TrustedAuthors)
	if err != nil {
		return false, err
	}
	ci, err := ciJobsParam(r.CIJobs)
	if err != nil {
		return false, err
	}
	if err := lockNamedSkills(ctx, tx, &RepoRef{Instance: r.Instance, Project: r.Project}, skills, nil); err != nil {
		return false, err
	}
	if err := lockNamedRuleSets(ctx, tx, r.RuleSets); err != nil {
		return false, err
	}
	if err := lockModel(ctx, tx, r.ModelID); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO dashboard_repos (instance, project, approve, review_drafts,
			failure_status, skills, repo_skills, job_timeout_seconds, max_turns, job_memory, rerun_limit_per_mr, rerun_limit_per_repo, created_by,
			inline_findings, commands_author_and_maintainers_only, incremental_reviews, learn_from_dismissals, quiet_reviews, comment_layout,
			linked_repos_enabled, linked_repos, trusted_authors_only, trusted_authors, model_id, monthly_token_quota, check_deleted, ci_jobs,
			rule_sets, built_in_rule_names, blocking_status, run_backend)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21::jsonb, $22, $23::jsonb, $24, $25, $26, $27::jsonb,
			$28, $29, $30, $31)
		ON CONFLICT (instance, lower(project)) DO NOTHING`,
		r.Instance, r.Project, r.Approve, r.ReviewDrafts, r.FailureStatus, skills, nilIfEmpty(r.RepoSkills),
		r.JobTimeoutSeconds, r.MaxTurns, r.JobMemory, r.RerunLimitPerMR, r.RerunLimitPerRepo, r.CreatedBy, r.InlineFindings,
		r.CommandsAuthorAndMaintainersOnly, r.IncrementalReviews, r.LearnFromDismissals, r.QuietReviews, nilIfEmpty(r.CommentLayout),
		r.LinkedReposEnabled, links, r.TrustedAuthorsOnly, trusted, r.ModelID, r.MonthlyTokenQuota, r.CheckDeleted, ci,
		nilIfEmpty(r.RuleSets), nilIfEmpty(r.BuiltInRules), r.BlockingStatus, r.RunBackend)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 && r.ModelID != nil {
		if err := setRepoModelChain(ctx, tx, r.Instance, r.Project, r.ModelID); err != nil {
			return false, err
		}
	}
	return tag.RowsAffected() == 1, nil
}

// ErrUnknownTeam is returned by SwitchOnOwned for a team that isn't there
// (it was removed meanwhile).
var ErrUnknownTeam = errors.New("no such team")

// SwitchOnResult is what SwitchOnOwned did. Created: a new row was stored;
// Resumed: a paused row was switched on. Neither is set for a repository
// that was on already, and then nothing was written. Before and After are
// the owner team as it was and as it was stored.
type SwitchOnResult struct {
	Created, Resumed bool
	Before, After    Team
}

// SwitchOnOwned switches r on and makes team teamID its owner, in one
// transaction. A repository with no row is stored as InsertDashboardRepo
// stores it; a paused one is resumed with its settings and its team rows.
// Then the team's own entry for the repository (matched ignoring case) gets
// the owner tick, or the team gets a new entry with it, spelled as the row
// is stored; the team's other entries stay. A repository that is on
// already is left as it is, and so is the team. A team that isn't there is
// ErrUnknownTeam; another team's owner tick on the repository's own entry is
// *OwnerTakenError (an owner of the whole instance is not in the way). On
// any error nothing is written: a paused repository stays paused.
//
// setup, when not nil, is applied to the stored row of a paused repository
// before it is resumed; only its skills, rule sets and built-in rules are
// written, each named skill and rule set locked as UpdateDashboardRepo locks
// them (an unknown one is ErrSkillNotFound or the rule-set error). A new row
// is stored from r, so the caller applies the setup to r itself.
func (s *Store) SwitchOnOwned(ctx context.Context, r DashboardRepo, teamID int64, setup func(*DashboardRepo)) (SwitchOnResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SwitchOnResult{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The team first, as UpdateTeam locks it, so an unknown team writes nothing.
	var locked int64
	err = tx.QueryRow(ctx, `SELECT id FROM teams WHERE id = $1 FOR UPDATE`, teamID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return SwitchOnResult{}, ErrUnknownTeam
	}
	if err != nil {
		return SwitchOnResult{}, err
	}
	var res SwitchOnResult
	if res.Created, err = insertDashboardRepoTx(ctx, tx, r); err != nil {
		return SwitchOnResult{}, err
	}
	project := r.Project
	if !res.Created {
		var resumed bool
		project, resumed, err = resumeDashboardRepoTx(ctx, tx, r.Instance, r.Project, setup)
		if err != nil {
			return SwitchOnResult{}, err
		}
		if !resumed {
			return SwitchOnResult{}, nil // on already: nothing written
		}
		res.Resumed = true
	}
	ok, err := updateTeamTx(ctx, tx, teamID, func(t *Team) error {
		res.Before = *t
		res.Before.Members, res.Before.Repos = slices.Clone(t.Members), slices.Clone(t.Repos)
		i := slices.IndexFunc(t.Repos, func(tr TeamRepo) bool {
			return tr.Instance == r.Instance && tr.Project != "" && strings.EqualFold(tr.Project, project)
		})
		if i >= 0 {
			t.Repos[i].Owner = true
		} else {
			t.Repos = append(t.Repos, TeamRepo{Instance: r.Instance, Project: project, Owner: true})
		}
		res.After = *t
		res.After.Members, res.After.Repos = slices.Clone(t.Members), slices.Clone(t.Repos)
		return nil
	})
	if err != nil {
		return SwitchOnResult{}, err
	}
	if !ok {
		return SwitchOnResult{}, ErrUnknownTeam
	}
	if err := tx.Commit(ctx); err != nil {
		return SwitchOnResult{}, err
	}
	return res, nil
}

// resumeDashboardRepoTx switches the paused repository project on instance
// (matched ignoring case) on, inside tx, which the caller commits or rolls
// back. The stored row is locked, setup (when not nil) is applied to it, and
// only enabled, skills, rule_sets and built_in_rule_names are written. The
// named skills and rule sets are locked first; a team: entry the row holds
// already is not checked again, so a paused repository whose owner team was
// cleared can still be switched on. resumed is false, and nothing
// is written, when there is no such row or it is on already; project is the
// row's own spelling.
func resumeDashboardRepoTx(ctx context.Context, tx pgx.Tx, instance, project string, setup func(*DashboardRepo)) (stored string, resumed bool, err error) {
	r, err := scanDashboardRepo(tx.QueryRow(ctx, `SELECT `+dashboardRepoColumns+` FROM dashboard_repos
		WHERE instance = $1 AND lower(project) = lower($2) AND NOT enabled FOR UPDATE`, instance, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	kept := slices.Clone(r.Skills)
	if setup != nil {
		setup(&r)
	}
	skills := nilIfEmpty(r.Skills)
	if err := lockNamedSkills(ctx, tx, &RepoRef{Instance: instance, Project: project}, skills, kept); err != nil {
		return "", false, err
	}
	if err := lockNamedRuleSets(ctx, tx, r.RuleSets); err != nil {
		return "", false, err
	}
	err = tx.QueryRow(ctx, `UPDATE dashboard_repos SET enabled = true, skills = $3, rule_sets = $4,
			built_in_rule_names = $5, updated_at = now()
		WHERE instance = $1 AND lower(project) = lower($2) RETURNING project`,
		instance, project, skills, nilIfEmpty(r.RuleSets), nilIfEmpty(r.BuiltInRules)).Scan(&stored)
	if err != nil {
		return "", false, err
	}
	return stored, true, nil
}

// ResumeDashboardRepo is SetDashboardRepoEnabled(instance, project, true)
// plus setup: the paused row is locked, setup (when not nil) is applied to
// it and its skills, rule sets and built-in rules are written with
// enabled = true, in one transaction. An unknown skill or rule set is an
// error and nothing is written. found is false when there is no such row;
// resumed is false when it is on already, and then nothing is written.
func (s *Store) ResumeDashboardRepo(ctx context.Context, instance, project string, setup func(*DashboardRepo)) (found, resumed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	_, resumed, err = resumeDashboardRepoTx(ctx, tx, instance, project, setup)
	if err != nil {
		return false, false, err
	}
	if resumed {
		return true, true, tx.Commit(ctx)
	}
	_, found, err = s.AnyDashboardRepo(ctx, instance, project)
	return found, false, err
}

// UpdateDashboardRepo changes the settings of the dashboard repository
// project on instance (matched ignoring case): apply gets the stored row,
// locked until the change is stored, and its settings (approve through
// the re-run caps, the skill lists and the model) are written back; the rest
// of the row stays. found is false, and nothing is created, when there is no
// such row. Each library skill the new Skills names is locked until the
// change is stored, so it can't be deleted meanwhile; one that is not in the
// library is ErrSkillNotFound and nothing is written. Only the team: entries
// the change adds are checked (lockNamedSkills): one the row holds already
// stays even when it no longer resolves. A changed ModelID is locked the
// same way; one that is not in the list is ErrModelNotFound.
func (s *Store) UpdateDashboardRepo(ctx context.Context, instance, project string, apply func(*DashboardRepo)) (found bool, err error) {
	return s.UpdateDashboardRepoChecked(ctx, instance, project, func(r *DashboardRepo) error {
		apply(r)
		return nil
	})
}

// UpdateDashboardRepoChecked is UpdateDashboardRepo whose apply may refuse
// the change after reading the stored row: its error ends the transaction
// with nothing written, and is returned (found is true).
func (s *Store) UpdateDashboardRepoChecked(ctx context.Context, instance, project string, apply func(*DashboardRepo) error) (found bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	r, err := scanDashboardRepo(tx.QueryRow(ctx, `SELECT `+dashboardRepoColumns+` FROM dashboard_repos
		WHERE instance = $1 AND lower(project) = lower($2) FOR UPDATE`, instance, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	oldModel := r.ModelID
	if oldModel != nil {
		v := *oldModel
		oldModel = &v
	}
	stored := slices.Clone(r.Skills)
	if err := apply(&r); err != nil {
		return true, err
	}
	skills := nilIfEmpty(r.Skills)
	links, err := linksParam(r.LinkedRepos)
	if err != nil {
		return false, err
	}
	trusted, err := trustedParam(r.TrustedAuthors)
	if err != nil {
		return false, err
	}
	ci, err := ciJobsParam(r.CIJobs)
	if err != nil {
		return false, err
	}
	if err := lockNamedSkills(ctx, tx, &RepoRef{Instance: instance, Project: project}, skills, stored); err != nil {
		return false, err
	}
	if err := lockNamedRuleSets(ctx, tx, r.RuleSets); err != nil {
		return false, err
	}
	// Only a new model must be in the list: one kept may have been removed
	// since (its chain skips it).
	if !samePtr(oldModel, r.ModelID) {
		if err := lockModel(ctx, tx, r.ModelID); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE dashboard_repos SET approve = $3, review_drafts = $4, failure_status = $5,
			skills = $6, repo_skills = $7, job_timeout_seconds = $8, max_turns = $9, job_memory = $10,
			rerun_limit_per_mr = $11, rerun_limit_per_repo = $12, inline_findings = $13,
			commands_author_and_maintainers_only = $14, incremental_reviews = $15, learn_from_dismissals = $16, quiet_reviews = $17, comment_layout = $18,
			linked_repos_enabled = $19, linked_repos = $20::jsonb, trusted_authors_only = $21, trusted_authors = $22::jsonb, model_id = $23,
			monthly_token_quota = $24, check_deleted = $25, ci_jobs = $26::jsonb, rule_sets = $27, built_in_rule_names = $28,
			blocking_status = $29, run_backend = $30, updated_at = now()
		WHERE instance = $1 AND lower(project) = lower($2)`,
		instance, project, r.Approve, r.ReviewDrafts, r.FailureStatus, skills, nilIfEmpty(r.RepoSkills), r.JobTimeoutSeconds,
		r.MaxTurns, r.JobMemory, r.RerunLimitPerMR, r.RerunLimitPerRepo, r.InlineFindings, r.CommandsAuthorAndMaintainersOnly,
		r.IncrementalReviews, r.LearnFromDismissals, r.QuietReviews, nilIfEmpty(r.CommentLayout), r.LinkedReposEnabled, links,
		r.TrustedAuthorsOnly, trusted, r.ModelID, r.MonthlyTokenQuota, r.CheckDeleted, ci, nilIfEmpty(r.RuleSets), nilIfEmpty(r.BuiltInRules),
		r.BlockingStatus, r.RunBackend); err != nil {
		return false, err
	}
	if !samePtr(oldModel, r.ModelID) {
		if err := setRepoModelChain(ctx, tx, instance, project, r.ModelID); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// DeleteDashboardRepo removes the dashboard repository project on instance,
// matched ignoring case. Deleting one that isn't there is not an error.
func (s *Store) DeleteDashboardRepo(ctx context.Context, instance, project string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM dashboard_repos WHERE instance = $1 AND lower(project) = lower($2)`,
		instance, project)
	return err
}

// SetDashboardRepoEnabled switches the dashboard repository project on
// instance (matched ignoring case) on (enabled) or pauses it. found is false
// when there is no such row; changed is false when it was in that state
// already, and then nothing is written.
func (s *Store) SetDashboardRepoEnabled(ctx context.Context, instance, project string, enabled bool) (found, changed bool, err error) {
	tag, err := s.pool.Exec(ctx, `UPDATE dashboard_repos SET enabled = $3, updated_at = now()
		WHERE instance = $1 AND lower(project) = lower($2) AND enabled <> $3`, instance, project, enabled)
	if err != nil {
		return false, false, err
	}
	if tag.RowsAffected() > 0 {
		return true, true, nil
	}
	_, found, err = s.AnyDashboardRepo(ctx, instance, project)
	return found, false, err
}

// RemoveDashboardRepo deletes the dashboard repository project on instance
// (matched ignoring case), paused or not, its own chain A, reviewer and scan
// chains, its scan settings, its knowledge switches and the team links to it, in
// one transaction. Its scans and findings stay. A team's link to the whole
// instance and links to the same path on another instance stay. found is false,
// and nothing is deleted, when there is no such row.
func (s *Store) RemoveDashboardRepo(ctx context.Context, instance, project string) (found bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	tag, err := tx.Exec(ctx, `DELETE FROM dashboard_repos WHERE instance = $1 AND lower(project) = lower($2)`,
		instance, project)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM team_repos
		WHERE instance = $1 AND project <> '' AND lower(project) = lower($2)`, instance, project); err != nil {
		return false, err
	}
	// Its own chain goes with its settings: the resolver reads a chain row
	// whatever the repository's row says, so one added again would run on it.
	for _, set := range []ChainSet{ChainA, ChainReviewers, ChainScan} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+set.chains+` WHERE scope = 'repo' AND instance = $1 AND lower(project) = lower($2)`,
			instance, project); err != nil {
			return false, err
		}
	}
	// Its scan settings too, so one added again starts from the defaults.
	if _, err := tx.Exec(ctx, `DELETE FROM security_scan_settings WHERE instance = $1 AND lower(project) = lower($2)`,
		instance, project); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM knowledge_repo_off WHERE instance = $1 AND lower(project) = lower($2)`,
		instance, project); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// PutRunLog stores the redacted log of a run, replacing an earlier one,
// made fit for a text column with CleanText. An empty text is stored too:
// it records that the log was taken.
func (s *Store) PutRunLog(ctx context.Context, runID, text string) error {
	if !validUUID(runID) {
		return errors.New("store: malformed run id")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO run_logs (run_id, text) VALUES ($1::uuid, $2)
		ON CONFLICT (run_id) DO UPDATE SET text = EXCLUDED.text, created_at = now()`, runID, CleanText(text))
	return err
}

// CleanText makes text something Postgres stores as text: each invalid
// UTF-8 sequence becomes U+FFFD and NUL bytes are dropped.
func CleanText(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
}

// RunLog returns a run's stored log. A run without one, or a malformed id,
// is reported as not found.
func (s *Store) RunLog(ctx context.Context, runID string) (string, bool, error) {
	if !validUUID(runID) {
		return "", false, nil
	}
	var text string
	err := s.pool.QueryRow(ctx, `SELECT text FROM run_logs WHERE run_id = $1::uuid`, runID).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// PruneRunLogs deletes the logs and the diagnostics of runs, of review
// members and of legacy panel members (a main build left them) stored before
// the given time and returns how many there were in all.
func (s *Store) PruneRunLogs(ctx context.Context, before time.Time) (int, error) {
	n := 0
	for _, table := range []string{"run_logs", "run_diagnostics", "review_member_logs", "review_member_diagnostics",
		"panel_member_logs", "panel_member_diagnostics"} {
		tag, err := s.pool.Exec(ctx, `DELETE FROM `+table+` WHERE created_at < $1`, before)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// runLogLookback bounds how long before RunsToLog's since a run may have
// been created: the query then reads only recent rows of the (state,
// created_at) index, not every published run. A run's Job starts after it
// waits in the queue and runs for at most its timeout (the dashboard allows
// 2 h, the config file sets no limit), so a week covers any run whose log is
// still there to take.
const runLogLookback = 7 * 24 * time.Hour

// RunsToLog returns the runs that have a result or a failure reported since
// the given time and a Job, but no stored log, oldest first. Runs created
// more than runLogLookback before since are left out.
func (s *Store) RunsToLog(ctx context.Context, since time.Time) ([]Run, error) {
	return s.queryRuns(ctx, `SELECT `+runColumns+` FROM runs
		WHERE state IN ('reported', 'published', 'publish_failed') AND job_name <> ''
		  AND created_at >= $2 AND reported_at >= $1
		  AND NOT EXISTS (SELECT 1 FROM run_logs WHERE run_logs.run_id = runs.id)
		ORDER BY reported_at, id`, since, since.Add(-runLogLookback))
}

// Attention is one setup problem of a repository ("Needs attention"): Kind
// names it and Message tells the user. Project is "" for a problem of the
// whole instance (an expiring token).
type Attention struct {
	Instance, Project, Kind, Message string
	UpdatedAt                        time.Time
}

// SetAttention records the problem kind of project on instance, replacing the
// message of one already recorded (the project matched ignoring case).
func (s *Store) SetAttention(ctx context.Context, instance, project, kind, message string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO repo_attention (instance, project, kind, message)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (instance, lower(project), kind) DO UPDATE SET
			project = EXCLUDED.project, message = EXCLUDED.message, updated_at = now()`,
		instance, project, kind, message)
	return err
}

// ClearAttention removes the problem kind of project on instance, the project
// matched ignoring case. Clearing one that isn't recorded is not an error.
func (s *Store) ClearAttention(ctx context.Context, instance, project, kind string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM repo_attention
		WHERE instance = $1 AND lower(project) = lower($2) AND kind = $3`, instance, project, kind)
	return err
}

// ClearStaleAttention removes the instance-wide problem kind (project "") of each
// of the instances when it was last recorded longer than age ago, by the
// database's clock.
func (s *Store) ClearStaleAttention(ctx context.Context, instances []string, kind string, age time.Duration) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM repo_attention
		WHERE instance = ANY($1::text[]) AND project = '' AND kind = $2
		  AND updated_at < now() - $3::float8 * interval '1 second'`, instances, kind, age.Seconds())
	return err
}

// DeleteAttentionForProject removes every problem recorded for project on
// instance, matched ignoring case: the repository is switched off. The
// instance-wide items (project "") stay.
func (s *Store) DeleteAttentionForProject(ctx context.Context, instance, project string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM repo_attention
		WHERE instance = $1 AND lower(project) = lower($2)`, instance, project)
	return err
}

// Attention returns every recorded problem, ordered by instance, project
// (ignoring case) and kind.
func (s *Store) Attention(ctx context.Context) ([]Attention, error) {
	rows, err := s.pool.Query(ctx, `SELECT instance, project, kind, message, updated_at FROM repo_attention
		ORDER BY instance, lower(project), kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attention
	for rows.Next() {
		var a Attention
		if err := rows.Scan(&a.Instance, &a.Project, &a.Kind, &a.Message, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountFailedRuns counts the runs of project on instance (matched ignoring
// case) reported since the given time whose failure reason contains
// substring.
func (s *Store) CountFailedRuns(ctx context.Context, instance, project, substring string, since time.Time) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM runs
		WHERE instance = $1 AND lower(project_path) = lower($2)
		  AND reported_at >= $4 AND strpos(failure_reason, $3) > 0`,
		instance, project, substring, since).Scan(&n)
	return n, err
}
