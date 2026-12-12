# pergent.sh Agent Runner Seam Implementation Plan (Substrate, part 2 of 3: PR A)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Put an `AgentRunner` interface between the engine and `*kube.Launcher` for review and security Jobs, and store on each run, review member and security scan which runner launched it, with no change in behaviour.

**Architecture:** `e.Launcher *kube.Launcher` stays as it is: its nil-guards and the test hook `Launcher.LogStream` need the concrete type, and readiness, graph and skill fetch keep using it directly. Review and security call sites stop calling `e.Launcher` and call `e.agentRunner(name)` instead, which in this PR returns `e.Launcher` for `"kubernetes"` and an error for anything else. A migration adds `runner` columns; dispatch writes `"kubernetes"`; watch, logs, publish and delete read the stored value.

**Tech Stack:** Go 1.24.8, pgx, client-go. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-11-substrate-backend-design.md`, §6.2 and §11 step 2.

**Where this runs:** worktree `pergent.sh-substrate`, a new branch `feat/agent-runner-seam` from `origin/main` (PR A ships before PR B). The spec and the 3 plans go in this PR too.

## Global Constraints

- No behaviour change: every run is still a Job; every existing test passes unchanged except where a signature gains a `runner` argument.
- Interface, exactly as the spec (§6.2):

```go
type AgentRunner interface {
    Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error
    LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error
    Inspect(ctx context.Context, name string, now time.Time) (kube.Observation, error)
    Delete(ctx context.Context, name string) error
    DeleteFiles(ctx context.Context, name string) error
    Logs(ctx context.Context, name string, keepBytes int) (string, error)
    CheckoutLog(ctx context.Context, name string, keepBytes int) (string, error)
    PodState(ctx context.Context, name string) (text string, eventsForbidden bool, err error)
    JobSecrets(ctx context.Context, name string) (kube.Secrets, error)
    LinkedClones(ctx context.Context, name string) ([]kube.LinkedClone, error)
    CheckoutRepoURL(ctx context.Context, name string) (string, error)
    SecurityFailure(ctx context.Context, name string) (string, error)
}
```

- Runner names: constants `RunnerKubernetes = "kubernetes"`, `RunnerSubstrate = "substrate"` in package `store` (both the DB and the engine use them).
- Migration `0062_runner.sql`: `runner text NOT NULL DEFAULT 'kubernetes' CHECK (runner IN ('kubernetes', 'substrate'))` on `runs`, `review_members` and `security_scans`. Additive only, with the house comment that the previous release still runs on the migrated DB.
- `kube.ErrAlreadyExists` is a sentinel; `Launch` wraps the API error so both `errors.Is(err, kube.ErrAlreadyExists)` and `apierrors.IsAlreadyExists(err)` hold.
- Never return a typed nil inside an `AgentRunner`: when `e.Launcher == nil`, `agentRunner` returns `nil, errNoLauncher`.
- Store and engine tests need Postgres (`PERGENT_SH_TEST_DATABASE_URL`); locally they skip. Run only focused packages locally; CI runs them all. No local containers or DB.
- Public repo: name scan before push. Easy English in comments and docs. Commits `git commit -s` with the `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` line. Push and PR only on the owner's word; never merge.

## Review Focus

1. **A run whose stored runner is unknown** (a DB written by a later release, then rolled back to this one): watch logs and leaves the run for the next pass while its result token is valid; after the token expires (a security scan: after its deadline) the row fails with `the runner that started this review is not available` (a scan: the lost-scan message). Never a panic, never a hang. Tests in Task 2 and the final fix wave.
2. **Readiness scan and graph Jobs** must still be deleted through `e.Launcher.Delete`: only review, member and security paths change. Test in Task 2 (a readiness delete still hits the fake clientset).
3. **The leftover-Job path on launch** (`AlreadyExists`) must still delete the old Job and retry, through the new sentinel. Test in Task 2.
4. **A security scan and a review member** must carry the runner too, as well as the run row: the member's Job is watched by `watchMember`, the scan by its own loop. Tests in Task 1.
5. **Old rows** read back as `kubernetes` after the migration. Test in Task 1.

---

### Task 1: `runner` columns and store fields

**Files:**
- Create: `internal/store/migrations/0062_runner.sql`
- Modify: `internal/store/runs.go` (`type Run` at :91, its column list and scan; `MarkDispatched` at :1119)
- Modify: `internal/store/review_members.go` (`type ReviewMember` at :69, column list and scan; `MarkReviewMemberDispatched` at :446)
- Modify: `internal/store/security.go` (`type SecurityScan` at :57, column list and scan; `SecurityJobStart` at :103; `StartSecurityJob` at :279)
- Create: `internal/store/runner.go` (the 2 constants)
- Test: `internal/store/runs_test.go`, `internal/store/review_members_test.go`, `internal/store/security_test.go` (add to the existing files)

**Interfaces:**
- Produces:
  - `store.RunnerKubernetes`, `store.RunnerSubstrate` (untyped string constants)
  - `Run.Runner string`, `ReviewMember.Runner string`, `SecurityScan.Runner string`
  - `func (s *Store) MarkDispatched(ctx context.Context, id, jobName, runner, baseSHA, startSHA string, tokenHash []byte, expires, now time.Time) error` (new `runner` after `jobName`)
  - `func (s *Store) MarkReviewMemberDispatched(ctx context.Context, id, jobName, runner string, tokenHash []byte, expires, now time.Time) (first bool, err error)`
  - `SecurityJobStart.Runner string`, written by `StartSecurityJob`

- [ ] **Step 1: Write the failing tests**

```go
// runs_test.go
func TestMarkDispatchedStoresRunner(t *testing.T) // queue a run, claim it running, MarkDispatched(..., "job-1", RunnerSubstrate, ...) gives RunByID(...).Runner == "substrate"
func TestRunRunnerDefault(t *testing.T)           // a run never dispatched reads back Runner == "kubernetes"
// review_members_test.go
func TestMarkReviewMemberDispatchedStoresRunner(t *testing.T) // member read back has Runner == "substrate"
// security_test.go
func TestStartSecurityJobStoresRunner(t *testing.T)           // StartSecurityJob with Runner "substrate" gives the scan read back has Runner "substrate"
func TestRunnerCheck(t *testing.T)                            // MarkDispatched with runner "docker" gives error (the CHECK constraint)
```

- [ ] **Step 2: Run them to see them fail**

Run: `go vet ./internal/store/` then `go test ./internal/store/ -run 'Runner|StoresRunner' -v`
Expected: vet FAIL (`too many arguments` / unknown field). Without the DB env var the tests skip locally; CI runs them.

- [ ] **Step 3: Write the migration and the store changes.** Every caller of the 2 changed functions outside `internal/store` gets `store.RunnerKubernetes` for now (Task 2 replaces that with the resolved runner where it matters): `grep -rn 'MarkDispatched\|MarkReviewMemberDispatched' internal --include=*.go`.

- [ ] **Step 4: Check it builds and the focused tests pass**

Run: `go build ./... && go vet ./internal/store/ ./internal/engine/ && go test ./internal/store/ -run 'Runner|StoresRunner' -v`
Expected: build and vet clean; tests PASS in CI (skip locally).

- [ ] **Step 5: Commit**: `feat(store): record which runner launched a run`

---

### Task 2: `AgentRunner` and the engine call sites

**Files:**
- Create: `internal/engine/runner.go`
- Modify: `internal/kube/launcher.go:34` (`Launch` wraps `AlreadyExists`), `internal/kube/errors.go` (create: `ErrAlreadyExists`)
- Modify call sites (from the code map; review and security kinds only):
  - `dispatch.go:1011` Launch, `:1600` `deleteJob`
  - `apireview.go:287` Launch, `:350` DeleteFiles
  - `security.go:329` Delete, `:549` LaunchSecurity, `:783`/`:838` Inspect, `:793` SecurityFailure
  - `watch.go:105` Inspect, `:162` Delete
  - `logs.go:123` JobSecrets, `:137` Logs, `:156` CheckoutLog, `:169` PodState, `:191` LinkedClones, `:196` CheckoutRepoURL, `:298`/`:332` Inspect
  - `publish.go:1273` (member) and `:1288` (run) Delete
- Leave on `e.Launcher`: `readiness.go`, `graphs.go`, `legacy_panel.go`, `skillfetch`.
- Test: `internal/engine/runner_test.go`; extend `internal/engine/dispatch_test.go`

**Interfaces:**
- Consumes: `store.RunnerKubernetes`, `Run.Runner`, `ReviewMember.Runner`, `SecurityScan.Runner`, the new store signatures (Task 1).
- Produces:
  - `type AgentRunner interface { ... }` (Global Constraints)
  - `var _ AgentRunner = (*kube.Launcher)(nil)`
  - `func (e *Engine) agentRunner(name string) (AgentRunner, error)`: `""` or `store.RunnerKubernetes` gives `e.Launcher` (or `nil, errNoLauncher` when it is nil); anything else gives `nil, fmt.Errorf("unknown runner %q", name)`. Part 3 adds the `substrate` case.
  - `var kube.ErrAlreadyExists = errors.New("already exists")`
  - `func (d *dispatcher) deleteJob(ctx context.Context, runner, name string)`
  - `dispatcher` gets a field `runner string`, set at the top of the launch path to `store.RunnerKubernetes` (part 3 sets it from the backend choice) and passed to `MarkDispatched` / `MarkReviewMemberDispatched` / `SecurityJobStart.Runner`.

- [ ] **Step 1: Write the failing tests**

```go
func TestAgentRunnerKubernetes(t *testing.T)   // e.agentRunner("") and ("kubernetes") return e.Launcher (same pointer)
func TestAgentRunnerUnknown(t *testing.T)      // e.agentRunner("docker") gives err contains `unknown runner "docker"`
func TestAgentRunnerNoLauncher(t *testing.T)   // &Engine{} gives r == nil (untyped: `r == nil` is true) and errors.Is(err, errNoLauncher)
func TestLaunchAlreadyExistsSentinel(t *testing.T) // in internal/kube: fake clientset with the Job present gives errors.Is(err, ErrAlreadyExists) && apierrors.IsAlreadyExists(err)
func TestDispatchLeftoverJobStillDeleted(t *testing.T) // newTestEnv; pre-create the run's Job; dispatch gives the old Job is deleted and the run is retried (attempt counted), as before
func TestWatchUnknownRunnerWaits(t *testing.T) // a running run with Runner set to "substrate" in the DB (part 3 not wired) gives watch returns (false, nil), run state unchanged, a warning logged
func TestReadinessDeleteUnchanged(t *testing.T) // a readiness scan delete still deletes through e.Launcher (fake clientset sees the delete)
```

`TestWatchUnknownRunnerWaits` sets the column with a direct SQL update in the test (the CHECK allows `substrate`).

- [ ] **Step 2: Run them to see them fail**

Run: `go vet ./internal/engine/ ./internal/kube/`
Expected: FAIL (`undefined: AgentRunner`, `undefined: ErrAlreadyExists`).

- [ ] **Step 3: Implement.** Each changed call site reads the runner from the row it already has (`run.Runner`, `m.Runner`, `sc.Runner`); on an `agentRunner` error it does what it does today when the launcher call fails (watch: log and look again; logs: return the error to the handler; delete: log). The nil-guards on `e.Launcher` stay where they are. In dispatch, replace `apierrors.IsAlreadyExists(err)` with `errors.Is(err, kube.ErrAlreadyExists)` and drop the import if unused.

- [ ] **Step 4: Run the focused tests**

Run: `go build ./... && go vet ./... && go test ./internal/kube/ -run AlreadyExists -v && go test ./internal/engine/ -run 'AgentRunner|LeftoverJob|UnknownRunner|ReadinessDelete' -v`
Expected: build and vet clean; kube test PASS; engine tests PASS in CI (skip locally without the DB).

- [ ] **Step 5: Commit**: `refactor(engine): put review and security Jobs behind AgentRunner`

---

### Task 3: Docs and the PR (owner's word only)

- [ ] **Step 1:** `docs/upgrading.md` `## Unreleased`: one bullet in easy English: a migration adds a `runner` column to 3 tables; it only adds, so a rollback still works. Gate with `prose-slop-check`.
- [ ] **Step 2:** The private-name scan and the local-path and email scan from the pergent-developer memory, on the tree and on `git diff --name-only origin/main`. Both print nothing.
- [ ] **Step 3:** When the owner says so: push, open the PR with the `mattpocock-skills:pr` body. Do not merge.
