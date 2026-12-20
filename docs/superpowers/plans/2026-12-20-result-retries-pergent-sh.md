# Longer result retries (pergent.sh) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Review Jobs get 6 minutes to send their result, and the `pergent-sh` helper (scan, graph, skill-fetch Jobs) retries a result for up to 5 minutes.

**Architecture:** `deliverAllowance` in `internal/kube/job.go` goes from 2 to 6 minutes; every deadline and token built from `kube.Deadline` follows. The helper's `postResult` in `cmd/pergent-sh/fetch.go` swaps its 3 tries 2 s apart for the CLI's schedule.

**Tech Stack:** Go, `net/http/httptest`.

**Repo:** pergent.sh, branch `feat/result-retries` (it holds the spec). Base `origin/main`.

**Spec:** `docs/superpowers/specs/2026-12-20-result-retries-design.md`, sections 2 and 3.

## Global Constraints

- `deliverAllowance = 6 * time.Minute`. The result token stays deadline + 60 s (`tokenGrace` unchanged).
- Helper waits: 2, 4, 8, 16, 30, 30, ... s. No new try starts once 5 minutes have passed since the first try. Retried: no connection, 429, 5xx. Other answers are final. Per-request timeout stays 30 s (`postTimeout`).
- Security Jobs keep their own 10-minute grace; scan, graph and fetch Jobs keep their own deadlines.
- Tests never wait real seconds: timing values are package vars that tests shrink to milliseconds.
- Public repo: no internal names, hostnames, emails or local paths in code, tests, docs or commit messages. Run the name scan before each commit.
- Never start a database or containers. Only named tests run locally; tests that need Postgres skip, and CI runs them. Never run the full suite locally.
- Docs pass `prose-slop-check` with 0 fail. Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

- A test that writes the Job deadline as a literal sum (10 + 2 + 2 minutes) instead of calling `kube.Deadline`: it must move to 10 + 6 + 2.
- A substrate or engine test whose timeline assumes the old 14-minute deadline (`TestInspect`'s `atLimit`): check it against `kube.JobDeadline`.
- A helper post that gets 403 (expired or wrong token): one try, not 5 minutes of tries.
- SIGTERM during a helper wait: `postResult` returns at once with the context error.
- The `Unreleased` notes still say a Job sends its result "for a short time only". Leave that sentence: it changes when the default image moves to the new pergent release, which is not in this plan.

---

### Task 1: 6-minute delivery allowance

**Files:**
- Modify: `internal/kube/job.go:68`
- Test: `internal/kube/job_test.go` (new test)
- Modify: `internal/engine/dispatch_test.go:70`
- Check, and change if it encodes the old deadline: `internal/substrate/inspect_test.go:125` (`atLimit`)
- Modify: `docs/reference/configuration.md:92`, `docs/upgrading.md` (`## Unreleased`)

**Interfaces:**
- Consumes: `kube.Deadline(timeout, cloneAllowance time.Duration) time.Duration` (unchanged signature).

- [ ] **Step 1: Write the failing test**

```go
func TestDeadlineAddsSixMinutesToDeliver(t *testing.T) {
	if got, want := Deadline(10*time.Minute, 2*time.Minute), 18*time.Minute; got != want {
		t.Errorf("Deadline(10m, 2m) = %s, want %s", got, want)
	}
}
```

- [ ] **Step 2: Run it to see it fail**

Run: `go test ./internal/kube -run TestDeadlineAddsSixMinutesToDeliver -count=1`
Expected: FAIL, `got 14m0s`.

- [ ] **Step 3: Implement**

`deliverAllowance = 6 * time.Minute`. Update its comment: the pergent CLI retries a result for up to 5 minutes, and this leaves room for that.
In `dispatch_test.go:70` write the sum as `10*time.Minute + 6*time.Minute + 2*time.Minute`.
Read `TestInspect` in `internal/substrate/inspect_test.go`: if `atLimit = 14 * time.Minute` is the Job deadline for its 10-minute timeout, make it 18 minutes (or derive it from `kube.JobDeadline`); if it is not tied to the deadline, leave it and say why in the report.
Search for other literal deadlines: `git grep -nE '2 ?\* ?time\.Minute ?\+ ?2 ?\* ?time\.Minute|14 \* time\.Minute' -- '*_test.go'`.

- [ ] **Step 4: Run the named tests**

Run: `go test ./internal/kube ./internal/substrate -count=1`
Expected: PASS (these packages need no database; if one skips for a database, say so).
Run: `go vet ./internal/... && gofmt -l internal/`
Expected: no output.
`dispatch_test.go` needs Postgres: it only has to build (`go vet ./internal/engine`); CI runs it.

- [ ] **Step 5: Docs**

`configuration.md:92`: "adds 2 minutes to deliver" becomes "adds 6 minutes to deliver".
`docs/upgrading.md`, add one bullet at the end of `## Unreleased`:
`- **Review Jobs get 6 minutes to send their result, up from 2.** A Job that hangs after its review can now run up to 4 minutes longer before Kubernetes stops it. The result token lasts as long as the Job.`
Run the slop check on both files. Expected: 0 fail.

- [ ] **Step 6: Name scan and commit**

```bash
git add internal/kube/job.go internal/kube/job_test.go internal/engine/dispatch_test.go docs/reference/configuration.md docs/upgrading.md
# plus internal/substrate/inspect_test.go if it changed
git commit -m "feat(kube): give review Jobs 6 minutes to send their result"
```

### Task 2: The helper retries for 5 minutes

**Files:**
- Modify: `cmd/pergent-sh/fetch.go:48-49` (timing values), `fetch.go:273-310` (`postResult`)
- Test: `cmd/pergent-sh/post_test.go` (new)

**Interfaces:**
- Produces: package vars `postFirstDelay = 2 * time.Second`, `postMaxDelay = 30 * time.Second`, `postRetryWindow = 5 * time.Minute`; `func postDelay(n int) time.Duration`. `postAttempts` and `postRetryDelay` are removed. `postResult`'s signature does not change.

- [ ] **Step 1: Write the failing tests** in `post_test.go`

```go
func shrinkPostDelays(t *testing.T) // sets 1ms, 5ms, 200ms; restores on cleanup

func TestPostDelaySchedule(t *testing.T) {
	// postDelay(0..6) == 2s, 4s, 8s, 16s, 30s, 30s, 30s; postDelay(100) == 30s
}

func TestPostResultRecoversAfterManyFailures(t *testing.T) {
	// server: 503 x5, then 200 -> postResult returns nil after 6 requests
}

func TestPostResultRetries429(t *testing.T) {
	// server: 429, then 200 -> nil, 2 requests
}

func TestPostResultStopsAtWindow(t *testing.T) {
	// server always 503 -> error; more than 3 requests; returns in < 2s
}

func TestPostResultRefusalIsFinal(t *testing.T) {
	// server 403 -> error containing "refused", 1 request
}

func TestPostResultStopsOnCancel(t *testing.T) {
	// postFirstDelay = 5s; server 503; ctx cancelled after 50ms -> returns ctx error in < 2s
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./cmd/pergent-sh -run 'TestPostDelay|TestPostResult' -count=1`
Expected: build failure (`postDelay` undefined).

- [ ] **Step 3: Implement**

`postDelay(n)` is `postFirstDelay << n`, at most `postMaxDelay`; cap `n` before the shift. In `postResult`, record the start; after a failed try that can be retried, stop with the last error once `postRetryWindow` has passed; else wait `min(postDelay(attempt), postRetryWindow - elapsed)` or until `ctx.Done()`. Add `resp.StatusCode == http.StatusTooManyRequests` to the retried answers. Each failed try still prints one line to stderr; the token is never printed. Update the doc comment: tried again for up to 5 minutes.

- [ ] **Step 4: Run the tests**

Run: `go test ./cmd/pergent-sh -count=1 -race`
Expected: PASS (the existing `TestFetchSkills*`, `TestPostGraph*`, `TestScanRepo*` too).
Run: `go vet ./cmd/... && gofmt -l cmd/`
Expected: no output.

- [ ] **Step 5: Name scan and commit**

```bash
git add cmd/pergent-sh/fetch.go cmd/pergent-sh/post_test.go
git commit -m "feat(pergent-sh): retry a Job result for up to 5 minutes"
```

## After this plan (not in it)

- The pergent release with the CLI change, then bumping `defaultImage` in `internal/config/config.go`, and rewriting the `Unreleased` sentence about "a short time only". Each only when the owner asks.
