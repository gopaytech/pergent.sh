# Early results of a security scan: design

Status: the owner agreed to the approach on 2026-12-26 and approved this
document on 2026-12-29.

Changes two repos: the pergent CLI first, then pergent.sh.

## Why

A security scan can run for hours, and people see nothing until it ends. Some
scans never give a result:

- The skill writes `findings.json` near the end. A model that fails before that
  leaves nothing to save.
- pergent posts once, when the scan ends. If the pod is killed, or the post
  never arrives, the findings are lost even when the file was there.

## Goals, non-goals, anti-goals

- **Goal:** the agent can send its findings while the scan still runs.
- **Goal:** the skill's instructions and the model decide when to send, and what.
- **Goal:** a scan that dies keeps the last findings it sent.
- **Non-goal:** a setting, a new tool or a new command for the model.
- **Non-goal:** a history of the updates. Only the newest one is kept.
- **Non-goal:** early results of reviews.
- **Non-goal:** a promise that the model sends early. If it never does, the scan
  works as today.
- **Anti-goal:** a false pass. An update never makes a scan complete and never
  marks a finding as fixed.
- **Anti-goal:** an update that stops or delays the scan.

## Decisions

| Question | Decision | By |
|---|---|---|
| Who decides when to send | The skill's instructions and the model | owner |
| How the agent sends | It writes `findings.json`; pergent sends it | owner agreed |
| Which updates are kept | The newest one | owner agreed |
| A scan that dies after an update | Ends partial, with that update | owner agreed |
| Which skills | Only the `cloudflare-findings` format | this document |
| Turned on or off | Always on, no setting | this document |

**Why only that format.** Such a skill marks its run complete in
`run-metadata.json`. A skill of the `sarif` format has no such mark: pergent
takes any valid file as a complete run. If its model stopped after an early
file, the scan would look complete and could mark old findings as fixed. The
scan image ships one skill, and it has the right format.

## Approaches

| Approach | Trade-off | Picked |
|---|---|---|
| A. pergent watches `findings.json` | The agent already writes this file, and the model never holds the pergent.sh token. An update can wait up to 30 seconds. | **Yes** |
| B. A command the model runs | The model decides the exact moment. It needs a way to reach pergent from the model's shell, and more instructions. | No |
| C. The model posts to pergent.sh | No pergent code. The model would hold the token, so text in the scanned code could make it send a false result. | No |

## Design

### 1. The skill's instructions (pergent)

`security-skills/security-audit/pergent-scan.yaml` gets two more sentences at the
end of `task`:

> You may write findings.json before the audit is done and update it as often as
> you want: each valid version is reported right away. An early version does not
> end the audit.

The pinned skill does not change. Its rule that an unchecked candidate must not
enter `findings.json` stays. With compaction on, pergent already repeats the
task after a summary, so these sentences are repeated too.

### 2. pergent: send an update

`PERGENT_SCAN_UPDATE_URL` turns updates on. It needs `PERGENT_RESULT_TOKEN`, as
`--result-url` does. Empty means no updates. opencode does not get the variable.

On each tick of the 30-second timer that already reads the token usage:

1. Read `findings.json` with the same checks as at the end of the scan. The file
   is hostile input. Skip a file that is missing, not valid or not changed since
   the last update that was sent.
2. Build the same envelope as at the end, with status `partial` and the reason
   `the scan is still running`. It has the findings, the coverage, the state
   files and the tokens used so far. Redaction and size limits are the same.
3. POST it with the bearer token, in the background, one at a time, with a
   30-second limit and no retry.

| Answer | What pergent does |
|---|---|
| 2xx | Remembers this version as sent |
| 401, 404, 405, 409 | Sends no more updates in this scan |
| 413, 422 | Skips this version and goes on with the next one |
| Anything else, or no answer | Tries again on the next tick |

pergent logs each sent update with its number of findings, and the first failure
of each kind. A failed update never changes the exit code or the final result.
Before pergent sends the final result, it stops an update that is under way.

### 3. pergent: a broken file at the end

The model can break a valid file later, for example when it stops in the middle
of a write. pergent keeps the last valid version it saw in memory, with its state
files. When the file at the end is missing or not valid, the final result uses
that version. The scan is then `partial`, never `complete`. The reason is the
usual one, plus `the findings are from an earlier update`.

pergent reads the file during the scan only when updates are on. With an empty
`PERGENT_SCAN_UPDATE_URL`, a broken file at the end fails the scan, as today.

### 4. pergent.sh: take an update

New route: `POST /security-scans/{id}/update`.

- It uses the scan's token but does not spend it.
- The body limit is 12 MiB, as for a result. A larger body is 413, and the scan
  goes on.
- The envelope gets the same checks as a result: secrets are withheld, and the
  commit, the categories and the findings must fit the scan. The status must be
  `partial`. A body that fails a check is 422, and the last good update stays.
- A wrong or spent token is 401. A scan that ended during the call is 409.

A new table keeps one row per scan. Migration `0075`, or the next free number:

| Column | Meaning |
|---|---|
| `scan_id` | Primary key, deleted with its scan |
| `received_at` | When pergent.sh took it |
| `envelope` | The checked envelope as `json`, after secrets are withheld. Not `jsonb`: that adds spaces, so a big envelope could pass the size check once and fail it later. |

An update replaces the row only while the scan runs. The row is deleted in the
transaction that ends the scan, when a scan goes back to the queue, and when its
Job starts. An update does not touch the findings list, the counts or the usage.

### 5. pergent.sh: how a scan ends

| End | Result |
|---|---|
| pergent sends a result | That result, as today. The update is dropped. |
| No result, an update exists | `partial`, with the update's findings, coverage, state and tokens |
| No result, no update | As today |

"No result" means every end that pergent.sh decides itself for a started scan:
the Job failed or is gone, the scan passed its deadline, or a cancelled scan sent
nothing. The last one is every cancel on Substrate, where the findings are lost
today.

The reason is today's text plus `the findings are from the last update`. A
cancelled scan has the plain reason `cancelled`, the same as a cancelled scan
that sent its result.

These findings go through the same function as a normal partial result. So they
are added to the findings list, nothing is marked as fixed, and **Continue** can
start from this scan.

A result that pergent.sh can't use still fails the scan, as today.

### 6. pergent.sh: the Job

A scan's Job gets `PERGENT_SCAN_UPDATE_URL`. It is a variable and not a flag, so
an older image ignores it and no version check is needed. On Substrate the URL
gets the actor's callback base, like the source and result URLs. The network
rules do not change, because the host is the same.

### 7. pergent.sh: the scan page

`GET .../security/scans/{id}` gets `early`: null, or the time of the update and
its findings. Only a running scan has it. Each finding has its severity, title,
file, line, description and the **Needs validation** mark. It has no id, because
it is not in the findings list yet.

While the scan runs, the page shows a card above the log:

```text
Early results                                  Updated 2 minutes ago
The scan is still running. This list can change until it ends.

High     SQL injection in the search filter       internal/search/query.go:88
Medium   Session stays valid after a logout       internal/auth/session.go:41
```

A click on a row opens its description. With an empty list the card says `No
findings so far.` With no update there is no card. The page already asks again
every 10 seconds while a scan runs. When the scan ends, the card goes away and
**New findings** shows the result.

People who can open the scan page today can see early results. No one else can.

## Compatibility and rollback

- New pergent.sh, old image: the variable is ignored, and scans work as today.
- Old pergent.sh, new image: the variable is not set, so no update is sent.
- The migration only adds a table. The previous release does not read it. A
  row of a scan that ends during a rollback stays there, and nothing reads it.
- pergent.sh rolled back during a scan: the update route is gone, pergent gets a
  404 and stops sending. The final result still arrives.

## Tests

- pergent, unit: a changed file is sent once; an unchanged, missing, invalid or
  half-written file is not; each answer in section 2; a slow update does not
  block the timer or the final result; a broken file at the end uses the last
  valid version and is never complete; a `sarif` skill sends nothing; the token
  is never in opencode's environment.
- pergent, real opencode with the fake model: the model writes the file early,
  goes on, and pergent sends 2 updates and then the final result. No paid call.
- pergent.sh: the route's answers, the stored row, a secret in an update, a final
  result that arrives together with an update, each end in section 5, no fixed
  findings after an update, Continue from such a scan, the Job's variable on
  Kubernetes and Substrate, the API view and the page.
- The full suites run in CI only.

## Docs

- pergent: `docs/concepts/security-scan.md`.
- pergent.sh: `docs/concepts/security-scan.md` (the scan page, **Cancel** and
  "Why a scan ends partial or failed"), `openapi.yaml`, `docs/upgrading.md`.

## Order

1. pergent: sections 1 to 3, then a release.
2. pergent.sh: sections 4 to 7, with the default images and `go.mod` on that
   release.

## Risks

- **The model may not send early.** Only a real scan can show how well it follows
  the sentences. A change of the wording needs a new pergent image, but no other
  code. The owner starts the first real run.
- **An early finding can be wrong.** The skill checks its records once more near
  the end and can change or remove one. The page says that the list can change.
  A scan that dies keeps the version it had.
- **Tokens can be too low.** A scan that dies counts the tokens up to its last
  update, not the ones after it. Today it counts none. With compaction on, the
  tokens of summaries are missing from an update too.
