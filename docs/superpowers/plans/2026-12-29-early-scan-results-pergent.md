# Early scan results, part 1: pergent CLI

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** While a scan runs, pergent sends each valid version of `findings.json` to pergent.sh.

**Architecture:** The 30-second timer that reads the token usage also starts a background check of `findings.json`. A new valid version becomes a normal envelope with status `partial` and is POSTed once. pergent keeps the last valid version in memory and uses it when the file is broken at the end.

**Tech Stack:** Go, opencode 2.3.2 (pinned), the fake model server in `cmd/fakemodel_test.go`.

**Spec:** `docs/superpowers/specs/2026-12-26-early-scan-results-design.md` in the pergent.sh repo, sections 1 to 3.

**Repo:** pergent. New branch `feat/early-scan-results` from `origin/master`. File paths below are in that repo.

## Global Constraints

- The variable is `PERGENT_SCAN_UPDATE_URL`. Empty means off: nothing is read during the scan, and every result is what it is today.
- It needs `PERGENT_RESULT_TOKEN`. opencode gets neither of them.
- Only a skill of the `cloudflare-findings` format sends updates.
- An update never changes the exit code, never delays the final result, and never makes a scan `complete`.
- Reason texts, exact: `the scan is still running` and `the findings are from an earlier update`.
- `findings.json` is hostile input. Read it only through `scan.ReadOutFile`.
- Logs hold no model text, no token and no URL.
- No new flag, no new tool for the model, and no change in the pinned skill.
- No paid model call. No container and no database.
- Run only the named tests locally. The full suite runs in CI.
- Real-binary tests need `PERGENT_TEST_OPENCODE`. Locally, use a checksum-checked opencode 2.3.2 in a temp folder. Install nothing.
- Commit with `git commit -s`. Push, PR and release only when the owner says so. Never merge.
- The repo is public: easy English, no em dashes, no employer or internal names.

## Review Focus

1. The model rewrites the file while pergent reads it: findings of one version must not go out with state files of another (Task 1).
2. The last valid version says `run_status: complete`, then the model breaks the file: the scan is still `partial` (Task 1).
3. pergent.sh is slow or does not answer when the scan ends: the final result goes out at once (Task 2).
4. An update that holds a secret from the environment: it is redacted, as in the final result (Task 2).
5. The follow-up run breaks a file that an update already sent: the reason names the earlier update, not the follow-up (Task 1).

---

### Task 1: Envelopes for an update and for a broken file

**Files:**
- Create: `internal/scan/update.go`, `internal/scan/update_test.go`
- Modify: `internal/scan/envelope.go`
- Test: `internal/scan/envelope_test.go`

**Interfaces:**
- Consumes: `readReport`, `Convert`, `ReadState`, `build`.
- Produces:

```go
// Snapshot is one version of the report and what was beside it.
type Snapshot struct {
	Digest string // SHA-256 of the report file, in hex
	Out    Converted
	State  map[string]string
}

// ReportDigest is the digest of the report file; ok is false when
// ReportMissing is true.
func ReportDigest(m Manifest, outDir string) (digest string, ok bool)

// ReadSnapshot reads the report and the state files. ok is false when the
// report is missing or changed during the read. Out.Valid says if it can be used.
func ReadSnapshot(m Manifest, schema *jsonschema.Schema, outDir string) (s Snapshot, ok bool)
```

  - `StopRunning Stop`, added after `StopSource`: always `partial`, with the reason `the scan is still running`.
  - `EndInput.Earlier *Snapshot`: the last valid version pergent saw, or nil.

`ReadSnapshot` takes the digest before and after it reads the rest. If they differ, `ok` is false.

`build` uses `Earlier` only when `Out.Valid` is false and `Stop` is not `StopSetup` or `StopSource`. Then its `Out` and `State` replace those of the input, the status is `partial`, and the reasons are the usual one (for `StopNone`, the `Problem` of the broken file), then `the findings are from an earlier update`. The follow-up reason is left out in that case.

- [ ] **Step 1: Write the failing tests**
  - `TestReadSnapshot`: the fixtures give `ok`, `Out.Valid`, 2 results and both state files. A missing file, a link and a FIFO give `ok == false`. A cut JSON file gives `ok == true` and `Out.Valid == false`. The digest changes with the content, and equals `ReportDigest`.
  - `TestReadSnapshotTorn`: a package variable `afterRead func()`, nil outside this test, runs between the read and the second digest. When it changes the file, `ok` is false.
  - `TestBuildRunning`: `StopRunning` with valid findings is `partial`, `the scan is still running`, 1 result, also when `RunStatus` is `complete`.
  - `TestBuildEarlier`, a table. `Earlier` has 1 result, `RunStatus: "complete"`, coverage 2 of 2 and a state file:

| `Stop` | `Out` | Other | Status | Reason |
|---|---|---|---|---|
| `StopNone` | missing | | `partial` | `findings.json is missing; the findings are from an earlier update` |
| `StopNone` | bad schema | | `partial` | `findings.json did not pass the skill's schema check; the findings are from an earlier update` |
| `StopNone` | missing | `FollowUp` | `partial` | `findings.json is missing; the findings are from an earlier update` |
| `StopFailed` | missing | `opencode_error` | `partial` | `the model run failed: opencode_error; the findings are from an earlier update` |
| `StopSignal` | missing | | `partial` | `cancelled; the findings are from an earlier update` |
| `StopNone` | valid, complete | | `complete` | empty |
| `StopSetup` | missing | cause `no model` | `failed` | `the scan could not start: no model` |

  Rows with an earlier version also check 1 result, its coverage and its state.
  - In `TestBuildStatusTable`, the `unknown stop` case becomes `StopRunning + 1`.
- [ ] **Step 2: Run** `go test ./internal/scan -run 'TestReadSnapshot|TestBuild' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Commit** `feat: build an envelope for a running scan and keep an earlier report`

---

### Task 2: Send the updates

**Files:**
- Create: `cmd/scan_update.go`, `cmd/scan_update_test.go`
- Modify: `cmd/scan.go`, `internal/result/deliver.go`
- Test: `internal/result/deliver_test.go`, `cmd/scan_test.go` (`scanEnv` gets `"PERGENT_SCAN_UPDATE_URL": ""`)

**Interfaces:**
- Consumes: everything Task 1 produces.
- Produces:

```go
// Post makes one request: no retry, no redirect, at most requestTimeout (30 s).
// code is 0 when there was no answer. The error never holds the URL or the token.
func Post(ctx context.Context, data []byte, t Target) (code int, err error) // internal/result

type scanUpdater struct{ /* private */ }

// tick starts a check in the background, unless one is under way.
func (u *scanUpdater) tick(usage scan.Usage)

// stop cancels a post under way, waits for the check to end and returns the
// last valid version, nil when there was none.
func (u *scanUpdater) stop() *scan.Snapshot
```

  Both methods do nothing on a nil `*scanUpdater`, which is what a scan without updates has. `postOnce` calls `Post`, and `Deliver` does not change.

**One check:**
1. Take the digest. Missing: end.
2. A digest not seen before: `ReadSnapshot`. Not `ok`: end, and look again on the next tick. Not valid: remember the digest and end. Valid: it is now the kept version.
3. End when the current file is not valid, when this version is done, or when updates have stopped.
4. Build the envelope with `StopRunning`. If its status is not `partial`, the version is done.
5. POST it, and act on the answer:

| Answer | Action | Log |
|---|---|---|
| 2xx | Done with this version | `scan: sent an update with N findings` |
| 401, 404, 405, 409 | Stop all updates, but still keep valid versions | `scan: no more updates: the server replied 404` |
| 413, 422 | Done with this version | `warning: an update was refused: server replied 422` |
| Other, or none | Try again on the next tick | `warning: an update was not sent: <error>` |

Each warning is logged once per code, and once for no answer. A file that is not valid logs `scan: findings.json is not valid yet, so no update was sent` once.

**In `cmd/scan.go`:**
- `scanInputs.updateURL` from `PERGENT_SCAN_UPDATE_URL`. Without a token it is the usage error `PERGENT_SCAN_UPDATE_URL requires PERGENT_RESULT_TOKEN`.
- `exclude` gets `PERGENT_SCAN_UPDATE_URL`.
- The updater is made after the work folder. It is nil without a URL, or when the format is not `cloudflare-findings`.
- `run` calls `tick` on every timer tick, before the check for a stats read under way, unless the budget is hit. The usage is `UsageFrom(u.last, "stats_poll", streamNow())`.
- The envelope of an update has the same commit, manifest, categories and `ContinueIgnored` as the final one. With compaction on, `Compaction` is `{Unread: true}`, because the session is read only at the end.
- `stop` is called right after `followUp` returns, before `finalStats`. Its result is `EndInput.Earlier`.

- [ ] **Step 1: Write the failing tests.** Use an `httptest` server that records bodies and answers from a list. `Run` is a function that writes files when the test tells it to. A tick during a check is dropped, so tests send ticks until the server has what they wait for, for at most 5 seconds.

| Test | Assertions |
|---|---|
| `TestPost` | 204 gives `204, nil`; 503 gives 503 and an error after 1 request; 302 is not followed; a closed server gives 0 and an error without the token |
| `TestScanUpdateSent` | 1 post after the file is valid, and still 1 after 3 more ticks. Bearer token, `partial`, `the scan is still running`, 2 results, the tokens of the last stats read, both state files. A changed file gives a second post. The final result is `complete` |
| `TestScanUpdateSkips` | missing, half a file, a link, over 5 MiB: no post, and a post once the file is valid. A `sarif` skill: never a post |
| `TestScanUpdateAnswers` | each row of the answer table, with the number of posts after more ticks and after a changed file, and the log lines once |
| `TestScanUpdateDoesNotBlock` | the server holds its answer: stats reads go on, there is no second post, and the final result arrives in under 5 seconds with exit 0 |
| `TestScanUpdateBrokenAtTheEnd` | a valid file is sent, then cut: the final envelope is `partial`, `findings.json did not pass the skill's schema check; the findings are from an earlier update`, 2 results. The same after a 404 |
| `TestScanUpdateOff` | no URL: a file that is valid and then cut ends `failed`, as today |
| `TestScanUpdateRedacts` | `OPENCODE_API_KEY`'s value in a description is not in the posted body |
| `TestScanUpdateEnv` | `ExcludeEnv` has both variables; a URL without a token exits 2 |
| `TestScanUpdateSignal` | SIGTERM while a post is held: the final result is `partial`, `cancelled` |

- [ ] **Step 2: Run** `go test ./cmd ./internal/result -run 'TestScanUpdate|TestPost' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./cmd ./internal/result -run 'TestScan|TestPost|TestDeliver' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat: send the findings of a running scan`

---

### Task 3: The instructions, the real binary and the docs

**Files:**
- Modify: `security-skills/security-audit/pergent-scan.yaml`, `internal/scan/manifest_test.go`, `cmd/opencode_e2e_test.go`, `docs/concepts/security-scan.md`, `CLAUDE.md`

- [ ] **Step 1: Write the failing test.** In the manifest test that lists the texts of the task, add the 2 sentences below, word for word.
- [ ] **Step 2: Run** `go test ./internal/scan -run Manifest -count=1`. Expected: FAIL.
- [ ] **Step 3: Add the sentences** at the end of `task`:

> You may write findings.json before the audit is done and update it as often as you want: each valid version is reported right away. An early version does not end the audit.

- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Write `TestOpencodeE2E_ScanSendsUpdates`.** It calls `runScan` with the real runner, like `TestOpencodeE2E_ScanCompacts`, and a tick every 100 ms. The fake model finds the output folder in its request with `outputRe`. Turn 0 writes `findings.json` with 1 record. Turn 1 waits until the server has 1 update, then writes the fixture with 2 results. Turn 2 waits for the second update, then writes the ledger and `run-metadata.json`. Each wait ends after 20 seconds. Assert: 2 updates with 1 and 2 results, all in one session, then a `complete` final result with 2.
- [ ] **Step 6: Run** `PERGENT_TEST_OPENCODE=<path> go test ./cmd -run 'TestOpencodeE2E_Scan' -count=1 -v`. Expected: PASS. On macOS set `TMPDIR` to a folder that is not behind a link.
- [ ] **Step 7: Update `docs/concepts/security-scan.md`:**
  - a row for `PERGENT_SCAN_UPDATE_URL` in **Inputs**;
  - a new section **Early updates**: who decides, the 30-second timer, the answer table, what an update holds, only this format, and why;
  - the 2 new reasons in **Status**, and that an earlier version is used for a broken file;
  - in **When findings.json is missing**: a model that wrote an early file and then stops gets no follow-up. The scan is `partial`, `the skill did not mark the run complete`.

  In `CLAUDE.md`, name `cmd/scan_update.go` and add the variable to the list that opencode does not get.
- [ ] **Step 8: Run** `go vet ./...` and `gofmt -l cmd internal`. Expected: no output.
- [ ] **Step 9: Commit** `feat: let the security audit report findings early`

---

## After the tasks

1. A review of the whole branch, then the private-name scan of the diff and the commit messages.
2. Ask the owner before the push and the PR. The owner merges.
3. Ask the owner before the release. It is a minor version: v0.19.0, if no other release comes first. Part 2 needs it.
