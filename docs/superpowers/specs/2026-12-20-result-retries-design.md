# Longer result retries: design

Part of the first HA release (see `2026-12-12-leader-election-design.md`).
Changes two repos: the pergent CLI and pergent.sh.

## Why

A Job sends its result to pergent.sh over HTTP. At 1 replica the chart uses
`strategy: Recreate`, so during a restart or an upgrade no pod takes the
result for a while: the old pod has up to 60 s to stop, then the new pod
starts and runs its migrations. Today the CLI gives up after about 15 s, and
the review is lost. With this change a Job keeps trying for 5 minutes, so a
normal restart or upgrade loses no review.

## Goals, non-goals, anti-goals

- **Goal:** a result reaches pergent.sh if pergent.sh is back within
  5 minutes of the first try.
- **Goal:** the same for the scan, graph and skill-fetch Jobs, as far as
  each Job's own deadline allows.
- **Non-goal:** a queue or a store for results outside Kubernetes. If
  pergent.sh is down longer than 5 minutes, the review is lost, as today.
- **Non-goal:** a setting for the window. It is fixed in code.
- **Anti-goal:** a false pass. A result that is not sent is never reported
  as a clean review. The watch still reports a Job that ends with no result.
- **Anti-goal:** a new image breaking with an older pergent.sh, or the
  other way round.

## Approaches

| Approach | Trade-off | Picked |
|---|---|---|
| A. Fixed 5-minute window in the CLI code | No new flag, so every pergent.sh version works with every image. The window can't be tuned. | **Yes** |
| B. A `--result-retry` flag that pergent.sh sets | pergent.sh controls the window. A custom image older than the flag fails on the unknown flag, and every review breaks. | No |
| C. An environment variable | An older image ignores it. A hidden setting that two repos must keep in step. | No |

For the review Job deadline, the owner picked raising the delivery allowance
from 2 to 6 minutes over keeping 2 minutes with a 100 s retry. The cost: a
Job that hangs after its review lives up to 4 minutes longer.

## Design

### 1. pergent CLI (`internal/result/deliver.go`)

| | Today | New |
|---|---|---|
| Waits between tries | 2, 4, 8 s | 2, 4, 8, 16, 30, 30, ... s |
| Stops | after 4 tries | no new try starts once 5 minutes have passed since the first try |
| Per-request timeout | 30 s | 30 s (no change) |
| Retried | no connection, 429, 5xx | no change |
| 409 | counts as sent | no change |
| Other 4xx | gives up | no change |
| After SIGTERM (short mode) | 1 retry, 1 s wait, 20 s in all | no change |

The window applies to every CLI command that sends a result (`agent` and
`scan`). A SIGTERM during the window ends the delivery within 20 s, as
today (`cmd/agent.go` and `cmd/scan.go` already do this). The CLI's output
does not change: `Deliver` has no log writer today, so the final error names
the last failure and says it gave up after 5 minutes. The token is never in
it (the existing `scrub` stays).

### 2. pergent.sh delivery allowance (`internal/kube/job.go`)

`deliverAllowance` goes from 2 to 6 minutes. Everything built from
`kube.Deadline` and `kube.JobDeadline` follows on its own:

- the review, judge and actor Job `activeDeadlineSeconds`;
- the result token expiry (deadline + 60 s) in `dispatch.go` and
  `apireview.go`;
- the deadline Substrate gets in `internal/substrate/runner.go`.

Security Jobs have their own 10-minute grace, so the window already fits.
`docs/reference/configuration.md` (`jobs.timeout`) changes "2 minutes to
deliver" to "6 minutes".

### 3. pergent.sh helper (`cmd/pergent-sh/fetch.go`, `postResult`)

The helper sends the results of the scan, graph and skill-fetch Jobs. Today
it tries 3 times, 2 s apart. It gets the same schedule as the CLI: waits of
2, 4, 8, 16, 30, 30, ... s, for at most 5 minutes, on the same errors. These
Jobs keep their own deadlines (scan 5 minutes, graph 15 minutes, fetch its
timeout), so a Job that is near its deadline is cut short; that is accepted.

## Release order

1. pergent: the CLI change, then a pergent release (only when asked).
2. pergent.sh: the allowance and the helper can land before that release;
   an older image just retries for 15 s inside a longer deadline.
3. pergent.sh: bump `defaultImage` to the new pergent release, and add a
   `## Unreleased` note to `docs/upgrading.md`: Jobs can run up to
   4 minutes longer, and results survive a restart of up to 5 minutes.

## Tests

- CLI: a server that fails for N tries, then answers 200, is reached; a
  server that never answers well stops at the 5-minute window; a 4xx stops
  at once; SIGTERM switches to short mode. The waits run on a fake clock or
  an injected sleep, never real time.
- pergent.sh: `kube.Deadline` returns timeout + 6 minutes + clone allowance;
  the helper follows the same schedule (fake clock).

## Left to the builder

- How the clock or sleep is injected for the tests.
- The exact wording of the final error and the helper log line.
- Whether the CLI and the helper share the wait schedule as a small
  function or each keep a copy (they are in different repos, so a copy is
  expected).
