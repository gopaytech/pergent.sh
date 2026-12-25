# Usage

See where the model tokens went on the admin **Usage** page (`/admin/usage`). It's for admins only: anyone else gets a 404.

## What the pages show

All 3 pages (all repositories, one repository, and a team's **Usage** tab) start the same way:

- The total of the tokens, with the number of reviews.
- One button for each token kind: **Input**, **Cache read**, **Cache write**, **Output** and **Reasoning**. Each shows its tokens and its share of all tokens. **Cache read** also shows its share of the prompt.
- A chart with one column for each day. **Show as table** swaps it for the exact numbers, newest day first.
- Tabs with the tables.

**All repositories** (`/admin/usage`) has 3 tabs:

- **Repositories**, busiest first, with a search. A removed repository has no page, so its row has a **Download result** link. The split by whose key paid is on the repository's own page.
- **Models**: each model with its provider and runs, over all repositories, API clients and Tests of knowledge base sources, so it adds up to the total at the top.
- **API clients**, busiest first, with a line for each of its tenants (the first 100, then `and N more tenants`). A tenant is whatever the caller sent, shown as text. Reviews with none are `(no tenant)`. The client's name opens its page. This tab has no search and no sort buttons. With a kind filter on, the tenants shown under a client are still the busiest by all kinds, so a hidden tenant can have more of the shown kinds.

The total at the top is the repositories, the clients and the [Tests of knowledge base sources](#knowledge-base-lookups), which is what the chart adds up to. The CSV is repositories only.

**One repository** (`/admin/usage/<instance>/<project>`) has a header with links to the repository's page and to GitLab or GitHub. The **Usage** breadcrumb keeps the period and the token kinds. One line under the total gives the split: `Tokens on global keys: 800k · on team keys: 300k (all token kinds)`. It has 4 tabs:

- **Merge requests**: up to 1,000, with a search. A number and title open the review page, and a separate arrow opens GitLab or GitHub. When there are more, the page says `Only the 1,000 merge requests with the most tokens are listed.`
- **Skills** and **Models**, with the model's provider.
- **Waste and cost**: what was wasted, and what a review costs.

A client's **Monthly token budget** is not this page's window: it is the tokens of the reviews asked for in the UTC month ([Limits](../setup/review-api.md#limits)). `GET /v1/client` shows what is used and left. Prometheus has the same numbers per client: [Metrics](metrics.md).

## The kind filter

A click on a kind button turns it on or off. All are on at first. The last kind that is on stays on. With a kind off, the total reads `163M of 1.2B tokens · 4 of 5 kinds`, next to a **Show all** button.

- **Follows the filter:** the total, the chart, the table columns, each row's **Total**, the order when a table is sorted by Total, and the Wasted table.
- **Does not follow it:** the number of reviews, the split by global and team keys, the two medians, the list of costly reviews, and the download. The server sends them only as sums of all 5 kinds. The page marks them `all token kinds`.

## Tables

- The columns are the name, **Reviews** (or **Runs**), one column for each kind that is on, and **Total**.
- A **Sort by** row has a button for Total, for each kind that is on, and for Reviews (or Runs). The first click puts the biggest first, and a second click turns the order around. A click on a column head does the same, also for the name, which sorts A to Z first.
- The first order is Total, biggest first. Turning off the kind a table is sorted by goes back to Total.
- A table with more than 25 rows has pages of 25, with **Previous**, **Next** and `1-25 of 1,000`.
- The Repositories and Merge requests tables have a search. It matches part of the path, or of the number or title, and ignores case. With no match it says `Nothing matches "<text>".`

## The period

The menu has **Last 7 days**, **Last 30 days**, **Last 90 days** and **Custom dates**. `Last N days` is today and the N-1 full days before it, from midnight UTC. The chart always has N days, and a day with no usage is zero. The last day is marked `today so far`.

**Custom dates** shows two fields, **From** and **To**, filled with the period that was on the page. Both days count in full, in UTC. One day is the same date twice. You can choose at most 90 days at once, but the dates can be old, because usage is never pruned. A date field changes with each part you type, so the page waits until you are done: you leave the field, press Enter, or stop typing for a moment. Then it loads the new period if both dates are right. If they are not, it keeps the old numbers and says what is wrong: `From must be on or before To.`, `To cannot be after today (UTC).` or `Choose at most 90 days.`

The period, the kinds, the tab, the search, the sort and the page are in the address, so a link keeps them. Links between the usage pages keep the period and the kinds. In the API, `from` and `to` are dates as `YYYY-MM-DD`. A wrong pair, or `days` next to them, gets a 400 that says why.

## How tokens are counted

Totals count all tokens: input, cache read, cache write, output and reasoning. Every total, ranking and median adds all 5 parts, with no weights.

- **Prompt** is input, cache read and cache write. **Output** is output and reasoning. **Total** is both.
- When skill runs did not report cache or reasoning, a line says `cache and reasoning unknown for N skill runs`. A [knowledge base](#knowledge-base-lookups) lookup counts as one skill run there, when its provider did not report all of its usage. The **Cache read** share shows a dash when there is no prompt, or when no run in the period reported cache.
- A review's run card shows 3 lines: Tokens, Prompt and Output.
- A review by a pergent that doesn't report cache and reasoning counts them as 0 in the total.
- Token counts of 1,000 million and more show as `2.5B`.

## Team usage

A team's page has a **Usage** tab. Only the team's maintainers and admins see it. A viewer of the team gets a 403 from `GET /api/teams/{id}/usage?days=N`, and anyone else a 404. `days` is 1 to 90 and the default is 30. The route takes `from` and `to` too.

- Its total also has the [Tests](#knowledge-base-lookups) of the team's own knowledge base sources.
- It has the same top, then 2 tabs: **Repositories** and **Models**. A repository links to its repository page, because a maintainer cannot open the admin usage page. The tab is `view` in the address, because the team page already uses `tab`.
- A review counts on the owner team the repository had **when the review was written**. If a repository moves to another team, its old rows stay on the old team.
- `Counts reviews since v0.19.0` shows when the period starts before the oldest review that has any owner team. Older reviews have no team, so they are not counted. It is checked over all teams, so a new team does not get the note just because it is new.

## Wasted tokens

| Figure | What it counts |
| --- | --- |
| Failed skills | The tokens of skills that failed. The skills that passed in the same review don't count. |
| Re-runs | `review`, `review failed` and the dashboard's buttons. Not waste: a re-run that worked did useful work. |
| No result | Reviews that left no result (timeout, out of memory, deleted Job). Their tokens are unknown. |
| Superseded | Reviews stopped by a newer push. Their tokens are unknown. |

A skill that failed in a re-run is in both of the first two figures, so don't add them together. A `start` of an untrusted author's change isn't a re-run. A failed review that a later re-run replaced still counts as no result.

## Cost per review

Each repository has two medians: one for full reviews and one for incremental reviews, which cover only what changed. A re-run of only the failed skills is in neither.

A review that used more than three times the median of its kind is listed, costliest first, up to 20.

## Multi review

A [multi review](multi-review.md) has one Job for each reviewer and one judge Job. The cost of a review is the total of all of them:

- **Per model.** Tokens are counted per model, as for a review that fell back: each model of each reviewer and of the judge has its own row.
- **Reviewers** count on the run that split the review. The judge counts on its own run.
- A review's page shows the whole cost: [Dashboard](dashboard.md).
- Member fallbacks are not in `pergent_model_fallback_total`.

## Security scans

A [security scan](security-scan.md)'s tokens count in every total on these pages, per model, under the skill `security-scan`, with the repository's own name. A scan is **not a review**: it is left out of the review and merge request counts, the wasted tokens and the cost per review. In the CSV a scan's row has the trigger `security_scan`, the verdict `security` and merge request `0`.

## Knowledge base lookups

Before a review, a model can look up docs in the [knowledge base](knowledge-base.md#tokens-quotas-and-limits). These tokens count in every total on these pages, under the skill `knowledge-lookup` and on the model that was used. A lookup is **not a review**: it is left out of the review counts, the wasted tokens and the cost per review.

- **A Test on a repository** counts in that repository, under the same skill.
- **A Test of a source** has no repository. A line under the total shows how much of it these Tests used: `Knowledge base tests: 12.3k of these tokens`. When a provider did not report all of its usage, it says `at least 12.3k of these tokens · some usage unknown for 2 tests`. The Test of a team's source also counts in that team's **Usage** tab.
- **In the CSV** a lookup has the trigger `knowledge_lookup`, an empty verdict and no findings. A Test on a repository has the merge request `0`. A Test of a source is not in the file.

## CSV export

The all repositories page and a repository's page have a **Download result** button: `GET /api/admin/usage.csv?days=N` (or `from` and `to`), with `instance` and `project` for one repository. The file follows the period, not the search or the token kinds, and always has all 5 kinds. With chosen dates its name is like `pergent-usage-2026-12-01-to-2026-12-15.csv`.

There's one row per skill per review, and one for each lookup, oldest first:

`reported_at`, `instance`, `repository`, `merge_request`, `trigger`, `incremental`, `model`, `skill`, `verdict`, `tokens_in`, `tokens_out`, `cache_read`, `cache_write`, `reasoning`, `findings`, `blocking`, `provider`, `source`, `tokens`

- Cache and reasoning cells are empty when the Job, or the provider of a lookup, didn't report them.
- `tokens` is the total of all 5 parts of that row. It is the last column, and `provider` and `source` were added before it, so the older columns keep their places. `provider` is empty for a review from before providers were recorded. `source` is `global` or `team`: whose key paid. See [Models](models.md).
- There are no titles, no other text a person wrote, and no dismissals. Dismissals are on [Skill results](skill-results.md).
- A cell a spreadsheet would read as a formula starts with `'`.
- The file stops at **200,000 rows**, with no mark that it was cut.
- The server allows 60 seconds to write the response, so a very large export can be cut short. Narrow the period, or export one repository.

## Good to know

- **Removed repositories** keep their usage, marked `removed`. They have no page of their own, but their row has a **Download result** link.
- **The review page** still shows a review's own tokens to anyone who can see that review. A `review failed` re-run shows only the skills it ran.
- **Backup models.** A review attempt dropped for the next entry of its [review models](models.md#attempts) keeps its tokens here, on the entry that used them. On these pages each attempt counts as a review of its own.
- **Global and team keys.** `GET /api/admin/usage` gives each repository's tokens (all 5 parts) on global keys as `globalTokens` and on teams' own keys as `teamTokens`, and a repository's usage route gives the same two. The instance's [token quota](token-quota.md) counts `globalTokens` only. The API clients have no split: their reviews always run on global keys.
- **Usage is never pruned.**
