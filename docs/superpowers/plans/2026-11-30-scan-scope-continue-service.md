# Scan categories and Continue (pergent.sh service): implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A security scan can cover some of 18 categories, can continue from the newest scan that keeps its state, and a finding is marked fixed only by a complete scan that covered its category.

**Architecture:** A new leaf package `internal/security/category` holds the rule to category map and the 18 keys; the store, the security package and the dashboard all read it. Migration 0057 adds the scope columns and a SQL copy of the map (a function) for the backfill; a test pins the SQL copy to the Go map. The engine checks the scope at Start, builds the Continue prior at launch (merged findings, the ledger, the changed files from `forge.Inline.ChangedSince`), and checks the envelope's categories at the end.

**Tech Stack:** Go, pgx, Postgres 13, client-go (fake clientset in tests).

**Spec:** docs/superpowers/specs/2026-11-30-scan-scope-continue-design.md

**Plan set:** plan 1 of 2. Plan 2, `docs/superpowers/plans/2026-11-30-scan-scope-continue-dashboard.md`, is the API, the web pages and the user docs; it starts after Task 7 here.

## Global Constraints

- The 18 keys, in this order everywhere: `injection, access-control, resource-file, crypto-secrets, business-logic, feature-abuse, chained, obvious, web-auth, client-side, cloud-deployment, supply-chain, ai-llm, data-isolation, protocols-rpc, resource-exhaustion, memory-safety, desktop-mobile`. Labels and rules: the spec table "The 18 categories", verbatim.
- `other` is derived only. It is never sent to pergent, never picked, never stored in a scan's `categories`.
- Matching a rule: trim ASCII spaces (`" \t\n\r\v\f"`) at both ends, lower ASCII letters only. The 8 core keys match the whole rule. The 10 domain keys match the part before the first `#` (the whole rule when it has no `#`). Anything else is `other`.
- `SecurityScopeMinVersion = "v0.15.0"`. Default `jobs.image` and `jobs.security_image` tags move from `v0.14.0` to `v0.15.0`. No release, no tag, no chart version bump: v0.28.0 is not part of this plan.
- Env `PERGENT_SCAN_CATEGORIES`: the keys joined by `,` in contract order, set only when the scan has categories and the image passes the gate.
- Prior file: the `continue` key (`skill_commit`, `changed_files`) only on a Continue scan. A Fresh prior has no `continue` key at all. `changed_files` is `null` when unknown, `[]` for the same commit.
- Size order (`security.MaxPriorBytes`, 800 KiB): with the list; else `changed_files: null`; else the Fresh prior. Never drop `coverage-ledger.json` from a Continue prior.
- Notes on `continue_note`, verbatim: `the changed files are unknown: nothing was skipped`, `Continue was too big: the scan ran as Fresh`, `continue ignored: ` plus the envelope's `continue_ignored`.
- Fail reason, verbatim: `the scan image ignored the categories`.
- Fixed rule: only a complete scan fixes. A full scan fixes every open finding it did not find, `other` included. A scoped scan fixes only open findings whose category is in its categories. The skill-update baseline is the last complete **full** scan.
- Metric `pergent_security_scans_total` gets one label `scope` (`full` or `scoped`). No label per category.
- Migration `0057_security_scan_scope.sql` only adds; the previous release must still run on the migrated database.
- Tests: only the tests a step names, by exact name: `go test ./internal/<pkg> -run '^(TestA|TestB)$'`, plus `go vet ./internal/<pkg>`. Never `go test ./...`, a whole package or `make test`.
- Store, engine and dashboard tests that open a store need Postgres. It is not available here: those steps say **CI runs it**. Do not start Postgres, docker or any container. Web tests need `node_modules`: CI runs them; do not run `npm install`.
- Public repo: no local paths, emails, people's names, or employer, product, customer or internal host names in code, tests, docs or commits. Use `example.com` image names in new tests.

## Interface with pergent

The spec's "Appendix: the contract between the 2 repositories" is the authority; this plan uses its names verbatim. pergent.sh adds: the envelope fields `categories` and `continue_ignored`, the prior key `continue`, and the env `PERGENT_SCAN_CATEGORIES`.

Where the contract left a choice, this plan rules:

| Item | Ruling |
|---|---|
| A full scan whose envelope has non-empty `categories` | Fails with `the scan image ran a scoped scan, but this scan is a full one`. Without this, pergent.sh would fix every open finding after a scoped run. |
| A failed category check | Status `failed`, the usage is kept; findings, state and SARIF are dropped. |
| A Continue whose `findings.json` (base or last complete) is not a JSON array | Runs as Fresh with a 4th note: `the earlier findings could not be read: the scan ran as Fresh`. |
| `mode` and `continued_from` after a fall back to Fresh | They stay as the person asked; the note says what ran. |
| Envelope note and launch note | The envelope's note replaces the launch note. |

## Review Focus

1. **A rule with odd case or spaces**, such as `  attack-classes.md#INJECTION\t`: SQL and Go must give `injection`. (Task 3 `TestSecurityCategorySQLMatchesGo`.)
2. **A partial scan's `findings.json` misses findings the last complete scan had.** A complete Continue must still list them, so they are not marked fixed. (Task 5 `TestBuildContinuePrior` subtest "merge".)
3. **A newer image reports a scoped run for a full scan.** It must fail, never fix. (Task 7 `TestSecurityResultCategories` subtest "full scan, scoped envelope".)
4. **The scan image is downgraded while a scoped scan waits in the queue.** The launch must fail the scan with the gate text, never run it full. (Task 6 `TestSecurityLaunchScopeGate`.)
5. **The compare fails, is partial, or the base is not an ancestor.** `changed_files` must be `null` with the note, never `[]`. (Task 6 `TestSecurityContinuePrior`.)

---

### Task 1: The category map

**Files:**
- Create: `internal/security/category/category.go`
- Test: `internal/security/category/category_test.go`

**Interfaces:**
- Produces (package `category`, no internal imports):
  - `const Other = "other"`
  - `var Keys = []string{...}`: the 18 keys in contract order.
  - `func Label(key string) string`: the spec label; `"Other"` for `other`; `""` for an unknown key.
  - `func Domain(key string) bool`: true for the 10 file keys.
  - `func Of(rule string) string`: a key or `Other`.
  - `func Normalize(keys []string) ([]string, error)`: trims each key; returns them in contract order; nil for none. Errors, verbatim: `"<k>" is not a category key` (also for `""`), `"other" is not a category you can pick`, `category "<k>" is listed twice`.

- [ ] **Step 1: Write the failing tests**
  - `TestOf`: table. `ATTACK-CLASSES.md#Injection` injection; `  attack-classes.md#INJECTION\t` injection; `ATTACK-CLASSES.md#Chained vulnerabilities and trust boundaries` chained; `ATTACK-CLASSES.md#Chained vulnerabilities` other; `ATTACK-CLASSES.md# Injection` other; `ATTACK-CLASSES.md#Wildcard` other; `ATTACK-CLASSES.md` other; `CLIENT-SIDE.md#XSS` client-side; `client-side.md` client-side; `\vAI-AND-LLM.md#prompt\n` ai-llm; `MEMORY-SAFETY-AND-BINARY.md#` memory-safety; `security-audit` other; `injection` other; `""` other; `Key` other (Kelvin sign is not ASCII).
  - `TestKeysAndLabels`: 18 keys in contract order; `Label` of each is the spec label; `Label("other")` is `Other`; 8 are not `Domain` and 10 are.
  - `TestNormalize`: `[" obvious", "injection"]` gives `[injection obvious]`; nil and `[]` give nil; `["bogus"]`, `["other"]`, `["injection", "injection "]` and `[""]` give the 3 errors.
- [ ] **Step 2: Run them and see them fail**: `go test ./internal/security/category -run '^(TestOf|TestKeysAndLabels|TestNormalize)$'` (FAIL: package missing).
- [ ] **Step 3: Implement.** One table of `{Key, Label, File, Class}` (Class empty for a domain key), lower-cased lookup maps built at init. Lower with an ASCII-only helper, never `strings.ToLower` (the SQL copy uses `translate`).
- [ ] **Step 4: Run them and see them pass**, then `go vet ./internal/security/category`.
- [ ] **Step 5: Commit** `feat(security): the scan category map`

---

### Task 2: The version gate, the default images and the Job env

**Files:**
- Create: `internal/config/security_scope.go`
- Modify: `internal/config/model_window.go` (move the checks into a shared `imageGate`), `internal/config/config.go:34-37` (both tags `v0.15.0`), `internal/config/config_test.go:47`
- Modify: `internal/kube/security.go` (`SecurityJobParams.Categories`, the env)
- Modify: `charts/pergent-sh/values.yaml:101` (the example tag), `docs/reference/configuration.md:82-83`
- Test: `internal/config/security_scope_test.go`, `internal/kube/security_test.go`

**Interfaces:**
- Consumes: Task 1 `category.Keys`.
- Produces:
  - `var SecurityScopeMinVersion = "v0.15.0"`
  - `func SecurityScopeImage(image string) (ok bool, reason string)`: the same 4 reason texts as `ModelWindowImage`, with `SecurityScopeMinVersion`. Both call `func imageGate(image, min string) (bool, string)`.
  - `kube.SecurityJobParams.Categories []string`. `BuildSecurityJob` adds `PERGENT_SCAN_CATEGORIES` only when `len(Categories) > 0` and `config.SecurityScopeImage(p.Image)` passes.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityScopeImage`: the table of `TestModelWindowImage` with `v0.15.0` as the floor: `v0.15.0` and `v0.15.1` pass; `v0.14.0` gives `image tag "v0.14.0" is older than v0.15.0, the first pergent that reads them`; `main`, a digest and no tag give their texts; floor `""` gives `no pergent image reads them yet`.
  - `TestSecurityJobCategories`: table on `example.com/pergent-security:<tag>`: none gives no env; `[injection obvious]` on `v0.15.0` gives `injection,obvious`; the same on `v0.14.0` gives no env.
  - `TestLoadValid`: the default `jobs.image` tag is `v0.15.0`.
- [ ] **Step 2: Run them and see them fail**: `go test ./internal/config -run '^(TestSecurityScopeImage|TestModelWindowImage|TestLoadValid)$'` and `go test ./internal/kube -run '^(TestSecurityJobCategories|TestSecurityJobModelWindow)$'`.
- [ ] **Step 3: Implement**, and set `v0.15.0` in `values.yaml` and `configuration.md`.
- [ ] **Step 4: Run them and see them pass**; `go vet ./internal/config ./internal/kube`.
- [ ] **Step 5: Commit** `feat: the scan scope gate and pergent v0.15.0 images`

---

### Task 3: Migration 0057 and the scope columns

**Files:**
- Create: `internal/store/migrations/0057_security_scan_scope.sql`
- Modify: `internal/store/security.go` (struct, columns, queue, job start, `ContinueBase`, `SecurityScanState`)
- Modify: `internal/store/security_findings.go` (`category` on upsert, the filter, the row)
- Test: `internal/store/security_scope_test.go`

**Interfaces:**
- Consumes: Task 1 `category.Of`.
- Produces (package `store`):
  - `const SecurityModeFresh = "fresh"`, `SecurityModeContinue = "continue"`.
  - `SecurityScan` gets `Categories []string; Mode, ContinuedFrom, ContinueNote string; ContinuedFromNumber int64` (`ContinuedFrom` is `""` and the number 0 when none).
  - `SecurityScanRequest` gets `Categories []string; Mode, ContinuedFrom string` (`Mode ""` is stored as fresh; `Categories` nil is stored as `{}`).
  - `SecurityJobStart` gets `ContinueNote string`.
  - `SecurityFinding` gets `Category string`; `SecurityFindingFilter` gets `Category string`.
  - `func (s *Store) ContinueBase(ctx context.Context, instance, project string) (*SecurityScan, error)`: the newest scan by number whose state is complete or partial and whose `state_files` is not NULL; nil when none.
  - `func (s *Store) SecurityScanState(ctx context.Context, id string) (map[string]string, bool, error)`: a scan's `state_files`; false when the scan is gone or has none.

- [ ] **Step 1: Write the migration.** Header comment says what the previous release does with each part.
  - `security_scans`: `categories text[] NOT NULL DEFAULT '{}'`, `mode text NOT NULL DEFAULT 'fresh' CHECK (mode IN ('fresh', 'continue'))`, `continued_from uuid REFERENCES security_scans (id) ON DELETE SET NULL`, `continue_note text NOT NULL DEFAULT ''`. Index `security_scans_queued_idx (queued_at DESC, id DESC)` for plan 2's list.
  - `security_findings`: `category text NOT NULL DEFAULT 'other'`. Index `security_findings_last_scan_idx (last_scan_id) WHERE state = 'open'`.
  - `CREATE FUNCTION security_category(rule text) RETURNS text LANGUAGE sql IMMUTABLE`: the Go map in SQL. `r = translate(btrim(rule, E' \t\n\r\x0B\f'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`; a `CASE` over the 8 whole rules, then over `split_part(r, '#', 1)` for the 10 files, `ELSE 'other'`.
  - `UPDATE security_findings SET category = security_category(rule_id);`
- [ ] **Step 2: Write the failing tests** (`t.Parallel()`, one store each):
  - `TestSecurityCategorySQLMatchesGo`: for every rule of Task 1's `TestOf` table plus each spec rule, `SELECT security_category($1)` equals `category.Of(rule)`.
  - `TestScanScopeMigration` (serial, `newStoreAt(t, 56)`): with raw SQL that names only 0056 columns, insert a carrier run (as `TestSecurityScanMigrationPreviousRelease` inserts one of kind `scan`), a `security_scans` row and a `security_findings` row with rule `ATTACK-CLASSES.md#Injection`; `applyUpTo(t, s, 57)`; the scan reads `categories {}`, mode `fresh`, no `continued_from`, note `""`; the finding's category is `injection`; a previous-release finding insert after 57 reads `other`.
  - `TestSecurityScanScopeColumns`: queue with `[injection obvious]`, mode continue and a base ID; read back the same, with `ContinuedFromNumber` of the base; `StartSecurityJob` with a note stores it.
  - `TestSecurityContinueBase`: none gives nil; a partial newest is the base; a failed scan after it leaves the partial as the base; a complete scan after that is the base; a scan whose state was pruned is skipped.
  - `TestSecurityFindingCategory`: a finding stored with rule `CLIENT-SIDE.md#XSS` has `client-side`; reported again with `ATTACK-CLASSES.md#Injection` it has `injection`; `SecurityFindings` with `Category "injection"` lists it, with `Category "other"` does not.
- [ ] **Step 3: Run them and see them fail** (CI runs it): `go test ./internal/store -run '^(TestSecurityCategorySQLMatchesGo|TestScanScopeMigration|TestSecurityScanScopeColumns|TestSecurityContinueBase|TestSecurityFindingCategory)$'`
- [ ] **Step 4: Implement.** `securityColumns` gets the 4 columns and `(SELECT c.number FROM security_scans c WHERE c.id = security_scans.continued_from)`. `upsertFindings` passes `category.Of(f.RuleID)`; the upsert sets `category = EXCLUDED.category`.
- [ ] **Step 5: Run them and see them pass** (CI runs it); `go vet ./internal/store`.
- [ ] **Step 6: Commit** `feat(store): scan categories, modes and finding categories`

---

### Task 4: The fixed rule and the skill baseline

**Files:**
- Modify: `internal/store/security_findings.go` (`FinishSecurityScan`, a scoped fix SQL, `SecurityResult.ContinueNote`)
- Test: `internal/store/security_scope_test.go`

**Interfaces:**
- Consumes: Task 3 columns.
- Produces: `SecurityResult.ContinueNote string`: `""` keeps the scan's note, any other value replaces it. `FinishSecurityScan` reads the scan's `categories` with its row.

Rules, in `FinishSecurityScan` order:
- Skill baseline: the last complete scan with a skill **and `cardinality(categories) = 0`**, other than this one. A scoped scan whose skill differs is `skill_updated` too and fixes nothing.
- Fix: full scan, `fixFindingsSQL` as today. Scoped scan, the same SQL plus `AND category = ANY($5::text[])`.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityFixedRuleScoped`: subtests on one repository each. "full fixes other": A (injection) and B (other) open; a complete full scan without both fixes both. "scoped fixes in scope": A (injection), C (client-side); a complete scan scoped `[injection]` without both fixes A only. "scoped never fixes other": B stays open after a complete scoped scan. "out of scope found": a scan scoped `[injection]` reports D (client-side): D is open; a later complete scan scoped `[injection]` without D leaves it open. "partial scoped": fixes nothing. "complete continue": a complete Continue scan scoped `[injection]` that lists A keeps A open.
  - `TestSecuritySkillBaselineFull`: full complete with skill commit `aaa` and A; scoped `[injection]` complete with `bbb` and no A: `SkillUpdated`, A open; full complete `bbb` and no A: `SkillUpdated` (the baseline is still `aaa`), A open; full complete `bbb` and no A: A fixed.
  - `TestSecurityFinishContinueNote`: a note set at launch stays when the result's is `""`; a result note replaces it.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `go test ./internal/store -run '^(TestSecurityFixedRuleScoped|TestSecuritySkillBaselineFull|TestSecurityFinishContinueNote|TestSecurityFindingStates|TestSecuritySkillUpdatedFixesNothing)$'`
- [ ] **Step 3: Implement**, and update the `FinishSecurityScan` comment's steps 3 and 4.
- [ ] **Step 4: Run them and see them pass** (CI runs it).
- [ ] **Step 5: Commit** `feat(store): a scoped scan fixes only its own categories`

---

### Task 5: Envelope fields, the start check and the Continue prior

**Files:**
- Modify: `internal/security/envelope.go`, `internal/security/start.go`, `internal/security/review.go`
- Test: `internal/security/envelope_test.go`, `internal/security/start_test.go`, `internal/security/prior_test.go`

**Interfaces:**
- Consumes: Task 1 `category.Normalize`; Task 3 mode constants.
- Produces:
  - `Envelope.Categories []string` (`json:"categories"`; nil when absent, empty when `[]`) and `Envelope.ContinueIgnored string` (`json:"continue_ignored"`), both with NUL removed.
  - `security.Start` gets `Categories []string; Mode, ContinueFrom string`.
  - `func CheckScope(categories []string, mode, continueFrom string) (keys []string, m string, err error)`: keys from `category.Normalize`; `""` mode is fresh. Errors: `mode must be fresh or continue`; `continueFrom must be the id of the scan to continue from` (continue with an ID that is not a UUID); `continueFrom is only for mode continue`.
  - `var ErrNoContinue = errors.New("there is no scan to continue from: start a Fresh scan")`, `var ErrContinueGone = errors.New("the scan to continue from is no longer the newest scan that keeps its state: open Start scan again")`.
  - Notes: `NoteChangedUnknown`, `NoteTooBig`, `NoteFindingsUnreadable`, `ContinueIgnoredPrefix = "continue ignored: "` (texts in Global Constraints and the rulings table).
  - `type ContinueInput struct { Base, LastComplete map[string]string; SkillCommit string; Changed []string; Dismissed []store.SecurityFinding }` (`LastComplete` nil: none; `Changed` nil: unknown).
  - `func BuildContinuePrior(in ContinueInput) (prior []byte, note string, err error)`.

`BuildContinuePrior`, in order:
1. Merge `findings.json`: decode `Base["findings.json"]` and `LastComplete["findings.json"]` as `[]json.RawMessage` (a missing file is `[]`). Keep every base record; add each last-complete record whose string `fingerprint` is not in the base, in its order. A last-complete record with no fingerprint is left out. Either file not a JSON array: return the Fresh prior and `NoteFindingsUnreadable`. Keep each record's bytes as they are.
2. The state is `Base` with the merged `findings.json` (absent when both were absent). The dismissed list is built as `BuildPrior` builds it (factor that part out).
3. With `continue: {skill_commit, changed_files}`: if not over `MaxPriorBytes`, return it, note `""` (or `NoteChangedUnknown` when `Changed` is nil).
4. Again with `changed_files: null`: if it fits, return it with `NoteChangedUnknown`.
5. Else the Fresh prior and `NoteTooBig`. The Fresh prior is `BuildPrior(LastComplete, Dismissed)`, or nil when both are empty, as the engine's Fresh path gives.

- [ ] **Step 1: Write the failing tests**
  - `TestParseEnvelopeScope`: no `categories` gives nil; `[]` gives an empty non-nil slice; `["obvious"]` reads; `continue_ignored` reads; a NUL in either is removed.
  - `TestCheckScope`: table for the 3 mode errors, a bad key (the `Normalize` text), and `([" obvious", "injection"], "continue", <uuid>)` giving `[injection obvious]`, `continue`.
  - `TestBuildContinuePrior`, subtests: "shape" (keys `state`, `dismissed`, `continue`; `continue.skill_commit`; `changed_files` `["a.go"]`); "same commit" (`[]string{}` encodes as `[]`); "unknown" (nil encodes as `null`, note `NoteChangedUnknown`); "merge" (base `[{fp:a}]`, last complete `[{fp:a},{fp:b}]` gives `[{fp:a},{fp:b}]`, base record bytes kept); "ledger kept" (`coverage-ledger.json` is in the state); "list too big" (a 900 KiB list gives `null` and `NoteChangedUnknown`); "too big" (a 700 KiB ledger and a 200 KiB `findings.json` give a prior with no `continue` key and `NoteTooBig`); "unreadable" (`findings.json` = `{}` gives no `continue` key and `NoteFindingsUnreadable`); every prior is at most `MaxPriorBytes`.
  - `TestBuildPrior` still passes and has no `continue` key.
- [ ] **Step 2: Run them and see them fail**: `go test ./internal/security -run '^(TestParseEnvelopeScope|TestCheckScope|TestBuildContinuePrior|TestBuildPrior)$'`
- [ ] **Step 3: Implement.** `priorFile` gets `Continue *priorContinue json:"continue,omitempty"`; `priorContinue{SkillCommit string json:"skill_commit"; ChangedFiles []string json:"changed_files"}` with no `omitempty` on the list.
- [ ] **Step 4: Run them and see them pass**; `go vet ./internal/security`.
- [ ] **Step 5: Commit** `feat(security): the Continue prior and the scope check`

---

### Task 6: Engine: start with a scope, launch with the Continue prior

**Files:**
- Modify: `internal/engine/security.go` (`RequestSecurityScan`, `ScopeOff`, `startSecurityScan`, `securityPrior`, a new `changedSince`)
- Test: `internal/engine/security_scope_test.go`

**Interfaces:**
- Consumes: Tasks 2, 3, 5.
- Produces:
  - `func (e *Engine) ScopeOff() string`: `""`, or `"Categories and Continue are off: " + reason` from `config.SecurityScopeImage(e.SecurityImage)`. Plan 2 adds it to the dashboard's `SecurityScans` interface.
  - `RequestSecurityScan` first reads `s.Categories`, `s.Mode`, `s.ContinueFrom` through `security.CheckScope` (an error is a `*security.RefusedError`; the dashboard checks the same first and answers 400). After `ErrBusy` and before the quota, in this order: a scope (any category or Continue) with `ScopeOff() != ""` is a `*security.RefusedError` with that text; Continue with no `ContinueBase` is `ErrNoContinue`; a base whose ID is not `s.ContinueFrom` is `ErrContinueGone`. The request queues `Categories`, `Mode` and `ContinuedFrom`.
  - `func (e *Engine) securityPrior(ctx context.Context, sc store.SecurityScan) (prior []byte, note string, err error)`: Fresh as today, note `""`. Continue: the base scan and its `SecurityScanState` (none: the scan fails with `msgSecurityContinueLost = "the scan to continue from no longer keeps its state; start the scan again"`), `LastCompleteSecurityState`, the dismissed findings, `changedSince`, then `security.BuildContinuePrior` with the base's `SkillCommit`.
  - `func (e *Engine) changedSince(ctx context.Context, sc store.SecurityScan, from string) []string`: `[]string{}` when `from == sc.Commit` (no platform call); nil when the platform is not a `forge.Inline` or `ChangedSince(ctx, sc.ProjectID, from, sc.Commit)` has any error (log it, redacted).
  - `startSecurityScan`: a scan with a scope whose image fails the gate fails with `ScopeOff()`; the note goes in `SecurityJobStart.ContinueNote`; `kube.SecurityJobParams.Categories = sc.Categories`.

- [ ] **Step 1: Write the failing tests** (a `scopeOn(env)` helper sets `env.Engine.SecurityImage = "example.com/pergent-security:v0.15.0"`; `serveChangedSince` from `dispatch_test.go` serves the compare):
  - `TestSecurityStartScope`: subtests "categories stored in contract order"; "continue stored with its base"; "old image refuses categories" and "old image refuses continue" (the `ScopeOff` text, nothing queued); "no base" (`ErrNoContinue`); "not the base" (`ErrContinueGone`); "bad key" (`RefusedError`).
  - `TestSecurityLaunchScopeGate`: a scoped scan queued, then the image set to `v0.14.0`: the launch fails it with the `ScopeOff` text and makes no Job.
  - `TestSecurityLaunchCategoriesEnv`: the Job has `PERGENT_SCAN_CATEGORIES=injection,obvious`.
  - `TestSecurityContinuePrior`: read the prior from the Job's Secret. Subtests: "fresh" (no `continue` key); "same commit" (`changed_files` `[]`, no merge_base request); "changed" (`["b.go","d.go"]`); "merge base fails" (500), "partial" (the compare answers with overflow), "not ancestor" (merge base is another SHA): each `null` and the scan's note `the changed files are unknown: nothing was skipped`; "merged findings" (the base's and the last complete scan's records).
- [ ] **Step 2: Run them and see them fail** (CI runs it): `go test ./internal/engine -run '^(TestSecurityStartScope|TestSecurityLaunchScopeGate|TestSecurityLaunchCategoriesEnv|TestSecurityContinuePrior|TestSecurityStartRefusals|TestSecurityLaunchJob)$'`
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them and see them pass** (CI runs it); `go vet ./internal/engine`.
- [ ] **Step 5: Commit** `feat(engine): start a scoped or Continue scan`

---

### Task 7: Engine: check the envelope's categories

**Files:**
- Modify: `internal/engine/security.go` (`securityResultOf`)
- Test: `internal/engine/security_result_test.go`

**Interfaces:**
- Consumes: Task 5 envelope fields; Task 4 `SecurityResult.ContinueNote`.
- Produces: `const msgSecurityIgnoredCategories = "the scan image ignored the categories"`, `msgSecurityUnaskedCategories = "the scan image ran a scoped scan, but this scan is a full one"`.

Rules, right after the envelope is read and its usage taken:
- The scan has categories and the envelope's, as a set, differ (nil included): failed, `msgSecurityIgnoredCategories`.
- The scan is full and the envelope has any category: failed, `msgSecurityUnaskedCategories`.
- A failed check keeps the usage and drops findings, state and SARIF.
- `continue_ignored` not empty: `ContinueNote = "continue ignored: " + securityReason(value, secrets)`.

- [ ] **Step 1: Write the failing test** `TestSecurityResultCategories` (pure, on `securityResultOf`): subtests "same set, other order" (stored, complete); "differ" and "absent" (failed, `msgSecurityIgnoredCategories`, usage rows kept, no findings); "full scan, empty list" (stored); "full scan, scoped envelope" (failed, `msgSecurityUnaskedCategories`); "continue ignored" (note `continue ignored: the skill changed`).
- [ ] **Step 2: Run it and see it fail**: `go test ./internal/engine -run '^(TestSecurityResultCategories|TestSecurityResultOf)$'`
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them and see them pass**; `go vet ./internal/engine`.
- [ ] **Step 5: Commit** `feat(engine): fail a scan whose image ignored its categories`

---

### Task 8: The `scope` label

**Files:**
- Modify: `internal/store/usage.go:1105` (`SecurityScanTotal.Scope`), `:1414` (the query)
- Modify: `cmd/pergent-sh/metrics.go:270`, `internal/metrics/metrics.go:60` (help text)
- Test: `internal/store/usage_security_test.go`, `cmd/pergent-sh/metrics_test.go`, `internal/metrics/metrics_test.go`

**Interfaces:**
- Produces: `SecurityScanTotal.Scope` is `full` or `scoped` (`cardinality(categories) = 0` is full). Label `scope` = `oneOf(u.Scope, "full", "scoped")`. Help: `Security scans that ended, by status (complete, partial or failed) and scope (full or scoped).`

- [ ] **Step 1: Write the failing tests**: `TestSnapshotSecurity` expects `scope="full"` and `scope="scoped"` series; `TestSecurityMetricsDeclared` expects the new help; the store totals test counts a scoped and a full scan apart.
- [ ] **Step 2: Run them and see them fail**: `go test ./cmd/pergent-sh -run '^TestSnapshotSecurity$'`, `go test ./internal/metrics -run '^TestSecurityMetricsDeclared$'`, and the store test (CI runs it).
- [ ] **Step 3: Implement**, and update `docs/concepts/metrics.md`.
- [ ] **Step 4: Run them and see them pass.**
- [ ] **Step 5: Commit** `feat(metrics): the scope label on security scans`

---

### Task 9: Service docs

**Files:**
- Modify: `docs/concepts/security-scan.md` (Findings, Retention, "Why a scan ends partial or failed"), `docs/upgrading.md` (`## Unreleased`)

- [ ] **Step 1: Write.**
  - `security-scan.md`: a **Categories** section (the 18 keys and labels as a table, Other, the matching rule); a **Fresh and Continue** section (what each prior holds, the merge, `changed_files`, the size order, the skill change, the 4 notes); the fixed rule table from the spec and the full-scan skill baseline in **Findings**; the 2 category reasons in the partial-or-failed list.
  - `upgrading.md` `## Unreleased`: default images pergent v0.15.0; migration 0057 only adds (columns, a function, a backfill of `category` from `rule_id`); with an older scan image, categories and Continue are off; the `scope` label; rolling back: the previous release ignores the new columns and starts only full scans, but its skill-update check compares with the last complete scan, scoped or not, so after a skill update its first full scan may fix findings in categories the new skill never scanned.
- [ ] **Step 2: Check**: every new text is easy English with no em dash, and no internal name: `grep -n "$(printf '\342\200\224')" docs/concepts/security-scan.md docs/upgrading.md` prints nothing new.
- [ ] **Step 3: Commit** `docs: scan categories and Continue`
