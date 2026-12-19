# Usage pages: token kinds, filters and a chart

## Why

The Usage pages do not scale and hide the numbers people look for:

- The 5 token kinds (input, cache read, cache write, output, reasoning) are only in the hover text of one cell.
- An installation with hundreds of repositories shows them all in one table, with no search, sort or pages. The daily table adds up to 91 more.
- The period is lost when a repository is opened from the list, and again on the way back.
- The first day of every period is cut, so its number is too low.
- On a repository's usage page, a click on a merge request title leaves for GitLab or GitHub. Nothing links to the repository.

## Goals

- See each token kind, and turn each one on or off for the whole page.
- Find one repository among 1,000 without scrolling.
- See the daily trend in one chart.
- Go from a usage row to the review page, the repository page, and GitLab or GitHub.
- A period that means the same on every page and always has complete days.
- Look at a past period, such as one month or one day, by its dates.
- See which model uses the most across all repositories.

## Non-goals

- Prices or cost in money.
- Usage by person.
- A time of day in the period, or a chart per hour. All tokens of a review count at the moment it finished, so hours would look more exact than they are.
- A team filter on the Repositories table. The team's own Usage tab has its total, chart and repositories.
- A click on a day that lists its repositories. The same day as first and last date gives that list.
- The period of the other pages (Overview, Reviews, Security scans, Skill results). They keep their rolling window.
- A database migration.

## Anti-goals

- A filtered number must never look like the full one. When a kind is off, the page says so next to the total.
- A cut list must never look complete.

## Approaches

| | What | Trade-off |
| --- | --- | --- |
| **1. Own SVG chart, filter in the browser (chosen)** | A small SVG component. The API already returns all 5 kinds for every row, so the browser adds up the kinds that are on. | No new dependency. We own the chart code. |
| 2. A chart library | Ready-made charts | A bigger bundle, and inline styles may break the Content Security Policy. |
| 3. Keep the `<progress>` bars | Least work | One bar cannot show 5 kinds. |

## The shared top

All three places (all repositories, one repository, a team's **Usage** tab) start with the same parts.

```text
Tokens 1.2B · 420 reviews
[Input 80M 7%] [Cache read 1B 86%] [Cache write 70M 6%] [Output 9M 1%] [Reasoning 4M <1%]
[ Tokens per day                                        Show as table ]
```

**Token kinds.** 5 buttons, each with its tokens and its share of all tokens.

- A click turns the kind on or off (`aria-pressed`). All are on at first. An off kind stays visible, muted, with its number.
- The last kind that is on cannot be turned off.
- With a kind off, the total reads `163M of 1.2B tokens · 4 of 5 kinds`, next to a **Show all** button.
- The Cache read button also shows its share of the prompt. This replaces the **Cached** column. When that column shows a dash today, this share does too.
- When skill runs did not report cache or reasoning, a line under the buttons says `cache and reasoning unknown for N skill runs`.

**What follows the filter:** the total, the chart, the table columns, each row's **Total**, the order when a table is sorted by Total, and the Wasted table.

**What does not:** the number of reviews, the split by global and team keys, the two medians, the list of costly reviews, and the download. The server sends the split, the medians and the costly reviews only as sums of all 5 kinds. On the page they carry the label `all token kinds`.

**Chart.** One stacked column for each day, in SVG, with one axis.

- The kinds stack in a fixed order, and each keeps its colour when others are off.
- A line above the chart shows the date, the total and each kind of the day under the pointer. It is a fixed line, not a floating box, so it needs no inline style.
- The chart is one Tab stop. Left and Right move between the days, and the line follows.
- The last day is marked `today so far`.
- **Show as table** swaps the chart for the exact numbers, newest day first.

**Colours**, as tokens in `index.css`:

| Kind | Token | Colour |
| --- | --- | --- |
| Input | `--chart-in` | `#257de0` |
| Cache read | `--chart-cache-read` | `#f2a600` |
| Cache write | `--chart-cache-write` | `#b85410` |
| Output | `--chart-out` | `#ee7fac` |
| Reasoning | `--chart-reasoning` | `#a0388c` |

Turning a kind off puts other colours side by side, so every pair must be easy to tell apart, also for colour-blind readers. This set passes that check. It has no red or green, which already mean failed and passed here. Some of the colours are light on white, so the numbers always stand beside them as text.

## Tables

Columns: the name, **Reviews** (or **Runs**), one column for each kind that is on, then **Total**.

- A **Sort by** row above the table has one button for Total, for each kind that is on, and for Reviews (or Runs). A click puts the biggest first, and a second click turns the order around. The button of the current order is marked.
- A click on a column head does the same, also for the name. Both show the same order.
- The first order is Total, biggest first. Turning off the kind the table is sorted by goes back to it.
- A table with more than 25 rows has pages of 25, with **Previous**, **Next** and `1-25 of 1,000`.
- The Repositories and Merge requests tables have a search. It matches a part of the repository path, or of the merge request's number or title, and ignores case. With no match it says `Nothing matches "<text>".`

## All repositories (`/admin/usage`)

3 tabs under the chart: **Repositories** (first), **Models** and **API clients**.

- **On global keys** and **On team keys** leave this table, because they push it off the screen. The repository's page shows the split.
- The link to a repository carries the period and the token kinds.
- A removed repository has no page, so its row keeps a download link.
- **Models** lists each model with its provider and runs, over all repositories and API clients, so it adds up to the total at the top.
- API clients keep their tenant lines, with the new columns. They have no search and no sort buttons. The biggest sum of the kinds that are on comes first.

## One repository (`/admin/usage/<instance>/<project>`)

- The header links to the repository's page, and to GitLab or GitHub (`Open in GitLab ↗`). The second link is left out when the address is unknown.
- The **Usage** breadcrumb carries the period and the token kinds.
- The key split is one line under the total.
- 4 tabs: **Merge requests** (first), **Skills**, **Models**, **Waste and cost**. The last holds today's Wasted and Cost per review cards.
- A merge request's number and title are one link to its review page. A separate ↗ goes to GitLab or GitHub. With no title, the link is the number.
- The **Models** cell shows the one model, or `2 models`. The names are in its hover text and accessible name.
- The table holds up to 1,000 merge requests (50 today). When there are more, it says `Only the 1,000 merge requests with the most tokens are listed.`

## The repository page (`/repos/<instance>/<project>`)

This page has no way to its usage, nor to GitLab or GitHub. Its header gets 2 links:

- **Usage**, for admins only, because only they can open the usage page.
- `Open in GitLab ↗` or `Open in GitHub ↗`, for everyone who can see the page. It is left out when the address is unknown.

Nothing else on this page changes. The review page does not change either: it already links to the repository page and to the merge request.

## A team's Usage tab

The same top, then 2 tabs: **Repositories** and **Models**. A repository still links to its repository page, because a maintainer cannot open the admin usage page. The note about reviews since v0.19.0 stays.

## The address

| Parameter | Holds | Left out when |
| --- | --- | --- |
| `days` | 7, 30 or 90 | 30, or when dates are set |
| `from`, `to` | The first and the last day, as `2026-12-01` | No dates are set |
| `kinds` | The kinds that are on: `in,cacheRead,cacheWrite,out,reasoning` | All are on |
| `view` | The tab under the chart | The first tab |
| `q`, `sort`, `page` | The table's search, order and page | Their first value |

- `view`, not `tab`: the team page already uses `tab` for its own tabs.
- An unknown value reads as the first value. `kinds` with no known kind reads as all.
- Another tab clears `q`, `sort` and `page`. A new search, order, period or set of kinds goes back to page 1.
- A page number past the end shows the last page.
- Links between the Usage pages carry the dates, as they carry `days`.

## The period

`Last N days` becomes today and the N-1 full days before it, from midnight UTC. Today the period starts at the current clock time N days ago. That cuts the first day and can give N+1 days.

- One helper gives the start and the end for all 4 routes: the overview, a repository, a team and the CSV.
- `daily` always holds N days, oldest first. A day with no usage is all zeros. When the whole period has no usage, the page says `No usage in this period.`

### Chosen dates

The period menu gets a 4th choice, **Custom dates**. It shows two date fields, **From** and **To**, filled with the period that was on the page.

- Both days count in full, from midnight to midnight UTC. One day is the same date twice.
- At most 90 days at once. The dates themselves can be older: usage is never pruned.
- The page loads the new period once both dates are right. Until then it keeps the old numbers and says what is wrong under the fields: `From must be on or before To.`, `To cannot be after today (UTC).` or `Choose at most 90 days.`
- The header says `1 Dec to 15 Dec 2026` in place of `the last 30 days`.
- `today so far` shows only when the last day is today.

In the API, `from` and `to` are dates as `YYYY-MM-DD`. One without the other, a date that is not real, `days` next to them, or a broken rule above is a 400 with a message that says which. `days` in the answer is the number of days in the period. The CSV takes them too, and its file name is then `pergent-usage-2026-12-01-to-2026-12-15.csv`.

## Server changes

No migration and no new route.

- `GET /api/repositories/{instance}/{project}/usage` gains:
  - `platform`: `gitlab` or `github`, for the link texts and the `!77` or `#77` of a merge request.
  - `reviews`: the reviews in the period. Security scans do not count, as everywhere.
  - `webURL`: the repository on GitLab or GitHub, or empty. It is built from the instance's address, as the link to a repository skill is.
  - `moreMergeRequests`: true when the list was cut at 1,000.
- `GET /api/repositories/{instance}/{project}` gains `webURL`, the same address as in the usage route.
- `GET /api/admin/usage` gains `models`, busiest first, in the shape the team route has.
- The 4 usage routes take `from` and `to`. Each usage query gets an end beside its start. The counts of reviews without a result read the creation time of a run, so the end applies there too.
- The period and the zero days change in the usage routes as above.
- `openapi.yaml` follows.

## Download

The **Download CSV** button becomes **Download result**, also on the row of a removed repository. The file does not change: a CSV with one row for each skill of each review, always with all 5 kinds. It follows the period, not the search or the token kinds.

## Small number change

Token counts of 1,000 million and more show as `2.5B`, not `2500M`. This is the shared formatter, so it applies on every page.

## Docs

- `docs/concepts/usage.md`: the new top, tables, tabs, period and button name.
- `docs/upgrading.md`: totals can differ a little from the release before, because the period starts at midnight UTC.

## Tests

- **Period (Go):** the start at 00:00:00, 12:00 and 23:59:59 UTC for 7, 30 and 90 days. `daily` has exactly N days, zeros included.
- **Dates (Go):** each 400. One day, 90 days and 91 days. A review at the last second of `to` counts, and one at midnight after it does not, in every list and in the CSV. A period older than 90 days works.
- **Repository route (Go):** `reviews` leaves out security scans. `webURL` is right for GitLab, GitHub and GitHub Enterprise Server. `moreMergeRequests` at exactly 1,000 and at 1,001.
- **Filter (web):** a kind turned off changes the total, the order, the columns and the chart. The last kind stays on. The `of 1.2B` text shows.
- **Repository page (web):** an admin sees the Usage link, a maintainer and a viewer do not. The GitLab link is left out with no address.
- **Links (web):** the period and the kinds survive opening a repository and going back. The title opens the review page.
- **Dates (web):** the fields start with the current period, a wrong pair keeps the old numbers, and the dates survive a reload and the links.
- **Tables (web):** search, the sort buttons and heads, pages, a page past the end, no match, and 1,000 rows.
- **Chart (web):** zero days, one day with usage, the arrow keys, the table view, and no `style` attribute in its markup.
- **By eye:** the 3 pages with sample data, on a desktop and on a phone width.

Database tests run on CI only.

## Left to the builder

File names, the component split, the chart's size, and how the old `UsageStats`, `UsageHead`, `UsageCells` and `DailyTable` go away. `TokenTable` and `TokensTotal` stay: the review and scan pages use them.
