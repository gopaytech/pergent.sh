# Team Skills Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A team has its own skill library that its maintainers write and that only the repositories it owns
use, named `team:<name>` in a repository's `skills` list.

**Architecture:** Two new tables, `team_skills` and `team_skill_versions`, plus a nullable `team_id` on
`skill_fetches`. Every library store function takes a `store.SkillScope` that picks the table, so the global and
team paths share one implementation. A review resolves `team:` entries against the repository's owner team
inside the same repeatable-read transaction as the global library, and knows a team skill by its plain name
with source `team`. The dashboard skill handlers take a scope too; the team routes are session routes behind
`teamFor`, and the web skill pages take a scope prop and are reused under a **Skills** tab on the team page.

**Tech Stack:** Go 1.24 (`net/http` mux, pgx, Postgres), React 18 + TanStack Query, Vitest, `openapi.yaml`.

**Spec:** `docs/superpowers/specs/2026-12-09-team-skills-design.md`

**Code map:** every file and line this plan names was checked on `feat/team-members` at `ef2feb0`. Line numbers
drift; search for the function name.

## Global Constraints

- Migration `internal/store/migrations/0060_team_skills.sql`. It adds 2 tables and 1 nullable column. It drops
  and renames nothing (`CLAUDE.md`: the previous release must work on the migrated database).
- Prefix, exact: `team:`. A team skill's stored name has no prefix and matches `^[A-Za-z0-9][A-Za-z0-9._-]*$`.
- Max 200 skills per scope (the global library and each team count apart). 128 KiB per skill. 900 KiB budget per
  review, counting global and team skills.
- Error texts, exact:
  - `skill "team:x" needs an owner team: this repository has none` (run failure, and 400 on save)
  - `skill "team:x" is not in the owner team's skills` (run failure, and 400 on save)
  - `skill "x" and "team:x" can't both be on: a review knows a skill by its name` (400, and run failure)
  - `a team installs only from repositories it owns, or a public URL` (403)
  - `only maintainers of the owner team and admins can do this` (403, existing `msgNotOwnerMaintainer`)
  - `only maintainers of this team change its skills` (403, new `msgTeamSkillWrite`)
  - `this team holds 200 skills, the most it can` (400, team variant of `msgLibraryFull`)
  - `the default skill list can't name a team skill` (400)
  - `add team skills in the repository's settings once it is on` (400, switch-on)
  - config startup error: `repositories[N].skills: "team:x": a config file can't name a team skill`
  - existing texts stay: `skill "x" is not in the skill library`, `the skill contains a secret pergent.sh holds`,
    `an installed skill can't be edited; copy it`, the 409 stale-save text.
- Access, exact: a person not on the team 404; a viewer of the team or a maintainer of another team 403 on every
  write; an admin may do everything. Read routes: every member and admins.
- No global query returns a team row; no team query returns a global row or another team's row.
- A `team:` entry never falls back to a global skill, another team's skill, or no skill.
- Audit actions are the existing ones (`skill_created`, `skill_updated`, `skill_copied`, `skill_deleted`,
  `skill_installed`, `skill_source_updated`); a team write's detail starts `team=<team name> `.
- Every new route and view field is in `openapi.yaml` (`TestOpenAPI*` check it).
- Public repo: no internal names, no emails other than `@example.com` / `.test`, no local paths, in code, tests,
  docs or commits.
- Full test runs are CI only. Locally run only named `go test -run` tests and named Vitest files. DB tests skip
  without `PERGENT_SH_TEST_DATABASE_URL`; do not start a container for them.
- Commits use the repository's existing `feat:` / `fix:` / `docs:` / `test:` style.

## Review Focus

1. **Same version number, other source.** A repository moves from `lint` (library v3) to `team:lint` (team v3).
   An incremental review must count it as changed, not keep the earlier `lint` result. Test in Task 4.
2. **Owner changes between save and review.** A repository saved `team:x` while team A owned it; team B owns it
   now and has no `x`. The run fails with `is not in the owner team's skills`; it never uses A's `x`. Test in
   Task 3 (store) and Task 4 (dispatch).
3. **Instance-level owner.** A repository with no repo-level owner tick, on an instance whose entry team A owns,
   resolves `team:` against A. Test in Task 3.
4. **Install source on an instance A owns, repository not switched on.** `OwnerTeam` answers A for every path on
   that instance, switched on or not. A team read of a repository that is not on pergent.sh is 403. Test in
   Task 6.
5. **A reset by a covering maintainer.** `POST .../settings/reset` would drop `team:` entries; for a maintainer
   who only covers the repository it is 403, and the list is unchanged. Test in Task 7.

---

### Task 1: Migration and scoped library store

**Files:**
- Create: `internal/store/migrations/0060_team_skills.sql`
- Modify: `internal/store/library.go` (every exported function; `nextVersion`, `addVersion`, `lockSkillForUpdate`)
- Modify: every caller of the changed functions (`internal/dashboard/api_skills.go`, `api_skill_fetch.go`,
  `api_readiness.go`, `engine/readiness.go`, `cmd/pergent-sh/metrics.go`, tests) to pass `store.GlobalLibrary`
- Test: `internal/store/library_test.go`, new `internal/store/team_skills_test.go`

**Interfaces:**
- Produces:
  ```go
  // SkillScope is the library a call works on: Team 0 is the global library, else that team's skills.
  type SkillScope struct{ Team int64 }
  var GlobalLibrary = SkillScope{}
  func TeamLibrary(team int64) SkillScope
  const TeamSkillPrefix = "team:"
  var ErrTeamLibraryFull = errors.New(...) // matches ErrLibraryFull with errors.Is
  ```
- Changed signatures (scope after ctx, nothing else changes):
  `LibrarySkills(ctx, sc)`, `LibrarySkill(ctx, sc, name)`, `LibrarySkillVersion(ctx, sc, name, version)`,
  `CreateLibrarySkill(ctx, sc, NewSkill)`, `UpdateLibrarySkill(ctx, sc, name, content, actor, expect, at)`,
  `UpdateInstalledSkill(ctx, sc, name, content, actor, src, at)`,
  `DeleteLibrarySkill(ctx, sc, name, configRepos []RepoRef)`.

- [ ] **Step 1: Write the migration**

`team_skills`: `team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE` followed by the exact columns
and checks of `library_skills` in `0014_skills_library.sql`; `PRIMARY KEY (team_id, name)`.
`team_skill_versions`: `team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE` followed by the columns of
`library_skill_versions`; `PRIMARY KEY (team_id, name, version)`.
`ALTER TABLE skill_fetches ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE`.
A leading comment says why these are separate tables (rollback: the previous release reads `library_skills`
with no filter).

- [ ] **Step 2: Write the failing store tests** in `team_skills_test.go`, with a helper
`newTeamSkill(t, s, team int64, name, content string)` and teams made with `CreateTeam`:

```go
func TestTeamSkillsAreScoped(t *testing.T)
// global "lint" v1, team A "lint" v1 and "sec" v1, team B "sec" v1.
// LibrarySkills(GlobalLibrary) names == ["lint"]; LibrarySkills(TeamLibrary(A)) == ["lint","sec"];
// LibrarySkill(TeamLibrary(B), "lint") is ErrSkillNotFound; UpdateLibrarySkill(TeamLibrary(B), "lint", ...) is
// ErrSkillNotFound and A's "lint" text is unchanged; DeleteLibrarySkill(TeamLibrary(B), "sec") leaves A's "sec";
// LibrarySkillVersion(TeamLibrary(A), "sec", 1) content is A's, not B's.

func TestTeamSkillVersionsNumberPerTeam(t *testing.T)
// A "x" saved 3 times -> version 3; B "x" created -> version 1; global "x" created -> version 1.
// Delete A "x", create it again -> version 4.

func TestTeamSkillsFullPerScope(t *testing.T)
// 200 skills in team A: the 201st in A is ErrLibraryFull (errors.Is) and ErrTeamLibraryFull;
// creating in team B and in the global library still works.

func TestTeamDeleteRemovesSkills(t *testing.T)
// DeleteTeam(A): team_skills, team_skill_versions and skill_fetches rows of A are gone (count by raw SQL);
// B's rows remain.

func TestPreviousReleaseSeesNoTeamRows(t *testing.T)
// After team A creates "only-team": raw `SELECT count(*) FROM library_skills` and
// `FROM library_skill_versions` (the previous release's queries) find nothing of A.
```

- [ ] **Step 3: Run them to see them fail**

Run: `go test ./internal/store -run 'TestTeamSkills|TestTeamSkillVersions|TestTeamDeleteRemovesSkills|TestPreviousRelease' -v`
Expected: build failure (`SkillScope` undefined), or SKIP without the DB URL.

- [ ] **Step 4: Implement the scope in `library.go`**

The scope gives the 2 table names from constants and the key predicate; no request string ever goes into SQL.
Global keeps `libraryLockKey` for creates; a team create locks its `teams` row `FOR NO KEY UPDATE` instead (a
missing team row is `ErrSkillNotFound`). The 200 count is per scope. Update every caller to `store.GlobalLibrary`;
global behavior must not change, so the existing `library_test.go` tests pass with only that edit.

- [ ] **Step 5: Run the new and existing store tests**

Run: `go test ./internal/store -run 'Library|Skill|TeamSkill|TeamDelete|PreviousRelease' -v`
Expected: PASS (or SKIP without the DB URL). `go build ./... && go vet ./...` passes.

- [ ] **Step 6: Commit** `feat(store): team skill tables and a scope on every library call`

---

### Task 2: Scoped skill fetches

**Files:**
- Modify: `internal/store/skillfetch.go` (`SkillFetch`, `CreateSkillFetch`, `SkillFetch`, `InstalledFrom`)
- Modify: `internal/skillfetch/skillfetch.go` (`Request`), `internal/skillfetch/job.go` (`startJob`)
- Test: `internal/store/skillfetch_test.go`

**Interfaces:**
- Consumes: `SkillScope` (Task 1).
- Produces: `SkillFetch.Team int64` (0 for a global read); `skillfetch.Request.Team int64` carried to
  `CreateSkillFetch`; `InstalledFrom(ctx, sc SkillScope, src SkillSource) ([]LibrarySkill, error)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSkillFetchKeepsTeam(t *testing.T)
// CreateSkillFetch with Team: A; SkillFetch(id).Team == A. A global fetch reads back Team == 0.

func TestInstalledFromIsScoped(t *testing.T)
// The same source installed as global "x" and as team A "x": InstalledFrom(GlobalLibrary, src) == ["x" global],
// InstalledFrom(TeamLibrary(A), src) == ["x" of A], InstalledFrom(TeamLibrary(B), src) is empty.
```

- [ ] **Step 2: Run to see them fail.** `go test ./internal/store -run 'TestSkillFetchKeepsTeam|TestInstalledFromIsScoped' -v`
- [ ] **Step 3: Implement.** The Job result path (`CompleteSkillFetch`, by id and token) does not change.
- [ ] **Step 4: Run them, plus** `-run 'SkillFetch|InstalledFrom'`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(store): a skill read belongs to its team`

---

### Task 3: Resolving and saving `team:` entries

**Files:**
- Modify: `internal/store/library.go` (`ResolvedLibrary`, `ResolveLibrary`, `LibrarySize`, `lockNamedSkills`,
  `MissingSkillError`, `DeleteLibrarySkill` in-use check)
- Modify: `internal/store/instances.go`, `internal/store/dashboard.go` (the 6 `lockNamedSkills` callers)
- Modify: `internal/store/teams.go` (new `TeamSkillUsers`)
- Test: `internal/store/team_skills_test.go`

**Interfaces:**
- Consumes: `ownerTeamSQL` (teams.go), `TeamSkillPrefix`, `SkillScope`.
- Produces:
  ```go
  type ResolvedLibrary struct {
      Skills  map[string]LibrarySkill // keyed by list entry: "lint" or "team:lint"
      Missing []string                // list entries, each once, in list order
      Owner   int64                   // owner team; read only when a team: entry is listed; 0 for none
  }
  func (r ResolvedLibrary) Problem() string // "" when the set is good; else the first problem's exact text
  func ResolveLibrary(ctx, repo *RepoRef, names []string) (ResolvedLibrary, error) // nil repo: no owner
  func LibrarySize(ctx, repo *RepoRef, names []string) (int, error)
  type MissingSkillError struct{ Name string; NoOwner bool } // Name is the list entry
  func MissingSkillMessage(entry string, noOwner bool) string // the 3 exact texts
  func CollisionMessage(name string) string                    // the "can't both be on" text
  func (s *Store) TeamSkillUsers(ctx, team int64, name string) ([]RepoRef, error) // name "" = any team: entry
  ```
- `lockNamedSkills(ctx, tx, repo *RepoRef, names)`: global names lock `library_skills` rows as today; `team:`
  names read the owner with `ownerTeamSQL` in the same tx and lock that team's `team_skills` rows `FOR KEY SHARE`.
  The defaults callers pass `nil`.

- [ ] **Step 1: Write the failing tests**

```go
func TestResolveTeamSkills(t *testing.T)
// main/acme/a owned by A at repo level; A has "sec" v2; global "lint" v1.
// ResolveLibrary(&{main, acme/a}, ["lint","team:sec"]): Skills["lint"].Version == 1,
// Skills["team:sec"].Version == 2, Owner == A, Missing == nil, Problem() == "".

func TestResolveTeamSkillInstanceOwner(t *testing.T)
// A owns the instance entry (project ""), no repo entry: "team:sec" resolves against A.

func TestResolveTeamSkillNoFallback(t *testing.T)
// No owner: Missing == ["team:sec"], Problem() == `skill "team:sec" needs an owner team: this repository has none`.
// Owner B (no "sec"), while A and the global library both have "sec":
// Problem() == `skill "team:sec" is not in the owner team's skills`.

func TestResolveCollision(t *testing.T)
// ["lint", "team:lint"] with both present: Problem() == CollisionMessage("lint").

func TestSaveTeamEntries(t *testing.T)
// UpdateDashboardRepo setting Skills ["team:sec"] on a repo owned by A with "sec": saved.
// On a repo with no owner: *MissingSkillError{Name:"team:sec", NoOwner:true}.
// DeleteLibrarySkill(TeamLibrary(A), "sec") while that repo names it: *SkillInUseError listing it.
// A repo owned by B that names "team:sec" does not make A's "sec" in use.

func TestLibrarySizeCountsTeam(t *testing.T)
// "lint" 10 bytes, A "sec" 20 bytes: LibrarySize(&repo, ["lint","team:sec"]) == 30; nil repo with "team:sec" == 0.
```

- [ ] **Step 2: Run to see them fail.** `go test ./internal/store -run 'TestResolve|TestSaveTeamEntries|TestLibrarySizeCountsTeam' -v`
- [ ] **Step 3: Implement** the interfaces above. `ResolveLibrary` keeps one repeatable-read read-only
transaction for the default list, the owner and both tables.
- [ ] **Step 4: Run them, plus the existing** `-run 'Resolve|LibrarySize|Save|Delete'`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(store): resolve and save team: entries against the owner team`

---

### Task 4: A review uses team skills

**Files:**
- Modify: `internal/inputs/inputs.go` (`LibraryEntry`, `SourceTeam`, `ResolveSkills`)
- Modify: `internal/engine/dispatch.go` (resolve ~:596, `failSkills` reason, incremental check ~:1280)
- Modify: `internal/engine/readiness.go` (~:449-461 sizes), `internal/readiness/*` where `SourceLibrary` means
  "from a library", `internal/dashboard/api_read.go` (`resolveInputs` ~:1688, inputs view ~:1753),
  `internal/reviewapi/reviews.go:279`, `internal/engine/apireview.go:86`, `cmd/pergent-sh/main.go` (`checkSkills`)
- Modify: `internal/config/config.go` (`repositories[].skills` validation ~:1044)
- Modify: `web/src/ui.tsx` (`skillOrigin`: `team` + version gives `team v3`)
- Test: `internal/inputs/inputs_test.go`, `internal/engine/dispatch_test.go`, `internal/engine/incremental_test.go`,
  `internal/config/config_test.go`, `web/src/ui.test.tsx` (or the file that tests `skillOrigin`)

**Interfaces:**
- Consumes: `ResolveLibrary(ctx, repo, names)`, `Problem()` (Task 3).
- Produces: `inputs.SourceTeam = "team"`; `LibraryEntry{Content []byte; Version int; Team bool}`, keyed by the
  plain name. API clients and config repositories pass a `nil` repo.

- [ ] **Step 1: Write the failing tests**

```go
func TestResolveSkillsTeamSource(t *testing.T) // inputs, no DB
// lib {"sec": {Team: true, Version: 2}}: Sources["sec"] == "team", Versions["sec"] == 2.
// A .pergent/skills/sec.md file wins: Sources["sec"] == ".pergent/skills", no version, "sec" in Overridden.

func TestDispatchTeamSkill(t *testing.T) // engine
// Repo owned by A naming "team:sec": the Job gets skill "sec"; run SkillSources["sec"] == "team", SkillVersions["sec"] == 2.

func TestDispatchTeamSkillFailsClosed(t *testing.T)
// No owner: run fails, attention "skill_missing" with `skill "team:sec" needs an owner team: this repository has none`.
// Owner without "sec": `skill "team:sec" is not in the owner team's skills`. No Job starts in either case.

func TestIncrementalSourceChange(t *testing.T)
// Earlier run: "lint" library v3. Now "team:lint" team v3: the incremental base is refused with
// "a skill changed since the earlier result".

func TestConfigRefusesTeamSkill(t *testing.T) // config, no DB
// repositories[0].skills: ["team:x"] -> error `repositories[0].skills: "team:x": a config file can't name a team skill`.
```

Vitest: `skillOrigin("team", 3) === "team v3"`.

- [ ] **Step 2: Run to see them fail.**
`go test ./internal/inputs ./internal/config -run 'TestResolveSkillsTeamSource|TestConfigRefusesTeamSkill' -v`,
`go test ./internal/engine -run 'TestDispatchTeamSkill|TestIncrementalSourceChange' -v`
- [ ] **Step 3: Implement.** The incremental check compares `base.SkillSources[name]` with `in.Sources[name]` as
well as the version. Readiness sizes count `team:` entries at the owner team's size.
- [ ] **Step 4: Run the new tests and** `-run 'Skill|Incremental|Readiness'` in `./internal/engine`, and the
`skillOrigin` Vitest file. Expected: PASS; the golden `dispatch-job.golden.json` is unchanged.
- [ ] **Step 5: Commit** `feat: a review resolves team: skills against the owner team`

---

### Task 5: Team skill routes (read, write, copy, copy from library)

**Files:**
- Modify: `internal/dashboard/api_skills.go` (handlers take a scope; `auditSkill`; `createFailed`; `skillMissing`
  uses `store.MissingSkillMessage`)
- Create: `internal/dashboard/api_team_skills.go` (route registration and the team scope resolver)
- Modify: `internal/dashboard/api_team_models.go` (`teamFor` takes the 403 text; register in `teamAPIRoutes`)
- Modify: `openapi.yaml`, `docs/reference/http-routes.md`, `docs/concepts/roles.md`
- Test: new `internal/dashboard/api_team_skills_test.go`

**Interfaces:**
- Consumes: `SkillScope`, the scoped store calls (Task 1), `newTeamsEnv` (Payments: `viewer`, `maintainer`;
  Widgets: `otherMaintainer`, `other`; `admin`).
- Produces:
  ```go
  // libScope is the library a skill handler works on.
  type libScope struct {
      sc   store.SkillScope
      team store.Team // zero for the global library
  }
  func (d *Dashboard) teamForMsg(w, r, need Role, forbidden string) (store.Team, Role, bool) // teamFor calls it with msgTeamWrite
  ```
  Routes: `GET /api/teams/{id}/skills`, `GET /api/teams/{id}/skills/{name}`,
  `GET /api/teams/{id}/skills/{name}/versions/{v}` (RoleViewer); `POST /api/teams/{id}/skills` {name, content},
  `PUT /api/teams/{id}/skills/{name}` {content, version}, `DELETE /api/teams/{id}/skills/{name}`,
  `POST /api/teams/{id}/skills/{name}/copy` {name}, `POST /api/teams/{id}/library-skills/{name}/copy` {name}
  (RoleMaintainer). Response bodies are the global ones (`LibrarySkillView`, `SkillDetailView`,
  `SkillWrittenView`, `SkillInUseView`). A team create has no `addToDefaults`.
- A team's views show the source repository path to every member (`sourceView(s, showRepo: admin || team)`).

- [ ] **Step 1: Write the failing tests**

```go
func TestTeamSkillAccess(t *testing.T)
// Table over every route: `other` (on no Payments role) 404; `viewer` 200 on GETs, 403 `only maintainers of this
// team change its skills` on writes; `otherMaintainer` 403 on writes to Payments; `maintainer` and `admin` succeed.

func TestTeamSkillWrites(t *testing.T)
// maintainer creates "sec" (201, version 1); PUT with a stale version -> 409; PUT with a secret -> 400
// `the skill contains a secret pergent.sh holds`; copy to "sec2" -> 201; copy-from-library of global "lint" as
// "lint" -> 201 and the team's "lint" has source null (editable); DELETE "sec2" -> 200.
// GET /api/skills (global) never lists "sec"; GET Widgets' skills never lists it.

func TestTeamSkillDeleteInUse(t *testing.T)
// main/acme/payments (owned by Payments) names "team:sec": DELETE -> 409 SkillInUseView listing it.

func TestTeamSkillFull(t *testing.T)
// 200 skills in Payments: the next create -> 400 `this team holds 200 skills, the most it can`.

func TestTeamSkillAudit(t *testing.T)
// auditDetails(e, "skill_created") has an entry starting `team=Payments sec:`; no skill text in any detail.
```

- [ ] **Step 2: Run to see them fail.** `go test ./internal/dashboard -run 'TestTeamSkill' -v`
- [ ] **Step 3: Implement.** The global admin routes keep their paths and behavior and now call the same handlers
with `libScope{sc: store.GlobalLibrary}`. Post-write: `d.inputs.invalidate()`, and `d.recheck` for the
repositories the team owns (`TeamSkillUsers(team, "")`).
- [ ] **Step 4: Add the routes and schemas to `openapi.yaml`; add rows to `http-routes.md` and `roles.md`.**
Run: `go test ./internal/dashboard -run 'TestTeamSkill|TestOpenAPI|TestTeamRoutesRecorded|TestSkill' -v`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(dashboard): team skill routes`

---

### Task 6: Team installs and updates from git

**Files:**
- Modify: `internal/dashboard/api_skill_fetch.go` (handlers take a `libScope`; `ownFetch`; the source check)
- Modify: `internal/dashboard/api_team_skills.go` (register the 4 fetch routes)
- Modify: `openapi.yaml`, `docs/reference/http-routes.md`
- Test: `internal/dashboard/api_team_skills_test.go`

**Interfaces:**
- Consumes: `SkillFetch.Team`, `InstalledFrom(ctx, sc, src)` (Task 2), `libScope` (Task 5).
- Produces: routes `POST /api/teams/{id}/skill-fetches`, `GET /api/teams/{id}/skill-fetches/{fid}`,
  `POST /api/teams/{id}/skill-fetches/{fid}/install` {names}, `POST /api/teams/{id}/skill-fetches/{fid}/update`
  {names} (RoleMaintainer); `func (d *Dashboard) teamMayRead(ctx, team int64, kind, instance, repo string) (bool, error)`:
  a URL source is allowed; an instance source needs the repository switched on in pergent.sh **and**
  `OwnerTeam(instance, repo) == team`.
- `ownFetch` also requires `fetch.Team == scope team` (a global read on a team route, or the reverse, is 404).

- [ ] **Step 1: Write the failing tests**, using `e.skillRepo` for the fake reader:

```go
func TestTeamInstallSource(t *testing.T)
// Payments maintainer reads main/acme/payments (owned) -> 201; main/acme/widgets (only covered) -> 403
// `a team installs only from repositories it owns, or a public URL`; a public https URL -> 201.
// Payments owns the instance entry: a repository on that instance that is not switched on -> 403.

func TestTeamInstallRecheck(t *testing.T)
// Read of acme/payments done; the admin moves the owner tick to Widgets; install -> 403, nothing saved;
// the same for update.

func TestTeamFetchIsTheTeams(t *testing.T)
// A Payments read: GET on Widgets' route -> 404; GET on the global admin route -> 404; installing it adds to
// Payments only (GET /api/skills unchanged).
```

- [ ] **Step 2: Run to see them fail.** `go test ./internal/dashboard -run 'TestTeamInstall|TestTeamFetch' -v`
- [ ] **Step 3: Implement.** The check runs after `skillfetch.Normalize` in `startSkillFetch` and again after
`ownFetch` in `installSkills` and `updateSkills`. `Taken` in the fetch view lists the scope's skills.
A team install has no `addToDefaults`.
- [ ] **Step 4: openapi and docs; run** `-run 'TestTeamInstall|TestTeamFetch|TestOpenAPI|SkillFetch|Install'`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(dashboard): a team installs skills from repositories it owns`

---

### Task 7: Repository settings with `team:` entries

**Files:**
- Modify: `internal/dashboard/api_write.go` (`skillNames`, `skillsSetting`, `putSettings`, `resetSettings`,
  `switchOn` / `parseSwitchOnSetup`), `internal/dashboard/api_operator.go` (`defaultSkillsSetting`),
  `internal/dashboard/api_skills.go` (`checkSkillBudget(r, repo *store.RepoRef, names)`)
- Modify: `internal/dashboard/view.go` + the code that fills `RepositoryDetailView` and `TeamPageView`
- Modify: `openapi.yaml`
- Test: `internal/dashboard/api_team_skills_test.go`, `internal/dashboard/api_skills_test.go`

**Interfaces:**
- Consumes: `MissingSkillError`, `MissingSkillMessage`, `CollisionMessage`, `TeamSkillUsers` (Task 3),
  `ownerMaintainer` / `msgNotOwnerMaintainer` (onboard.go).
- Produces:
  ```go
  func skillNames(names []string, allowTeam bool, refuseTeam string) ([]string, string)
  // RepositoryDetailView:
  TeamSkills       []TeamSkillOptionView `json:"teamSkills"`       // owner team's skills; [] with no owner
  CanSetTeamSkills bool                  `json:"canSetTeamSkills"` // admin, or maintainer of the owner team
  type TeamSkillOptionView struct { Name string `json:"name"`; Version int `json:"version"`; Size int `json:"size"` }
  // TeamPageView:
  SkillUsers []string `json:"skillUsers"` // "instance/path" of repositories the team owns that name its skills
  ```
- A save is 403 when the set of `team:` entries in the new list differs from the stored list's and the session
  is not `CanSetTeamSkills`. The comparison runs inside `UpdateDashboardRepo`'s callback, on the stored row.

- [ ] **Step 1: Write the failing tests**

```go
func TestRepoSettingsTeamEntries(t *testing.T)
// Payments owns main/acme/payments and has "sec".
// maintainer PUT skills ["lint","team:sec"] -> 200; GET detail: teamSkills == [{sec,1,size}], canSetTeamSkills.
// otherMaintainer (covers it) PUT ["lint"] (drops team:sec) -> 403 `only maintainers of the owner team and admins
// can do this`; otherMaintainer PUT changing only other settings with the list unchanged -> 200.
// otherMaintainer POST .../settings/reset -> 403, list unchanged; maintainer reset -> 200.
// PUT ["lint","team:lint"] -> 400 CollisionMessage("lint"). PUT ["team:nope"] -> 400 `skill "team:nope" is not in
// the owner team's skills`. On a switched-on repository with no owner: 400 `needs an owner team`.

func TestTeamEntryRefusedElsewhere(t *testing.T)
// PUT /api/admin/defaults skills ["team:sec"] -> 400 `the default skill list can't name a team skill`.
// POST /api/repositories with skills ["team:sec"] -> 400 `add team skills in the repository's settings once it is on`.

func TestTeamSkillsBudget(t *testing.T)
// global "lint" 500 KiB + Payments "sec" 450 KiB: PUT ["lint","team:sec"] -> 400 with the budget text.

func TestTeamPageSkillUsers(t *testing.T)
// After the PUT above: GET the Payments team page -> skillUsers == ["main/acme/payments"]; Widgets' page -> [].
```

- [ ] **Step 2: Run to see them fail.** `go test ./internal/dashboard -run 'TestRepoSettingsTeamEntries|TestTeamEntryRefusedElsewhere|TestTeamSkillsBudget|TestTeamPageSkillUsers' -v`
- [ ] **Step 3: Implement.** `skillMissing` maps a `*MissingSkillError` with `NoOwner` and a `team:` name to the
right text.
- [ ] **Step 4: openapi; run the new tests and** `-run 'Settings|Defaults|SwitchOn|Skill|TeamPage|TestOpenAPI'`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(dashboard): team: entries in a repository's skill list`

---

### Task 8: Web: the team Skills tab

**Files:**
- Modify: `web/src/api.ts` (`TeamTab` gets `"skills"`; scoped path builders and query keys; new view fields)
- Create: `web/src/skillScope.ts`
- Modify: `web/src/pages/Skills.tsx`, `SkillEditor.tsx`, `SkillInstall.tsx`, `SkillUpdates.tsx`,
  `web/src/skillFetch.tsx` (take a scope), `web/src/pages/Team.tsx` (tab), `web/src/App.tsx` (team routes)
- Test: `web/src/pages/TeamSkills.test.tsx` (new), `Skills.test.tsx`, `SkillEditor.test.tsx`,
  `SkillInstall.test.tsx`, `SkillUpdates.test.tsx`, `web/src/test/fixtures.ts`

**Interfaces:**
- Consumes: the Task 5-6 routes; `TeamPageView.role`.
- Produces:
  ```ts
  export type SkillScope = { team?: number };
  export function useSkillScope(): { scope: SkillScope; canWrite: boolean; home: string };
  // global: canWrite = me.admin, home "/skills"; team: canWrite = role maintainer|admin, home paths.team(id, "skills")
  export function skillsKey(scope: SkillScope): unknown[]; // ["skills"] or ["team-skills", id]
  paths.apiSkills(scope), paths.apiSkillOf(scope, name), paths.apiSkillVersionOf(scope, name, v),
  paths.apiSkillWrite(scope, name?), paths.apiSkillCopyOf(scope, name), paths.apiSkillFetchesOf(scope),
  paths.apiSkillFetchOf(scope, id), paths.apiSkillFetchActionOf(scope, id, action),
  paths.apiTeamSkillFromLibrary(id, name), paths.teamSkill(id, name), paths.teamSkillNew(id),
  paths.teamSkillInstall(id), paths.teamSkillUpdates(id, name)
  ```
  Routes `teams/:id/skills/new`, `teams/:id/skills/view/:name`, `teams/:id/skills/install`,
  `teams/:id/skills/updates` render the same pages (no `AdminOnly`; the server answers 404 or 403).
- In team scope: no **Add to default skills** box; the install text says installed skills are readable by every
  member of the team; **Copy from library** lists `GET /api/skills` and posts to `/api/teams/{id}/library-skills/{name}/copy`.

- [ ] **Step 1: Write the failing Vitest tests** in `TeamSkills.test.tsx` with `fakeApi`:
  - maintainer: the Skills tab lists the team's skills and shows **New skill**, **Copy from library**,
    **Install from git**, **Check for updates**; saving a new skill POSTs to `/api/teams/1/skills`.
  - viewer: the tab lists the skills, has none of those buttons, and the editor is read-only.
  - **Copy from library** POSTs `{name}` to `/api/teams/1/library-skills/lint/copy`.
  - the install page for the team has no "Add to default skills" box and POSTs to `/api/teams/1/skill-fetches`.
- [ ] **Step 2: Run to see them fail.** `cd web && npx vitest run src/pages/TeamSkills.test.tsx`
- [ ] **Step 3: Implement.** The global pages keep their paths and texts; their existing tests pass unchanged
except for fixture additions.
- [ ] **Step 4: Run** `cd web && npx vitest run src/pages/TeamSkills.test.tsx src/pages/Skills.test.tsx src/pages/SkillEditor.test.tsx src/pages/SkillInstall.test.tsx src/pages/SkillUpdates.test.tsx src/pages/Team.test.tsx src/api.test.ts`
and `npx tsc --noEmit`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(web): a Skills tab on the team page`

---

### Task 9: Web: the skill picker and the confirmations, plus the concept docs

**Files:**
- Modify: `web/src/pages/RepositorySettings.tsx` (picker, `RemoveRepository` confirm, repository teams editor),
  `web/src/pages/RepositoryDetail.tsx` (`OwnerActions` release confirm), `web/src/pages/TeamRepositories.tsx`
  (owner tick off, **Remove** entry), `web/src/pages/Team.tsx` (`confirmRemove`)
- Modify: `docs/concepts/skills.md` (a **Team skills** section; step 1 of how a review picks its skills),
  `docs/upgrading.md` (Unreleased: 2 new tables and a nullable column; a rollback keeps working and ignores
  team skills; reviews of repositories that name `team:` skills fail on the previous release with
  `is not in the skill library`)
- Test: `web/src/pages/RepositorySettings.test.tsx`, `RepositoryDetail.test.tsx`, `TeamRepositories.test.tsx`,
  `Team.test.tsx`

**Interfaces:**
- Consumes: `RepositoryDetailView.teamSkills`, `canSetTeamSkills`, `ownerTeam`, `settings.skills.value`;
  `TeamPageView.skillUsers` (Task 7).
- Produces: confirmation texts, exact:
  - repository (release, switch off, admin clears the owner): append
    `This repository uses N skills of <team>: its reviews will fail until they are removed from its list.`
    when N (`team:` entries in `settings.skills.value`) > 0.
  - team page (owner tick off, **Remove** entry, **Remove team**): append
    `These repositories this team owns use its skills: <a>, <b>. Their reviews will fail until the skills are removed from their lists.`
    for the `skillUsers` under that entry (an instance entry: every path on the instance; a repository entry:
    that path, case ignored), or all of them for **Remove team**.

- [ ] **Step 1: Write the failing Vitest tests**
  - picker as a Payments maintainer: `team:sec` rows appear with a `team` badge and its size counts in the total;
    turning one on and saving sends `"team:sec"` in `skills` (the save no longer drops `team:` entries).
  - picker as `otherMaintainer` (`canSetTeamSkills: false`): the `team:` rows are shown, disabled, and a save sends
    the stored `team:` entries back unchanged.
  - release with `skills.value = ["lint","team:sec"]`: `window.confirm` text contains
    `This repository uses 1 skills of Payments`.
  - team page owner tick off on the entry for `main/acme/payments` with `skillUsers: ["main/acme/payments"]`:
    the confirm text names `main/acme/payments`.
- [ ] **Step 2: Run to see them fail.** `cd web && npx vitest run src/pages/RepositorySettings.test.tsx src/pages/RepositoryDetail.test.tsx src/pages/TeamRepositories.test.tsx src/pages/Team.test.tsx`
- [ ] **Step 3: Implement**, then write the docs.
- [ ] **Step 4: Run the same files and** `npx tsc --noEmit`. Expected: PASS.
- [ ] **Step 5: Run the private-name scan on the branch diff** (the scan the repository's contributor notes
describe). Expected: no new hits.
- [ ] **Step 6: Commit** `feat(web): team: entries in the skill picker and the confirmations`
