# Security scan models Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Scan model lists at the admin, team and repository level, with the same 2 cards (Review models, Security scan models) on all 3 pages.

**Architecture:** `security_scan_chains` gets the `global` and `team` scopes. `chain.ScanList` walks repository, then owner team, then admin and `LoadScan` falls back to the review chain when no level has a list. The dashboard adds admin and team routes beside the existing repository route, and the web shows one shared scan card on each page.

**Tech Stack:** Go (pgx, PostgreSQL migrations), React 18 + TanStack Query, Vitest.

**Spec:** `docs/superpowers/specs/2026-12-02-security-scan-models-design.md`

## Global Constraints

- Card names, exactly: **Review models**, **Security scan models**, **Model list**. The word "chain" does not appear in any visible text on these cards (titles, summaries, badges, help). API paths and Go names keep "chain".
- Card help line, every model card: `Tried in order. If one fails or hits its limit, the next one is used.` The scan card adds: ` A scan uses only the first usable one.`
- Badges: `overridden here` (repository's own), `team <name>`, `default` (the admin's), `same as review models`.
- Folded summary: the entry names in order joined by ` → `; `No models` when empty.
- Order a scan uses: repository scan list, then owner team scan list, then admin scan list, then the review chain in effect (today's `chain.Load`). A list saved with no entries counts as none.
- A level whose list has entries wins even when no entry can run; the scan fails and never tries the next level.
- Failure messages, exactly:
  - `No usable model in the security scan models of this repository. Check their keys and limits.`
  - `No usable model in the security scan models of team <name>. Check their keys and limits.`
  - `No usable model in the security scan models of the admin settings. Check their keys and limits.`
  - `No usable model in the review models. Check their keys and limits.`
- Routes: `GET`, `PUT /api/admin/security/chain` (adminRoute); `GET`, `PUT /api/teams/{id}/security/chain`. A `PUT` with `{"entries": []}` clears the list at those 2 levels.
- Audit `chain_changed` details: `security scan global: <names>`, `security scan team <name>: <names>`, `inherit` in place of the names on a clear. The repository's stays `security scan: ...`.
- `ChainView.source` for a scan list: `repository`, `team`, `global`, or `chain` (the review models).
- Who may: admin list, admins only, any global model (Helm config models too, none fixed); team list, that team's maintainers and admins, `teamChoices`; repository list, unchanged.
- Repo rules: no release; DB tests and web tests run on CI only (no Postgres, no `npm ci` locally); `go test` locally only with an exact `-run`; commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; docs in easy English and pass `python3 ~/Documents/personal/github/workflow/skills/prose-slop-check/check.py <file>`.

## Review Focus

1. A team is deleted while it has a scan list: the row goes with it (`ON DELETE CASCADE`) and its repositories fall to the admin list. Pinned in Task 1 (`TestScanChainScopes`).
2. A repository with no owner team: the team step is skipped, not an error. Pinned in Task 1 (`TestLoadScanLevels`, "no owner team").
3. An admin clears the admin list after saving one: the card shows `source` `chain` again. Pinned in Task 3 (`TestAdminScanChainAPI`).
4. A team list run at scan time: `in.Scope` is `team`, so `chain.Resolve` applies the team rules (a global model teams may not use is skipped). Pinned in Task 1 by asserting `Scope`.
5. A team member who is not a maintainer opens the team scan card: `readOnly` true, `choices` empty, `PUT` 403. Pinned in Task 3 (`TestTeamScanChainAPI`).

---

### Task 1: Store scopes and the scan list order

**Files:**
- Create: `internal/store/migrations/0059_security_scan_models.sql`
- Modify: `internal/chain/load.go` (`LoadScan`), `internal/chain/chain.go` (`Input`)
- Test: `internal/store/security_test.go`, `internal/chain/load_test.go`

**Interfaces:**
- Produces:
  - `chain.ScanLevelRepo = "repo"`, `chain.ScanLevelTeam = "team"`, `chain.ScanLevelGlobal = "global"`, `chain.ScanLevelReview = "review"`.
  - `func ScanList(ctx context.Context, st *store.Store, owner int64, instance, project string) (c store.Chain, level string, err error)`: the first scan list with entries, repository (only when `instance` is set), then team `owner` (only when `owner != 0`), then global. `level` is `ScanLevelReview` and `c` is zero when none has entries.
  - `Input.ScanLevel string`, set by `LoadScan` only.
  - `LoadScan` sets `Scope`/`Refs`/`SavedByAdmin` from `ScanList`: scope `repo` keeps the row's `SavedByAdmin`, `team` the row's, `global` sets `SavedByAdmin = true`. With `ScanLevelReview` the input is `Load`'s, unchanged.

- [ ] **Step 1: Write the failing tests**

`TestScanChainScopes` (store): save a `ScopeGlobal` and a `ScopeTeam` row of `store.ChainScan`, read them back with `ChainOf`, equal entries; delete the team (the store's team delete), the team row is gone; a `ScopeGlobal` row with a team ID or an instance is rejected by the database.

`TestLoadScanLevels` (chain), one case each, asserting `in.ScanLevel`, `in.Scope`, `in.Refs`, `in.SavedByAdmin`:

```go
{"review models", none saved,                         ScanLevelReview, store.ScopeTeam,   {e.a}, false}, // today's team review chain
{"admin list",    global scan {e.b},                  ScanLevelGlobal, store.ScopeGlobal, {e.b}, true},
{"team list",     + team scan {e.c},                  ScanLevelTeam,   store.ScopeTeam,   {e.c}, false},
{"empty team",    team scan saved empty,              ScanLevelGlobal, store.ScopeGlobal, {e.b}, true},
{"repo list",     + repo scan {e.a} saved by admin,   ScanLevelRepo,   store.ScopeRepo,   {e.a}, true},
{"no owner team", repository with no team, global {e.b}, ScanLevelGlobal, store.ScopeGlobal, {e.b}, true},
```

Update `TestLoadScan`'s 3 cases to also assert `ScanLevel` (`review`, `repo`, `review`).

- [ ] **Step 2: Check it compiles and fails to build**

Run: `go vet ./internal/chain/ ./internal/store/`
Expected: undefined `ScanList` / `ScanLevel`. The DB tests run on CI only.

- [ ] **Step 3: Migration**

`0059_security_scan_models.sql`: replace the 2 unnamed checks on `security_scan_chains` (Postgres names them `security_scan_chains_scope_check` and `security_scan_chains_check`) with `scope IN ('global', 'team', 'repo')` and one row check: `global` has no team, instance or project; `team` has a team and no instance or project; `repo` as today. A leading comment says the previous release reads only `scope = 'repo'` rows, so it still runs on the migrated database.

- [ ] **Step 4: Implement `ScanList`, the `ScanLevel` constants and the `LoadScan` change in `internal/chain/load.go`**

- [ ] **Step 5: Verify**

Run: `go build ./... && go vet ./internal/chain/ ./internal/store/ && gofmt -l internal`
Expected: no output.

- [ ] **Step 6: Commit** `feat(store): scan model lists for admins and teams`

---

### Task 2: The failure message names the list

**Files:**
- Modify: `internal/security/start.go`, `internal/engine/security.go` (`securityEntry`, `msgSecurityNoModel`)
- Test: `internal/security/start_test.go`, `internal/engine/security_test.go`

**Interfaces:**
- Consumes: `chain.Input.ScanLevel` and the level constants (Task 1).
- Produces: `func security.NoModelMessage(level, team string) string`, returning the 4 strings in Global Constraints (`team` is used for `ScanLevelTeam` only). The `level` values are the strings of Task 1's constants; take them as plain strings so `security` does not import `chain`.

- [ ] **Step 1: Write the failing tests**

`TestNoModelMessage` (pure, table): `("repo","")`, `("team","payments")`, `("global","")`, `("review","")` give the 4 exact strings, in that order.

`TestSecurityNoModelNamesList` (engine, DB): a team scan list whose only entry has no key; the claimed scan fails with `No usable model in the security scan models of team <the test team's name>. Check their keys and limits.`

- [ ] **Step 2: Run the pure test, expect FAIL**

Run: `go test ./internal/security/ -run '^TestNoModelMessage$'`
Expected: FAIL, `NoModelMessage` undefined.

- [ ] **Step 3: Implement**

`NoModelMessage` in `start.go`. `securityEntry` returns `security.NoModelMessage(in.ScanLevel, <owner team's name>)` in place of `msgSecurityNoModel`, reading the team name with `e.Store.Team` only for `team`. Remove `msgSecurityNoModel`.

- [ ] **Step 4: Run it, expect PASS**

Run: `go test ./internal/security/ -run '^TestNoModelMessage$' && go vet ./internal/engine/`

- [ ] **Step 5: Commit** `feat: name the scan model list when no model can run`

---

### Task 3: Dashboard routes and views

**Files:**
- Modify: `internal/dashboard/api_security.go` (`scanShown`), `api_chains.go` (`usedIn`, `chainLabel`), `api_operator.go`, `api_team_models.go`, `openapi.yaml`, `docs/reference/http-routes.md`
- Create: `internal/dashboard/api_scan_models.go`
- Test: `internal/dashboard/api_scan_models_test.go`, `api_security_test.go`, `openapi_test.go` (route list)

**Interfaces:**
- Consumes: `chain.ScanList`, the level constants (Task 1).
- Produces (all answer `ChainView`):
  - `func (d *Dashboard) globalScanShown(ctx) (shownChain, error)`: its own list gives `source` `global`; else `globalShown` with `source` `chain`.
  - `func (d *Dashboard) teamScanShown(ctx, t store.Team) (shownChain, error)`: its own list gives `team`; else the admin list gives `global`; else `teamShown` with `source` `chain`.
  - `scanShown` (repository) now: its own list gives `repository`; the owner team's gives `team` (name in `team`); the admin's gives `global`; else today's `chain`.
  - Handlers `getAdminScanChain`, `putAdminScanChain`, `getTeamScanChain`, `putTeamScanChain` on the routes in Global Constraints. Admin choices: every `d.registry.GlobalModels()`, none fixed. Team: `teamFor(RoleViewer)` to read, `teamFor(RoleMaintainer)` to write, choices `teamChoices`.
  - `usedIn` also lists `store.ChainScan` lists, labelled `security scan (global)`, `security scan (team <name>)`, `security scan (<instance>/<project>)`.

- [ ] **Step 1: Write the failing tests**

`TestAdminScanChainAPI`: non-admin `GET` 404; admin `GET` with none saved gives `source` `chain` and the global review entries; `PUT` a Helm config model then a dashboard one gives 200, `source` `global`, that order; audit `security scan global: <a>, <b>`; `PUT {"entries": []}` gives `source` `chain`, audit `security scan global: inherit`.

`TestTeamScanChainAPI`: a viewer member's `GET` gives `readOnly` true, `choices` empty; viewer `PUT` 403; a non-member 404; a maintainer `PUT` a global model teams may not use gets 400; `PUT` of its own model gives `source` `team`; with none, `source` `global` when the admin list exists.

`TestSecurityChainSources` (repository `GET .../security/chain`): `chain`, then `global`, then `team` (with `team` name), then `repository`, as each list is saved.

`TestUsedInScanLists`: a model in the admin scan list shows `security scan (global)` in `usedIn`.

- [ ] **Step 2: Check it fails to build**

Run: `go vet ./internal/dashboard/`
Expected: undefined handlers.

- [ ] **Step 3: Implement** the views, the 4 handlers, the routes, the audit details and `usedIn`. Document both route pairs in `openapi.yaml` and `docs/reference/http-routes.md`.

- [ ] **Step 4: Verify**

Run: `go build ./... && go vet ./internal/dashboard/ && gofmt -l internal && go test ./internal/dashboard/ -run '^(TestOpenAPIRoutesMatchCode|TestOpenAPIWildcardSubroutesAreDocumented|TestOpenAPISchemasMatchGoTypes|TestOpenAPIEveryViewTypeHasASchema|TestOpenAPIEnumsMatchCode|TestOpenAPIDocumentIsValid)$'`
Expected: ok.

- [ ] **Step 5: Commit** `feat(dashboard): scan model lists for admins and teams`

---

### Task 4: Web renames and folded summaries

**Files:**
- Modify: `web/src/pages/AdminSettings.tsx` (`Models`, `GlobalChain`, `chainSummary`), `web/src/pages/TeamModels.tsx` (`Models` card, `TeamChain`), `web/src/ReviewersCard.tsx`
- Create: `web/src/modelSummary.ts` (+ `modelSummary.test.ts`)
- Test: `AdminSettings.test.tsx`, `TeamModels.test.tsx`, `RepoModelChain.test.tsx`

**Interfaces:**
- Produces: `export function modelNames(c: ChainView | undefined): string` (names joined by ` → `, `No models` when empty, `""` while loading) and `export function sourceBadge(c: ChainView): string` (the 4 badges of Global Constraints, `repository` is `overridden here`, `team` is `team <c.team>`, `global` is `default`, `chain` is `same as review models`).

- [ ] **Step 1: Write the failing tests**

`modelSummary.test.ts`: `modelNames` of 2 entries `a`, `b` is `a → b`; of none is `No models`; each `source` maps to its badge.
Page tests: the admin page shows cards titled **Model list** and **Review models** and no text matching `/chain/i` in them; the team Models tab shows **Model list** and **Review models**; the repository card is titled **Review models** and its summary is `<names> · multi review off` (1 reviewer) or `<names> · <n> reviewers and a judge`.

- [ ] **Step 2: Implement** the helpers and the renames. Each card's help line is the Global Constraints line; the Reviewers card keeps its multi review text below it.

- [ ] **Step 3: Verify**

Run: `git diff --stat` shows only these web files. Web tests run on CI.

- [ ] **Step 4: Commit** `feat(web): Review models and Model list card names`

---

### Task 5: Security scan models cards, and docs

**Files:**
- Create: `web/src/ScanModelsCard.tsx` (+ `ScanModelsCard.test.tsx`)
- Modify: `web/src/api.ts` (`paths.apiAdminSecurityChain()`, `paths.apiTeamSecurityChain(id)`), `AdminSettings.tsx`, `TeamModels.tsx`, `web/src/pages/RepositorySettings.tsx`, `web/src/pages/SecurityScanSettings.tsx` (remove `ScanChain`; summary becomes the limits and findings only), `docs/concepts/security-scan.md`, `docs/concepts/dashboard.md`, `docs/upgrading.md`

**Interfaces:**
- Consumes: the routes and `source` values (Task 3), `modelNames` and `sourceBadge` (Task 4), `ChainEditor`.
- Produces: `export default function ScanModelsCard({ path, resetPath, queryKey, invalidate }: { path: string; resetPath?: string; queryKey: unknown[]; invalidate: unknown[][] })`. With `resetPath` it clears by `POST resetPath` (repository); without, by `PUT path {"entries": []}`. Title **Security scan models**, summary `modelNames`, badge `sourceBadge`, help line with the scan sentence.

- [ ] **Step 1: Write the failing tests**

`ScanModelsCard.test.tsx`: shows the title, `a → b`, and the badge for each `source`; Save sends `PUT path` with the entries; clear sends `PUT path {"entries": []}` without `resetPath` and `POST resetPath` with it; `readOnly` shows no Edit.
Page tests: the admin page has **Security scan models** right after **Review models**; the team Models tab too; the repository Settings tab has it right after **Review models**, and the **Security scan** card has no scan model row and its summary does not mention a model.

- [ ] **Step 2: Implement** the card, the paths and the 3 placements. Saving a scan list invalidates the 3 scan query keys, so every page shows the new badge.

- [ ] **Step 3: Docs**

`security-scan.md`: the 4-step order, who may edit each list, the failure messages, and the settings table row "Scan models" moves to its own section. `dashboard.md`: the card names. `upgrading.md` `## Unreleased`: migration 0059; scans keep their models until someone saves scan models; the cards are renamed (Global chain, Reviewers and Team chain become Review models; Models becomes Model list); rolling back is safe and scans go back to today's models. Run the prose check on each file; it must exit 0.

- [ ] **Step 4: Commit** `feat(web): Security scan models cards on every page`
