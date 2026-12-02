# Security scan switch Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An admin switch on the Settings page that turns security scans off for every repository: Start scan is refused with a fixed message, queued scans fail, running scans finish.

**Architecture:** A nullable `repo_defaults.security_scans_enabled` column (NULL = on). The store reads it and writes it; turning it off fails the queued scans in the same transaction. The engine's `StartOff` and `RequestSecurityScan` read it, and `startSecurityScan` checks it again before a Job is made. The dashboard gets an admin route and a Settings card.

**Tech Stack:** Go, PostgreSQL (pgx), React 18 + TanStack Query, Vitest + Testing Library.

**Spec:** `docs/superpowers/specs/2026-12-02-security-scan-switch-design.md`

## Global Constraints

- Message, exact: `Security scans are disabled. Ask your administrator to enable them.`
- NULL or a missing `repo_defaults` row means on. An upgrade never turns scans off.
- A scan never starts while the switch is off.
- Turning off fails `queued` scans (state `failed`, reason = the message, `finished_at` = now). `running` scans are not touched.
- Audit actions, exact: `security_scans_enabled`, `security_scans_disabled`. Saving the value already stored writes no audit entry.
- Routes, exact: `GET /api/admin/security-scans` and `PUT /api/admin/security-scans`, body and answer `{"enabled": bool}`. Admin only.
- Tests: never run the full suite locally. Run `go test` only with an exact `-run '^TestName$'`. Never start Postgres or any container; DB tests skip without the test database and CI runs them. No `npm ci` / `npm install`; web tests run in CI.
- Commits end with the Co-Authored-By line the controller gives. Use neutral names (`acme/widgets`, `maya`) in tests and docs.

## Review Focus

1. A fresh install or an upgrade with no `repo_defaults` row: scans are on. (Task 1 test.)
2. A scan queued after the engine's check but before the switch-off commits: it fails at launch, no Job is made. (Task 2 test.)
3. An admin's Start scan, and a Continue or scoped start, while off: refused with the message, not with another reason. (Task 2 test.)
4. Turning the switch on, or saving off twice: no queued scan is failed and no second audit entry is written. (Task 1 and Task 3 tests.)
5. A running scan when the switch goes off: it keeps state `running`, and later ends with its own result. (Task 1 test.)

---

### Task 1: Store and migration

**Files:**
- Create: `internal/store/migrations/0058_security_scan_switch.sql`
- Create: `internal/store/security_switch.go`
- Test: `internal/store/security_switch_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) SecurityScansEnabled(ctx context.Context) (bool, error)`: true for NULL or no row.
  - `func (s *Store) SetSecurityScansEnabled(ctx context.Context, on bool, reason string, now time.Time) (changed bool, failed int, err error)`: `changed` is false when the stored value (NULL read as true) already equals `on`. When `on` is false, it fails every `queued` scan with `reason` and returns how many. One transaction, holding `pg_advisory_xact_lock(securityScanLock)` (the lock `ClaimSecurityScan` takes), so a claim cannot run between the write and the failing.

- [ ] **Step 1: Write the migration**

```sql
ALTER TABLE repo_defaults ADD COLUMN security_scans_enabled boolean;
```

The write is an upsert on `id = 1`. A new row sets `updated_at = now`. A conflict updates only `security_scans_enabled`, so the Defaults card's other values stay as they were.

- [ ] **Step 2: Write the failing tests** in `security_switch_test.go`, in the style of `comment_test.go` (same DB test helper):
  - `TestSecurityScansEnabledDefault`: a new store reads `true`.
  - `TestSetSecurityScansEnabled`: `Set(false)` → `changed` true, read `false`; `Set(false)` again → `changed` false, `failed` 0; `Set(true)` → `changed` true, read `true`.
  - `TestSetSecurityScansOffFailsQueued`: queue scan B on one project, then scan A on another; `ClaimSecurityScan` with limit 1 claims the oldest, so B is `running` and A stays `queued`; `Set(false, msg, now)` → `failed == 1`; A is `failed` with `Reason == msg` and `FinishedAt` set; B is still `running`. Then `Set(true)` → `failed == 0`.

- [ ] **Step 3: Run them to see them fail**

Run: `go build ./... && go vet ./internal/store && go test ./internal/store -run '^TestSecurityScansEnabledDefault$|^TestSetSecurityScansEnabled$|^TestSetSecurityScansOffFailsQueued$'`
Expected: a build failure (functions not defined). Without the test database the tests skip; CI runs them.

- [ ] **Step 4: Implement the two functions in `security_switch.go`**

- [ ] **Step 5: Build and vet, then run the same command.** Expected: PASS or skip.

- [ ] **Step 6: Commit** `feat(store): security scan switch`

---

### Task 2: Engine refusal and launch guard

**Files:**
- Modify: `internal/security/start.go` (new error)
- Modify: `internal/engine/security.go` (`StartOff`, `RequestSecurityScan`, `startSecurityScan`)
- Modify: `internal/dashboard/dashboard.go` (the `SecurityScans` interface and its comment)
- Modify: `internal/dashboard/api_security.go` (the `StartOff` caller near line 365, the 409 list near line 845)
- Modify: `internal/dashboard/api_security_test.go` (`fakeSecurity.StartOff`, the 409 table near line 509)
- Test: `internal/engine/security_test.go`

**Interfaces:**
- Consumes: `Store.SecurityScansEnabled` (Task 1).
- Produces:
  - `security.ErrDisabled = errors.New("Security scans are disabled. Ask your administrator to enable them.")`
  - `func (e *Engine) StartOff(ctx context.Context) (string, error)`: when the switch is off, it returns `ErrDisabled.Error()`. Otherwise it returns the existing `ErrOff` reason, or `""`.
  - `SecurityScans.StartOff(ctx context.Context) (string, error)` in the dashboard interface.

- [ ] **Step 1: Write the failing engine tests** in `security_test.go` (use `newSecurityEnv`, `secQueue`, `secScan`, `secJob`, `secAdmin`):
  - `TestSecurityStartDisabled`: `env.Store.SetSecurityScansEnabled(ctx, false, security.ErrDisabled.Error(), env.Now())`, then:
    - `StartOff(ctx)` returns the message;
    - `RequestSecurityScan(ctx, secAdmin(testProjectPath))` gives `errors.Is(err, security.ErrDisabled)`;
    - with `SecurityEgress = false` too, `StartOff` still returns the disabled message, because the switch is checked first;
    - after `Set(true)`, `StartOff` returns `""`.
  - `TestSecurityLaunchWhileDisabled`: switch off, then `secQueue` a scan (this is the race the guard covers), claim it with `ClaimSecurityScan`, then call `env.Engine.startSecurityScan(ctx, claimed)`. Expected: state `failed`, `Reason == security.ErrDisabled.Error()`, and `secJob(...) == nil`.
  - Update `TestSecurityStartOffWithoutEgress` to the new signature.

- [ ] **Step 2: Run to see them fail**

Run: `go test ./internal/engine -run '^TestSecurityStartDisabled$|^TestSecurityLaunchWhileDisabled$|^TestSecurityStartOffWithoutEgress$'`
Expected: a build failure.

- [ ] **Step 3: Implement**
  - `RequestSecurityScan`: right after `CheckScope`, before the `SecurityEgress` check, read the switch. On a read error return the error. When the switch is off, return `ErrDisabled`.
  - `startSecurityScan`: make the switch the first case. On a read error, fail the scan with `could not read the security scan switch`. When the switch is off, fail it with `ErrDisabled.Error()`.
  - Update the dashboard caller: on an error, `d.failed(w, r, "reading the security scan switch", err)`. Add `security.ErrDisabled` to the 409 `errors.Is` list. Change `fakeSecurity.StartOff` to the new signature, returning `f.off, nil`.
  - Add `"disabled": {security.ErrDisabled, security.ErrDisabled.Error()}` to the dashboard 409 table.

- [ ] **Step 4: Build, vet, run** the engine tests above, plus `go test ./internal/dashboard -run '^<the test holding the 409 table>$'`. Expected: PASS or skip.

- [ ] **Step 5: Commit** `feat: refuse security scans while the switch is off`

---

### Task 3: Admin route

**Files:**
- Create: `internal/dashboard/api_security_switch.go`
- Modify: `internal/dashboard/api_operator.go` (register beside the comment-footer routes, line 92)
- Modify: `internal/dashboard/view.go` (`SecurityScansSwitchView{Enabled bool `json:"enabled"`}`)
- Modify: `internal/dashboard/access_test.go` and `api_operator_test.go`: add `/api/admin/security-scans` to the admin-only target lists (lines 58, 107, 1346).
- Test: `internal/dashboard/api_security_switch_test.go`

**Interfaces:**
- Consumes: `Store.SecurityScansEnabled`, `Store.SetSecurityScansEnabled` (Task 1), `security.ErrDisabled` (Task 2).
- Produces: `GET`/`PUT /api/admin/security-scans`, with `SecurityScansSwitchView` as the answer.

- [ ] **Step 1: Write the failing test** `TestSecurityScansSwitchAPI`, in the style of `TestCommentFooterAPI`:
  - `GET` as admin → `{"enabled": true}`;
  - `PUT {"enabled": false}` → 200, `{"enabled": false}`, and one audit row `security_scans_disabled` whose detail is `queued_failed=1` (queue one scan first);
  - `PUT {"enabled": false}` again → 200 and no new audit row;
  - `PUT {"enabled": true}` → audit row `security_scans_enabled`, detail `queued_failed=0`;
  - `PUT {}` and `PUT {"enabled": "no"}` → 400 `The body is {"enabled": true|false}.`;
  - a maintainer → 403 (covered by the access-list change).

- [ ] **Step 2: Run to see it fail**

Run: `go test ./internal/dashboard -run '^TestSecurityScansSwitchAPI$'`
Expected: a build failure, or 404 on the route.

- [ ] **Step 3: Implement** `getSecurityScansSwitch` and `putSecurityScansSwitch`. Follow `api_comment_footer.go`: `decodeStrict` into `struct{ Enabled *bool }`, and nil → 400. Call `SetSecurityScansEnabled(ctx, on, security.ErrDisabled.Error(), d.now())`. On a store error, log it and answer 500 `msgWriteFailed`. When `changed`, log and audit with detail `queued_failed=<n>`.

- [ ] **Step 4: Build, vet, run** the test and the edited access tests by their exact names. Expected: PASS or skip.

- [ ] **Step 5: Commit** `feat(dashboard): admin route for the security scan switch`

---

### Task 4: Settings card and docs

**Files:**
- Modify: `web/src/api.ts` (`export type SecurityScansSwitchView = { enabled: boolean }`)
- Modify: `web/src/pages/AdminSettings.tsx` (`SecurityScansCard`, between `CommentFooter` and `Models`)
- Modify: `web/src/pages/AdminSettings.test.tsx` (base routes near line 63, a new `describe`)
- Modify: `docs/concepts/security-scan.md`, `docs/concepts/dashboard.md` (the Settings page section), `docs/upgrading.md` (`## Unreleased`)

**Interfaces:**
- Consumes: `GET`/`PUT /api/admin/security-scans` (Task 3).

- [ ] **Step 1: Write the failing tests.** Add `"GET /api/admin/security-scans": { body: { enabled: true } }` to the file's base routes, so the other describes still load. Then add `describe("AdminSettings security scans")`:
  - `shows the switch on`: a heading `Security scans`, the text `Let maintainers and admins start security scans.`, and the switch is checked.
  - `turning scans off saves enabled false`: click the switch, then `Save`; `fake.find("PUT", "/api/admin/security-scans")` has body `{ enabled: false }`. After the answer `{ enabled: false }`, the switch is unchecked.
  - `Save is off until the switch changes`.

- [ ] **Step 2: Implement the card.** Use the query key `["admin-security-scans"]`, and the `foldCard` / `setRow` / `foot` classes and `Switch` from `../ui`, like `CommentFooter`. The help text, exact:
  `Let maintainers and admins start security scans.` and `Turning this off fails the queued scans; running scans finish.`
  On success, `setQueryData` with the answer. On an error, show `ErrorBox`.

- [ ] **Step 3: Docs.**
  - `security-scan.md`: a short section that says where the switch is, the message, and what happens to queued and running scans.
  - `dashboard.md`: one line on the new Settings card.
  - `upgrading.md`: one migration (`0058`), and scans stay on after the upgrade.
  - Gate: the controller runs the prose check on each changed doc; it must pass.

- [ ] **Step 4: Check by reading.** There are no `node_modules`, so `tsc`, eslint and vitest run in CI. Check that the imports and types match `api.ts`.

- [ ] **Step 5: Commit** `feat(web): security scan switch on the Settings page`
