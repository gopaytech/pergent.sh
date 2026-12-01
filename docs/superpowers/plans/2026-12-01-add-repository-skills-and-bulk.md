# Add repository: skills list, no rule sets, bulk Switch on — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On the Add repository page, skills become a vertical checklist (default skills ticked), rule sets and the
no-default-skills warning go away, and several repositories can be switched on with one button.

**Architecture:** Web only. The list code of `BuiltInRulePicker` moves into a generic `CheckList` that both the
built-in rules and the skills use. `ReviewSetup` drops rule sets and shows skills with `CheckList`. `AddRepository`
adds a selection and a bulk bar that sends one `POST /api/repositories` per selected row, one at a time.

**Tech Stack:** React 18, TypeScript, TanStack Query, React Router, Vitest + Testing Library, shadcn/Tailwind.

**Spec:** `docs/superpowers/specs/2026-12-01-add-repository-skills-and-bulk-design.md`

## Global Constraints

- No server change. `SwitchOnBody` in `web/src/api.ts` keeps its `ruleSets` field; the page never sends it.
- The page never reads `/api/rule-sets`.
- Exact copy (sentence case, no `!`):
  - `Tick at least one skill in Review setup.`
  - `Switch on <N>` (admin) / `Onboard <N>` (maintainer) on the bulk button; `<N> selected`; `Select all shown`
  - `Switching on <i> of <N>…` while a group runs; after it, `<X> switched on` or `<X> switched on, <Y> failed`
  - Row states in a group: `Waiting`, `Switching on…`; a 404 on a row: `The review bot can't reach this repository now.`
  - Skills list: `Search skills` placeholder, the tag `default`
- `web/` has no `node_modules`, and installing it is not allowed (`npm ci` / `npm install` forbidden). Vitest, tsc
  and eslint run only in CI (`ci/web`). Do not try to run them locally.
- The repo is public: no employer, team, customer, host or internal names in code, tests, docs or commit messages.
  Use neutral fixtures (`group/app`, `team-a`). No emails or local paths in repo files.
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never push; the controller does.

## Review Focus

1. **The library can't be read.** Switch on must stay usable and send no `skills` field (the server gives the
   default list). Not blocked by the no-skills rule. Test in Task 2.
2. **Ticks changed and then changed back to exactly the default list** must send no `skills` field, so the
   repository follows the default list later. Test in Task 2.
3. **A group where every row fails** must leave all rows ticked, show each error, and say `0 switched on, 3 failed`.
   Test in Task 3.
4. **A maintainer with several teams and none chosen** must not be able to start a group (no owner team). Test in
   Task 3.
5. **The instance changes after a group** must drop the selection, the row errors and the bar's summary. Test in
   Task 3.

---

### Task 1: A generic `CheckList`, used by `BuiltInRulePicker`

**Files:**
- Create: `web/src/CheckList.tsx`
- Create: `web/src/CheckList.test.tsx`
- Modify: `web/src/BuiltInRulePicker.tsx` (becomes a thin wrapper)
- Test (unchanged, must still pass): `web/src/BuiltInRulePicker.test.tsx`

**Interfaces:**
- Produces:
  ```ts
  export type Noun = { one: string; many: string }; // lower case: { one: "skill", many: "skills" }
  export default function CheckList<T>(props: {
    items: T[];                       // in their fixed order
    nameOf: (t: T) => string;
    selected: string[];
    disabled: boolean;
    onChange: (names: string[]) => void; // always in items' order
    noun: Noun;
    placeholder: string;               // the search box placeholder
    matches: (t: T, q: string) => boolean; // q is trimmed and lower case, never ""
    summary: (t: T) => ReactNode;      // after the bold name, e.g. globs or a "default" tag
    detail?: (t: T) => ReactNode;      // when set, the row opens (<details>) to show it
  }): JSX.Element
  ```
- Strings derive from `noun` exactly as the built-in rules use them today, with `One`/`Many` the capitalised forms:
  group `Enable <many>`, heading `Enabled (<n>)`, `<n> of <m> enabled`, `Select none`, `No <one> is enabled.`,
  list labels `Enabled <many>` and `<Many> not enabled`, search label `Search <many>`, checkbox label
  `<One> <name>`, `Every <one> is enabled.`, `No other <one> matches.`; the row `<li>` keeps
  `aria-label={name}`. For built-in rules `noun = { one: "built-in rule", many: "built-in rules" }`, so every
  string, label and `data-built-in` attribute stays the same.

- [ ] **Step 1: Write the failing tests** in `web/src/CheckList.test.tsx`:
  - `it("names its parts after the noun", ...)`: items `a`, `b`; noun skill/skills; `selected=["a"]` → group
    `Enable skills`, searchbox `Search skills`, checkbox `Skill a` checked, list `Skills not enabled` holds `b`,
    text `1 of 2 enabled`.
  - `it("shows a row with no detail as a plain line with its summary", ...)`: `summary` returns `<span>default</span>`
    for `a` → the row of `a` contains `default` and has no `<details>` element.
  - `it("says No skill is enabled. and Every skill is enabled.", ...)`: `selected=[]` → `No skill is enabled.`;
    `selected=["a","b"]` → `Every skill is enabled.`
  - `it("keeps the items' order on change", ...)`: `selected=["b"]`, tick `a` → `onChange(["a","b"])`.

- [ ] **Step 2: Implement `CheckList`** by moving the body of `BuiltInRulePicker` into it, replacing the fixed
  strings with the `noun` forms and the row's name/globs with `nameOf`/`summary`/`detail`. Then reduce
  `BuiltInRulePicker` to `<CheckList items={rules} nameOf={(r) => r.name} noun={{ one: "built-in rule", many: "built-in rules" }} placeholder="Search by name or glob, such as go or *.yaml" matches={…name or any path includes q…} summary={…globs…} detail={(r) => <Markdown text={r.rule} />} … />`.
  Keep `data-built-in={name}` on the row (pass it through, for example `rowData?: (t) => Record<string,string>`, or
  set `data-item`; `BuiltInRulePicker.test.tsx` must pass unchanged, so check which attribute it reads first).

- [ ] **Step 3: Tests.** Not runnable locally (Global Constraints). Read `BuiltInRulePicker.test.tsx` line by line
  against the new code: every string and role it queries must still exist.

- [ ] **Step 4: Commit**
  ```bash
  git add web/src/CheckList.tsx web/src/CheckList.test.tsx web/src/BuiltInRulePicker.tsx
  git commit -m "refactor(web): move the built-in rules list into a generic CheckList"
  ```

### Task 2: Review setup: skills as a checklist, no rule sets, no warning

**Files:**
- Modify: `web/src/pages/ReviewSetup.tsx`
- Modify: `web/src/pages/AddRepository.tsx` (the warning, `emptyChoice`, the per-row button)
- Modify: `web/src/pages/AddRepository.test.tsx` (the `setupText` and `the review setup` tests, the 2 warning tests,
  the chips test)
- Modify: `docs/concepts/dashboard.md` (the Add repository paragraph, line ~219, and the maintainer line ~222)

**Interfaces:**
- Consumes: `CheckList`, `Noun` (Task 1).
- Produces (Task 3 uses them):
  ```ts
  export type Setup = { skills: string[] | null; builtInRules: string[] }; // ruleSets removed
  export const noSetup: Setup = { skills: null, builtInRules: [] };
  export function setupFields(s: Setup): Partial<Pick<SwitchOnBody, "skills" | "builtInRules">>;
  export function setupText(s: Setup): string; // "defaults" | "2 skills" | "2 skills, 3 built-in rules"
  export const noSkillsText = "Tick at least one skill in Review setup.";
  ```
  `skills: null` means "the default list". `ReviewSetup` stores `null` whenever the ticked names are exactly the
  default list (same names, any order), and otherwise the ticked names in the library's order.
- In `AddRepository`: `const noSkills = library.isSuccess && (setup.skills ?? defaultSkills).length === 0;`
  replaces `emptyChoice`. A library that can't be read never sets `noSkills`.

- [ ] **Step 1: Update the tests in `AddRepository.test.tsx`:**
  - `setupText`: `setupText(noSetup)` → `"defaults"`; `{ skills: ["a","b"], builtInRules: ["go"] }` →
    `"2 skills, 1 built-in rule"`; no rule-set case.
  - Replace `warns on Add repository when the default skill list is empty` and `doesn't warn…` with
    `it("never shows the no-default-skills warning", …)`: library with no default → no text
    `No default skills are set` and no link `Set default skills`.
  - `it("ticks the default skills and sends no skills field when they are unchanged", …)`: library `a` (default),
    `b` → checkbox `Skill a` checked, `Skill b` not; Switch on → body has no `skills` key.
  - `it("sends the ticked skills in the library's order", …)`: tick `b` → body `skills: ["a","b"]`.
  - `it("sends no skills field when the ticks are back to the default list", …)`: tick `b`, untick `b` → no `skills`.
  - `it("with no default skills it is open, nothing is ticked, and Switch on is off with the reason", …)`: section
    expanded, no skill checked, `Switch on <row>` disabled with `title` = `Tick at least one skill in Review setup.`;
    tick `a` → enabled.
  - `it("keeps Switch on usable when the skills can't be read, and sends no skills", …)`: `/api/skills` 500 →
    `The skills can't be read now. A repository you switch on gets the default skills.`; Switch on enabled; no
    `skills` key.
  - `it("does not show or read rule sets", …)`: no group `Rule sets`; no request to `/api/rule-sets`; Switch on body
    has no `ruleSets` key even when the rule-set library has a default.
  - Update `folded, shows the chosen setup as chips` and `is folded with the default lists as chips…`: no `Rules:`
    chip.
  - Delete `rule sets keep the library's order` and `Choose with nothing ticked shows Tick at least one. and disables
    Switch on` (replaced above). Update `sends the chosen skills, rule sets and built-in rules` to skills and
    built-in rules only.

- [ ] **Step 2: Implement.** In `ReviewSetup.tsx`: delete `ListChoice`, the rule-set query, the rule-set chips and
  row; render skills with `CheckList` (`noun = { one: "skill", many: "skills" }`, placeholder `Search skills`,
  `matches` on the name, `summary` = a `default` badge for `inDefaults`, no `detail`), with
  `selected = value.skills ?? defaultSkills`. Keep the open-when-no-defaults rule and the "can't be read" line.
  In `AddRepository.tsx`: delete the warning `Alert` and its imports; use `noSkills` for the per-row Switch on /
  Onboard button (`disabled`, and `title={noSkillsText}` when `noSkills`).

- [ ] **Step 3: Docs.** In `docs/concepts/dashboard.md`, Add repository paragraph: Review setup chooses the skills
  (a list like the built-in rules, default skills ticked; unchanged ticks follow the default list) and the
  built-in rules; no rule sets (the repository gets the default rule sets; change them on its Settings tab);
  `<setup>` reads `defaults` or e.g. `2 skills, 3 built-in rules`; delete the sentence about the warning and
  **Set default skills**; Switch on is off with `Tick at least one skill in Review setup.` when no skill is ticked.
  Line ~222: "**Onboard** can also choose the skills and built-in rules".

- [ ] **Step 4: Tests.** Not runnable locally. Check every query in the changed tests against the new markup.

- [ ] **Step 5: Commit**
  ```bash
  git add web/src/pages/ReviewSetup.tsx web/src/pages/AddRepository.tsx web/src/pages/AddRepository.test.tsx docs/concepts/dashboard.md
  git commit -m "feat(web): skills as a checklist on Add repository, no rule sets, no warning"
  ```

### Task 3: Switch on several repositories

**Files:**
- Modify: `web/src/pages/AddRepository.tsx`
- Modify: `web/src/pages/AddRepository.test.tsx` (new `describe("Add repository: several at once", …)`)
- Modify: `docs/concepts/dashboard.md`, `docs/upgrading.md`

**Interfaces:**
- Consumes: `Setup`, `setupFields`, `setupText`, `noSkillsText`, `noSkills` (Task 2).
- Inside `Picker` (not exported):
  - `selectable(r)`: true when the row's button would be `onboard` (`r.state === "off"` and, for a maintainer, no
    owner or an owner they maintain) and the row is not in `done`.
  - State: `selected: Set<string>` (by project), `rowError: Map<string, string>`, `group: { order: string[]; at: number;
    ok: number; failed: number; running: boolean } | null`. `pick()` (instance change) clears all 3.
  - `switchOn(inst, project, sent, team)`: the existing onboard branch of `mutationFn`, moved out so the per-row
    mutation and the group share it.
  - `runGroup()`: takes the instance, `team` and `setup` at the press; for each selected project **in list order,
    one at a time** (`await`), calls `switchOn`; on success adds it to `done` (as `onSuccess` does today),
    unticks it and drops its `rowError`; on failure keeps it ticked and sets `rowError` (404 →
    `The review bot can't reach this repository now.`, else the error's message). A failure never stops the loop.
    After the loop, invalidate the same queries as `onSuccess` once.

- [ ] **Step 1: Write the failing tests** (admin, instance with off rows `group/a`, `group/b`, `group/c`, default
  skill `a` in the library unless said):
  - `it("switches on the ticked rows one at a time with the setup at the press", …)`: tick `group/a`, `group/c` →
    `2 selected`, button `Switch on 2`; press → 2 POSTs in order a, c, each with the same body fields; rows show
    `Switched on · defaults`; bar `2 switched on`; the done rows have no checkbox.
  - `it("keeps a failed row ticked with its error, and the button retries only it", …)`: POST for `group/b` → 404;
    tick all 3, press → bar `2 switched on, 1 failed`; row b shows `The review bot can't reach this repository now.`
    and is still ticked; button `Switch on 1`; press → exactly 1 more POST, for `group/b`.
  - `it("says 0 switched on, 3 failed when every row fails", …)` (Review Focus 3).
  - `it("Select all shown ticks only the rows that can be switched on", …)`: Show `All` with one `on` and one
    `paused` row → `Select all shown` ticks only the off rows; count matches.
  - `it("is off with nothing selected, and with no skill ticked says why", …)`: no default skill → bar shows
    `Tick at least one skill in Review setup.`, button disabled even with rows ticked.
  - `it("shows Waiting and Switching on…, and turns every row button off, while a group runs", …)`: hold the first
    POST open (a deferred promise in the fake API); assert row a `Switching on…`, row b `Waiting`, bar
    `Switching on 1 of 2…`, every `Switch on <row>` button disabled; release it and assert the end state.
  - `it("a maintainer's bar says Onboard N and needs an owner team", …)`: maintainer of 2 teams, none chosen →
    `Onboard 1` disabled; choose a team → enabled; the POST body has `ownerTeam` (Review Focus 4).
  - `it("a new instance clears the selection, the row errors and the summary", …)` (Review Focus 5).

- [ ] **Step 2: Implement** in `AddRepository.tsx`: the state and functions above; a checkbox
  (`aria-label={`Select ${r.project}`}`) at the start of each selectable row; a bar between the count line and the
  list, shown when a row is selectable or `group` is set, with `Select all shown` (checked when every shown
  selectable row is selected), the status text (`Switching on <i> of <N>…` while running; else the summary
  `<X> switched on[, <Y> failed]` followed by ` · <N> selected` when both exist; else `<N> selected`), the reason
  `Tick at least one skill in Review setup.` when `noSkills` (also the button's `title`), and the button. While running, a row in the group
  shows `Switching on…` (current) or `Waiting` in place of its button, and every row button and the bulk button are
  disabled. A row with a `rowError` shows the error (text-bad, small) beside its button. The per-row button keeps
  its current behavior.

- [ ] **Step 3: Docs.** `docs/concepts/dashboard.md`: after the sentence about adding several in a row, describe the
  checkboxes, **Select all shown**, **Switch on N** (`Onboard N` for a maintainer), one at a time, each row's result,
  a failed row stays ticked so pressing again retries only the failed ones. `docs/upgrading.md`: an
  `## Unreleased` note at the top (if none exists yet): the Add repository page shows skills as a list with the
  default skills ticked, no longer shows rule sets or the no-default-skills warning, and switches on several
  repositories with **Switch on N**. No migration and no API change.

- [ ] **Step 4: Tests.** Not runnable locally. Check each query against the markup.

- [ ] **Step 5: Commit**
  ```bash
  git add web/src/pages/AddRepository.tsx web/src/pages/AddRepository.test.tsx docs/concepts/dashboard.md docs/upgrading.md
  git commit -m "feat(web): switch on several repositories from Add repository"
  ```
