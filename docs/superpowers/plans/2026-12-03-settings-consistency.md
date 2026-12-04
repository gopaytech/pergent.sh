# Settings Consistency Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The global, team and repository settings pages use one word per concept, one card style and the same cards in the same order, and no text a person sees says "chain".

**Architecture:** Web only, plus the server's user-facing texts. 2 small shared pieces (`SourceBadge`, `SaveBar`) carry the badge words and the sticky save bar. The global page's one Repository defaults card is drawn as the repository page's cards inside one form. One `SecurityScanCard` replaces the admin switch card, `ScanModelsCard` and the repository's `SecurityScanSettings` card.

**Tech Stack:** React 19, TanStack Query, Vitest + Testing Library (web); Go (server texts).

**Spec:** `docs/superpowers/specs/2026-12-03-settings-consistency-design.md`

## Global Constraints

- No API shape, data or review logic change: paths, JSON fields, stored values and the audit action ID `chain_changed` stay.
- The top level is **global**. Source badges: `set here`, `team <name>`, `global`, `config file`, and only for a scan that falls back `same as review models`.
- `default` only means the default model (`Set as default`, the Model list `default` badge).
- **Quota** is a repository's or instance's monthly budget (`Monthly token quota`, `no quota`). **Limit** is a model's or team's cap (`Monthly token limit`, `no limit`).
- Card order on every page, showing only the level's cards: Reviews, CI jobs, Linked repositories, Comment layout, Skills, Rule sets, Built-in rules, Skills in the repository, Review Job, Comment footer, Model list, Review models, Security scan, Teams, Remove repository.
- Every card is `FoldCard` from `web/src/Fold.tsx`. The first card of a page starts open; the rest start folded.
- No visible text and no `aria-label` on the 3 pages says "chain". The API reference (`openapi.yaml`, `docs/reference/http-routes.md`) keeps it.
- Empty field help: "Empty: the global value." on team and repository; "Empty: the config file value." on the global page.
- Easy English in every text: short sentences, common words. Docs pass `prose-slop-check`.
- **Tests:** there is no `node_modules`; never run `npm ci` or `npm install`. Web tests, typecheck and lint run on CI (`web` job). Go: only `go build ./...`, `go vet` and `go test` with exact `-run` names locally; packages that need Postgres run on CI.
- **Commits** end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Implementers commit only; the controller pushes (after its private-name scan) and watches CI on the draft PR.
- Test files find rows by the classes `set`, `name`, `badge`, `cfg`, `skill`, `src`: keep those class names.

## Review Focus

1. A save on the global page with a bad value in a **folded** card (for example the timeout in Review Job): the card must open and the bar must show the problem. Test in Task 3.
2. Discard on the global page must reset every card of the form, the folded ones too. Test in Task 3.
3. Cancelling the confirm when turning the scan switch off must leave it on and send nothing. Test in Task 4.
4. A repository listed in the config file: every row says `config file`, and there is no Clear all settings. Test in Task 2.
5. A team member who is not a maintainer sees no Clear, no Add model and no Set team models. Test in Task 6.

---

### Task 1: Server texts drop "chain"

**Files:**
- Modify: `internal/dashboard/api_chains.go`, `internal/dashboard/api_models.go`, `internal/dashboard/api_team_models.go`, `internal/security/start.go`, `internal/engine/multi_review.go`
- Test: every `*_test.go` that matches an old text (find them with `grep -rn '<old text>' internal --include='*_test.go'`)

**Interfaces:**
- Produces: the new texts below; the web tests of later tasks may show them.

- [ ] **Step 1: Change the expected texts in the Go tests first**, from this table:

| Name | New text |
|---|---|
| `msgChainTooLong` | `a model list holds at most 5 models` |
| `msgEntryTwice` | `a model is in the list twice` |
| `msgGlobalOnly` | `the global review models hold global models only` |
| `msgConfigFirst` | `the config file's models stay at the front of the global review models, in their order` |
| `msgForeignTeamEntry` | `a team's model can be in its own team's models and in those of the repositories the team owns, nowhere else` |
| `msgRepoChainWrite` | `only admins and maintainers of the repository's owner team change its review models` |
| `msgRepoChainNoOwner` | `only admins change the review models of a repository with no owner team` |
| `msgEmptyRepoChain` | `a repository's review models need a model: clear them to use its owner team's or the global review models` |
| `msgGlobalChainFull` | `the global review models hold 5 models and this model is not one of them: remove one first` |
| `msgModelInChain` | `a repository's model is its review models now: PUT .../chain, or POST .../chain/reset to clear them` |
| `msgTeamWrite` | `only maintainers of this team change its models` |
| `chainLabel` global case | `global review models` |
| audit detail in `api_team_models.go:517` | `, removed from reviewers: ` |
| `security.TeamLimitFormat` | `every security scan model is at the team's own limit: a maintainer of %s can raise it on the team page` |
| `noJudgeChain` | `no judge models` |

Also change any other `chain_changed` audit detail or user-facing message that says "chain" (`grep -rn 'chain' internal/dashboard --include='*.go' | grep -v _test`), keeping logs, metric help, paths, JSON fields and Go names.

- [ ] **Step 2: Check it builds**

Run: `go build ./... && go vet ./internal/...`
Expected: no output. The tests that match these texts (dashboard, engine, security) need Postgres and run on CI.

- [ ] **Step 3: Change the constants and labels to the table's texts.**

- [ ] **Step 4: Run Step 2 again**, then `grep -rn -E '"[^"]*\bchains?\b' internal --include='*.go' | grep -v _test` and check each hit is a log, a path, a JSON field, a Go name or `chain_changed`. CI runs the tests.

- [ ] **Step 5: Commit** `fix(dashboard): drop "chain" from texts people see`

---

### Task 2: Shared badge and save bar; repository page words

**Files:**
- Create: `web/src/SourceBadge.tsx`, `web/src/SaveBar.tsx`
- Modify: `web/src/modelSummary.ts`, `web/src/pages/RepositorySettings.tsx`
- Test: `web/src/pages/RepositorySettings.test.tsx`, `web/src/ScanModelsCard.test.tsx` (badge text only)

**Interfaces:**
- Produces:
  - `type Source = "here" | "global" | "config" | { team: string } | "review"` and `SourceBadge({ source }: { source: Source })` rendering `set here`, `global`, `config file`, `team <name>`, `same as review models`. The badge has class `badge`; every source except `here` also has `cfg`.
  - `SaveBar({ problem, busy, onDiscard, onSave }: { problem: string; busy: boolean; onDiscard: () => void; onSave: () => void })`: the sticky region `aria-label="Unsaved changes"` moved out of `RepositorySettings.tsx`, same text and classes.
  - `chainSource(c: ChainView): Source` in `modelSummary.ts` (repository gives `here`, team gives `{team}`, global gives `global`, chain gives `review`), replacing `sourceBadge`.

- [ ] **Step 1: Write the failing tests** in `RepositorySettings.test.tsx`:

```ts
it("says set here or global on each row", ...)          // a row with overridden: true has badge "set here"; false has "global"
it("says config file on every row of a config repository", ...) // source "config": every .badge in the form is "config file"; no "managed by config"; no button "Clear all settings"
it("names the cards as on the global page", ...)        // cards "Skills" and "Rule sets" exist; no "Skills used for this repository", no "Rule sets used for this repository"
it("clears all settings", ...)                          // button "Clear all settings"; after confirm, POST .../reset; note "Every setting is back to the global value."
it("keeps the token quota words", ...)                  // row "Monthly token quota", placeholder "no quota", help ends "Empty: only the instance's quota applies."
it("states the timeout unit", ...)                      // Review Job row name "Timeout (seconds)"
```

- [ ] **Step 2: Note what fails.** No local web runner: read each new test against today's code and note in the report which assertions fail now. CI runs them after Step 3.

- [ ] **Step 3: Implement.** `SetBadge({ overridden, locked })` renders `SourceBadge` with `locked ? "config" : overridden ? "here" : "global"`; drop the `managed` badge from card titles. `Reset to defaults` becomes `Clear all settings`; its confirm starts "Put every setting of this repository back to the global value?" and keeps the rest. "Use the default skills (…)" becomes "Use the global skills (…)", the same for rule sets. Help lines that say "default" for the level above say "global", and every empty field's help ends "Empty: the global value."  Replace the inline sticky bar with `SaveBar`. `ScanModelsCard` uses `SourceBadge` + `chainSource`.

- [ ] **Step 4: Verify on CI.** The controller pushes; expected `web` success.

- [ ] **Step 5: Commit** `feat(web): one source badge and save bar; repository page words`

---

### Task 3: The global page

**Files:**
- Modify: `web/src/pages/AdminSettings.tsx`, `web/src/layout/Layout.tsx:61`, `web/src/pages/AdminHome.tsx:14`
- Test: `web/src/pages/AdminSettings.test.tsx`

**Interfaces:**
- Consumes: `SourceBadge`, `SaveBar` (Task 2), `FoldCard`, `openFoldOf` (`Fold.tsx`), `useUnsavedGuard` (`unsaved.ts`).
- Produces: the card order of the Global Constraints. `SecurityScansCard` stays in place until Task 4 replaces it.

- [ ] **Step 1: Write the failing tests** in `AdminSettings.test.tsx`:

```ts
it("is called Global settings", ...)        // heading "Global settings"; nav link "Global settings"
it("shows the repository cards in order", ...)  // card labels in order: Reviews, Linked repositories, Comment layout, Skills, Rule sets, Review Job, Comment footer, Model list, Review models
it("says config file or set here on each row", ...) // pinned row: badge "set here", text "The config file says 30.", button "Use config file value"; unpinned: badge "config file"
it("saves all cards from one bar", ...)     // change Approve (Reviews) and Max steps (Review Job): bar "Unsaved changes" shows; Save sends one PUT /api/admin/defaults with both
it("opens a folded card to show a problem", ...) // fold Review Job, set timeout 5 in it before folding, press Save: no PUT; Review Job is open; bar shows "The timeout is a whole number of seconds, from 60 to 7200."
it("discards every card", ...)              // change rows in Reviews and Skills, press Discard: both back to saved values, bar gone
it("asks before leaving with unsaved changes", ...) // the guard: navigating away while dirty calls the blocker (as RepositorySettings.test does)
```

- [ ] **Step 2: Implement.** The `Defaults` form keeps one state and one `submit`; it renders 6 `FoldCard`s (`Reviews` open first, the rest folded) with the repository page's row names and help, then `SaveBar` while dirty, and calls `useUnsavedGuard(dirty)`. On a problem, `openFoldOf` the field's input. `FromConfig` becomes a row `SourceBadge` (`config` or `here`) plus, when set here, " The config file says X." and `Use config file value`. Rows go to cards as listed in the spec's Layout, with the repository page's names (`Timeout (seconds)` among them); every empty field's help ends "Empty: the config file value."  Comment footer, Model list and Review models become `FoldCard`s; delete `foldCard`. Page title, sidebar label and home tile say **Global settings**; the URL stays.

- [ ] **Step 3: Verify on CI.** Expected `web` success.

- [ ] **Step 4: Commit** `feat(web): global settings use the repository's cards`

---

### Task 4: One Security scan card per level

**Files:**
- Create: `web/src/SecurityScanCard.tsx` (from `web/src/ScanModelsCard.tsx`, which it replaces; move its tests to `web/src/SecurityScanCard.test.tsx`)
- Modify: `web/src/pages/AdminSettings.tsx` (drop `SecurityScansCard`), `web/src/pages/RepositorySettings.tsx`, `web/src/pages/SecurityScanSettings.tsx` (becomes `ScanLimits`, a body without its own card), `web/src/pages/TeamModels.tsx`
- Test: `web/src/SecurityScanCard.test.tsx`, `web/src/pages/AdminSettings.test.tsx`, `web/src/pages/SecurityScanSettings.test.tsx`

**Interfaces:**
- Consumes: `SourceBadge`, `chainSource` (Task 2).
- Produces: `SecurityScanCard({ path, resetPath?, queryKey, invalidate, paused?, before?, after?, summaryPrefix? })`: one `FoldCard` titled `Security scan`, aria-label `Security scan`; `before` renders above the models (the admin switch), `after` below them (the repository limits).

- [ ] **Step 1: Write the failing tests:**

```ts
it("admin: one Security scan card holds the switch and the models", ...) // no card "Security scans", no "Security scan models"; card "Security scan" folded summary "On · <names>"
it("admin: turning the switch off asks, then saves", ...)  // confirm text includes "fails the queued scans"; on OK one PUT /api/admin/security-scans {enabled:false}; summary starts "Off"
it("admin: cancelling the confirm keeps scans on", ...)    // confirm returns false: no PUT, switch still checked
it("admin: turning the switch on saves with no question", ...) // no confirm; one PUT {enabled:true}
it("repository: the limits sit under the models", ...)     // card "Security scan" has the models, then "Max steps, main agent", "Max steps, each sub-agent", "Timeout (minutes)", "Use security findings in reviews"; no second scan card
it("team: the card holds the models only", ...)
```

- [ ] **Step 2: Implement.** The switch row is named `Allow scans`, help "Let maintainers and admins start security scans. Turning this off fails the queued scans; running scans finish." It saves on click with no Save button; off asks with `window.confirm` first. The repository limits keep their own `Save` (aria `Save scan settings`) inside the card. Order: Review models, then Security scan, on all 3 pages.

- [ ] **Step 3: Verify on CI.** Expected `web` success.

- [ ] **Step 4: Commit** `feat(web): one Security scan card on every settings page`

---

### Task 5: Model card words and Clear

**Files:**
- Modify: `web/src/ChainEditor.tsx`, `web/src/ReviewersCard.tsx`, `web/src/pages/RepoModelChain.tsx`, `web/src/pages/TeamModels.tsx` (TeamChain), `web/src/pages/AdminSettings.tsx` (global Review models and Model list), `web/src/MarkBanner.tsx` or where `Reviews skip these entries` lives
- Test: `web/src/ChainEditor.test.tsx`, `web/src/ReviewersCard.test.tsx`, `web/src/pages/RepoModelChain.test.tsx`, `web/src/pages/TeamModels.test.tsx`, `web/src/pages/AdminSettings.test.tsx`

**Interfaces:**
- Consumes: `SourceBadge` (Task 2).

- [ ] **Step 1: Write the failing tests:**

```ts
it("lists are labelled by what they hold", ...)    // aria "Review models" / "Reviewer 1 models" / "Judge models"; no aria containing "chain"
it("says models, not entries", ...)               // "Choose a model to add", "No models yet.", "Reviews skip these models until the mark ends or someone clears it."
it("marks a config file model", ...)              // a fixed entry shows badge "config file" (not "from the config file")
it("repository: Clear resets reviewer 1 only", ...) // button "Clear"; confirm "Reviewer 1 then uses the team's models. Reviewers 2 to 5 and the judge stay."; POST .../chain/reset; no "Inherit again"
it("team: Clear goes back to the global models", ...) // button "Clear"; confirm names "the global review models"; PUT /api/teams/{id}/chain with entries []; "Set team models" replaces "Make a team list"
it("global: Review models has no Clear", ...)
it("explains which models teams may use", ...)    // "Teams can use only the models where Teams may use it is on."
```

- [ ] **Step 2: Implement.** `Inherit again` goes; the repository Clear keeps today's reset call. The team Clear sends the empty list the server already takes; the note "Save it with no entries…" goes. Badges in lists say `config file`. The repository Review models card shows `SourceBadge` from `chainSource`.

- [ ] **Step 3: Verify on CI.** Expected `web` success.

- [ ] **Step 4: Commit** `feat(web): model cards say models and share Clear`

---

### Task 6: Team Models tab

**Files:**
- Modify: `web/src/pages/TeamModels.tsx`, `web/src/pages/TeamLimits.tsx`
- Test: `web/src/pages/TeamModels.test.tsx`, `web/src/pages/TeamLimits.test.tsx`

**Interfaces:**
- Consumes: `FoldCard`, `SecurityScanCard` (Task 4), the model form from `web/src/ModelForms.tsx`.

- [ ] **Step 1: Write the failing tests:**

```ts
it("folds its cards in order", ...)        // FoldCards Model list (open), Review models, Security scan (folded)
it("adds a model inside the Model list", ...) // button "Add model" in the Model list header opens the form in that card; no card "Add a model"
it("hides changes from a member", ...)     // a member who is not a maintainer: no "Add model", no "Clear", no "Set team models"
it("says limit for a model", ...)          // TeamLimits: "Monthly token limit", placeholder "no limit", badge "global"
```

- [ ] **Step 2: Implement.** Model list, Review models and Security scan become `FoldCard`s; `AddTeamModel` moves into the Model list as the global page does it.

- [ ] **Step 3: Verify on CI.** Expected `web` success.

- [ ] **Step 4: Commit** `feat(web): team models tab folds like the other settings`

---

### Task 7: The rules hold on all 3 pages

**Files:**
- Create: `web/src/pages/settingsWords.test.tsx`

- [ ] **Step 1: Write the tests** (each page rendered with `renderApp(path, { unfolded: true })` and its usual mocks):

```ts
it.each(["/admin/settings", "/teams/1?tab=models", "/repos/<instance>/<project>?tab=settings"])(
  "%s: no text or aria-label says chain", ...)   // document.body.textContent and every [aria-label] have no /\bchains?\b/i
it.each([...same 3 paths])("%s: badges use the 5 words only", ...) // every .badge in a FoldCard title or a .set row is one of: set here, global, config file, team <name>, same as review models
it("the cards come in one order", ...)            // the labels of each page are a subsequence of the Global Constraints order
```

- [ ] **Step 2: Fix any text these find, in the task's own commit.**

- [ ] **Step 3: Verify on CI.** Expected `web` success.

- [ ] **Step 4: Commit** `test(web): settings pages keep one set of words`

---

### Task 8: Docs

**Files:**
- Modify: `docs/concepts/dashboard.md`, `docs/concepts/security-scan.md`, `docs/concepts/models.md`, `docs/concepts/token-quota.md` (card names only), `docs/upgrading.md`

- [ ] **Step 1: Update the docs** to the new card names, order and badges. Text drops "chain"; a heading other pages link to keeps its anchor (add `{#old-anchor}` where the heading text changes). `openapi.yaml` and `docs/reference/http-routes.md` do not change.

- [ ] **Step 2: Add** under `## Unreleased` in `docs/upgrading.md`: "**The settings pages use the same cards and words.**" then where each old card went (Repository defaults is now Reviews, Linked repositories, Comment layout, Skills, Rule sets and Review Job; Security scans and Security scan models are now Security scan; Reset to defaults is now Clear all settings), and "No API or data change."

- [ ] **Step 3: Check**

The controller runs the owner's `prose-slop-check` on each changed doc.
Expected: 0 fail on every file.

- [ ] **Step 4: Commit** `docs: settings pages share cards and words`
