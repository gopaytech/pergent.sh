# Context compaction, part 1: pergent CLI

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `pergent` reviews and scans can compact a full context and continue, when `--compaction` is on.

**Architecture:** The generated opencode config turns opencode's own compaction on. The agent prompt repeats the task and the attached file paths, because opencode never summarizes the system prompt. After a run, pergent reads the saved session with `opencode session export` and reports the count.

**Tech Stack:** Go, opencode 2.3.2 (pinned), the fake model server in `cmd/fakemodel_test.go`.

**Spec:** `docs/superpowers/specs/2026-12-25-context-compaction-design.md` in the pergent.sh repo, sections 1 to 5.

**Repo:** pergent. New branch `feat/context-compaction` from `origin/master`. File paths below are in that repo.

## Global Constraints

- Off by default. With the setting off, the generated config, the prompt and the JSON results are byte for byte what they are today.
- On means exactly `"compaction": {"auto": true, "background": false}`.
- Flag `--compaction`, variable `PERGENT_COMPACTION`. The flag wins.
- `schema_version` stays 1.
- Never a false pass: a run whose compaction failed is a failed run.
- Never log the export, a summary or any model text.
- No paid model call. No container and no database.
- Run only the named tests locally. The full suite runs in CI.
- Real-binary tests need `PERGENT_TEST_OPENCODE`. Locally, use a checksum-checked opencode 2.3.2 in a temp directory. Install nothing.
- Commit with `git commit -s`. Push, PR and release only when the owner says so. Never merge.
- The repo is public: easy English, no em dashes, no employer or internal names.

## Review Focus

1. A model opencode does not know, with no limits set: opencode can't compact early, but a provider refusal must still recover (Task 1).
2. A long run that compacts twice: it completes and the count is 2 (Task 1).
3. SIGTERM during a run: pergent must not spend 15 seconds on the export before it delivers (Task 4).
4. An attached file path with a newline or a backtick: it must not add lines to the system prompt (Task 3).
5. A scan with a follow-up message: both runs share a session, so compactions are counted once (Task 5).

---

### Task 1: Prove opencode's compaction with the real binary

This task is a gate. If the review or the scan case does not complete, stop. Report what opencode did, and go back to the design with the owner.

**Files:**
- Modify: `cmd/fakemodel_test.go`
- Create: `cmd/compaction_e2e_test.go`

**Interfaces:**
- Consumes: `requireOpencode`, `useFakeModel`, `newScanE2E`, `scanE2E.options`, `requireCompleted`, `config.GenerateOpenCodeConfigWith`, `runner.Run`, `runner.NewDataDir`.
- Produces, on `fakeModel`:
  - `promptTokens map[int]int`: the `prompt_tokens` reported for turn N (default 100, as today).
  - `overflows int`: how many requests with tools, from turn 2 on, get the "overflow" 400 before replies are normal again.
  - `summaryStatus int`: when set, a summary request gets this HTTP status and the "quota" body for 429, else the "error500" body.
  - `afterSummary func(n int, r fakeRequest) []fakeCall`: calls for a request with tools after summary number n. Nil gives the final answer.
  - `Summaries() int`: how many summary requests got a summary.
- Produces: `forceCompaction(t, configPath string)`, which rewrites a generated config's `compaction` to the "on" value. Task 2 removes it.

A summary request is one whose last user message contains `structured summary that will be given to another agent` or `Update the existing checkpoint`. Check this before every mode and every turn script. The reply is plain text that uses the headings of opencode's template, starting with `## Objective`, and holds the marker `SUMMARY-MARKER-<n>`.

The turn number is counted from the messages in the request, so it starts again after a summary. That is why `afterSummary` exists: without it a script would replay and compact forever.

- [ ] **Step 1: Extend the fake model** with the fields above. Existing tests must not change.

- [ ] **Step 2: Write the tests.** Shared setup: context limit 100000, output limit 8000, a repo with 3 text files of about 60 KB, turns 0 to 2 that each read one file, and `promptTokens: {2: 95000}`. The files must be this large, because opencode keeps the last 15,000 tokens and fails with "Nothing to compact yet" when there is nothing older.

| Test | Setup | Assertions |
|---|---|---|
| `TestOpencodeE2E_CompactsAndContinues/review` | review config | `Status == StatusCompleted`; `Output` holds the fake's findings block; `Summaries() == 1`; a request after the summary holds `SUMMARY-MARKER-1`; every stdout session id is the same |
| `.../scan` | `newScanE2E(t, m, "write")` | the same |
| `.../twice` | review; `afterSummary` replays the 3 reads for n = 1 | completed; `Summaries() == 2` |
| `TestOpencodeE2E_ExportShowsCompaction` | the review case with a kept `DataDir` | `opencode session export --standalone <id>` with `ReadStats`'s environment exits 0; its JSON has 1 message with `type` `compaction`, `status` `completed`, and `tokens.input > 0` |
| `TestOpencodeE2E_OverflowRecovers/once` | `overflows: 1`, both limits 0, no `promptTokens` | completed; `Summaries() == 1` |
| `.../twice in a row` | `overflows: 2` | failed; cause kind `context_overflow` |
| `TestOpencodeE2E_CompactionFails/quota` | `summaryStatus: 429` | failed; cause kind `opencode_error`; provider class quota |
| `TestOpencodeE2E_CompactionOff` | no `forceCompaction`, `overflows: 1` | failed; `context_overflow`; `Summaries() == 0` |

- [ ] **Step 3: Run them.**

Run: `PERGENT_TEST_OPENCODE=<path> go test ./cmd -run 'TestOpencodeE2E_(Compact|Export|Overflow)' -count=1 -v`
Expected: PASS. A failure in a detail such as the error's name is a fact to record in the test. A run that does not continue after the summary is the stop condition above.

- [ ] **Step 4: Write down the facts** in a comment at the top of `cmd/compaction_e2e_test.go`: the error name and message of a failed summary in the run's JSON output, and whether `opencode stats` counts the summary's tokens. Task 4 and Task 5 use them.

- [ ] **Step 5: Commit** `test: prove opencode compaction with the real binary`

---

### Task 2: The setting

**Files:**
- Modify: `internal/config/opencode.go`, `internal/config/scan.go`, `internal/config/resolver.go`, `internal/review/review.go`, `cmd/main.go`, `cmd/agent.go`, `cmd/scan.go`, `cmd/compaction_e2e_test.go`
- Test: `internal/config/opencode_test.go`, `internal/config/scan_test.go`, `internal/config/resolver_values_test.go`, `internal/config/agent_test.go`, `cmd/agent_test.go`, `cmd/scan_test.go`
- Docs: `docs/reference/configuration.md`, `docs/concepts/agent-mode.md`, `docs/concepts/multi-review.md`, `docs/concepts/security-scan.md`, `docs/concepts/sandbox.md`, `CLAUDE.md`

**Interfaces:**
- Produces:
  - `config.OpenCodeOptions.Compaction bool`, `config.ScanOptions.Compaction bool`
  - `config.Options.Compaction, CompactionSet bool`, `config.Config.Compaction bool`
  - `config.ResolveBool(flagVal, flagSet bool, envKey string, defaultVal bool, getenv func(string) string) (bool, error)`: today's `resolveBool` with `getenv`, exported because `parseScan` takes its own `getenv`. Its error text does not change.
  - `review.Request.Compaction bool`, `scanInputs.compaction bool`
  - `openCodeCompaction{Auto bool "auto"; Background *bool "background,omitempty"}`

- [ ] **Step 1: Write the failing tests**
  - `TestGenerateOpenCodeConfig_LimitsAndCompaction`: with `Compaction: true`, the `compaction` object equals `{"auto": true, "background": false}`. With false it equals `{"auto": false}`, with no `background` key. The golden in `TestGenerate_Unchanged` does not change.
  - `TestScanConfigCompaction`: the same 2 cases for `GenerateScanConfig`.
  - `TestResolve_Compaction` and `TestParseScanCompaction`: nothing set is false; env `true` is true; flag `--compaction=false` beats env `true`; env `maybe` gives `PERGENT_COMPACTION="maybe" is not true or false`.
  - `TestAgentRequestCompaction`: the flag reaches `review.Request`, and a `--multi-review` run accepts it.
- [ ] **Step 2: Run** `go test ./internal/config ./cmd -run 'Compaction' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.** Register the flag in the 3 flag sets with the help text `Summarize the conversation and continue when the model's context is full (off by default; $PERGENT_COMPACTION)`. Pass it on in `runWith` and in the `GenerateScanConfig` call. In `cmd/main.go`, when it is on and `config.GeneratesConfig()` is false, print once: `Warning: --compaction has no effect: opencode runs with its own config`. Replace the 2 code comments that say why compaction is off.
- [ ] **Step 4: Replace `forceCompaction`** in the Task 1 tests with the new options, and delete it.
- [ ] **Step 5: Run** the tests of Step 2 and Task 1 Step 3. Expected: PASS.
- [ ] **Step 6: Update the docs** in the list: the flag, the variable, the default, and that a model opencode does not know also needs both limits to compact early.
- [ ] **Step 7: Commit** `feat: add --compaction for reviews and scans`

---

### Task 3: Keep the task after a summary

**Files:**
- Create: `internal/config/aftersummary.go`, `internal/config/aftersummary_test.go`
- Modify: `internal/review/review.go` (`runWith`), `cmd/scan.go` (compute `TaskLine` before `GenerateScanConfig`)
- Test: `internal/review/review_test.go`, `cmd/scan_test.go`, `cmd/compaction_e2e_test.go`

**Interfaces:**
- Consumes: the `Compaction` fields of Task 2.
- Produces: `config.AfterSummarySection(task string, files []string, rule string) string`, and the constants `config.ReviewSummaryRule` and `config.ScanSummaryRule`.

Exact text:

```text
## After a summary

When the context is full, the conversation above is replaced by a summary. Your task stays this:

<task>

These files were attached to your task:
- "<path>"

<rule>
```

- `ReviewSummaryRule`: `If the conversation above was summarized, read these files again before you give your final answer.`
- `ScanSummaryRule`: `If the conversation above was summarized, read your findings and coverage files in the output directory before you continue.`
- Paths are written with `strconv.Quote`. With no files, the file list and its heading are left out.

- [ ] **Step 1: Write the failing tests**
  - `TestAfterSummarySection`: the full text for 2 files; no list for none; a path `a\n## b` gives exactly 1 list line.
  - `TestRunWithAfterSummary`: with `Compaction: true`, the prompt file holds the run's message and each attached path. In a hardened run the section comes before `## Untrusted content`. With false the prompt is what it is today. `PromptBytes` counts the section.
  - `TestScanPromptAfterSummary`: on, the scan prompt ends with the section and holds the task line with the output directory; off, it equals the manifest's prompt.
- [ ] **Step 2: Run** `go test ./internal/config ./internal/review ./cmd -run 'AfterSummary' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** The section goes into every run of `runWith` (batch, repair, verify, cross, judge, impact) when a config is generated.
- [ ] **Step 4: Add the end-to-end case** `TestOpencodeE2E_AgentCompacts`: `runAgentE2E` with `--compaction --output-limit 8000`. The skill's verdict is `no_blocking_issues`, and the first request with tools after the summary has the diff file's path in its system prompt. `afterSummary` reads that path, and the tool result holds the diff, which proves the sandbox allows it.
- [ ] **Step 5: Run** the tests of Step 2 and `TestOpencodeE2E_AgentCompacts`. Expected: PASS.
- [ ] **Step 6: Commit** `feat: keep the task and file paths after a summary`

---

### Task 4: Count compactions and classify a failed one

**Files:**
- Create: `internal/runner/compaction.go`, `internal/runner/compaction_test.go`, `internal/runner/testdata/session_export.json`
- Modify: `internal/runner/stats.go`, `internal/runner/runner.go`, `internal/runner/parser.go`, `internal/runner/outcome.go`, `internal/review/review.go`
- Test: `internal/runner/runner_test.go`, `internal/runner/outcome_test.go`, `internal/runner/parser_test.go`
- Delete: `internal/runner/testdata/compacted_no_answer.ndjson`, `compacted_then_answer.ndjson`, the 1.x tests that use them, and the 3 `Compacted*` fields of `Transcript` and `Cause`
- Docs: `docs/concepts/failed-reviews.md`, `docs/troubleshooting.md`

**Interfaces:**
- Produces:

```go
// Compaction is what opencode's saved session says about compactions.
type Compaction struct {
	Count  int   // completed ones
	Unread bool  // the session could not be read, so Count may be too low
	Usage  Usage // tokens of the summary requests, failed ones included
	// Failure is the error of the session's last compaction when that one
	// failed, nil otherwise. It only names a cause: see EventError.
	Failure *EventError
}
func (c Compaction) Add(o Compaction) Compaction // sums; Unread is either's; Failure is o's
func ParseCompactions(r io.Reader) (Compaction, error)
func ReadCompactions(ctx context.Context, dataDir, sessionID string) (Compaction, error)
```

  - `runner.Options.Compaction bool`: read the count after each attempt.
  - `RunResult.Compaction *Compaction`: nil when `Options.Compaction` is false, else the sum of all attempts. Its `Usage` is also added to `RunResult.Usage`.
  - `Cause.Compactions int`.

Rules:
- `ReadStats` and `ReadCompactions` share one helper that builds the command with the closed environment.
- `ReadCompactions` refuses a session id that does not match `^ses_[A-Za-z0-9]+$`, so an id can't be read as a flag. It has a 15-second limit of its own and reads at most 64 MiB. `ParseCompactions` decodes `messages` one by one and keeps only `type`, `status`, `tokens` and `error` (`type`, `message`, `status`, `response.body`). `tokens` is missing when the provider refused the summary: that is 0, not an error.
- `runAttempt` reads before it removes its data directory, with `context.WithoutCancel`, so a run that timed out is still read.
- When the caller's context was cancelled (a signal, not a deadline), it does not read and sets `Unread`.
- An attempt that named no session is `Compaction{}`: nothing ran.
- A read error sets `Unread` and logs `Warning: could not check if the context was compacted`, with no text from opencode.
- An error event whose name starts with `compaction.` is `CauseContextOverflow`. Its message is `The model's context was full, and opencode could not summarize it.` A provider error during a summary keeps today's class.
- opencode hides a summary that failed while it recovered from an overflow: its error event is the first overflow. So when an attempt's cause is `CauseContextOverflow` and `Failure` is set, classify `Failure` with the same code instead. A quota or key error then gives `CauseOpencodeError` with its provider class, and pergent.sh can move to the next model. A `compaction.` error, or another overflow, stays `context_overflow`. `Failure.ResponseBody` is only read to classify, as in `EventError`.
- The "no answer" message with `Compactions > 0` is `opencode compacted the context 2 times, and the run ended before the model produced a review.` (`1 time` for one).

- [ ] **Step 1: Write the failing tests**
  - `TestParseCompactions`: none; 2 completed and 1 failed gives `Count` 2 and the tokens of all 3; a running one counts nothing; no `messages` key, a negative token count, cut-off JSON and plain text are errors.
  - `TestReadCompactionsCommand`: args `session export --standalone ses_abc`, no key or token in the environment, and its own empty directory.
  - `TestReadCompactionsRefuses`: ids `--help`, `ses_a b` and empty; an opencode that exits 1; output over the limit; a context that ends.
  - `TestRunCompaction`: off gives nil and starts no second process; on sums over a retried attempt and adds the tokens to `Usage`; a failed read gives `Unread` and the run still completes; a cancelled run starts no export and has `Unread`; no session id gives a zero value.
  - `TestClassifyCompactionError`: `compaction.failed` is `context_overflow` with the message above; a quota error keeps its class.
  - `TestRunHiddenSummaryFailure`: the event is an overflow; an export whose last compaction failed with `provider.quota` gives class quota, one with `compaction.failed` gives the message above, and one whose last compaction completed keeps the plain overflow.
  - End to end, `TestOpencodeE2E_OverflowSummaryQuota` in `cmd/compaction_e2e_test.go`: `overflows: 1` and `summaryStatus: 429` give class quota.
- [ ] **Step 2: Run** `go test ./internal/runner -run 'Compact' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement**, remove the 1.x detection, and set `Options.Compaction` in `runWith` only when a config was generated.
- [ ] **Step 4: Switch** `TestOpencodeE2E_ExportShowsCompaction` to `runner.ReadCompactions`.
- [ ] **Step 5: Run** `go test ./internal/runner ./internal/review -count=1` and the Task 1 tests. Expected: PASS.
- [ ] **Step 6: Update the 2 docs**, then **commit** `feat: count compactions and classify a failed one`

---

### Task 5: Report it in results

**Files:**
- Modify: `internal/review/usage.go`, `internal/review/review.go`, `internal/review/impact.go`, `internal/review/multireview.go`, `internal/result/usage.go`, `internal/scan/envelope.go`, `cmd/scan.go`
- Test: the `_test.go` files next to them
- Docs: `docs/agent-result-schema.md`, `docs/concepts/security-scan.md`, `CLAUDE.md`

**Interfaces:**
- Consumes: `runner.Compaction`, `RunResult.Compaction`, `runner.ReadCompactions`.
- Produces:
  - `result.Compaction{Count int "count"; Unread bool "unread"}`
  - `result.Run.Compaction *Compaction` with `json:"compaction,omitempty"`
  - `scan.Envelope.Compaction *result.Compaction` with `json:"compaction,omitempty"`, and `scan.EndInput.Compaction *runner.Compaction`
  - `review.RunUsage.Compaction *runner.Compaction`
  - `compactionNotes(runs []RunUsage) []string`
  - `scanDeps.Compactions`, with the signature of `runner.ReadCompactions`
  - `(u scan.Usage) AddCompaction(provider, model string, t runner.Usage) scan.Usage`: adds `t` to `Tokens`, and to the row of `provider` and `model` in `Models`. When `Models` has rows but not that one, it appends a row with 0 steps. When `Models` is empty, only `Tokens` changes. pergent.sh counts quotas from the rows.

Notes, from the sum over a skill's runs:
- `The context was full 2 times, so the model continued from a summary.` (`1 time` for one)
- `pergent could not check if the context was compacted.` when any run is unread
- Both can appear. With 0 and nothing unread there is no note.

- [ ] **Step 1: Write the failing tests**
  - `TestCompactionNotes`: nil runs, 0, 1, 2 over 2 runs, unread, and 1 plus unread.
  - `TestRunSkillCompactionNote`: a compacted batch with no findings has the verdict `no_blocking_issues`, the note, and `runs[0].compaction` equal to `{"count":1,"unread":false}`. An impact run and a judge run get the note too.
  - `TestMultiReviewKeepsCompactionNote`: a reviewer's note is in the merged result.
  - `TestResultWithoutCompaction`: off, the JSON has no `compaction` key in `runs` or in the scan envelope.
  - `TestScanCompaction`: on, the reader is called once after the follow-up, with the first run's session id, and a scan that would be `complete` stays `complete`. A reader error gives `{"count":0,"unread":true}`. After a signal the reader is not called and `unread` is true. The summary's tokens are added for every usage source, because `opencode stats` leaves them out.
  - `TestUsageAddCompaction`: the matching row, no matching row, no rows, and a zero `t` that changes nothing.
- [ ] **Step 2: Run** `go test ./internal/review ./internal/result ./internal/scan ./cmd -run 'Compaction' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.** `runScan` leaves `runner.Options.Compaction` false and calls the reader itself, because the first run and the follow-up share one session.
- [ ] **Step 4: Extend** `TestOpencodeE2E_AgentCompacts`: the delivered result has the note and count 1.
- [ ] **Step 5: Run** the tests of Step 2 and all `TestOpencodeE2E_.*Compact` tests. Expected: PASS.
- [ ] **Step 6: Update the docs**, then **commit** `feat: report compactions in review and scan results`

---

### Finish

- [ ] `gofmt -l .` prints nothing, `go vet ./...` passes, and the name scan prints nothing.
- [ ] Stop and ask the owner before the push and the PR. CI runs the full suite and the real-binary suite.
- [ ] After the owner merges, ask before the release. A new feature is a minor version, so v0.18.0 if v0.17.0 is still the newest. Part 2 needs this release and its 2 image digests.
