# Security scan models: design

## Why

A security scan uses many tokens: one category can take more than 100 million. Today a repository with
no scan chain of its own scans on its **review** chain, so the scan runs on the first usable review
model, which is usually the strongest and most expensive one. A scan also never falls back during the
run, so that first model carries the whole cost.

Admins and teams need to set cheaper models for scans by default, apart from the review models. A
repository can still choose its own.

The pages also name models in different ways today ("Global chain", "Reviewers", a "Scan model" row
inside "Security scan"). That makes it hard to see which model runs.

## Goals

- **The same 2 cards on all 3 pages:** **Review models** and **Security scan models**, on the admin
  Settings page, the team page (Models tab) and the repository's Settings tab.
- A scan takes its models from the nearest level that has scan models of its own: the repository, then
  its owner team, then the admin's. Review models work as they do today.
- A folded card shows the models it uses, and a badge shows where they come from.
- An upgrade never stops a scan, and never changes which model a scan uses until someone saves scan
  models.

## Non-goals

- No change to how reviews pick a model.
- No fallback during a scan. A failed scan still ends partial or failed, and a person starts it again.
- No scan models in the Helm config (`llm:`). Scan models are set only on the dashboard.
- No change to the API paths of the review chains, so scripts keep working.

## Anti-goals

- A scan must never stop because nobody has saved scan models yet.
- A member must never see or use a model that the rules for that level do not allow today.

## Approaches

| | Approach | Trade-off |
|---|---|---|
| A | One admin-only default for scans | Small, but the team page has no scan card while the other 2 pages do. The owner found this confusing. |
| **B (picked)** | Scan models at the same 3 levels as review models, with the same card names everywhere | More cards and routes, but every page looks the same and teams that pay with their own key can set their own |
| C | A "cost tier" switch that maps each review model to a cheaper one | No new lists, but hidden rules about which model runs |

B was picked so that each page has the same 2 cards and the same rules.

## Design

### Where a scan takes its models

`chain.LoadScan` uses the first level that has a scan list with entries:

1. The repository's scan models (exists today).
2. Its owner team's scan models (new).
3. The admin's scan models (new).
4. Otherwise the review models in effect, exactly as today: the repository's review list, then the
   team's, then the global one.

Step 4 makes the upgrade safe. Once an admin saves scan models, step 4 is never reached. The entry is
then picked as today (`chain.Resolve`: key, marks, limits), and the quota checks do not change.

`LoadScan` sets `Scope` to the level the list came from (`repo`, `team` or `global`) and keeps
`SavedByAdmin` from the row, so `chain.Resolve` applies the team rules at run time as it does for a
review list of that level: a team list may run only the global models teams may use, the global list
any global model, and a repository list as today.

A level whose list has entries wins even when none of them can run (removed, no key, limits used up).
The scan then fails and does not try the next level. Its message (today `no model of the chain can
be used`) names the list, so a maintainer knows which card to fix: `No usable model in the security
scan models of <this repository | team <name> | the admin settings>. Check their keys and limits.`
When the list in use is the review models (step 4), it names those instead. This is
how a review list works too, and it keeps the cost in the hands of whoever saved the list.

### Storage

A migration (`0059`) lets `security_scan_chains` hold the 2 new scopes:

- `scope IN ('global', 'team', 'repo')`;
- `global`: no team, no instance, no project;
- `team`: a team, no instance or project, deleted with the team (`ON DELETE CASCADE` exists);
- `repo`: as today.

The unique index already covers all 3 scopes. `store.ChainScan` and `saveChainOf` work for any scope.
Removing a team model or a team already removes its entries from `ChainScan`. Removing a global model
leaves its entry in every list, as it does for review lists today, and `chain.Resolve` skips it as
`removed`.

**Rollback.** The previous release reads only `scope = 'repo'` scan rows (`LoadScan`,
`ResetScanChain`) and removes team entries by model, whatever the scope. So it runs on the migrated
database and ignores the new rows: its scans go back to today's models.

### Who may change them

The same rules as the review list at the same level:

| Level | Who saves | Which entries |
|---|---|---|
| Admin | admins | any global model, the Helm config ones too, in any order and none of them fixed |
| Team | the team's maintainers and admins | the team's own models and the global models teams may use |
| Repository | as today | as today |

### API

| Level | Routes | Empty list |
|---|---|---|
| Admin | `GET`, `PUT /api/admin/security/chain` (admin route) | `PUT` with no entries clears it: back to the review models |
| Team | `GET`, `PUT /api/teams/{id}/security/chain` | `PUT` with no entries clears it: the admin's scan models apply |
| Repository | `GET`, `PUT .../security/chain`, `POST .../security/chain/reset` (today) | 400 as today, reset clears it |

Who may read a list is who may read the review list at that level today: anyone who sees the
repository, any member of the team (and admins), and admins on the admin page. The repository and team
cards show the names of the list they use, as the review cards do today. The `GET` answers with the
existing `ChainView`. Its `source` says where the list comes from:
`repository`, `team`, `global`, or `chain` (the review models, step 4). With no list of its own, a
level shows the list it uses.

A change writes a `chain_changed` audit entry, as today, with detail `security scan global: <names>`,
`security scan team <name>: <names>` or `security scan: <names>` for a repository. A clear writes
`... : inherit`. `usedIn` labels a scan list `security scan (global)`, `security scan (team <name>)`
or `security scan (<instance>/<project>)`, so removing a model names it.

### The pages

Every page uses the same 2 card names. Under each title, one line: "Tried in order. If one fails or
hits its limit, the next one is used. A scan uses only the first usable one." (the last sentence on
the scan card only). The word "chain" does not appear on these pages.

```
Admin Settings                        Team > Models tab                 Repository > Settings tab
  Models        (the model list)        Models       (team keys)         ...
  Review models   claude-sonnet         Review models    default         Review models    default
  Security scan models                  Security scan models             Security scan models  team
       same as review models                 default  claude-haiku            claude-haiku
                                                                         Security scan  100 steps · 1h
```

- **Model list:** the card that lists the models and their keys is called **Models** today, on the
  admin Settings page and on the team's Models tab. It is renamed **Model list** on both, so no 2
  cards are named almost the same. The team tab itself stays **Models**.
- **Admin Settings:** "Global chain" is renamed **Review models**. A new **Security scan models**
  card follows it. Until an admin saves a list, the card shows the review models with the badge
  `same as review models`.
- **Team page, Models tab:** the team chain card is renamed **Review models**, and a new **Security
  scan models** card follows it.
- **Repository Settings:** "Reviewers" is renamed **Review models**. Reviewer 1 and reviewers 2 to 5
  stay inside it. A new **Security scan models** card follows it. The scan list moves out of the
  **Security scan** card, which keeps max steps, timeout and findings in reviews.
- **Folded summary:** the model names in order, joined by ` → `. The repository's Review models card
  adds the multi review state.
- **Badge:** `overridden here`, `team <name>`, `default` (the admin's) or `same as review models`.

## Tests

- chain: each step of the 4-step order, and a level with an empty list counts as none.
- store: a global and a team scan list are saved, read and cleared; deleting a team deletes its list.
- dashboard: rights per level (a team member who is not a maintainer gets 403; a non-admin gets 404 on
  the admin route), the `source` per level, the audit detail, an entry not allowed at that level is 400.
- engine: a scan uses the team's scan models over the admin's, and the review models when no level has
  scan models.
- engine: the failure message names the list in use, for each level.
- web: the 3 pages show both cards with the new names, the badge and the folded summary, and the
  **Model list** title.

## Docs

`docs/concepts/security-scan.md` (where a scan takes its models), `docs/concepts/dashboard.md` (the
card names), `docs/reference/http-routes.md` (the 2 new route pairs) and an `## Unreleased` note in
`docs/upgrading.md`: one migration, scans keep their models until someone saves scan models, and the
cards have new names.

## Decided with the owner

- No scan list anywhere: scans use the review models, as today.
- A list with entries wins even when none of its models can run; the scan fails, naming the list.
- Helm config models are free in the admin scan list: any position, or left out.
- Who edits a scan list is who edits the review list at that level.
- No scan models in the Helm config, and no separate token limit for scans.
- The scan page does not show which level its model came from.

## Left to the builder

- Go and TypeScript names, test names, and the exact migration SQL.
- Where the shared card for both lists lives in the web code.
- The `usedIn` label wording, if the existing labels read better.
