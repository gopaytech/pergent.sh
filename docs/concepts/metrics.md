# Metrics

pergent.sh can serve Prometheus metrics for the tokens, reviews and findings on the [Usage](usage.md) page, for the reviews, tokens and callbacks of [API clients](../setup/review-api.md), and for the fallbacks of [review models](models.md#fallback). They're off by default.

## Turn them on

With the chart, set `metrics.enabled: true`. Without it, set `metrics_listen` in the config.

This starts a second server that answers `GET /metrics` and nothing else. The main port never serves it.

**Keep it inside the cluster.** The port has no sign-in, and it names repositories, skills and models. Never route it through `public_url` or an Ingress.

The chart adds its own `ClusterIP` Service on port 9090, named like the main one plus `-metrics`. A `service.type: LoadBalancer` on the main Service never carries it.

With one replica, point Prometheus at `http://<that Service>.<namespace>.svc:9090/metrics`, or set `metrics.serviceMonitor.enabled: true` (needs the Prometheus Operator's CRDs). With more, that address is not enough: see [Several pods](#several-pods). `metrics.serviceMonitor.interval` is 60s by default, and `metrics.serviceMonitor.labels` adds the labels your Prometheus selects by.

## Metrics

| Metric | Type | Labels | Counts |
| --- | --- | --- | --- |
| `pergent_tokens_total` | counter | `platform_instance`, `repository`, `skill`, `model`, `kind` | Tokens. `kind` is `input`, `output`, `reasoning`, `cache_read` or `cache_write`. |
| `pergent_reviews_total` | counter | `platform_instance`, `repository`, `trigger`, `incremental` | Reviews that left a result. `trigger` is `push`, `start`, `rerun` or `rerun_failed`. |
| `pergent_reviews_no_result_total` | counter | `platform_instance`, `repository`, `step` | Reviews that failed before leaving a result. `step` is where: `starting`, `clone`, `review`, `delivery`, `unknown`, or `other` for a failure before a Job existed, and for any review that failed before the label existed. `sum without (step)` is the count before the label. |
| `pergent_reviews_superseded_total` | counter | `platform_instance`, `repository` | Reviews stopped by a newer push. |
| `pergent_skill_runs_total` | counter | `platform_instance`, `repository`, `skill`, `verdict` | Skill runs. `verdict` is `no_blocking_issues`, `has_blocking_issues`, `failed` or `(other)`. |
| `pergent_findings_total` | counter | `platform_instance`, `repository`, `skill`, `severity` | Findings. `severity` is `blocking` or `suggestion`. |
| `pergent_findings_dismissed` | gauge | `platform_instance`, `repository`, `skill` | Findings dismissed right now. Graph it as it is, without `rate()`. |
| `pergent_api_reviews_total` | counter | `client`, `result` | API reviews that finished. `result` is `no_blocking`, `blocking`, `nothing_reviewed`, `failed`, `superseded` or `(other)`. A review still queued or running is not counted. |
| `pergent_api_tokens_total` | counter | `client`, `kind` | Tokens used by API reviews. `kind` is `input`, `output`, `reasoning`, `cache_read` or `cache_write`. |
| `pergent_api_callbacks_total` | counter | `client`, `outcome` | Callbacks to API clients. `outcome` is `delivered`, `gave_up` or `failed_attempt`: the first two count callbacks, `failed_attempt` counts tries that failed. A callback given up because the client's callback URL was emptied is in neither `gave_up` nor `failed_attempt`. |
| `pergent_model_fallback_total` | counter | `from_model`, `to_model`, `class`, `source` | Review attempts dropped for the next entry of their review models. `from_model` is the entry dropped and `to_model` the entry of the next attempt, or `none` when the next attempt used no entry. `class` is `quota`, `billing` or `auth`, and `source` is the dropped entry's, `global` or `team`. |
| `pergent_model_entry_exhausted` | gauge | `model`, `source`, `class` | Entries that reviews skip right now because of a [mark](models.md#marks): 1 per entry. The series goes when the mark ends or is cleared. Graph it as it is, without `rate()`. |
| `pergent_security_scans_total` | counter | `platform_instance`, `repository`, `status`, `scope` | Security scans that ended. `status` is `complete`, `partial`, `failed` or `(other)`. `scope` is `full` (no categories picked) or `scoped` (some categories picked), or `(other)`. A queued or running scan is not counted. A scan's tokens are in `pergent_tokens_total` with `skill="security-scan"`. |
| `pergent_security_findings_open` | gauge | `platform_instance`, `repository`, `severity` | Open security findings. `severity` is `critical`, `high`, `medium`, `low` or `(other)`. A dismissed or fixed finding lowers it. Graph it as it is, without `rate()`. |
| `pergent_missed_pushes_total` | counter | `platform_instance` | Reviews queued by the 10-minute check for a push that no webhook reported. A rise means webhooks are being lost: check the webhook in the platform and the network path to `public_url`. |
| `pergent_sh_engine_leader` | gauge | none | 1 on the pod that runs the engine (the leader), 0 on the others. Only the leader exports the other metrics. |

Values are read from the database at each scrape, so they survive a restart and include earlier reviews. Only `pergent_sh_engine_leader` is about the pod itself.

**Dropped attempts.** An attempt dropped for the next entry of its review models is not a review: the attempt after it is. So it is left out of `pergent_reviews_total`, `pergent_reviews_no_result_total` and `pergent_skill_runs_total`, and a fallback never raises the failure rate. Its tokens were spent, so `pergent_tokens_total` keeps them. `pergent_model_fallback_total` counts it.

## Several pods

With [several replicas](high-availability.md), Prometheus must scrape every pod. The address of the Service reaches only one of the pods at each scrape, so use the ServiceMonitor, or a discovery of the pods or the endpoints of the `-metrics` Service (`kubernetes_sd_configs`).

The leader exports everything, and the others export only `pergent_sh_engine_leader`, at 0. Each pod that leads has series of its own, with the same totals from the database. So a plain query can count too much:

- **`increase()` and `rate()`,** when a pod leads, stops leading and leads again. Its series has a gap, and `increase()` ignores the gap. What was counted in the gap is then in the series of both leaders, and a `sum` counts it twice.
- **`sum`,** after a lost lease. Two pods can export everything until the work of the old leader has ended.

Join the pods with `max` first:

```
sum by (repository) (increase(max without (pod, instance, node, pod_template_hash) (pergent_tokens_total{repository!="(switched off)"})[1d:1m]))
```

`without` keeps the labels of the metric, such as `repository` and `model`. Put every label in it that differs between your pods. A label that your Prometheus does not set does no harm. `1m` is the default scrape interval of the chart.

## Reading the labels

**`platform_instance`** is the GitLab or GitHub instance's name in pergent.sh. It isn't called `instance` because Prometheus sets that label to the scrape address.

**Tokens** add up like the Usage page: a total is all 5 kinds: `input`, `cache_read`, `cache_write`, `output` and `reasoning`. The `reasoning`, `cache_read` and `cache_write` series are absent until a Job runs a pergent that reports them, or a [knowledge base](knowledge-base.md) lookup uses such tokens. Absent means unknown; there's no zero standing in for it.

**`model`** is the model name alone, with no provider. The same name from two providers is one series. The [Usage](usage.md) page and its CSV show the provider.

**`repository`** is named only while the repository is switched on. Otherwise it's `(switched off)`.

**`skill`** is named only if the library or a switched-on repository's skill list names it, or it's the fixed `impact` check, `security-scan` or `knowledge-lookup`. The last one is the tokens of the [knowledge base](knowledge-base.md#tokens-quotas-and-limits) lookups. It has the Tests on a repository, and not the Tests of a source, which have no repository. Anything else, including skills from a repository's `.pergent/skills` folder, is `(other)`.

**`client`** (the three `pergent_api_` metrics) is the API client's name, which only an admin makes. It is the only label they have: a tenant, subject, key or review is never one, and the API metrics carry no `repository`, `skill` or `model`. Removing a client removes its series. A client's tokens add up as on the [Usage](usage.md) page, and the `reasoning`, `cache_read` and `cache_write` series are absent for a client until one of its reviews reports them.

**`from_model`, `to_model` and `model`** (the two `pergent_model_` metrics) are entry names, which only an admin or a team maintainer writes. A fallback keeps the entry's name from the time of the attempt; a marked entry that was removed since is `(removed)`. An empty name is `(none)`, and a class or source pergent.sh doesn't know is `(other)`. A key or key ID is never a label. These two metrics have no `repository` or `platform_instance` label.

No merge request number, title, finding text or other text a person wrote is ever a label.

## Watch out for `(switched off)`

Switching a repository off moves its whole lifetime count to `(switched off)`. Prometheus reads that as one huge burst of new usage, and as a false reset when you switch it back on. Renaming a repository on the platform does the same.

Leave it out of `rate()` and `increase()` panels and alerts:

```
rate(pergent_tokens_total{repository!="(switched off)"}[5m])
```

## Grafana dashboard

[`docs/grafana/pergent-sh.json`](../grafana/pergent-sh.json) is an example dashboard in seven rows: Overview, Reviews, Tokens, Skills and findings, **API clients** (API reviews by result, API tokens by client, API callbacks by outcome), the row `Model chains` (fallbacks by class, entries skipped now) and **Security scans** (scans by status, open findings by severity, scan tokens by kind). In Grafana, open **Dashboards**, then **New**, then **Import**, and pick your Prometheus data source at the top. The Instance, Repository, Skill and Model filters fill in from the metrics. They do not apply to the API clients row, whose metrics have a `client` label and none of those, or to the `Model chains` row.

Its other panels leave out `(switched off)`. Reviews are rare next to a scrape, so its charts show bars of at least an hour.

Its queries join the pods, so several replicas do not make its totals too high: see [Several pods](#several-pods). They leave out the labels `pod`, `instance`, `node` and `pod_template_hash`. If your Prometheus gives the pods other labels of their own, such as `kubernetes_pod_name`, add them to `without` in every query.

Two installs of pergent.sh in one Prometheus must differ in another label, such as `namespace` or `job`. The ServiceMonitor sets both. If only `instance` differs, the queries take the two installs for pods of one, and the totals are too low.

The queries read one value per minute. With a shorter `metrics.serviceMonitor.interval` they still work.

A series only exists from its first count, so `increase()` can't see the count that created it: the first review of a new repository, skill or model is missing from the charts. Totals on the [Usage](usage.md) page include it.

Metrics hold tokens, not prices, so the dashboard shows no cost.

## Scrape errors

- `500` with an empty body: the database couldn't be read. The error goes to the log.
- `503` with an empty body: another scrape is still running. One runs at a time.
