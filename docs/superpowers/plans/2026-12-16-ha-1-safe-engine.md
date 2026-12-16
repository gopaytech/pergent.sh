# HA 1: Safe Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Only the pod that holds a Postgres lease runs the engine, and a pod that lost the lease can write nothing and send nothing.

**Architecture:** A new package `internal/lease` holds a term (one period of leadership) and carries it in the context. The store's pool checks the term in Postgres before each statement, and the HTTP and gRPC clients check it before each request. An elector acquires and renews the lease and runs the leader loops for as long as the term lasts.

**Tech Stack:** Go, pgx v5 (pgxpool), client-go v0.33, grpc-go, Helm.

**Spec:** `docs/superpowers/specs/2026-12-12-leader-election-design.md`. This plan is step 1 of its "Order of work". Plan 2 is signals and config sync. Plan 3 is the limits, graphs, health, metrics, chart values and docs.

## Global Constraints

- The chart still renders `replicas: 1` and `strategy: Recreate` after this plan. Nothing in the docs says that several replicas work.
- Lease 15 s, renew every 5 s, stop 10 s after the last successful acquire or renew was sent, try every 2 s, 3 s for each lease statement. Constants, not config keys.
- Only the Postgres clock (`now()`) decides when the lease expires.
- No new config key, no new RBAC rule, no new Go module.
- A migration only adds. The release before must run on the migrated database.
- A context with no term works as today. Webhooks, callbacks and the dashboard never get one.
- The repository is public: no private hostnames, company names, emails or local paths in code, tests, docs or commit messages.
- Run only named tests locally (`go test ./pkg -run 'TestName'`). The full run is CI only. Tests that need Postgres skip without `PERGENT_SH_TEST_DATABASE_URL`, and then only a green CI `test` job counts. Never start a container.
- User-facing text is in easy English.

## Review Focus

1. Postgres is down for 20 s while a review runs. The engine stops, starts again with a new term, and the review is published once. (Task 4, Task 9)
2. One engine pass takes longer than the 15 s lease, for example a slow GitLab. The leader stays leader. (Task 4)
3. A statement that changes rows but returns none (a data-modifying CTE) still commits when it runs under a term. (Task 3)
4. A webhook or a Job result arrives on the leader pod in the moment it loses the lease. It is stored. (Task 3, Task 9)
5. A pod gets SIGTERM in the middle of a launch. The half-made Job is cleaned up, then the lease is released. (Task 4, Task 8)

---

## Files

| File | Responsibility |
| --- | --- |
| `internal/lease/term.go` | `Term`, its deadline, and the context helpers |
| `internal/lease/guard.go` | `Transport` and `UnaryInterceptor` |
| `internal/lease/elector.go` | `Elector`: acquire, renew, run, release |
| `internal/store/migrations/0064_engine_lease.sql` | The lease row |
| `internal/store/lease.go` | `AcquireLease`, `RenewLease`, `ReleaseLease` |
| `internal/store/fence.go` | The pool wrapper that checks the term |
| `internal/engine/term.go` | `StartTerm`, `EndTerm` |
| `cmd/pergent-sh/leader.go` | Which loops the leader runs, and the holder name |

### Task 1: The term and the request guard

**Files:**
- Create: `internal/lease/term.go`, `internal/lease/guard.go`
- Test: `internal/lease/term_test.go`, `internal/lease/guard_test.go`

**Interfaces:**
- Produces:
  - `var ErrNotLeader = errors.New("this pod is not the leader any more")`
  - `func NewTerm(holder string, generation int64, sentAt time.Time, life time.Duration) *Term`
  - `func (t *Term) Holder() string`, `func (t *Term) Generation() int64`
  - `func (t *Term) Renewed(sentAt time.Time)`: the deadline becomes `sentAt + life`. Does nothing on an ended term.
  - `func (t *Term) End()`: ends the term for good. Safe to call twice.
  - `func (t *Term) Done() <-chan struct{}`: closed when the term ended.
  - `func (t *Term) Err() error`: `ErrNotLeader` once the term ended or its deadline passed, else nil. A passed deadline also ends the term.
  - `func With(ctx context.Context, t *Term) context.Context`, `func From(ctx context.Context) *Term` (nil when there is none), `func Without(ctx context.Context) context.Context`
  - `func Check(ctx context.Context) error`: nil with no term, else `From(ctx).Err()`
  - `func Transport(base http.RoundTripper) http.RoundTripper` (nil base is `http.DefaultTransport`)
  - `func UnaryInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error`

- [ ] **Step 1: Write the failing tests**

```go
func TestTermEndsAtItsDeadline(t *testing.T) {
	term := lease.NewTerm("a", 7, time.Now(), 30*time.Millisecond)
	if err := term.Err(); err != nil { t.Fatalf("a new term: %v", err) }
	select {
	case <-term.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the term never ended")
	}
	term.Renewed(time.Now())
	if !errors.Is(term.Err(), lease.ErrNotLeader) { t.Fatal("a renew brought an ended term back") }
}

// The answer to a renew that was sent long ago must not give a full life.
func TestTermCountsFromTheSend(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now().Add(-time.Hour), time.Minute)
	if !errors.Is(term.Err(), lease.ErrNotLeader) { t.Fatal("the term counted from now") }
}

func TestWithoutCancelKeepsTheTerm(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	ctx, cancel := context.WithCancel(lease.With(context.Background(), term))
	cancel()
	if lease.From(context.WithoutCancel(ctx)) != term { t.Fatal("the term is gone") }
	if lease.Check(lease.Without(ctx)) != nil || lease.From(lease.Without(ctx)) != nil { t.Fatal("Without kept the term") }
}

// guard_test.go, against an httptest.Server that counts requests
func TestTransportSendsNothingAfterTheTerm(t *testing.T)     // End(), then a GET: errors.Is(err, ErrNotLeader), count 0
func TestTransportStopsARequestUnderWay(t *testing.T)        // the handler blocks; End() makes Do return ErrNotLeader within 2 s
func TestTransportStopsAReadUnderWay(t *testing.T)           // headers sent, body blocked; End() makes io.ReadAll fail
func TestTransportWithNoTermIsUntouched(t *testing.T)        // count 1, the body is read to its end
func TestInterceptorSendsNothingAfterTheTerm(t *testing.T)   // the invoker is never called
func TestInterceptorStopsACallUnderWay(t *testing.T)         // the invoker's ctx is cancelled; the result is ErrNotLeader
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/lease -run 'TestTerm|TestWithout|TestTransport|TestInterceptor' -v`
Expected: FAIL, the package does not compile.

- [ ] **Step 3: Implement `term.go`**

Keep the deadline twice: as the `time.Time` (monotonic) and as `Round(0)` (wall clock). `Err` ends the term when either one passed. A `time.Timer` set to the deadline calls `End`, so `Done` closes with nobody asking.

- [ ] **Step 4: Implement `guard.go`**

Both check `Err` first. Then they run the call with a context that `context.AfterFunc`-style logic on `Done` cancels. The response body keeps that context until it is closed. When the term ended, the error wraps both `ErrNotLeader` and the original one.

- [ ] **Step 5: Run the tests with the race detector**

Run: `go test -race ./internal/lease -run 'TestTerm|TestWithout|TestTransport|TestInterceptor'`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/lease
git commit -m "feat(lease): add the term of a leader and the guard on its requests"
```

### Task 2: The lease row

**Files:**
- Create: `internal/store/migrations/0064_engine_lease.sql`, `internal/store/lease.go`
- Test: `internal/store/lease_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) AcquireLease(ctx context.Context, holder string, ttl time.Duration) (generation int64, ok bool, err error)`
  - `func (s *Store) RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (ok bool, err error)`
  - `func (s *Store) ReleaseLease(ctx context.Context, holder string, generation int64) error`

- [ ] **Step 1: Write the failing tests**

```go
func TestLeaseIsTakenOnce(t *testing.T)
// a: Acquire("a", 1m) = 1, true. b: Acquire("b", 1m) = 0, false. Release a. b: Acquire = 2, true.
func TestLeaseRenew(t *testing.T)
// Renew by the holder: true. By another holder, or with generation 0: false.
func TestAnExpiredLeaseIsNotRenewed(t *testing.T)
// Acquire("a", 50ms), sleep 100ms: Renew = false with nobody else there, then Acquire("b") = 2, true.
func TestReleaseByAnOldHolderChangesNothing(t *testing.T)
// a expires, b acquires, Release("a", 1): RenewLease("b", 2) is still true.
func TestManyAcquireOneWins(t *testing.T)
// 8 goroutines on 2 stores acquire at once: exactly one ok.
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/store -run 'Lease|ManyAcquire' -v`
Expected: FAIL, `AcquireLease` is undefined.

- [ ] **Step 3: Write the migration**

Use the `CREATE TABLE engine_lease` and the `INSERT` from the spec, section "The lease", as they are. The comment above says what the row is and that the release before never reads it.

- [ ] **Step 4: Implement `lease.go`**

The SQL is in the table of the same section. `AcquireLease` runs `SELECT ... FOR UPDATE` first: an `UPDATE` alone takes a weaker lock, which does not wait for the `FOR KEY SHARE` of Task 3. Write that in a comment.

- [ ] **Step 5: Run the tests, then commit**

Run: `go test ./internal/store -run 'Lease|ManyAcquire' -v`
Expected: PASS with a test database, SKIP without one.

```bash
git add internal/store/lease.go internal/store/lease_test.go internal/store/migrations/0064_engine_lease.sql
git commit -m "feat(store): add the engine lease"
```

### Task 3: The fence in the pool

**Files:**
- Create: `internal/store/fence.go`
- Modify: `internal/store/store.go:28-77` (the type of `Store.pool`)
- Test: `internal/store/fence_test.go`

**Interfaces:**
- Consumes: `lease.From`, `(*lease.Term).Err`, `.End`, `.Holder`, `.Generation`, `lease.ErrNotLeader`
- Produces: `type fencedPool struct{ *pgxpool.Pool }` with its own `Exec`, `Query`, `QueryRow`, `Begin` and `BeginTx`. `Store.pool` becomes `*fencedPool`. No other store file changes.

- [ ] **Step 1: Write the failing tests**

```go
func TestAnOldTermWritesNothing(t *testing.T)
// For Exec, Query (UPDATE ... RETURNING), QueryRow and Begin, under a term whose generation was taken over:
// errors.Is(err, lease.ErrNotLeader), the row is unchanged, term.Done() is closed.
func TestAnotherHolderWritesNothing(t *testing.T)       // the same generation, another holder: ErrNotLeader
func TestAnExpiredLeaseWritesNothing(t *testing.T)      // nobody took over; the same result
func TestACurrentTermWrites(t *testing.T)               // all 4 forms change the row
func TestNoTermWritesAsBefore(t *testing.T)             // after a takeover, context.Background() still writes
func TestAFencedCTEWithNoRowsCommits(t *testing.T)
// WITH w AS (UPDATE ... RETURNING 1) SELECT 1 WHERE false, through QueryRow: pgx.ErrNoRows, and the update is there.
func TestAFailedCommitReachesTheCaller(t *testing.T)
// A deferred constraint fails at the commit: Scan and rows.Err() return that error.
func TestRenewDoesNotWaitForAFencedTransaction(t *testing.T)   // Begin under the term, RenewLease returns true within 1 s
func TestATakeoverWaitsForAFencedTransaction(t *testing.T)
// The lease expires while a fenced transaction is open: AcquireLease with a 500 ms context fails; after Commit it wins.
func TestAnIdleFencedTransactionIsEnded(t *testing.T)
// With fenceIdle set to 200 ms: the takeover wins within 2 s, and Commit of the old transaction fails.
func TestAReadOnlyTransactionIsNotFenced(t *testing.T)         // BeginTx with AccessMode: pgx.ReadOnly works under an ended term
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/store -run 'OldTerm|ExpiredLease|CurrentTerm|NoTerm|Fenced|FailedCommit|ReadOnlyTransaction' -v`
Expected: FAIL, the writes go through.

- [ ] **Step 3: Implement `fencedPool`**

With no term in the context, each method calls the embedded pool. With one:

- `Begin` and `BeginTx`: check `term.Err()`, begin, run the `SELECT set_config(...) FROM engine_lease ... FOR KEY SHARE` of the spec (section "Fencing"). No row: roll back, `term.End()`, return `ErrNotLeader`. `pgx.ReadOnly` goes straight to the pool, because a read-only transaction cannot take a row lock.
- `Exec`: such a transaction around the one statement.
- `Query`: returns a `pgx.Rows` that wraps the real one. `Next` returning false, and `Close`, finish the transaction once: commit when `Err()` is nil, else roll back. `Err` then also returns the error of the commit.
- `QueryRow`: returns a `pgx.Row` whose `Scan` commits on success **and on `pgx.ErrNoRows`**, and rolls back on any other error.

The two timeouts are package variables (`fenceIdle`, `fenceLock`, 10 s each), so a test can shorten them.

- [ ] **Step 4: Run the new tests and the store tests that use each form**

Run: `go test ./internal/store -run 'OldTerm|ExpiredLease|CurrentTerm|NoTerm|Fenced|FailedCommit|ReadOnlyTransaction|PublishRetry|TestRecoverUnlaunched' -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/store/fence.go internal/store/fence_test.go internal/store/store.go
git commit -m "feat(store): let only the current leader write under a term"
```

### Task 4: The elector

**Files:**
- Create: `internal/lease/elector.go`
- Test: `internal/lease/elector_test.go`

**Interfaces:**
- Consumes: Task 1, and the 3 store methods of Task 2 through an interface
- Produces:

```go
// Store is the lease row.
type Store interface {
	AcquireLease(ctx context.Context, holder string, ttl time.Duration) (int64, bool, error)
	RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, holder string, generation int64) error
}

type Elector struct {
	Store  Store
	Holder string
	Log    *slog.Logger
	// unexported: ttl, stopAfter, renewEvery, tryEvery, callTimeout; zero means the constants
}

// Run takes part in the election until ctx is done. While this pod leads, lead
// runs with a context that carries the term and is cancelled when the term or
// ctx ends. Run waits for lead before it tries again or returns.
func (e *Elector) Run(ctx context.Context, lead func(ctx context.Context))
```

- [ ] **Step 1: Write the failing tests** (a fake `Store` in memory, with times of a few ms)

```go
func TestElectorLeadsAndStepsDown(t *testing.T)       // Renew returns false: lead's ctx is cancelled, the term ended, a new term has a higher generation
func TestElectorNeverLeadsTwiceAtOnce(t *testing.T)   // lead returns slowly after the loss: no Acquire before it returned
func TestElectorKeepsALongPass(t *testing.T)          // lead blocks for 5 times the ttl while renews work: the term is still valid
func TestElectorRidesOutAShortOutage(t *testing.T)    // one Renew fails with an error, the next works: the same term goes on
func TestElectorStopsInALongOutage(t *testing.T)      // every Renew fails: the term ends after stopAfter, before the ttl is over
func TestElectorRenewsWhileItShutsDown(t *testing.T)
// ctx is cancelled, lead needs 3 times the ttl to return: the term is valid until then, then ReleaseLease is called once.
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/lease -run TestElector -v`
Expected: FAIL, `Elector` is undefined.

- [ ] **Step 3: Implement `Run`**

- Take `sentAt := time.Now()` before each `AcquireLease` and `RenewLease`, and pass it to `NewTerm` and `Renewed`.
- The lease statements use a context without a term, with `context.WithoutCancel` and the 3 s limit, so they go on during a shutdown.
- `lead` gets `lease.With(ctx, term)` with a cancel that fires when `ctx` or the term ends.
- The renew loop runs in the goroutine of `Run`, and `lead` in another one, so a long pass never delays a renew.
- Log at Info when the pod starts and stops to lead, with the generation.

- [ ] **Step 4: Run the tests, then commit**

Run: `go test -race ./internal/lease -run TestElector`
Expected: PASS

```bash
git add internal/lease/elector.go internal/lease/elector_test.go
git commit -m "feat(lease): elect one leader"
```

### Task 5: Guard every client

**Files:**
- Modify: `internal/gitlab/client.go:47-61,178` (`New`, `retryable`), `internal/github/client.go:98-105` (`safeHTTPClient`), `internal/engine/apicallbacks.go:126-133` (`noRedirects`), `internal/substrate/client.go:307` (the dial options), `cmd/pergent-sh/main.go:301` (the `rest.Config`), `internal/engine/reconcile.go:305` (the revoke)
- Test: `internal/gitlab/client_test.go`, `internal/github/client_test.go`, `internal/engine/apicallbacks_test.go`, `internal/substrate/client_test.go`, `internal/engine/term_context_test.go`

**Interfaces:**
- Consumes: `lease.Transport`, `lease.UnaryInterceptor`, `lease.Without`, `lease.ErrNotLeader`

- [ ] **Step 1: Write the failing tests**

```go
// One in each of the gitlab, github and engine (callback) packages, against a server that counts:
func TestAnEndedTermSendsNothing(t *testing.T)     // errors.Is(err, lease.ErrNotLeader), 0 requests, returns within 1 s (no retries)
// substrate: the same through Clients.For with the test dialer.

// internal/engine/term_context_test.go
func TestNoBackgroundContextInTheEngine(t *testing.T)
// Parses the non-test files of internal/engine, internal/substrate and internal/kube with go/parser.
// context.Background and context.TODO are allowed only in engine/attention.go and substrate/client.go.
func TestAnUnstoredDeployTokenIsRevokedAfterTheTerm(t *testing.T)
// The fake GitLab ends the term when it answers the create of the token: the DELETE of that token still arrives.
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/gitlab ./internal/github ./internal/engine ./internal/substrate -run 'EndedTerm|BackgroundContext|UnstoredDeployToken' -v`
Expected: FAIL, the requests arrive.

- [ ] **Step 3: Wrap the clients**

- GitLab, GitHub and the callbacks: a new `func Do(hc *http.Client, req *http.Request) (*http.Response, error)` in `internal/lease/guard.go`. With no term in the request's context it is `hc.Do(req)`, untouched. With one, it sends through a copy of `hc` whose transport is `lease.Transport(hc.Transport)`. Wrapping the transport always would change the timeout errors, because `http.Client` treats a plain `*http.Transport` in its own way. Every request of the three clients goes through it, and the source test below also refuses a direct `.Do(` on an `http.Client` in those packages. The GitLab client turns a transport failure into a `connError`, which keeps only a text. Return `lease.ErrNotLeader` wrapped as itself before that happens, so `errors.Is` finds it and `retryable` is false. Do the same where the GitHub client hides its transport error.
- Substrate: add `lease.UnaryInterceptor` to `grpc.WithChainUnaryInterceptor`, first.
- Kubernetes: `restCfg.Wrap(lease.Transport)` in `serve`, before the clientset and the dynamic client are made.
- Reconcile: `CreateDeployToken` in the GitLab client runs each HTTP attempt under `context.WithoutCancel(lease.Without(ctx))` (the client's own timeout bounds it), and checks ctx and the term before each attempt and in each wait. Then `settleCtx(lease.Without(ctx))` for the revoke of the token that was not stored. Only these two. A comment says why: a create that is cut off leaves a live token whose ID nobody knows.
- `installationError` in `internal/github/app.go` lets `ErrNotLeader` through. The retry waits of both clients end when the term ends. `Clients.For` refuses an ended term. `sendCallback` returns `ErrNotLeader` and records no attempt.

- [ ] **Step 4: Run the tests, then commit**

Run: the command of Step 2.
Expected: PASS (the deploy token test skips without a test database)

```bash
git add internal/gitlab internal/github internal/engine internal/substrate cmd/pergent-sh/main.go
git commit -m "feat: send nothing after a pod lost the lease"
```

### Task 6: The start and the end of a term

**Files:**
- Create: `internal/engine/term.go`
- Modify: `internal/engine/engine.go:320-349` (`Run` and its doc), `internal/store/runs.go:773-788`, `internal/store/review_members.go:1050-1061`, `internal/substrate/start.go`
- Test: `internal/engine/term_test.go`, `internal/store/store_test.go`, `internal/substrate/start_test.go`

**Interfaces:**
- Produces:
  - `func (e *Engine) StartTerm(ctx context.Context)`: call it before the loops of a term
  - `func (e *Engine) EndTerm()`: call it after they all returned
  - `func (r *Runner) StopStarts()` in `internal/substrate`: stops every background start and waits for its goroutine
  - `RecoverUnlaunched` and `RecoverUnlaunchedReviewMembers`: a zero `olderThan` means every such row, whenever it was claimed

- [ ] **Step 1: Write the failing tests**

```go
func TestRecoverUnlaunchedWithNoTimeTakesEveryRow(t *testing.T)  // claimed_at an hour ahead; also for members
func TestStartTermPutsBackAClaimedRun(t *testing.T)              // claimed_at ahead of the pod's clock: queued, attempts unchanged
func TestStartTermLeavesALaunchedRun(t *testing.T)               // job_name set: still running
func TestStartTermForgetsTheLastTerm(t *testing.T)               // a launch pause and logTried of the term before are gone
func TestStopStartsWaits(t *testing.T)                           // a ResumeActor that blocks is cancelled; StopStarts returns after its goroutine
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/store ./internal/engine ./internal/substrate -run 'RecoverUnlaunchedWithNoTime|StartTerm|StopStartsWaits' -v`
Expected: FAIL, the functions are undefined.

- [ ] **Step 3: Implement**

`StartTerm` first resets `ciSweeps`, `unchecked`, `blockRules`, `blockUnread`, `warned`, `logTried`, `actorFailed`, `launchPaused`, `actorSwept`, `upgradeDone` and `securityHeld`, each under its own mutex. It leaves the wake channels, `ciPending`, `soonKeys`, `rechecks`, `graphWant` and `securitySources`: HTTP fills them, and work asked for a moment ago must not be lost. Then it calls both recover methods with a zero time and logs as `Run` does today. `Run` no longer calls `RecoverUnlaunched`. `EndTerm` calls `StopStarts` when the Substrate runner has it.

- [ ] **Step 4: Run the tests and their neighbours, then commit**

Run: `go test ./internal/store ./internal/engine ./internal/substrate -run 'RecoverUnlaunched|StartTerm|StopStarts|LostStart' -v`
Expected: PASS

```bash
git add internal/engine internal/store internal/substrate
git commit -m "feat(engine): start each term from what the last leader left"
```

### Task 7: Clean up only what this launch made

**Files:**
- Modify: `internal/kube/launcher.go:34-57,73-124`, `internal/substrate/objects.go:88-124`, `internal/substrate/runner.go:310-356,361-419`
- Test: `internal/kube/launcher_test.go`, `internal/substrate/runner_launch_test.go`

**Interfaces:**
- Produces: `func (l *Launcher) deleteCreated(ctx context.Context, job *batchv1.Job) error`: deletes with `Preconditions.UID`. NotFound and Conflict are not errors. `Launcher.Delete` by name stays as it is.

- [ ] **Step 1: Write the failing tests**

```go
func TestAFailedLaunchDeletesItsOwnJob(t *testing.T)
// The Secret create fails: the delete action has Preconditions.UID of the created Job. For Launch and for a scan.
func TestTheUnsuspendNamesTheUID(t *testing.T)           // the patch body has metadata.uid
func TestAConflictOnCleanupIsNotAnError(t *testing.T)    // the error of Launch is the first one, with no second text
func TestAFailedActorLaunchKeepsALeftover(t *testing.T)
// The credential Secret is there already: it stays, with its UID, the actor run stays open, and the error wraps ErrAlreadyExists.
func TestAFailedActorLaunchDeletesWhatItMade(t *testing.T)
// The ConfigMap create fails: the Secret goes, deleted with its UID, and the actor run is closed.
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/kube ./internal/substrate -run 'FailedLaunch|UnsuspendNames|ConflictOnCleanup|FailedActorLaunch' -v`
Expected: FAIL, no precondition is set.

- [ ] **Step 3: Implement**

- Kubernetes: both launch paths keep the Job from the create. The patch is `{"metadata":{"uid":"<uid>"},"spec":{"suspend":false}}`, which the API server refuses when the UID is another one.
- Substrate: `createObjects` also returns the UIDs of what it created, and `CreateActor`'s answer gives the actor's UID. The cleanup of a failed start deletes exactly those, each with its UID.
- When something of that name was there already, the actor run stays open. The engine then removes the leftover by name, as today (`launchLeftover`), or the sweep does.
- `Runner.Delete` and the sweep keep deleting by name.

- [ ] **Step 4: Run the tests, then commit**

Run: `go test ./internal/kube ./internal/substrate -run 'Launch|Unsuspend|Cleanup|Leftover' -v`
Expected: PASS

```bash
git add internal/kube internal/substrate
git commit -m "fix: clean up only what a failed launch created"
```

### Task 8: Run the loops on the leader

**Files:**
- Create: `cmd/pergent-sh/leader.go`
- Modify: `cmd/pergent-sh/main.go:436-485,616-660`, `charts/pergent-sh/templates/deployment.yaml:9-14` and its pod spec, `docs/upgrading.md`, the comments at `internal/engine/engine.go:336` and `internal/engine/watch.go:21`
- Test: `cmd/pergent-sh/leader_test.go`, `cmd/pergent-sh/main_test.go`

**Interfaces:**
- Consumes: `lease.Elector`, `Engine.StartTerm`, `Engine.EndTerm`
- Produces:
  - `func holderName() string`: the hostname, `-`, and 8 random hex characters
  - `func leadWith(eng termEngine, loops ...func(context.Context)) func(context.Context)`: `StartTerm`, then the loops side by side, then `EndTerm`
  - `serveUntilDone(ctx context.Context, ln net.Listener, handler http.Handler, elect, loops func(context.Context), log *slog.Logger) error`

- [ ] **Step 1: Write the failing tests**

```go
func TestLeadWithOrder(t *testing.T)                   // StartTerm returns before a loop starts; EndTerm runs after the last one returned
func TestShutdownStopsTheElectionAtOnce(t *testing.T)  // a request is in flight: elect's ctx is cancelled while the drain still waits
func TestShutdownWaitsForTheElection(t *testing.T)     // serveUntilDone returns only after elect returned
func TestAServerErrorStopsTheElection(t *testing.T)    // Serve fails: elect's ctx is cancelled, and the error is returned
```

Change the existing call in `main_test.go:82` to the new signature. Its assertion that a result received in the drain is still woken for goes: the next leader publishes it.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./cmd/pergent-sh -run 'LeadWith|Shutdown|ServerError' -v`
Expected: FAIL

- [ ] **Step 3: Split the loops**

- Leader: `eng.Run`, `eng.RunCallbacks`, the one-shot loop (`RecoverLegacyPanels`, then both usage backfills, in that order), `eng.RunScans`, `eng.RunSecurityScans`, `eng.RunGraphs`.
- Every pod: the prunes, the session prune, the skill-fetch sweep, the metrics server.
- The elector is always on, also with one replica.
- The elector gets a store of its own: `func OpenForLease(ctx context.Context, url string) (*Store, error)` in `internal/store/store.go`, `Open` with `MaxConns` 2, no minimum and a connect limit of 5 s, whatever the URL says. Normally one connection is open. The second place is for when that one stops answering. The engine and HTTP can use every connection of the normal pool, and a renew that waits for one could lose the lease.

- [ ] **Step 4: Change the chart and the docs**

- `terminationGracePeriodSeconds: 60` in the pod spec. `replicas: 1` and `Recreate` stay. The comment above them now says that config changes do not reach other pods yet.
- `docs/upgrading.md`, under a new `## Unreleased` at the top: migration 0064 only adds. After a crash, the engine of the new pod waits up to 15 s for the old lease, and the dashboard and the webhooks do not wait. Rolling back works.

- [ ] **Step 5: Run the checks, then commit**

Run: `go test ./cmd/pergent-sh -run 'LeadWith|Shutdown|ServerError' -v && go vet ./... && helm lint charts/pergent-sh -f charts/pergent-sh/ci-values.yaml`
Expected: PASS, and no lint error

```bash
git add cmd/pergent-sh charts/pergent-sh docs/upgrading.md internal/engine
git commit -m "feat: run the engine on the pod that holds the lease"
```

### Task 9: Two engines, one database

**Files:**
- Create: `internal/engine/failover_test.go`

**Interfaces:**
- Consumes: everything above, `newTestEnv` (`internal/engine/fakes_test.go:271`)

- [ ] **Step 1: Write the tests**

Two `Engine` values share the store, the fake GitLab and the fake cluster of one `testEnv`. The GitLab clients are made as in production, so the guard is in them. Wrap the fake cluster's actions with a `lease.Check` of the calling context, because a fake clientset has no transport.

```go
func TestFailoverInTheMiddleOfADispatch(t *testing.T)
// The fake cluster ends A's term right after A's Job create. B starts a term and runs its passes.
// One Job is left, it is B's, its result is accepted, and the merge request has one pergent comment.
func TestFailoverInTheMiddleOfAPublish(t *testing.T)
// The fake GitLab ends A's term when it answers the comment create. B publishes.
// One comment, the final status is B's, and after the end of A's term GitLab sees no request of A.
func TestAnOldLeaderSendsNothing(t *testing.T)
// A's term ended. DispatchOnce, PublishOnce, CleanupOnce, WatchOnce and CommandsOnce on A, each with work waiting:
// no request, no cluster action, no changed row.
func TestAResultIsStoredWithNoLeader(t *testing.T)
// No term anywhere: a result posted over HTTP is stored, and the next term publishes it.
func TestADatabaseOutageDoesNotPublishTwice(t *testing.T)
// A's renews fail until its term ends, then a new term starts on the same Engine: one comment, one Job.
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/engine -run 'Failover|OldLeader|ResultIsStoredWithNoLeader|DatabaseOutage' -v`
Expected: PASS with a test database, SKIP without one. A failure here is a bug in Tasks 3 to 8: fix it there.

- [ ] **Step 3: Commit, push, and read CI**

```bash
git add internal/engine/failover_test.go
git commit -m "test(engine): hand a review over between two leaders"
```

This plan is done when the `test`, `web` and `chart` jobs are green on the pushed branch, and the log of `test` shows that the store and engine tests ran and did not skip.
