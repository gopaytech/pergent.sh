# 🛟 High availability

pergent.sh can run in several pods. When one pod stops, the others go on. The default is one pod, and 2 are enough for most installs.

**Every pod** serves the dashboard, the webhooks, the review API and the results of the Jobs. **One pod, the leader,** also runs the engine: it starts Jobs, posts reviews, approves and answers commands. More pods do not make reviews faster.

The leader holds a lease in Postgres. After a clean stop it finishes its step and gives the lease back, and another pod leads within about 2 seconds. After a crash, another pod leads within about 17 seconds. Reviews that run in their Jobs go on.

## Turn it on

1. Upgrade to the first release with `replicaCount`, or a later one, with 1 replica and an empty `strategy`. **From 0.37.0 or earlier this is a must:** those releases have no lease, so an old and a new engine would run at the same time. 0.38.0 has the lease, but it is made for one pod too.
2. When that works, set `replicaCount: 2` and run `helm upgrade` again. With code graphs on, [move them](#what-it-needs) first.

The chart then replaces pods one at a time, prefers a different node for each pod, and adds a PodDisruptionBudget that keeps one ready pod during a node drain. From Kubernetes 1.27 on, pods that are not ready do not block a drain. Going back to 1 replica stops the service for a short time, because the strategy is `Recreate` then.

## What it needs

| | |
| --- | --- |
| Postgres | It must be highly available itself. When it is down, no pod is ready and no pod leads. The pods do not restart. |
| A direct connection | Or a pooler in session mode. See [`DATABASE_URL`](../reference/configuration.md#environment-variables). |
| Room for connections | Each pod opens its pool (`pool_max_conns` in `DATABASE_URL`), up to 2 for the lease, 1 to hear the other pods, and 1 more while it stores or deletes a [code graph](code-graph.md). A rollout adds one pod for a short time. |
| A `ReadWriteMany` volume | Only with code graphs. The chart does not render without it. |

An existing volume claim can't change its access mode. To move the code graphs:

1. Set `graphs.enabled: false` and upgrade. Wait until the claim, whose name ends in `-graphs`, is gone.
2. Set `graphs.enabled: true` and `graphs.persistence.accessMode: ReadWriteMany`, with a storage class that supports it, and upgrade.

The next review of each repository asks for a new graph, and runs without one.

## What can take longer

- A change in the dashboard reaches the other pods in seconds. When a message between pods is lost, it takes about a minute.
- The setup of a repository that was just switched on or off usually starts in seconds. When that message is lost, it takes about 5 minutes.

## What a takeover can cost

| What | Effect |
| --- | --- |
| Work that was just starting | A readiness scan, a security scan or a graph build can fail. Run it again. |
| A command that was being answered | It can wait up to 5 minutes. |
| The source of a security scan | When the pod that sends it crashes, or stops while more than 20 seconds of the download are left, that scan fails. Start it again. |
| Requests to a pod that stops | It closes its port at once, so a few requests can fail until every node knows. A review Job sends its result again. The check every 10 minutes finds a lost push, a new change and a draft that was marked ready. It does not find a comment command: write it again. |
| A leader that froze | It can post a late status or approval when it wakes up. This is very rare: see [What can still go wrong](../superpowers/specs/2026-12-12-leader-election-design.md#what-can-still-go-wrong). |

## See which pod leads

- **The log.** A pod that starts to lead logs `this pod leads`. One that waits logs `another pod holds the lease; this pod serves requests and waits to lead`.
- **The metric.** `pergent_sh_engine_leader` is 1 on the leader and 0 on the others. Prometheus must scrape every pod: see [Several pods](metrics.md#several-pods).

Set an alert that fires after 2 minutes (it needs `metrics.enabled: true`):

```
sum(pergent_sh_engine_leader) != 1 or absent(pergent_sh_engine_leader)
```

When no pod leads for minutes, check:

1. The log of every pod, for `couldn't take or renew the lease` and `the work of the lost term has not ended`. The second one asks you to restart that pod.
2. The lease: `SELECT holder, expires_at, now() FROM engine_lease`. A pod can take it only when `expires_at` is in the past.
3. The clock of Postgres. Only that clock counts. When it was set back, the old lease lasts longer by that much.
