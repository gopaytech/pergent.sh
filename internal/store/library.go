package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/skillentry"
)

// How an installed skill was read (SkillSource.Kind): through the API of a
// connected instance, or from a public git URL.
const (
	SourceKindInstance = "instance"
	SourceKindURL      = "url"
)

// MaxLibrarySkills is the most skills a library holds: the global library
// and each team's skills count apart.
const MaxLibrarySkills = 200

// TeamSkillPrefix starts the name a repository's skill list uses for a team
// skill. The stored name of a team skill has no prefix.
const TeamSkillPrefix = skillentry.TeamPrefix

// SkillScope is the library a call works on: Team 0 is the global library,
// else that team's skills. The scope picks the 2 tables from constants and
// adds the team to the key, so no request string goes into SQL.
type SkillScope struct{ Team int64 }

// GlobalLibrary is the library every repository can use.
var GlobalLibrary = SkillScope{}

// TeamLibrary is the skills of one team.
func TeamLibrary(team int64) SkillScope { return SkillScope{Team: team} }

func (sc SkillScope) isTeam() bool { return sc.Team != 0 }

func (sc SkillScope) skills() string {
	if sc.isTeam() {
		return "team_skills"
	}
	return "library_skills"
}

func (sc SkillScope) versions() string {
	if sc.isTeam() {
		return "team_skill_versions"
	}
	return "library_skill_versions"
}

// and is " AND team_id = $n" for a team and nothing for the global library;
// args appends the team to a query's arguments when it is used.
func (sc SkillScope) and(n int) string {
	if sc.isTeam() {
		return fmt.Sprintf(" AND team_id = $%d", n)
	}
	return ""
}

func (sc SkillScope) args(a ...any) []any {
	if sc.isTeam() {
		return append(a, sc.Team)
	}
	return a
}

// where is a WHERE clause on the scope alone ($1 is the team).
func (sc SkillScope) where() string {
	if sc.isTeam() {
		return " WHERE team_id = $1"
	}
	return ""
}

var (
	// ErrSkillExists is returned when a skill's name is taken.
	ErrSkillExists = errors.New("store: skill name already in the library")
	// ErrSkillNotFound is returned when a named skill (or version) is not in
	// the library.
	ErrSkillNotFound = errors.New("store: skill not in the library")
	// ErrStaleVersion is returned by UpdateLibrarySkill when the skill has
	// moved on since the version the caller read.
	ErrStaleVersion = errors.New("store: skill changed since it was read")
	// ErrSkillInstalled is returned when a skill installed from a source is
	// edited by hand.
	ErrSkillInstalled = errors.New("store: skill is installed from a source and is read-only")
	// ErrLibraryFull is returned when the library holds MaxLibrarySkills.
	ErrLibraryFull = errors.New("store: the skill library is full")
	// ErrTeamLibraryFull is returned when a team holds MaxLibrarySkills. It
	// matches ErrLibraryFull.
	ErrTeamLibraryFull error = &teamFullError{}
)

type teamFullError struct{}

func (*teamFullError) Error() string        { return "store: the team's skills are full" }
func (*teamFullError) Is(target error) bool { return target == ErrLibraryFull }

// MissingSkillError names a skill a save names that is not there: the first
// list entry missing, in name order. Name is the list entry ("lint" or
// "team:lint"); NoOwner is set for a team: entry of a repository with no
// owner team. It matches ErrSkillNotFound.
type MissingSkillError struct {
	Name    string
	NoOwner bool
}

func (e *MissingSkillError) Error() string {
	return "store: " + MissingSkillMessage(e.Name, e.NoOwner)
}

// Is makes errors.Is(err, ErrSkillNotFound) true.
func (e *MissingSkillError) Is(target error) bool { return target == ErrSkillNotFound }

// teamEntry is the stored name a list entry names in the owner team's skills,
// and whether the entry is a team: entry at all.
func teamEntry(entry string) (string, bool) {
	return skillentry.Split(entry)
}

// SplitEntry is the plain name a list entry names, and whether it is a team:
// entry.
func SplitEntry(entry string) (name string, team bool) { return skillentry.Split(entry) }

// MissingSkillMessage is what a person reads for a list entry that can't be
// had: a global name not in the skill library, or a team: entry of a
// repository with no owner team (noOwner) or whose owner team lacks it.
// noOwner is ignored for a global name.
func MissingSkillMessage(entry string, noOwner bool) string {
	if _, ok := teamEntry(entry); !ok {
		return fmt.Sprintf("skill %q is not in the skill library", entry)
	}
	if noOwner {
		return fmt.Sprintf("skill %q needs an owner team: this repository has none", entry)
	}
	return fmt.Sprintf("skill %q is not in the owner team's skills", entry)
}

// CollisionMessage is what a person reads for a list naming both name and
// team:name.
func CollisionMessage(name string) string {
	return fmt.Sprintf("skill %q and %q can't both be on: a review knows a skill by its name", name, TeamSkillPrefix+name)
}

// libraryLockKey is the pg_advisory_xact_lock key that serialises skill
// creation, so the size limit holds under concurrent creates.
const libraryLockKey = 0x736b696c // "skil"

// SkillSource is where an installed skill came from: Kind is SourceKindInstance
// (Instance and Repo are set) or SourceKindURL (URL is set); Ref is the branch
// or tag, Path the skill's own file at the source and Commit the commit read.
type SkillSource struct{ Kind, Instance, Repo, URL, Ref, Path, Commit string }

// LibrarySkill is a skill of the library. Size is the byte length of the
// content; lists leave Content empty.
type LibrarySkill struct {
	Name, Content, UpdatedBy string
	Version, Size            int
	UpdatedAt                time.Time
	Source                   *SkillSource // nil: written in the dashboard
}

// LibrarySkillVersion is one saved version of a skill. SHA256 is the hash of
// the content; Commit is the source commit of an installed version.
type LibrarySkillVersion struct {
	Name, Content, Actor, Commit string
	Version                      int
	SHA256                       []byte
	At                           time.Time
}

// NewSkill is a skill to add to the library: written (Source nil) or
// installed.
type NewSkill struct {
	Name, Content, Actor string
	Source               *SkillSource
	At                   time.Time
}

// RepoRef names a repository by its instance and project path.
type RepoRef struct{ Instance, Project string }

// SkillInUseError is returned by DeleteLibrarySkill for a skill a repository
// or the default list names.
type SkillInUseError struct {
	Repos      []RepoRef
	InDefaults bool
}

func (e *SkillInUseError) Error() string {
	return fmt.Sprintf("store: skill is in use by %d repositories (default list: %t)", len(e.Repos), e.InDefaults)
}

// ResolvedLibrary is the skills a list of entries resolved to, and the
// entries that can't be had, read at one point in time. A global entry ("lint")
// is a skill of the skill library; a team: entry ("team:lint") is a skill of
// the repository's owner team, never of the library or another team.
type ResolvedLibrary struct {
	// Skills is keyed by list entry. A team skill's Name is its stored name,
	// without the prefix.
	Skills map[string]LibrarySkill
	// Missing is the entries not resolved, each once, in list order.
	Missing []string
	// Owner is the repository's owner team, read only when a team: entry is
	// listed; 0 for none.
	Owner int64
}

// Problem is the first thing wrong with the set, as a person reads it, or ""
// when it is good: a name listed both plain and as a team: entry first (the
// first such name in name order), then the first missing entry in list order.
func (r ResolvedLibrary) Problem() string {
	listed := map[string]bool{}
	for entry := range r.Skills {
		listed[entry] = true
	}
	for _, entry := range r.Missing {
		listed[entry] = true
	}
	var both []string
	for entry := range listed {
		if name, ok := teamEntry(entry); ok && listed[name] {
			both = append(both, name)
		}
	}
	if len(both) > 0 {
		slices.Sort(both)
		return CollisionMessage(both[0])
	}
	if len(r.Missing) > 0 {
		return MissingSkillMessage(r.Missing[0], r.Owner == 0)
	}
	return ""
}

// splitEntries splits list entries into global names and the stored names of
// the team: entries.
func splitEntries(entries []string) (global, team []string) {
	for _, e := range entries {
		if name, ok := teamEntry(e); ok {
			team = append(team, name)
		} else {
			global = append(global, e)
		}
	}
	return global, team
}

// ownerTeamTx reads repo's owner team (ownerTeamSQL) inside q's transaction;
// 0 for none, and for a nil repo.
func ownerTeamTx(ctx context.Context, q rowQuerier, repo *RepoRef) (int64, error) {
	if repo == nil {
		return 0, nil
	}
	var id *int64
	if err := q.QueryRow(ctx, `SELECT `+ownerTeamSQL("$1::text", "$2::text"), repo.Instance, repo.Project).Scan(&id); err != nil {
		return 0, err
	}
	if id == nil {
		return 0, nil
	}
	return *id, nil
}

const sourceColumns = `source_kind, source_instance, source_repo, source_url, source_ref, source_path, source_commit`

func scanSource(kind *string, instance, repo, url, ref, path, commit string) *SkillSource {
	if kind == nil {
		return nil
	}
	return &SkillSource{Kind: *kind, Instance: instance, Repo: repo, URL: url, Ref: ref, Path: path, Commit: commit}
}

// LibrarySkills returns every skill, ordered by name, without its content;
// Size is set.
func (s *Store) LibrarySkills(ctx context.Context, sc SkillScope) ([]LibrarySkill, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, version, octet_length(content), updated_at, updated_by, `+sourceColumns+`
		FROM `+sc.skills()+sc.where()+` ORDER BY name`, sc.args()...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibrarySkill
	for rows.Next() {
		var (
			k                              LibrarySkill
			kind                           *string
			inst, repo, url, ref, pth, cmt string
		)
		if err := rows.Scan(&k.Name, &k.Version, &k.Size, &k.UpdatedAt, &k.UpdatedBy,
			&kind, &inst, &repo, &url, &ref, &pth, &cmt); err != nil {
			return nil, err
		}
		k.Source = scanSource(kind, inst, repo, url, ref, pth, cmt)
		out = append(out, k)
	}
	return out, rows.Err()
}

// LibrarySkill returns a skill with its content, and its versions, newest
// first, without their content. A missing skill is ErrSkillNotFound.
func (s *Store) LibrarySkill(ctx context.Context, sc SkillScope, name string) (LibrarySkill, []LibrarySkillVersion, error) {
	var (
		k                              LibrarySkill
		kind                           *string
		inst, repo, url, ref, pth, cmt string
	)
	err := s.pool.QueryRow(ctx, `SELECT name, version, content, octet_length(content), updated_at, updated_by, `+sourceColumns+`
		FROM `+sc.skills()+` WHERE name = $1`+sc.and(2), sc.args(name)...).
		Scan(&k.Name, &k.Version, &k.Content, &k.Size, &k.UpdatedAt, &k.UpdatedBy, &kind, &inst, &repo, &url, &ref, &pth, &cmt)
	if errors.Is(err, pgx.ErrNoRows) {
		return LibrarySkill{}, nil, ErrSkillNotFound
	}
	if err != nil {
		return LibrarySkill{}, nil, err
	}
	k.Source = scanSource(kind, inst, repo, url, ref, pth, cmt)
	rows, err := s.pool.Query(ctx, `SELECT name, version, sha256, source_commit, at, actor
		FROM `+sc.versions()+` WHERE name = $1`+sc.and(2)+` ORDER BY version DESC`, sc.args(name)...)
	if err != nil {
		return LibrarySkill{}, nil, err
	}
	defer rows.Close()
	var versions []LibrarySkillVersion
	for rows.Next() {
		var v LibrarySkillVersion
		if err := rows.Scan(&v.Name, &v.Version, &v.SHA256, &v.Commit, &v.At, &v.Actor); err != nil {
			return LibrarySkill{}, nil, err
		}
		versions = append(versions, v)
	}
	return k, versions, rows.Err()
}

// LibrarySkillVersion returns one version of a skill, with its content. The
// history outlives a deleted skill. A missing one is ErrSkillNotFound.
func (s *Store) LibrarySkillVersion(ctx context.Context, sc SkillScope, name string, version int) (LibrarySkillVersion, error) {
	var v LibrarySkillVersion
	err := s.pool.QueryRow(ctx, `SELECT name, version, content, sha256, source_commit, at, actor
		FROM `+sc.versions()+` WHERE name = $1 AND version = $2`+sc.and(3), sc.args(name, version)...).
		Scan(&v.Name, &v.Version, &v.Content, &v.SHA256, &v.Commit, &v.At, &v.Actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return LibrarySkillVersion{}, ErrSkillNotFound
	}
	return v, err
}

// nextVersion is one more than the highest version the name ever had, so a
// re-created name continues its numbering.
func nextVersion(ctx context.Context, tx pgx.Tx, sc SkillScope, name string) (int, error) {
	var v int
	err := tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) + 1 FROM `+sc.versions()+` WHERE name = $1`+sc.and(2),
		sc.args(name)...).Scan(&v)
	return v, err
}

func addVersion(ctx context.Context, tx pgx.Tx, sc SkillScope, name string, version int, content, commit, actor string, at time.Time) error {
	sum := sha256.Sum256([]byte(content))
	cols, val := "", ""
	if sc.isTeam() {
		cols, val = ", team_id", ", $8"
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+sc.versions()+` (name, version, content, sha256, source_commit, at, actor`+cols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7`+val+`)`, sc.args(name, version, content, sum[:], commit, at, actor)...)
	if isForeignKeyViolation(err) {
		// A team's version names its team: the team went meanwhile.
		return ErrSkillNotFound
	}
	return err
}

// CreateLibrarySkill adds a skill, written or installed, and returns its
// version: one more than the highest the name ever had. A taken name is
// ErrSkillExists; a library of MaxLibrarySkills is ErrLibraryFull (a team's,
// ErrTeamLibraryFull, which matches it); a team that is gone is
// ErrSkillNotFound.
func (s *Store) CreateLibrarySkill(ctx context.Context, sc SkillScope, n NewSkill) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if sc.isTeam() {
		// The team's row is the lock: DeleteTeam takes it FOR UPDATE, which
		// conflicts, so a create never lands in a team that is going.
		var id int64
		err := tx.QueryRow(ctx, `SELECT id FROM teams WHERE id = $1 FOR NO KEY UPDATE`, sc.Team).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrSkillNotFound
		}
		if err != nil {
			return 0, err
		}
	} else if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, libraryLockKey); err != nil {
		return 0, err
	}
	var exists bool
	var count int
	countWhere := ""
	if sc.isTeam() {
		countWhere = " WHERE team_id = $2"
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+sc.skills()+` WHERE name = $1`+sc.and(2)+`),
			(SELECT count(*) FROM `+sc.skills()+countWhere+`)`, sc.args(n.Name)...).
		Scan(&exists, &count); err != nil {
		return 0, err
	}
	if exists {
		return 0, ErrSkillExists
	}
	if count >= MaxLibrarySkills {
		if sc.isTeam() {
			return 0, ErrTeamLibraryFull
		}
		return 0, ErrLibraryFull
	}
	version, err := nextVersion(ctx, tx, sc, n.Name)
	if err != nil {
		return 0, err
	}
	var src SkillSource
	var kind *string
	if n.Source != nil {
		src, kind = *n.Source, &n.Source.Kind
	}
	cols, val := "", ""
	if sc.isTeam() {
		cols, val = ", team_id", ", $13"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+sc.skills()+` (name, version, content, updated_at, updated_by, `+sourceColumns+cols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12`+val+`)`,
		sc.args(n.Name, version, n.Content, n.At, n.Actor, kind, src.Instance, src.Repo, src.URL, src.Ref, src.Path, src.Commit)...); err != nil {
		if isUniqueViolation(err) {
			return 0, ErrSkillExists
		}
		return 0, err
	}
	if err := addVersion(ctx, tx, sc, n.Name, version, n.Content, src.Commit, n.Actor, n.At); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// lockSkillTeam takes a team scope's team row FOR KEY SHARE before a skill
// row is locked: the version insert takes the same lock on teams, and
// DeleteTeam holds the row FOR UPDATE, so taking it first keeps the two from
// waiting on each other (a deadlock). A team that is gone is
// ErrSkillNotFound. The global scope has no team row: nothing is locked.
func lockSkillTeam(ctx context.Context, tx pgx.Tx, sc SkillScope) error {
	if !sc.isTeam() {
		return nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM teams WHERE id = $1 FOR KEY SHARE`, sc.Team).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSkillNotFound
	}
	return err
}

// lockSkillForUpdate reads a skill's version and whether it is installed,
// holding its row until the transaction ends.
func lockSkillForUpdate(ctx context.Context, tx pgx.Tx, sc SkillScope, name string) (installed bool, err error) {
	var kind *string
	err = tx.QueryRow(ctx, `SELECT source_kind FROM `+sc.skills()+` WHERE name = $1`+sc.and(2)+` FOR UPDATE`,
		sc.args(name)...).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrSkillNotFound
	}
	return kind != nil, err
}

// UpdateLibrarySkill saves content as the next version of a skill written in
// the dashboard and returns it. expect is the version the caller read: an
// older one is ErrStaleVersion. An installed skill is ErrSkillInstalled.
func (s *Store) UpdateLibrarySkill(ctx context.Context, sc SkillScope, name, content, actor string, expect int, at time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := lockSkillTeam(ctx, tx, sc); err != nil {
		return 0, err
	}
	var kind *string
	var current int
	err = tx.QueryRow(ctx, `SELECT version, source_kind FROM `+sc.skills()+` WHERE name = $1`+sc.and(2)+` FOR UPDATE`,
		sc.args(name)...).Scan(&current, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrSkillNotFound
	}
	if err != nil {
		return 0, err
	}
	if kind != nil {
		return 0, ErrSkillInstalled
	}
	if current != expect {
		return 0, ErrStaleVersion
	}
	version, err := nextVersion(ctx, tx, sc, name)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE `+sc.skills()+` SET version = $2, content = $3, updated_at = $4, updated_by = $5 WHERE name = $1`+sc.and(6),
		sc.args(name, version, content, at, actor)...); err != nil {
		return 0, err
	}
	if err := addVersion(ctx, tx, sc, name, version, content, "", actor, at); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// UpdateInstalledSkill saves content read from the skill's source as the
// next version and records src, the source and commit it came from (a new
// ref included). It returns the version. A missing skill is
// ErrSkillNotFound; a skill written in the dashboard is refused.
func (s *Store) UpdateInstalledSkill(ctx context.Context, sc SkillScope, name, content, actor string, src SkillSource, at time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := lockSkillTeam(ctx, tx, sc); err != nil {
		return 0, err
	}
	installed, err := lockSkillForUpdate(ctx, tx, sc, name)
	if err != nil {
		return 0, err
	}
	if !installed {
		return 0, fmt.Errorf("store: skill %q was written in the dashboard, not installed", name)
	}
	version, err := nextVersion(ctx, tx, sc, name)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE `+sc.skills()+` SET version = $2, content = $3, updated_at = $4, updated_by = $5,
			source_kind = $6, source_instance = $7, source_repo = $8, source_url = $9, source_ref = $10,
			source_path = $11, source_commit = $12
		WHERE name = $1`+sc.and(13),
		sc.args(name, version, content, at, actor, src.Kind, src.Instance, src.Repo, src.URL, src.Ref, src.Path, src.Commit)...); err != nil {
		return 0, err
	}
	if err := addVersion(ctx, tx, sc, name, version, content, src.Commit, actor, at); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// DeleteLibrarySkill removes a skill; its versions stay. It is refused with a
// *SkillInUseError while a repository names it, or configRepos (the
// config-file repositories that do, which the caller knows) is not empty. For
// the global library that is a dashboard repository or the default list
// naming it; for a team, a repository the team owns naming team:<name>
// (TeamSkillUsers). The skill's row is locked first, and a save of a list
// naming it locks the row too, so a delete and such a save cannot both
// succeed. A missing skill is ErrSkillNotFound.
func (s *Store) DeleteLibrarySkill(ctx context.Context, sc SkillScope, name string, configRepos []RepoRef) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := lockSkillForUpdate(ctx, tx, sc, name); err != nil {
		return err
	}
	inUse := &SkillInUseError{}
	if sc.isTeam() {
		// Only a repository the team owns resolves team:<name> to this skill.
		if inUse.Repos, err = teamSkillUsers(ctx, tx, sc.Team, name); err != nil {
			return err
		}
	} else {
		if inUse.Repos, err = scanRepoRefs(tx.Query(ctx, `SELECT instance, project FROM dashboard_repos WHERE $1 = ANY (skills)
			ORDER BY instance, lower(project)`, name)); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repo_defaults WHERE $1 = ANY (skills))`, name).Scan(&inUse.InDefaults); err != nil {
			return err
		}
	}
	inUse.Repos = append(inUse.Repos, configRepos...)
	if len(inUse.Repos) > 0 || inUse.InDefaults {
		return inUse
	}
	if _, err := tx.Exec(ctx, `DELETE FROM `+sc.skills()+` WHERE name = $1`+sc.and(2), sc.args(name)...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// scanRepoRefs reads the instance and project of each row.
func scanRepoRefs(rows pgx.Rows, err error) ([]RepoRef, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RepoRef
	for rows.Next() {
		var r RepoRef
		if err := rows.Scan(&r.Instance, &r.Project); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// teamSkillUsers is TeamSkillUsers inside q's transaction.
func teamSkillUsers(ctx context.Context, q rowsQuerier, team int64, name string) ([]RepoRef, error) {
	return scanRepoRefs(q.Query(ctx, `SELECT r.instance, r.project FROM dashboard_repos r
		WHERE `+ownerTeamSQL("r.instance", "r.project")+` = $1
			AND EXISTS (SELECT 1 FROM unnest(r.skills) AS e(entry)
				WHERE CASE WHEN $3::text = '' THEN left(e.entry, length($2::text)) = $2::text ELSE e.entry = $2::text || $3::text END)
		ORDER BY r.instance, lower(r.project)`, team, TeamSkillPrefix, name))
}

// TeamSkillUsers returns the dashboard repositories team owns (ownerTeamSQL)
// whose list names team:<name>, or any team: entry when name is "". A
// repository another team owns resolves its team: entries against that team,
// so it is never in the result.
func (s *Store) TeamSkillUsers(ctx context.Context, team int64, name string) ([]RepoRef, error) {
	return teamSkillUsers(ctx, s.pool, team, name)
}

// lockNamedSkills locks each skill entries name FOR KEY SHARE, which holds off
// a concurrent delete until the transaction ends, and returns a
// *MissingSkillError (an ErrSkillNotFound) naming the first entry, in name
// order, that is not there. A global name is a row of the skill library. A
// team: entry is a row of the skills of repo's owner team, read in the same
// transaction; with no owner (or a nil repo, which the default list passes)
// it is missing with NoOwner set. The library rows are locked, then the team
// rows, each in name order, so two savers never deadlock.
//
// stored is the list the row holds now (nil for a new row). A team: entry in
// it is not checked or locked again: an owner move, a release or a team
// delete may leave it unresolved, and that must not block a save of the rest
// of the row (or the removal of the entry). A review resolves the list again
// and fails on it, so nothing passes that should not. Global names are all
// checked.
func lockNamedSkills(ctx context.Context, tx pgx.Tx, repo *RepoRef, entries, stored []string) error {
	want := slices.DeleteFunc(slices.Clone(entries), func(e string) bool {
		_, isTeam := teamEntry(e)
		return isTeam && slices.Contains(stored, e)
	})
	if len(want) == 0 {
		return nil
	}
	slices.Sort(want)
	want = slices.Compact(want)
	global, team := splitEntries(want)
	have := map[string]bool{}
	lock := func(prefix, sql string, args ...any) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			have[prefix+name] = true
		}
		return rows.Err()
	}
	if len(global) > 0 {
		if err := lock("", `SELECT name FROM library_skills WHERE name = ANY ($1) ORDER BY name FOR KEY SHARE`, global); err != nil {
			return err
		}
	}
	var owner int64
	if len(team) > 0 {
		var err error
		if owner, err = ownerTeamTx(ctx, tx, repo); err != nil {
			return err
		}
		if owner != 0 {
			if err := lock(TeamSkillPrefix, `SELECT name FROM team_skills WHERE team_id = $1 AND name = ANY ($2)
				ORDER BY name FOR KEY SHARE`, owner, team); err != nil {
				return err
			}
		}
	}
	for _, entry := range want {
		if !have[entry] {
			_, isTeam := teamEntry(entry)
			return &MissingSkillError{Name: entry, NoOwner: isTeam && owner == 0}
		}
	}
	return nil
}

// ResolveLibrary reads the skills of a list of entries, with their content,
// in one repeatable-read transaction, so a concurrent edit gives the old set
// or the new set and never a mix. A team: entry is read from the skills of
// repo's owner team, read in the same transaction; with no owner, or a nil
// repo, it is missing. Entries that can't be had are Missing, each once, in
// the order given. nil names are the default list.
func (s *Store) ResolveLibrary(ctx context.Context, repo *RepoRef, names []string) (ResolvedLibrary, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ResolvedLibrary{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	isDefault := names == nil
	if isDefault {
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT skills FROM repo_defaults WHERE id = 1), '{}')`).Scan(&names); err != nil {
			return ResolvedLibrary{}, err
		}
	}
	out := ResolvedLibrary{Skills: map[string]LibrarySkill{}}
	read := func(prefix, sql string, args ...any) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				k                             LibrarySkill
				kind                          *string
				inst, src, url, ref, pth, cmt string
			)
			if err := rows.Scan(&k.Name, &k.Version, &k.Content, &k.Size, &k.UpdatedAt, &k.UpdatedBy,
				&kind, &inst, &src, &url, &ref, &pth, &cmt); err != nil {
				return err
			}
			k.Source = scanSource(kind, inst, src, url, ref, pth, cmt)
			out.Skills[prefix+k.Name] = k
		}
		return rows.Err()
	}
	const columns = `SELECT name, version, content, octet_length(content), updated_at, updated_by, ` + sourceColumns
	global, team := splitEntries(names)
	if len(global) > 0 {
		if err := read("", columns+` FROM library_skills WHERE name = ANY ($1)`, global); err != nil {
			return ResolvedLibrary{}, err
		}
	}
	// The default list can't name a team skill (the dashboard refuses it); one
	// that got in anyway never resolves against the calling repository's owner.
	if len(team) > 0 && !isDefault {
		if out.Owner, err = ownerTeamTx(ctx, tx, repo); err != nil {
			return ResolvedLibrary{}, err
		}
		if out.Owner != 0 {
			if err := read(TeamSkillPrefix, columns+` FROM team_skills WHERE team_id = $1 AND name = ANY ($2)`, out.Owner, team); err != nil {
				return ResolvedLibrary{}, err
			}
		}
	}
	seen := map[string]bool{}
	for _, n := range names {
		if _, ok := out.Skills[n]; !ok && !seen[n] {
			out.Missing = append(out.Missing, n)
		}
		seen[n] = true
	}
	return out, nil
}

// TeamEntrySizes is the byte size of each team: entry among entries, by entry,
// read from repo's owner team. An entry the owner team lacks, or any team:
// entry of a repository with no owner, is left out.
func (s *Store) TeamEntrySizes(ctx context.Context, repo RepoRef, entries []string) (map[string]int, error) {
	sizes := map[string]int{}
	var team []string
	for _, e := range entries {
		if _, ok := teamEntry(e); ok {
			team = append(team, e)
		}
	}
	if len(team) == 0 {
		return sizes, nil
	}
	resolved, err := s.ResolveLibrary(ctx, &repo, team)
	if err != nil {
		return nil, err
	}
	for entry, sk := range resolved.Skills {
		sizes[entry] = sk.Size
	}
	return sizes, nil
}

// LibrarySize is the total bytes of the text of the skills a list of entries
// names: global names in the skill library, team: entries in the skills of
// repo's owner team. An entry that can't be had counts for nothing, and so
// does every team: entry for a nil repo or one with no owner. nil names are
// the default list, where a team: entry counts for nothing.
func (s *Store) LibrarySize(ctx context.Context, repo *RepoRef, names []string) (int, error) {
	var instance, project *string
	if repo != nil {
		instance, project = &repo.Instance, &repo.Project
	}
	var n int
	err := s.pool.QueryRow(ctx, `WITH l AS (SELECT CASE WHEN $1::text[] IS NULL
				THEN COALESCE((SELECT skills FROM repo_defaults WHERE id = 1), '{}') ELSE $1::text[] END AS names)
		SELECT (COALESCE((SELECT sum(octet_length(k.content)) FROM library_skills k, l WHERE k.name = ANY (l.names)), 0)
			+ COALESCE((SELECT sum(octet_length(t.content)) FROM team_skills t, l
				WHERE $1::text[] IS NOT NULL AND t.team_id = `+ownerTeamSQL("$2::text", "$3::text")+`
					AND t.name = ANY (ARRAY(SELECT substr(e, length($4::text) + 1) FROM unnest(l.names) AS e
						WHERE left(e, length($4::text)) = $4::text))), 0))::int`,
		names, instance, project, TeamSkillPrefix).Scan(&n)
	return n, err
}
