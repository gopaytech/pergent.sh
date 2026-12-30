# Early scan results, part 2: pergent.sh

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A running scan shows the findings it sent so far, and a scan that dies keeps them.

**Architecture:** A new callback route stores the newest update of a running scan in its own table. When pergent.sh ends a scan with no result, it reads that row through the function that reads a normal result, and ends the scan as partial. The scan page shows the row while the scan runs.

**Tech Stack:** Go, Postgres (pgx), React and TypeScript, `openapi.yaml`.

**Spec:** `docs/superpowers/specs/2026-12-26-early-scan-results-design.md`, sections 4 to 7.

**Repo:** pergent.sh, branch `feat/early-scan-results`.

**Needs first:** the pergent release from `2026-12-29-early-scan-results-pergent.md`. This plan writes it as **v0.19.0**. If the release has another number, use that one everywhere. Tasks 1 to 5 can be built before the release. Task 6 can't.

## Global Constraints

- Always on. No setting, no config key and no version check.
- An update never makes a scan complete, never marks a finding as fixed, and never spends the scan's token.
- An update does not touch the findings list, the counts or the usage while the scan runs.
- Reason text, exact: `the findings are from the last update`. A cancelled scan keeps the plain reason `cancelled`.
- A result that pergent.sh can't use still fails the scan. The update is dropped then.
- The migration only adds. The number is `0075`. Check `origin/main` and the open branches again before the PR, because the runner skips a number that was applied before.
- Two releases can run at the same time during a rolling update. A row that the old release left must never show, and must never end up in a later run of the scan.
- Never log a token, an envelope or a finding's text.
- Run only the named tests locally. Start no container and no database: tests that need Postgres run in CI.
- Commit with `git commit -s`. Push, PR and release only when the owner says so. Never merge.
- The repo is public: easy English, no em dashes, no employer or internal names. Never write "chosen" in UI text.

## Review Focus

1. The final result and an update arrive together: the scan ends with the final result, and no row stays (Task 1).
2. An update of a scoped scan whose image ignored the categories: 422, so the page never shows findings of a full scan (Task 2).
3. An early list does not have an old open finding: that finding stays open when the scan dies (Task 3).
4. An update close to the size limits: it was taken, so it must also be usable when the scan dies (Task 3).
5. A dashboard tab that asks an older pod and gets no `early` field: the page works and shows no card (Task 5).

---

### Task 1: Store the newest update

**Files:**
- Create: `internal/store/migrations/0075_security_updates.sql`, `internal/store/security_updates.go`, `internal/store/security_updates_test.go`
- Modify: `internal/store/security_findings.go` (`FinishSecurityScan`), `internal/store/security.go` (`UnclaimSecurityScan`, `StartSecurityJob`)

**Interfaces:**
- Produces:

```go
// SecurityUpdate is the newest update a running scan's Job sent.
type SecurityUpdate struct {
	ReceivedAt time.Time
	Envelope   []byte
}

// PutSecurityUpdate replaces the update of a running scan. ok is false, and
// nothing changes, when the scan is not running or hash is not its token.
func (s *Store) PutSecurityUpdate(ctx context.Context, id string, hash, envelope []byte, now time.Time) (ok bool, err error)

// SecurityUpdate returns the update of a scan that is still running.
func (s *Store) SecurityUpdate(ctx context.Context, id string) (u SecurityUpdate, ok bool, err error)
```

Migration, with a comment that says why it is `json` and not `jsonb`, that it only adds, and that the previous release does not read it:

```sql
CREATE TABLE security_scan_updates (
    scan_id     uuid PRIMARY KEY REFERENCES security_scans (id) ON DELETE CASCADE,
    received_at timestamptz NOT NULL,
    envelope    json NOT NULL
);
```

`PutSecurityUpdate` locks the scan's row first, in the same statement or transaction, with the same condition as `FinishSecurityScan`. Without the lock, an update could be stored after the scan ended. `FinishSecurityScan`, `UnclaimSecurityScan` and `StartSecurityJob` delete the row in their own transactions.

- [ ] **Step 1: Write the failing tests** (Postgres, run in CI)
  - `TestPutSecurityUpdate`: stored for a running scan with its token; a second one replaces the first and its time; the bytes read back are the bytes stored; another token, a queued scan, an ended scan, an unknown id and an id that is not a UUID give `false`, no error and no change.
  - `TestSecurityUpdateKeepsTheToken`: after 2 updates, `FinishSecurityScan` with the same token works.
  - `TestSecurityUpdateDeleted`: no row after a finish, after `UnclaimSecurityScan`, and after `StartSecurityJob` for a row put there with plain SQL. A failed finish keeps the row.
  - `TestSecurityUpdateDuringFinish`: a transaction that holds the scan's row and ends the scan makes a waiting `PutSecurityUpdate` return `false`, and no row stays.
  - `TestSecurityUpdateOfAnEndedScan`: a row put there with plain SQL for an ended scan is not returned.
- [ ] **Step 2: Run** `go vet ./internal/store`. Expected: FAIL to build.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go vet ./internal/store && go test ./internal/store -run 'Migration' -count=1`. Expected: PASS. The new tests skip without a database.
- [ ] **Step 5: Commit** `feat: store the newest update of a running scan`

---

### Task 2: The route

**Files:**
- Create: `internal/engine/security_update.go`, `internal/engine/security_update_test.go`
- Modify: `internal/security/outcome.go`, `internal/callback/oneshot.go`, `internal/callback/security.go`, `internal/server/server.go`, `openapi.yaml`, `docs/reference/http-routes.md`
- Test: `internal/callback/security_test.go`, `internal/callback/preauth_test.go`, `internal/server/server_test.go`, `internal/dashboard/signin_jwt_test.go`

**Interfaces:**
- Consumes: `PutSecurityUpdate` of Task 1; `securityCaller`, `repoSecrets`, `withholdSecurity`, `securityResultOf`.
- Produces:
  - `security.Invalid Outcome`: the update can't be used.
  - `oneShotInvalid`, answered with 422 and the text `the update can't be used`.
  - `(e *Engine) UpdateSecurityScan(ctx context.Context, id, token string, body []byte) (security.Outcome, error)`, also on `callback.SecurityResults`.
  - `callback.SecurityUpdateHandler{Scans SecurityResults; Log *slog.Logger}` on `/security-scans/{id}/update`. Its `tooLarge` does nothing, so the scan goes on.

`UpdateSecurityScan`, in this order:
1. `securityCaller` says who may.
2. `security.ParseEnvelope`, then `withholdSecurity` with the repository's secrets and the token.
3. Encode the envelope again with `SetEscapeHTML(false)`, so it does not grow. Read these bytes with `securityResultOf`.
4. `Invalid` when the envelope can't be read, its status is not `partial`, its commit is not the scan's, or the result is unusable or `failed`. Log why, but only pergent.sh's own words.
5. `PutSecurityUpdate`. When it returns `false`, read the scan again: `Conflict` when it is not running, else `Unauthorized`, as `CompleteSecurityScan` does.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityUpdateHandler`: 204 and the body is passed on; no or a wrong token 401 before the body is read; `Conflict` 409; `Invalid` 422; over 12 MiB 413 with no call that ends the scan; GET 405; an engine error 500 with no detail.
  - A row for the route in `preauth_test.go`, in the route test of `server_test.go`, and in the page-path table of `signin_jwt_test.go` (`false`).
  - `TestSecurityUpdateCheck` (no database), on a function `securityUpdateOf(sc store.SecurityScan, body []byte, secrets []string) (stored []byte, why string)`: a good body has an empty `why`; status `complete`, status `failed`, another commit, wrong categories, a full scan with categories, a bad SARIF and text that is not JSON each have one. A secret in a title and in a state file is not in `stored`. A body with many `<` and `&` characters does not grow.
  - `TestUpdateSecurityScan` (Postgres, CI): an update is stored, the scan still runs, and there are no findings, counts or usage. A bad one keeps the last good one. Then `CompleteSecurityScan` with the same token works, and a later update is `Conflict`.
- [ ] **Step 2: Run** `go test ./internal/callback ./internal/server ./internal/engine ./internal/dashboard -run 'Security|PreAuth|Routes|OpenAPI|PagePath' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement**, with the route in `openapi.yaml` (operation `postSecurityScanUpdate`, answers 204, 401, 409, 413, 422 and 500), in its caller table and in `http-routes.md`.
- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Commit** `feat: take updates from a running scan`

---

### Task 3: A scan that dies keeps its last update

**Files:**
- Modify: `internal/engine/security.go` (`endSecurityScan`), `internal/engine/security_update.go`
- Test: `internal/engine/security_update_test.go`

**Interfaces:**
- Consumes: `Store.SecurityUpdate` of Task 1, `securityResultOf`.
- Produces: `(e *Engine) lastSecurityUpdate(ctx context.Context, sc store.SecurityScan) (res store.SecurityResult, ok bool, err error)`, with `res.Usage` set.

Only `endSecurityScan` changes, because every end that pergent.sh decides itself goes through it. `failSecurityCaller` stays: a source or a result that is too large still fails the scan.

With an update, the result is the update's, with the status `partial`. The reason is `cancelled` when the caller gave that, else the caller's reason, `; ` and `the findings are from the last update`. Secrets were withheld when the update was taken, so pass none. When the read fails, log it and return, as for a failed finish: the sweep tries again. When the stored update can't be used, log it and end the scan as today.

- [ ] **Step 1: Write the failing tests** (Postgres, run in CI). `TestSecurityEndKeepsUpdate`: each scan sent an update with 1 finding, coverage, state and tokens.

| End | Reason |
|---|---|
| The Job failed, past the grace time | `the scan Job ended without a result; the findings are from the last update` |
| The Job ran out of memory | `the scan ran out of memory; the findings are from the last update` |
| The deadline passed | `the scan took longer than its timeout; the findings are from the last update` |
| Cancelled, nothing sent in the grace time | `cancelled` |
| Cancelled on Substrate | `cancelled` |

  Each one: state `partial`; the finding is open and new; the usage row has the update's tokens; the coverage is set; `ContinueBase` returns this scan; no row stays in `security_scan_updates`.

  More tests:
  - `TestSecurityEndFixesNothing`: a finding of an earlier complete scan that is not in the update stays open, and `FixedCount` is 0.
  - `TestSecurityResultBeatsUpdate`: a posted result wins. One that can't be used, and one over 12 MiB, fail the scan with no findings.
  - `TestSecurityEndWithNoUpdate`: every end has the status and the reason of today.
  - `TestSecurityEndBigUpdate`: a SARIF just under 8 MiB, full of short values, is taken and is still usable at the end.
- [ ] **Step 2: Run** `go vet ./internal/engine`. Expected: FAIL to build.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go vet ./internal/engine && go test ./internal/engine -run 'Security' -count=1`. Expected: PASS. The new tests skip without a database.
- [ ] **Step 5: Commit** `feat: keep the last update of a scan that dies`

---

### Task 4: Give the Job the URL

**Files:**
- Modify: `internal/kube/security.go`, `internal/kube/actor.go`, `internal/engine/security.go`, `internal/substrate/runner.go`, `internal/kube/testdata/agent-jobs.golden.json`
- Test: `internal/kube/security_test.go`, `internal/kube/actor_test.go`, `internal/engine/security_test.go`, `internal/substrate/runner_launch_test.go`

**Interfaces:**
- Produces: `kube.SecurityJobParams.UpdateURL string`. `securityEnv` sends it as `PERGENT_SCAN_UPDATE_URL`, or leaves the variable out when it is empty. It is never an argument.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityUpdateURL` in `internal/kube`: the variable is set for any image tag, also `v0.15.0`; it is absent for an empty URL; no argument holds `/update`.
  - `TestSecurityLaunchJob`: the variable is `<callback URL>/security-scans/<id>/update`.
  - `TestLaunchBundle` and `TestLaunchRefused` in `internal/substrate`: the actor's variable has the actor's callback base, and an update URL on another host is refused.
- [ ] **Step 2: Run** `go test ./internal/kube ./internal/substrate -run 'Security|Agent|Launch' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.** `LaunchSecurity` on Substrate calls `swapBase("update URL", ...)`. Write the golden again with `-update-agent-jobs`: only the new variable may change in it.
- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Commit** `feat: tell a scan Job where to send updates`

---

### Task 5: The scan page

**Files:**
- Modify: `internal/dashboard/view.go`, `internal/dashboard/api_security.go`, `openapi.yaml`, `web/src/api.ts`, `web/src/pages/SecurityScan.tsx`
- Test: `internal/dashboard/api_security_test.go`, `internal/dashboard/openapi_test.go`, `web/src/pages/SecurityScan.test.tsx`

**Interfaces:**
- Consumes: `Store.SecurityUpdate`, `security.ParseEnvelope`, `security.ReadSARIF`.
- Produces: `SecurityScanDetailView.Early *SecurityEarlyView`, `json:"early"`, null unless the scan runs and sent an update.

```go
type SecurityEarlyView struct {
	UpdatedAt time.Time                  `json:"updatedAt"`
	Findings  []SecurityEarlyFindingView `json:"findings"`
}

type SecurityEarlyFindingView struct {
	Severity        string `json:"severity"`
	Title           string `json:"title"`
	File            string `json:"file"`
	StartLine       int    `json:"startLine"`
	Description     string `json:"description"`
	NeedsValidation bool   `json:"needsValidation"`
}
```

`securityEarlyView(u store.SecurityUpdate) (*SecurityEarlyView, error)` sorts by severity, then file, then line, as the findings list does, and keeps the first 1000. An update that can't be read is logged and gives null: the page must still open.

The card is above the log. Its texts, exact:
- title `Early results`, and on the right `Updated ` with the `Ago` component;
- `The scan is still running. This list can change until it ends.`;
- `No findings so far.` for an empty list.

Each row has `SeverityPill`, the title, the **Needs validation** badge, and `file:line`. The title is a button with `aria-expanded` that opens the description under it. All texts are plain text. An open row stays open when the page asks again and the finding is still there.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityEarlyView` (no database): the order, the limit of 1000, an empty list that is `[]` and not null, and an error for text that is not an envelope.
  - `TestSecurityScanDetailEarly` (Postgres, CI): null before an update; the time and the findings after one; null after the scan ends; a user who can't see the repository still gets 404.
  - In `SecurityScan.test.tsx`: the card with 2 findings and its texts; a click opens the description, and markup in it shows as text; `No findings so far.`; no card for `early: null`, and none when the field is missing; the card is above the log.
- [ ] **Step 2: Run** `go test ./internal/dashboard -run 'SecurityEarly|OpenAPI' -count=1` and `cd web && npx vitest run src/pages/SecurityScan.test.tsx`. Expected: FAIL.
- [ ] **Step 3: Implement**, with both views in `openapi.yaml` and in the schema table of `openapi_test.go`.
- [ ] **Step 4: Run** Step 2 again, then `npm run typecheck` and `npm run lint` in `web`. Expected: PASS.
- [ ] **Step 5: Look at the page** in the browser with test data: 2 findings, an open row, an empty list, a narrow window, light and dark.
- [ ] **Step 6: Commit** `feat: show the early results of a running scan`

---

### Task 6: The new pergent image and the docs

Needs the pergent release.

**Files:**
- Modify: `go.mod`, `go.sum`, `internal/config/config.go`, `internal/config/config_test.go`, `internal/result/result.go` (the version in its comment, after a check), `docs/reference/configuration.md`, `docs/concepts/security-scan.md`, `docs/upgrading.md`

- [ ] **Step 1: Get the 2 digests** from `ghcr.io` with an anonymous token. Check that both images have amd64 and arm64.
- [ ] **Step 2: Change the expected images in `config_test.go`,** and run `go test ./internal/config -run 'Default|Image' -count=1`. Expected: FAIL.
- [ ] **Step 3: Move the default images and `go.mod`** to v0.19.0 together. `CompactionMinVersion` stays v0.18.0. Run Step 2 again. Expected: PASS.
- [ ] **Step 4: Docs.**
  - `docs/concepts/security-scan.md`: **Early results** in **The Security tab**; **Cancel**, where a scan on Substrate keeps its last update; the new reason in **Why a scan ends partial or failed**, and the paragraph after the table; the new route in **Routes and metrics**.
  - `docs/upgrading.md`, under **Unreleased**: what is new; that it needs pergent v0.19.0 in `jobs.security_image`, and that an older image works as today; migration `0075` only adds; rolling back is safe, and a scan that runs during it shows no early results.
- [ ] **Step 5: Run** `go build ./...`, `go vet ./...` and the named tests of Tasks 2 to 5 once more. Expected: PASS.
- [ ] **Step 6: Commit** `feat: use pergent v0.19.0 and describe early results`

---

## After the tasks

1. A review of the whole branch, then the private-name scan of the diff and the commit messages.
2. Check the newest migration number on `origin/main` and on every open branch.
3. Ask the owner before the push and the PR. In CI, check that the Postgres tests ran and were not skipped. The owner merges.
4. Ask the owner before the release.
5. The owner starts the first real scan. Only that shows if a model sends findings early.
