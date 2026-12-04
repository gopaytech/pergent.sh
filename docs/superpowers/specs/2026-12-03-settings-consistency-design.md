# Settings consistency: design

## Why

The same setting lives at up to 3 levels: global (the admin Settings page), team (the team's Models
tab) and repository (its Settings tab). A lower level replaces the one above it. Today each page has
its own card order, its own card style and its own words, so nobody can see that 3 cards are one
setting at 3 levels. Examples from the pages:

- The top level is called `global`, `default`, `instance` and `Settings`.
- The word `default` means 3 different things: a value not set here, the default model, and the top level.
- Going back to the level above is `Clear`, `Inherit again`, or "save it with no entries".
- Security scan settings are split: a card that holds only the admin switch, a `Security scan` card
  with the repository limits, and `Security scan models` on every page.
- Admin draws its own fold cards, so the shared `Security scan models` card is out of line there.

## Goals

- One word per concept on all 3 pages (see Words).
- A setting that exists at more than one level has the same card, with the same name and rows, in
  the same place, and one badge that says where its value comes from.
- One card style (`Fold.tsx` `FoldCard`) on all 3 pages.

## Non-goals

- No API shape, data or review logic change: paths, JSON fields and stored values stay. Only text
  the server sends to people changes (see Server text).
- Settings that exist at one level only (comment footer, pending reviews, members, usage, CI jobs)
  keep their place. Only their words change.
- The Security tab, the scan pages and the other team tabs do not change.

## Anti-goals

- No user-visible text and no screen-reader label says "chain", on the pages or in the server's
  messages they show.
- A setting must never look set at a level where it is not.

## Approaches

| | Approach | Trade-off |
|---|---|---|
| A | Words only | Smallest. The pages still look different. |
| **B (picked)** | Words, and shared cards for settings at more than one level | Fixes the scan cards and the names without rebuilding pages that work. |
| C | One settings page drawn at 3 levels, with greyed rows | Most consistent, most work, many greyed rows on the team page. |

For the scan settings, **one Security scan card** per level was picked over a pair of cards
(models, then settings), so admin has no card that holds only a switch. For the repository
settings, **the same cards on admin and repository** was picked over one admin card with sub-headings.

## Words

| Concept | Word |
|---|---|
| The top level | **global**. The admin page title, the sidebar item and the admin home tile become **Global settings**; the URL `/admin/settings` stays. `instance` stays only where it means one GitLab or GitHub instance (its trust mode, its token limit). |
| Where a value comes from | One badge per **setting**: `set here`, `team <name>`, `global` or `config file`. It replaces `default`, `overridden here`, `from the config file`, `managed by config`, `From config:` and `the config says`. See Badges. |
| `default` | Only the default model (`Set as default`, the `default` badge in Model list). |
| Model cards | **Model list** (the models and keys), **Review models**, **Security scan** (with its models inside). |
| Items of a model card | **models**, never list, entry or chain, also in screen-reader labels. `Make a team list` becomes `Set team models`. |
| Back to the level above | **Clear** on the team and repository model cards and on the global scan models, with a confirm that names what applies next. The team's Review models get the Clear button they lack. `Inherit again` goes. The global Review models have no Clear: nothing is above them, and an empty list stops reviews. A global value saved over the config file: `Use config file value` per row. The repository's `Reset to defaults` becomes **Clear all settings**, in the same place; the global page has none. |
| Tokens | 2 words for 2 things. **Quota** is the monthly budget of a repository or an instance (the config key `monthly_token_quota`): the repository field stays `Monthly token quota`, placeholder `no quota`, help "Empty: only the instance's quota applies." **Limit** is the monthly cap on a model or a team: `Monthly token limit`, placeholder `no limit`. The re-run caps keep their name: they count runs, not tokens. |
| Steps and time | `Timeout (seconds)` and `Max steps` in Review Job; `Timeout (minutes)`, `Max steps, main agent` and `Max steps, each sub-agent` in Security scan. Each keeps its unit and its stored values. |
| Empty field help | "Empty: the global value." On the global page: "Empty: the config file value." |
| Shared card names | **Skills** and **Rule sets** on both admin and repository (not `Default skills`, not `Skills used for this repository`). |

Small fixes: the admin sentence "A team may use only the models with teams may use on." becomes
"Teams can use only the models where **Teams may use it** is on." Both empty model lists say
"No models yet."

## Badges

- A card that holds one setting shows its badge on the title. A card with many settings (Reviews,
  Review Job) shows a badge on each row, so a row that is set here never makes an inherited row
  look set.
- Repository: `set here` or `global`. The API only says whether a value is set here, so a value
  that the global level takes from the config file also reads `global`. A repository listed in
  the config file shows `config file` on every row.
- Global: `set here` or `config file`.
- Model cards: `set here`, `team <name>` or `global` on the card. A scan that falls back to the
  review models shows `same as review models`, the one badge outside the 4.
- Inside a model list, a model that comes from the config file keeps a `config file` badge, because
  it can't be moved or removed.

## Server text

Every text the server sends that the dashboard, a review comment or a commit status shows to
people drops "chain": the `usedIn` labels ("global chain" becomes "global review models"), the
error messages (`msgGlobalChainFull`, `msgChainTooLong`, `msgEmptyRepoChain`, `msgModelInChain`,
`msgTeamWrite`, the scan `TeamLimitFormat` and the "no model of the chain" failures) and the audit
details. Paths (`.../chain`), JSON fields, the `source` value `chain`, the audit action ID
`chain_changed`, metric help, logs, Go names and the API reference (`openapi.yaml`,
`docs/reference/http-routes.md`) keep the word. The Go tests that match these texts change with them.

## Layout

Every page uses `FoldCard`. The first card starts open and the rest start folded; team cards fold
too. Each page shows, in this order, only the cards of its level:

| Card | Global | Team › Models | Repository › Settings |
|---|---|---|---|
| Reviews | ✓ | | ✓ |
| CI jobs | | | ✓ |
| Linked repositories | ✓ | | ✓ |
| Comment layout | ✓ | | ✓ |
| Skills | ✓ | | ✓ |
| Rule sets | ✓ | | ✓ |
| Built-in rules | | | ✓ |
| Skills in the repository | | | ✓ |
| Review Job | ✓ | | ✓ |
| Comment footer | ✓ | | |
| Model list | ✓ | ✓ | |
| Review models | ✓ | ✓ | ✓ |
| Security scan | ✓ | ✓ | ✓ |
| Teams, Remove repository | | | ✓ |

**The admin Repository defaults card is split.** Each of its rows moves to the card that holds the
same setting on the repository page, with the same row name and help:

- **Reviews:** approve clean reviews, the 2 status settings, review drafts, inline findings, who
  uses commands, incremental reviews, learn from dismissals, quiet reviews.
- **Linked repositories:** the on/off default.
- **Comment layout, Skills, Rule sets:** as named.
- **Review Job:** timeout, max steps, memory limit, the 2 re-run caps.

**The Security scan card** holds, in this order:

- Global: the switch (`Allow scans`, with the help "Turning this off fails the queued scans;
  running scans finish."), then the models. Folded: `On · <models>` or `Off`.
- Team: the models.
- Repository: the models, then max steps, timeout and "Use security findings in reviews".

**Saving:**

- The repository setting cards (Reviews to Review Job) share the sticky Save / Discard bar, on the
  global page as on the repository page, and both pages ask before you leave with unsaved changes
  (`useUnsavedGuard`). `Save defaults` goes.
- Each model card keeps its own Save, and its Clear where it has one.
- The repository Review models Clear resets reviewer 1 only, as today. Its confirm names what
  stays: "Reviewer 1 then uses the team's models. Reviewers 2 to 5 and the judge stay." 
- The global scan switch saves on click. Turning it off asks first, because it fails the queued
  scans; turning it on does not ask. The repository scan limits keep their own Save inside the card.

**Adding a model:** on the global and team pages, **Add model** in the Model list header opens the
form inside the card. The team's separate "Add a model" card goes.

## Tests

- Web tests move to the new labels.
- Each page: one test for its card order and its source badges.
- New behavior: the team Review models Clear; the global switch saving on click and its confirm; the
  global sticky Save / Discard bar; Add model in the team Model list.
- One test that no visible text or `aria-label` on the 3 pages contains "chain".
- Go tests change only where they match a server text above. The full test run is on CI only.

## Docs

The docs drop "chain" from their text; a heading that other pages link to keeps its anchor ID.
`docs/concepts/dashboard.md` (card names, order and badges), `docs/concepts/security-scan.md` (one
Security scan card), `docs/concepts/models.md` where it names cards, and an `## Unreleased` note in
`docs/upgrading.md`: page and card names changed and where each old card went; no API or data
change.

## Risks

- A large web diff: the plan splits it into small tasks (words, card style, the admin split, the
  Security scan card, the team page), each reviewed, shipped as one PR.
- No data or API change, so a rollback is a revert.
- People who know "Repository defaults" or "Security scans" look for them: the upgrading note and
  the dashboard doc say where each went.

## Decided with the owner

- Approach B; one Security scan card per level; the admin defaults split into the repository's cards.
- The top level is **global**.
- The server's texts drop "chain" too (Go strings and their tests change).
- The repository Review models Clear resets reviewer 1 only; reviewers 2 to 5 and the judge stay.
- Quota (repository or instance budget) and limit (model or team cap) stay 2 words.
- Inherited repository values read `global`; no Clear on the global Review models; `Clear all
  settings` replaces `Reset to defaults`, and the global page has none.
- The global page gets the sticky Save / Discard bar and the unsaved changes guard.
- Timeouts keep their units. The team tab stays **Models**.
- The audit action ID `chain_changed` and the API reference keep "chain"; the docs text drops it.
- One PR from small reviewed tasks; a minor release only when the owner asks.

## Calls made in the design

- Badges per setting, not per card.
- `same as review models` stays for the scan fallback.
- Config file models keep a `config file` badge inside a list.

## Left to the builder

- Component and test names, and where shared rows live in the web code.
- The exact confirm texts, within the words above.
- Whether the global page reuses the repository page's row components or shares new ones.
