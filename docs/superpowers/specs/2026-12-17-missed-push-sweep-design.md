# Reviews for pushes that no webhook reported

## Why

pergent.sh starts a review when GitLab or GitHub sends a webhook. Neither platform sends a failed webhook again by itself. A push whose webhook fails gets no review: during a restart or an upgrade, while Postgres does not answer, or while the network is down. The author must push a new commit to get one. A person with write access can comment `review` to the bot, but only if they notice that the review is missing.

GitLab makes it worse. After 4 failed deliveries in a row it switches the webhook off for 1 minute, and for longer after each new failure, up to 24 hours. After 40 failures it stays off until someone turns it on again. A short outage of pergent.sh can then cost hours of reviews.

The first release of the leader election ships with this sweep (see `2026-12-12-leader-election-design.md` on `feat/leader-election`). The sweep is built on top of that branch, after PR 173 is merged: it runs in the leader's engine loop, under the term, and its migration comes after `0064`.

## Goals

- A push to an open change that pergent.sh did not hear about gets a review within about 10 minutes, whatever the reason the webhook was lost.
- The same for a new change, a retarget, and a draft that was marked ready, when its webhook was lost.
- The dashboard says when GitLab has switched the webhook of a repository off.

## Non-goals

- Lost comment commands and lost CI events. A person can write the command again, and the CI sweep finds most CI changes.
- Lost merges and closes. The approval sweep and the fate sweep cover them already.
- Turning a disabled GitLab webhook on again. The dashboard tells the admin how.

## Anti-goals

- No burst of reviews for old changes. A change that was open before its repository was switched on, and was never reviewed, stays without a review, as today.
- No second review of a head. A webhook that comes while the sweep runs wins.
- No review that a webhook would not start: drafts of a repository that does not review drafts stay alone, an untrusted author's push still waits for someone with write access, and a push made while the repository was paused is not reviewed.

## Approaches

| | What | Trade-off |
| --- | --- | --- |
| **A. Compare the changes (chosen)** | List the recently updated open changes of each repository and queue a review when the head has none | Works whatever the cause, also with the webhook off. About 1 request per repository per sweep. Pushes only |
| B. Ask the platform to resend | Read the failed deliveries and resend them | Also brings back comments and CI events. Needs GitLab 17.4, 5 resends a minute per project. A delivery that was never sent (the webhook was off) can't be resent |
| C. Check the known changes | Read every open change that has a review again | No list call. Misses a change opened during the outage. 1 request per change |

The owner chose A. B can be added later if lost commands turn out to matter.

## What the sweep does

Every 10 minutes, on the leader, in the engine loop. It also runs once right after the first pass of every term, also a term that skipped the full reconcile: a restart and a Postgres outage are when webhooks are lost, and when terms end every few minutes the 10-minute ticker never comes. The approval sweep does the same on that branch.

For each repository switched on and not paused (its `review_from` is set), in the order below, until 30 seconds have passed:

1. List its open changes updated since `since = max(pushes_checked_at - 5 min, review_from, list time - 7 days)`. The window never starts before `review_from`. Each list call has a 15 s timeout, with all its pages and tries:
   - GitLab: `GET /projects/:id/merge_requests?state=opened&updated_after=…&order_by=updated_at&sort=asc&per_page=100`, oldest first.
   - GitHub: `GET /repos/:owner/:repo/pulls?state=open&sort=updated&direction=desc&per_page=100`, read until a change is older than the window. GitHub has no `since` filter. The first page is sent with the last `ETag` of that repository, and a `304` ends the repository at once. GitHub does not count a `304` against the rate limit.
   - At most 5 pages. On GitLab the next sweep goes on from the last change read. On GitHub, where the list is newest first, a warning is logged.
2. For each change in the list:
   - leave it when it was updated less than 1 minute ago: its webhook may still be on its way. The 5-minute overlap brings it back next time;
   - leave a draft when the repository does not review drafts;
   - otherwise ask the store to queue a missed push (below).
3. Move `pushes_checked_at` only as far as the list was read and handled. On GitLab that is the time the list was read, or the `updated_at` of the last change read when the 5 pages ran out. On GitHub, the `ETag` is saved only when every change on the page was handled: a change left by the 1-minute grace, or a store error, must not hide behind a later `304`.

A repository whose instance is not connected, or whose request fails, is logged and tried again next time. Its `pushes_checked_at` stays, so nothing in between is skipped.

A list that times out, can't connect, or gets a 5xx or a rate limit (a 429, or a GitHub 403 that GitHub sends as a rate limit) says the instance is in trouble. The sweep then skips the rest of that instance's repositories for this sweep. A 403 or 404 is about that repository only and skips nothing else.

The order is round-robin. Repositories are ordered by `pushes_checked_at` (or `review_from` when it was never checked), oldest first. A repository whose last list failed is ordered by the time of that try instead, if that is later. Both times come from the database. So it waits until the other repositories were checked after its failure, then comes first again. No repository is starved, even when the others fill the 30 seconds every time. A list that works removes the memory of the failure. The memory is in the process only, and a new term empties it.

### Queue a missed push

A new store method, `QueueMissedPush(mr, path, head, target, draft, createdAt, listedAt)`, in one transaction under the merge request's lock (`lockMR`):

| Case | What it does |
| --- | --- |
| The newest run that is not superseded is for this head and target, its outcome is `draft`, and the change is no longer a draft | `Republish` of that head and target, as the webhook for "marked ready" does. Without it, the review stays "not approved: draft" |
| The newest run that is not superseded is for this head and target | Nothing: the review is there |
| The merge request has a run created after `listedAt` | Nothing: a webhook came while the sweep ran |
| The merge request has no run at all, and the change was created before the repository's `review_from` | Nothing: an old change, see the anti-goals |
| Anything else | The same as `EnqueueRun`: the older live runs are superseded and a run of the head is queued |

The run is a normal push run (`TriggerPush`). So the trust check, the quota and the CI wait apply as for a webhook. It also has `found_by_sweep = true`, a new column of `runs`. The engine wakes the dispatcher and logs `queued a review of a push that no webhook reported` with the instance, project, change and head. The republish case logs its own line.

The metrics package computes every value from the database at each scrape, so the counter is `pergent_missed_pushes_total{platform_instance}`: the runs with `found_by_sweep`. It survives restarts and does not depend on which pod leads.

The third case is stricter than a webhook. A webhook for a push to an old change with no review queues one today. The sweep can't tell a push from a comment on such a change, because the list does not say what changed. So a lost push to an old, never-reviewed change waits for the next push. This is the price of the anti-goal against a burst.

The second case matters: a webhook for head Y can come after the list showed head X. Without the check, the sweep would supersede the run of Y with one of X. The dispatch would find that the head moved and queue Y again, so nothing is lost, but one review would be wasted.

## When reviews start

One migration, which only adds 3 columns:

- `projects.review_from timestamptz`: since when the sweep looks at the repository. The migration sets it to the time of the upgrade for every row, and a new row gets `now()`. Empty means paused.
- `projects.pushes_checked_at timestamptz`: how far the last check got. Empty means `review_from`. The window never goes back more than 7 days.
- `runs.found_by_sweep boolean NOT NULL DEFAULT false`.

A pause keeps the `projects` row, on GitLab and on GitHub, so the reconcile marks it:

- a repository it finds paused: `review_from` and `pushes_checked_at` are set to empty, and the sweep skips it;
- a repository switched on whose `review_from` is empty (a resume): both are set to now. So a push made during the pause is not reviewed, as today, when the webhook was gone. The next push is.
- A switch off deletes the row, and a later switch on gets a new one.

## A GitLab webhook that is off

The reconcile already lists the hooks of each GitLab project (`EnsureHook`), then updates the one it finds. It reads `alert_status` and `disabled_until` from that list, before the update (`Hook` gets both fields):

- anything but `executable`, or a `disabled_until` in the future: the attention item `webhook_disabled` with the text "GitLab has switched the webhook off after failed deliveries. Reviews start from the 10-minute check until it is on again. Open the webhook in GitLab and send a test event to turn it on."
- `executable`: the item is cleared.
- An older GitLab that sends neither field: nothing.

GitHub App webhooks are not switched off per repository, so there is nothing to show there.

GitLab's docs say a test event turns the webhook on again. They do not say whether the hourly update does. If it does, pergent.sh turns its webhook on every hour as a side effect, which is fine, and the warning still shows what the state was.

## Cost

| Platform | Per sweep | 200 repositories |
| --- | --- | --- |
| GitLab | 1 request per repository, usually with an empty answer | 1,200 requests an hour |
| GitHub | 1 conditional request per repository, mostly `304` | Nearly nothing against the rate limit |

The reconcile already makes about 5 requests per GitLab repository every hour. The 30-second budget keeps one sweep from holding the loop.

## Upgrades and rollback

- One migration, which only adds 3 columns. A rollback to the release before ignores them.
- No new config key and no new Helm value.
- `docs/upgrading.md` says that open changes with a lost push get a review within 10 minutes of the upgrade, and that a change older than the upgrade with no review stays without one.

## Tests

- Store: each case of the table above, with Postgres. A change with no run and `createdAt` before `review_from` gets none. A run created after `listedAt` stops it. A held draft that is no longer a draft is republished once, and a review whose outcome is not `draft` is not.
- Engine, with the fake GitLab and GitHub:
  - a push with no webhook gets one run, and the dispatcher is woken;
  - a draft of a repository that does not review drafts gets none;
  - a webhook between the list and the queue wins;
  - a retarget with no webhook gets a run of the new target;
  - a repository whose request fails keeps its `pushes_checked_at`, and the next sweep finds the push;
  - GitLab with more than 5 pages goes on from the last change read;
  - a paused repository is skipped, and after a resume a push made during the pause gets no review;
  - the sweep runs after the first pass of a term that skipped the full reconcile;
  - the 30-second budget stops the sweep, and the next sweep starts with the repositories it did not reach;
  - GitHub: the `ETag` is sent and a `304` queues nothing; a change left by the grace is still found next time;
  - an untrusted author's missed push waits for someone with write access, as with a webhook.
- Reconcile: `alert_status` `temporarily_disabled` and `disabled` set `webhook_disabled`, read before the update, and `executable` clears it. A pause empties `review_from`, a resume sets it.

## Left to the builder

- Whether the GitHub `ETag` per repository lives in memory (forgotten at a restart, which costs one normal request) or in `projects`.
- The exact log fields, as long as the instance, project, change and head are there.
- The name of the GitLab list call in `internal/gitlab` and of the forge method that wraps both platforms.

## Calls made in this design (not asked of the owner)

- 10 minutes between sweeps, 1 minute of grace for a webhook on its way, 5 minutes of overlap, at most 5 pages, 30 seconds of budget.
- The missed push is a normal push run, with no new trigger, marked by `found_by_sweep`. The dashboard does not show the mark; the log and the metric do.
- A lost push to an old change that was never reviewed waits for the next push (see the third case).
- A resume starts the sweep again from that moment, so nothing pushed during a pause is reviewed at once.
- The disabled webhook is only shown. pergent.sh does not send a test event itself, because a test event is a real delivery of an old event.
