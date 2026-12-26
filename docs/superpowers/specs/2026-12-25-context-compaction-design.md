# Compact when the context is full: design

Status: the owner agreed to the approach on 2026-12-25. The owner reviews this
document before the plan is written.

Changes two repos: the pergent CLI first, then pergent.sh.

## Why

pergent turns opencode's compaction off. When a run fills the model's context,
the provider refuses the next request and the run ends with a context overflow
error. With a 1M model this is rare. With a smaller model, such as 200k, a long
scan or a large review can reach the limit and give no result.

Compaction was turned off because opencode 1.x added its own "continue" message
after a summary, and some runs then ended with no review. The opencode 2.3.2
source has no such message after a compaction.

## Goals, non-goals, anti-goals

- **Goal:** a review or a scan can go on after its context is full.
- **Goal:** the owner of a model entry turns this on for that entry. It is off
  by default, so an upgrade changes nothing.
- **Goal:** the result says how many times the run compacted.
- **Non-goal:** settings for the threshold, the summary size or a separate
  summary model.
- **Non-goal:** a different setting for reviews and scans on one entry. Use 2
  entries for that.
- **Non-goal:** resuming a run in a new Job.
- **Anti-goal:** a false pass. A run whose compaction fails is a failed run.
- **Anti-goal:** a summary that makes the model forget its task or its diff.

## Decisions

| Question | Decision | By |
|---|---|---|
| Which runs | Reviews and scans | owner |
| Where the switch is | The model entry | owner |
| Default | Off | owner |
| Result of a compacted review | Counts like any other, with a note | owner |
| Result of a compacted scan | Can be `complete`: findings and coverage are on disk | proposed, owner did not object |
| Background summaries | Off, because an unused one still costs tokens | this document |

## Approaches

| Approach | Trade-off | Picked |
|---|---|---|
| A. A switch on the model entry | Fits, because context size belongs to the model. One entry gives reviews and scans the same setting. | **Yes** |
| B. No switch, always on | Fewest parts. Can't be turned off for one model. | No |
| C. A global or repository setting | Easy to find. One repository can use models of different sizes. | No |

## What opencode 2.3.2 does

Read from its source. Not run yet; section 1 proves it.

- Before each step it compares the context with the window. It compacts when
  less than 15% of the window is free, or less than 16,000 tokens.
- It writes a summary, keeps about the last 15,000 tokens, and continues the
  same run.
- When the provider refuses a prompt as too long, it compacts and tries that
  step once more.
- It can't compact early for a model whose window it does not know. Only the
  retry after a refusal works then.
- The system prompt is not summarized. User messages are, including pergent's
  task message and the attached files.
- A failed compaction fails the step.
- `opencode run --format json` does not show a compaction. The saved session
  does, as messages of type `compaction` with a status and token counts.

## Design

### 1. Prove it first (pergent, `cmd/opencode_e2e_test.go`)

These tests use the real opencode binary and the fake model server, like the
other tests in that file. They make no paid call. They come before the rest:
if test 1 or 2 fails, stop and come back to this design.

1. A review with a small window compacts, continues in the same session and
   returns a valid answer.
2. The same for a scan.
3. `opencode session export <id> --standalone` on the kept data directory
   shows the compaction.
4. A provider refusal compacts once and continues. A second refusal of the
   same step ends the run.
5. A summary request that fails ends the run as failed.
6. With the setting off, an overflow ends the run as today.

### 2. pergent: the setting

| | |
|---|---|
| Flag | `--compaction` |
| Variable | `PERGENT_COMPACTION`, `true` or `false` |
| Default | off |
| Commands | CI review, `agent` (also multi-review and judge), `scan` |

The flag wins over the variable. A value that is not a boolean is a config
error, as for other variables.

On, the generated config has `compaction: {auto: true, background: false}`.
Off, it has `auto: false`, as today. When a review uses the user's own opencode
config, pergent generates none, so the setting does nothing and pergent logs
one line that says so.

### 3. pergent: keep the task after a summary

Each run already gets its own generated config. With compaction on, its agent
prompt gets a new section, `After a summary`. It holds:

- the run's task message;
- the paths of the run's attached files, never their content;
- this rule for a review: "If the conversation above was summarized, read these
  files again before you give your final answer."
- this rule for a scan: "If the conversation above was summarized, read your
  findings and coverage files in the output directory before you continue."

The review sandbox already lets the model read pergent's temporary files, so
permissions do not change. With compaction off, the prompt does not change.

### 4. pergent: count and report

After each opencode run with compaction on, pergent reads the session with
`opencode session export`. It uses the same closed environment as `ReadStats`,
a 15-second limit and a size limit. It keeps only the status and the token
counts of `compaction` messages, plus the error of a failed one to name the
cause, and never logs the export. It must read before
the run's data directory is removed.

| Output | Change |
|---|---|
| Review result, each `runs[]` item | New optional `compaction: {"count": 2, "unread": false}` |
| Review result, `notes` | "The context was full 2 times, so the model continued from a summary." |
| Review tokens | The summary's tokens are added, so quotas count them |
| Scan envelope | The same `compaction` object, for the main session only |
| Scan tokens | The summary's tokens are added to the total and to the main model's row: `opencode stats` leaves them out |

- With the setting off, `compaction` is absent.
- If the export can't be read, `unread` is true and the review note is "pergent
  could not check if the context was compacted." The result still counts.
- In a multi-review, the notes of the reviewers and the judge stay in the
  merged result.
- `schema_version` stays 1, because the field is optional.

The old detection of opencode 1.x compaction in `internal/runner/parser.go` and
`outcome.go` is removed. The "no answer" message uses the new count.

### 5. pergent: when compaction fails

- If the summary failed because of a provider error such as quota or
  authentication, the run keeps that cause, so pergent.sh can move to the next
  model entry as today. When the summary failed while opencode recovered from
  an overflow, opencode reports only the overflow. pergent then takes the
  provider error from the export.
- Any other compaction failure is `context_overflow`, and the message says that
  the summary failed.

### 6. pergent.sh: the model entry

| Place | Change |
|---|---|
| Database | New migration: `compaction boolean NOT NULL DEFAULT false` on `llm_models` and `team_models` |
| Config file | `llm.compaction` and the same key in each `llm.fallbacks` item |
| API and `openapi.yaml` | `compaction` on global and team entries, read and write |
| Audit | A change is listed with the other edits of the entry |
| Who may change it | Whoever may change the entry's context window |

On the form, a checkbox below **Context window** and **Max output**:

> **Compact when the context is full**
> The model writes a summary and continues, instead of failing. Turn this on
> for a model with a small context window. If opencode does not know this
> model, also set Context window and Max output.

The entry is not refused when the two sizes are empty, because opencode knows
the sizes of many models.

### 7. pergent.sh: Jobs and results

- A Job gets `PERGENT_COMPACTION=true` when the entry has it on and the image is
  new enough. The check works like the one for the context window: a new minimum
  version, compared with `jobs.image` for reviews and `jobs.security_image` for
  scans. It is a variable and not a flag, because an old image ignores it.
- It applies to reviews, each reviewer and the judge of a multi-review, scans,
  and runs on Substrate. After a fallback, the next entry's setting applies.
- With an older image, the form says that Jobs do not use the setting.
- A review shows the note from its result. The posted comment has it, but the
  review's page did not show skill notes. The page now has a `compactionNotes`
  field for these notes only.
- A scan's page shows "Compacted 2 times", or "Could not check for compaction".
  The scan stores this value.

## Compatibility and rollback

- New pergent.sh with an old image: the variable is not sent.
- Old pergent.sh with a new image: compaction stays off.
- The migration only adds columns. A previous release ignores them.
- A config file with `llm.compaction` breaks a rollback, because the previous
  release refuses unknown keys. `docs/upgrading.md` says so.

## Tests

- pergent: the 6 tests in section 1, plus unit tests for the flag and variable,
  the generated config, the prompt section, the export reader (none, several,
  failed, too large, not JSON, timeout), notes, tokens and failure causes.
- pergent.sh: the store, the config file, the API, the audit, the image check,
  the Job's variables for each kind of Job, the form and the scan page.
- The full suites run in CI only.

## Docs

- pergent: `CLAUDE.md`, `docs/reference/configuration.md`,
  `docs/concepts/sandbox.md`, `security-scan.md`, `failed-reviews.md`,
  `agent-mode.md`, `docs/troubleshooting.md`, `docs/agent-result-schema.md`.
- pergent.sh: `docs/concepts/models.md` (it says that compaction is always
  off), `docs/reference/configuration.md`, `docs/upgrading.md`.

## Order

1. pergent: the tests in section 1, then the change, then a release.
2. pergent.sh: the change, with the minimum version and the default images set
   to that release.

## Risks

- **Quality.** A summary loses details, and the model may not read the files
  again. The note tells people that this happened.
- **Cost.** Each summary is one more large model call. A run that compacts can
  also run longer. The step limit and the time limit do not change.
- **Not tested with a real model.** The fake model proves that the run
  continues, not that the summary is good. The owner starts the first real run.
