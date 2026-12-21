# Longer result retries (pergent CLI) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The pergent CLI keeps trying to send a result for 5 minutes, with waits of 2, 4, 8, 16, 30, 30, ... seconds.

**Architecture:** Only `internal/result/deliver.go` changes. The fixed list `retryDelays` becomes a schedule (`retryDelay(n)`) plus a window (`retryWindow`). Short mode after SIGTERM and the signal handling in `cmd/agent.go` and `cmd/scan.go` stay as they are.

**Tech Stack:** Go, `net/http/httptest`.

**Repo:** pergent (`github.com/gopaytech/pergent`), base `origin/master`. Work in a new worktree on branch `feat/result-retries`.

**Spec:** pergent.sh `docs/superpowers/specs/2026-12-20-result-retries-design.md`, section "1. pergent CLI".

## Global Constraints

- Waits between tries: 2, 4, 8, 16, 30, 30, ... s. No new try starts once 5 minutes have passed since the first try.
- Per-request timeout stays 30 s. Retried: no connection, 429, 5xx. 409 counts as sent. Other 4xx gives up at once.
- Short mode stays: 1 retry after 1 s, 20 s in all (`shortRetryDelay`, `ShortDeadline` unchanged).
- The token is never in an error or a log line (`scrub` stays).
- Tests never wait real seconds: shrink the package vars to milliseconds, as `shrinkDelays` does today.
- Public repo: no internal names, hostnames, emails or local paths in code, tests, docs or commit messages. Run the name scan before each commit.
- Only named tests run locally (`go test ./internal/result -run '<names>'`). The full suite runs on CI.
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

- A server that is down for 3 minutes, then answers 200: the result is sent, not lost after 4 tries.
- A server that never recovers: the CLI stops near 5 minutes, not later, and returns the last error.
- A 401 or 403 (expired token) during the window: one try, no retry for 5 minutes.
- A SIGTERM in the middle of the long window: the delivery still ends within 20 s (`cmd/agent.go` and `cmd/scan.go` already do this; no change, only a check).
- A large `n` in `retryDelay(n)`: no overflow, the wait stays 30 s.

---

### Task 1: The 5-minute retry window

**Files:**
- Modify: `internal/result/deliver.go` (the timing vars, `postResult`)
- Modify: `internal/result/deliver_test.go` (`shrinkDelays`, `TestDeliver_DefaultTimings`, `TestDeliver_RetriesThenFails`, `TestDeliver_CancelDuringWait`, plus new tests)
- Modify: `docs/agent-result-schema.md:340` (the 429/5xx row)

**Interfaces:**
- Produces: package vars `firstRetryDelay = 2 * time.Second`, `maxRetryDelay = 30 * time.Second`, `retryWindow = 5 * time.Minute`; `func retryDelay(n int) time.Duration`. `retryDelays` is removed.

- [ ] **Step 1: Write the failing tests**

```go
func TestRetryDelaySchedule(t *testing.T) {
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	for n, w := range want {
		if got := retryDelay(n); got != w {
			t.Errorf("retryDelay(%d) = %s, want %s", n, got, w)
		}
	}
	if got := retryDelay(100); got != 30*time.Second {
		t.Errorf("retryDelay(100) = %s, want 30s", got)
	}
}

// 6 failures, then 200: the old 4-try limit lost this result.
func TestDeliver_RecoversAfterManyFailures(t *testing.T) {
	shrinkDelays(t)
	srv, hits := statusServer(t, 503, 503, 503, 503, 503, 503, 200)
	// Deliver(...) returns nil; *hits == 7
}

// Never recovers: it keeps trying past 4 tries, then stops at the window.
func TestDeliver_StopsAtWindow(t *testing.T) {
	shrinkDelays(t) // retryWindow = 200ms, delays 1ms..5ms
	// server always 503; Deliver returns an error naming "503";
	// *hits > 4; the time from the first to the last request is < retryWindow + maxRetryDelay
	// and the whole call takes < 2s
}
```

`TestDeliver_DefaultTimings` changes to check the values captured at init: `firstRetryDelay` 2s, `maxRetryDelay` 30s, `retryWindow` 5m, `shortRetryDelay` 1s, `ShortDeadline` 20s.
`shrinkDelays` sets `firstRetryDelay = time.Millisecond`, `maxRetryDelay = 5 * time.Millisecond`, `retryWindow = 200 * time.Millisecond` and restores them.
`TestDeliver_RetriesThenFails` no longer expects exactly 4 requests: it expects an error and more than 4 requests.
`TestDeliver_CancelDuringWait` sets `firstRetryDelay = 5 * time.Second` instead of `retryDelays`.
`TestDeliver_NoRetryOnClientErrors` stays and must still see 1 request for 401, 403 and 413.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/result -run 'TestRetryDelaySchedule|TestDeliver_' -count=1`
Expected: build failure (`retryDelay` undefined), then, once it builds, `TestDeliver_RecoversAfterManyFailures` FAIL with 4 requests.

- [ ] **Step 3: Implement**

In `deliver.go`, replace `retryDelays` with the 3 vars above and add `retryDelay(n int) time.Duration`: `firstRetryDelay << n`, at most `maxRetryDelay`; cap `n` before the shift so it can't overflow.

`postResult` in normal mode:

```go
start := time.Now()
for attempt := 0; ; attempt++ {
	// postOnce; return on success; return last when !retry
	elapsed := time.Since(start)
	if elapsed >= retryWindow {
		return fmt.Errorf("%w (gave up after %s)", last, retryWindow)
	}
	wait := min(retryDelay(attempt), retryWindow-elapsed)
	// wait on a timer or ctx.Done(), as today
}
```

Short mode keeps its single `shortRetryDelay` retry and the `ShortDeadline` context. Keep the code shape close to today's loop; the short path may keep its own one-element list.

Update the comment above the vars and the `Deliver` doc comment: normal mode retries for up to 5 minutes.

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/result -count=1 -race`
Expected: PASS, in a few seconds.
Run: `go vet ./... && gofmt -l internal/`
Expected: no output.

- [ ] **Step 5: Update the doc**

`docs/agent-result-schema.md`, the row `| 429, 5xx, connection error | Transient | ... |` becomes:
`| 429, 5xx, connection error | Transient | Retried with waits of 2s, 4s, 8s, 16s, then 30s, until 5 minutes have passed since the first try. Then delivery failed. |`
Run: `python3 <workflow repo>/skills/prose-slop-check/check.py docs/agent-result-schema.md`
Expected: 0 fail.

- [ ] **Step 6: Name scan and commit**

Run: `git grep -niE '<the private-name regex>' -- . ':!go.sum'` on the changed files and the added lines.
Expected: nothing.

```bash
git add internal/result/deliver.go internal/result/deliver_test.go docs/agent-result-schema.md
git commit -m "feat(result): retry a result for up to 5 minutes"
```
