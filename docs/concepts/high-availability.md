# 🛟 High availability

pergent.sh can run in several pods. When one pod stops, the others go on. The default is one pod, and 2 are enough for most installs.

**Every pod** serves the dashboard, the webhooks, the review API and the results of the Jobs. **One pod, the leader,** also runs the engine: it starts Jobs, posts reviews, approves and answers commands. More pods do not make reviews faster.

The leader holds a lease in Postgres. After a clean stop it finishes its step and gives the lease back, and another pod leads within about 2 seconds. After a crash, another pod leads within about 17 seconds. Reviews that run in their Jobs go on, but [new reviews can wait longer](#what-can-take-longer).

## Turn it on

1. Upgrade to the first release with `replicaCount`, or a later one, with 1 replica and an empty `strategy`. **From 0.37.0 or earlier this is a must:** those releases have no lease, so an old and a new engine would run at the same time. 0.38.0 and 0.39.0 have the lease, but they are made for one pod too.
2. When that works, set `replicaCount: 2` and run `helm upgrade` again. With code graphs on, [move them](#what-it-needs) first.

The chart then replaces pods one at a time, prefers a different node for each pod, and adds a PodDisruptionBudget that keeps one ready pod during a node drain. From Kubernetes 1.27 on, pods that are not ready do not block a drain. Going back to 1 replica stops the service for a short time, because the strategy is `Recreate` then.

## What it needs

| | |
| --- | --- |
| Postgres | It must be highly available itself. When it is down, no pod is ready and no pod leads. The pods do not restart. |
| A direct connection | Or a pooler in session mode. See [`DATABASE_URL`](../reference/configuration.md#environment-variables). |
| Room for connections | Each pod opens its pool, up to 2 for the lease, 1 to hear the other pods, and 1 for each [code graph](code-graph.md) that it stores or deletes at that moment. Set the size of the pool with `pool_max_conns` in `DATABASE_URL`. The default is 4, or the number of CPUs that the process sees when that is more, and a CPU limit does not lower it. During a rollout, count twice the pods: one that stops can keep its connections for up to 60 seconds, and the new ones do not wait for it. |
| A `ReadWriteMany` volume | Only with code graphs. The chart does not render without it. |

An existing volume claim can't change its access mode. To move the code graphs:

1. Set `graphs.enabled: false` and upgrade. Wait until the claim, whose name ends in `-graphs`, is gone. With Argo CD, only a sync that prunes deletes it.
2. Set `graphs.enabled: true` and `graphs.persistence.accessMode: ReadWriteMany`, with a storage class that supports it, and upgrade.

The next review of each repository asks for a new graph, and runs without one.

## What can take longer

- **New reviews, after the leader changes.** A new leader first checks the setup of every repository on GitLab or GitHub. With many repositories this can take minutes. It skips the check when a pod finished one less than an hour ago, with the same config file and image, and after the pod of the new leader started. So the first leader after an upgrade or a config change does it, and sometimes one after a crash. Until the check ends, no new review starts, and no finished review, approval or answer to a command is posted. The dashboard, the webhooks and the running Jobs go on, and the events and results are stored for the leader.
- A change in the dashboard reaches the other pods in seconds. When a message between pods is lost, it takes about a minute.
- The setup of a repository that was just switched on or off usually starts in seconds. When that message is lost, or the leader is not connected to the GitLab or GitHub instance yet, it takes about 5 minutes.
- **A new webhook secret of a GitLab instance in the config file.** The secret itself is in an environment variable, so a new leader does not see that it changed. In rare cases an old pod finishes a check while the new pods start, and the new leader then skips its own. GitLab gets the new secret with the next check, within an hour, and until then pergent.sh refuses its webhooks.

## What a takeover can cost

| What | Effect |
| --- | --- |
| Work that was just starting | A readiness scan, a security scan or a graph build can fail. Run it again. |
| A command that was being answered | It can wait up to 5 minutes. |
| A review that was looking up docs in the [knowledge base](knowledge-base.md) | It can wait up to about 2 minutes more, and the new leader looks them up again. That uses tokens again, and the tokens of the first lookup are not counted after a crash or a lost lease. |
| The source of a security scan | When the pod that sends it crashes, or stops while more than 25 seconds of the download are left, that scan fails. Start it again. |
| Requests to a pod that stops | It still answers for 5 seconds, so that the nodes can move to the other pods. A request is lost only rarely, for example when a node learns of the stop later. A review Job sends its result again. The check every 10 minutes finds a lost push, a new change and a draft that was marked ready. It does not find a comment command: write it again. |
| A leader that froze | It can post a late status or approval when it wakes up. This is very rare: see [What can still go wrong](../superpowers/specs/2026-12-12-leader-election-design.md#what-can-still-go-wrong). |

## See which pod leads

- **The log.** A pod that starts to lead logs `this pod leads`. One that waits logs `another pod holds the lease; this pod serves requests and waits to lead`.
- **The metric.** `pergent_sh_engine_leader` is 1 on the leader and 0 on the others. Prometheus must scrape every pod: see [Several pods](metrics.md#several-pods).

Set an alert that fires after 2 minutes (it needs `metrics.enabled: true`). Put your own namespace in both parts. Without it, a second install in the same Prometheus makes the sum 2, and the alert fires for ever. The series need the label `namespace`. The chart's ServiceMonitor sets it. With a discovery that you wrote yourself, use the label that your own rules set:

```
sum(pergent_sh_engine_leader{namespace="pergent-sh"}) != 1
  or absent(pergent_sh_engine_leader{namespace="pergent-sh"})
```

When no pod leads for minutes, check:

1. The log of every pod, for `couldn't take or renew the lease` and `the work of the lost term has not ended`. The second one asks you to restart that pod.
2. The lease: `SELECT holder, expires_at, now() FROM engine_lease`. A pod can take it only when `expires_at` is in the past.
3. The clock of Postgres. Only that clock counts. When it was set back, the old lease lasts longer by that much.
