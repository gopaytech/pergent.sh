# Scan categories and Continue (pergent.sh dashboard): implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The API and web parts of scan categories and Continue: the Start scan box controls, the scan page lines, the findings category filter, a Security scans page across repositories, its sidebar entry and an Overview card.

**Architecture:** The repository's security routes take a Start body and show the new scan fields. A new read route, `GET /api/security-scans`, lists scans from `security_scans` with the Reviews list's visibility, project and team narrowing (factored into one helper). The web app keeps the 18 labels in one TypeScript file that a Go test pins to the Go map.

**Tech Stack:** Go (`internal/dashboard`, `internal/store`), `openapi.yaml`, React 18 + TanStack Query + Vitest, shadcn/ui on Tailwind.

**Spec:** docs/superpowers/specs/2026-11-30-scan-scope-continue-design.md

**Plan set:** plan 2 of 2. It needs Tasks 1 to 7 of plan 1, `docs/superpowers/plans/2026-11-30-scan-scope-continue-service.md`. Plan 1's Global Constraints apply here too.

## Global Constraints

- The page is **Security scans** at `/security-scans`, in the sidebar right after **Reviews**, for every signed-in person.
- Its rows: the scans of every repository the person can see, by the Reviews list's rule. Newest first, paged.
- Filters: state, repository, period and team, as on the Reviews list. No category filter.
- A row opens `?tab=security&scan=<id>` on its repository's page.
- Overview: a **Recent security scans** card right under **Recent reviews**, with the last 5 scans and **See all**. The number cards stay review-only.
- Copy, verbatim: `Full` for a scan with no categories; `Categories: …`; `Continued from scan #N`; the notes of plan 1, shown as plain text.
- The Start box: one checkbox per category, none ticked by default (none is a full scan). Mode **Continue** or **Fresh**; Continue is the default only when the newest ended scan is partial and is the scan to continue from. With no scan to continue from, only Fresh. With an old image, no categories and no Continue, and one line with the engine's `ScopeOff` text.
- Audit `security_scan_started` detail: `scan=<n> model=<entry> mode=<fresh|continue> categories=<keys joined by ",", or full>`.
- No new web dependency. eslint is the gate; format by hand.
- Tests: Go by exact name. Dashboard and store tests need Postgres: **CI runs it**. Web tests need `node_modules`: **CI runs it**; do not run `npm install`. The `TestOpenAPI*` tests and Task 3's Go test need neither: run them.

## Review Focus

1. **A person who can see repository A but not B.** No scan of B shows on the page, in **Load more** or on the Overview card. (Task 2 `TestSecurityScansAcross`, `TestOverviewRecentScans`.)
2. **A newer scan ended while the box was open.** Start answers 409 with `ErrContinueGone`'s text, and the box keeps the error readable. (Task 1 `TestSecurityStartScopeAPI`; Task 4 test "a refusal stays readable in the box".)
3. **A `?team=` or `?project=` that the list does not hold.** It counts as all, as on Reviews, and a team change drops a repository the team does not own. (Task 6 test "the filters live in the address".)
4. **`category=other` and `category=bogus` on the findings list.** Other lists the findings with no known category; bogus is 400. (Task 1 `TestSecurityFindingsCategory`.)
5. **A body with no JSON at all on Start**, as an API client may send. It is a full Fresh scan, not a 400. (Task 1 `TestSecurityStartScopeAPI` subtest "empty body".)

---

### Task 1: The repository's security API: Start body, views, findings filter

**Files:**
- Modify: `internal/dashboard/dashboard.go:123-127` (`SecurityScans` gets `ScopeOff() string`), `internal/dashboard/api_security.go` (`securityStart`, `securityTab`, `securityScanView`, `securityFindingRow`, `securityFindings`), `internal/dashboard/view.go:2194-2320`
- Modify: `openapi.yaml`, `internal/dashboard/openapi_test.go` (`TestOpenAPIEnumsMatchCode` cases)
- Test: `internal/dashboard/api_security_test.go` (the fake gets `ScopeOff` and keeps each `security.Start`)

**Interfaces:**
- Consumes: plan 1 `security.CheckScope`, `ErrNoContinue`, `ErrContinueGone`, `Engine.ScopeOff`, `store.ContinueBase`, the new `SecurityScan` and `SecurityFinding` fields, `category.Keys`, `category.Other`.
- Produces:
  - `type SecurityStartRequest struct { Categories []string; Mode, ContinueFrom string }` (JSON `categories`, `mode`, `continueFrom`). Read with `decodeStrict`; an empty body (`io.EOF`) is `{}`. A decode error is 400 `the body must be {"categories": [...], "mode": "fresh" or "continue", "continueFrom": "<scan id>"}`. A `CheckScope` error is 400 with its text. `ErrNoContinue`, `ErrContinueGone` and a `*security.RefusedError` are 409.
  - `type SecurityScanRefView struct { ID string; Number int64 }` (JSON `id`, `number`).
  - `SecurityScanView` gets `Categories []string` (never null), `Mode string`, `ContinuedFrom *SecurityScanRefView`, `ContinueNote string` (JSON `categories`, `mode`, `continuedFrom`, `continueNote`).
  - `SecurityStartView` gets `ScopeOff string`, `ContinueFrom *SecurityScanRefView` (the `ContinueBase`; null when none or when `ScopeOff` is set) and `DefaultMode string` (`continue` only when `ContinueFrom` is the newest ended scan and it is partial). JSON `scopeOff`, `continueFrom`, `defaultMode`.
  - `SecurityFindingRowView` gets `Category string` (JSON `category`). `GET .../security/findings` takes `category`: a key or `other`, else 400 `category must be a category key or other`.

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityStartScopeAPI`: subtests "empty body" (a full Fresh start; audit `scan=1 model=<m> mode=fresh categories=full`); "categories and continue" (the fake gets `[injection obvious]`, `continue` and the ID; audit `... mode=continue categories=injection,obvious`); "bad key", "other", "twice", "bad mode", "continue with no id", "fresh with an id", "unknown field" (400, nothing started); "no base", "gone", "old image" (409 with the text, no audit entry).
  - `TestSecurityTabScope`: no scan: `continueFrom` null, `defaultMode` fresh; newest partial: it, continue; newest complete: it, fresh; a failed scan after a partial: the partial, fresh; `ScopeOff` set: `scopeOff` is the text and `continueFrom` null. A scan view of a full scan has `categories: []`, `mode: "fresh"`, `continuedFrom: null`; a Continue one has `continuedFrom {id, number}` and its note.
  - `TestSecurityFindingsCategory`: `category=client-side` lists only that one; `category=other` lists the finding with rule `security-audit`; `category=bogus` is 400; each row has its `category`.
  - `TestOpenAPIEnumsMatchCode` cases: `SecurityScanView.mode` and `SecurityStartView.defaultMode` = the 2 mode constants; `SecurityFindingRowView.category` = `category.Keys` plus `other`.
- [ ] **Step 2: Run them and see them fail**: `go test ./internal/dashboard -run '^(TestSecurityStartScopeAPI|TestSecurityTabScope|TestSecurityFindingsCategory|TestSecurityStartAnswers)$'` (CI runs it) and `go test ./internal/dashboard -run '^(TestOpenAPIEnumsMatchCode|TestOpenAPISchemasMatchGoTypes|TestOpenAPIEveryViewTypeHasASchema|TestOpenAPIDocumentIsValid)$'`.
- [ ] **Step 3: Implement**, and in `openapi.yaml` add the request body of `POST .../security/scans`, the new fields, `SecurityScanRefView`, the `category` parameter, and the 400 and 409 answers.
- [ ] **Step 4: Run them and see them pass**; `go vet ./internal/dashboard ./cmd/pergent-sh`.
- [ ] **Step 5: Commit** `feat(dashboard): scan categories and Continue in the security API`

---

### Task 2: The list across repositories and the Overview card data

**Files:**
- Modify: `internal/store/dashboard_read.go:81-108` (`visibleCond` calls a new `visibleCondOn`), `internal/store/security.go` (the list)
- Modify: `internal/dashboard/api_read.go` (route, `reviews` uses the new helper, `overview`), `internal/dashboard/api_security.go` (the handler), `internal/dashboard/view.go` (views, `OverviewView`)
- Modify: `openapi.yaml`
- Test: `internal/store/security_scope_test.go`, `internal/dashboard/api_security_list_test.go`

**Interfaces:**
- Consumes: Task 1 `securityScanView`, `SecurityCountsView`; `encodeCursorAt`, `decodeCursor`, `parseDays`, `projectVisibility`, `narrowToTeam`, `d.scanUsage`.
- Produces:
  - `func visibleCondOn(v Visibility, n int, instanceCol, pathCol, idCol string) (string, []any)`; `visibleCond(v, n)` is `visibleCondOn(v, n, "r.instance", "r.project_path", "r.project_id")`.
  - `type SecurityScanFilter struct { Visible Visibility; State string; Since time.Time; After *ReviewCursor; Limit int }` (`After.At` is `queued_at`).
  - `type SecurityScanListRow struct { Scan SecurityScan; Open SecurityCounts }`: `Open` counts the open findings whose `last_scan_id` is the scan, by severity, and the open ones that need validation.
  - `func (s *Store) SecurityScanList(ctx context.Context, f SecurityScanFilter) ([]SecurityScanListRow, error)`: by `queued_at DESC, id DESC`; nil when `Visible` reads none.
  - `func (d *Dashboard) listVisibility(ctx context.Context, se Session, q url.Values) (v store.Visibility, bad string, err error)`: the `project`, `instance` and `team` narrowing now in `reviews` (`bad` is a 400 text: `msgTeamFilter`, `msgNoTeam`). `reviews` uses it, with no change in behaviour.
  - Route `GET /api/security-scans?state=&instance=&project=&days=&team=&cursor=` (session, any role). `days` 1 to 365, default 90 (the Reviews texts). A bad `state` is 400 `state must be queued, running, complete, partial or failed`. Pages of `reviewPageSize`.
  - `type SecurityScanListItem struct { Instance, Project string; Scan SecurityScanView; Open SecurityCountsView }` (JSON `instance`, `project`, `scan`, `open`); `type SecurityScanListView struct { Items []SecurityScanListItem; NextCursor string }` (JSON `items`, `nextCursor`).
  - `OverviewView.RecentScans []SecurityScanListItem` (JSON `recentScans`): the 5 newest visible scans, any age (`recentScans = 5`).

- [ ] **Step 1: Write the failing tests**
  - `TestSecurityScanList` (store): two repositories; a visibility of one lists only its scans; a project with the same path but another ID lists none; `State "partial"`; `Since` leaves an old scan out; `After` starts after the cursor; `Open` counts by severity only open findings whose last scan is the row.
  - `TestSecurityScansAcross` (dashboard): alice sees only her repository's scans, an admin both; `state`, `project`, `days` and `team` (`none`, a team, an unknown team 400, `abc` 400) narrow it; 51 ended scans give 50 and a `nextCursor` that returns the 51st; each item has `instance`, `project`, `scan.tokens` and `open`.
  - `TestOverviewRecentScans`: 6 visible scans give the newest 5; a scan of a repository alice cannot see is never listed; no scan gives `recentScans: []`.
  - The existing `TestReviewsList`, `TestReviewsListPages` and `TestReviewsTeamFilter` still pass after the `listVisibility` change.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `go test ./internal/store -run '^TestSecurityScanList$'` and `go test ./internal/dashboard -run '^(TestSecurityScansAcross|TestOverviewRecentScans|TestOverview|TestReviewsList|TestReviewsListPages|TestReviewsTeamFilter)$'`; plus the `TestOpenAPI*` tests of Task 1, locally.
- [ ] **Step 3: Implement**, and add the path and the 3 schemas to `openapi.yaml`, and `recentScans` to `OverviewView`.
- [ ] **Step 4: Run them and see them pass**; `go vet ./internal/store ./internal/dashboard`.
- [ ] **Step 5: Commit** `feat(dashboard): the security scans list across repositories`

---

### Task 3: Web types, paths and the category labels

**Files:**
- Create: `web/src/securityCategories.ts`
- Modify: `web/src/api.ts` (types near `SecurityScanView`, `api.ts:551-600`; `SecurityFilter`, `api.ts:695`; paths near `api.ts:1938`), `web/src/test/fixtures.ts`
- Test: `web/src/api.test.ts`, `internal/security/category/web_test.go`

**Interfaces:**
- Consumes: Tasks 1 and 2 views.
- Produces:
  - Types with the Go names and fields: `SecurityMode = "fresh" | "continue"`, `CategoryKey` (the 18 keys), `SecurityScanRefView`, the new fields of `SecurityScanView`, `SecurityStartView` and `SecurityFindingRowView`, `SecurityScanListItem`, `SecurityScanListView`, `OverviewView.recentScans`. `SecurityFilter` gets `category?: string`.
  - Paths: `apiSecurityScans(filter: { state?: string; project?: string; days: number; team?: string; cursor?: string })`; `apiRepoSecurityFindings` adds `category`; page path `securityScans: "/security-scans"`.
  - `securityCategories.ts`: `export const securityCategories: readonly { key: CategoryKey; label: string; domain: boolean }[]`, one entry per line as `{ key: "injection", label: "Injection", domain: false },` in contract order; `categoryLabel(key: string): string` (`Other` for `other`, the key for an unknown one); `categoriesText(keys: string[]): string` (`Full` for none, else the labels joined by `, `).
  - Fixtures: a scoped Continue scan, a full scan, a `SecurityScanListView` of 2 repositories.

- [ ] **Step 1: Write the failing tests**
  - `TestWebCategoriesMatchGo` (Go, package `category`): read `../../../web/src/securityCategories.ts`, match each `{ key: "...", label: "...", domain: ... }`; the list equals `Keys` in order, with `Label` and `Domain` of each.
  - `api.test.ts` `describe("security scan paths")`: `apiSecurityScans` drops empty keys and keeps `cursor`; `apiRepoSecurityFindings` carries `category`. `categoriesText([])` is `Full`; `categoriesText(["obvious", "injection"])` is `Obvious things, Injection`; `categoryLabel("other")` is `Other`.
- [ ] **Step 2: Run them and see them fail**: `go test ./internal/security/category -run '^TestWebCategoriesMatchGo$'`; the web test (CI runs it).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them and see them pass**: the Go test here; the web test, `npm run typecheck` and `npm run lint` (CI runs them).
- [ ] **Step 5: Commit** `feat(web): scan scope types and category labels`

---

### Task 4: The Start box, the Last scan card and the scan page

**Files:**
- Modify: `web/src/pages/Security.tsx` (`StartScan`, `StartFacts`, `LastScan`, the start mutation), `web/src/pages/SecurityScan.tsx`
- Test: `web/src/pages/Security.test.tsx`, `web/src/pages/SecurityScan.test.tsx`

**Interfaces:**
- Consumes: Task 3 types, `securityCategories`, `categoriesText`; `scanHref` (`SecurityScans.tsx`).
- Produces: the start mutation takes `{ categories: CategoryKey[]; mode: SecurityMode; continueFrom?: string }` and posts it (`continueFrom` only for Continue; categories in contract order).

The box, top to bottom, under the facts list:
- `scopeOff !== ""`: one line with that text, no picker, no mode; Start posts `{categories: [], mode: "fresh"}`.
- Else a **Categories** fieldset: 2 groups, **Core classes** (the 8) and **Domains** (the 10), one checkbox each, none ticked; the line `None ticked: a full scan.`
- A **Mode** radio group: `Continue from scan #N` (only when `continueFrom` is set) and `Fresh`; the checked one is `defaultMode`.
- Each opening of the box starts from these defaults.

The Last scan card adds `Categories: <categoriesText>` to its facts. The scan page adds, under the state line: `Categories: <categoriesText>`; for a Continue scan with `continuedFrom`, `Continued from scan #N` linking to `scanHref(instance, project, params, continuedFrom.id)`; a non-empty `continueNote` as one plain-text line.

- [ ] **Step 1: Write the failing tests**
  - `Security.test.tsx`: "the box sends the picked categories and Continue" (tick Obvious things and Injection; the POST body is `{"categories":["injection","obvious"],"mode":"continue","continueFrom":"<id>"}`); "Continue is the default after a partial scan"; "Fresh is the default after a complete scan, and Continue is offered"; "only Fresh without a scan to continue"; "an old image shows one line and no picker"; "a refusal stays readable in the box" (409 with the `ErrContinueGone` text); "the Last scan card shows the categories" (`Categories: Full` and a scoped one).
  - `SecurityScan.test.tsx`: "shows Categories: Full"; "shows the categories and Continued from scan #4 with its link"; "shows the continue note as text".
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/Security.test.tsx src/pages/SecurityScan.test.tsx`
- [ ] **Step 3: Implement.** `@/components/ui` has no checkbox or radio part: use native `<input type="checkbox">` and `<input type="radio">` inside `<label>`, with `<fieldset>` and `<legend>` for each group.
- [ ] **Step 4: Run them and see them pass**, `npm run typecheck`, `npm run lint` (CI runs them).
- [ ] **Step 5: Commit** `feat(web): pick categories and Continue when starting a scan`

---

### Task 5: The findings category filter

**Files:**
- Modify: `web/src/pages/SecurityFindings.tsx`
- Test: `web/src/pages/SecurityFindings.test.tsx`

**Interfaces:**
- Consumes: Task 3 `securityCategories`, `categoryLabel`, `SecurityFilter.category`.

- [ ] **Step 1: Write the failing tests**: "filters by category in the address and the API call" (a **Category** select, `All categories`, the 18 labels and `Other`; picking Client-side puts `category=client-side` in the address and in the request); "shows each finding's category" (a **Category** column with the label).
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/SecurityFindings.test.tsx`
- [ ] **Step 3: Implement** with `useUrlParam`, as the severity filter does.
- [ ] **Step 4: Run them and see them pass**, typecheck, lint (CI runs them).
- [ ] **Step 5: Commit** `feat(web): filter security findings by category`

---

### Task 6: The Security scans page, the sidebar and the Overview card

**Files:**
- Create: `web/src/pages/AllSecurityScans.tsx` (the page), `web/src/pages/ScanRows.tsx` (the table, shared with Overview)
- Modify: `web/src/App.tsx` (route `security-scans` after `reviews`), `web/src/layout/Layout.tsx:40` (`{ to: "/security-scans", label: "Security scans", icon: ShieldCheck }` after Reviews), `web/src/pages/Overview.tsx:76-86` (the card after **Recent reviews**)
- Test: `web/src/pages/AllSecurityScans.test.tsx`, `web/src/pages/Overview.test.tsx`, `web/src/layout/Layout.test.tsx`

**Interfaces:**
- Consumes: Task 2 route and views; Task 3 paths and `categoriesText`; `scanStateTone` (`SecurityScans.tsx`); the Reviews page's filters (`Reviews.tsx`) and list (`ReviewList.tsx`).
- Produces: `ScanRows({ items, empty }: { items: SecurityScanListItem[]; empty: string })`. Columns: Repository (`<project> #<number>`, a link to `paths.repo(instance, project) + "?tab=security&scan=" + id`), State, Mode (`Fresh` or `Continue`), Categories (`categoriesText`), Tokens (`count(total)`, empty when null), Open findings (`C <n> · H <n> · M <n> · L <n>`), Started by, When (`<Ago>` of `queuedAt`).

The page copies `Reviews.tsx`: header `Security scans`, description `Every security scan of the repositories you can see, newest first`; selects Team, Repository, State (`Any state` and the 5 states), Time (the same 4 periods, default 90 days); the same address rules; **Load more** with the cursor; `No scans match these filters.` with **Clear the filters** to `/security-scans`. The Overview card is titled `Recent security scans`, with **See all** to `/security-scans` and `No security scans yet.` when empty.

- [ ] **Step 1: Write the failing tests**
  - `AllSecurityScans.test.tsx`: "lists scans with Full or the category labels"; "a row opens the scan on its repository's Security tab" (the href); "the filters live in the address and reach the API" (state, project, days, team; a team change drops a repository it does not own; an unknown `?team=` is All teams); "Load more uses the cursor"; "clear the filters when nothing matches".
  - `Overview.test.tsx`: "shows Recent security scans under Recent reviews with See all".
  - `Layout.test.tsx`: every nav order list has `Security scans` right after `Reviews`, linking to `/security-scans`.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/AllSecurityScans.test.tsx src/pages/Overview.test.tsx src/layout/Layout.test.tsx`
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them and see them pass**, typecheck, lint (CI runs them).
- [ ] **Step 5: Commit** `feat(web): the Security scans page and Overview card`

---

### Task 7: Dashboard docs

**Files:**
- Modify: `docs/concepts/security-scan.md` (The Security tab, a new **The Security scans page** section), `docs/reference/http-routes.md:18-19`, `docs/upgrading.md` (`## Unreleased`)

- [ ] **Step 1: Write.**
  - `security-scan.md`: the Start box (categories in 2 groups, none is full, the 2 modes and their defaults, the old-image line); the scan page lines (`Categories:`, `Continued from scan #N`, the notes); the findings category filter; the Security scans page (rows, columns, filters, the link) and the Overview card.
  - `http-routes.md`: `GET /api/security-scans` and its parameters; the Start body `{"categories", "mode", "continueFrom"}` with its 400 and 409 answers; `category` on the findings list.
  - `upgrading.md` `## Unreleased`: the page and its sidebar entry, the Overview card, the API route, the Start body (an empty body is still a full Fresh scan), the new audit detail.
- [ ] **Step 2: Check**: easy English, no em dash, no internal name: `grep -n "$(printf '\342\200\224')" docs/concepts/security-scan.md docs/reference/http-routes.md docs/upgrading.md` prints nothing new.
- [ ] **Step 3: Commit** `docs: the Security scans page and the Start box`
