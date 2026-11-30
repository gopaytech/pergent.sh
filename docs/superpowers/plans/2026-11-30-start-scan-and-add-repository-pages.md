# Start scan page and Add repository page: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Start scan becomes a page on the Security tab; Add repository becomes `/repos/add`, where Switch on can also save the repository's skills, rule sets and built-in rules in one call.

**Architecture:** The store's resume paths learn to apply a setup function to the 3 list columns in the same transaction. `POST /api/repositories` takes 3 optional fields, checks them with the Settings tab's own parsers and skill-size check before the platform call, and passes them to the insert and the resume. The web app moves the dialog's body and the Picker into their own page components, with the address deciding what shows.

**Tech Stack:** Go (`internal/dashboard`, `internal/store`), `openapi.yaml`, React 18 + React Router + TanStack Query + Vitest, shadcn/ui on Tailwind.

**Spec:** docs/superpowers/specs/2026-11-30-start-scan-and-add-repository-pages-design.md

## Global Constraints

- Start page address: `?tab=security&start=1`. A `finding` or a `scan` in the address wins over `start`.
- After a start (202, body `{scan}`), go to `?tab=security&scan=<scan.id>`. Cancel goes to `?tab=security`.
- "Select all" per group ticks the group's keys; all 18 ticked is a scoped scan. A full scan is none ticked.
- Add page route: `/repos/add`. `/repos?add=1` redirects there, keeping `team`. Overview and Team links go to `/repos/add` (Team: `/repos/add?team=<id>`). No sidebar item.
- Row copy after an action, verbatim: `Switched on · <setup> · Open`, `Claimed · Open`, `Resumed · Open`. `<setup>` is `defaults`, or the parts sent joined by `, `: `<n> skill`/`<n> skills`, `<n> rule set`/`<n> rule sets`, `<n> built-in rule`/`<n> built-in rules`. `Open` links to the repository.
- Setup section title, verbatim: `Review setup (optional)`. Folded line with default skills set: `Default: <n> skill(s), <m> rule set(s)` with the same singular/plural rule (`Default: 3 skills, 1 rule set`).
- Rule sets keep the library's order. No sorting at Switch on.
- Claim and Resume send no setup fields.
- Body fields on `POST /api/repositories`: `skills` (`string[] | null`), `ruleSets` (`string[] | null`), `builtInRules` (`string[] | null`). Absent: not touched. Messages for bad values are the Settings tab's own.
- Checks run before the platform call and before any write. A refused setup writes nothing: a paused repository stays paused.
- Audit: `repository_on` and `repository_resumed` get detail `setup: <keys sorted, joined by ", ">` when a setup was sent, else `""` as today.
- No new web dependency. eslint is the gate; format by hand.
- Tests: Go by exact name with `-run`. Dashboard and store tests need Postgres: **CI runs them**. Web tests need `node_modules`: **CI runs them**; do not run `npm install`. `TestOpenAPI*` needs neither: run it.
- Public repository: no employer, internal or private names in code, tests, docs or commits. Run the private-name scan before any push.

## Review Focus

1. **An admin's Switch on of a paused repository with a setup and no owner team.** The setup replaces the 3 old values and the repository is on; with an unknown skill it stays paused and nothing changes. (Task 1 `TestResumeDashboardRepo`; Task 2 `TestSwitchOnSetup` subtest "admin resume".)
2. **A skill deleted from the library between the check and the save.** The store's `ErrSkillNotFound` comes back as 400 with the Settings tab's message, not 500. (Task 2 `TestSwitchOnSetup` subtest "skill gone at save".)
3. **A setup sent with an owner team that is refused (409 owner taken).** Nothing is written, setup included. (Task 1 `TestSwitchOnOwned` subtest "resume with setup, owner taken".)
4. **The Start page opened by a viewer, or while a scan runs.** It shows the reason and a link back, no form, no POST possible. (Task 3 test "shows the reason and no form when you cannot start".)
5. **Switching on 2 repositories in a row with one setup.** Both requests carry the same setup and both rows show it. (Task 5 test "one setup applies to every Switch on from the page".)

---

### Task 1: Store: resume with a setup

**Files:**
- Modify: `internal/store/dashboard.go` (`SwitchOnOwned`, new `ResumeDashboardRepo`, new `resumeDashboardRepoTx`)
- Modify: `internal/dashboard/api_write.go:371` (pass `nil`; Task 2 passes the real setup)
- Test: `internal/store/dashboard_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) SwitchOnOwned(ctx context.Context, r DashboardRepo, teamID int64, setup func(*DashboardRepo)) (SwitchOnResult, error)`. `setup` nil: today's behaviour. On a resume, `setup` is applied to the stored, locked row and only `skills`, `rule_sets` and `built_in_rule_names` are written with `enabled = true`. A new row is stored from `r` as today (the caller applies the setup to `r`).
  - `func (s *Store) ResumeDashboardRepo(ctx context.Context, instance, project string, setup func(*DashboardRepo)) (found, resumed bool, err error)`: `SetDashboardRepoEnabled(..., true)` plus the same setup write, in one transaction. A row that is on already: `found, !resumed`, nothing written.
  - Both lock the named skills and rule sets (`lockNamedSkills`, `lockNamedRuleSets`); an unknown one returns their error (`ErrSkillNotFound` / the rule-set one) and writes nothing.

- [ ] **Step 1: Write the failing tests**
  - `TestSwitchOnOwned` new subtests: "resume with setup" (paused row with `Skills: {"a"}`, `BuiltInRules: {"r1"}`; setup sets `Skills = {"b"}`, `RuleSets = nil`; after: enabled, skills `{"b"}`, rule sets nil, built-in rules `{"r1"}` unchanged because setup did not touch them, approve and other columns unchanged); "resume with setup, unknown skill" (`errors.Is(err, ErrSkillNotFound)`, row still paused, skills unchanged, team unchanged); "resume with setup, owner taken" (`*OwnerTakenError`, row still paused, skills unchanged).
  - `TestResumeDashboardRepo`: paused → `found, resumed`, setup written; on already → `found, !resumed`, nothing written; no row → `!found`; unknown rule set → error, still paused; `setup` nil → only `enabled` changes.
  - Existing `SwitchOnOwned` calls in the test file pass `nil`.

- [ ] **Step 2: Run them and see them fail** (CI runs it): `go test ./internal/store -run 'TestSwitchOnOwned|TestResumeDashboardRepo'`
- [ ] **Step 3: Implement** `resumeDashboardRepoTx(ctx, tx pgx.Tx, instance, project string, setup func(*DashboardRepo)) (project string, resumed bool, err error)`: `SELECT dashboardRepoColumns ... AND NOT enabled FOR UPDATE`; no row → `"", false, nil`; apply `setup` when not nil; lock; one `UPDATE ... SET enabled = true, skills, rule_sets, built_in_rule_names, updated_at = now() RETURNING project`. Use it in `SwitchOnOwned` (in place of its inline UPDATE) and in `ResumeDashboardRepo`.
- [ ] **Step 4: `go build ./... && go vet ./internal/store ./internal/dashboard`** passes.
- [ ] **Step 5: Commit** `feat(store): resume a repository with a review setup`

### Task 2: API: Switch on takes the review setup

**Files:**
- Modify: `internal/dashboard/api_write.go` (`switchOn`, new `parseSwitchOnSetup`)
- Modify: `internal/dashboard/view.go:1183` (`AvailableView.BuiltInRulesOff string \`json:"builtInRulesOff"\``), `internal/dashboard/api_operator.go:808` (fill it with `builtInRulesOff(d.cfg.Jobs.Image)`)
- Modify: `openapi.yaml` (`POST /api/repositories` body; `AvailableView.builtInRulesOff`), `web/src/api.ts` (`AvailableView.builtInRulesOff: string`; a `SwitchOnBody` type)
- Modify: `docs/concepts/dashboard.md` (the admin **Add repository** paragraph: the 3 fields, one sentence)
- Test: `internal/dashboard/api_write_test.go` (`TestSwitchOnSetup`), `internal/dashboard/pause_write_test.go` (admin resume), `internal/dashboard/api_available_test.go` (`builtInRulesOff` present)

**Interfaces:**
- Consumes: Task 1's `SwitchOnOwned(..., setup)` and `ResumeDashboardRepo`.
- Produces:
  - `func parseSwitchOnSetup(skills, ruleSets, builtInRules json.RawMessage) (edit func(*store.DashboardRepo), keys []string, msg string)`: nil `edit` and no keys when all 3 are absent (`len(raw) == 0`). Each present field goes through `skillsSetting`, `ruleSetsSetting`, `builtInRulesSetting` with `null` = `bytes.TrimSpace(raw) == "null"`. Keys sorted.
  - Body JSON (web `SwitchOnBody`): `{project, instance, ownerTeam?, skills?, ruleSets?, builtInRules?}`.
  - `AvailableView.builtInRulesOff: string` ("" when the rules are used).

- [ ] **Step 1: Write the failing tests** `TestSwitchOnSetup` subtests:
  - "new repo, maintainer": `{"instance":"main","project":"acme/gadgets","ownerTeam":<devs>,"skills":["a"],"ruleSets":["x"],"builtInRules":["<a real built-in rule name>"]}` → 201; stored row has the 3 lists; audit `repository_on` detail `setup: builtInRules, ruleSets, skills`.
  - "no setup": today's body → stored lists nil, audit detail `""`.
  - "bad skill name": `"skills":["../x"]` → 400 with `msgSkillMissing("../x")`; platform asked 0 times; no row.
  - "empty skills list": `"skills":[]` → 400 with skillsSetting's message.
  - "unknown built-in rule" → 400 with builtInRulesSetting's message.
  - "too big": a skill list over the budget → 400 with `checkSkillBudget`'s message; platform asked 0 times.
  - "skill gone at save": a valid name not in the library → 400 with `skillMissing`'s message (not 500); no row.
  - "admin resume": admin, no ownerTeam, paused row with `Skills: {"a"}`; body `"skills":["b"]` → 200; enabled, skills `{"b"}`; audit `repository_resumed` detail `setup: skills`.
  - `api_available_test.go`: the picker view has `builtInRulesOff` equal to `builtInRulesOff(cfg image)`.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `go test ./internal/dashboard -run 'TestSwitchOnSetup|TestSwitchOnResumesPausedRepo|TestAvailable'`
- [ ] **Step 3: Implement.** In `switchOn`: body gets the 3 fields as `json.RawMessage`; after the body checks and before `switchOnAvailable`, call `parseSwitchOnSetup` (400 on msg) and, when `skills` is among the keys, `checkSkillBudget` on the probe's skills. Apply `edit` to `row` before the insert. Pass `edit` to `SwitchOnOwned`. In the admin no-team path, replace `SetDashboardRepoEnabled` with `ResumeDashboardRepo(ctx, instance, name, edit)`. Map store errors with `skillMissing(err)` / `ruleSetMissing(err)` to 400 on every path. When a setup was sent: audit detail `"setup: " + strings.Join(keys, ", ")`, and `d.inputs.invalidate()`; when `skills` is among the keys, `d.recheck(instance, name)` (as `updateSettings` does).
- [ ] **Step 4: Run `go test ./internal/dashboard -run 'TestOpenAPI'`** (no Postgres needed) and `go vet ./internal/dashboard`: pass.
- [ ] **Step 5: Commit** `feat(api): Switch on takes skills, rule sets and built-in rules`

### Task 3: Start scan page

**Files:**
- Create: `web/src/pages/StartScan.tsx` (the page: facts, scope, mode, buttons)
- Modify: `web/src/pages/Security.tsx` (route `start=1`; summary's **Start scan** becomes a `Link`; remove the `Dialog`, `StartScan`, `StartScope`, `StartFacts` from this file; keep the cancel flow)
- Modify: `docs/concepts/security-scan.md` (The Security tab: "**Start scan** opens a page", Select all / Clear, after start the scan's page)
- Test: `web/src/pages/Security.test.tsx` (rewrite the dialog tests against the page)

**Interfaces:**
- Produces: `export default function StartScan({ instance, project, paused }: { instance: string; project: string; paused: boolean })`. It reads the same `["security", instance, project]` query as the tab (`SecurityView`), posts `StartBody` to `paths.apiRepoSecurityScans`, and on success invalidates `security`, `security-scans` (repo) and `security-scan-list`, `overview`, then navigates to `?tab=security&scan=<id>`.

- [ ] **Step 1: Write the failing tests** in `Security.test.tsx`:
  - "Start scan is a link to the start page": summary link `href` contains `tab=security` and `start=1`.
  - "the start page sends a full Fresh scan with nothing ticked, then opens the new scan": POST body `{"categories":[],"mode":"fresh"}`; 202 `{scan:{id:"s9",...}}`; location has `scan=s9`.
  - "Select all and Clear work per group": Select all in Core classes ticks the 8 core boxes only; Start sends the 8 core keys in contract order; Clear unticks them.
  - "Continue is the default after a partial scan" and "only Fresh with no scan to continue from" (the old dialog cases, moved).
  - "with scopeOff, one line and a full Fresh scan" (moved).
  - "shows the reason and no form when you cannot start": a viewer (`canManage` false), a running scan, `paused`, `startOff` set: each shows its reason and a `← Security` link, no `Start scan` button.
  - "a refusal stays readable on the page": 409 shows the `ErrorBox` and a link to the running scan.
  - "a finding or a scan in the address wins over start=1".
  - "Cancel goes back to the summary".
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/Security.test.tsx`
- [ ] **Step 3: Implement** the page with the layout in the spec (2 columns for the groups from `md:`; each group's legend has `Select all` and `Clear` buttons). Defaults as the dialog's. The reason text when you cannot start is the summary's own (`startOff`, the paused line, `Scan N is running.`; a viewer: `Only maintainers of this repository and admins can start a scan.`).
- [ ] **Step 4: `cd web && npx eslint src/pages/StartScan.tsx src/pages/Security.tsx`** clean (if `node_modules` is missing, CI runs it).
- [ ] **Step 5: Commit** `feat(web): Start scan is its own page`

### Task 4: Add repository page

**Files:**
- Create: `web/src/pages/AddRepository.tsx` (the Picker moved out of `Repositories.tsx`, with its helpers `InstanceSelect`, `InstanceChoice`)
- Modify: `web/src/pages/Repositories.tsx` (drop `Picker` and `adding`; **+ Add repository** is a `Link` to `/repos/add`; `?add=1` → `<Navigate replace to="/repos/add?team=..">` keeping `team` when it is a number)
- Modify: `web/src/App.tsx` (route `repos/add` before `repos/:instance/*`), `web/src/pages/Overview.tsx:45,110`, `web/src/pages/Team.tsx:65`
- Modify: `docs/concepts/dashboard.md` (Add repository is its own page; you stay on it after Switch on)
- Test: create `web/src/pages/AddRepository.test.tsx` (move every `renderApp("/repos?add=1")` test from `Repositories.test.tsx`, now `/repos/add`); keep list tests in `Repositories.test.tsx`

**Interfaces:**
- Produces: `export default function AddRepository()`; inside it the row state `done: Map<string, { kind: "onboard" | "claim" | "resume"; setup: string }>` keyed by project, which Task 5 fills with the setup text.

- [ ] **Step 1: Write the failing tests:**
  - moved tests pass at `/repos/add`.
  - "redirects /repos?add=1 to /repos/add, keeping team": `/repos?add=1&team=7` → location `/repos/add?team=7`.
  - "+ Add repository is a link to /repos/add" (replaces "keeps the search when + Add repository opens").
  - "stays on the page after Switch on and shows the row as switched on": after POST 201, location still `/repos/add`; row text `Switched on · defaults · Open`; `Open` links to the repository page.
  - "Claim and Resume stay on the page": rows `Claimed · Open`, `Resumed · Open`.
  - Overview and Team tests: their **+ Add repository** `href` is `/repos/add` / `/repos/add?team=<id>`.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/AddRepository.test.tsx src/pages/Repositories.test.tsx src/pages/Overview.test.tsx`
- [ ] **Step 3: Implement.** Header via `PageHeader` with title `Add repository` and a `← Repositories` link. `onSuccess` no longer navigates: it records the row in `done` and invalidates the same queries as today. A row in `done` shows its text instead of its button.
- [ ] **Step 4: eslint** on the touched files clean (or CI).
- [ ] **Step 5: Commit** `feat(web): Add repository is its own page`

### Task 5: Review setup on the Add repository page

**Files:**
- Create: `web/src/pages/ReviewSetup.tsx` (the section and `setupText`)
- Modify: `web/src/pages/AddRepository.tsx` (render it between Owner team and the search; send its fields with Switch on; the warning rule)
- Test: `web/src/pages/AddRepository.test.tsx`

**Interfaces:**
- Consumes: Task 2's `SwitchOnBody` and `AvailableView.builtInRulesOff`; Task 4's `done` map.
- Produces:
  - `export type Setup = { skills: string[] | null; ruleSets: string[] | null; builtInRules: string[] }` (null: default list).
  - `export function setupFields(s: Setup): Partial<Pick<SwitchOnBody, "skills" | "ruleSets" | "builtInRules">>`: only the fields that differ from the defaults (`skills`/`ruleSets` not null; `builtInRules` non-empty).
  - `export function setupText(s: Setup): string`: `defaults`, or the parts as in Global Constraints.
  - `export function ReviewSetup({ value, onChange, builtInRulesOff }: { value: Setup; onChange: (s: Setup) => void; builtInRulesOff: string })`. It reads `/api/skills`, `/api/rule-sets`, `/api/built-in-rules` with the Settings tab's query keys.

- [ ] **Step 1: Write the failing tests:**
  - `setupText`: `{null,null,[]}` → `defaults`; `{["a","b"],["x"],[]}` → `2 skills, 1 rule set`; `{null,null,["r1"]}` → `1 built-in rule`.
  - "sends no setup fields when nothing is chosen": POST body has only `project`, `instance`, `ownerTeam`.
  - "sends the chosen skills, rule sets and built-in rules": choose skills a, rule set x, built-in r1 → body has `skills:["a"]`, `ruleSets:["x"]`, `builtInRules:["r1"]`; row `Switched on · 1 skill, 1 rule set, 1 built-in rule · Open`.
  - "rule sets keep the library's order": tick y then x → `ruleSets:["x","y"]` (library order x, y).
  - "one setup applies to every Switch on from the page": switch on 2 repositories → both bodies carry the setup.
  - "open with the warning when no default skills are set": section open; warning shown; choose a skill → warning gone; back to Default list → warning back.
  - "folded with a summary when defaults exist": `Default: 3 skills, 1 rule set` shown, checkboxes hidden until opened.
  - "shows the built-in rules off line": `builtInRulesOff` from the picker view shows under Built-in rules.
  - "Claim sends no setup": Claim's POST to the claim path has only `{team}`.
  - "a refused setup shows the error and keeps the row's button": 400 → `ErrorBox` with the message; row still has **Switch on**.
- [ ] **Step 2: Run them and see them fail** (CI runs it): `cd web && npx vitest run src/pages/AddRepository.test.tsx`
- [ ] **Step 3: Implement.** Use a `<details>` for the folded state (open when no library skill is `inDefaults`). Skills and rule sets: radio `Default list (<names>)` / `Choose`, then checkboxes in library order. The default-skills warning shows when no default skills are set **and** `value.skills` is null.
- [ ] **Step 4: eslint** clean (or CI).
- [ ] **Step 5: Commit** `feat(web): choose skills and rules when you add a repository`
