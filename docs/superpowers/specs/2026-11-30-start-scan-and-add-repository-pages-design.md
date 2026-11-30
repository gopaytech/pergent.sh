# Start scan page and Add repository page

## Why

- **Start scan** is a dialog with 18 checkboxes, a mode choice and facts. It is too tall and crowded for a dialog.
- **Add repository** is a card on top of the Repositories list. Managing the repositories you have and finding
  new ones to switch on are two jobs on one page.
- A repository switched on with no default skills set gets no skills and is not reviewed. The person who switches
  it on has to go to the Settings tab after. They should be able to choose skills and rules at Switch on.

## Goals

1. Start scan is a page of its own on the repository's Security tab.
2. Add repository is a page of its own, `/repos/add`. `/repos` is the list only.
3. On the Add repository page, the person may choose skills, rule sets and built-in rules (optional). Switch on
   saves them in the same call.

## Non-goals

- No change to what a scan does, or to the start API body.
- No choice of the repository's own `.pergent/skills` at Switch on. They can be read only after the repository is
  on. They stay on the Settings tab.
- No other settings at Switch on (approve, CI jobs, quotas, ...).
- Claim and Resume do not take the chosen skills and rules. They keep the repository's own settings.

## Anti-goals

- A repository is never on with half its setup. A bad skill or rule set name refuses the whole Switch on.
- A maintainer cannot set, through Switch on, a setting the Settings tab would refuse them.

## Approaches (skills and rules at Switch on)

| | How | Trade-off |
|---|---|---|
| **A. One call (chosen)** | `POST /api/repositories` takes the 3 lists and saves them with the row | Atomic; a server change in `switchOn` |
| B. Two calls | The page switches on, then `PUT .../settings` | No server change; a failed 2nd call leaves the repository on with the defaults, and an MR opened between the 2 calls is reviewed with them |

The user chose A.

## Design

### 1. Start scan page

- Address: `?tab=security&start=1`, the same pattern as `&scan=<id>` and `&finding=N`. It takes the place of the
  tab's summary. A finding or a scan in the address wins over `start`.
- **Start scan** on the summary is a link to it (still disabled with the same reasons: running, `startOff`,
  paused, not `canStart`). A person who is not a maintainer or admin, or who opens it while a scan runs, sees the
  reason and no form.
- Layout:
  ```
  ← Security
  Start a security scan
  The scan reads the default branch and runs as a Job.
  [What it uses]   model · steps (main, sub-agents) · timeout · last scan cost
  [Categories]     None ticked: a full scan.
                   Core classes | Domains   (2 columns on wide screens; "Select all" / "Clear" per group)
  [Mode]           ( ) Continue from scan #N   ( ) Fresh
                                              [Cancel] [Start scan]
  ```
- Defaults and rules are the same as the dialog today: nothing ticked; Continue is the default when
  `start.defaultMode` is `continue` and `continueFrom` is set; with `scopeOff` set, the page shows that line and
  Start sends a full Fresh scan.
- After a start (202, body `{scan}`), go to `?tab=security&scan=<scan.id>`. A 409 shows the error on the page
  with a link to the running scan.
- Cancel goes back to `?tab=security`.
- "Select all" ticks the group's keys and sends them: all 18 ticked is a scoped scan of 18 keys. A full scan is
  still none ticked.
- The page shows the reason and a link back, with no form, when the person may not start (not a maintainer or
  admin, a scan queued or running, the repository paused, `startOff`, not `canStart`).

### 2. Add repository page

- Route `repos/add` (static, ranks above `repos/:instance/*`). `/repos?add=1` redirects to `/repos/add`, keeping
  `team`. A team page's **+ Add repository** links to `/repos/add?team=<id>`.
- `/repos` keeps the list, the no-owner warning and **+ Add repository**, now a link.
- The page: back link to Repositories, header "Add repository", then the Picker as it is today (default-skills
  warning, Instance, Owner team, search, rows, Load more), plus section 3.
- **Switch on** stays on the page. The row changes to `Switched on · <setup> · Open` (link to the repository),
  where `<setup>` is `defaults` or what was sent, for example `2 skills, 1 rule set`. Claim and Resume stay on the
  page too, with `Claimed · Open` and `Resumed · Open`. The person can switch on several repositories in a row.
- No sidebar item: the way in is **+ Add repository** on Repositories and on a team page.

### 3. Review setup (optional)

A section on the Add repository page, between Owner team and the search. It applies to every Switch on from the
page, like Instance and Owner team.

```
Review setup (optional)
Skills       (•) Default list (a, b)   ( ) Choose: [x] a [ ] b [ ] c
Rule sets    (•) Default list (x)      ( ) Choose: [ ] x [ ] y
Built-in rules  [ ] r1  [ ] r2 ...
```

- Data: `GET /api/skills`, `GET /api/rule-sets` and `GET /api/built-in-rules`, the same reads the Settings tab uses.
- When nothing differs from the defaults, Switch on sends no setup fields: the request is the same as today.
- Rule sets keep the library's order. The order is changed later on the Settings tab.
- Built-in rules show the `builtInRulesOff` line when the server gives one, the same as the Settings tab.
- With no default skills set, the section is open, and the "No default skills are set" warning shows until skills
  are chosen. It comes back when skills go back to "Default list". With default skills set, the section is folded
  with one line, for example `Default: 3 skills, 1 rule set`.

### 4. Server: `POST /api/repositories`

- New optional body fields: `skills` (`string[] | null`), `ruleSets` (`string[] | null`), `builtInRules`
  (`string[]`). An absent field leaves the setting as it is (null default list on a new row).
- Validation is the same code the Settings PUT uses for these 3 keys (`parseSettings` path), run **before** the
  platform call and any write. An unknown name is 400 with the same message as the Settings tab.
- The values are saved in the same transaction as the new or resumed row. If the save fails, the repository is not
  switched on.
- A maintainer may send all 3 (the Settings tab allows a maintainer all 3).
- `skills` also runs the Settings tab's `checkSkillBudget`: a list too big for a review refuses the Switch on
  with the same message.
- On an admin's Switch on that resumes a paused repository, the fields sent replace its old values. Fields not
  sent keep them.
- The `repository_on` and `repository_resumed` audit entries name the setup when one was sent.
- `openapi.yaml` and the onboarding docs describe the 3 fields.

## Delivery

One pergent.sh PR. pergent does not change. No release until the user asks (it would be 0.29.0).

## Left to the builder

- Component split (`StartScanPage.tsx`, `AddRepository.tsx`, a shared setup picker with `RepositorySettings.tsx`
  if it fits without bending either).
- How the store saves the 3 lists with the row (extend `DashboardRepo` insert/resume, or one transaction around
  both).
- Test names and cases, following the existing page and handler tests.
