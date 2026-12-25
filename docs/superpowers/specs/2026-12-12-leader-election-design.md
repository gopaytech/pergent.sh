# Leader election and several replicas

## Why

pergent.sh runs as one pod today. The chart sets `replicas: 1` and `strategy: Recreate`, and the docs say not to scale it up. A restart or an upgrade stops the dashboard, the webhooks and the Job callbacks until the new pod is ready. A node failure stops them until Kubernetes moves the pod.

The owner wants pergent.sh to run with several replicas, so one pod can fail or restart while the others keep serving. Webhooks matter most: a delivery that fails during a restart can be lost, and then that push gets no review.

This design is written against v0.36.0, which added Substrate as a second place to run reviews.

Today a second pod breaks pergent.sh in these ways:

| Problem | Where |
| --- | --- |
| Startup recovery puts back every run that is `running` with no Job name, including runs another pod is dispatching now | `engine.go:344`, `store/runs.go:780` |
| `jobs.max_running` is counted, then claimed, in 2 statements, so 2 dispatchers can pass it | `dispatch.go` `DispatchOnce` |
| Publish and cleanup read their runs with a plain SELECT. They are safe only because one goroutine runs them | `runs.go:1411`, `runs.go:1556`, the doc of `Engine.Run` |
| When a Job of that name exists already, a review dispatch deletes it and retries, so one pod can delete the other pod's Job | `actors.go` `afterFailedLaunch` |
| The Substrate runner knows which actors are being launched, started or deleted only inside its own process. A delete on one pod does not see a launch on another | `substrate/start.go` `busy` |
| The Substrate runner starts actors in goroutines that go on after the caller's context ends | `substrate/start.go` `begin` |
| Instances, models, team models, trust mode, quotas and platform connections are kept in memory. A dashboard change reaches only the pod that served it | `instances/instances.go:121`, `cmd/pergent-sh/connect.go:31` |
| Wake, CI events, ReconcileSoon, readiness rechecks and graph requests go to in-memory channels of the pod that got the request | `engine.go`, `ci.go:501`, `readiness.go:916`, `graphs.go` |
| The login limit, the review API limit and the security source gate count per pod | `dashboard/limit.go`, `reviewapi/limiter.go`, `engine/security.go:1173` |
| The graphs volume is ReadWriteOnce, and graph callbacks and downloads reach any pod through the Service | `graphs-pvc.yaml`, `graphs.go:348,511` |

## Goals

- Several replicas serve the dashboard, the webhooks, the review API and the Job callbacks.
- Only one pod, the leader, runs the engine and the other background work that starts Jobs or writes to GitLab and GitHub.
- A pod that is no longer the leader cannot change engine state in Postgres, even if it still thinks it is the leader, and sends nothing new to GitLab, GitHub, Kubernetes or Substrate.
- When the leader dies, another pod takes over in about 20 seconds, with no lost review run and no second review of a run. A readiness scan, security scan or graph build that was starting at that moment may fail, as it can after a restart today (see The start of a term).
- A dashboard change made on any pod reaches every pod within a few seconds.
- Upgrades with several replicas roll with no downtime.
- An install with one replica keeps working with no config change.

## Non-goals

- More engine capacity. The engine does light work: the model server and the review Jobs are the slow part. One active engine is enough.
- High availability of PostgreSQL. It is external, and the operator runs it.
- Several clusters, or several pergent.sh installs sharing one database.
- Sticky sessions. Sign-in sessions are in Postgres already, and OIDC and login state travel in cookies.

## Anti-goals

- Never two review Jobs running for one run, and never two accepted results.
- Never a false pass, and never a leaked token. The one risk that stays is written down under "What can still go wrong".
- A pod that lost the lease must not start new work, anywhere.
- No Kubernetes RBAC for leases, and no new permission at all.
- No new config key that a rollback would refuse (`KnownFields`).

## Approaches

| | What | Trade-off |
| --- | --- | --- |
| **1. Postgres lease with a generation number, fenced writes (chosen)** | One lease row. The leader renews it. Each takeover adds 1 to the generation. Engine writes check the generation in the same statement. | Postgres is already the one source of truth and one clock. A stale leader's DB writes change 0 rows. Side effects outside Postgres still need care (see Fencing). |
| 2. Kubernetes Lease (client-go) | The standard Lease object, like kube-scheduler | client-go says it does not guarantee one leader (no fencing). It needs a new Role for `coordination.k8s.io`. Pod clocks decide expiry. The engine state is in Postgres, so the lock would sit in a different system from what it protects. |
| 3. Postgres session advisory lock | `pg_try_advisory_lock` on one held connection | Simple, but there is no generation to fence with. The pool's other connections can still write after the lock connection dies. A frozen process with a live TCP connection blocks failover until TCP times out. |
| 4. Kubernetes Lease picks the leader, Postgres fences | client-go `leaderelection`, plus the same generation number in Postgres | As safe as 1, because the fence is the same. Less custom code, and `kubectl get lease` shows the leader. It needs one more RBAC rule, and leadership then depends on two systems. |
| 5. Active-active engine | Every task claimed in Postgres, every pod runs every loop | Rewrites most of the engine for capacity nobody needs. |

The owner picked 1: one system, and no new permission.

## The lease

A new table with one row:

```sql
CREATE TABLE engine_lease (
    id          int PRIMARY KEY CHECK (id = 1),
    holder      text NOT NULL DEFAULT '',
    generation  bigint NOT NULL DEFAULT 0,
    acquired_at timestamptz,
    expires_at  timestamptz NOT NULL DEFAULT '-infinity'
);
INSERT INTO engine_lease (id) VALUES (1);
```

| Step | SQL (shape) | When |
| --- | --- | --- |
| Acquire | In one transaction: `SELECT 1 FROM engine_lease WHERE id=1 AND expires_at <= now() FOR UPDATE`, then `UPDATE ... SET holder=$1, generation=generation+1, acquired_at=now(), expires_at=now()+$ttl RETURNING generation` | Every 2 s on a pod that is not the leader |
| Renew | `UPDATE engine_lease SET expires_at=GREATEST(expires_at, now()+$ttl) WHERE id=1 AND holder=$1 AND generation=$2 AND expires_at > now()` | Every 5 s on the leader |
| Release | `UPDATE engine_lease SET expires_at=now() WHERE id=1 AND holder=$1 AND generation=$2` | On a clean shutdown, after every leader loop returned |

- Only the Postgres clock decides when the lease expires.
- The lease lasts 15 s. The leader stops when 10 s have passed since it **sent** its last successful acquire or renew. It counts from the send, because the answer can come late. It checks the monotonic clock and the wall clock, because a suspended machine can stop the first one.
- The acquire first sets the same idle and lock timeouts as a fenced transaction (section "Fencing"), so a pod that freezes while it holds the row lock blocks nobody for long.
- Each lease statement gets 3 s. A renew that fails is tried again until the 10 s are over.
- A renew that changes 0 rows means the lease is lost, at once. The pod may acquire a new generation later, like any other pod.
- A renew never shortens the lease. One that stalled in Postgres can write after a newer one, and its `now()` is the start of its own transaction. So when the Postgres clock steps back, the lease keeps its later expiry, and after a crash the next leader waits longer, by the size of the step.
- `holder` is the pod name plus a random id made at process start.
- The lease statements have a small database pool of their own in each pod. A busy engine can use every connection of the normal pool, and a renew must not wait for it. Normally one connection is open. There is room for a second one, so one dead connection does not cost the lease.
- The timings are constants. A config key would break rollback, and nobody has asked to tune them.
- After a crash, another pod leads within about 17 s. After a clean shutdown, within 2 s.

## Fencing

A period of leadership is a **term**. The leader starts its loops with a context that carries the term. Everything the loops do gets that context, also through `context.WithoutCancel`, which keeps values. Two checks read the term from it. Neither needs a change at the places that call the store or a platform.

A request from a webhook, a callback or the dashboard has no term in its context, so it works on any pod, as today.

**1. Postgres.** The store's connection pool gets a thin wrapper. When the context carries a term, every statement and every transaction first runs, in the same transaction:

```sql
SELECT set_config('idle_in_transaction_session_timeout', '10s', true), set_config('lock_timeout', '10s', true)
FROM engine_lease WHERE id = 1 AND holder = $1 AND generation = $2 AND expires_at > now() FOR KEY SHARE
```

- The holder is checked too. When Postgres fails over to a standby that misses the last commits, the generation can go back, and two pods could get the same number.

- No row means the lease is lost. The call returns `ErrNotLeader`, nothing is written, and the term ends.
- `FOR KEY SHARE` blocks a takeover (`FOR UPDATE`) until the write commits. It does not block a renew, which changes no key column. `FOR SHARE` would block the renew too, and a busy leader could then lose its lease.
- The idle timeout is for a leader that freezes or loses its network in the middle of a transaction. Postgres ends that transaction about 10 s after its last statement, so it delays a takeover by a few seconds at most.
- A read-only transaction is not checked. It cannot write.
- This covers all of the about 180 store methods the engine calls, and every one added later.

**2. Everything outside Postgres.** The HTTP transports of the GitLab, GitHub, Kubernetes and API callback clients, and the gRPC connection to Substrate, check the term right before each request. A term that ended gives `ErrNotLeader`, and nothing is sent. A request that is under way is cancelled when the term ends.

This also covers cleanup that runs after its caller was cancelled. A pod that lost the lease deletes nothing.

Three calls may go on after the term ended, all for a deploy token. The create of a token is checked before it starts and then always finishes, also in a shutdown. If it were cut off, pergent.sh would not learn the ID of a token that GitLab just made. The store then refuses the token, and the revoke of that token is allowed too. Without both, a live token would stay on GitLab until it expires. The third is the revoke of the old token, right after the store replaced it. The store has forgotten that token, so no other pod would revoke it.

## What can still go wrong

A process can freeze between the check and the moment the request leaves, for longer than the rest of the lease. The request then goes out late. No lock can stop this, because GitLab, GitHub and Kubernetes do not know about the lease.

| Late request | Effect |
| --- | --- |
| Create a Job or an actor | The new leader removes what it finds under that name before it starts its own. If nobody starts that run again, the watch or the Job's deadline ends it. Its result is refused. A Job that is still suspended has no deadline that runs. So the next term deletes it by its name before it puts the run back in the queue, and the cleanup does the same for a superseded run |
| Delete a Job | The cleanup of a failed launch names the UID of the Job it created, so it cannot hit another one. Another late delete could remove the new leader's Job. That review then fails and can be run again. It never passes |
| Comment | An old text could replace a newer one, or a second comment could appear |
| Status or approval | Could approve a commit that a re-run blocked after the takeover. The process must freeze at that exact point, for as long as that whole re-run takes |

One more case delays a takeover and breaks nothing else. A leader can freeze or lose its network while Postgres is still sending it a large result. Postgres does not count that as idle, so the row lock stays until the connection is given up. No pod leads until then. This is rare and accepted.

The last row of the table is the only way to a false pass. It exists today with one replica, when a node freezes and Kubernetes replaces the pod. This design makes it much smaller and does not remove it.

## Jobs and actors

The code that handles a leftover Job or actor stays as it is: the leader deletes what it finds under the name and tries again. That is right, because only the current leader can pass the two checks.

Three things change:

- The cleanup inside a failed launch (`Launch`, `launchWithSecret`) deletes the Job with the UID it got from the create. The unsuspend patch carries that UID too.
- The Substrate cleanup after a failed start does the same for the Secrets and the ConfigMap it created. An object it did not create in this launch stays.
- When a term ends, the Substrate runner stops its background starts and waits for them. An actor whose start was lost is handled by `Inspect`, as after a restart today.

## Cancelling a scan on Substrate

The Substrate runner knows which actors it is starting only in its own process. Cancelling a scan from the dashboard could delete an actor the leader is just starting. So for a scan on Substrate, the handler only records the cancel and wakes the leader. The security loop stops cancelled scans on each wake. Today it does so in its sweep every minute.

A launch in the same loop can delay the cancel by up to 1 minute.

Scans on Kubernetes, removing an API client and switching off the code graph delete directly from any pod, as today. They act only on a Job that was recorded after its launch, or on a Kubernetes Job, where no such clash exists.

## The start of a term

Before its first pass, a new leader:

1. clears what the engine kept in memory from an earlier term in the same process
2. puts back every run and every review member that is `running` with no Job name, after it deleted the Job that their launch may have left. When Kubernetes refuses that delete, the row stays as it is and holds its slot, until the 5-minute safety net of `WatchOnce` tries the delete once more and puts it back either way

Step 2 needs no time limit and no generation column. The new term has claimed nothing yet, and the old leader can no longer write. So every such row is left over. Today's `RecoverUnlaunched(now)` compares times, which is wrong when two pods' clocks differ.

- The 5-minute safety net in `WatchOnce` stays as it is.
- `RecoverLegacyPanels` and then the usage backfills run at the start of a term, in that order, as today.
- A term reconciles every repository before its first pass, as a start does today. That can take minutes, and the reviews wait for it. It skips this only when a full reconcile finished less than an hour ago, on any pod with the same config file and image, and after this process started. So a lost lease rarely holds up the reviews. A term that skips it also skips the pruning of the review logs and the fate sweep. It does the approval sweep right after its first pass: when terms end every few minutes, the 5-minute timer of the sweep never comes, and an approval of an old commit could stay. The next full reconcile comes when that hour is over. The time of the last one is in Postgres, in the table `last_reconcile`.
- A comment command the old leader had claimed is taken again after 5 minutes (`commandLease`), as after a restart today.
- A readiness scan, security scan or graph build that was recorded but not launched fails after its launch deadline, as after a restart today. The owner can run it again.

## What runs where

| Work | Runs on |
| --- | --- |
| `eng.Run`, `eng.RunCallbacks`, `eng.RunScans`, `eng.RunSecurityScans`, `eng.RunGraphs` | Leader |
| `RecoverLegacyPanels`, then the usage backfills | Leader, at the start of a term |
| Audit, command, delivery and session prunes, the skill-fetch sweep | Every pod. Deleting the same old rows twice is harmless |
| Startup work before listening (migrations, dismissal backfill, skill check, dashboard bootstrap, ending stale sessions, connecting instances) | Every pod, as today |
| HTTP: dashboard, webhooks, review API, callbacks, actor routes, `/metrics` | Every pod |

One elector goroutine holds the lease. When it acquires, it starts the leader loops. When the term ends, it cancels them and waits for them before it tries to acquire again.

## Signals between pods

The wake-ups must reach the leader, and a config change must reach every pod. Both use Postgres `LISTEN/NOTIFY` on one channel, `pergent_sh`.

| Kind | Sent by | Who acts |
| --- | --- | --- |
| `wake` (engine, scans, security, graphs) | Webhook, callback, review API, dashboard | The leader wakes that loop |
| `ci` (no data) | Webhooks, after they stored the event | The leader reads the stored CI events |
| `reconcile_soon` (repo key) | Dashboard | The leader feeds `soonKeys` |
| `recheck_readiness` (repo, or all) | Dashboard | The leader's recheck goroutine |
| `want_graph` (repo) | Dashboard | The leader's `RunGraphs` |
| `config` | Every write that changes instances, models, teams, skills or rule sets, and the engine when it finishes removing an instance | Every pod reloads |

- A CI event is stored in a table `ci_events` (one row per instance, project and MR or SHA), and the message only wakes the leader. The leader deletes the row after the check, unless the event came again in the meantime. A lost CI event can do harm: no sweep looks again at a published review whose jobs all passed, so an approval can stay after a job was run again and failed. Today the events are in memory, and a restart loses them.
- Every pod sends and every pod listens, the leader too. A pod that does not lead drops the first five kinds, so its queues never fill.
- Where the change is written in a transaction, `pg_notify` runs inside it, so the message goes out only on commit.
- On `config`, every pod reloads the registry (`Load` and `LoadLLM`), empties `inputsCache`, and compares the instances with the ones it has connected:
  - a new one is connected, and a removed one is disconnected
  - one whose secrets changed is connected again. The version is the newest `updated_at` in `instance_secrets`
  - one that failed to connect is tried again
- `Load` gets the same lock `LoadLLM` has, so a slow reload never replaces a newer one.
- A message is lost while a listener reconnects. So each pod also does the whole reload every 60 s and right after a reconnect, and the leader wakes all its loops after a reconnect.
- `LISTEN` needs a direct connection or a pooler in session mode. The docs say so. With a pooler in transaction mode, the 60 s reload and the timers still work.

## In-memory limits

Each limit moves to Postgres, so N pods do not give N times the allowance.

| Limit | New |
| --- | --- |
| Password attempts per IP (20 in 5 minutes) | Table `login_attempts (client, at)`. `client` is the IP address, or a hash of what the header held when that is not an address. Count and insert run under an advisory transaction lock per IP, so parallel attempts cannot all pass. A refused attempt is not counted, as today |
| Review API requests per hour per key | Table `api_rate_limits (key_id, full_at)`: the time the key's allowance is full again. One upsert decides, and a refusal still says how long to wait |
| Security source downloads per scan (1 at a time, 3 in all) | On `security_scans`: `source_tries`, `source_holder`, `source_until`. `source_until` is 1 minute ahead and is moved on while the download runs. Only its holder clears it. A pod that dies blocks the next try for at most 1 minute |

## Graphs

- With more than one replica and graphs on, the graphs volume must be ReadWriteMany. The chart gets `graphs.persistence.accessMode` (default `ReadWriteOnce`). It fails to render when `replicaCount > 1`, `graphs.enabled` is true and the access mode is not `ReadWriteMany`.
- `graphMu` becomes a Postgres advisory lock per graph key, held across the file write and rename, and across the remove.
- `POST /graphs/{id}/result` and `GET /runs/{id}/graph` then work on any pod.

## Shutdown

- On SIGTERM, the leader cancels its loops at once, at the same time as the HTTP drain. Today they run up to 20 s more.
- The lease is renewed until every leader loop and every actor start has returned. Only then is it released. So the work that settles a half-done step still passes the checks.
- HTTP keeps the 20 s drain. A result that arrives then is stored, and the next leader publishes it.
- With several replicas, a pod that stops serves on for 5 s before the drain (`PERGENT_SH_SHUTDOWN_DELAY`, 15 s at most), because the nodes still send requests to it. The lease does not wait for that.
- The chart sets `terminationGracePeriodSeconds: 60`. The longest step is the 30 s cleanup of a failed launch, followed by a 10 s settle. Next to that, the server takes at most 15 s for the delay, 20 s for the drain and 20 s for the metrics server.

## Health and metrics

- `/healthz` stays the liveness check and stays static.
- New `/readyz`: pings Postgres with a 2 s timeout. The readiness probe moves to it, so a pod that lost Postgres leaves the Service. Leadership is not part of readiness, because followers must serve HTTP.
- `/metrics`: the gauges read from Postgres (queue size, running Jobs and similar) are exported only by the leader, so a `sum` does not double. Every pod exports a new gauge `pergent_sh_engine_leader` (0 or 1) and its process metrics.

## Chart

| Value | Default | Effect |
| --- | --- | --- |
| `replicaCount` | `1` | |
| `strategy` | empty | Empty means `Recreate` when `replicaCount` is 1, and `RollingUpdate` with `maxUnavailable: 0, maxSurge: 1` when it is more |
| `podDisruptionBudget.enabled` | `true` | Rendered only when `replicaCount > 1`, with `minAvailable: 1` |
| `affinity` | empty | When empty and `replicaCount > 1`, a preferred pod anti-affinity on `kubernetes.io/hostname` |
| `graphs.persistence.accessMode` | `ReadWriteOnce` | See Graphs |

The comments that say "one replica" in `deployment.yaml`, `graphs-pvc.yaml` and `values.yaml` change.

## Upgrade and rollback

- **The upgrade from a release with no lease must keep one replica.** The pod from the release before has no lease, so a rolling update with several replicas would run its engine next to the new leader. Upgrade with `replicaCount: 1` (Recreate), then raise `replicaCount` in a second `helm upgrade`. `docs/upgrading.md` says this in bold.
- **A new rule for later changes.** From this release on, two releases can run at the same time during a rolling update. Every later change must be safe when the old and the new release run and write at the same time. Safe reads of a migrated database are no longer enough. CONTRIBUTING.md and the project CLAUDE.md say so. The JWT providers design relied on Recreate ("two releases never save at the same time"). That reason no longer holds for releases after this one.
- **Rollback.** `helm rollback` to an earlier chart renders `replicas: 1` and `Recreate`. Every new pod stops before the old one starts, so the old engine never runs next to a leader. The old release ignores the new table and columns.
- There are no new config keys, so a rollback never refuses the config.

## Migrations

`internal/store/migrations/0064_engine_lease.sql` and the files after it (the latest on `main` is `0063_substrate.sql`). Each starts with the usual `--` comment on rollback safety:

- the `engine_lease` table and its row
- `ci_events`
- `login_attempts` and `api_rate_limits`
- `source_tries`, `source_holder` and `source_until` on `security_scans`

They only add. Every new column is nullable or has a default.

## Docs

- `docs/setup/install.md:84` and `docs/reference/limits.md:14`: replace "one replica" with how to run several replicas.
- `docs/reference/limits.md:17` and `docs/setup/review-api.md:458`: the review API limit is now stored in Postgres.
- `docs/concepts/code-graph.md:20`: the RWX rule.
- A new page `docs/concepts/high-availability.md`: leader, followers, failover time, what a follower serves, the upgrade rule and the metrics.
- `docs/upgrading.md`: the release section.
- The code comments that say one replica: `main.go:372`, `reviewapi/limiter.go:12`, `dashboard/limit.go:23`, `engine/security.go:1173`, `engine.go:173`, `engine.go:336`, `watch.go:21`, `store/commands.go:203` and `store/runs.go:567`.
- `docs/concepts/token-quota.md:102` and `docs/upgrading.md:433` talk about rolling upgrades that do not happen today. Check them against the new behavior.

## Tests

Lease and store (real Postgres in CI):

- Acquire on an expired lease adds 1 to the generation. Acquire on a live lease changes nothing.
- Renew after expiry changes 0 rows, even when nobody else acquired.
- A term with the right generation and another holder writes nothing.
- With an old term in the context, `Exec`, `Query`, `QueryRow` and `Begin` each return `ErrNotLeader` and write nothing. With no term, they work as today.
- A renew does not wait for an open fenced transaction. A takeover does.
- An open fenced transaction that goes idle is ended by Postgres, and the takeover goes on.
- The login, review API and source limits hold across 2 store handles.

Engine:

- Two engines on one database with one fake GitLab and one fake cluster. The first loses its lease in the middle of a pass. After that it sends no request and writes no row, and the run ends with one Job and one comment.
- The same for a run on Substrate.
- The start of a term puts back a claimed run whose `claimed_at` is in the future.
- The cleanup of a failed launch leaves a Job of the same name with another UID alone.
- No file in `internal/engine`, `internal/substrate` or `internal/kube` uses `context.Background()`, except a short list in the test. It would drop the term.

Signals:

- A webhook on a follower wakes the leader. A changed webhook secret on one pod is used by the other one, also with NOTIFY off, through the 60 s reload.

Chart:

- With `replicaCount: 1` the output is the same as today, except for the probe path and the grace period.
- `replicaCount: 3` renders the PDB, RollingUpdate and the anti-affinity.
- Graphs on with RWO and `replicaCount > 1` fails to render.

Full runs happen in CI only.

## Order of work

1. **Safe engine:** the lease, the two checks, the elector, the start of a term and the shutdown. The chart still renders one replica.
2. **Pods that agree:** signals and config sync, and cancelling a scan on Substrate.
3. **Ready to scale:** the time of the last full reconcile in Postgres (with several pods, another one may have led in between), the limits in Postgres, the graph lock, `/readyz`, the metrics, the chart values and the docs. `replicaCount > 1` is possible only after this step.

Each step has its own plan. They ship in two releases:

- **First release:** step 1, at one replica. The missed-push sweep and longer retries for a Job that sends its result ship with it. Each of those two has its own design. The retries are in the pergent CLI, so they also need a pergent release and a new default Job image.
- **Second release:** steps 2 and 3. Before it ships, run 2 replicas on a test cluster, kill the leader at bad moments (a launch, a publish, a running scan), and check that no review is lost or posted twice.

What the plan of step 3 decided on its own:

- The time of the last full reconcile has its own table. A migration of `engine_lease` could block the renews of the leader.
- `settle`: every 5 minutes, when its listener is back, and after the first pass of a term that skips the full reconcile, the leader compares the settings with the stored projects, and reconciles the repositories whose request was lost.
- Password attempts have no limit of addresses any more. Each pod counts 2 at a time, so a flood can't take the database pool.
- The CI reads before the approvals of one instance share 30 seconds in a publish pass. A review that finds no time for its read loses no try.
- A sweep of the leader drops the graphs whose switch is off, each minute. So a delete that failed is tried again.
- The requests to `/readyz` share one check, because anyone can send them.
- From Kubernetes 1.27 on, the budget has `unhealthyPodEvictionPolicy: AlwaysAllow`. In an outage of Postgres no pod is ready, and the budget would block every node drain.

The missed-push sweep is a separate change with its own design. It queues a review for an open change whose push no webhook reported. It runs on the leader like the other sweeps.

## Left to the builder

- The NOTIFY payload format (JSON, under the 8000-byte limit), and how the listener's connection sits next to the pgx pool.
- Which metrics are read from Postgres, and which are per process.
- How the graph lock holds a Postgres lock across a file write: a transaction-level lock on a held connection, or a session-level lock.

## Decisions the owner confirmed

- pergent.sh gets HA support, next to the missed-push sweep.
- Several replicas serve HTTP and one leader runs the engine.
- The lease is in Postgres only, with a generation number and fenced writes.
- HA for Postgres is not part of this work. The docs say that real HA needs an HA Postgres.
- Two releases: the safe engine first, then more replicas.
- The chart keeps 1 replica as its default. The docs recommend 2 for HA.
- A failover test on a real cluster is required before the second release.
- A metric and a log line show which pod leads. There is no dashboard page for it.
- A dashboard change may take up to 60 s to reach every pod when a message is lost.

## Calls made in this design (for the owner to check)

- One late status or approval after a long freeze stays possible (see "What can still go wrong").
- Config sync across pods (NOTIFY plus a 60 s reload) is part of this design. Without it, several replicas lose dashboard changes.
- The 3 in-memory limits move to Postgres instead of being divided per pod.
- Graphs with several replicas need a ReadWriteMany volume. Storing graphs in Postgres or object storage was not chosen.
- Postgres-derived metrics come only from the leader.
- Lease timings are constants, not config keys.
- The chart picks `Recreate` for 1 replica and `RollingUpdate` for more.
- The upgrade from a release with no lease must stay at one replica, enforced by docs only.
- After a failover, a readiness scan, security scan or graph build that was starting may fail, the same as after a restart today.
