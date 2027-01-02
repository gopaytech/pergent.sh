# ⬆️ Upgrading

## Upgrading to 0.41.0

- **The Overview has 4 number cards for security scans:** scans, open findings, fixed findings and failed scans. They show up after the first scan, and older scans count too. `GET /api/overview` has the new field `scanStats`. There is nothing to set.
- **There is no migration, no new config key and no new Helm value.** The default Job images are the same as in 0.40.0. Rolling back to 0.40.0 is safe.
- **With several replicas, the Overview can be blank during the upgrade,** when the new page gets its data from an old pod. Reload the page after the rollout. A page that was open during a rollback needs a reload too.
- **From 0.39.0 or earlier,** read the section of 0.40.0 too. Its first 2 points tell you how to upgrade.

## Upgrading to 0.40.0

- **You can run several replicas.** The default stays one. An install that keeps it has nothing to set, but read the next point. To run more, do 2 upgrades:
  1. Upgrade to this release with `replicaCount: 1` and an empty `strategy`, which are the defaults. **From 0.37.0 or earlier this is a must:** those releases have no lease, so the old and the new engine would run at the same time. Read the sections of the releases in between too.
  2. When it works, set `replicaCount: 2` and upgrade again. With code graphs on, move them to a `ReadWriteMany` volume first. [High availability](concepts/high-availability.md) has the steps, and what several replicas need.
- **Do not upgrade with `--reuse-values` alone.** It also keeps the old `image.tag`, so the old release goes on in the new chart. That image has no `/readyz`. With the dashboard on, the pod gets ready all the same, and nothing shows that the old release still runs. With the dashboard off, the pod never gets ready. Pass your values file with `-f` instead, or add `--set image.tag=` with the tag of this release. An `image.tag` in your own values must move too.
- **The readiness probe asks `/readyz`,** which looks at the database. While Postgres is down, the pod gets no requests, so the dashboard and the webhooks do not answer at all. It is not restarted, and it is ready again when Postgres is back. A probe or a monitor of your own can stay on `/healthz`.
- **3 limits hold for all pods together, and a restart does not reset them:** password attempts, the requests per hour of a review API key, and the source downloads of a security scan (one at a time, 3 in all). They are in Postgres now. For password attempts pergent.sh stores the client's IP address, for up to 10 minutes. See [Password sign-in limits](concepts/dashboard.md#password-sign-in-limits).
- **Only the leader exports the metrics from the database.** With one replica, that is your pod. The new gauge `pergent_sh_engine_leader` shows which pod leads. With more replicas, Prometheus must scrape every pod. See [Several pods](concepts/metrics.md#several-pods).
- **Import the example Grafana dashboard again before you run several replicas.** Its queries now join the pods. The old ones can count a review twice when a pod leads a second time. See [Grafana dashboard](concepts/metrics.md#grafana-dashboard).
- **A code graph whose file is gone is built again,** after the next review of its repository. A graph that could not be deleted when its switch went off is deleted later.
- **A review whose CI read before the approval gets no time waits, and loses no try.** The reads of one instance share 30 seconds in a pass, so a slow GitLab or GitHub holds up the other reviews less. See [The gate](concepts/ci-jobs.md#the-gate).
- **On GitHub, a pod that stops right after an approval no longer leads to a second one for the same commit.** pergent.sh reads the bot's reviews before it approves, which is one more GitHub request per approval.
- **Storing or deleting a code graph opens one more database connection** for that moment. It comes on top of `pool_max_conns` in `DATABASE_URL`.
- **A running security scan can show its findings early.** They are on the scan's page, in the card **Early results**. The model decides if and when it sends them. A scan that ends without a result now keeps the last ones, and is partial. There is nothing to set. See [The Security tab](concepts/security-scan.md#the-security-tab).
- **Early results need pergent `v0.19.0` or newer in `jobs.security_image`.** The new default works. With an older image, scans work as before.
- **The default Job images are pergent v0.19.0, with a digest** (was v0.18.0). See the [pergent v0.19.0 release](https://github.com/gopaytech/pergent/releases/tag/v0.19.0).
- **Fewer scans count as `failed` in `pergent_security_scans_total`.** A scan that ends without a result counts as `partial` when it sent early results. An alert on `failed` does not see it.
- **The tokens of such a scan now count** in Usage, quotas and limits, up to its last update. Before, they counted as none.
- **Many security scans at the same time can need more memory in the pergent.sh pod.** Each update of a scan is up to 12 MiB of JSON. Look at the memory of the pod when you let many scans run at the same time.
- **A Continue scan now also gets the findings of the scans that its base scan continued from,** back to the last complete full scan. Before, it could miss a finding that only one of those scans had. See [Fresh and Continue](concepts/security-scan.md#fresh-and-continue).
- **An upgrade with 1 replica and an empty `strategy` never runs an old and a new pod together.** With several replicas or a `strategy` of your own it can. A pod of 0.39.0 refuses an early result, and that scan then sends no more of them. Its final result still arrives.
- **Five migrations, `0071`, `0072`, `0074`, `0075` and `0076`, only add.** `0071` adds the tables `login_attempts` and `api_rate_limits`, `0072` 3 columns on `security_scans`, `0074` the table `last_reconcile`, `0075` the table `security_scan_updates`, and `0076` one column on `repo_defaults`.
- **Rolling back to 0.39.0 is safe, also from several replicas.** Its chart renders one replica and `Recreate`, so all new pods stop before the old one starts, and the service stops for a short time. The old release does not read the new tables and columns. The IP addresses that are stored at that moment stay in `login_attempts` until you upgrade again: empty the table if you do not want that. A scan that runs during the rollback shows no early results, and its final result still arrives. Its last update can stay in `security_scan_updates`. It holds texts of findings, and you can empty that table after the rollback.
- **With code graphs on a volume that is not `ReadWriteOnce`, set `graphs.enabled: false` in an upgrade before you roll back,** and wait until the claim, whose name ends in `-graphs`, is gone (with Argo CD, only a sync that prunes deletes it). The old chart asks for `ReadWriteOnce`, a claim can't change that, and the rollback would fail. 0.39.0 builds a graph again only after the default branch has a new commit.
- **With several replicas, a pod that stops still answers for 5 seconds,** so that few requests are lost in a rollout. The chart sets the new variable `PERGENT_SH_SHUTDOWN_DELAY` for it. With one replica nothing changes. See [Environment variables](reference/configuration.md#environment-variables).
- **You can set how many security scans run at the same time in the dashboard:** **Global settings**, card **Security scan**, row **Scans at the same time**. Until you set it, `security.max_running` counts as before, so an upgrade changes nothing. After that, a change of `security.max_running` in the config file has no effect until you press **Use config file value**. After a rollback to 0.39.0, the config file counts again. See [Scans at the same time](concepts/security-scan.md#scans-at-the-same-time).
- **There is no new config key.** The new Helm values are `replicaCount`, `strategy`, `podDisruptionBudget.enabled` and `graphs.persistence.accessMode`. An empty `affinity` spreads several pods over the nodes. See the [chart reference](../charts/pergent-sh/README.md).

## Upgrading to 0.39.0

- **Knowledge base: connect and save each source again.** A model now finds the docs of a review, and it needs the inputs of each tool, which 0.38.0 did not save. Open each global source and each team source, press **Edit**, **Connect and list tools** and **Save**. Until then reviews still work, and read no doc from it. The review's page says nothing about this. The message `Connect and save again to use this source` is on the source's card and in the settings of each repository that uses it. See [Knowledge base](concepts/knowledge-base.md).
- **A ticket key or the name of a doc is enough now.** Before, a review read only full links that fit a link pattern. Link patterns and the mapping of inputs are gone. The model can use search tools too. Write in the description of each source what is in it and how its keys look, because the model reads it.
- **The knowledge base uses tokens before a review now.** Each lookup asks the model of the review, also when the description names no doc. The tokens count toward every quota and limit, and show as `knowledge-lookup` in [Usage](concepts/usage.md#knowledge-base-lookups), the CSV, the metrics and on the review's page. A push that changes nothing the model reads uses none. To use none in a repository, switch its sources off there.
- **Check what the account of each source can read.** A lookup can find any doc that the account can read, and everyone who can open a review sees the arguments of its calls. See [Risks](concepts/knowledge-base.md#risks).
- **The pergent.sh Pod needs a network path to the model provider,** without an HTTP proxy. Without it, reviews run without docs, and their page says so.
- **A review with a source can start up to about 2 minutes later** (it was 1 minute).
- **Test with a link is now Test.** You type what an MR description would say. It asks the model, uses tokens and can take 2 minutes. An ingress or a proxy with a read time of less than 130 seconds cuts it off. The routes have the same paths, and a new body and answer: see [HTTP routes](reference/http-routes.md).
- **One migration, `0070`, only adds:** the tables `knowledge_lookups` and `lookup_usage`, 2 columns on `run_knowledge`, and one more result that a row may have. For this migration, going back to 0.38.0 is safe. It reads no doc from a source that was saved after the upgrade, because that source has no link pattern, and it does not count the tokens of lookups. If 0.38.0 saves a source, the inputs of its tools are lost: connect and save it again after the next upgrade.
- **An MCP server with more than 1,000 tools is refused now.** Before, pergent.sh showed the first 1,000 and did not say that some were missing.
- **Load the dashboard again after the upgrade.** A page that was open before can fail until you do.
- **Keep one replica.** This release prepares pergent.sh for several pods, and it is not ready for them yet. Each pod counts the limits for itself (password attempts and requests to the review API), and code graphs are written for one pod. The chart still runs one replica, with the `Recreate` strategy.
- **CI events survive a restart.** A webhook now stores the event of a [CI job](concepts/ci-jobs.md) in Postgres, so a restart does not lose it any more. The engine deletes it after a check that worked. When 6 checks fail, over about 10 minutes, the engine gives the event up and logs `CI event given up`. An approval that was made before can then stay after a job was run again and failed. While an instance is not connected, its events wait and no check is counted. An event that comes after a review is done, just before it is published, counts now too.
- **A blocking CI job that fails while the review runs holds back the approval.** Before, pergent.sh ignored the event, and the review could be approved with the old result. See [The gate](concepts/ci-jobs.md#the-gate).
- **pergent.sh reads CI once more just before it approves,** when the repository has a blocking CI job. This is a few more requests to GitLab or GitHub each time. While the read fails, the comment, the status and the approval wait, and the publish is tried again. After 10 tries, about 40 minutes, the review is posted with its CI jobs `unreadable` and is not approved. See [The gate](concepts/ci-jobs.md#the-gate).
- **A multi review keeps its CI results when its judge is tried again.** Before, the next try of the judge had no CI results, so a blocking job that had failed did not hold back the approval.
- **An instance that can't connect is tried again about every minute.** This is for the instances added in the dashboard. You do not have to save it again when the platform is back, and its **Needs attention** item goes by itself. The log has one error line when the instance starts to fail, not one for each try. See [Instances and secrets in the dashboard](concepts/dashboard.md#instances-and-secrets-in-the-dashboard).
- **Skills & instructions of a repository are kept for about a minute,** not 5. So the page shows a change in the repository earlier.
- **A security scan on Substrate that you cancel shows `Cancelling.` until the engine stops it,** usually for less than a minute. It can take longer while the engine starts other scans, one after another. Before, it ended at once. Its findings are lost, as before. A scan on Kubernetes does not change. See [Cancel](concepts/security-scan.md#cancel).
- **The pod opens one more database connection,** to hear changes from other pods. It comes on top of `pool_max_conns` in `DATABASE_URL`.
- **Connect to Postgres directly, or through a pooler in session mode.** pergent.sh now uses `LISTEN`. With a pooler in transaction mode, pods do not hear each other, and some requests between them are done much later. One replica is not affected: it does its own requests at once. See [Environment variables](reference/configuration.md#environment-variables).
- **Two migrations, `0068` and `0069`, only add.** `0068` adds the table `ci_events`. `0069` adds triggers that tell the pods when an instance, a model, a team, a skill, a rule set or a repository setting changes. For these migrations, rolling back to 0.38.0 is safe: it does not read the stored CI events, and its check every 2 minutes still starts a review that waits for CI.
- **Compact when the context is full.** A model entry has a new checkbox, and it is off by default, also for entries that exist. With it on, the model writes a summary when the context of a review or a scan is full, and continues instead of failing. See [Compact when the context is full](concepts/models.md#compact-when-the-context-is-full).
- **It needs pergent `v0.18.0` or newer** in `jobs.image` for reviews and in `jobs.security_image` for scans. The new defaults work. An install that sets its own images must move them. With an older image, the model form says that Jobs do not compact.
- **The default Job images are pergent v0.18.0, with a digest** (was v0.17.0). See the [pergent v0.18.0 release](https://github.com/gopaytech/pergent/releases/tag/v0.18.0).
- **One migration, `0073`, only adds** the column `compaction` (default `false`) to `llm_models` and `team_models`, and `compactions` and `compaction_unread` to `security_scans`. 0.38.0 does not read them, so after a rollback an entry with the box on does not compact.
- **The one new config key is `llm.compaction`,** also allowed on a `llm.fallbacks` item as `compaction`. 0.38.0 refuses unknown keys and does not start with it. Remove every such key before you go back to 0.38.0. There is no new Helm value.

## Upgrading to 0.38.0

- **Knowledge base: a review can read the docs that a merge request links to,** such as a ticket, a PRD or an RFC. Admins and team maintainers add sources (MCP servers) on the admin **Global settings** page and on a team's page. A repository can switch tools off. See [Knowledge base](concepts/knowledge-base.md).
- **Nothing happens until someone adds a source.** There is no new config key and no new Helm value.
- **It needs pergent `v0.17.0` or newer in `jobs.image`.** The new default works. An install that sets its own `jobs.image` must move it. With an older image, the page says so, and a source can still be added and tested.
- **The default Job images are pergent v0.17.0, with a digest** (was v0.16.0). See the [pergent v0.17.0 release](https://github.com/gopaytech/pergent/releases/tag/v0.17.0). A Job now tries for up to 5 minutes to send its result, so a short restart of pergent.sh loses no review. A security scan whose model stops before it writes its report is asked once more, and such a scan is always `partial`.
- **A review with a matching link can start up to 60 seconds later,** because the docs are read first. It holds its slot of `jobs.max_running` in that time.
- **One migration, `0067`, only adds:** the column `knowledge_note` on `runs` (empty by default) and 4 tables for sources, switches and what reviews read. The previous release does not read them, so going back to it works.
- **`PERGENT_SH_SECRET_KEY` also seals the header values of the sources.** 5 new [audit](concepts/dashboard.md#audit-log) actions start with `knowledge_`.
- **The model Test no longer lets a model server write to the pergent.sh log.** In 0.37.0, a server that sent extra bytes around its answer got them into the log of the pergent.sh Pod, and a hostile server could send the model key back that way. Look for `Unsolicited response received on idle HTTP channel` in your old logs. If a line shows a key, replace that key. Each test now has its own HTTP/1.1 connection and ends after 30 seconds at most, whatever the server does. One rare case is left: when an admin's test goes through an HTTP proxy to an `https` server, bytes that the server sends just before the request can still reach the log. See [Test](concepts/models.md#test).
- **A model entry can have no API key.** Tick **This model needs no API key** on the add or edit form of a global or team entry, for a model server of your own that takes no key. Such an entry needs a base URL. Its Job gets `OPENCODE_API_KEY` as an empty value, and on Substrate the gateway adds no key to its requests. See [Models](concepts/models.md#entries). The API takes `noKey: true` in place of `apiKey`, and the entry views return `noKey`.
- **One migration, `0066`, only adds** the column `no_key` (default `false`) to `llm_models` and `team_models`. There is no new config key and no new Helm value. The previous release does not read the column, so it sees an entry with no key as one with no usable key and skips it. Rolling back is safe: reviews on such an entry fail as `no usable key`, and none runs with a wrong key.
- **The config file's `llm:` block and `llm.fallbacks` do not change.** They still need `api_key_env`.
- **Lost pushes get a review.** Every 10 minutes the engine lists the open changes that were updated lately. It queues a review for each push that no webhook reported, for example when a delivery failed or pergent.sh was down. An open change with a lost push gets its review within about 10 minutes. The count is in the new metric `pergent_missed_pushes_total` ([Metrics](concepts/metrics.md)).
- **A change created before the upgrade that was never reviewed stays without a review until its next push.** The list cannot tell a push from a comment, so the check does not start a first review for such a change.
- **A push made while a repository was paused is not reviewed when you resume it.** No webhook came for it either. A change that had a review before the pause gets one at its next push or update after the resume. A comment or an edit counts too, because the list cannot tell a push from a comment. A change opened during the pause waits for its next push.
- **GitLab webhooks that GitLab switched off show on the dashboard** as a `webhook_disabled` item under the repository's **Setup** tab ([Dashboard](concepts/dashboard.md#logs-and-needs-attention)).
- **One migration, `0065`, only adds columns.** The previous release does not read them, so rolling back is safe. There is no new config key and no new Helm value.
- **The engine runs under a lease in Postgres.** The engine is the part that starts Jobs, posts reviews and answers commands. The pod takes the lease when it starts, renews it while it runs, and releases it when it stops. There is nothing to set up: no new Helm value and no new config key. Keep one replica, as before.
- **One migration, `0064`, only adds.** It adds the table `engine_lease` with one row. The previous release does not read it, so rolling back to 0.37.0 works.
- **After a crash, the engine of the new pod waits up to about 17 seconds for the old lease to run out.** The dashboard and the webhooks do not wait: a review that is asked for in that time is queued. After a normal stop the lease is free, so the engine starts at once.
- **The pod gets 60 seconds to stop** (`terminationGracePeriodSeconds`, it was the Kubernetes default of 30), so the engine can finish the step it is in and release the lease. Most stops take a few seconds.
- **The pod opens one more database connection,** for the lease only. It can be two for up to 30 minutes, after the first one stopped answering. They come on top of `pool_max_conns` in `DATABASE_URL`.
- **When Postgres does not answer for about 10 seconds, the engine stops.** It starts again by itself when Postgres is back. The pod does not restart. Reviews that run in the cluster go on, and the engine publishes them when it runs again. A review that ends while Postgres is down can fail when Postgres is away for more than about 5 minutes: a Job with pergent v0.17.0 tries to send its result for that long.
- **Work that was just starting when the engine stopped can be late or fail,** as after a restart before. A command in a comment that was being answered can wait up to 5 minutes. A readiness scan, a security scan or a code graph build that was starting can fail: run it again.
- **The engine checks its lease with each database statement.** So a pod with nothing to do makes several small transactions per second. On a normal Postgres you should not notice this.
- **Review Jobs get 6 minutes to send their result, up from 2.** A Job that hangs after its review can now run up to 4 minutes longer before Kubernetes stops it. The result token lasts as long as the Job.

## Upgrading to 0.37.0

- **Model entries have a Test button.** It sends one fixed message to the entry from the pergent.sh server, and shows the status and the time. Admins also see the answer. No migration and no config change. See [Test](concepts/models.md#test).
- **A new base URL needs the key again.** `PUT /api/admin/models/{id}` and `PUT /api/teams/{id}/models/{model}` with a `baseURL` that differs from the stored one and no `apiKey` now answer 400 (`type the key again to use a new base URL`) and store nothing. A script that changes only the base URL must send the key too. The same base URL, and a team call with no `baseURL`, work as before.
- **New audit action `model_tested`.** See [Audit log](concepts/dashboard.md#audit-log).
- **A team maintainer's model test goes only to public addresses on ports 80 and 443.** Any other port is `400 a team maintainer can test only ports 80 and 443`. Any other address answers with the reason `not a public address`. Admins have no limit. See [Test](concepts/models.md#test).
- **No migration and no new config key.** Rolling back to 0.36.0 is safe.
- **The default Job images do not change:** pergent v0.16.0, with a digest.

## Upgrading to 0.36.0

- **Agent Substrate is an optional run backend. There is no new Helm value and no new config key.** An admin sets it up on the **Substrate** card of Global settings, then sets **Run on** for each repository and API client. Every run is still a Job until then. It has not run on a real Substrate install yet, so try it on one repository first. See [Run on Agent Substrate](concepts/substrate.md).
- **Two migrations, 0062 and 0063, only add.** 0062 adds a `runner` column to the `runs`, `review_members` and `security_scans` tables (every row gets `kubernetes`). 0063 adds 2 tables (`actor_runs` and `actor_status`), columns for the Substrate card and for **Run on**, and 3 indexes. The previous release does not read them, so rolling back to 0.35.0 still works.
- **The chart always mounts a token for Substrate.** The Deployment has a projected `serviceAccountToken` with the audience `api.ate-system.svc`, at `/var/run/secrets/substrate/token`, read-only. It needs nothing from Substrate: the kubelet asks the Kubernetes API for a token with any audience, and the API does not check that a service of that name exists. So the pod starts on a cluster with no Substrate too. Only the Substrate API accepts that audience, so the token does nothing elsewhere. The pod restarts once, because the Deployment changed.
- **The default Job images are pergent v0.16.0, with a digest** (was v0.15.0, with no digest). v0.16.0 is the first pergent release that runs on Substrate. Jobs use the new defaults too.
- **An install that sets its own images must use v0.16.0 or later with a digest before it turns Substrate on.** `jobs.image` and `jobs.security_image` must be `repo:vX.Y.Z@sha256:<64 hex>`. The switch refuses any other image and lists why. Jobs do not need a digest.
- **Rolling back: turn Substrate off and let its runs finish first.** Do this before you go back to a release without Substrate. That release does not know actors. After a rollback and a later upgrade, a multi review that was split on Substrate can end as failed. It never ends as passed.
- **Security scans have 60 seconds to start,** on Jobs and on Substrate. Before, they had 30.
- **The audit log has a What filter.** It lists each action the log holds and keeps only the entries of the one you choose, together with the search. The new route `GET /api/audit/actions` lists the actions, and `GET /api/audit` takes `action`, an exact match. See [Audit log](concepts/dashboard.md#audit-log).
- **Folded settings cards show only their title.** The text after a card's title, such as the model names or `approves clean reviews`, is gone on the repository, team and global pages. Open a card to see what it holds.
- **The source badges are fewer and clearer.** A value set on the page's own level now shows `custom` (it was `set here`). A value from the global level shows no badge (it was `global`), because that is the normal case. `config file`, `team <name>` and `same as review models` stay. See [Dashboard](concepts/dashboard.md).
- **A GitLab repository has no Linked repositories card.** Linked repositories work on GitHub only, so the card that said `GitHub only` is gone.
- **The usage pages need no migration and no config change.** The points below are about them.
- **A period starts at midnight UTC.** `Last N days` is now today and the N-1 full days before it. Before, it started at the current time N days ago, so the first day was cut. Totals can differ a little from the release before.
- **`daily` holds every day.** The usage routes now return exactly N days, oldest first, and a day with no usage is all zeros. Before, a day with no usage was left out.
- **The usage routes take `from` and `to`,** two dates as `YYYY-MM-DD`, for a period of up to 90 days. A wrong pair gets a 400. The CSV takes them too.
- **The usage pages are new.** They have a button for each token kind, a chart, tabs, search, sort and pages, and the **Download CSV** button is now **Download result**. A repository's usage route also returns `platform`, `reviews`, `webURL` and `moreMergeRequests`, and lists up to 1,000 merge requests (it was 50). `GET /api/admin/usage` returns `models`. See [Usage](concepts/usage.md).

## Upgrading to 0.35.0

- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.
- **JWT sign-in takes several providers.** Migration `0061` adds the table `sign_in_jwt_providers` and copies a saved JWT provider into position 1. The old columns stay for rollback. With one provider there is nothing to change: the single-provider fields in the config file still work. To add a second, move to `dashboard.sign_in.providers` (the fields are the same, and `label` is new) or press **Add provider** on **Integrations**. Each issuer is used once, and the allowlist stays at `sign_in`. See [Sign-in](concepts/dashboard.md#sign-in).
- **New config key `dashboard.sign_in.providers`.** It breaks a rollback: the previous release refuses unknown keys, so go back to the single-provider fields before you roll back.
- **Rolling back keeps provider 1 and loses providers 2 and up, unless nobody saves.** The previous release reads only the old columns, and this release keeps provider 1 there on every save. If nobody saves sign-in on the previous release, the full list is back after you upgrade again. A save there wins: this release then uses that one provider, and providers 2 and up must be added again.
- **The sign-in API is stricter in jwt mode.** `PUT /api/admin/sign-in` with the flat `header`, `audience`, `jwksURL` and `emailClaim` fields now gets 400: send `providers`. `POST /api/admin/sign-in/test` with `{}` in jwt mode now gets 400 and needs `jwksURL`.

## Upgrading to 0.34.0

- **One migration, `0060`, and no new config key.** It adds 2 tables (`team_skills` and `team_skill_versions`) and a nullable `team_id` column on `skill_fetches`. It drops and renames nothing, so rolling back is safe. The previous release ignores team skills.
- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.
- **Teams can have their own skills.** See [Team skills](concepts/skills.md#team-skills). A repository names one as `team:<name>` in its skill list. After a rollback, reviews of repositories that name `team:` skills fail with `is not in the skill library`, until those entries are removed from their lists. The previous release also refuses (400) every settings save of such a repository. To fix it, an admin removes the `team:` entries in the **Skills** card of the repository's **Settings**, in the same save. Repositories that name none are not affected.
- **A config file can't name a team skill.** A `repositories[].skills` entry that starts with `team:` now stops pergent.sh at startup with `a config file can't name a team skill`. Before, the same entry failed each review of that repository. Remove the entry before you upgrade.
- **A re-run of some skills checks the skill text too.** A re-run keeps the results of the other skills from the earlier run only when each of those skills still has the same text. If one changed since then (an edit to a team skill, or a new owner team with its own skill of that name), the re-run reviews with all skills, as it already did after a library version change.
- **The Job result routes check the token before they read the body.** A post with a missing, wrong or expired token gets 401 before pergent.sh reads a byte of it, and a `Content-Length` over the route's limit gets 413 before it too. Before, the whole body (up to 64 MiB) was read first, so anyone who could reach port 8080 could make pergent.sh hold many bodies at once and run out of memory. See [HTTP routes](reference/http-routes.md).
- **A second post to a one-time route now gets 401, not 409.** This is for `/skill-fetches/`, `/readiness-scans/` and `/security-scans/{id}/result`. The token is spent with the first result, so a later post is refused as a wrong token is, and the answer no longer tells whether the Job ended. 409 now means the Job ended while the post was read. Review and reviewer results (`/runs/...`) keep their 409, because their token stays until it expires.
- **Maintainers manage their team's members from the team page.** A maintainer can add a member by email, change any member's role, and remove a member. An email with an account adds that account. An email with no account gets an invite only when the sign-in allowlist (`allowed_domains` or `allowed_emails`) already accepts it. That invite is not marked as added by an admin, so a stricter allowlist later blocks that person. A maintainer cannot leave the team with no maintainer. Maintainers now see their members' emails. An admin who types the email of an account that exists on the **Members** tab now only puts it on the team: it no longer marks the account as added. Use **Add user** on **Users** for that. The new routes are `POST /api/teams/{id}/members`, and `PUT` and `DELETE /api/teams/{id}/members/{accountId}`. See [Roles](concepts/roles.md) and [HTTP routes](reference/http-routes.md).

## Upgrading to 0.33.0

- **No migration and no config change.** Rolling back to 0.32.0 is safe.
- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.

**The settings pages use the same cards and words.** See [Dashboard](concepts/dashboard.md). The admin, team and repository pages now show the same card for the same setting, with the same name, in the same order. One badge on each setting says where its value comes from: `set here`, `team <name>`, `global` or `config file`. The top level is now called **global**. Every card folds, and the first one starts open.

- **The admin page is now Global settings.** The sidebar item, the page title and the home tile changed. The address `/admin/settings` is the same.
- **Repository defaults is split.** Its rows moved to the cards of the same name on the repository page: **Reviews**, **Linked repositories**, **Comment layout**, **Skills**, **Rule sets** and **Review Job**. They share one **Save** and **Discard** bar.
- **Security scans and Security scan models are now one card, Security scan.** On the global page it starts with the switch **Allow scans**, which saves when you click it and asks before it turns scans off. On the repository page the scan limits are in the same card, and **Scan timeout** is now **Timeout (minutes)**.
- **Reset to defaults is now Clear all settings,** in the same place on the repository page. The global page has none.
- **Inherit again is now Clear,** on the team's and the repository's **Review models**. A confirm says what applies next. The team's **Review models** have a **Clear** now too.
- **The pages and the server messages no longer say `chain`.** The lists are **Review models** and **Security scan** models. On the review page, the fact `Chain` is now **Review models**. **Make a team list** is **Set team models**. The word **default** now means only the default model. A team's **Add a model** card is now **Add model** in its **Model list**.
- **Server messages changed,** for example `the global review models hold 5 models and this model is not one of them: remove one first`. A script that matches the old text must change. The audit action `chain_changed` and the API names keep the word.

No API shape or data change. Rolling back is safe.

**On GitLab, the `pergent` commit status now goes to the merge request's pipeline.** Before, GitLab put it on the newest pipeline of the commit. A project that runs a merge request pipeline and a branch pipeline on the same commit got the first status (`running`) on the merge request pipeline and every later one on the branch pipeline, so the merge request showed `pergent` as running forever. Now every status of a review goes to the merge request's head pipeline when it runs on the reviewed commit in the same project. Otherwise (no pipeline yet, a merged results pipeline, a fork's pipeline) GitLab picks as before. Each status costs one more read of the merge request. No migration, and no config change.

**One Setup tab, and a scan checks the approval rules again.** See [Readiness scan](concepts/dashboard.md#readiness-scan). A scan now raises or clears "one approval is enough to merge" (and, on GitHub, whether the approve side reaches the repository) as soon as it reads them, so a fix shows after **Scan now** and not after the next hourly sync.

- The **Readiness** and **Setup checks** tabs are now one **Setup** tab; old links still work.
- Some GitHub repositories may now show "one approval is enough to merge" in Needs attention, because their default branch has no protection and no ruleset. This was always true; the hourly sync now sees it.

## Upgrading to 0.32.0

- **Two migrations,** `0058` and `0059`. Both run at start. Rolling back to 0.31.0 is safe.
- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.

**Security scan models, at the admin, team and repository level.** See [Security scan models](concepts/security-scan.md#security-scan-models).

- **One migration:** `0059` lets `security_scan_chains` hold the admin's list and the lists of teams. It runs at start.
- **Scans keep their models after the upgrade.** Until someone saves scan models, a scan uses the review models, as before. A repository's own scan list still wins.
- **Order a scan uses:** the repository's scan models, then its owner team's, then the admin's, then the review models. A list with entries wins even when no entry can run. The scan then fails and names the list.
- **New routes:** `GET` and `PUT /api/admin/security/chain`, and `GET` and `PUT /api/teams/{id}/security/chain`.
- **The cards have new names.** **Global chain**, **Reviewers** and **Team chain** are now **Review models**. **Models** is now **Model list**, on the admin Settings page and on the team's Models tab. A new **Security scan models** card follows **Review models** on all 3 pages. The **Scan model** row left the **Security scan** card. A script that looks for the old text must change.
- **Rolling back is safe.** An older version reads only the repository's scan lists and ignores the new ones. Scans go back to the models they used before.

**A switch to turn security scans off for every repository.** See [The switch for all scans](concepts/security-scan.md#the-switch-for-all-scans).

- **One migration:** `0058_security_scan_switch.sql` adds the column `repo_defaults.security_scans_enabled`. It runs at start.
- **Scans stay on after the upgrade.** No stored value means on, so nothing changes until an admin turns the switch off.
- **A new card on the admin Settings page,** **Security scans**, and a new route, `GET` and `PUT /api/admin/security-scans`.
- **While the switch is off,** **Start scan** is refused with 409. Queued scans fail, and running scans finish.
- **Rolling back is safe.** An older version ignores the new column. Scans start again there, even if the switch was off. When you upgrade again, the stored value comes back, so a switch that was off stays off.

## Upgrading to 0.31.0

**Add repository: a skills list, and Switch on for several repositories.** See [Who sees what](concepts/dashboard.md#who-sees-what).

- **No migration, no new config key and no API change.** Only the dashboard changes. Rolling back to 0.30.0 is safe.
- **Review setup shows the skills as a list,** with the default skills ticked and marked `default`. You can search the rest. If the ticks are the default list, the page sends no skills, so the repository follows the default list later.
- **The page no longer shows rule sets or the no-default-skills warning.** A new repository gets the default rule sets. Change them on the repository's Settings tab.
- **Switch on is off while no skill is ticked.** Its tooltip says `Tick at least one skill in Review setup.`
- **Switch on several repositories at once.** Tick the rows, or **Select all shown**, then press **Switch on N** (**Onboard N** for a maintainer). They are switched on one at a time. A row that fails stays ticked and shows its error, so pressing the button again retries only the failed rows.
- **The scan page button is now Download result.** It was **Download SARIF**. It downloads the same SARIF file. A script or test that looks for the old text must change.
- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.

## Upgrading to 0.30.0

**A new layout for the Add repository page.** See [Who sees what](concepts/dashboard.md#who-sees-what).

- **No migration, no new config key and no API change.** Only the dashboard changes. Rolling back to 0.29.0 is safe.
- **The page has 3 numbered cards:** **Where and who** (the instance and the owner team), **Review setup** (folded, it shows the skills and rules a **Switch on** would use as chips, with **Edit**), and **Pick repositories**.
- **The list shows only the repositories that are off at first.** This **Off only** filter is the default for everyone. To see the repositories that are on or paused, choose **Show** `All`. A maintainer who wants to **Claim** a repository with no owner, or to **Resume** a paused one, must choose `All` first, because that repository is not off.
- **The search runs as you type.** It reads the list again a moment after you stop typing, or at once when you press Enter. A line under the search counts the repositories read and how many are off.
- **The default Job images do not change:** `jobs.image` is still `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` is still `ghcr.io/gopaytech/pergent-security:v0.15.0`.

## Upgrading to 0.29.0

**Start scan and Add repository are pages.** See [The Start scan page](concepts/security-scan.md#the-start-scan-page).

- **New audit detail on Switch on.** `repository_on` and `repository_resumed` now carry the detail `setup: <keys>` when **Switch on** sends a setup. Before, the detail was always empty. Update a script that reads the audit log and expects it empty.
- **`POST /api/repositories` takes 3 new optional fields:** `skills`, `ruleSets` and `builtInRules`. See [HTTP routes](reference/http-routes.md).
- **The repository picker answer has a new field** `builtInRulesOff`.
- **Add repository is its own page**, `/repos/add`. An old `/repos?add=1` link goes there.
- **Start scan is a page on the Security tab** (`?tab=security&start=1`), not a dialog.

## Upgrading to 0.28.0

**Scan categories and Continue.** See [Categories](concepts/security-scan.md#categories) and [Fresh and Continue](concepts/security-scan.md#fresh-and-continue).

- **The default images are pergent v0.15.0**: `jobs.image` `ghcr.io/gopaytech/pergent:v0.15.0` and `jobs.security_image` `ghcr.io/gopaytech/pergent-security:v0.15.0` (was v0.14.0). pergent v0.15.0 is the first release that reads categories and a Continue prior.
- **Migration `0057_security_scan_scope.sql`** runs at startup. Back up Postgres first, as for any migration. It only adds: 4 columns to `security_scans` (`categories`, `mode`, `continued_from`, `continue_note`), a `category` column on `security_findings`, 2 indexes and the SQL function `security_category`. It fills `category` of every finding from its `rule_id`. It drops nothing.
- **With an older scan image, categories and Continue are off.** When `jobs.security_image` is older than v0.15.0, a start with categories or Continue is refused, and a scan that is queued when the image changes fails with the reason. Full, Fresh scans run as before.
- **A finding is fixed only by a scan that looked at its category.** A full scan fixes every open finding it did not find. A scoped scan fixes only the open findings of its own categories. A skill change is now checked against the last full scan and the last scan of any scope.
- **The metric `pergent_security_scans_total` has a new label `scope`** (`full` or `scoped`). Update a query that matches all its labels. A query by `status` is not affected.
- **A Security scans page** at `/security-scans`, in the sidebar right after **Reviews**, for everyone who is signed in. It lists the scans of every repository the person can see, with filters for team, repository, state and time. The **Overview** has a **Recent security scans** card under **Recent reviews**. See [The Security scans page](concepts/security-scan.md#the-security-scans-page).
- **A new API route** `GET /api/security-scans`, and a `category` filter on `GET .../security/findings`. See [HTTP routes](reference/http-routes.md).
- **The Start scan body** is now `{"categories", "mode", "continueFrom"}`. An empty body is still a full Fresh scan, so a client that sends no body does not change. A wrong body gets 400, and a Continue with no scan to continue from, or with an old scan image, gets 409. See [The Start scan page](concepts/security-scan.md#the-start-scan-page).
- **A new audit detail.** `security_scan_started` now reads `scan=<n> model=<entry> mode=<fresh|continue> categories=<keys joined by ",", or full>`. Update a script that parses the old `scan=<n> model=<entry>`.
- **Rolling back:** the previous release ignores the new columns and starts only full scans. Its skill-update check compares with the last complete scan, scoped or not, and not with the last full scan. After a skill update, its first full scan may fix findings in categories that the new skill never scanned, because a scoped scan was the last complete scan.

## Upgrading to 0.27.0

**A context window and a max output on every model entry.** See [Context window and max output](concepts/models.md#context-window-and-max-output).

- **The default images are pergent v0.14.0**: `jobs.image` `ghcr.io/gopaytech/pergent:v0.14.0` and `jobs.security_image` `ghcr.io/gopaytech/pergent-security:v0.14.0` (was v0.13.0). pergent v0.14.0 reads both values and caps review diff batches at 40,000 tokens.
- **Migration `0056_model_limits_per_entry.sql`** runs at startup. Back up Postgres first, as for any migration. It only adds 2 nullable columns to `llm_models` and `team_models` and drops nothing. The previous release ignores them.
- **Context window and Max output** on every model entry: on the admin **Settings** page and on a team's **Models** tab. The API fields are `contextWindow` and `maxOutput` on the model routes. The audit entries `model_updated` and `team_model_updated` give the old and new values. **Set both, or neither.** (These 2 fields are not the monthly token limits.)
- **New config keys** `llm.context_window` and `llm.max_output`, also in each `llm.fallbacks` item. **They break a rollback:** the previous release refuses unknown keys, so remove them from the config before you roll back.
- **The values take effect only with a new enough pergent.** Jobs get `PERGENT_CONTEXT_LIMIT` and `PERGENT_OUTPUT_LIMIT` only when both are set and the Job's image (`jobs.image` for reviews, `jobs.security_image` for scans) is pergent v0.14.0 or newer. With an older pinned image no Job gets them, and the model form says so.
- **Rolling back:** the values stay in the database and the previous release ignores them. Its Jobs run without the variables.

## Upgrading to 0.26.1

**Security scans work out of the box.** A chart-only release: the image stays `v0.26.0`. No migration and no config change.

- **`securityJobEgress.cidrs` defaults to `0.0.0.0/0`** on 443 and 80, like `jobEgress` for review Jobs, so **Start scan** is on with no setting. Both NetworkPolicies stay, and review Jobs do not change. A scan Job runs a shell, so **narrow the list** to the LLM provider's addresses. An empty list (`cidrs: []`) turns scans off, as in 0.26.0.
- **Rolling back** to chart 0.26.0 turns scans off again unless you set `securityJobEgress.cidrs` or `networkPolicy.enabled: false`.

## Upgrading to 0.26.0

**A security scan: a whole-repository security audit, started by hand.** See [Security scan](concepts/security-scan.md). Scans stay off until you set a Helm value, and the Job NetworkPolicies are optional.

- **The default images are pergent v0.13.0**: `jobs.image` `ghcr.io/gopaytech/pergent:v0.13.0` (was v0.12.0) and `jobs.security_image` `ghcr.io/gopaytech/pergent-security:v0.13.0`, the first release of the security image. v0.13.0 is also the first pergent that reads the open security findings for a review. An older `jobs.image` ignores them, and its reviews run as before.
- **Migration `0055_security_scan.sql`** runs at startup. Back up Postgres first, as for any migration. It only adds tables and columns and drops nothing, so the previous release keeps working on the migrated database and ignores them. It does count a scan's usage rows in its review counts.
- **New image.** Scan Jobs run `jobs.security_image` (`ghcr.io/gopaytech/pergent-security`, with the same tag as the review image).
- **New config keys** `jobs.security_image`, `security.max_running`, `security.proxy` and `security.max_source_bytes`. **They break a rollback:** the previous release refuses unknown keys, so remove them from the config before you roll back.
- **New chart values.**
  - `securityJobEgress.cidrs` has **no default**. Until you set it, **Start scan** stays off. Set it to the LLM provider's addresses only, **never the GitLab or GitHub host**: a scan gets the code from pergent.sh and holds no git token.
  - `securityJobEgress.ports` (default 443 and 80) and `securityJobEgress.dns` (default: the cluster DNS).
  - The chart sets `PERGENT_SH_SECURITY_EGRESS` from them.
- **The jobs NetworkPolicy now leaves scan pods out.** Scan pods have their own policy. Review Jobs are not changed.
- **`callback_url` must be the in-cluster Service address** (the chart's default) for scans. The scan policy allows only the pergent.sh pods on port 8080, so with a public `callback_url` every scan fails at the source download. A public `callback_url` also needs `/security-scans/` routed, as `/runs/` is: see [Install](setup/install.md).
- **A Security tab** on every repository's page, right after **Reviews**, and a **Security scan** card on the repository's **Settings** tab. Maintainers and admins start and cancel scans and dismiss or restore findings there: see [The Security tab](concepts/security-scan.md#the-security-tab).
- **New API paths** under `/api/repositories/{instance}/{project}/security`: the summary, `findings`, `scans`, `settings` and `chain`. See [HTTP routes](reference/http-routes.md). **New audit entries:** `security_scan_started`, `security_scan_cancelled`, `security_finding_dismissed` and `security_finding_restored`.
- **New routes** `GET /security-scans/{id}/source` and `POST /security-scans/{id}/result` for the scan Jobs.
- **New metrics** `pergent_security_scans_total` and `pergent_security_findings_open`, and a **Security scans** row in the example Grafana dashboard.
- **New chart value `networkPolicy.enabled`** (default `true`, no change). With `false` the chart creates no NetworkPolicy for the Jobs, review Jobs and scan Jobs alike, ignores `jobEgress` and `securityJobEgress`, and turns security scans on (`PERGENT_SH_SECURITY_EGRESS=true`). Every Job may then reach any address. A scan Job runs a shell, so a scanned repository's text could make it send the model key anywhere.
- The **Start scan is off** text names both ways to turn scans on: `securityJobEgress.cidrs`, or `networkPolicy.enabled: false`.
- **Rolling back** needs the config keys removed, as above. The scans and findings stay in the database.

## Upgrading to 0.25.0

**The dashboard moves to shadcn/ui on Tailwind v4, and its page CSP carries a style nonce.** No migration, no new config key and no API change.

- **The page's CSP changed.** `index.html` is now served with `style-src 'self' 'nonce-<random>'`, a new nonce on every response, and the same nonce in `<meta name="csp-nonce">`. Dialogs and menus use it for the one `<style>` tag that stops the page scrolling under them. `script-src` stays `'self'`, and every other file keeps the old CSP. A proxy in front of pergent.sh needs no change if it passes the header through. If it sets its own CSP on the dashboard, add the nonce from pergent.sh's header, or dialogs and menus still work but the page scrolls under them. Never cache `index.html` (pergent.sh serves it `no-cache`): a cached page keeps an old nonce.
- **A new look on every page**, with the same pages, routes and text. Cards, tables, buttons, fields and badges are shadcn/ui components, and the menu icons are new. Colours keep the light look, and all text stays at a contrast of 4.5 to 1 or more.
- **New team is a dialog.** **+ New team** on `/admin/teams` asks for the name alone, then opens the new team on its **Members** tab. Cancel, Escape or a click outside closes it.
- **A review's run card is easier to read.** Its facts are a list of names and values, tokens are a small table, and each `kubectl` command has a name and its own **Copy**: **Pod status**, **Checkout log**, **Review log** and **Describe pod**.
- **The search row** on Repositories, Teams and the audit log is one compact line: the search box with an icon, the filters, and the count on the right.
- **Rolling back** to 0.24.0 needs no step.

## Upgrading to 0.24.0

**Tokens count all 5 parts, so raise your limits before you upgrade. The lists show each repository's owner team and can be searched, filtered and sorted, and the dashboard has a new logo and a lighter look.** No migration and no new config key.

> **Tokens now count all tokens: input, cache read, cache write, output and reasoning.** Before, they counted input and output only. With pergent v0.11.0 and later, most prompt tokens are reported as cache read and cache write, so usage looked about 100 times lower than it was, and token limits did almost nothing. **This counts against every quota and limit.** Before you upgrade, on the old release, add the Input + Output of the last 30 days to the cache read, cache write and reasoning numbers that Usage shows apart, and raise each limit to cover it.

**Raise your limits before you upgrade.** The new count is much larger, so a limit that was far away can be used up on the first day.

Do these steps on the old release, before you upgrade. There, **Tokens** in [Usage](concepts/usage.md) is still input plus output.

1. Open Usage and choose the last 30 days.
2. For each repository, team, model, API client and the instance that has a limit, quota or budget, add Input + Output + the cache read, cache write and reasoning numbers shown apart. You can also sum the 5 columns of the CSV.
3. Raise each limit you set to cover that number. A limit that is empty needs nothing.

Worked example: a team used 285.4k tokens in 30 days under the old count, and about 36.8M under the new one. Its 1M limit would hold every review after the upgrade, so raise it, for example to 50M.

- **What counts.** The [monthly token quota](concepts/token-quota.md), the model and team limits, an API client's monthly token budget, the Usage pages and CSV, and the Review API's `usage` all use the new total. The Prometheus `pergent_tokens_total` series are the same as before. Only the example dashboard changed: its token panels no longer filter on `kind`.
- **Rolling back** to 0.23.0 needs no step. The old release counts input and output only again, so the limits you raised are then far away. Lower them again if you want the old effect. It ignores `?team=` on `GET /api/reviews`.
- **New fields.** The Review API's `usage` has `cache_read`, `cache_write`, `reasoning` and `tokens`, and `tokens_in` and `tokens_out` stay. The Usage CSV has a `tokens` column at the end. Older columns keep their places.
- **If you forget.** The limit bars turn red and a review that a limit holds waits. It is never passed by mistake. An admin can start a held review from the dashboard.
- `GET /api/repositories` gives each repository its `ownerTeam` (null when none). `OwnerTeamView` gets `viaInstance`.
- `GET /api/reviews` takes `team`: a team's id, or `none` for repositories with no owner. It only narrows what you can already see. A value that is not a number or `none`, or a team id that is not there, gets 400.
- **Repositories shows each repository's owner team.** An admin sees `⚠ No owner`, linked to the admin **Teams** page, and a line with the number of repositories in use that have no owner. Anyone else sees `None`. The page has a search by path, a team filter (or `No owner`) and sort by a column header. The search, filter and sort stay in the address. See [the dashboard](concepts/dashboard.md).
- **Teams pages are tables.** `/teams` and `/admin/teams` list teams in a table with a search and sort, in place of the long cards. **Reviews** has a **Team** filter before **Repository**.
- **A new logo and a favicon.** The owl emoji is gone from the sidebar, the phone top bar and the sign-in card. The browser tab shows the new mark. Both files are served by pergent.sh itself, so the page's content policy needs no change.
- **A lighter look.** The sidebar, the phone top bar and the sign-in page are light grey, not near black. Body text is 13.5px, was 14px. Green, amber and blue text is a little darker, for a contrast of 5 to 1 or more. No page, route or text changed.

## Upgrading to 0.23.0

**Teams can onboard and claim their own repositories, and the audit log has a search:** [Roles](concepts/roles.md). The switch for teams is off on every instance after the upgrade.

- **Migration `0054_teams_may_onboard.sql`** runs at startup. Back up Postgres first, as for any migration. It adds `instances.teams_may_onboard` (`false` for every row) and drops nothing, so the previous release keeps working on the migrated database and ignores it.
- **Behaviour change, with the switch off too:** a maintainer of a repository's owner team can now **Pause** it and **Release** it (clear their team's owner tick). Before, only an admin could. Both only reduce what a team holds or spends. Onboard, claim, resume and remove still need the switch. A team that only covers a repository gets none of these.
- **New config key `gitlab[].teams_may_onboard` and `github[].teams_may_onboard`,** default `false`.
- **Rolling back:** the previous release refuses unknown keys, so remove `teams_may_onboard` from the config before you roll back. Repositories that teams onboarded or claimed stay on, with their owners. Maintainers lose the new actions.
- **Teams can onboard and claim their own repositories.** A new instance setting, **Teams may onboard repositories** (`teams_may_onboard` in the config, `PUT /api/admin/instances/{name}/teams-onboard`), is **off by default**, so only admins onboard, claim, resume and remove until an admin turns it on. With it on, maintainers of a team switch on repositories the review bot reaches, claim ones that have no owner, and pause, resume, remove or release the repositories their team owns. Pause and release work with the switch off. New routes: `POST /api/repositories/{instance}/{project}/claim` and `.../release`. The routes `GET /api/repositories/available`, `POST /api/repositories`, `PUT /api/admin/repositories/{instance}/{project}` and `DELETE /api/repositories/{instance}/{project}` now take a maintainer too. `GET /api/me` has `onboardInstances`. The full list of who can do what is on [Roles](concepts/roles.md).
- **The audit log has a search and reads more easily.** The search looks through the whole log on the server, by who, what, repository or detail, and stays in the address (`?q=`). Entries are grouped by day, with the time on each row. The action is a coloured label: red for what removed something, amber for what was refused or failed. A repository links to its page, a command's change links to its review, and a commit SHA is cut to 8 characters, with the whole SHA on hover.
- **`GET /api/audit` takes `q`:** text to look for in the actor, the action (with each `_` also read as a space), `instance/project` and the detail, ignoring case, 200 characters at most. `next` pages within the matches. No migration.
- **A repository's Settings tab starts folded.** **Reviews** is open; every other card (CI jobs, linked repositories, comment layout, skills, rule sets, built-in rules, repository skills, Review Job, Reviewers, Teams, Remove repository) shows its title and a one-line summary, and opens on a click. A folded card keeps what was typed in it, and a value the save refuses opens its card.
- **The admin Settings page opens Repository defaults** at first; the other cards stay folded.
- **A team's Members tab shows each name again.** The role dropdown had taken the whole row and covered the name and email. Rename and Remove team keep a gap above the tabs.

## Upgrading to 0.22.0

**The dashboard is easier and safer to use, and a team has its own page.** No migration and no new config key: an upgrade needs no step, and rolling back to 0.21.0 needs none either.

- **Behaviour change: the Overview's Needs attention panel is gone,** and `GET /api/overview` no longer sends `attention` (`AttentionView` loses `client`). A repository's setup problems stay on its **Setup checks** tab and as the **Needs attention** health on **Repositories**. Items about a whole instance or an API client were shown only there: an approve bot token that expires within 4 days is no longer shown anywhere, an instance that is unreachable or stuck in removal is in the log, and failing API callbacks are counted by `pergent_api_callbacks_total`.
- **Skills, instructions and rules render as markdown,** on a repository's **Skills & instructions** tab, the **Rules** page, the built-in rule picker and a skill's page with its old versions: headings, lists, code, tables and task lists. A skill's front matter shows apart, and **Show source** shows the text as written. HTML in the text is shown as text and never runs; links open in a new tab and only when they are http(s); an image shows as a link to it. Rule sets stay YAML, shown as written. The renderer (`react-markdown` with `remark-gfm`, both MIT) loads on its own, about 51 KB gzipped, only when one of these views first shows.
- **A phone gets a top bar with a Menu button.** The menu no longer fills the first screen, tab rows scroll sideways instead of squeezing their labels, and review titles wrap to 2 lines instead of being cut off.
- **The menu's icons are line drawings,** the same on every system, instead of emoji.
- **The browser tab names the page,** such as `acme/payments · pergent.sh`.
- **Times such as "4 days ago" show the exact UTC time on hover.**
- **A page whose data could not be read offers Try again.**
- **Tabs move with the arrow keys,** and Home and End; only the chosen tab is in the Tab order.
- **Text is easier to read:** a larger page title and numbers, and secondary text at 12.5px instead of 12px.
- **Tabs and periods are kept in the address.** A review page's tab, an API client's and an API review's tab, the **Rules** tab (`?tab=built-in`), and the period on **Overview**, **Skill results** and **Usage** survive a reload, Back and a shared link. A repository's tabs now add a history entry, so Back opens the tab before.
- **Save is on the right, after Cancel,** in the remaining forms: sign-in, add instance, add user, a team, and the skill and rule set editors.
- **Words:** "Not approved" is grey, not the green of an approval; an API review's **Stop** is **Restore**; the audit log's **Older** is **Load more**. Empty states say what to do: no team, no matching reviews (with **Clear the filters**), no skill results yet. Help text no longer names opencode or a bare Helm key.
- **A review page leads with its findings.** Skills and Findings come first; CI jobs and the multi review's reviewers follow them, and on a phone the findings come before the run history. A finding's file and line link to the code at the commit reviewed, on GitLab or GitHub. **Re-run failed only** shows only when the newest run has a failed skill. On an older run, a line says findings are dismissed on the newest finished run. The multi review table scrolls on a phone instead of being cut off.
- **Numbers open what is behind them.** Each number on **Overview** opens the reviews behind it, over the same days, and so does **View all**. On **Repositories**, **Needs attention** opens the repository's **Setup checks**, and a failed count opens those failed reviews.
- **A repository's header is one line,** with the multi review and merge gate in it. An admin switches a paused repository on from its **Paused** note. **Readiness** on a paused repository says why it is not scanned.
- **Unsaved changes are kept and asked about.** A repository's **Settings** tab, the skill and rule set editors, and the new skill and rule set pages ask before a link, a tab, Back or a reload drops a draft. On **Settings**, Save sits in a bar at the bottom of the window while something changed, with **Discard**; a refetch no longer wipes the draft; and a value the save refuses takes you to its field.
- **More confirmations.** Saving a new sign-in mode or issuer (it ends every SSO session), removing a reviewer, changing a user's role, removing a member or a repository on a team's page, and **Stop using** a past dismissal now ask first. Your own account and the last local admin have no **Remove**.
- **Destructive buttons are red:** Remove, Delete, Revoke and **Reset to defaults**. **Make a team chain** has a **Cancel**.
- **The admin Settings page starts folded.** Each card (Repository defaults, Comment footer, Models, Global chain) shows its title and a one-line summary, and opens on a click. Each model is one line with its provider, model and tokens this month; its details and controls open on a click. The model list no longer shows which chains name a model: **Remove** still names them before it removes one.
- **Add model is a button on the Models card**, which opens the form inside the card. The separate **Add a model** card is gone from that page.
- **Every Save button is on the right**, in the card's bottom bar. A monthly token limit's **Save** waits for a change, and Enter saves it too.
- **Dropdowns have room for their arrow** on every page.
- **An admin can open a review of a removed repository.** The review list kept showing its stored runs, but the review page answered "Not found". It now finds the repository through its runs. Anyone else still gets "Not found".
- **Review rows line up:** the outcome takes a column of its own width, so every title starts at the same place. A repository's **Reviews** tab shows only the change number, since the page already names the repository and its platform.
- **A failed skill's missing findings are explained.** When a skill failed, the **Findings** tab says it failed before it could report any, with a **Show logs** button, instead of "No findings."
- **An instance's monthly token quota** on **Integrations** has the same field as a model limit: its name above, **Save** beside it, waiting for a change, and Enter saves.
- **The usage tables** keep each repository name on one line and give the cache and reasoning note more room.
- The other API changes are the review page above and the team routes below.
- **New read routes `GET /api/teams/{id}`, `GET /api/teams/{id}/repository-choices` and `GET /api/teams/{id}/usage`, and counts on `GET /api/me/teams`:** the first gives a team's members, entries and the session's role to members and admins. Members' emails are for an admin only. The second is the admin search for repositories to add to a team. The third is what the repositories a team owned used, for the team's maintainers and admins (a viewer gets 403). It counts only usage recorded since v0.19.0, which first stored the owner team. `GET /api/me/teams` has the new keys `memberCount`, `repoCount`, `instanceCount` and `ownedCount`. No migration and no new config key.
- **`POST /api/repositories` takes an optional `ownerTeam`:** a team ID. The repository is switched on and that team becomes its owner in one transaction, audited as `owner_set`, as from the team page. A team that is not there is 400. When another team owns the repository's own entry, the call is 409 and a paused repository stays paused. A repository's page (`GET /api/repositories/{instance}/{project}`) has the new key `ownerTeam`: `{id, name, open}`, or null when it has no owner team. `open` is set for an admin and for a member of that team. A call without `ownerTeam` works as before.
- **The admin Teams page loses its editor:** a team is now changed on its own page (`/teams/<id>`). The page lists each team with its member count and counts of what it covers, and **Create team** opens the new team on its **Members** tab. The **Teams** page in the user area shows counts, not repository names. No API change.

## Upgrading to 0.21.0

**A JWT sign-in issuer no longer has to be a URL:** [Sign-in](concepts/dashboard.md#sign-in). In `jwt` mode the issuer is only compared with the token's `iss`, so any value with no spaces or control characters (at most 512 characters) is taken, such as a Teleport cluster name. This makes sign-in behind Teleport app access work (see **Behind Teleport** on that page). An OIDC issuer must still be an `https` URL, and so must the JWKS URL.

- **The sign-in test button checks only the address it reads:** the issuer for OIDC, the JWKS URL for JWT. Its 400 for an address that is not `https` now says `the address to test must be an https URL: the issuer for OIDC, the JWKS URL for JWT`.
- **No migration and no new config key.**
- **Rolling back:** the previous release refuses a `jwt` issuer in the config file that is not an `https` URL, and does not start. Put a URL back first, or move the sign-in to the dashboard. A plain issuer saved on the **Integrations** page keeps working there, but the previous release refuses to save that page until the issuer is an `https` URL.

## Upgrading to 0.20.0

**A new repository setting, `blocking_status`, can keep pergent from blocking a merge with its status:** [How approval works](concepts/approval.md#blocking-status). It is `failed` or `neutral`, and `failed` is the default, so nothing changes until someone sets `neutral`. With `neutral` the `pergent` status is never red: blocking findings, a blocking CI job that did not pass, a review that could not be done and a review that could not be posted all get `neutral`, which is `success` on GitLab and a `neutral` Check Run on GitHub. The status description then ends with ` · not blocking merge`. The review still lists the blocking issues and is never approved.

- **Migration `0053_blocking_status.sql`** runs at startup. Back up Postgres first, as for any migration. It adds `dashboard_repos.blocking_status` and `repo_defaults.blocking_status`, both NULL, and drops nothing, so the previous release keeps working on the migrated database and ignores them.
- **Breaking: only admins change the status settings.** A maintainer used to change **Status when a review fails** (`failure_status`). Now only an admin changes it and `blocking_status`, on the admin **Settings** page and on a repository's **Settings** tab. A maintainer sees both read-only, and a maintainer's **Reset to defaults** leaves both. A maintainer's `PUT .../settings` that names `failureStatus` or `blockingStatus` is 403 `only an admin changes the status settings`. A `failure_status` a maintainer set before the upgrade stays in force.
- **New labels.** **Status when a review fails** is now **Status when a review can't run**. The new field is **Status when a review finds blocking issues**. The repository page shows `Merge gate: off (blocking status is neutral)` while the setting is `neutral`.
- **Dashboard API:** the repository settings, `GET` and `PUT /api/admin/defaults` and `DefaultValues` have a new key, `blockingStatus` (`"failed"`, `"neutral"` or `null` in a `PUT`). The audit detail of a change to either status setting names the key and its new value, such as `blockingStatus=neutral` (`default` for null); `defaults_updated` used to name `failureStatus` alone.
- **New config key `repositories[].blocking_status`.** **Rolling back:** the previous release refuses unknown keys, so remove `blocking_status` from the config before you roll back. A `neutral` stored in the dashboard is ignored by the previous release, so its reviews block again.

- **The dashboard says "enabled" for built-in rules.** The **Built-in rules** card on a repository's **Settings** pins the enabled rules on top and counts them as `3 of 67 enabled`. The note on a run whose built-in rules were left out now starts `The enabled built-in rules were left out:`. Runs from before keep their old note.
- **The Rules card on Skills & instructions shows each enabled built-in rule** with its globs and text ([Path rules](concepts/rules.md#settings)).
- **Readiness suggests built-in rules** whose globs match files ([Readiness scan](concepts/dashboard.md#readiness-scan)). A scan from before the upgrade has no counts, so the list is empty until the next scan.
- **New dashboard API fields, all additive:** `RulesView.builtInEntries`, `ReadinessView.applyBuiltInBase` and `Checklist.suggestedBuiltInRules`. The readiness scan Job's result has a new `builtInRules` list. No migration and no config change.

## Upgrading to 0.19.0

- **On a GitLab instance that does not send `bot`, no one's comment runs a command.** If `GET /api/v4/users/<id>` has no `"bot"` key, upgrade GitLab first. **When pergent.sh can't say whether the author is a bot, the author is no longer counted as a person.** pergent.sh asks GitLab (`GET /users/:id`) whether a commenter or a change's author is a bot. A user with no user ID, and a user whose answer has no `bot` flag, used to count as a person. Now, with no `bot` flag, a username that matches a GitLab bot pattern (`project_<id>_bot…`, `group_<id>_bot…`, `service_account_…`) is a bot. For any other username, and for a user with no user ID, pergent.sh can't say whether the author is a bot. Such an author's commands are dropped with 👎 and no reply, and their changes are left out of [Skill results](concepts/skill-results.md). On an instance that sends `bot`, the only change is for an author with no user ID: their commands are now dropped too.
- **A failed request to GitLab no longer counts a change as a person's in [Skill results](concepts/skill-results.md).** When pergent.sh can't ask GitLab whether a change's author is a bot (a 403, a 500, no connection), it used to count the change as a person's. Now it works the change's fates out again later, up to 5 tries, and after that leaves the change out. An author GitLab doesn't know (404) is left out as a bot's.
- **The dashboard no longer has a Code graph switch.** The code graph is experimental, so a repository turns it on with `PUT /api/repositories/{instance}/{project}/graph` only: [Code graph](concepts/code-graph.md). A repository that has it on keeps it on.

**Multi review replaces review panels.** A repository can have 1 to 5 reviewers, and a judge that checks their findings: [Multi review](concepts/multi-review.md). It is experimental. It runs with the default review image, pergent v0.12.0, the first pergent with `agent --multi-review`. A repository gets it only when someone adds a second reviewer, so nothing changes in a review until then. Each reviewer is a full review run, so each one adds its own token cost.

- **Migration `0050_multi_review.sql`** runs at startup. It adds 8 tables and drops nothing. Back up Postgres first, as for any migration. The tables of migrations `0048` and `0049` (`panel_chains`, `panel_chain_entries`, `panel_members`) are no longer used. They stay in the database, and a later release drops them.
- **Breaking for the experimental API.** The `/panel-chain` routes are gone: `GET` and `PUT /api/admin/panel-chain`, `GET` and `PUT /api/teams/{id}/panel-chain`, and `GET` and `PUT /api/repositories/{instance}/{project}/panel-chain` with its `/reset` and `/off` now answer 404. The repository view has no `panel` key. The run view has no `panel` key, and has a new `multiReview` key. The chain B card is gone from the dashboard, and the stored chain B rows are no longer read. The audit action `panel_chain_changed` is no longer written.
- **New routes.** `GET` and `PUT /api/repositories/{instance}/{project}/reviewers` (reviewers 2 to 5 and the judge). A change is audited as `reviewers_changed`. Adding a reviewer is refused (400) when `jobs.image` is older than pergent v0.12.0. `GET /runs/{id}/reviewers/{n}` is the route the judge Job uses to read a reviewer's result.
- **Data from a main build is not converted.** Chain B settings and panel members from a build of `main` are not turned into reviewers, and nothing reads them. pergent.sh logs one warning at start when it finds them (`review panel data from a main build is not used`). A panel run that was in flight is queued again as one plain review when the new pod starts, and its Jobs are deleted. Until that start, such a run waits.
- **Rolling deploy.** Pods of v0.18.0 never claim a run that has `review_members`. Its **Start review** button can start such a run as one single review. A judge run that is released is queued, so an old pod can claim it and run it as one plain review. That is safe: it is a full review and never a false pass.
- **Rolling back.** The previous release sees reviewer 1 only. A run that waits for its reviewers stays waiting until a push replaces it.
- **No config and no chart change.** The review image check passes for pergent v0.12.0 or newer. A config that pins an older `jobs.image` can't add reviewers, and a repository with stored reviewers runs with reviewer 1 alone.

**Model limits.** An admin can set a monthly token limit on one global model, for everyone or for one team. A team's maintainers can set one on their own team models: [Model and team limits](concepts/token-quota.md#model-and-team-limits). The admin **Models** list and the team page show and set the limits. Every chain tags an entry at its limit. **Waiting for a start** says `No model in the chain has room this month.` for a change a limit holds. Only admins get its **Start review**.

- **Migration `0051_model_limits.sql`** runs at startup. It adds the table `model_limits`, the NULL columns `run_usage.owner_team_id` and `run_usage_models.owner_team_id`, and one index on `run_usage_models (run_id)`, and drops nothing. Back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores them.
- **Nothing changes by default.** No limit is set after the upgrade.
- **Two accepted changes happen with no limit set.** A fallback whose remaining entries are only an ended mark (now read as already tried), with a used-up instance quota, is now held and no longer failed. A pinned Review API review now records its model entry on the run.
- **The upgrade month.** Team limits count only the reviews that finished after the upgrade, because older usage rows have no owner team. Model limits count the whole month.
- **Rolling deploy.** Pods of the previous release start reviews without the new checks until they are replaced.
- **Rolling back** needs no config change: there is no config key. The limits stay in the database, unused. A change held by a limit shows in the previous release as waiting for a start, with no reason line, and its **Start review** starts it.

**Built-in rules are a list each repository chooses**, in place of one switch for all 67: [Path rules](concepts/rules.md#built-in-rules). A repository picks only the rules it needs, which keeps the token cost down.

- **Migration `0052_built_in_rule_names.sql`** runs at startup. Back up Postgres first, as for any migration. It adds `dashboard_repos.built_in_rule_names` and `runs.built_in_rules_note`, both NULL, and drops nothing. A repository with **Built-in rules** on gets every built-in rule of pergent v0.11.0; one with it off or unset gets none. The old switches, `dashboard_repos.built_in_rules` and `repo_defaults.built_in_rules`, stay as they were and are no longer read or written, so the previous release keeps working on the migrated database and reads its own switches again after a rollback.
- **Breaking: the admin default is gone.** The admin **Settings** page has no **Built-in rules** switch, and `PUT /api/admin/defaults` refuses `builtInRules` with 400. A repository that followed a default that was on now gets none: choose its rules on its **Settings**. API reviews get none.
- **`repositories[].built_in_rules` is a list of names**, such as `[go, yaml]`. The old switch still works, so a config of v0.18.0 starts with no change: `true` is every built-in rule and `false` is none. A name that is not a built-in rule stops startup. **Rolling back:** the previous release refuses the list form, so put `true` or `false` back before you roll back.
- **Breaking, dashboard API:** the repository setting `builtInRules` is a list of names (`[]` for none), and `RulesView.builtIn` is the list too. `RepositoryDetailView.builtInRulesOff` and `RunDetailView.builtInRulesNote` are new.
- **The default review image is pergent v0.12.0** (`jobs.image` `ghcr.io/gopaytech/pergent:v0.12.0`, was v0.11.0). It is the first pergent release that reads `PERGENT_BUILT_IN_RULES` and loads only the chosen rules. A config that pins an older `jobs.image` gets no built-in rules, also for a repository that chose some, because an older pergent would load all 67. Those reviews say why on their page.
- The rules hash takes in the chosen names. A repository with none keeps its hash. **A repository that had the switch on gets one extra full review after the upgrade**, on its next push, because its rules hash changes.

## Upgrading to 0.18.0

**The default review image is pergent v0.11.0** (`jobs.image` `ghcr.io/gopaytech/pergent:v0.11.0`, was v0.10.0). It is the first pergent release that reads path rules, reports `provider_error` for a model fallback, gives the model CI results and uses the code graph. A config that sets its own `jobs.image` keeps the image it names, and gets none of these until it names v0.11.0 or newer.

- **Breaking: the review image now runs opencode 2.** pergent v0.11.0 needs opencode 2.3.2 or newer. It checks the version before any review, and an image with an older opencode fails every review. The pergent image ships 2.3.2. A custom `jobs.image` that brings its own opencode must ship 2.3.2 or newer.
- **Breaking: opencode no longer gets the whole Job environment.** pergent.sh Jobs always use a config that pergent generates, and then opencode gets only an allow-list: process basics, proxies, certificates, `OPENCODE_API_KEY`, and `AWS_`, `GOOGLE_`, `VERTEX_`, `AZURE_`, `CLOUDFLARE_` and `LC_` variables. A custom `jobs.image` that sets another variable for opencode (`OTEL_*` included) must list its name in `PERGENT_OPENCODE_ENV` in the image. The variables pergent.sh sets on the Job are read by pergent or are on the list, so the default image needs no change.
- A login stored with `opencode auth login` on opencode 2 does not reach a review. pergent.sh gives each Job its key as `OPENCODE_API_KEY`, so this matters only to a custom image that relied on a stored login.
- opencode 2 retries a failing provider itself: a server error up to 10 times (about 86 seconds for a steady 500), and a host it cannot reach for up to an hour. A review on a provider that is down can then run until the Job's timeout before it fails.
- **Review panels stay off in this release**, even with pergent v0.11.0: pergent.sh accepts no image for a panel yet (see below).

**Review panels run.** A repository with a chain B in effect runs each review as a panel: member Jobs A and B in parallel, then a merge Job P, which alone publishes ([Multi review](concepts/multi-review.md)). It is experimental and off by default. This release accepts no review image for a panel yet, so nothing changes in a review until a later release turns panels on.

- **Migration `0049_panel_members.sql`** runs at startup. It adds tables and drops nothing. Back up Postgres first, as for any migration. The previous release keeps working on the migrated database. It never claims a waiting panel run.
- **Rolling deploy.** It can happen when a later release that turns panels on (it sets the minimum image for a panel) rolls out over pods older than this release. A pod of this release can then split a review while an old pod still runs. The old pod's **Start review** or `review` command can queue the waiting panel run while its members still run. A pod of this release that claims that run starts no Job P: it puts the run back to wait for its members. If the sweep has already superseded those members, it starts Job P on the members that are done: the review is then a review by one model, or it fails. It is never a pass that no model gave. An old pod that claims it runs it as one review, and the sweep supersedes its members. So upgrade to this release on every pod before you upgrade to a release that turns panels on.
- **Metrics.** A member's fallback to its next entry is not counted in `pergent_model_fallback_total`. Members are not runs, so `pergent_reviews_total` counts a panel review once.
- **Instance token quota.** With a panel, some tokens can count under the wrong source: [Monthly token quota](concepts/token-quota.md).
- **Rolling back.** Turn chain B off at every level and wait until no review shows a running panel first.

**Path rules.** A rule is a checklist for a kind of file, added to the review that already runs on it, never blocking: [Path rules](concepts/rules.md). pergent ships built-in rules for 67 file types.

- **Built-in rules are off by default.** A repository gets them only when **Built-in rules** is on: on its **Settings**, with `repositories[].built_in_rules: true`, or as the default for every repository on the admin **Settings** page. A repository that sets nothing gets none, and its Job runs with `PERGENT_NO_BUILT_IN_RULES=true`. Team rules (`.pergent/rules.yaml` and rule sets) apply without the switch. A skill with `rules: false` gets no rules at all.
- **Rules reach reviews with the default image.** pergent v0.11.0, the new default `jobs.image`, is the first pergent release that reads rules: team rules always, and built-in rules where **Built-in rules** is on. A config that pins its own `jobs.image` to an older pergent gets no rules, built-in or team, and the review page says `This image does not use rules.`
- The **Built-in** tab of the **Rules** page shows the built-in rules of the pergent version this pergent.sh is built with. That can differ from the one in `jobs.image`, and a review uses the rules of the pergent in `jobs.image`.

- **Migration `0047`** runs at startup. It adds the table `rule_sets`, NULL columns `rule_sets` and `built_in_rules` on `repo_defaults` and `dashboard_repos`, and `runs.rules_hash`, dropping nothing. Back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores them.
- **New config keys** `rule_sets`, `repositories[].rule_sets` and `repositories[].built_in_rules`. An older release refuses unknown keys, so take them out of the config before you roll back.
- The first push of each change after the upgrade is a full review for skills with rules on, because every stored rules hash changes: an earlier review recorded no hash, or one without `jobs.image`, which is now in it. After that, each change of `jobs.image` gives one full review for skills with rules on, because a new image can bring new built-in texts. So does turning **Built-in rules** on or off, because the switch is in the hash too. The default being off adds no extra full review: the first push after the upgrade is a full review already.
- A skill whose frontmatter has `rules` that is not a YAML bool (`yes`, `"false"`) is now refused when it is saved; one already in the library fails the reviews that use it with pergent's message.
- The review Job gets the list as `PERGENT_RULES` and `PERGENT_NO_BUILT_IN_RULES`.
- The audit log has `rule_set_created`, `rule_set_updated` and `rule_set_deleted`; **Needs attention** has `rules_invalid`. The API has `/api/rule-sets`, `/api/built-in-rules` and `/api/admin/rule-sets`, the settings `ruleSets` and `builtInRules`, and new fields `InputsView.rules`, `FilesView.rules` and `RunDetailView.rulesUsed`.

**Teams can add their own models, and a review can move to a backup model.** Each review runs on the first usable entry of a model chain: the repository's own, its owner team's or the global one. When the provider says an entry is out of quota, out of credit or rejects its key, the review starts again on the next entry: [Models](concepts/models.md). Nothing changes after the upgrade. Every review runs on the model it used before, and nothing falls back until a chain has a second entry.

- **Migrations `0045` and `0046`** run at startup. Back up Postgres first. They add 4 tables (`team_models`, `model_chains`, `model_chain_entries`, `model_entry_marks`) and columns with a default or NULL (`llm_models.name` and `teams_may_use`, `team_repos.owner`, `dashboard_repos.chain_mode`, `model_chains.saved_by_admin`, and columns on `runs` and `run_usage`). One step is not an addition: `0045` drops the unique rule on the provider, model and base URL of `llm_models`, so one model can have several keys. That only relaxes a rule, and the previous release still runs on the migrated database. Existing entries are named `provider/model`, and a second copy of the same pair `provider/model (2)`. A repository that picked a model gets a chain of that one entry, saved by an admin, so it runs as before.
- **Fallback needs a pergent image that reports `provider_error`.** pergent v0.11.0, the new default `jobs.image`, is the first release that does. With an older `jobs.image` nothing falls back and no entry is marked.
- **New config keys:** `llm.fallbacks` (up to 4 backup entries after `config`) and `fallback.quota_cooldown` (default `1h`): [Config reference](reference/configuration.md). The previous release refuses a config key it doesn't know.
- **Breaking, dashboard API.** The web app changes in the same release.
  - `PUT /api/repositories/{instance}/{project}/settings` refuses the `model` key with 400 `a repository's model is its model chain now: PUT .../chain, or POST .../chain/reset to inherit`. The settings view and **Reset to defaults** no longer have it. `RepositoryDetailView` loses `modelChoices`, and its `model` is the first entry of the chain in effect.
  - A repository's chain is `GET` and `PUT .../chain`. Going back to inheriting is `POST .../chain/reset`, because `DELETE` on a repository is the admins' **Remove**.
  - `DELETE /api/admin/models/{id}` no longer refuses a model that repositories or chains use. Those chains keep the entry and skip it as removed. The default is still refused.
  - `POST /api/admin/models` needs a `name`. The same provider, model and base URL twice is no longer refused.
  - `/teams` is now the user area's **Teams** page, for every user. It no longer sends an admin to `/admin/teams`: update old bookmarks.
- **Team maintainers can now spend money.** They add their team's own models and keys, and can put a global entry in their chains only where an admin turned on **Teams may use it** (off by default). A team's entries run only for the repositories it owns, and an admin ticks the owner on the admin **Teams** page.
- **The instance token quota counts global keys only.** Under a used-up instance quota, a review runs on a team entry when its chain has one, and the re-run button, the `review` command and **Start review** start it instead of refusing: [Monthly token quota](concepts/token-quota.md). The repository quota counts every token, as before.
- **GitHub:** every status write of a review changes one `pergent` Check Run in place, the cancel of a superseded review included. Before, each write created a new Check Run.
- **Metrics:** `pergent_model_fallback_total` and `pergent_model_entry_exhausted`, and a **Model chains** row in the example Grafana dashboard. A dropped attempt is left out of `pergent_reviews_total`, `pergent_reviews_no_result_total` and `pergent_skill_runs_total`, and kept in `pergent_tokens_total`: [Metrics](concepts/metrics.md).
- **API:** the new outcome `fell_back`; `RunDetailView` has `entry` and `attempts`; `ReviewSummary` has `attempts`; `UsageRepositoryRowView` and `UsageRepositoryView` have `globalTokens` and `teamTokens`. The new routes are in [HTTP routes](reference/http-routes.md).
- **Usage CSV:** a new last column, `source` (`global` or `team`). A script that reads the columns by position keeps working.
- **The audit log** has `chain_changed`, `teams_may_use_changed`, `owner_set`, `owner_cleared`, `team_model_added`, `team_model_updated`, `team_model_removed`, `team_models_deleted`, `model_marked` (by `pergent`) and `model_mark_cleared`. Model entries name the entry.
- **To roll back, first remove `llm.fallbacks` and `fallback.quota_cooldown` from the config.** The previous release ignores the new tables and columns:
  - a repository whose chain starts with a team entry, and every repository that follows a team chain, runs on the global default until the next upgrade. A repository chain that starts with a global entry runs on that entry;
  - nothing falls back, and each earlier attempt of a review shows as a run of its own;
  - saving a team in the previous release clears that team's owner ticks;
  - the instance quota counts tokens on team keys again.

**Repositories, teams and the instance can save a chain B.** It is the second model chain of a review panel: [Multi review](concepts/multi-review.md). It is experimental and off by default. Reviews do not use it yet, so nothing changes in a review.

- **Migration `0048`** runs at startup. It adds two tables (`panel_chains`, `panel_chain_entries`) and one column with a default (`dashboard_repos.panel_chain_mode`), dropping nothing. Back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores them.
- Saving a chain B with entries is refused with `no review image supports a review panel yet`, the default pergent v0.11.0 included, until a later release turns panels on. Clearing it and `off` always work.
- The audit log has `panel_chain_changed`. There is no config and no chart change.

**Repositories can turn on a code graph.** It is off by default, per repository, and nothing changes until both the install and a repository turn it on: [Code graph](concepts/code-graph.md). It is experimental: in our tests it did not lower the cost and did not find more bugs, so keep it off unless you are measuring it.

- **Migration `0044`** runs at startup. It adds one column with a default (`dashboard_repos.graph_context`, `false`) and one table (`repo_graphs`), dropping nothing. Back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores both.
- **Chart:** new values `graphs.enabled` (default `false`), `graphs.persistence.size`, `graphs.persistence.storageClass` and `graphs.image`. With `graphs.enabled: false` the chart renders the same objects as before. `graphs.enabled: true` needs `config.dashboard.url`, adds a PersistentVolumeClaim, `fsGroup: 65532` on the pod and two environment variables, and uses the new image `ghcr.io/gopaytech/pergent.sh-graph`.
- The review Job passes the graph to pergent as the environment variable `PERGENT_GRAPH`. pergent v0.11.0, the new default `jobs.image`, is the first release that reads it. An older `jobs.image` ignores the variable and reviews without the graph, so turning the switch on never fails a review.
- With a public `callback_url`, route `/graphs/` like `/runs/`.
- The audit log has `graph_on` and `graph_off`. `RepositoryDetailView` has a new `graph` field.
- There is no config change, so a rollback needs no config edit. After a rollback the graphs volume and the `repo_graphs` rows stay unused.

**The switch on Repositories now pauses a repository instead of removing it.** A paused repository stays in the list with all its settings, its dismissals and its review history. pergent.sh takes its webhook and deploy token off the platform and reviews nothing for it until it is switched on again: [Pausing and removing a repository](concepts/switching-off.md). The switch calls `PUT /api/admin/repositories/{instance}/{project}` with `{"enabled": false}` to pause and `{"enabled": true}` to resume. **Remove repository**, on the repository's page, deletes it for good.

- **`DELETE /api/repositories/{instance}/{project}` now removes the repository for good, and also deletes its team links.** A script that used it to switch a repository off now loses the settings and team links: use the `PUT` above to pause instead.
- Team links left by repositories switched off before this release stay, and the Teams page shows them as `removed`. Untick them there.
- `POST /api/repositories` on a paused repository resumes it with its settings and answers `200`.
- The audit log has `repository_paused`, `repository_resumed` and `repository_removed`. Older entries keep `repository_off`.
- `RepositoryView` has a new `paused` field and `health` can be `paused`; `UsageRepositoryRowView` has a new `paused` field.

Migration `0042` runs at startup and adds one column with a default (`dashboard_repos.enabled`, `true`), so back up Postgres first, as for any migration. The previous release keeps working on the migrated database, **but it ignores the column: after a rollback every paused repository is switched on again** at the next reconcile. Remove the ones you don't want before you roll back. There is no config change.

**A repository can choose CI jobs to read and to gate on.** The setting is **CI jobs**, `repositories[].ci_jobs`: [CI jobs](concepts/ci-jobs.md). Nothing changes until a repository sets it.

Migration `0043` runs at startup and only adds columns (one to `dashboard_repos`, three to `runs`, two to `projects`) and one partial index, with NULL or a default, dropping nothing. Back up Postgres first, as for any migration.

- **GitHub: `Actions: Read` and the `Check run` event.** `Actions: Read` is needed only by repositories whose CI jobs read `log` or `report` from GitHub Actions; a `status` read uses Checks, which the App already has. The `Check run` event is optional: without it pergent.sh notices CI changes on its 2-minute check instead of at once. Add them under **Permissions & events** ([GitHub setup](setup/github.md)). GitHub applies a new permission to an installation only after its owner accepts it. Until then, logs and reports from Actions are `unreadable`. Readiness warns, for repositories that have CI jobs, while an installation lacks either one.
- **GitLab hooks gain Pipeline and Job events** on the next reconcile (startup, then every hour). pergent.sh turns them on itself. Repositories without `ci_jobs` ignore them.
- **The model sees the results only with pergent v0.11.0 or newer**, the new default `jobs.image`. An older `jobs.image` ignores the file and reviews as before, and the gate still applies.
- **To roll back, first remove `repositories[].ci_jobs` from the config.** The previous release refuses an unknown key.
- **After a rollback, runs waiting for CI stay waiting** until someone starts them or a push supersedes them. GitLab hooks keep the extra events, and the previous release ignores them.

## Upgrading to 0.17.1

**On GitLab, `failure_status: neutral` now sets the `pergent` commit status to `success`.** It used to set `skipped`, which GitLab refuses once the status is `running`, so a review that couldn't be done kept its status `running` through about 50 minutes of retries and then ended `failed`, blocking the merge request. Now the pipeline passes. The review is still not approved, and its comment and the status description still say it failed.

**A review that can't be posted now ends with the repository's `failure_status`.** After the 10 publish attempts, the last status used to be `failed` whatever the repository asked for. With `failure_status: neutral` it is now `success` on GitLab and a `neutral` Check Run on GitHub, still with "pergent couldn't post its review" and never approved. A review with blocking findings is still `failed`, and so is one whose repository settings can't be read or whose repository is gone.

Repositories with `failure_status: failed` don't change. Nothing to migrate and no config change.

## Upgrading to 0.17.0

**Another system can be given API keys to the review API.** An admin makes a client under **API clients** and gives each caller a key: [Review API](setup/review-api.md). A caller can ask for a review (`POST /v1/reviews`), read it (`GET /v1/reviews/{id}`), get it by a signed callback to the client's callback URL when it ends, and dismiss its findings for the subject. Every client has limits: request size, files, reviews in flight, requests per hour and a monthly token budget. Nothing happens after the upgrade until an admin makes a client.

Migration `0038` runs at startup and only adds two tables, so back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores them. There is no new config key, so to roll back nothing needs removing from the config. The `/v1/` routes exist only with `dashboard.url` set, as the dashboard does. Rolling back removes the clients and keys from use; they stay stored.

Migration `0039` runs at startup too. It adds a table, a sequence, two columns to `runs` (with a default, or NULL), two `CHECK` constraints (the inline `kind IN ('mr', 'api')` on the new `kind` column, and `runs_api_shape` on `runs`: an API review has no instance and no project) and indexes: `runs_api_client_idx` on `runs`, and four on the new table, among them the unique `api_reviews_idempotency_idx` (one Idempotency-Key once per client) and the partial `api_reviews_inputs_idx` (the reviews that still hold their files). It drops nothing. The previous release keeps running merge request reviews on the migrated database.

- **During a rolling upgrade, or after a rollback, the previous release meets API reviews it doesn't know.** It claims a queued one, finds no repository `''`, and supersedes it. It can't publish an API review that is reported. It lists API reviews in **Usage** under an empty repository. After a rollback, callers may see `superseded` reviews: they send their changes again.
- **Every limit of an API client holds.** A key past its client's requests per hour, and a client past its monthly token budget, get `429` ([Limits](setup/review-api.md#limits)). During a rolling upgrade or after a rollback, the previous release claims API reviews without the in-flight cap.

Migration `0040` runs at startup too. It adds four tables (`api_callbacks`, `api_callback_attempts`, `api_dismissals`, `api_review_events`) and two indexes (`api_callbacks_due_idx`, `api_review_events_run_idx`), dropping nothing. Back up Postgres first, as for any migration.

- **The pergent.sh pod needs egress to each client's callback URL.** It sends the callback itself, with a 10 second timeout, and follows no redirect. If your cluster limits what the pergent.sh pod may reach (a NetworkPolicy of your own, an egress proxy), allow the hosts admins give as callback URLs. The chart's NetworkPolicy covers the Job pods only. A callback that can't be sent is retried for 24 hours.
- **`/v1/` must be exposed for the callers,** on a host they reach, over https: [Exposing pergent.sh](setup/install.md#exposing-pergentsh). Nothing else of the dashboard needs to be public for them.
- **"Needs attention" has a new kind, `callback_failing`,** for an API client with 3 or more callbacks from the last 24 hours not delivered ([Dashboard](concepts/dashboard.md)). Admins see it; it clears when fewer are, or when the callback URL is emptied.
- **Metrics:** `pergent_api_reviews_total`, `pergent_api_tokens_total` and `pergent_api_callbacks_total`, labelled by `client` only, and an **API clients** row in the example Grafana dashboard ([Metrics](concepts/metrics.md)). The **Usage** page lists each client with its tenants.
- **Rolling back to the previous release stops the callbacks, the dismissals and the limits** with the rest of the API: it has no `/v1/` routes. Callbacks not yet sent are never sent, the results stay stored, and dismissals stay stored. API reviews the older release meets are superseded, as described above for migration `0039`: callers send their changes again.

**A repository can be asked to review deleted and renamed files.** The setting **Review deleted and renamed files** is off by default and per repository only: [Deleted and renamed files](concepts/deleted-files.md). Nothing changes after the upgrade until a maintainer or admin turns it on for a repository. It costs more tokens. It needs pergent v0.10.0 or newer, and an older image ignores it.

Migration `0041` runs at startup and only adds a nullable column, so back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores the column. **To roll back, first remove `repositories[].check_deleted` from the config, if you set it.** The previous release refuses a config key it doesn't know. A value set in the dashboard stays stored and does nothing.

- **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.10.0`,** which reads the setting. A config that sets its own `jobs.image` keeps the image it names, so set it to v0.10.0 or newer to use the setting.

## Upgrading to 0.16.0

**A failed review can be traced to its Job.** Admins see the Job and pod on the review page, a failed review keeps its clone log and the pod's state, and the failure line names the step that failed: [Troubleshooting a failed review](setup/troubleshooting.md).

**Admins can give an instance and a repository a monthly token quota.** Once it is used up, an automatic review waits until the first push after the 1st or until an admin starts it, and a review asked for by hand is refused: [Monthly token quota](concepts/token-quota.md). Nothing is limited after the upgrade, and nothing needs turning on.

Migrations `0036` and `0037` run at startup. They add columns (nullable, or with a default), a table and an index, dropping nothing, so back up Postgres first, as for any migration. The previous release keeps working on the migrated database and ignores the new columns and table.

- **To roll back, first remove `gitlab[].monthly_token_quota`, `github[].monthly_token_quota` and `repositories[].monthly_token_quota` from the config, if you set them.** The previous release refuses a config key it doesn't know.
- **Rolling back removes the quota.** A quota set in the dashboard stays stored but nothing checks it. During a rolling upgrade, replicas of the previous release also start reviews without the check. They don't start a change a quota held by themselves, but their **Start review** and a writer's `review` command can.
- **The tokens counted are those in [Usage](concepts/usage.md).** A Job with no result and a superseded review count as zero.

- **The chart's Role needs `list` on `events`.** Apply the new chart. Without it a failed review's pod state has no events, and pergent.sh logs a warning, once per run. Nothing else is affected. If you manage the Role yourself, add `apiGroups: [""]`, `resources: ["events"]`, `verbs: ["list"]` to the one in `jobsNamespace`.
- **New Jobs carry labels and annotations.** The Job, pod, Secret and ConfigMap of a review get `pergent.sh/instance`, `pergent.sh/project-id`, `pergent.sh/mr` and `pergent.sh/head`, and the annotations `pergent.sh/project` and `pergent.sh/mr-url`. Jobs already running keep what they have.
- **Failure texts change wording, and name the step.** For example `the clone failed (checkout exited with code 128)` or `the review couldn't start: no node could run it`. A comment changes the next time it is updated. A text that matched `OOMKilled` still does.
- **A pod that can't be scheduled, and a Job that makes no pod, now fail the review after 10 minutes,** not at the Job's deadline. Pods whose containers are starting are not affected. The image error rule is unchanged, at 5 minutes. These reviews are not retried: press **Re-run**.
- **`pergent_reviews_no_result_total` has a new `step` label:** `starting`, `clone`, `review`, `delivery`, `unknown`, or `other` for a failure before a Job existed. Totals are unchanged, and `sum without (step) (...)` gives the old count. A query that already sums the metric needs no change. A repository with only superseded runs no longer gets a zero series. Reviews from before the upgrade count as `other`. See [Metrics](concepts/metrics.md).
- **"Needs attention" has a new kind, `clone_failing`,** for a repository whose clone failed twice or more in 7 days.
- **Reviews from before the upgrade have no clone log or pod state.** Only new failures keep them.

## Upgrading to 0.15.0

**Review comments end with a short text.** By default it links to pergent.sh. An admin can change it on the admin **Settings** page: [The footer text](concepts/comment-layout.md#the-footer-text). Existing comments change the next time they are updated.

Migration `0034` runs at startup and only adds a table, so back up Postgres first, as for any migration. The previous release keeps working on the migrated database, and to roll back nothing needs removing from the config: there is no new config key. It ignores the table, so its comments have no footer text.

## Upgrading to 0.14.0

**Reviews can run on a model from a list.** An admin keeps the list on the admin **Settings** page, picks the default, and can give a repository a model of its own: [Models](concepts/models.md).

Migration `0033` runs at startup and only adds a table and columns, so back up Postgres first, as for any migration. The previous release keeps working on the migrated database.

- **Nothing changes for your reviews.** The LLM you have set becomes the first entry and the default, and every repository follows the default. A config file's `llm:` block shows as a read-only entry. The upgrade is not a model change, so no full reviews follow it.
- **`GET` and `PUT /api/admin/llm` are replaced by `/api/admin/models`.** Move any script that calls them. The routes are in [HTTP routes](reference/http-routes.md).
- **The CSV export has a new last column, `provider`.** The others keep their places. The metrics are unchanged.
- **A model from a new provider needs its address in `jobEgress.cidrs`.** See [Models](concepts/models.md#a-new-provider-needs-network-access).
- **The LLM is copied into the list once, at the migration.** If you roll back, change the LLM on the older release and upgrade again, that change doesn't reach the list.
- **To roll back, nothing needs removing from the config:** there is no new config key. The default entry is kept in the old LLM setting, so the previous release runs on the current default. It has no models per repository, so after a rollback every repository runs on that default.

## Upgrading to 0.13.0

**Admins can see where the model tokens went.** [Usage](concepts/usage.md) is new, on the admin **Usage** page, and the Skill results tab has a cost section for admins. Nothing new appears for other people, and nothing needs turning on; only the review page's token count changes for everyone (below).

Migration `0032` runs at startup and adds a table and a column, dropping nothing, so back up Postgres first, as for any migration. 0.12.0 keeps working on the migrated database: it ignores both.

- **The usage of earlier reviews is filled in after the upgrade, in the background.** pergent.sh serves at once and reads the stored results one page at a time, oldest first, so the Usage page fills up as it goes. Only a review that left a result is filled in. For a merged incremental review filled in this way, the tokens of the `impact` skill are left out, except in a `review failed` re-run that ran `impact` itself. A result that cannot be read is marked and not read again.
- **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.9.0`,** which reports cache and reasoning tokens. A config that sets its own `jobs.image` keeps the image it names.
- **Cache and reasoning counts need the pergent release that reports them.** A Job that runs an older pergent shows them as unknown, not as zero. Input and output tokens are there for every review that left a result.
- **The review page counts a `review failed` re-run once.** It showed the tokens of the skills the re-run kept a second time.
- **Prometheus metrics are new and off by default.** Nothing needs doing. To turn them on, set `metrics.enabled: true` in the chart (or `metrics_listen` in the config) and scrape the new `-metrics` Service inside the cluster: see [Metrics](concepts/metrics.md). To roll back with them on, first set `metrics.enabled: false` (or remove `metrics_listen` from your config): the previous release refuses a config key it doesn't know.

## Upgrading to 0.12.0

**Public repositories stop reviewing strangers' changes automatically.** [Trusted authors](concepts/trusted-authors.md) is new and on for public repositories by default: a change from an author without write access, and not on the repository's allowlist, waits until someone with write access starts its review. Private and internal repositories are unchanged. To keep reviewing every author on an instance, set it to **always off**: `trusted_authors_only: off` under the instance in the config, or the admin **Integrations** page for an instance added in the dashboard.

Migration `0031` runs at startup and adds a run state, a run trigger and nullable or defaulted columns, dropping nothing, so back up Postgres first, as for any migration. 0.11.x keeps working on the migrated database: it never starts a waiting run, and shows one as `unknown`.

- **To roll back, first remove `gitlab[].trusted_authors_only`, `github[].trusted_authors_only`, `repositories[].trusted_authors_only` and `repositories[].trusted_authors` from the config.** 0.11.x refuses a config key it doesn't know.
- **Add repository on GitLab** lists 50 repositories at a time with **Load more**, instead of reading every project first, and switching on a project the review bot reaches as Maintainer through a parent group or a share now works.

## Upgrading to 0.11.0

Nothing changes unless you turn a new setting on. Migrations `0029` and `0030` run at startup and add nullable or defaulted columns, dropping nothing, so back up Postgres first, as for any migration. 0.10.0 keeps working on the migrated database.

- **[Linked repositories](concepts/linked-repositories.md)** is new, and off by default. With it on and a link set, a change that touches a watched path also gets an impact check, for callers it would break in the linked repository. A repository's own skill named `impact` is unaffected while the feature is off.
- **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.8.0`,** which has the impact check. A config that sets its own `jobs.image` to an older image gets a `failed` impact check on every matching review, and no approval, until it moves.
- **To roll back, first remove `linked_repos` and `linked_repos_enabled` from the config.** 0.10.0 refuses a config key it doesn't know.

- A GitLab instance can now approve with its review bot, with `approve_with_review_bot: true` in place of `approve_token_env`, or **The review bot (one user)** in the dashboard's add form. See [Requirements](setup/install.md#-requirements) for what this gives up. Two tokens of one user are still refused without it.
- **To roll back, first remove `approve_with_review_bot` from the config.** 0.10.0 refuses a config key it doesn't know, so it would not start with it. An instance added in the dashboard this way stays stored, but 0.10.0 can't connect it, because it has no approve token.

## Upgrading to 0.10.0

This release changes how people sign in and what they can reach, and it changes the review comment. Local admins keep working, and everyone else now signs in with OIDC or a JWT from your proxy ([Sign-in](concepts/dashboard.md#sign-in)). The order for an install:

1. **Upgrade.** Back up Postgres first. Migrations `0027` and `0028` run at startup and add columns and rows, dropping nothing, and every session ends, so everyone signs in again.
2. **Sign in as a local admin** at `/admin/sign-in` (the page for local admins; `/sign-in` has no password form). Your local admins and their passwords are unchanged. If you only ever signed in with GitHub or GitLab you may not know the `admin` password: it was logged once, when the account was made, and may be gone. Set a new one from inside the pod with `admin reset-password` ([Lost password](concepts/dashboard.md#lost-password)) before you start.
3. **Set up sign-in** in the **Sign-in** section of the admin **Integrations** page, or `dashboard.sign_in` in the config file. This can't be done before the upgrade.
4. **Add people** with **Add user** on the admin **Users** page (an email, and the teams they should be on), or from the admin **Teams** page.

What is gone, and what changes:

- **Signing in with GitHub or GitLab, and the platform check, are gone.** Nothing asks the platform what a person may read any more: the team is the only limit. Someone on a broad team reads findings and logs of repositories they can't open on the platform ([Limits of the access check](concepts/dashboard.md#limits-of-the-access-check)). People who signed in with GitHub or GitLab have no way in: their accounts stay in the database, unused and hidden.
- **Every team loses its members**, because only those accounts could be members. Teams keep their names and repositories. A team's old role isn't carried over: a member has a role on the team now, `viewer` or `maintainer`, and an admin adds people again by email.
- **Roles.** An account is an `admin` or a `user`. There is no per-instance admin: an admin reaches every repository and every admin page.
- **The admin pages moved to `/admin/...`.** An API route for admins answers anyone else `404` instead of `403`. `GET /api/instances` is now `GET /api/sign-in-options`, and `GET /api/integrations` is removed.
- **`hidden` is gone from the answer to deleting a skill that is in use** (409 `the skill is in use`). Only admins delete skills, and admins see every repository, so the answer lists them all.
- **`oauth_client_id_env` and `oauth_client_secret_env` warn and are ignored.** An instance in the config that still names them loads, and pergent.sh logs a warning for each at start. A later release refuses them.
- **The chart** drops the OAuth comments from `values.yaml`; add `dashboard.sign_in` under `config` and the client secret to the Secret `existingSecret` names if you set sign-in in the config file.
- **To roll back to 0.9.0, first remove `dashboard.sign_in` and `repositories[].comment_layout` from the config.** 0.9.0 refuses a config key it does not know, so it would not start with them. The rows this release added (SSO accounts, team members, the sign-in settings) stay in the database and are not used.

The review comment and the reviews:

- **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.7.0`.** A review now reads the change's title and description, which pergent.sh hands to the Job; a stated intent never excuses a blocking problem. A config that sets its own `jobs.image` keeps the image it names, and an older image ignores the description. The comment layout does not depend on the image: pergent.sh draws the comment itself from the result the Job sends.
- **The default comment changes for every repository.** The model's summary is back at the top, the checks are grouped by area and open, and the confidence reason shows only when the score is below 5. Anything that reads the comment's Markdown will need to follow. The hidden findings block does not change, so the next review reads the same findings as before.
- **A run from before this release has no recorded layout.** If it is published again (a dismissal does that), its comment takes the new default shape.
- **[Comment layout](concepts/comment-layout.md)** is a new per-repository setting for the comment's shape, unset by default. A null value means the default layout.

## Also in 0.10.0

The migration adds one table, `webhook_deliveries`. Back up Postgres first, as for any migration.

- Reviews can use the change's title and description. pergent.sh passes them to every Job, read when the Job starts, as data the author wrote; verification runs never get them. Editing them starts no review. An image older than the pergent release that reads them ignores them, so reviews keep working as before until `jobs.image` moves to it.
- Review Jobs now limit their work volume to `jobs.work_size`, 20Gi by default. A repository whose checkout is larger fails its review until you raise it.
- On GitLab, a comment command is read back from GitLab before it is acted on, so each one costs one more API call.
- The chart now sets `callback_url` to its own Service unless `config.callback_url` is set, so Jobs post their results inside the cluster over plain HTTP instead of through `public_url`. To keep the old path, set `config.callback_url` to your `public_url`. In a mesh that requires mTLS, check first that Jobs can reach the Service.
- GitHub: sending the same delivery again from the App's **Recent Deliveries** is ignored once it was handled. A delivery answered 5xx can still be sent again. To review a change again, use `review` or **Re-run review**.

## Upgrading to 0.9.0

This release adds [Quiet reviews](concepts/quiet-reviews.md): a review that raises fewer nitpicks, posts no suggestion threads and writes a shorter comment, with everything that blocks unchanged. It is off until you turn it on, so a repository that doesn't is reviewed as before.

- **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.5.5`.** That release changes nothing in the comment unless the review is quiet. A config that sets its own `jobs.image` keeps the image it names. The shorter comment does not depend on it: pergent.sh draws the comment itself from the result the Job sends.
- **Migration `0025` runs at startup.** It adds three nullable columns (`quiet_reviews` on `dashboard_repos`, `repo_defaults` and `runs`). A null value means off, and 0.8.2 keeps working on the migrated database, so you can roll back.
- **To roll back, first remove `quiet_reviews` from the config.** 0.8.2 refuses a config key it does not know, so it would not start with `repositories[].quiet_reviews` in it. The dashboard's setting needs no change: 0.8.2 ignores the column.

## Upgrading to 0.8.2

There is no migration, and nothing to change in the config or the chart. 0.8.1 keeps working on the same database, so you can roll back. Reviews still run pergent v0.5.4.

The **Integrations** page now shows each instance's webhook URL, with a copy button. [`openapi.yaml`](../openapi.yaml) at the root of the repository describes the HTTP API ([HTTP routes](reference/http-routes.md)).

## Upgrading to 0.8.1

Reviews now run pergent v0.5.4 (the default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.5.4`). There is no migration, and nothing to change in the config or the chart. 0.8.0 keeps working on the same database, so you can roll back.

**One action: check your library skills.** pergent v0.5.4 fails a skill whose `paths` or `exclude` has a pattern with bad glob syntax or one that can never match a file, such as `api/` (a directory is `api/**`) or `api/[x`. Every review that uses such a skill ends as `failed`, with the error `skills_invalid`. Open each library skill and fix the pattern. The skill editor and an install or fetch from git now refuse to save one, and the refusal names the pattern. A skill in the repository's own folders with a bad pattern fails the run with `<path>: <problem>`, and the readiness scan shows it as a problem. With a `jobs.image` that pins an older pergent, the pattern is still accepted by the reviewer and matches nothing.

The comment and the inline threads look a little different, because pergent now makes everything the model wrote inert:

- Code blocks lose their syntax highlighting. A block pergent shows has no language after its fence.
- A code span that is glued to other text, such as a word right before the backtick, shows the backticks as they are.
- Check cells in the tables have no code formatting.
- A bare URL that holds `@`, `[`, `]` or `|` is no longer a link.
- An inline thread has a blank line after its title.

A review can also read the patches of the changed files. pergent writes each one to a temporary folder in the Job and tells the agent where the index is, so a run can look at another file's change. The patches come from the checkout the agent already reads, and a file the read rules deny is left out.

## Upgrading to 0.8.0

Nothing to change in the config or the chart. Migration `0024` runs at startup, and 0.7.1 keeps working on the migrated database, so you can roll back.

- The migration builds `runs_decided_idx`, and building it blocks writes to `runs`. On a large `runs` table, expect a slower start. A very large table could outlast the chart's startup probe, which allows 150 seconds. The pod would then restart and begin the build again, so on such a table build the index first, without blocking writes, with `CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_decided_idx ON runs (created_at) WHERE outcome <> ''`, the statement of the migration, which then has nothing to do. If that build fails it leaves an invalid index of the same name: drop it and run the statement again.
- The new **Skill results** tab has no numbers at first. They appear as changes merge or close ([Skill results](concepts/skill-results.md)).

## Upgrading to 0.7.1

Nothing to do. The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.5.3`, whose notes in the comment can't ping people or render model-written markdown. A thread told its finding was left out now says when the finding comes back, and an incremental review keeps at most 5 earlier left-out notes. The readiness scan no longer counts empty files as noise.

## Upgrading to 0.7.0

0.7.0 reviews only what a push changed, and tells each review what people rejected before. See [Incremental reviews](concepts/incremental-reviews.md) and [Learn from dismissals](concepts/learn-from-dismissals.md).

1. **Pushes are incremental by default**, also on repositories already running. Turn it off per repository with **Incremental reviews** in its Settings, or with `incremental_reviews: false` in the config, or change the default on the admin **Settings** page. The accepted cost: an edit that breaks an untouched file can go unnoticed until a full review (`@<bot> review`), and a team that rebases or amends gets no speed-up yet.
2. **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.5.2`.** A config that pins an older pergent keeps full reviews, because only pergent v0.5.2 and later report a version that allows it: v0.5.0 and v0.5.1 report 0.3.0. This is read from the image's tag (`v0.4.0`, also in front of a digest), so it holds even after running a newer pergent. An image pinned by digest alone to an older pergent can't be told apart, and neither can a tag that is not a plain version (`:prod`, `v0.4.0-fork`): turn **Incremental reviews** off first.
3. **The first push after the upgrade is a full review**, because the last result comes from an older pergent and has no skill hashes. Incremental reviews start with the next push.
4. **Reviews learn from dismissals by default**, also on repositories already running. See [Learn from dismissals](concepts/learn-from-dismissals.md). Turn it off per repository with **Learn from dismissals** in its Settings, or with `learn_from_dismissals: false` in the config, or change the default on the admin **Settings** page. Dismissals made before the upgrade count only when they were blocking: those always came from a maintainer. Older suggestion dismissals don't, because who made them wasn't stored. The feature needs pergent v0.5.0 or later in the Job; an older image ignores what it is given.
5. **Migrations `0020`, `0021`, `0022` and `0023` run at startup.** `0020` adds nullable columns and one `runs` column that is `NOT NULL DEFAULT false`. `0021` adds nullable columns. `0022` adds columns to `dismissals` that have a default, and an index, and marks the existing blocking dismissals as teaching. A step at startup then fills in the skill, file and title of dismissals from the last 90 days only, from the stored results; an older row, or one whose review has no stored result, never teaches. `0023` adds a column with a default to `inline_threads`. So 0.6.2 keeps working on a migrated database.
6. **To roll back to 0.6.2, first remove `incremental_reviews` and `learn_from_dismissals` from the config**, because 0.6.2 refuses unknown config keys, and let running reviews finish first: an incremental result is a partial one until 0.7.0 merges it, and 0.6.2 would publish it as a whole review. Results stored by 0.7.0 are complete, merged results.

## Upgrading to 0.6.2

0.6.2 limits who can use [commands](concepts/commands.md).

1. **Commands are now limited to the change's author and the repository's maintainers and owners**, also on repositories already running. Before, anyone with write access could re-run a review or dismiss a suggestion. To let anyone with write access use them, as before, turn the setting off per repository (**Only the author and maintainers use commands** in its Settings, or `commands_author_and_maintainers_only: false` in the config), or change the default on the admin **Settings** page.
2. **Migration `0019` runs at startup.** It adds nullable columns only, so 0.6.1 keeps working on a migrated database.
3. **A change's author with only read access**, for example someone opening a PR from a fork, can now re-run and dismiss suggestions in both modes, within the re-run caps.
4. **Refusals about who may now write `command_refused` audit entries** in both modes.
5. **To roll back to 0.6.1, first remove `commands_author_and_maintainers_only` from the config**, because 0.6.1 refuses unknown config keys. Values saved under 0.6.2 stay in the database across a rollback and come back on re-upgrade.

## Upgrading to 0.6.1

0.6.1 fixes the timeout default and how the admin **Settings** page follows the config.

1. **The default `jobs.timeout` is 30 minutes** (it was 10). Each run may take 40 steps since 0.5.4, and 10 minutes was too short for large reviews. A config that sets `jobs.timeout` keeps its value. pergent.sh now logs a warning at startup when a timeout in the config file allows less than 30 seconds a step (timeouts set in the dashboard are not checked; see 2).
2. **The admin Settings page saved before 0.6.1 pins every default.** That includes the old 10-minute timeout. Open the admin **Settings** page: a default saved there shows "Saved here; the config says …". Click **Use config value** on the ones that should follow the config, then save. Saving once lets every default equal to the config's value follow it again; **Use config value** is needed only where the saved value differs, such as the old 600-second timeout.
3. **Migration `0018` runs at startup.** It adds one column with a default, so 0.6.0 keeps working on a migrated database.

## Upgrading to 0.6.0

0.6.0 posts each finding as a thread on its lines. See [Inline findings](concepts/inline-findings.md).

1. **Migration `0017` runs at startup.** It adds a table and nullable or defaulted columns only, so 0.5.4 keeps working on a migrated database.
2. **Inline findings are on by default.** Turn them off per repository with **Inline findings** in its Settings, or with `inline_findings: false` in the config, to keep the single comment.
3. **GitHub: give the review App Pull requests Read and write and subscribe it to Pull request review comment.** Without the permission, findings stay in the comment. Without the event, in-thread dismissals are not received. Each installation's owner has to accept the new permission.
4. **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.4.0`.** A config that sets its own `jobs.image` keeps the image it names.
5. **To roll back to 0.5.4, first remove `inline_findings` from the config.** 0.5.4 refuses unknown config keys and won't start with it. Threads already posted stay on the platform.

## Upgrading to 0.5.4

0.5.4 makes the step limit of a review configurable per repository.

1. **The default step limit rises from 20 to 40.** Set it with `jobs.max_turns` in the config, or per repository with `repositories[].max_turns` or **Max steps** in the repository's Settings, 5 to 200. A review that hits the step limit now says where to raise it.
2. **Migration `0016` runs at startup.** It adds nullable columns only, so 0.5.3 keeps working on a migrated database.
3. **`jobs.timeout` stays 10 minutes.** It bounds the whole review, so a repository that raises `max_turns` may also need a higher `job_timeout`.
4. **To roll back to 0.5.3, first remove `jobs.max_turns` and `repositories[].max_turns` from the config.** 0.5.3 refuses unknown config keys and won't start with them.

## Upgrading to 0.5.3

0.5.3 moves to pergent v0.3.0 and its comment layout. There is no migration.

1. **The review comment looks different.** It starts with the verdict and the confidence score, then lists the findings, blocking first. Checks and files are collapsed at the bottom.
   - Each finding links to its lines at the reviewed commit.
   - Each finding carries its own dismiss command, ``Not a real problem? Reply `@<bot> dismiss <id> <reason>` ``.
   - The footer shows ``Run again: `@<bot> review` `` and the pergent version.
2. **pergent.sh draws the comment itself** from the Job's result, for every completed review, instead of posting the comment the Job wrote.
   - A config whose `jobs.image` pins an older pergent still gets the new layout.
   - The confidence score and suggested changes show only when that image is v0.2.0 or newer.
   - A failed batch shows its error message, but no longer the last lines of opencode's error output; those stay in the Job's log.
3. **The default `jobs.image` is `ghcr.io/gopaytech/pergent:v0.3.0`.**
   - Before v0.3.0, batches that started at the same moment in a new Job could crash: opencode exited before the model's first step, and the batch showed as "Review failed".
   - A config that sets its own `jobs.image` keeps the image it names. Point it at v0.3.0 to get the fix.

## Upgrading to 0.5.2

0.5.2 changes only the default `jobs.image`, to `ghcr.io/gopaytech/pergent:v0.2.0`. With that image, a read outside the repository no longer ends the review without an answer. There is no migration.

## Upgrading to 0.5.1

0.5.1 changes only the default `jobs.image`, to `ghcr.io/gopaytech/pergent:v0.1.3`. That image ships ripgrep, so the model's file search (glob and grep) works in review Jobs; with v0.1.2 every search failed and reviews fell back to reading files one by one. A config that sets its own `jobs.image` keeps using the image it names: point it at v0.1.3 or newer. There is no migration.

## Upgrading to 0.5.0

0.5.0 adds the [readiness scan](concepts/dashboard.md#readiness-scan). Nothing is removed, but these things change:

1. **Migration `0015` runs at startup.** It adds the `readiness_scans` table. Back up PostgreSQL first and keep the backup: 0.4.0 does not know the new table.
2. **`/readiness-scans/` must be reachable by the Jobs**, like `/runs/` ([Exposing pergent.sh](setup/install.md#exposing-pergentsh)). A scan Job that can't post its result ends as `the scan took longer than 5 minutes` or `the scan Job ended without a result`. The scan Jobs use the NetworkPolicy the chart already makes for review Jobs, so there is no new chart value; the clone needs the GitLab or GitHub address in `jobEgress.cidrs`, as a review does.
3. **Scans need the dashboard** (`dashboard.url`) and the `PERGENT_SH_IMAGE` variable the chart sets. Without the dashboard no scan runs.
4. **Every repository that is switched on is scanned once after the upgrade**, if it was never scanned: oldest first, 2 at a time, starting before the first reconcile. These scans are not in the audit log. Expect new "Needs attention" items for repositories that lack project context or skill coverage.
5. **Optional:** to let the scan read classic branch protection on GitHub, give the review App **Administration: Read-only** ([Create the review App](setup/github.md#1-create-the-review-app)). Nothing breaks without it.

## Upgrading to 0.4.0

0.4.0 adds `linux/arm64` images; nothing else changes and there is no migration. The default `jobs.image` is now `ghcr.io/gopaytech/pergent:v0.1.2`, which is also built for both platforms. A config that sets its own `jobs.image` keeps using the image it names: to run review Jobs on arm64 nodes, point it at pergent v0.1.2 or newer (v0.1.1 and older are amd64 only).

## Upgrading to 0.3.0

0.3.0 moves the skill library from the chart into the database and the dashboard. These changes break an install of 0.2.0 until you act:

1. **The chart's `skills:` value is gone**, with its ConfigMap and volume. A values file that still sets it fails to render: `skills was removed: skills live in the dashboard (see the README, "Skills and instructions")`.
2. **`skills_dir` is gone from the config.** A config that still has it is refused at startup: `skills_dir was removed: skills live in the dashboard (see the README, "Skills and instructions")`. Nothing is imported: the new library starts empty.
3. **A repository with no `skills` setting now uses the default skill list**, not every skill. The default list starts empty. A repository whose `skills` is `[]` in the config is refused at startup (leave the key out for the default list; a list names at least one skill).
4. **With no skills, there is no review.** A repository that has no skill in its `.pergent/skills` folder and none turned on, and whose list (or the default list) names no library skill, is skipped: no Job, no comment, no status ([No skills, no review](concepts/skills.md#no-skills-no-review)). Until the library has skills and the default list (or the repository) names one, that is every repository without `.pergent/skills`.
5. **Migration `0014` runs at startup.** It adds the library, the default skill list and the new run columns, and lets a run be `skipped`. Back up PostgreSQL first and keep the backup: 0.2.0 does not know the new tables.
6. **Skill fetch Jobs** read public URLs. The chart passes `PERGENT_SH_IMAGE` for them (set it to the pergent.sh image if you do not use the chart). `/skill-fetches/` must be reachable by the Jobs like `/runs/`, and the host of a URL must be inside `jobEgress.cidrs` ([Exposing pergent.sh](setup/install.md#exposing-pergentsh), [Installing from git](concepts/skills.md#installing-from-git)). Without the dashboard (`dashboard.url`) there is no skill fetching.

To upgrade:

1. Before you upgrade, save the text of every skill in your old `skills:` value, and note which repositories listed `skills`.
2. Remove `skills:` from your values and `skills_dir` from your config, and upgrade.
3. Sign in as an admin. Create the skills again with **New skill** on **Skills**, or install them from git ([Installing from git](concepts/skills.md#installing-from-git)), tick **Add to default skills** for the ones every repository should run, and set a repository's own list under its **Settings** where it had one. The overview's setup checklist shows what is left.
