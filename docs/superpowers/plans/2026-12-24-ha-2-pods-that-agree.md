# HA 2: Pods That Agree Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** What one pod is told reaches the pod that must act on it: a request reaches the leader, and a config change reaches every pod.

**Architecture:** Pods talk through Postgres `LISTEN/NOTIFY` on one channel. HTTP handlers use a `Front` of the engine, which acts at once on the leader and also sends a signal. CI events move from memory to a table. Database triggers send the `config` signal, and each pod then loads its registry again and compares its connections with the stored instances. The same reload runs every 60 s, so a lost message only delays it.

**Tech Stack:** Go, pgx v5.7, PostgreSQL 16, Helm.

**Spec:** `docs/superpowers/specs/2026-12-12-leader-election-design.md`, sections "Signals between pods" and "Cancelling a scan on Substrate". This plan is step 2 of its "Order of work". Plan 3 is the time of the last full reconcile, the limits, the graph lock, `/readyz`, the metrics, the chart values and the docs.

## Global Constraints

- The chart still renders `replicas: 1` and `strategy: Recreate` after this plan. Nothing in the docs says that several replicas work.
- One channel, `pergent_sh`. The payload is JSON and under 8000 bytes.
- The whole reload runs every 60 s, and right after a listener reconnects. Constants, not config keys.
- With one replica and no working `NOTIFY` (a pooler in transaction mode), everything is as fast as today. So the leader acts on its own requests directly, not through Postgres.
- A NOTIFY that fails never fails the request that sent it. A CI event that can't be stored is logged by the webhook handler, like its other database errors.
- No new config key, no new RBAC rule, no new Go module.
- A migration only adds. The release before must run on the migrated database, also at the same time as this one.
- Engine code gets no `context.Background()` (`TestNoBackgroundContextInTheEngine`).
- A secret never reaches a log, an error or a signal.
- The repository is public: no private hostnames, company names, emails or local paths in code, tests, docs or commit messages.
- Run only named tests locally (`go test ./pkg -run 'TestName'`). The full run is CI only. Tests that need Postgres skip without `PERGENT_SH_TEST_DATABASE_URL`, and then only a green CI `test` job counts. Never start a container. In such a test, "Expected: FAIL" locally means a compile error or SKIP.
- A test that opens a listener stops it and waits for it before it returns. An open connection blocks the reset of the test's database.
- User-facing text is in easy English.

## Review Focus

1. The listener's connection dies without a TCP reset. The pod notices within about 35 s, connects again, and reloads. (Task 1, Task 7)
2. A repository is switched on in the seconds when no pod leads. The next leader still sets it up. (Task 3)
3. A pipeline is run again and fails while the leader checks an older event of the same head. The event is checked once more. (Task 2)
4. An admin saves new tokens while a reload is connecting the same instance with the old ones. The new tokens win. (Task 6)
5. GitLab is down for an hour. Each pod tries the instance again every minute, with one Error line and not 60, and other instances still get their changes. (Task 6)

---

## Files

| File | Responsibility |
| --- | --- |
| `internal/store/signals.go` | `Signal`, `Notify`, `Listen` |
| `internal/store/migrations/0068_ci_events.sql` | The CI events |
| `internal/store/ci_events.go` | Add, next, finish and retry of a CI event |
| `internal/store/migrations/0069_config_signal.sql` | The triggers that send `config` |
| `internal/engine/signals.go` | `Front`, `Hear`, `WakeAll`, who leads |
| `cmd/pergent-sh/connect.go` | `Sync`, and which connection wins |
| `cmd/pergent-sh/signals.go` | The listener loop and the reload loop |

### Task 1: Signals in the store

**Files:**
- Create: `internal/store/signals.go`
- Test: `internal/store/signals_test.go`

**Interfaces:**
- Produces:
  - `const SignalWake = "wake"`, `SignalCI = "ci"`, `SignalReconcileSoon = "reconcile_soon"`, `SignalRecheck = "recheck_readiness"`, `SignalWantGraph = "want_graph"`, `SignalConfig = "config"`
  - `const LoopEngine = "engine"`, `LoopScans = "scans"`, `LoopSecurity = "security"`. Graphs need no wake: `want_graph` wakes that loop, and it looks every 10 s.
  - `type Signal struct { Kind, Loop, Instance, Project string; All bool; From string }` with JSON names `kind`, `loop`, `instance`, `project`, `all`, `from`, each `omitempty` except `kind`
  - `func (s *Store) Notify(ctx context.Context, sig Signal) error`
  - `func (s *Store) Listen(ctx context.Context, ready func(), hear func(Signal)) error`

- [ ] **Step 1: Write the failing tests**

```go
// listen runs Listen on s until the test ends and gives what it hears.
func listen(t *testing.T, s *Store) (heard <-chan Signal, ended <-chan error)

func TestNotifyReachesEveryListener(t *testing.T) {
	// 2 stores on one database (storetest.URL), one listener on each
	want := Signal{Kind: SignalReconcileSoon, Instance: "main", Project: "acme/widgets", From: "pod-a"}
	// a.Notify(want): both listeners hear exactly want
}

func TestNotifyInATransactionWaitsForTheCommit(t *testing.T) {
	// tx: SELECT pg_notify('pergent_sh', '{"kind":"config"}'). Nothing is heard within 200 ms.
	// Commit: {Kind: "config"} is heard.
}

func TestListenSkipsAPayloadItCantRead(t *testing.T) {
	// pg_notify with "not json", then with {"kind":"later_release"}, then a good config signal.
	// hear gets the unknown kind and the good one. Listen goes on.
}

func TestListenEndsWhenItsConnectionDies(t *testing.T) {
	// pg_terminate_backend on the listener's pid: Listen returns an error, and ready was called once.
}

func TestListenOutlivesQuietTime(t *testing.T) {
	// listenIdle = 50 ms. After 300 ms of silence a signal is still heard.
}

func TestListenEndsWithItsContext(t *testing.T) {
	// cancel: Listen returns within 1 s, and pg_stat_activity has no connection of it any more.
}
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/store -run 'TestNotify|TestListen'`
Expected: FAIL, `undefined: Signal`

- [ ] **Step 3: Implement `internal/store/signals.go`**

- `Notify` runs `SELECT pg_notify('pergent_sh', $1)` through `s.pool.Exec`, so under a term it is fenced like any write.
- `Listen` opens a connection of its own with `pgx.ConnectConfig`, from a copy of `s.pool.Config().ConnConfig`, so it takes no place in the pool and keeps the search path. A connect timeout above 5 s (or none) becomes 5 s.
- It runs `LISTEN pergent_sh`, calls `ready`, and then waits. `var listenIdle = 30 * time.Second` bounds each wait. When it passes, the connection is pinged with a 5 s limit, and a failed ping ends `Listen` with its error. A wait that ends by its deadline leaves a pgx connection usable.
- A payload that is not JSON is skipped. An unknown kind is passed on, and the caller ignores it: a newer release may send it.
- It closes its connection on every return, with a context that is not cancelled and a 5 s limit.

- [ ] **Step 4: Run them again**

Run: `go vet ./internal/store && go test ./internal/store -run 'TestNotify|TestListen'`
Expected: PASS (SKIP without a database)

- [ ] **Step 5: Commit**

```bash
git add internal/store/signals.go internal/store/signals_test.go
git commit -m "feat(store): signals between pods over LISTEN/NOTIFY"
```

### Task 2: CI events in Postgres

**Files:**
- Create: `internal/store/migrations/0068_ci_events.sql`, `internal/store/ci_events.go`
- Modify: `internal/engine/ci.go` (the queue, from `ciEvent` to `checkCIEventLater`, and `sweepCI`), `internal/engine/engine.go` (the fields and the `ciCh` case of `Run`), `internal/engine/term.go` (the comment of `forgetLastTerm`), `internal/webhook/gitlab.go:114-122,470-480`, `internal/webhook/github.go:473`
- Test: `internal/store/ci_events_test.go`, `internal/engine/term_test.go`, `internal/engine/ci_test.go`, `internal/engine/e2e_ci_test.go`, `internal/webhook/ci_test.go`

**Interfaces:**
- Consumes: `SignalCI`
- Produces:
  - `type CIEvent struct { Instance, Project, Head string; IID, Seq int64; Tries int }`
  - `func (s *Store) AddCIEvent(ctx context.Context, ev CIEvent) error`
  - `func (s *Store) NextCIEvent(ctx context.Context) (ev CIEvent, found bool, err error)`: the due event with the oldest `next_try`
  - `func (s *Store) FinishCIEvent(ctx context.Context, ev CIEvent) error`: deletes the row only while its `seq` is `ev.Seq`
  - `func (s *Store) RetryCIEvent(ctx context.Context, ev CIEvent, after time.Duration, maxTries int) (givenUp bool, err error)`: adds 1 to `tries` and sets `next_try`, or deletes the row when that makes `maxTries`. Does nothing when `seq` moved on.
  - `func (e *Engine) CIChanged(ctx context.Context, instance, project, head string) error`, `func (e *Engine) CIChangedMR(ctx context.Context, instance, project string, iid int64) error`, and `webhook.CINotifier` with the same two signatures
  - `func (e *Engine) wakeCI()`

- [ ] **Step 1: Write the migration**

```sql
-- CI events that a webhook reported and the engine has not checked yet. They
-- were in memory before, and a restart lost them.
--
-- It only adds. The previous release does not read the table.
CREATE TABLE ci_events (
    instance    text NOT NULL,
    project     text NOT NULL,             -- the path in lower case
    head        text NOT NULL DEFAULT '',  -- '' when mr_iid names the change
    mr_iid      bigint NOT NULL DEFAULT 0,
    seq         bigint NOT NULL DEFAULT 1, -- adds 1 each time the event comes again
    tries       int NOT NULL DEFAULT 0,    -- failed checks since it last came
    next_try    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (instance, project, head, mr_iid)
);
CREATE INDEX ci_events_next_try ON ci_events (next_try);
```

- [ ] **Step 2: Write the failing store tests**

```go
func TestCIEventIsMergedAndFinished(t *testing.T) {
	// Add {main, Acme/Widgets, abc} and {main, acme/widgets, abc}: one row, Seq 2, Project "acme/widgets".
	// Finish it: NextCIEvent finds nothing.
}

func TestCIEventThatCameAgainStays(t *testing.T) {
	// Add, ev := Next, Add again. Finish(ev): the row stays, due now, with 0 tries.
	// The same with Retry(ev, time.Hour, 6) in place of Finish.
}

func TestCIEventIsRetriedLaterAndGivenUp(t *testing.T) {
	// Retry(ev, time.Hour, 3): givenUp false, and Next finds nothing.
	// Retry(ev, 0, 3) twice more: false, then true. The row is gone.
}

func TestAddCIEventSendsTheSignal(t *testing.T) {
	// a listener hears {Kind: "ci"} after AddCIEvent
}
```

- [ ] **Step 3: Run them, then implement `ci_events.go`**

Run: `go test ./internal/store -run 'CIEvent'`
Expected: FAIL, `undefined: CIEvent`

`AddCIEvent` is one statement, so the signal goes out with the row: `WITH up AS (INSERT ... ON CONFLICT ... DO UPDATE SET seq = ci_events.seq + 1, tries = 0, next_try = now()) SELECT pg_notify('pergent_sh', '{"kind":"ci"}')`. All times come from the Postgres clock.

Run: `go test ./internal/store -run 'CIEvent'`
Expected: PASS (SKIP without a database)

- [ ] **Step 4: Rewrite the engine and webhook tests**

The channel holds only wake-ups now, so these tests need the database (`newTestEnv`) where they used `ciEngine()` before. Keep the behavior each one names:

| Test | Now |
| --- | --- |
| `TestCIEventOutlivesTheTerm`, `TestCIEventCutInTheMiddle` | After the cut-off check, the row is there with `tries` 0 and is due |
| `TestCIEventIsGivenUpAfterItsTries` | 6 failed checks (a platform that answers 403), one line `CI event given up` with the head, no row |
| `TestANewCIEventGetsAllItsTries` | 5 failed checks, the event comes again, then 6 more checks |
| `TestCIChangedCoalesces` | Store rows, not channel length |
| `TestCIEventOutlivesAnOutage` | The database is closed: the check logs, returns, and does not wake itself |
| `TestCIChangedNeverBlocks`, `TestCISweepKeepsWhatHasNoRoom`, `TestCIEventOutlivesTheTermWithAFullQueue` | Delete: there is no queue to fill |

New:

```go
// Two events are due. One call checks one of them and wakes the loop for the
// next, so a burst can't keep the passes waiting.
func TestOneCIEventPerTurn(t *testing.T)

// A second engine on the same database checks the event that a webhook gave the first.
func TestCIEventOfAnotherPod(t *testing.T)
```

In `internal/webhook/ci_test.go`, `fakeCI` takes the context and can return an error. With an error, both platforms answer 200 and log `outcome=ci_store_error` at Error with no payload in it.

- [ ] **Step 5: Run them**

Run: `go test ./internal/webhook -run 'CI' && go vet ./internal/engine`
Expected: FAIL, the signatures of `CIChanged` do not match

- [ ] **Step 6: Implement**

- `CIChanged` and `CIChangedMR` call `Store.AddCIEvent` and then `wakeCI` (never blocks, room for one).
- `Run`: `case <-e.ciCh(): e.checkNextCIEvent(ctx)`. It reads one event, checks its runs with the code of today's `checkCIEvent`, and then:
  - the term is over: it leaves the row
  - the check worked: `FinishCIEvent`
  - the check failed: `RetryCIEvent(ctx, ev, ciRetryAfter, ciEventTries)` with `ciRetryAfter = time.Minute`, and the "given up" warning of today when it says so
  - an event was found and the database answered: `wakeCI`, for the next one
- `sweepCI` calls `wakeCI` in place of its `ciLater` loop. So the start of a term, and each sweep every 2 minutes, look at what is due.
- Delete `ciEvent`, `ciKey`, `ciPending`, `ciLater`, `ciTries`, `ciMu`, `ciEventQueue` and the functions that only they use.
- The webhooks pass `r.Context()`.

- [ ] **Step 7: Run the tests**

Run: `go vet ./... && go test ./internal/webhook -run 'CI' && go test ./internal/engine -run 'CIEvent|CIChanged|ForgetLastTerm|TestCI'`
Expected: PASS (database tests SKIP)

- [ ] **Step 8: Commit**

```bash
git add internal/store internal/engine internal/webhook
git commit -m "feat(engine): keep CI events in Postgres until they are checked"
```

### Task 3: Requests reach the leader

**Files:**
- Create: `internal/engine/signals.go`
- Modify: `internal/engine/engine.go` (fields), `internal/engine/term.go` (`StartTerm`, `EndTerm`), `internal/engine/readiness.go:122,647,669`, `internal/engine/security.go:214,1075,1115`, `cmd/pergent-sh/main.go`
- Test: `internal/engine/signals_test.go`

**Interfaces:**
- Consumes: `Signal`, `Notify`, the kinds and loops of Task 1, `wakeCI` of Task 2
- Produces:
  - field `Engine.Pod string`: the name of this process, the same value as the lease holder
  - `func (e *Engine) Hear(sig store.Signal)`: what the listener calls for every kind but `config`
  - `func (e *Engine) WakeAll()`: wakes the engine, scan, security and CI loops when this pod leads
  - `func (e *Engine) tell(ctx context.Context, sig store.Signal)`
  - `type Front struct{ *Engine; ctx context.Context }`, `func NewFront(ctx context.Context, e *Engine) *Front`, with its own `Wake()`, `ReconcileSoon(instance, project string)`, `RecheckReadiness(instance, project string)`, `RecheckAllReadiness()` and `WantGraph(instance, project string)`

`Engine.Wake`, `ReconcileSoon` and the others stay as they are: they act in this process, and the loops go on using them.

- [ ] **Step 1: Write the failing tests** [the first four need no database: `Store` is nil, and `tell` then sends nothing]

```go
func TestFrontActsAtOnceOnTheLeader(t *testing.T) {
	// StartTerm was called. Each of the 5 methods of Front fills the same
	// channel or map as the method of Engine does.
}

func TestAFollowerQueuesNothing(t *testing.T) {
	// No term. Hear each kind 300 times: wakeCh, scanWakeCh, securityWakeCh, ciCh,
	// reconcileCh, recheckCh and graphWantCh are empty.
}

func TestALeaderSkipsItsOwnSignal(t *testing.T) {
	// Pod "a" leads. Hear({Kind: reconcile_soon, From: "a", ...}): soonKeys is empty.
	// From "b", and From "": soonKeys has the repository.
}

func TestTheNextLeaderDoesWhatWasAskedInBetween(t *testing.T) {
	// A follower hears reconcile_soon, recheck_readiness and want_graph, then StartTerm:
	// all three are asked for. With the clock 61 s later, none is.
}

func TestFrontOfAFollowerWakesTheLeader(t *testing.T) {
	// 2 engines on one database, each with a listener that calls its Hear. Only b leads.
	// Each method of a's Front reaches b within 5 s, and a's queues stay empty.
}

func TestAResultOnAFollowerWakesTheLeader(t *testing.T) {
	// a scan result posted to a (CompleteScan, CompleteSecurityScan) wakes b's scan and security loop
}
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/engine -run 'TestFront|TestAFollower|TestALeaderSkips|TestTheNextLeader|TestAResultOnAFollower'`
Expected: FAIL, `undefined: NewFront`

- [ ] **Step 3: Implement**

- `leads bool` and `heard []heardSignal{sig, at}` are under one mutex, so a signal is either acted on or remembered, never neither. `StartTerm` sets `leads` right after `forgetLastTerm` and then acts on what was heard in the last minute. `EndTerm` clears `leads` first.
- A follower remembers `reconcile_soon`, `recheck_readiness` and `want_graph` for 1 minute (`heardFor`), and at most 1000 of them. It drops `wake` and `ci`: a new leader's first pass looks at everything. This closes the gap of up to 17 s in which no pod leads.
- `tell` acts at once when this pod leads, and sets `From` to `Pod` only then. It always sends too, because a pod that lost the lease can think for up to 10 s that it leads. It sends with `context.WithoutCancel(ctx)` and a 3 s limit. An error is a warning (`warnEvery`), with the kind and no payload.
- `Hear` skips a signal whose `From` is this pod. For `recheck_readiness`, `All` means `RecheckAllReadiness`, else `RecheckReadiness(sig.Instance, sig.Project)`, where an empty project keeps its meaning.
- The engine methods that HTTP calls and that wake a loop use `tell` with `wake` and the loop: `RequestScan`, `CompleteScan`, `ScanTooLarge`, `RequestSecurityScan`, `CompleteSecurityScan`, `failSecurityCaller`.
- `main.go`: compute `holderName()` once, for `eng.Pod` and the elector. `front := engine.NewFront(ctx, eng)` goes to `reviewapi.Handler.Wake`, to `dashboard.Options` (`Wake`, `ReconcileSoon`, `Readiness`, `Graphs`) and to `server.Deps.Wake`. The rest keeps `eng`.

- [ ] **Step 4: Run the tests**

Run: `go vet ./... && go test ./internal/engine -run 'TestFront|TestAFollower|TestALeaderSkips|TestTheNextLeader|TestAResultOnAFollower|Term|TestNoBackgroundContext' && go test ./cmd/pergent-sh -run 'TestLead|TestHolderName'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/engine cmd/pergent-sh
git commit -m "feat(engine): a request on any pod wakes the leader"
```

### Task 4: Cancel a scan on Substrate through the leader

**Files:**
- Modify: `internal/engine/security.go` (`CancelSecurityScan`, `RunSecurityScans`, `stopCancelledScan` comments), `docs/concepts/security-scan.md` (what Cancel does on Substrate)
- Test: `internal/engine/security_test.go:1000-1055`

**Interfaces:**
- Consumes: `tell`, `SignalWake`, `LoopSecurity`
- Produces: `func (e *Engine) stopCancelledScans(ctx context.Context)`

- [ ] **Step 1: Change the tests first**

```go
// TestSecurityCancelEndsActorScan: after CancelSecurityScan the scan is still running, with
// CancelRequestedAt set, and the fake runner saw no delete. After stopCancelledScans it is
// partial, "cancelled". With a delete that fails it stays running, and the sweep ends it later.

// TestSecurityCancelBeforeActor: the cancel comes during the launch. After the launch and one
// stopCancelledScans the scan is partial, "cancelled", and its actor run is closed.

// New. The cancel arrives on an engine that does not lead. The engine that leads ends the scan.
func TestSecurityCancelOnAFollower(t *testing.T)

// New. A scan on Kubernetes: a follower deletes the Job itself, as today.
func TestSecurityCancelOfAJobOnAFollower(t *testing.T)
```

- [ ] **Step 2: Run them**

Run: `go vet ./internal/engine`
Expected: FAIL, `stopCancelledScans` is undefined

- [ ] **Step 3: Implement**

- `CancelSecurityScan`: when `onActor(sc)`, it does not call `stopCancelledScan`. It calls `tell` with the security loop and returns the scan as recorded. The dashboard shows "Cancelling." for it already (`cancelRequested`). A running scan with no Job name yet also gets the `tell`, because its launch may still pick Substrate.
- `stopCancelledScans` lists `Store.RunningSecurityScans` and calls `stopCancelledScan` for each one with `CancelRequestedAt` set that is `onActor`. `RunSecurityScans` calls it on each wake, before `launchSecurityScans`, so a cancelled scan frees its slot first.
- `cancelSecurityScanOf` stays: only the leader's reconcile calls it.

- [ ] **Step 4: Run the tests and commit**

Run: `go vet ./internal/engine && go test ./internal/engine -run 'TestSecurityCancel'`
Expected: PASS (SKIP without a database)

```bash
git add internal/engine docs/concepts/security-scan.md
git commit -m "feat(engine): the leader ends a cancelled scan on Substrate"
```

### Task 5: The config signal, and a registry that can be loaded at any time

**Files:**
- Create: `internal/store/migrations/0069_config_signal.sql`
- Modify: `internal/instances/instances.go` (`Load`, `Put`, `change`, `Remove`), `internal/dashboard/api_read.go`
- Test: `internal/store/signals_test.go`, `internal/instances/instances_test.go`, `internal/dashboard/api_read_test.go`

**Interfaces:**
- Consumes: `Listen`, `SignalConfig`
- Produces: `func (d *Dashboard) ForgetInputs()`, which calls `d.inputs.invalidate()`

- [ ] **Step 1: Write the migration**

```sql
-- Every pod keeps the instances, the models and the skills of the repositories
-- in memory. These triggers tell all pods that a row changed, inside the
-- transaction that changed it, so no write can forget to do it. Postgres sends
-- equal messages of one transaction only once.
--
-- It only adds. A message that nobody listens to does nothing, so the previous
-- release works on this database, and what it writes reaches this release too.
CREATE FUNCTION signal_config_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('pergent_sh', '{"kind":"config"}');
    RETURN NULL;
END $$;
```

Then one `CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON <table> FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();` for each of: `instances`, `instance_secrets`, `llm_models`, `team_models`, `teams`, `team_repos`, `library_skills`, `team_skills`, `rule_sets`, `repo_defaults`, `dashboard_repos`.

- [ ] **Step 2: Write the failing tests**

```go
// Each write is heard as {Kind: "config"}: CreateInstance, UpdateInstance (secrets only),
// SetInstanceTrustMode, MarkInstanceRemoving, DeleteInstance, a model added and removed, a team
// model added, a team renamed and removed, a library skill saved, a team skill saved,
// CreateRuleSet, PutRepoDefaults, UpsertDashboardRepo. One table-driven test with one listener.
func TestConfigWritesSendTheSignal(t *testing.T)

// The heartbeat writes of an idle install must not reload every pod: RenewLease, ClaimSecurityScan
// with nothing queued and AddCIEvent send no config signal.
func TestOtherWritesSendNoConfigSignal(t *testing.T)

// A Load that read its rows before an instance was added ends after the Put: the instance is there.
func TestLoadDoesNotUndoAPut(t *testing.T)

// ForgetInputs: the next read of a repository's inputs asks the platform again.
func TestForgetInputs(t *testing.T)
```

`TestLoadDoesNotUndoAPut` needs a stop between the read and the swap: `Load` reads through a field `list func(context.Context) ([]store.InstanceRow, error)`, which `New` sets to `st.Instances`.

- [ ] **Step 3: Run them**

Run: `go test ./internal/instances -run 'TestLoadDoesNotUndoAPut' && go test ./internal/dashboard -run 'TestForgetInputs'`
Expected: FAIL, compile errors for `list` and `ForgetInputs`

- [ ] **Step 4: Implement**

- `Load` holds a new `instLoadMu` from the read to the swap. `Put`, `change` and `Remove` take `instLoadMu` too, before `mu`. The caller wrote the store before it calls them, so either the load began after that write and has it, or the change comes after the load and is put on top.
- A statement trigger fires also when no row changed. That is fine here: the engine writes the 11 tables only when it finishes a removal (`instances.go:55-59`) and when the config file takes over a repository (`reconcile.go:259`), never on a timer.

- [ ] **Step 5: Run the tests and commit**

Run: `go vet ./... && go test ./internal/instances -run 'TestLoad' && go test ./internal/dashboard -run 'TestForgetInputs' && go test ./internal/store -run 'ConfigSignal|TestConfigWrites'`
Expected: PASS (database tests SKIP)

```bash
git add internal/store internal/instances internal/dashboard
git commit -m "feat(store): every config write tells all pods"
```

### Task 6: Each pod connects what is stored

**Files:**
- Modify: `cmd/pergent-sh/connect.go`, `internal/store/instances.go`
- Test: `cmd/pergent-sh/connect_test.go`, `internal/store/instances_test.go`

**Interfaces:**
- Consumes: `Registry.All`, `Registry.Secrets`
- Produces:
  - `func (s *Store) InstanceSecretVersions(ctx context.Context) (map[string]time.Time, error)`: the newest `updated_at` of each instance's secrets
  - `func (c *connector) Sync(ctx context.Context) error`: only a failed read of the versions is an error

- [ ] **Step 1: Write the failing tests**

```go
func TestSyncFollowsTheStore(t *testing.T) {
	// 2 connectors, a and b, each with its own registry, on one database. b ran connectAll.
	// Added in the store: after Load and Sync on b, its platform and webhook secret are there.
	// Webhook secret changed: b's hook is the new one.
	// Deleted: b has no platform, hook, source or catalog of it.
	// A config-file instance is never touched.
}

func TestSyncLeavesAnUnchangedInstanceAlone(t *testing.T) {
	// 2 Syncs with no change: the fake GitLab got no request, and the platform is the same value.
	// Connect by the dashboard, then Sync: no second connection either.
}

func TestSyncTriesAFailedInstanceAgain(t *testing.T) {
	// GitLab answers 401 for 3 Syncs, then works: one Error line, and then connected, with the
	// "unreachable" item cleared. No secret in the logs.
}

func TestSyncSkipsAnInstanceBeingRemoved(t *testing.T) {
	// Removing and not connected: not connected now. Removing and connected: stays connected.
}

func TestTheNewerConnectionWins(t *testing.T) {
	// The fake GitLab holds the answer for the old token. Sync starts with it, then the
	// dashboard's Connect with new tokens ends. Release the old answer: the platform and the
	// hook are still the new ones. The same with Disconnect in place of Connect: nothing is there.
}

func TestAnInstanceThatHangsHoldsUpNoOther(t *testing.T) {
	// connectTimeout = 200 ms. One instance never answers, the other is connected.
}
```

- [ ] **Step 2: Run them**

Run: `go vet ./cmd/pergent-sh`
Expected: FAIL, `c.Sync` is undefined

- [ ] **Step 3: Implement**

- The connector keeps, by instance and under one mutex: `last int64` (the number of the newest attempt), `version time.Time`, `secrets instances.Secrets`, `target string` (platform, address and App IDs), `connected bool` and `failure string`.
- `Connect`, `Disconnect` and each connect of `Sync` first take the next number. `Sync` reads the version and then the secrets **after** it has the number, so a later number never has older secrets. The hook, and later the platform, are set only while the attempt's number is still the newest. The platform is built outside the mutex.
- `Sync` works on the instances of the dashboard in the registry:

| State | Action |
| --- | --- |
| Known here, not in the registry | `Disconnect` |
| Removing | Nothing |
| Connected, same version and target | Nothing |
| Connected, new version, but the same secrets and target | Record the version |
| Anything else | Connect |

- The connects of one `Sync` run at the same time, each with `var connectTimeout = 30 * time.Second`, and `Sync` waits for all of them.
- `connectFromDashboard` logs a failure at Error only when its text differs from `failure`, and at Debug otherwise.
- `connectAll` uses the same path, so the first `Sync` after a start does nothing.

- [ ] **Step 4: Run the tests and commit**

Run: `go vet ./... && go test ./cmd/pergent-sh -run 'TestSync|TestTheNewer|TestAnInstanceThatHangs|TestConnect|TestStartup'`
Expected: PASS (database tests SKIP)

```bash
git add cmd/pergent-sh internal/store
git commit -m "feat: each pod follows the instances in the database"
```

### Task 7: The listener, the reload, and the docs

**Files:**
- Create: `cmd/pergent-sh/signals.go`
- Modify: `cmd/pergent-sh/main.go` (one more entry in `loops`), `charts/pergent-sh/templates/deployment.yaml:9-12`, `docs/setup/install.md:84`, `docs/reference/configuration.md:140`, `docs/upgrading.md`, `CONTRIBUTING.md`, `CLAUDE.md`
- Test: `cmd/pergent-sh/signals_test.go`

**Interfaces:**
- Consumes: `Listen`, `Engine.Hear`, `Engine.WakeAll`, `Registry.Load`, `Registry.LoadLLM`, `Dashboard.ForgetInputs`, `connector.Sync`
- Produces: `type podSync struct { listen func(ctx context.Context, ready func(), hear func(store.Signal)) error; hear func(store.Signal); wakeAll func(); reload func(context.Context); every, retry time.Duration; log *slog.Logger }`, `func (p *podSync) run(ctx context.Context)`

- [ ] **Step 1: Write the failing tests** [the first four need no database: `listen` is a fake]

```go
func TestPodSyncReloadsOnConfigAndRoutesTheRest(t *testing.T) {
	// {config}: one reload, and hear is not called. {wake}: hear is called, and no reload.
}

func TestPodSyncMergesReloads(t *testing.T) {
	// 100 config signals while a reload runs: exactly one more reload after it.
	// Wake signals still reach hear while the reload runs.
}

func TestPodSyncAfterAReconnect(t *testing.T) {
	// listen fails after ready, 3 times: 3 reloads, 3 wakeAll, and one Warn line for each outage.
}

func TestPodSyncReloadsWithoutSignals(t *testing.T) {
	// listen always fails, every = 50 ms: reloads go on.
}

// The test the design asks for. 2 pods (registry, connector, webhook handler) on one database.
// The webhook secret changes on a. A webhook signed with the new one gets 200 from b, and the
// old one is refused. Once through NOTIFY, and once with a listen that never hears and
// every = 100 ms.
func TestAChangedWebhookSecretReachesTheOtherPod(t *testing.T)
```

- [ ] **Step 2: Run them**

Run: `go vet ./cmd/pergent-sh`
Expected: FAIL, `undefined: podSync`

- [ ] **Step 3: Implement**

- `run` has two goroutines and returns when both have. One listens, and starts again `retry` (2 s) after an error. The other reloads: on a request (a channel with room for one), and every `every` (60 s). So a slow GitLab never holds up a wake-up.
- `ready` asks for a reload and calls `wakeAll`.
- `reload` in `main.go` does, in this order, and goes on after an error, which it logs: `reg.Load`, `reg.LoadLLM`, `dash.ForgetInputs` (with the dashboard on), `conn.Sync`. The error of `LoadLLM` can hold a key's name but no key. Log it as the start does, through `reg.Redact`.
- `podSync.run` goes into `loops`, which run on every pod.

- [ ] **Step 4: Run the tests**

Run: `go vet ./... && go test ./cmd/pergent-sh -run 'TestPodSync|TestAChangedWebhookSecret'`
Expected: PASS (the last one SKIPs without a database)

- [ ] **Step 5: Docs and comments**

- `deployment.yaml`: the comment gives today's reasons for one replica (the limits are counted per pod, and code graphs are written for one pod), and says "releases up to 0.37.0 take no lease". It says 0.36.0 now, and 0.37.0 has no lease either.
- `install.md:84`: still **one replica**. Replace "a config change ... does not reach other pods yet" with the same two reasons. `limits.md:14` ("One replica") stays as it is.
- `configuration.md`, `DATABASE_URL`: "pergent.sh uses `LISTEN`, so connect directly or through a pooler in session mode. With a pooler in transaction mode it still works, but changes and wake-ups between pods can take up to 60 seconds."
- `upgrading.md`, a new `## Unreleased`: CI events survive a restart. Migrations `0068` and `0069` only add, and rolling back is safe (0.38.0 ignores stored CI events, and the 2-minute sweep still releases a waiting run). Each pod uses one more database connection. A scan on Substrate shows "Cancelling." for up to a minute. The pooler note. No new config key and no new Helm value.
- `CONTRIBUTING.md` and `CLAUDE.md`, next to the rule for migrations: "From 0.38.0 on, two releases can run at the same time during a rollout. A change must be safe while the old and the new release both read and write."

Run: `helm template charts/pergent-sh -f charts/pergent-sh/ci-values.yaml | grep -E 'replicas:|type: Recreate'`
Expected: `replicas: 1` and `type: Recreate`

- [ ] **Step 6: Commit**

```bash
git add cmd/pergent-sh charts/pergent-sh docs CONTRIBUTING.md CLAUDE.md
git commit -m "feat: pods share wake-ups and config changes"
```

---

## Calls made in this plan (for the owner to check)

- **Triggers send the `config` signal,** not each write in Go. The spec asks for a message inside the transaction of every such write. A trigger can't be forgotten in a later change, and it also covers the admin commands and the release before.
- **A follower remembers repository requests for 1 minute.** The spec says it drops them. Without this, a repository that is switched on in the up to 17 s after a crash can wait for the next full reconcile, up to an hour. The memory is limited to 1000 requests, so it can't fill.
- **The leader also acts directly on its own requests.** So an install with one replica behind a pooler in transaction mode loses no speed.
- **The inputs view of the dashboard is read again after at most 60 s** (5 minutes today), because the whole reload empties it.

## Left for plan 3

- The time of the last full reconcile, the 3 limits, the graph lock, `/readyz`, the metrics, the chart values, `docs/concepts/high-availability.md`.
- Other memory of one pod that was looked at and can stay: the list of reachable repositories, the link details and the keys of the sign-in providers. Each is a short cache of something outside pergent.sh.
