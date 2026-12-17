# Usage Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The 3 Usage pages show each token kind, filter the whole page by kind, draw one daily chart, and find one repository among 1,000 without scrolling.

**Architecture:** The server changes only the period, the zero days and 4 new fields of the repository route. The browser adds up the kinds that are on, from the 5 counts every row already has. One hook owns every choice in the address, and 3 shared parts (top, chart, table) make up all 3 pages.

**Tech Stack:** Go (net/http, pgx), React 18, react-router, TanStack Query, Tailwind with the shadcn tokens, Vitest.

**Spec:** `docs/superpowers/specs/2026-12-17-usage-redesign-design.md`

## Global Constraints

- No new dependency, no migration, no new route.
- The Content Security Policy does not change. No `style` attribute in the markup of these pages.
- Token kinds, in this order everywhere: `in`, `cacheRead`, `cacheWrite`, `out`, `reasoning`. Labels: `Input`, `Cache read`, `Cache write`, `Output`, `Reasoning`.
- Colours: `--chart-in: #257de0`, `--chart-cache-read: #f2a600`, `--chart-cache-write: #b85410`, `--chart-out: #ee7fac`, `--chart-reasoning: #a0388c`.
- `Last N days` is today and the N-1 full days before it, from midnight UTC.
- 25 rows a page. At most 1,000 merge requests.
- A number that does not follow the kind filter carries the label `all token kinds`.
- `TokenTable`, `TokensTotal`, `partsText`, `cachedPercent`, `num` and `usageTable` keep working: other pages import them.
- Titles, names and tenants are text only, never HTML. External addresses go through `ExternalLink`.
- Tests: `go test` only with exact `-run` names. Web: `npx vitest run <changed test files>`, then `npm run typecheck` and `npm run lint`. Never a full run on this machine. Never `npm ci` or `npm install`: clone `web/node_modules` with `cp -Rc` from a worktree whose `package-lock.json` is the same. Never start or stop Postgres. Database tests skip here and run on CI.
- Public repository: examples use `acme/...` and `example.com`. No real usage numbers, private names, emails or local paths.
- Docs pass the prose check (the controller gives the command). Easy English, no em dashes.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. The table is sorted by Cache read and the reader turns Cache read off: the order falls back to Total, biggest first. Test in Task 4.
2. A shared link has `page=40`, but the period now has 3 pages: the last page shows, not an empty table. Test in Task 4.
3. A period with no usage at all: no `NaN`, no division by zero, and the text `No usage in this period.` Test in Tasks 3 and 5.
4. A search with characters such as `(` or `\`: matched as plain text. Test in Task 6.
5. A merge request with no title, or with no safe address: the number is still a link to the review page, and there is no empty ↗ link. Test in Task 8.

---

### Task 1: The period starts at midnight, and every day is there

**Files:**
- Modify: `internal/dashboard/api_usage.go`, `openapi.yaml`
- Test: `internal/dashboard/api_usage_test.go`

**Interfaces:**
- Produces:
  - `func usageSince(now time.Time, days int) time.Time`: midnight UTC of the day `days-1` days before `now`'s UTC day.
  - `func usageDays(rows []store.DayUsage, since time.Time, days int) []UsageDayView`: exactly `days` entries from `since`, oldest first. A day with no row has zero tokens. Replaces `usageDays(days)`.

- [ ] **Step 1: Write the failing tests.**

```go
func TestUsageSince(t *testing.T) {
	for _, clock := range []string{"2026-10-31T00:00:00Z", "2026-10-31T12:00:00Z", "2026-10-31T23:59:59Z", "2026-11-01T06:59:59+07:00"} {
		now, _ := time.Parse(time.RFC3339, clock)
		for days, want := range map[int]string{1: "2026-10-31", 7: "2026-10-25", 30: "2026-10-02", 90: "2026-08-03"} {
			if got := usageSince(now, days).Format(time.RFC3339); got != want+"T00:00:00Z" {
				t.Errorf("usageSince(%s, %d) = %s, want midnight of %s", clock, days, got, want)
			}
		}
	}
}
```

  - `TestUsageDaysFillsEmptyDays`: rows on 2026-10-25 and 2026-10-31 with `since` 2026-10-25 and 7 days give 7 entries, `2026-10-25` first, `2026-10-31` last, and `Tokens == UsageTokensView{}` for the 5 between. With no rows it gives 7 zero entries.
  - Change the tests that count days: `len(Daily)` is 30 in `TestUsageOverviewForAdmins`, `TestUsageOfARepository` and `TestTeamUsageAccess`, and the days with tokens are the 2 they had. `TestUsageOverviewIsEmptyWithNoUsage` and `TestUsageOfARepositoryWithNone` no longer want `"daily":[]`. They want 30 zero days.
  - `TestUsagePeriodKeepsTheWholeFirstDay` (database): the clock is 2026-10-31 09:00 UTC. A run at 2026-10-25 00:00:00 UTC is in `?days=7` of the overview, the repository route and the CSV. A run at 2026-10-24 23:59:59 UTC is in none.

- [ ] **Step 2:** `go test ./internal/dashboard -run 'TestUsageSince$|TestUsageDaysFillsEmptyDays$'` gives FAIL (undefined).
- [ ] **Step 3: Implement.** Use `usageSince(d.now(), days)` in `usageOverview`, `teamUsage`, `repositoryUsage` and `usageCSV`. The repository with no stored project ID also answers with its zero days. Leave the other callers of `parseDays` alone.
- [ ] **Step 4:** In `openapi.yaml`, the usage routes say that the period is today and the full days before it in UTC, and that `daily` holds every day, zeros included.
- [ ] **Step 5:** The command of step 2 gives PASS. `go vet ./internal/dashboard` gives no output.
- [ ] **Step 6:** Commit `fix(usage): start the period at midnight UTC`.

### Task 2: The repository route says more

**Files:**
- Modify: `internal/dashboard/api_usage.go`, `internal/dashboard/api_read.go`, `internal/dashboard/view.go`, `internal/store/usage.go`, `openapi.yaml`
- Test: `internal/dashboard/api_usage_test.go`, `internal/dashboard/api_read_test.go`, `internal/store/usage_test.go`

**Interfaces:**
- Produces:
  - `UsageRepositoryView` gains `Platform string` (`platform`, `gitlab` or `github`, from the same source as the repository page's view), `Reviews int64` (`reviews`), `WebURL string` (`webURL`) and `MoreMergeRequests bool` (`moreMergeRequests`).
  - `func (s *Store) UsageReviews(ctx context.Context, instance string, projectID int64, since time.Time) (int64, error)`: distinct runs, security scans left out (`notScanSQL`).
  - `func repoWebURL(inst instances.Instance, project string) string`: `""` when the address is unknown or not http(s). `repoSkillURL` builds on it.
  - `usageMRLimit = 1000`, and `func cutMRs(mrs []store.MRUsage, limit int) ([]store.MRUsage, bool)`.

- [ ] **Step 1: Write the failing tests.**
  - `TestRepoWebURL`, with the kinds of instance that `TestRepoSkillURLGitLab` and `TestRepoSkillURLGitHub` use: GitLab at `https://gitlab.example.com/` and `group/sub group/proj` gives `https://gitlab.example.com/group/sub%20group/proj`. GitHub with the default API address and `acme/widgets` gives `https://github.com/acme/widgets`. GitHub Enterprise Server at `https://ghe.example.com/api/v3` gives `https://ghe.example.com/acme/widgets`. An instance with neither gives `""`.
  - `TestCutMRs`: 1,000 rows with limit 1,000 give 1,000 and `false`. 1,001 give the first 1,000 and `true`. None give an empty list and `false`.
  - `TestUsageReviews` (database): 2 runs with 2 skills each and one security scan give 2.
  - In `TestUsageOfARepository`: `Platform == "gitlab"`, `Reviews == 2`, `WebURL` ends with `/acme/widgets`, `MoreMergeRequests == false`. In `TestUsageOfARepositoryWithNone`: `"reviews":0`.
- [ ] **Step 2:** `go test ./internal/dashboard -run 'TestRepoWebURL$|TestCutMRs$'` gives FAIL (undefined).
- [ ] **Step 3: Implement.** The handler asks `UsageByMR` for `usageMRLimit+1` rows and cuts them. The instance comes from `d.registry.Get(repo.Instance)`. `webURL` is set also when the repository has no stored project ID.
- [ ] **Step 4:** Add the 4 fields to `UsageRepositoryView` in `openapi.yaml` (`required` too), and change "50 busiest" to "1,000 busiest" in both places.
- [ ] **Step 5:** The command of step 2 gives PASS. So do `go test ./internal/dashboard -run 'TestOpenAPIRoutesMatchCode$|TestOpenAPISchemasMatchGoTypes$|TestOpenAPIEveryViewTypeHasASchema$|TestOpenAPIDocumentIsValid$'` and `go vet ./internal/dashboard ./internal/store`.
- [ ] **Step 6:** Commit `feat(usage): give a repository's reviews, address and up to 1,000 merge requests`.

### Task 3: Token kinds and numbers

**Files:**
- Create: `web/src/usageKinds.ts`, `web/src/usageKinds.test.ts`
- Modify: `web/src/ui.tsx` (`count`), `web/src/api.ts` (types), `web/src/test/fixtures.ts`, `web/src/index.css`

**Interfaces:**
- Produces:
  - `type Kind = "in" | "cacheRead" | "cacheWrite" | "out" | "reasoning"`
  - `const KINDS: readonly { key: Kind; label: string; fill: string; dot: string }[]`, in the fixed order. `fill` and `dot` are full Tailwind class names (`fill-chart-in`, `bg-chart-in`), so Tailwind finds them.
  - `sumKinds(t: UsageTokensView, on: readonly Kind[]): number`
  - `shareText(part: number, whole: number): string`
  - `parseKinds(raw: string | null): Kind[]` and `kindsParam(on: readonly Kind[]): string | null` (null when all are on)
  - `UsageRepositoryView` in `api.ts` gains `platform: Platform`, `reviews: number`, `webURL: string`, `moreMergeRequests: boolean`.

- [ ] **Step 1: Write the failing tests.**

```ts
expect(sumKinds(fiveParts, ["in", "cacheRead", "cacheWrite", "out", "reasoning"])).toBe(fiveParts.total);
expect(sumKinds(fiveParts, ["in", "out"])).toBe(2_542);
expect(shareText(0, 100)).toBe("0%");
expect(shareText(1, 1000)).toBe("<1%");
expect(shareText(86, 100)).toBe("86%");
expect(shareText(999, 1000)).toBe(">99%");
expect(shareText(1000, 1000)).toBe("100%");
expect(shareText(0, 0)).toBe("—");
expect(parseKinds(null)).toHaveLength(5);
expect(parseKinds("out,in")).toEqual(["in", "out"]);
expect(parseKinds("in,nope")).toEqual(["in"]);
expect(parseKinds("nope")).toHaveLength(5);
expect(kindsParam(["in", "out"])).toBe("in,out");
expect(kindsParam(parseKinds(null))).toBeNull();
expect(count(999_900_000)).toBe("999.9M");
expect(count(1_000_000_000)).toBe("1B");
expect(count(2_500_000_000)).toBe("2.5B");
```

- [ ] **Step 2:** `npx vitest run src/usageKinds.test.ts` gives FAIL.
- [ ] **Step 3: Implement.** Add the 5 colours to `:root` and `--color-chart-*` to `@theme inline` in `index.css`. The `usageRepository` fixture gains `platform: "gitlab"`, `reviews: 6`, `webURL: "https://gitlab.example.com/acme/payments"`, `moreMergeRequests: false`.
- [ ] **Step 4:** The test gives PASS, and `npm run typecheck` is clean.
- [ ] **Step 5:** Commit `feat(web): token kinds, and billions as B`.

### Task 4: One owner for the address

**Files:**
- Create: `web/src/usageState.ts`, `web/src/usageState.test.tsx`
- Modify: `web/src/api.ts` (`paths.usage`, `paths.usageRepo`)

**Interfaces:**
- Consumes: `parseKinds`, `kindsParam`, `Kind` (Task 3), and `SortState` from `TableSort.tsx`.
- Produces:
  - `useUsageState<V extends string>(views: readonly V[]): UsageState<V>` with `days`, `setDays`, `kinds`, `toggleKind(k: Kind)`, `allKinds()`, `view`, `setView`, `q`, `setQ`, `sort: SortState<string>`, `onSort(key: string)`, `page`, `setPage`, and `keep: { days: number; kinds: readonly Kind[] }` for links.
  - `pageOf<T>(rows: readonly T[], page: number, size?: number): { rows: T[]; page: number; pages: number; from: number; to: number }`, with size 25 and the page held between 1 and `pages`.
  - `paths.usage(keep?)` and `paths.usageRepo(instance, project, keep?)`: the address with `days` and `kinds`, each left out at its default.

Every setter writes the address once, and each one that must reset `page` does it in the same write. Two `setSearchParams` calls in one event lose the first, so do not combine `useTableSort` and `useSearchText` here. `setDays` and `setView` add a history entry. The others replace it.

- [ ] **Step 1: Write the failing tests**, with a small component on a memory router that prints the state:
  - No parameters: days 30, all kinds, the first view, sort `{ key: "total", desc: true }`, page 1.
  - `days=45`, `view=nope`, `page=0` and `page=x` read as the defaults.
  - `toggleKind` on the only kind that is on changes nothing.
  - `?sort=cacheRead-desc`, then Cache read turned off: the sort reads `{ key: "total", desc: true }`.
  - From `?page=3&q=pay&sort=name&tab=usage`: `setView` removes `q`, `sort` and `page`, and keeps `tab`. `setQ`, `onSort`, `toggleKind` and `setDays` each remove `page`.
  - `onSort` on a number column starts with the biggest, on `name` with A to Z. A second click flips it.
  - `pageOf` with 60 rows and page 40 gives page 3 of 3, rows 51 to 60. No rows give page 1 of 1, from 0, to 0.
  - `paths.usageRepo("main", "acme/payments", { days: 90, kinds: ["in", "out"] })` is `/admin/usage/main/acme/payments?days=90&kinds=in%2Cout`. With the defaults it has no `?`.
- [ ] **Step 2:** `npx vitest run src/usageState.test.tsx` gives FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** The test gives PASS.
- [ ] **Step 5:** Commit `feat(web): keep the usage filters in the address`.

### Task 5: The shared top and the chart

**Files:**
- Create: `web/src/pages/UsageTop.tsx`, `web/src/pages/UsageChart.tsx`, `web/src/pages/UsageTop.test.tsx`, `web/src/pages/UsageChart.test.tsx`

**Interfaces:**
- Consumes: Tasks 3 and 4.
- Produces:
  - `<UsageTop tokens reviews daily kinds onToggle onAll>{children}</UsageTop>`: the region `Totals` (total, reviews, the 5 buttons, the unknown line, `children` under the total), then the chart.
  - `<UsageChart daily={UsageDayView[]} kinds={readonly Kind[]} />`: the region `Tokens per day`.

- [ ] **Step 1: Write the failing tests** for the top:
  - 5 buttons, each with its label, `count` and share, and `aria-pressed="true"`.
  - With `cacheRead` off, the region has `of 604.5k tokens · 4 of 5 kinds`, the total is `79.5k`, the Cache read button is still there with `aria-pressed="false"`, and `Show all` calls `onAll`.
  - With one kind on, its button has `aria-disabled="true"`.
  - The Cache read button says `87% of the prompt` for `fiveParts`, from `cachedPercent`. With unknown runs and no cache, it shows the dash.
  - `unknown: 3` shows `cache and reasoning unknown for 3 skill runs`. `unknown: 0` shows no such line.
- [ ] **Step 2: Write the failing tests** for the chart:
  - 3 days with all kinds give one `rect` for each kind with tokens, in the fixed order from the bottom. A kind turned off has none, and the others keep their fill class.
  - Pointer over a day, or Right and Left on the focused chart, puts the date, the total and each kind that is on in the line above. End goes to the last day, Home to the first.
  - The last day reads `today so far`.
  - `Show as table` shows one row for each day, newest first, with the columns of the kinds that are on and Total. The button then reads `Show as chart`.
  - All days zero: `No usage in this period.`, no `svg`, no `NaN` in the region.
  - `container.querySelector("[style]")` is null.
- [ ] **Step 3:** `npx vitest run src/pages/UsageTop.test.tsx src/pages/UsageChart.test.tsx` gives FAIL.
- [ ] **Step 4: Implement.** Geometry goes in SVG attributes, colour in classes, and the axis text in HTML beside the SVG so it does not stretch. Leave a 2 px gap between stacked parts, and make the pointer target the full height of a day. The chart has `role="group"`, `tabIndex={0}` and an `aria-label`. The line above it is `aria-live="polite"`.
- [ ] **Step 5:** The tests give PASS.
- [ ] **Step 6:** Commit `feat(web): token kind filter and daily chart`.

### Task 6: The shared table

**Files:**
- Create: `web/src/pages/UsageTable.tsx`, `web/src/pages/UsageTable.test.tsx`

**Interfaces:**
- Consumes: `UsageState`, `pageOf` (Task 4), `SortHeader`, `compareRows`, `SearchField`.
- Produces:

```ts
type UsageColumn<T> = { key: string; label: string; value: (row: T) => string | number; cell?: (row: T) => ReactNode; num?: boolean; sortable?: boolean };
function UsageTable<T extends { tokens: UsageTokensView }>(props: {
  label: string;                       // the region's name
  rows: readonly T[];
  rowKey: (row: T) => string;
  columns: readonly UsageColumn<T>[];  // before the kinds; the first one is the name
  state: UsageState<string>;
  search?: { label: string; placeholder: string; text: (row: T) => string };
  note?: ReactNode;                    // a line under the table
}): ReactElement;
```

  - `KindHeads` and `KindCells`: the cells of the kinds that are on, then Total. The API client and Wasted tables use them.

- [ ] **Step 1: Write the failing tests:**
  - The heads are the given columns, the kinds that are on, then `Total`. The first order is Total, biggest first.
  - With Cache read off, the rows are in the order of the remaining sum. Use 2 rows whose order flips.
  - 1,000 rows show 25, `1-25 of 1,000`, and `Previous` disabled. `Next` shows `26-50 of 1,000`. With 25 rows or fewer there is no page control.
  - Typing `PAY` finds `main/acme/payments` after the 300 ms wait and goes back to page 1. Typing `a(b\` finds only the row that has that text.
  - No match gives `Nothing matches "zzz".` No rows give `No usage in this period.`
- [ ] **Step 2:** `npx vitest run src/pages/UsageTable.test.tsx` gives FAIL.
- [ ] **Step 3: Implement.** The typed text lives in the table, as in `useSearchText`. The page gives each table `key={state.view}`, so another tab starts with an empty search.
- [ ] **Step 4:** The test gives PASS.
- [ ] **Step 5:** Commit `feat(web): searchable, sortable usage table`.

### Task 7: All repositories

**Files:**
- Modify: `web/src/pages/Usage.tsx`, `web/src/pages/usageParts.tsx` (`CsvLink`), `web/src/pages/Usage.test.tsx`

**Interfaces:**
- Consumes: Tasks 4 to 6.
- Produces: `DownloadLink` in `usageParts.tsx`, in place of `CsvLink`, same props, with the text `Download result`.

- [ ] **Step 1: Change the tests of `describe("Usage")`:**
  - Views `repositories` and `clients`. `Repositories` is the first tab, and `API clients` shows the clients with their tenants and `and 7 more tenants` as today.
  - Heads: `Repository`, `Reviews`, the 5 kinds, `Total`. There is no `On global keys` or `On team keys`.
  - From `/admin/usage?days=90&kinds=in,out`, the link of `main/acme/payments` is `/admin/usage/main/acme/payments?days=90&kinds=in%2Cout`.
  - `Download result` links to `/api/admin/usage.csv?days=90`. The removed repository has no page link, and a `Download result` link to its own CSV.
  - Choosing 7 days keeps `kinds` in the address.
  - Remove the tests of the old cards, the Cached column and the progress bars.
- [ ] **Step 2:** `npx vitest run src/pages/Usage.test.tsx -t '^Usage '` gives FAIL.
- [ ] **Step 3: Implement.** The API client table keeps its own rows (a client, then its tenants), ordered by the sum of the kinds that are on.
- [ ] **Step 4:** The command of step 2 gives PASS.
- [ ] **Step 5:** Commit `feat(web): redesign the usage overview`.

### Task 8: One repository

**Files:**
- Modify: `web/src/pages/UsageRepository.tsx`, `web/src/pages/Usage.test.tsx`

**Interfaces:**
- Consumes: Tasks 2 to 7.

- [ ] **Step 1: Change the tests of `describe("Usage of a repository")`:**
  - Views `changes`, `skills`, `models`, `cost`, with the tabs `Merge requests`, `Skills`, `Models`, `Waste and cost`.
  - The header has a link `Repository page` to `/repos/main/acme/payments`, and `Open in GitLab ↗` to `webURL`. With `webURL: ""` there is no second link. With `platform: "github"` it reads `Open in GitHub ↗` (`platformName`), and numbers read `#77` (`changeNumber` in `ui.tsx`).
  - The breadcrumb from `?days=90&kinds=in` goes to `/admin/usage?days=90&kinds=in`.
  - The split reads `Tokens on global keys: 800k · on team keys: 300k (all token kinds)`.
  - `!77 Fix the ledger` is one link to `/reviews/main/acme/payments/77`. A separate link named `Open !77 in GitLab` goes to its `webURL`. With `title: ""` the link is `!77`. With `webURL: "javascript:alert(1)"` there is no external link.
  - Models cell: one model shows `anthropic / claude-sonnet`, none shows the dash, two show `2 models` with both names in `title` and in the accessible name.
  - The search finds a merge request by `77` and by `ledger`.
  - `moreMergeRequests: true` shows `Only the 1,000 merge requests with the most tokens are listed.`
  - `Waste and cost`: the Wasted table follows the kinds. The medians and the costly reviews stay the same with a kind off, under the label `all token kinds`.
  - Keep the tests for text that looks like HTML, two providers with one model name, 404 and errors.
- [ ] **Step 2:** `npx vitest run src/pages/Usage.test.tsx -t '^Usage of a repository '` gives FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** The command of step 2 gives PASS.
- [ ] **Step 5:** Commit `feat(web): redesign a repository's usage page`.

### Task 9: The team tab, docs and clean-up

**Files:**
- Modify: `web/src/pages/TeamUsage.tsx`, `web/src/pages/TeamUsage.test.tsx`, `web/src/pages/usageParts.tsx`, `docs/concepts/usage.md`, `docs/upgrading.md`

- [ ] **Step 1: Change the team tests:** `?tab=usage&days=7` asks for 7 days at once. Views `repositories` and `models` are in `view`, and `tab=usage` stays in the address through every change. A repository links to `/repos/...`. The note `Counts reviews since v0.19.0` stays. There is no download button.
- [ ] **Step 2:** `npx vitest run src/pages/TeamUsage.test.tsx` gives FAIL.
- [ ] **Step 3: Implement**, then delete `UsageStats`, `UsageHead`, `UsageCells`, `DailyTable` and whatever else in `usageParts.tsx` has no import left.
- [ ] **Step 4:** PASS for that file and `src/pages/usageParts.test.tsx`. `npm run typecheck`, `npm run lint` and `npm run build` are clean.
- [ ] **Step 5: Docs.** `usage.md`: the new top, the kind filter and what does not follow it, the tables, tabs, 1,000 merge requests, the period, and `Download result`. `upgrading.md`: a `## Unreleased` section that says the period starts at midnight UTC, so totals can differ a little from the release before, that `daily` now holds every day, and that nothing needs a migration. Both pass the prose check.
- [ ] **Step 6:** Commit `feat(web): redesign the team usage tab` and `docs: describe the new usage pages`.

### Task 10: Look at it

- [ ] **Step 1:** Serve the dashboard on localhost with made-up answers for the 3 pages: 1,000 repositories, 60 merge requests and 90 days. The harness stays outside the repository.
- [ ] **Step 2:** Look at each page at 1280 px and 375 px wide. Check that nothing is cut off at the right on the wide one, that the chart reads well with all kinds, with Cache read off and with one kind on, and that the browser console has no Content Security Policy error. Serve the page with the real policy header for that.
- [ ] **Step 3:** Fix what is wrong, with a test where a test can hold it.
- [ ] **Step 4:** Run the private-name scan on the branch. It must print nothing.
