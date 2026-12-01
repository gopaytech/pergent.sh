# Add repository: a skills list, no rule sets, and Switch on for several repositories

## Why

The Add repository page (v0.30.0) is hard to use in 4 ways:

- The skills choice is a radio (**Default list** or **Choose**) plus a row of checkboxes that wraps. With
  **Choose** and nothing ticked, every **Switch on** button is grey, and the only hint is "Tick at least one." far
  above the list.
- The page shows a warning when no default skills are set. Once skills are on the page itself, the warning only
  adds noise.
- **Rule sets** and **Built-in rules** sit next to each other. People do not know which one to use.
- A person who wants to switch on 10 repositories presses 10 buttons, one after another.

## Goals

1. Skills are one vertical list in the same style as the Built-in rules list. Default skills start ticked.
2. The "No default skills are set" warning is gone.
3. The page does not show rule sets. Only built-in rules are offered.
4. A person can tick several repositories and switch them all on with one button.

## Non-goals

- No server change. `POST /api/repositories` stays as it is, and so do its fields.
- No change to the repository's Settings tab. Rule sets stay there.
- No change to Claim and Resume. They stay one button per row.

## Anti-goals

- A repository is never switched on from this page with no skills. It would not be reviewed, and nothing would
  tell the person.
- A failure on one repository in a group does not stop the others, and it is never hidden.

## Approaches

Skills list:

| | How | Trade-off |
|---|---|---|
| **A. Built-in rules style (chosen)** | Search, `n of m enabled`, **Select none**, ticked ones on top, a `default` tag | Matches the list below it and works for a large library. The shared list code moves out of `BuiltInRulePicker`. |
| B. A plain vertical checklist | One checkbox per line | Smallest change. Looks different from Built-in rules and gets long. |
| C. A multi-select dropdown with chips | A combobox | Compact. Hides the skills, and the project has no such component. |

Several repositories:

| | How | Trade-off |
|---|---|---|
| **A. Checkboxes and one button, one request per repository (chosen)** | The page sends the requests one at a time | No server change. Each row has its own result. |
| B. A bulk API | One request for the whole group | Faster. A new endpoint, with its own rules for a partial failure. |

The user chose A for both.

## Design

### 1. Skills (step 2, Review setup)

```
Skills                           2 of 8 enabled   [Select none]
[ Search skills                                              ]
[x] code-review                  default
[x] skill-b                      default
[ ] skill-c
...
```

- The list has every skill in the library, in the library's order, with ticked ones on top, as Built-in rules
  does. A default skill has a `default` tag.
- At first the default skills are ticked. With no default skills, nothing is ticked.
- What a Switch on sends: when the ticked skills are exactly the default list, no `skills` field is sent, so the
  repository follows the default list when it changes later. Otherwise `skills` is the ticked names, in the
  library's order.
- With nothing ticked, **Switch on** is off. The reason shows beside the bulk button, and as the button's title:
  `Tick at least one skill in Review setup.` (anti-goal 1).
- When the skill library cannot be read, the line `The skills can't be read now. A repository you switch on gets
  the default skills.` stays, and no `skills` field is sent.
- Review setup starts open when no default skills are set, because a skill must be ticked first. Otherwise it
  starts folded.
- Folded, the chips show the ticked skills and the chosen built-in rules. There is no rule-set chip.

### 2. The warning

The `No default skills are set…` alert and its **Set default skills** button are removed from the page.

### 3. Rule sets

- The Rule sets row is removed from Review setup, and the page no longer reads `/api/rule-sets`.
- Switch on never sends `ruleSets`. The server gives a new repository the default rule set list, as it does
  today when the field is absent. The repository's Settings tab can change it later.
- `setupText` no longer counts rule sets. The row reads, for example, `Switched on · 2 skills, 3 built-in rules`,
  or `Switched on · defaults`.

### 4. Several repositories (step 3, Pick repositories)

```
[ ] Select all shown          3 selected   [Switch on 3]
[x] group / app-a                            [Switch on]
[x] group / app-b                            [Switch on]
[ ] group / app-c                            [Switch on]
```

- A row whose button is **Switch on** (admin) or **Onboard** (maintainer) has a checkbox. Rows with Claim, Resume
  or only a badge have none.
- A bar above the list has **Select all shown** (ticks every row with a checkbox among the rows shown), the count
  `N selected`, and the button **Switch on N** (`Onboard N` for a maintainer). The button is off with 0 selected,
  with no skills ticked, or while it runs. For a maintainer, it is also off with no owner team, as the row
  button is.
- Pressing it sends one `POST /api/repositories` per selected row, **one at a time**, with the instance, owner
  team and setup as they were when it was pressed. The bar shows `Switching on 2 of 5…`.
- Each row shows its own result as soon as it has one: `Switched on · <setup> · Open`, as today, or the error on
  that row, such as `The review bot can't reach this repository now.` for a 404. A failed row stays ticked, so
  pressing the button again retries only the failed rows. A done row is unticked and has no checkbox.
- A failure does not stop the rest. At the end the bar says `4 switched on, 1 failed`.
- The per-row button stays, for one repository. While a group runs, every row button is off.
- Changing the instance clears the selection, as it already clears the done rows.

## Docs

- `docs/concepts/dashboard.md`: the Add repository paragraph (skills list, no rule sets, no warning, the bulk
  bar).
- `docs/upgrading.md`: a short `## Unreleased` note.

## Left to the builder

- Where the shared list code lives (a generic checklist used by `BuiltInRulePicker` and the skills list), so long
  as Built-in rules looks and behaves as it does now.
- Test names and cases, following `AddRepository.test.tsx` and `BuiltInRulePicker.test.tsx`.

## Delivery

One pergent.sh PR. pergent does not change. No release until the user asks.
