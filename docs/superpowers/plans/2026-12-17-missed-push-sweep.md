# Missed-push sweep Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every 10 minutes the leader lists the recently updated open changes of each repository and queues a review for a push that no webhook reported.

**Architecture:** One migration adds 3 columns. The store gets the sweep's state per project and one transaction, `QueueMissedPush`, that decides under the merge request's lock. The GitLab and GitHub clients get one list call each. The engine runs the sweep in its loop, on a 10-minute ticker and after the first pass of every term, and the reconcile marks pauses and resumes and reads the webhook's state.

**Tech Stack:** Go, pgx, Postgres, the hand-written GitLab and GitHub clients, the hand-written Prometheus text writer.

**Spec:** `docs/superpowers/specs/2026-12-17-missed-push-sweep-design.md`

## Global Constraints

- Base: this branch sits on `feat/leader-election` (PR 173). Rebase on `main` once that is merged. Every engine call takes the loop's context, which carries the term.
- Times: sweep every `10 * time.Minute`; grace `1 * time.Minute`; overlap `5 * time.Minute`; at most `5` pages of `100`; budget `30 * time.Second`; window at most `7 * 24 * time.Hour`.
- Migration `internal/store/migrations/0065_missed_push.sql`, adds only:
  - `ALTER TABLE projects ADD COLUMN review_from timestamptz DEFAULT now();` (nullable: empty means paused)
  - `ALTER TABLE projects ADD COLUMN pushes_checked_at timestamptz;`
  - `ALTER TABLE runs ADD COLUMN found_by_sweep boolean NOT NULL DEFAULT false;`
- No new config key and no new Helm value.
- Metric name `pergent_missed_pushes_total`, label `instance`, computed from the database at each scrape.
- Attention kind `webhook_disabled`, text verbatim: `GitLab has switched the webhook off after failed deliveries. Reviews start from the 10-minute check until it is on again. Open the webhook in GitLab and send a test event to turn it on.`
- Log line verbatim: `queued a review of a push that no webhook reported`, with `instance`, `project`, `mr`, `head`.
- A missed push is a normal push run (`store.TriggerPush`): the trust check, the quota and the CI wait apply.
- Public repository: no internal names, hosts or paths. Easy English in docs and comments.
- Tests that need Postgres skip without `PERGENT_SH_TEST_DATABASE_URL` and run only on CI. Locally run only named tests with `-run`; never the full suite, never a database or container.

## Review Focus

1. A webhook for a newer head lands between the list and the queue: the webhook's run must stay. Test: `TestQueueMissedPushYieldsToALaterRun` (Task 2).
2. A GitHub change left by the 1-minute grace must not hide behind a later `304`. Test: `TestMissedPushGitHubGraceIsNotHidden` (Task 4).
3. A repository whose list request fails, or runs out of budget, must keep its `pushes_checked_at`, so the next sweep sees the push. Test: `TestMissedPushFailedListKeepsTheWindow` (Task 4).
4. A paused repository: nothing during the pause, nothing pushed during the pause after a resume, the next push after the resume reviewed. Test: `TestMissedPushPauseAndResume` (Task 5).
5. An old change with no run and a change opened after `review_from` must be told apart by `created_at`, not by `updated_at`. Test: `TestQueueMissedPushOldChange` (Task 2).

---

### Task 1: The sweep's state per project

**Files:**
- Create: `internal/store/migrations/0065_missed_push.sql`
- Modify: `internal/store/projects.go` (`Project`, `projectSelect`, `scanProject`)
- Test: `internal/store/projects_test.go`

**Interfaces:**
- Produces:
  - `Project.ReviewFrom *time.Time` and `Project.PushesCheckedAt *time.Time`, read by `Project` and `Projects` (in `projectSelect`, never written by `UpsertProject`).
  - `func (s *Store) ProjectsToSweep(ctx context.Context) ([]Project, error)`: rows with `review_from IS NOT NULL`, ordered by `COALESCE(pushes_checked_at, review_from), instance, project_id`.
  - `func (s *Store) SetPushesChecked(ctx context.Context, instance string, projectID int64, at time.Time) error`
  - `func (s *Store) MarkSweepPaused(ctx context.Context, instance string, projectID int64) error`: both columns to NULL.
  - `func (s *Store) MarkSweepResumed(ctx context.Context, instance string, projectID int64, now time.Time) (bool, error)`: when `review_from IS NULL`, sets both to `now` and returns true; otherwise changes nothing.

- [ ] **Step 1: Write the failing tests**

`TestProjectSweepState`: a new `UpsertProject` row has `ReviewFrom` set and `PushesCheckedAt` nil; an upsert of the same row later keeps both; `SetPushesChecked(t1)` then `Project` gives `t1`; `MarkSweepPaused` gives both nil and `ProjectsToSweep` leaves the row out; `MarkSweepResumed(now)` returns true and sets both to `now`; a second call returns false and changes nothing.
`TestProjectsToSweepOrder`: 3 rows, one never checked with an old `review_from`, one checked long ago, one checked just now: the order is oldest first by `COALESCE(pushes_checked_at, review_from)`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/store -run 'TestProjectSweepState|TestProjectsToSweepOrder'`
Expected: does not compile (no such fields). Without a database they then SKIP; CI runs them.

- [ ] **Step 3: Write the migration and the 4 methods** with the signatures above.

- [ ] **Step 4: Build and vet**

Run: `go build ./... && go vet ./internal/store`
Expected: clean.

- [ ] **Step 5: Commit** `feat(store): keep how far the push check got per project`

### Task 2: Queue a missed push

**Files:**
- Modify: `internal/store/runs.go` (new method next to `EnqueueRun`; `found_by_sweep` in the insert)
- Modify: `internal/store/usage.go` (`MetricsTotals`), `internal/metrics/metrics.go`
- Test: `internal/store/missed_push_test.go`, `internal/metrics/metrics_test.go`

**Interfaces:**
- Consumes: `lockMR`, the supersede statements of `EnqueueRun`, `Republish`'s statement.
- Produces:

```go
type MissedPush struct {
	MR                   MRKey
	ProjectPath          string
	Head, Target         string
	Draft                bool
	CreatedAt, ListedAt  time.Time // the change's created_at; when the list was read
	ReviewFrom           time.Time // the project's
}

type MissedOutcome int

const (
	MissedNone MissedOutcome = iota
	MissedQueued
	MissedRepublished
)

func (s *Store) QueueMissedPush(ctx context.Context, m MissedPush) (MissedOutcome, string, error) // the run id when queued
```

  - `MetricsTotals.MissedPushes []MissedPushTotal` with `type MissedPushTotal struct { Instance string; Count int64 }`, from `runs WHERE found_by_sweep GROUP BY instance`.

The cases, in this order, all in one transaction under `lockMR`:

| Case | Outcome |
| --- | --- |
| Newest non-superseded run is this head and target, its `outcome = 'draft'`, `!m.Draft` | the same statement as `Republish(mr, head, target)`; `MissedRepublished` |
| Newest non-superseded run is this head and target | `MissedNone` |
| A run of this merge request has `created_at >= m.ListedAt` | `MissedNone` |
| No run of this merge request at all, and `m.CreatedAt` before `m.ReviewFrom` | `MissedNone` |
| Otherwise | as `EnqueueRun`, the new row with `found_by_sweep = true`; `MissedQueued` |

Factor the body of `EnqueueRun` after its lock into one helper used by both, so the two can't drift apart.

- [ ] **Step 1: Write the failing tests**, one per row of the table plus:
  - `TestQueueMissedPushYieldsToALaterRun`: `ListedAt` before a run of head Y that `EnqueueRun` made: `MissedNone`, and the run of Y is still live.
  - `TestQueueMissedPushOldChange`: no run, `CreatedAt = ReviewFrom - 1h`: `MissedNone`; `CreatedAt = ReviewFrom + 1h`: `MissedQueued`, the run has `found_by_sweep` and `trigger = 'push'`.
  - `TestQueueMissedPushSupersedesTheOldHead`: a queued run of head X, the sweep sees head Z: the run of X is superseded, the run of Z is queued.
  - `TestQueueMissedPushRepublishesOnce`: a published run with outcome `draft`, `Draft: false`: `MissedRepublished`; a second call before that review is published again republishes nothing more (`MissedNone`), and one after it was published as approved gives `MissedNone`.
  - `TestMetricsMissedPushes` in `internal/metrics`: 2 swept runs on one instance give `pergent_missed_pushes_total{instance="…"} 2`, with HELP and TYPE `counter`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/store -run 'TestQueueMissedPush' && go test ./internal/metrics -run TestMetricsMissedPushes`
Expected: does not compile.

- [ ] **Step 3: Implement** `QueueMissedPush`, the shared enqueue helper, the totals query and the metric (name, HELP text "Reviews queued by the check for pushes that no webhook reported, by instance.").

- [ ] **Step 4: Run the tests**

Run: the same command, then `go test ./internal/store -run 'TestEnqueueRun'`.
Expected: the metrics test PASS; the store tests SKIP locally and pass on CI.

- [ ] **Step 5: Commit** `feat(store): queue a review of a push that no webhook reported`

### Task 3: List the updated changes on GitLab and GitHub

**Files:**
- Modify: `internal/gitlab/client.go`, `internal/gitlab/types.go`
- Modify: `internal/github/client.go`, `internal/github/types.go`
- Test: `internal/gitlab/client_test.go`, `internal/github/client_test.go`

**Interfaces:**
- Produces:
  - `gitlab.MergeRequest` gets `CreatedAt, UpdatedAt time.Time` (`created_at`, `updated_at`).
  - `func (c *gitlab.Client) MergeRequestsUpdatedSince(ctx context.Context, projectID int64, since time.Time, maxPages int) (mrs []MergeRequest, complete bool, err error)`: `GET /projects/:id/merge_requests?state=opened&updated_after=<RFC3339>&order_by=updated_at&sort=asc&per_page=100`; `complete` is false when `maxPages` pages were read and `X-Next-Page` is set.
  - `gitlab.Hook` gets `AlertStatus string` (`alert_status`) and `DisabledUntil *time.Time` (`disabled_until`).
  - `EnsureHook` returns `(Hook, error)`: the hook as the list showed it before the update (`ID` set; a created hook has empty `AlertStatus`). Update its 4 callers.
  - `github.PullRequest` gets `CreatedAt, UpdatedAt time.Time`.
  - `func (c *github.Client) OpenPullsUpdatedSince(ctx context.Context, owner, repo string, since time.Time, etag string, maxPages int) (prs []PullRequest, newETag string, notModified bool, complete bool, err error)`: `GET /repos/:o/:r/pulls?state=open&sort=updated&direction=desc&per_page=100`; the first page with `If-None-Match: etag` when set; a `304` is `notModified` with no error; it reads pages until a PR's `updated_at` is before `since`; `newETag` is the first page's `ETag`.

- [ ] **Step 1: Write the failing tests** with `httptest` servers:
  - `TestMergeRequestsUpdatedSince`: the query has exactly the 5 parameters above; 2 pages are read; with `maxPages: 1` and a next page, `complete` is false.
  - `TestEnsureHookReportsAlertStatus`: a listed hook with `"alert_status":"temporarily_disabled","disabled_until":"2026-12-17T10:00:00Z"` is returned with both fields, and the PUT is still sent.
  - `TestOpenPullsUpdatedSince`: stops at the first PR older than `since`; sends `If-None-Match`; a `304` gives `notModified: true` and no error; returns the `ETag` header.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/gitlab -run 'TestMergeRequestsUpdatedSince|TestEnsureHook' && go test ./internal/github -run TestOpenPullsUpdatedSince`
Expected: does not compile.

- [ ] **Step 3: Implement.** GitHub needs a way to send one extra request header: add it as a parameter of an unexported helper next to `doMax`, not to every caller.

- [ ] **Step 4: Run the tests**

Run: the same command plus `go build ./...`.
Expected: PASS.

- [ ] **Step 5: Commit** `feat(gitlab, github): list the open changes updated since a time`

### Task 4: The sweep

**Files:**
- Create: `internal/engine/missed.go`
- Modify: `internal/engine/engine.go` (`Run`, a loop-only field `pullETags map[repoKey]string`)
- Test: `internal/engine/missed_test.go`

**Interfaces:**
- Consumes: Task 1 `ProjectsToSweep`, `SetPushesChecked`; Task 2 `QueueMissedPush`; Task 3 list calls.
- Produces: `func (e *Engine) sweepMissedPushes(ctx context.Context)`, and constants `missedInterval`, `missedGrace`, `missedOverlap`, `missedPages`, `missedBudget`, `missedLookback` with the values of the Global Constraints (`missedBudget` a `var`, so tests can shorten it).

Per project, in `ProjectsToSweep` order, while the budget lasts:
1. Skip it when its repository is not switched on now (`e.settings().Get`), or its instance has no platform.
2. `since = max(COALESCE(PushesCheckedAt, ReviewFrom) - missedOverlap, now - missedLookback)`; `listedAt = e.now()`.
3. List. GitLab: `MergeRequestsUpdatedSince(…, missedPages)`. GitHub: `OpenPullsUpdatedSince` through `plat.GitHub.App.Client(p.InstallationID)`, with `pullETags[key]`.
4. For each change: skip when `UpdatedAt` is after `listedAt - missedGrace` (note that one was skipped), or `Draft && !repo.ReviewDrafts`; else `QueueMissedPush`. On `MissedQueued` log the Global Constraints line and wake the dispatcher; on `MissedRepublished` log `published again a review held for a draft that no webhook said was ready` and wake.
5. A list or store error: log once (`warnEvery` keyed by project) and leave the project as it was.
6. Else move `pushes_checked_at`: GitLab, to `listedAt`, or to the last change's `UpdatedAt` when `complete` is false; GitHub, to `listedAt`, and save `newETag` only when nothing was skipped and nothing failed. A `304` means nothing changed since the saved `ETag`: move `pushes_checked_at` to `listedAt` and keep the `ETag`.

`Run`: a `missedInterval` ticker in the select; and `e.sweepMissedPushes(ctx)` after the first `e.pass(ctx)` of every term, in both branches.

- [ ] **Step 1: Write the failing tests** with `newTestEnv` and `newFakeGitHub`:
  - `TestMissedPushIsQueued`: GitLab lists an MR at head `sha('b')` updated 3 minutes ago, created after `review_from`; one run of it, woken, the log line.
  - `TestMissedPushWebhookOnItsWay`: updated 30 seconds ago: no run; 10 minutes later the next sweep queues it.
  - `TestMissedPushSkipsDrafts`: a draft in a repository with `ReviewDrafts: false`: no run.
  - `TestMissedPushRetarget`: same head, new target: a run of the new target.
  - `TestMissedPushFailedListKeepsTheWindow`: the list answers 500: `pushes_checked_at` unchanged; the next sweep, with a good answer, queues it.
  - `TestMissedPushBudget`: with `missedBudget` 1 ms and 2 repositories, the second keeps its time and goes first next sweep.
  - `TestMissedPushGitLabPages`: 6 pages: 5 are read, `pushes_checked_at` is the 500th change's `updated_at`.
  - `TestMissedPushGitHubETag`: the second sweep sends the `ETag`, the fake answers `304`, no request for page 2, no run.
  - `TestMissedPushGitHubGraceIsNotHidden`: a PR in its grace on the first sweep: the `ETag` is not saved, so the second sweep reads the page and queues it.
  - `TestMissedPushUntrustedAuthor`: an author without write access: the run waits as a webhook's would (`WaitUntrusted`).
  - `TestRunSweepsMissedPushesEveryTerm`: a term that skips the full reconcile still lists the changes once after its first pass.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/engine -run 'TestMissedPush|TestRunSweepsMissedPushesEveryTerm'`
Expected: does not compile; then SKIP without a database.

- [ ] **Step 3: Implement** `missed.go` and the `Run` changes.

- [ ] **Step 4: Build, vet and run the named tests**

Run: `go build ./... && go vet ./internal/engine && go test -race ./internal/engine -run 'TestMissedPush|TestRunSweepsMissedPushesEveryTerm|TestForgetLastTerm'`
Expected: clean; the database tests SKIP locally.

- [ ] **Step 5: Commit** `feat(engine): review pushes that no webhook reported`

### Task 5: The reconcile: pauses, resumes and a webhook that is off

**Files:**
- Modify: `internal/engine/reconcile.go`, `internal/engine/attention.go` (`attWebhookDisabled = "webhook_disabled"`)
- Modify: `web/src/pages/Attention.tsx` and `web/src/api.ts` only if they map attention kinds to text
- Test: `internal/engine/reconcile_test.go`, `internal/engine/missed_test.go`

**Interfaces:**
- Consumes: Task 1 `MarkSweepPaused`, `MarkSweepResumed`; Task 3 `EnsureHook` returning `Hook`.

- A stored project whose repository is paused (the `paused[...]` branch of `reconcile`, GitLab and GitHub): `MarkSweepPaused` after `pauseProject`.
- A repository switched on and reconciled (after `resolved[...] = id`): `MarkSweepResumed(e.now())`.
- `reconcileRepo`: `hook.AlertStatus` not empty and not `executable`, or `DisabledUntil` after now: `setAttention(attWebhookDisabled, <text>)`; `executable`: `clearAttention`; empty: nothing.

- [ ] **Step 1: Write the failing tests**
  - `TestReconcileWebhookDisabled`: the hook list says `temporarily_disabled`: the item is set with the verbatim text; then `executable`: cleared; then no field: unchanged.
  - `TestMissedPushPauseAndResume`: pause, an MR updated during the pause, a reconcile: `review_from` empty and the sweep lists nothing for it; resume, reconcile: `review_from` is now; the MR from the pause gets no run; a push after the resume does.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/engine -run 'TestReconcileWebhookDisabled|TestMissedPushPauseAndResume'`
Expected: FAIL to compile or SKIP without a database.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the named tests, and the web test of the page if it changed** (`npx vitest run src/pages/Attention.test.tsx`, never `npm install`).

- [ ] **Step 5: Commit** `feat(engine): show a GitLab webhook that is off, and stop the push check while paused`

### Task 6: Docs

**Files:**
- Modify: `docs/upgrading.md` (`## Unreleased`), `docs/concepts/metrics.md`, `docs/concepts/dashboard.md`

- [ ] **Step 1: Write**
  - `upgrading.md`: open changes with a lost push get a review within 10 minutes; an older change with no review stays without one until its next push; one migration that only adds columns; rollback is safe.
  - `metrics.md`: `pergent_missed_pushes_total`.
  - `dashboard.md`: the `webhook_disabled` item and what to do.
- [ ] **Step 2: Check** the 3 files with the owner's prose check (0 fail) and the private-name scan.
- [ ] **Step 3: Commit** `docs: the check for pushes that no webhook reported`
