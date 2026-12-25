# HA 3: Ready to Scale Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `replicaCount: 2` works: no limit counts per pod, no request between pods is lost for long, and the chart, the probes, the metrics and the docs know about several pods.

**Architecture:** What one pod still keeps for itself moves to Postgres: the time of the last full reconcile, the 3 limits and the graph lock. A new leader reads the instances again before it removes anything, and a small database check finds the repositories whose request was lost. The chart gets `replicaCount`, and only the leader exports the metrics that come from the database.

**Tech Stack:** Go, pgx v5.7, PostgreSQL 16, Helm.

**Spec:** `docs/superpowers/specs/2026-12-12-leader-election-design.md`, sections "In-memory limits", "Graphs", "Health and metrics", "Chart", "Upgrade and rollback" and "Docs". This plan is step 3 of its "Order of work". Tasks 2 and 6 come from the reviews of step 2 and of the CI read before an approval.

## Global Constraints

- The chart default stays `replicaCount: 1`. With it, the rendered manifests are the same as today, except for the readiness probe and comments.
- No new config key, no new RBAC rule, no new Go module.
- A migration only adds. The release before (0.38.0) must run on the migrated database, also at the same time as this one. No migration alters `engine_lease`: an `ALTER TABLE` that waits there would block the renews of the leader.
- The Postgres clock decides every time that pods compare: the limits, the source download and the last reconcile. Tests move the stored time back instead of the clock.
- Engine code gets no `context.Background()` (`TestNoBackgroundContextInTheEngine`).
- A limit that can't be read refuses the request with a 500. It never lets it through.
- A secret never reaches a log, an error, a metric or an HTTP answer.
- The repository is public: no private hostnames, company names, emails or local paths in code, tests, docs or commit messages.
- Run only named tests locally (`go test ./pkg -run 'TestName'`). The full run is CI only. Tests that need Postgres skip without `PERGENT_SH_TEST_DATABASE_URL`, and then only a green CI `test` job counts. Never start a container. In such a test, "Expected: FAIL" locally means a compile error or SKIP.
- User-facing text is in easy English.

## Review Focus

1. Postgres is away for a minute while 2 pods run. Both leave the Service, neither is restarted, and both come back by themselves. (Tasks 7 and 8)
2. 40 password attempts from one address reach 2 pods at the same time. At most 20 are checked. (Task 3)
3. An instance and its repository were added on the other pod, and this pod missed the signal and becomes the leader. It removes nothing of them. (Task 2)
4. A pod dies in the middle of a source download or a graph write. The next try works within a minute, and no half file is served. (Tasks 4 and 5)
5. An install keeps one replica and sets no new value. It upgrades with no step. (Task 8)

---

## Files

| File | Responsibility |
| --- | --- |
| `internal/store/migrations/0070_last_reconcile.sql`, `internal/store/last_reconcile.go` | When the last full reconcile finished, and with which setup |
| `internal/engine/settle.go` | Finds repositories whose request was lost |
| `internal/store/migrations/0071_limits.sql`, `internal/store/limits.go` | Password attempts and review API requests |
| `internal/store/migrations/0072_security_source.sql`, `internal/store/security_source.go` | The source download of a scan |
| `internal/store/graph_lock.go` | The lock of one graph file |
| `charts/pergent-sh/templates/pdb.yaml` | The PodDisruptionBudget |
| `docs/concepts/high-availability.md` | How several replicas work |

### Task 1: The last full reconcile in Postgres

A new term skips the full reconcile when one finished less than an hour ago. Today only this process knows that time. Another pod may have led since.

**Files:**
- Create: `internal/store/migrations/0070_last_reconcile.sql`, `internal/store/last_reconcile.go`
- Modify: `internal/engine/engine.go:160-162,456-470,569-581`, `internal/engine/reconcile.go:56-67`, `internal/engine/term.go:137-142`, `cmd/pergent-sh/main.go` (where `eng` is built)
- Test: `internal/store/last_reconcile_test.go`, `internal/engine/run_test.go`, `internal/engine/term_test.go`, `internal/engine/missed_test.go:621`

**Interfaces:**
- Produces:
  - `func (s *Store) SetReconciled(ctx context.Context, setup string) error`
  - `func (s *Store) ReconciledAgo(ctx context.Context, setup string, since time.Time) (ago time.Duration, ok bool, err error)`
  - `Engine.Started time.Time` (the database clock when the process started) and `Engine.Setup string`
  - `func setupID(config []byte, image string) string` in `cmd/pergent-sh`: the hex SHA-256 of both, with a zero byte between them
- Removes: `Engine.reconciledAt`

- [ ] **Step 1: Write the migration**

```sql
-- When the last full reconcile finished, on any pod. A new leader skips its
-- own when that was a moment ago. setup names the config file and the image of
-- the pod that did it: another setup can have other repositories.
--
-- It is not a column of engine_lease, because the pod that leads renews that
-- row all the time, and a migration that waits for the table would stop it.
-- It only adds. The previous release does not read the table.
CREATE TABLE last_reconcile (
    id          int PRIMARY KEY CHECK (id = 1),
    finished_at timestamptz NOT NULL,
    setup       text NOT NULL
);
```

- [ ] **Step 2: Write the failing tests**

```go
func TestReconciledAgo(t *testing.T) {
	// no row: ok false
	// SetReconciled("a"): ok true for ("a", a minute before), ago under 5 s
	// ok false for setup "b", and for a since after finished_at
	// finished_at moved 30 minutes back: ago is about 30 minutes
	// finished_at in the future (the clock stepped back): ok false
	// SetReconciled("b") replaces the row: ok false for "a"
}

func TestATermSkipsTheReconcileOfAnotherPod(t *testing.T) {
	// 2 engines on one database, same Setup, both Started before.
	// a runs a full Reconcile. Then b starts a term: b asks the fake GitLab for no project.
}

func TestATermReconcilesAfterAnotherSetup(t *testing.T) {
	// the same with b.Setup different, and with b.Started after a's reconcile: b reconciles in full.
}

func TestSetupID(t *testing.T) {
	// another config or another image gives another ID; ("ab","c") and ("a","bc") differ
}
```

- [ ] **Step 3: Run them**

Run: `go test ./internal/store ./internal/engine ./cmd/pergent-sh -run 'TestReconciledAgo|TestATerm|TestSetupID'`
Expected: FAIL, `undefined: setupID`

- [ ] **Step 4: Implement**

- `SetReconciled` is one upsert with `clock_timestamp()`. `Reconcile` calls it where it sets `reconciledAt` today. A failure is a warning: the next term then reconciles once more.
- `Run` asks `ReconciledAgo(ctx, e.Setup, e.Started)`. `untilReconcile(ago time.Duration, ok bool) time.Duration` is 0 when `ok` is false, else `max(reconcileInterval-ago, 0)`. An error is logged and counts as not ok.
- A process that starts still does a full reconcile, as today: `Started` is after the last one. So a changed secret in the environment is used at once.
- `main.go` sets `Started` from `st.Now(ctx)` and `Setup` from the config file and `PERGENT_SH_IMAGE`.
- `run_test.go` and `missed_test.go` set the row instead of the field. The comment of `forgetLastTerm` loses its paragraph about one replica.

- [ ] **Step 5: Run them again**

Run: `go vet ./internal/store ./internal/engine ./cmd/pergent-sh && go test ./internal/store ./internal/engine ./cmd/pergent-sh -run 'TestReconciledAgo|TestATerm|TestSetupID|TestRun|TestTwoTerms|Term'`
Expected: PASS (SKIP without a database)

- [ ] **Step 6: Commit**

```bash
git add internal/store internal/engine cmd/pergent-sh
git commit -m "feat(engine): keep the time of the last full reconcile in Postgres"
```

### Task 2: The leader knows every instance, and finds lost requests

Two gaps with several pods. `reconcile` reads the instances from memory. A leader that has not loaded a new instance takes its projects for left-overs and deletes their rows (`removeProject`, `!configured`). And `reconcile_soon` is lost when the leader's listener is down, so a repository waits up to an hour.

**Files:**
- Create: `internal/engine/settle.go`
- Modify: `internal/engine/reconcile.go:94-118`, `internal/engine/engine.go` (a ticker and a channel in `Run`), `internal/engine/signals.go` (`WakeAll`), `internal/engine/term.go` (`forgetLastTerm`)
- Test: `internal/engine/settle_test.go`, `internal/engine/reconcile_test.go`

**Interfaces:**
- Consumes: `instances.Registry.Load`, `settings.Resolver.List`, `Engine.pausedRepos`, `Store.Projects`, `Engine.ReconcileSoon`
- Produces:
  - `func unsettled(on []settings.Effective, paused map[repoKey]bool, stored []store.Project, removing []string) []RepoKey`
  - `func (e *Engine) settle(ctx context.Context)`
  - `settleInterval = 5 * time.Minute`, `settleAgain = time.Hour`, `registryLimit = 10 * time.Second`

- [ ] **Step 1: Write the failing tests**

```go
func TestUnsettled(t *testing.T) {
	// a table; each row gives one repository and whether it is returned
	// on, no stored project                    -> yes
	// on, stored in another letter case        -> no
	// on, stored with ReviewFrom nil (resumed) -> yes
	// paused, stored with ReviewFrom set       -> yes
	// paused, stored with ReviewFrom nil       -> no
	// off, stored                              -> yes
	// an instance being removed                -> RepoKey{Instance: name}
}

func TestReconcileLoadsTheInstancesFirst(t *testing.T) {
	// The registry of the engine was loaded before instance "lab" and its project were stored.
	// Reconcile: the project row of "lab" is still there.
}

func TestReconcileRemovesNothingWithoutTheInstances(t *testing.T) {
	// Load fails: Reconcile returns an error, no project row is deleted, and
	// ReconcileRepos keeps its keys.
}

func TestSettleAsksOncePerHour(t *testing.T) {
	// a repository that is switched on and can't be set up: settle asks for it once, not again
	// 5 minutes later, and again after an hour
}

func TestARemovalOfAnotherPodFinishes(t *testing.T) {
	// MarkInstanceRemoving in the database only, no signal: settle, then the asked reconcile:
	// the instance is gone.
}
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/engine -run 'TestUnsettled|TestReconcileLoads|TestReconcileRemovesNothing|TestSettle|TestARemoval'`
Expected: FAIL, `undefined: unsettled`

- [ ] **Step 3: Implement**

- `reconcile` starts with `e.registry().Load` under `registryLimit`. An error returns `whole = false` before anything else, like the errors of the other lists there. `finishRemovals` runs after it and so knows an instance that another pod is removing.
- `settle` loads the registry in the same way, reads the lists (database only, no platform) and calls `ReconcileSoon` for each key that it did not ask for in the last `settleAgain`. It keeps those times in `settleTried`. Only the engine loop touches the map, and `forgetLastTerm` empties it.
- `Run` calls `settle` every `settleInterval`, and when `WakeAll` asks for it through a channel with room for one. `WakeAll` runs after a listener connected again.
- A lost `recheck_readiness` still waits for the next recheck, and a lost `want_graph` for the next review. Both only delay an extra. Say so in the comment of `settle`.

- [ ] **Step 4: Run them again**

Run: `go vet ./internal/engine && go test ./internal/engine -run 'TestUnsettled|TestReconcile|TestSettle|TestARemoval|TestWakeAll|Removal'`
Expected: PASS (SKIP without a database)

- [ ] **Step 5: Commit**

```bash
git add internal/engine
git commit -m "fix(engine): a new leader reads the instances first and finds lost requests"
```

### Task 3: Password attempts and review API requests in Postgres

**Files:**
- Create: `internal/store/migrations/0071_limits.sql`, `internal/store/limits.go`
- Modify: `internal/dashboard/limit.go`, `internal/dashboard/auth.go:129-160`, `internal/dashboard/password.go:181,325`, `internal/reviewapi/limiter.go`, `internal/reviewapi/handler.go:19-76,164-169`, `cmd/pergent-sh/main.go` (the handler, and a prune loop)
- Test: `internal/store/limits_test.go`, `internal/dashboard/password_test.go`, `internal/reviewapi/limiter_test.go`, `internal/reviewapi/handler_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) LoginAttempt(ctx context.Context, client string, limit int, window time.Duration) (ok bool, err error)`
  - `func (s *Store) PruneLoginAttempts(ctx context.Context, window time.Duration) (int, error)`
  - `func (s *Store) TakeAPIRequest(ctx context.Context, keyID int64, perHour int) (ok bool, wait time.Duration, err error)`, also in `reviewapi.Store`
  - `func limitKey(ip string) string` in `internal/dashboard`
- Removes: `dashboard.limiter`, `reviewapi.Limiter` and `Handler.Limiter`. `clientIP` and `retryAfter` stay.

- [ ] **Step 1: Write the migration**

```sql
-- Two limits that each pod counted for itself.
-- login_attempts holds the password attempts of the last 5 minutes. client is
-- the IP address, or a hash when the header held something else.
-- api_rate_limits holds when the allowance of a review API key is full again.
--
-- It only adds. The previous release does not read the tables: next to it,
-- each release counts for itself.
CREATE TABLE login_attempts (
    client text NOT NULL,
    at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX login_attempts_client_at ON login_attempts (client, at);
CREATE INDEX login_attempts_at ON login_attempts (at);
CREATE TABLE api_rate_limits (
    key_id  bigint PRIMARY KEY REFERENCES api_keys (id) ON DELETE CASCADE,
    full_at timestamptz NOT NULL
);
```

- [ ] **Step 2: Write the failing tests**

```go
func TestLoginAttemptAcrossPods(t *testing.T) {
	// 2 stores on one database, 40 goroutines, one client, limit 20: exactly 20 ok
	// another client is ok. A refused attempt adds no row.
	// the rows moved 5 minutes back: ok again
}

func TestPruneLoginAttempts(t *testing.T) {
	// 2 old rows and 1 new one: returns 2, and the new one stays
}

func TestTakeAPIRequest(t *testing.T) {
	// 2 stores, perHour 3: 3 ok in any mix, the 4th refused with wait in (19m, 20m]
	// a second refusal does not make the wait longer
	// full_at moved 20 minutes back: one more ok, and only one
	// another key has its own allowance. perHour 0 counts as 1.
	// the limit lowered from 600 to 1 after one request: refused
}

func TestLimitKey(t *testing.T) {
	// "203.0.113.7" -> itself; "::ffff:203.0.113.7" -> "203.0.113.7"
	// "2001:DB8::1" -> "2001:db8::1"; "unknown", "" and 10000 bytes -> "sha256:" + 64 hex digits
}

func TestSignInRefusesWhenTheLimitCantBeRead(t *testing.T) {
	// the store is closed: 500, and verify was never called
}
```

`TestLimiter` and `TestLimiterCap` go. The handler tests of the 429 answers stay, with a fake or real store.

- [ ] **Step 3: Run them**

Run: `go test ./internal/store ./internal/dashboard ./internal/reviewapi -run 'TestLoginAttempt|TestPruneLogin|TestTakeAPI|TestLimitKey|TestSignInRefuses'`
Expected: FAIL, `undefined: limitKey`

- [ ] **Step 4: Implement**

- `LoginAttempt` is one transaction: `pg_advisory_xact_lock(hashtextextended('login/' || $1, 0))`, then a count of the rows newer than `now() - window`, then the insert when the count is under the limit.
- `TakeAPIRequest` first tries this. No row back means refused, and a second read gives the wait: `full_at + interval - 1 hour - now()`.

```sql
INSERT INTO api_rate_limits AS l (key_id, full_at) VALUES ($1, now() + $2::interval)
ON CONFLICT (key_id) DO UPDATE SET full_at = GREATEST(l.full_at, now()) + $2::interval
    WHERE GREATEST(l.full_at, now()) + $2::interval <= now() + interval '1 hour'
RETURNING true
```

- An error of `LoginAttempt` answers 500 with the text that the same handler has for a failed account read. An error of `TakeAPIRequest` is `writeInternal`, like a key that can't be read.
- Every pod prunes the attempts every 5 minutes, next to the other prune loops in `main.go`.
- The old limit of 100000 addresses in memory has no follower: a row is small and lives 5 minutes.

- [ ] **Step 5: Run them again**

Run: `go vet ./internal/store ./internal/dashboard ./internal/reviewapi ./cmd/pergent-sh && go test ./internal/store ./internal/dashboard ./internal/reviewapi -run 'TestLoginAttempt|TestPruneLogin|TestTakeAPI|TestLimitKey|TestSignIn|TestPassword|TestClientIP|RateLimit|RetryAfter'`
Expected: PASS (SKIP without a database)

- [ ] **Step 6: Commit**

```bash
git add internal/store internal/dashboard internal/reviewapi cmd/pergent-sh
git commit -m "feat: count password attempts and review API requests for all pods"
```

### Task 4: The source download of a scan in Postgres

**Files:**
- Create: `internal/store/migrations/0072_security_source.sql`, `internal/store/security_source.go`
- Modify: `internal/engine/security.go:883,1102,1143,1151-1257`, `internal/engine/engine.go:229-230`, `internal/engine/term.go:133-135`
- Test: `internal/store/security_source_test.go`, `internal/engine/security_result_test.go:696-830`, `internal/engine/term_test.go:239,292`

**Interfaces:**
- Produces:
  - `func (s *Store) TakeSecuritySource(ctx context.Context, id, holder string, maxTries int, hold time.Duration) (bool, error)`
  - `func (s *Store) KeepSecuritySource(ctx context.Context, id, holder string, hold time.Duration) (bool, error)`
  - `func (s *Store) EndSecuritySource(ctx context.Context, id, holder string) error`
  - `sourceHold = time.Minute`, `sourceKeepEvery = 20 * time.Second` in the engine, variables for the tests
- Removes: `sourceGate`, `sourceTries` and `Engine.securitySources`. `securitySourceTries = 3` stays.

- [ ] **Step 1: Write the migration**

```sql
-- The source download of a security scan: how many started, who runs the one
-- that runs now, and until when that one counts as running if its pod dies.
-- Each pod counted them for itself before.
--
-- It only adds. The previous release does not read the columns.
ALTER TABLE security_scans ADD COLUMN source_tries int NOT NULL DEFAULT 0;
ALTER TABLE security_scans ADD COLUMN source_holder text NOT NULL DEFAULT '';
ALTER TABLE security_scans ADD COLUMN source_until timestamptz;
```

- [ ] **Step 2: Write the failing tests**

```go
func TestTakeSecuritySourceAcrossPods(t *testing.T) {
	// 2 stores, 10 goroutines on one running scan: exactly 1 ok
	// End by another holder changes nothing; End by the holder lets the next one in
	// after 3 takes: never again. A scan that is not running: false.
	// source_until moved into the past (the pod died): ok, and Keep of the old holder is false
}

func TestSourceDownloadIsKept(t *testing.T) {
	// sourceHold 200 ms, sourceKeepEvery 50 ms, an archive that is read for 600 ms:
	// a second OpenSecuritySource is security.Busy all the time, and works after Close
}

func TestSourceDownloadStopsWhenItsHoldIsLost(t *testing.T) {
	// source_holder changed in the database: the context of the archive ends
}
```

- [ ] **Step 3: Run them**

Run: `go test ./internal/store ./internal/engine -run 'TestTakeSecuritySource|TestSourceDownload'`
Expected: FAIL, `undefined: sourceHold`

- [ ] **Step 4: Implement**

- `TakeSecuritySource` is one `UPDATE` with all conditions in its `WHERE`: the scan runs, `source_tries` is under the limit, and `source_until` is empty or over.
- `OpenSecuritySource` takes the hold where it calls `securitySources.take`, with a random holder. The archive gets a context that `gatedSource` can cancel. A goroutine keeps the hold every `sourceKeepEvery`. When `KeepSecuritySource` returns false it cancels the download. A database error does not: the hold can last until the next try.
- `gatedSource.Close` stops that goroutine and waits for it, then calls `EndSecuritySource` with a settle context. A second `Close` does nothing.
- The `forget` calls go: the counts end with the scan's row.

- [ ] **Step 5: Run them again**

Run: `go vet ./internal/store ./internal/engine && go test -race ./internal/store ./internal/engine -run 'TestTakeSecuritySource|TestSourceDownload|SecuritySource|TestForgetLastTerm|Term'`
Expected: PASS (SKIP without a database)

- [ ] **Step 6: Commit**

```bash
git add internal/store internal/engine
git commit -m "feat(engine): one source download of a scan at a time, on all pods"
```

### Task 5: The lock of a graph file

**Files:**
- Create: `internal/store/graph_lock.go`
- Modify: `internal/engine/graphs.go:136-172,340-530`, `internal/engine/engine.go:214-218`
- Test: `internal/store/graph_lock_test.go`, `internal/engine/graphs_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) LockGraph(ctx context.Context, instance, project string) (*GraphLock, error)`
  - `func (l *GraphLock) Held(ctx context.Context) error`, `func (l *GraphLock) Unlock()`
  - `func writeGraphFile(path string, b []byte, held func() error) error`
  - `graphLockWait = 10 * time.Second`
- Removes: `Engine.graphMu`

- [ ] **Step 1: Write the failing tests**

```go
func TestLockGraph(t *testing.T) {
	// 2 stores: the second LockGraph of ("main", "Acme/Widgets") waits while the first holds
	// ("main", "acme/widgets"), and gets it after Unlock
	// another project is free at the same time
	// the pool is used up by other transactions: LockGraph still works
	// ctx ends while it waits: an error, and pg_stat_activity shows no connection of it
	// pg_terminate_backend on its connection: Held is an error, and the other store gets the lock
}

func TestWriteGraphFileChecksTheLock(t *testing.T) {
	// held returns an error: the old file is unchanged and no .tmp file stays
}

func TestCompleteGraphOfAnOldBuild(t *testing.T) {
	// the build is replaced while CompleteGraph waits for the lock: the file is not written
}

func TestAGraphWithNoFileIsBuiltAgain(t *testing.T) {
	// the row has the head's commit and the file is missing: checkGraphHead queues a build
	// with the file there: no build
}
```

- [ ] **Step 2: Run them**

Run: `go test ./internal/store ./internal/engine -run 'TestLockGraph|TestWriteGraphFile|TestCompleteGraph|TestAGraphWithNoFile'`
Expected: FAIL, `s.LockGraph undefined`

- [ ] **Step 3: Implement**

- `LockGraph` opens a connection of its own, as `Listen` does: a lock that waits in the pool could use up all its connections. It begins a transaction, sets `idle_in_transaction_session_timeout` to 2 minutes with `SET LOCAL`, and takes `pg_advisory_xact_lock(hashtextextended('graph/' || $1 || '/' || lower($2), 0))`. A transaction lock also works behind a pooler in transaction mode.
- `Held` pings the connection. `Unlock` rolls back and closes, with a context that is not cancelled and a 5 s limit.
- `CompleteGraph` and `DropGraph` wait for the lock for `graphLockWait`. `CompleteGraph` returns the error, so the Job posts again. `DropGraph` logs it, like its other failures.
- Under the lock, `CompleteGraph` reads `GraphBuild` again. A build that is not the running one any more writes nothing and is `codegraph.Stored`.
- `writeGraphFile` calls `held` right before the rename. A pod that was stopped for minutes then doesn't replace a newer file.
- `checkGraphHead` skips the build only when the file is there too. Only `os.ErrNotExist` counts as missing. This matters now: an install that moves to a ReadWriteMany volume starts with an empty one.

- [ ] **Step 4: Run them again**

Run: `go vet ./internal/store ./internal/engine && go test ./internal/store ./internal/engine -run 'Graph'`
Expected: PASS (SKIP without a database)

- [ ] **Step 5: Commit**

```bash
git add internal/store internal/engine
git commit -m "feat(engine): lock a graph file for all pods, and build a missing one again"
```

### Task 6: A slow platform holds up less

One instance that hangs delays every other settings change on that pod by about 30 s. And 20 approvals at the same time with a slow CI API can hold the engine for 10 minutes.

**Files:**
- Modify: `cmd/pergent-sh/signals.go`, `cmd/pergent-sh/main.go` (`podSync`), `internal/engine/publish.go:75-90`, `internal/engine/ci.go:54-56,504-550`, `internal/engine/engine.go` (a field), `docs/concepts/ci-jobs.md` ("Just before an approval")
- Test: `cmd/pergent-sh/signals_test.go`, `internal/engine/ci_test.go`

**Interfaces:**
- Produces:
  - `podSync.connect func(context.Context)`, next to `reload`
  - `func newConnecter(reg *instances.Registry, conn *connector, log *slog.Logger) *reloader`
  - `Engine.ciSpent map[string]time.Duration`: the time that the CI reads before an approval took in this publish pass, by instance

- [ ] **Step 1: Write the failing tests**

```go
func TestAHangingConnectHoldsUpNoReload(t *testing.T) {
	// connect blocks. 2 more config signals: reload runs for each of them within 1 s.
	// connect is released: it runs once more, not twice, and never next to itself.
}

func TestConnectComesAfterAReload(t *testing.T) {
	// each connect sees the count of a reload that ended before it began
}

func TestConfirmCISharesItsTime(t *testing.T) {
	// ciApproveBudget 50 ms, a slow CI API on "main", 3 runs of "main" and 1 of "other" in one pass:
	// the first run takes about 50 ms, the other two of "main" fail with no request sent,
	// and "other" is read. After ciSpent is emptied, "main" is read again.
	// on the last try with no time left: the jobs are unreadable, as after a failed read
}
```

- [ ] **Step 2: Run them**

Run: `go test ./cmd/pergent-sh ./internal/engine -run 'TestAHangingConnect|TestConnectComesAfter|TestConfirmCI'`
Expected: FAIL, `unknown field connect`

- [ ] **Step 3: Implement**

- `podSync.run` gets a third goroutine for `connect`. The reload goroutine asks it after each reload, through a channel with room for one. `newReloader` keeps the instances, the models and the kept skills. `newConnecter` has only `conn.Sync`, with its limit of today.
- `PublishOnce` sets `ciSpent` to nil before its loop. `confirmCI` gives a read `ciApproveBudget` less what its instance spent, and adds what the read took. With nothing left it fails at once with "the CI jobs could not be read in time in this pass". Such a failure counts as a try, as the read before it on the same instance failed too. (Changed during the work: a run that finds no time left for its read loses no try.)
- The docs sentence becomes: "If the read fails, or the reads of one instance take more than 30 seconds in one pass, …".

- [ ] **Step 4: Run them again**

Run: `go vet ./cmd/pergent-sh ./internal/engine && go test -race ./cmd/pergent-sh ./internal/engine -run 'TestPodSync|TestReloader|TestAHangingConnect|TestConnectComesAfter|TestConfirmCI'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add cmd/pergent-sh internal/engine docs/concepts/ci-jobs.md
git commit -m "fix: a slow platform holds up fewer settings and approvals"
```

### Task 7: `/readyz`, the leader metric and the log line

**Files:**
- Modify: `internal/server/server.go` (`Deps`, `Routes`), `internal/store/store.go`, `internal/web/embed.go:52`, `internal/dashboard/jwt.go:325`, `openapi.yaml:30,847`, `internal/metrics/metrics.go`, `cmd/pergent-sh/metrics.go`, `cmd/pergent-sh/main.go`, `internal/engine/signals.go`, `internal/lease/elector.go:26-29,248-268`
- Test: `internal/server/server_test.go`, `internal/web/embed_test.go`, `internal/dashboard/signin_jwt_test.go`, `internal/metrics/metrics_test.go`, `cmd/pergent-sh/metrics_test.go`, `internal/lease/elector_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) Ping(ctx context.Context) error`
  - `server.Deps.Ready func(context.Context) error`; nil counts as ready
  - `metrics.EngineLeader = "pergent_sh_engine_leader"`, a gauge
  - `func (e *Engine) Leads() bool`
  - `func podMetrics(leads func() bool, source func(context.Context) (metrics.Snapshot, error)) func(context.Context) (metrics.Snapshot, error)`

- [ ] **Step 1: Write the failing tests**

```go
func TestReadyz(t *testing.T) {
	// Ready nil or no error: 200 "ok". An error: 503 "not ready", and the body has none of its text.
	// Ready that hangs: 503 after about 2 s. /healthz is 200 in every case.
	// 3 failures and then a success: one Warn and one Info line
}

func TestPodMetrics(t *testing.T) {
	// leads false: the page has only pergent_sh_engine_leader 0, and source was not called
	// leads true: pergent_sh_engine_leader 1 and everything of source
	// source fails on the leader: an error, as today
}

func TestLeads(t *testing.T) {
	// false, StartTerm: true, EndTerm: false
}

func TestAWaitForTheLeaseIsOneLine(t *testing.T) {
	// 100 refused tries: one Info line and no Warn
}
```

Add `/readyz` to the path lists of `embed_test.go` and `signin_jwt_test.go`, next to `/healthz`.

- [ ] **Step 2: Run them**

Run: `go test ./internal/server ./internal/lease ./internal/engine ./cmd/pergent-sh -run 'TestReadyz|TestPodMetrics|TestLeads|TestAWait'`
Expected: FAIL, `unknown field Ready`

- [ ] **Step 3: Implement**

- `GET /readyz` gives `Ready` 2 seconds. `main.go` passes `st.Ping`, on the normal pool: a pod that gets no connection for 30 s can't serve requests either.
- `Leads` reads `leads` under `signalMu`. During a takeover two pods can report 1 for a few seconds.
- The help text of the gauge: "1 on the pod that runs the engine, 0 on the others. Only that pod exports the other metrics."
- `noteRefused` logs once: "another pod holds the lease; this pod serves requests and waits to lead". The warning after a minute goes with `leaseWaitWarn`, `waitWarn`, `waitWarned` and their tests: with several replicas a long wait is normal.
- `openapi.yaml` gets `/readyz` with 200 and 503.

- [ ] **Step 4: Run them again**

Run: `go vet ./... && go test ./internal/server ./internal/web ./internal/lease ./internal/metrics ./cmd/pergent-sh -run 'TestReadyz|TestRoutes|TestHandler|TestPodMetrics|TestMetrics|TestAWait|TestElector|Healthz' && go test ./internal/engine ./internal/dashboard -run 'TestLeads|PagePath'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal cmd openapi.yaml
git commit -m "feat: /readyz, and a metric that shows the leader"
```

### Task 8: The chart

**Files:**
- Create: `charts/pergent-sh/templates/pdb.yaml`
- Modify: `charts/pergent-sh/templates/deployment.yaml:7-15,100-116,186-189`, `charts/pergent-sh/templates/graphs-pvc.yaml`, `charts/pergent-sh/templates/_helpers.tpl` (`pergent-sh.validate`), `charts/pergent-sh/values.yaml`, `charts/pergent-sh/README.md` (generated), `.github/workflows/ci.yml` (job `chart`)

**Interfaces:**
- Produces these values:

| Value | Default | Effect |
| --- | --- | --- |
| `replicaCount` | `1` | |
| `strategy` | `{}` | Empty: `Recreate` for one replica, else `RollingUpdate` with `maxUnavailable: 0` and `maxSurge: 1` |
| `podDisruptionBudget.enabled` | `true` | Rendered only when `replicaCount > 1`, with `minAvailable: 1` |
| `affinity` | `{}` | Empty and `replicaCount > 1`: a preferred pod anti-affinity on `kubernetes.io/hostname`, weight 100 |
| `graphs.persistence.accessMode` | `ReadWriteOnce` | |

- [ ] **Step 1: Write the failing checks in the `chart` job**

In the style of the checks there (`if … grep -q` for "must not"):

- The default renders `replicas: 1`, `type: Recreate`, no `PodDisruptionBudget`, no `podAntiAffinity`, `path: /readyz` once (the readiness probe) and `path: /healthz` twice (the startup and the liveness probe).
- `--set replicaCount=3` renders `replicas: 3`, `type: RollingUpdate`, `maxUnavailable: 0`, `minAvailable: 1` and `topologyKey: kubernetes.io/hostname`.
- `replicaCount=3` with `strategy.type=Recreate`, with an own `affinity`, and with `podDisruptionBudget.enabled=false`: each replaces or removes the default.
- `replicaCount=2` with graphs on fails to render. With `graphs.persistence.accessMode=ReadWriteMany` it renders `- ReadWriteMany`.

- [ ] **Step 2: Run them**

Run the new lines of the job in a shell, from the repository root.
Expected: FAIL at the first `/readyz` check

- [ ] **Step 3: Implement**

- `readinessProbe`: `/readyz`, `timeoutSeconds: 3` (the ping gets 2 s, and the default of the kubelet is 1), `periodSeconds: 10`. The startup and the liveness probe stay on `/healthz`, so a Postgres outage restarts no pod.
- The message of the graph rule: "replicaCount above 1 with graphs.enabled needs graphs.persistence.accessMode: ReadWriteMany, because every pod reads and writes the code graphs".
- The comments that say one replica in the 3 templates and in `values.yaml` say what holds now. The comment of `replicaCount` names the upgrade rule and the docs page.
- `make readme` writes the README.

- [ ] **Step 4: Run them again, and compare the default with main**

Run: `helm lint charts/pergent-sh -f charts/pergent-sh/ci-values.yaml`, the new lines of the job, and a `diff` of `helm template t … -f ci-values.yaml` between `origin/main` and this branch.
Expected: the checks pass, and the diff has only the readiness probe and comments

- [ ] **Step 5: Commit**

```bash
git add charts .github/workflows/ci.yml
git commit -m "feat(chart): replicaCount, with a rollout, a budget and a spread for several pods"
```

### Task 9: The docs and the rule for later changes

**Files:**
- Create: `docs/concepts/high-availability.md`
- Modify: `docs/README.md`, `docs/setup/install.md` (the Deployment bullet and the route table), `docs/reference/limits.md`, `docs/reference/http-routes.md`, `docs/reference/configuration.md` (`DATABASE_URL`), `docs/setup/review-api.md` (Requests per hour), `docs/concepts/code-graph.md`, `docs/concepts/metrics.md`, `docs/concepts/token-quota.md:102`, `docs/upgrading.md` (`## Unreleased`), `CONTRIBUTING.md:26`, `CLAUDE.md:35`, the design, and the comments that `grep -rn 'one replica\|one engine replica' internal cmd charts` still finds

- [ ] **Step 1: Write `high-availability.md`**, at most 80 lines, with these facts:

- Every pod serves the dashboard, the webhooks, the review API and the Job results. One pod, the leader, runs the engine.
- After a clean stop another pod leads within 2 s, after a crash within about 17 s. Reviews in their Jobs go on.
- How to turn it on: `replicaCount: 2`. First upgrade with 1 replica, then raise it in a second `helm upgrade`. **From 0.37.0 or earlier this is a must**, because those releases have no lease.
- What it needs: a Postgres that is highly available itself, a direct connection or a pooler in session mode, and room for the connections of each pod (its pool, plus 2 for the lease, 1 to listen and 1 while it stores a code graph).
- Code graphs need a ReadWriteMany volume. An existing claim can't change its access mode: turn `graphs.enabled` off, upgrade, then turn it on with `ReadWriteMany`. The graphs are built again with the next reviews.
- What waits: a settings change reaches the other pods in seconds, and in about a minute when a message is lost. A repository whose request was lost is set up within about 5 minutes.
- What a takeover can cost: a readiness scan, a security scan or a graph build that was starting can fail and can be run again. A pod that froze can post a late status or approval (one sentence, with a link to the design).
- How to see the leader: the metric, the log line `this pod leads`, and an alert on `sum(pergent_sh_engine_leader) != 1` for 2 minutes. Prometheus must scrape every pod, as the ServiceMonitor does.

- [ ] **Step 2: Change the other pages**

- `docs/upgrading.md`: "Keep one replica" becomes "Several replicas work" with the two upgrades. New bullets: migrations `0070` to `0072` only add; the readiness probe is `/readyz`; the 3 limits hold for all pods, and password attempts store the client's IP address for up to 10 minutes; only the leader exports the database metrics. Rolling back to 0.38.0 is safe, also from several replicas: its chart renders one replica and `Recreate`. **With a ReadWriteMany graphs volume, turn `graphs.enabled` off in an upgrade first.** The old chart asks for `ReadWriteOnce`, a claim can't change that, and the rollback would fail. Correct "a new instance or its removal" times where they name an hour.
- `metrics.md`: which pod exports what, and that a change of the leader starts new series, so `increase` over that moment can be a little off.
- `CONTRIBUTING.md` and `CLAUDE.md`: "Two releases can run and write at the same time during a rolling update. Every change must be safe then: the migration, and what each release writes and reads."
- The design: a note under "Order of work" with what this plan decided on its own (own table for the last reconcile, no limit of addresses, `settle`, the CI time per pass).

- [ ] **Step 3: Check**

Run the prose check of the maintainer on each changed page, the relative links of the new page, and `grep -rniE 'one replica|do not scale' docs README.md charts/pergent-sh/values.yaml`.
Expected: only sentences that are still true

- [ ] **Step 4: Commit**

```bash
git add docs CONTRIBUTING.md CLAUDE.md internal cmd charts
git commit -m "docs: running several replicas"
```

---

## After this plan

- The failover test on a real cluster comes before the release: 2 replicas, and the leader is killed during a launch, a publish and a scan. No review may be lost or posted twice.
- Left as they are, with several pods: the limit of one model test at a time per person and of public skill fetches count per pod, and a graph that is replaced during its download gives a review without a graph on some network volumes.
