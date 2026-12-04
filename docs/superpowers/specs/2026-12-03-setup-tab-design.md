# One Setup tab: design

## Why

A repository has two tabs about the same thing. **Readiness** is the last scan's report, with **Scan now**.
**Setup checks** is the list of open setup problems. Users can't tell them apart, and the list never says
how an item goes away. A user fixed a "one approval is enough to merge" item, waited an hour, saw no change,
and found no button: that item is only checked again by the hourly sync, and **Scan now** is on the other
tab and doesn't re-check it.

The approval rule is read in two places today: the hourly sync (the `single_approval` item) and the scan
(the Readiness item "Approvals needed to merge"). When the `single_approval` item is set, the Readiness
item shows its warning instead of the scan's read (`approvalsItem` in `internal/readiness/checklist.go`:
"the hourly check is newer than the scan and wins"). So after a fix, both stay red until the next hourly
sync, even after **Scan now**.

## Goals

- One tab, **Setup (N)**, where N is the number of open problems. It replaces **Readiness** and
  **Setup checks**.
- Every open problem says how it goes away.
- **Scan now** also re-checks the approval rule (`single_approval`) and, on GitHub, whether the approve
  side reaches the repository (`approver_unreachable`). After a fix, "fix it, press Scan now, it's gone"
  works for every item except the ones a review or a failure count clears.
- Old links keep working: `?tab=setup` and `?tab=readiness` open the new tab.

## Non-goals

- No "check now" for the items a review clears (`skill_missing`, `no_skills`, `rules_invalid`) or the
  failure counts (`out_of_memory`, `clone_failing`). Those are about reviews, not settings.
- No change to the scan report itself: its sections, items, suggested skills and suggested built-in rules
  stay as they are.
- No change to who may scan (maintainers and admins), the 5-minute gap, or the scan Job.
- No timer that scans repositories on its own.

## Anti-goals

- A read that fails must never clear an item. A scan that can't read the approval rules leaves
  `single_approval` as it was, as the hourly sync does.
- A scan must never raise `single_approval` while the approve side can't reach the repository (the
  hourly sync clears it then, because nothing is approved).
- The hourly sync keeps doing what it does (plus the unprotected-branch read below). The scan is one
  more writer of the same items, not a replacement.

## Approaches

| | Approach | Trade-off |
|---|---|---|
| **A (picked)** | Merge the two tabs, and make the scan's settings part also raise or clear the approval items | One place to look and one button. A small engine change |
| B | Merge the tabs only (UI). The approval items still say "checked again every hour" | No engine change, but the user's case (fixed the rule, wants to see it gone) still waits up to an hour |
| C | Keep both tabs and link them: each scan-based setup check links to Readiness | Smallest change. Still two tabs to explain, and the approval item still waits an hour |

A was picked by the owner: the scan already reads the approval rules with the review bot or App, so
writing the items from that read costs one more call on GitHub (the approve-side reach check) and none on
GitLab.

## Design

### The tab

`RepositoryDetail.tsx`: the `readiness` and `setup` tabs become one tab, key `setup`, label
`Setup (N)` with N = `view.attention.length`, in the place of Readiness (after Skills & instructions).
Everyone who can see the repository sees it, as both tabs are today. `?tab=readiness` is read as `setup`.

The tab, top to bottom:

1. **Needs attention** card: the current `AttentionRows`, one row per item, with "Nothing needs
   attention." when empty. Each row gets a second line under its message, by kind:

   | Kind | Line |
   |---|---|
   | `single_approval` | `Checked again every hour, or when the repository is scanned.` |
   | `approver_unreachable` | same |
   | `no_skill_coverage`, `inputs_over_budget`, `no_project_context` | `Fix it on the default branch, then scan.` |
   | `skill_missing`, `no_skills`, `rules_invalid` | `Checked again by the next review.` |
   | `out_of_memory`, `clone_failing` | `Goes away when fewer than 2 reviews fail this way in 7 days.` |
   | any other kind (`token_expiry`, `callback_failing`, kinds added later) | no line |

   The word "scan" in a line is not a button. The one **Scan now** button is in the card below.
   A viewer (who may not scan) sees the same rows, but the two lines that name a scan (the
   `single_approval` / `approver_unreachable` line and the scan-kinds line) end with
   ` A maintainer or an admin can scan.` The page already knows this from `v.canScan`.
2. **Scan** card, then the checklist sections and the suggestions: today's `Readiness` component, as it is.

The `no_skill_coverage` message changes "The Readiness tab suggests skills that fit." to "The Setup tab
suggests skills that fit." Stored items keep the old text until the next scan or recheck rewrites them.

When a scan ends, the page already refetches the repository (`refreshAround`), so the Needs attention
card and the tab count update without a reload.

### The engine

`startScan` (`internal/engine/readiness.go`) calls `scanSettings`. `scanSettings` keeps writing nothing
(its doc comment stays true); it returns what it read in `scanTarget`, with new fields for the raw
approval count, whether that count is known, and (GitHub) the fresh reach answer. `startScan` then
records the items, **right after `scanSettings` returns, before `SetReadinessPod` and whatever the
returned error is**: a scan that read the approvals and then stopped at the clone token still re-checks
the items. A scan that stopped before the approvals read changes no item.

- **GitLab:** `scanGitLabSettings` already calls `gitLabRequiredApprovals`. When that read worked, call
  `checkRequiredApprovals(ctx, instance, project, branch, n, nil)`. When it failed, change nothing.
- **GitHub:** today `scanGitHubSettings` uses the stored `p.ApproveAvailable`, which only the hourly sync
  sets. It now asks `plat.GitHub.Approve.CanReach(ctx, owner, name)` first, as `reconcileGitHubRepo`
  does, and uses that fresh answer for its report item too, so the report and the items agree.
  - Reachable: `startScan` clears `approver_unreachable`, stores `ApproveAvailable = true` on the
    project (the field reviews use to decide whether to approve), then `checkRequiredApprovals` with the
    count read.
  - Unreachable: raise `approver_unreachable`, clear `single_approval`, store `ApproveAvailable = false`.
  - The reach check fails, or `plat.GitHub.Approve` is nil: use the stored `p.ApproveAvailable` for the
    report as today, and change no item and no stored field.
  - No ruleset requires reviews and the branch has no classic protection (`errClassicProtection` with
    `!branch.Protected`): the scan already treats this as a known 0, so it raises `single_approval`.
    Classic protection that can't be read is a failed read: no change.

**The hourly sync, GitHub.** Today `reconcileGitHubRepo` gets `errClassicProtection` for an
unprotected branch and leaves the item as it is, so the scan and the sync would disagree. The sync now
also reads the default branch (`branch.Protected`), the same read the scan makes, and treats
`errClassicProtection` with `!branch.Protected` as a known 0: it raises `single_approval`. Once the
branch is protected with 2 approvals, the next sync or scan clears it. This costs one more GitHub call
per repository per hour. If the branch read fails, the sync changes nothing, as today. GitLab's sync
does not change.

Storing `ApproveAvailable` must not touch the project's other fields. Use a narrow store write, or
`UpsertGitHubProject` on a freshly loaded row; the builder picks.

After a scan, the `single_approval` item and the scan's own read come from the same moment, so the
"hourly check wins" rule in `approvalsItem` no longer shows a stale warning.

Paused repositories are not scanned today (Scan now is refused and the tab says so). That stays, so a
paused repository gets no item writes from a scan.

### Docs

Every other place that says "Setup checks" says "Setup" now: the Repositories list link and its
aria-label (`Setup of <repo>`, in `Repositories.tsx`), the Overview links, the tests and the docs.

- `docs/concepts/dashboard.md`: the Repositories paragraph, the readiness scan section and the
  "Needs attention" section name one **Setup** tab, and say that a scan also re-checks the approval rule.
- `docs/reference/http-routes.md`: "The Readiness tab uses" becomes "The Setup tab uses". The routes don't
  change.
- `docs/upgrading.md`: two lines in the next release's section:
  1. The **Readiness** and **Setup checks** tabs are now one **Setup** tab; old links still work.
  2. Some GitHub repositories may now show "one approval is enough to merge" in Needs attention,
     because their default branch has no protection and no ruleset. This was always true; the hourly
     sync now sees it.

It ships in the next minor release, with no migration and no new config.

## Errors

- The approval read fails: the scan's report shows "Couldn't check" as today, and the item stays as it was.
- The approve-side reach check fails on GitHub: no item changes; the scan goes on.
- A scan that fails later (the Job) does not undo the item writes: they came from a read that worked.

## Testing

- Web, `RepositoryDetail.test.tsx`: one tab `Setup (N)`; no Readiness or Setup checks tab; `?tab=readiness`
  and `?tab=setup` both open it; the Needs attention card is above the Scan card.
- Web, `Attention` rows: each kind in the table gets its line; an unknown kind gets none.
- Engine, `readiness_test.go`: on GitLab, a scan that reads 1 approval raises `single_approval`, one that
  reads 2 clears it, one whose read fails leaves it, one that reads the count and then stops at the clone
  token still writes it. On GitHub, unreachable raises `approver_unreachable`, clears `single_approval`
  and stores `ApproveAvailable = false`; reachable clears it and stores `true`; a failed reach check or a
  nil approve side changes nothing; an unprotected branch raises `single_approval`.
- Engine, `reconcile_test.go`: the GitHub sync raises `single_approval` for an unprotected branch with
  no ruleset, and changes nothing when the branch read fails.
- Web: a viewer (`canScan` false) sees the "A maintainer or an admin can scan." ending; a maintainer
  does not. The Repositories link is named `Setup of <repo>`.
- Tests run per file only, never the whole suite locally.

## Left to the builder

- Whether the second line is a muted line under the message or a small "How it clears" label. Keep it
  one line of `text-muted-foreground`.
- The exact field names added to `scanTarget`.
- How `ApproveAvailable` is stored (see The engine).
