# Agent Substrate backend for agent Jobs

Date: 2026-12-11. Status: approved by the owner on 2026-12-12, after 2 rounds of grilling.
Changed by the owner on 2026-12-13: Substrate is set up and turned on in the dashboard only. It adds
no Helm value and no config key.
Substrate version this design was checked against: v1.0.1 (`api/ateapi/v1/ateapi.proto`).

## 1. Why

Today every review and security scan runs as a `batch/v1` Job. The model key and the
result token are env vars in that pod, and the docs say the agent can read them
(`docs/concepts/job-isolation.md`). Egress is a NetworkPolicy by CIDR.

[Agent Substrate](https://github.com/agent-substrate/substrate) runs each task as an
**actor** in a gVisor or microVM sandbox. Its egress gateway allows traffic by
hostname and **injects credentials into outbound requests**, so a secret never enters
the sandbox. The owner already runs Substrate. pergent.sh only needs to be a client.

Goal: an optional backend that runs the Jobs that hold the model key as Substrate
actors, so the model key, the git token and the result token never reach the agent.
Each repository picks its backend, so a team can move one repository at a time.

## 2. Goals, non-goals, anti-goals

**Goals**

- **Run on: Jobs | Substrate**, chosen per repository by its maintainers and per API
  client by an admin. Jobs is the default and nothing changes for it.
- An admin sets up Substrate and turns it on in **Global settings**, with no deploy
  (§6.6). It adds no Helm value and no config key.
- On `substrate`, these run as actors: the **review** (webhook review, API review,
  multi-review reviewers and judge) and the **security scan**.
- No secret in a template, in actor env, in the bundle the actor downloads, or in
  anything the agent can read.

**Non-goals**

- Installing or operating Substrate. The chart never installs it.
- Moving the readiness scan, graph build or skill fetch. They hold no model key and
  run no agent; they stay Jobs on both backends.
- Using Substrate's suspend, resume or golden snapshots for density. A review is short
  and busy, so they give nothing here.
- Substrate in another cluster than pergent.sh (§6.6).
- Live logs while an actor runs (see §7).
- A config-file backend switch, a team-level setting or an admin default backend.
  A repository runs on Jobs until its maintainers pick Substrate.

**Anti-goals (a failure even if it works)**

- **A false pass.** Substrate has no succeeded state and no exit code. A pass comes
  only from the existing one-time-token result callback, as today.
- **A leaked token.** A secret in template env is stored in Substrate's database and in
  snapshots. Never put one there.
- **Work names in the public repo.** No cluster, company or environment name in code,
  docs, tests or commits.

## 3. Approaches

| | On Substrate | Stays a Job | Trade-off |
|---|---|---|---|
| **A. Agent Jobs (picked)** | review, security scan | readiness scan, graph, fetch | Every Job that holds the model key gets the sandbox and credential injection. The rest gain little |
| B. All 5 kinds | everything | nothing | One run path, but 3 more kinds to port for little security gain |
| C. Security scan only | security scan | the other 4 | Smallest step, but reviews still carry the model key in pod env |

The owner picked A. During research the scope narrowed from "3 agent Jobs" to 2: the
readiness scan runs no model and gets no model key (`internal/kube/scan.go:27`), so it
stays a Job with graph and fetch.

## 4. Constraints from Substrate (v1.0.1)

| Fact | Effect on the design |
|---|---|
| API is gRPC only, `service Control`, at `api.ate-system.svc:443` | pergent.sh adds a gRPC client |
| Go module `go.ate.dev/substrate` needs Go 1.27; pergent.sh is on 1.24.8 | Generate our own stubs from the pinned proto (§6.1) |
| In-cluster auth: projected ServiceAccount token, audience `api.ate-system.svc`, as a bearer token. Server cert is signed by ClusterTrustBundle signer `servicedns.podcert.ate.dev/identity`. The namespace needs label `ate.dev/api-access=true`. The caller needs the atespace editor role | The chart always mounts the token; pergent.sh reads the CA from the cluster (§6.6) |
| `ActorTemplate` is immutable, created by any atespace editor, image pinned by digest, env is literal values only, limits are CPU and memory | pergent.sh creates templates itself, named by a hash of their content |
| An actor has no env, args or labels. It can read only its `NAME`, `ATESPACE` and `UID` from a `systemInfo` volume | The actor fetches its inputs from pergent.sh (§5) |
| `MintActorJwt` is callable by the egress gateway only | pergent.sh does not use actor JWTs; it keeps its own per-run token |
| One `EgressPolicy` per actor, deny by default, hostname rules. A rule can replace a header with `prefix` + a Secret value, `ate-secret://k8s.io/default/<ns>/<secret>/<key>`. No base64 transform. The Secret namespace must be granted to the atespace by the operator | Per-run Secrets stay in the Jobs namespace (§6.3) |
| HTTPS through the gateway needs the actor to trust the gateway CA (`systemInfo.trustBundle`, name `egress-mitm.ate.dev`) | The template projects it and points git, Go and node at it |
| States: resuming, running, suspending, suspended, crashed, deleting, reverting. No exit code. No watch RPC. No TTL or deadline | pergent.sh polls `GetActor`, keeps its own deadline and deletes the actor |
| An app exit may leave the actor `RUNNING` (docs and code disagree). A gVisor OOM is reported as crashed only with PSI on | The actor reports its own exit; the deadline catches the rest |
| No log API. Logs go to the worker pod | The actor posts its log tail to pergent.sh |
| `ResumeActor` returns `RESOURCE_EXHAUSTED` when no worker is free; no queue | The run is postponed, not failed (§7), as a pending Job waits today |
| A template builds a golden actor with a MEMORY snapshot by default, and later actors restore it | Every template disables golden snapshots (§6.4); a restored process would never fetch its own bundle |
| Egress policy changes reach the gateway after a cache TTL, 10 s by default; `UpdateActorEgressPolicy` replaces the whole rule list | The git rule is removed after checkout, then the actor waits out the TTL (§5) |

## 5. How a run works on Substrate

```text
engine dispatch (unchanged up to Launch)
  AgentRunner.Launch(params, secrets)            -- substrate.Runner
    write the per-run objects in the Jobs namespace (§6.3)
    ensure template pergent-review-<hash>        (create, AlreadyExists is fine)
    CreateActor <name>                           (starts suspended)
    CreateActorEgressPolicy default              (hostname rules + injections)
    ResumeActor <name>
actor: pergent actor-run --base-url=<callback_url>
    read NAME from systemInfo
    GET  /actors/<name>/bundle      Authorization: Bearer placeholder  -> gateway swaps in result token
    write /in files, the import stream, the graph, reviewer results
    run the checkout step (review only), POST /actors/<name>/status {step: checkout, ...}
      pergent.sh removes the git rule (UpdateActorEgressPolicy), answers {wait_seconds}
      actor waits wait_seconds, so the git token is gone before the agent starts
    run the review or scan, the same pergent command the Job runs today
    POST /runs/<id>/result          (unchanged; the only pass signal)
    POST /actors/<name>/status {step, exit_code, log_tail}
engine watch (unchanged loop)
  AgentRunner.Inspect -> GetActor + last status + deadline -> Observation
  AgentRunner.Delete  -> DeleteActor + delete bundle Secret
```

Secret values the actor uses are placeholders. The egress gateway replaces them on the
way out:

| Placeholder in the actor | Host rule | Injected header |
|---|---|---|
| `PERGENT_RESULT_TOKEN` | pergent.sh `callback_url` host | `Authorization: Bearer <result-token>` |
| `GIT_TOKEN` (review only) | git host, and each linked repo host | `Authorization: Basic <base64(user:token)>`, stored pre-encoded as key `git-basic` |
| `OPENCODE_API_KEY` | the model's `base_url` host | provider `anthropic` with no `base_url`: `x-api-key: <key>`; `anthropic` with a `base_url` and every other provider: `Authorization: Bearer <key>` (with a `base_url` pergent always uses the OpenAI-compatible client) |

**The git rule lives only for the checkout**, as the git token lives only in the checkout
init container today (`docs/concepts/job-isolation.md`). The checkout status call removes it
before the agent runs. If the update fails, pergent.sh deletes the actor and the run fails:
it never lets the agent run with the git rule in place.

A Job that gets no model key today (a judge with `--no-judge`) gets no model rule. A
security scan gets no git rule, as today. A provider is never refused for its header:
a provider that wants another header fails its model call with an auth error, and the
key still never enters the actor. An actor never gets proxy variables; the gateway is
its only way out, so `security.proxy` applies only to scans that run as Jobs.

## 6. Parts

### 6.1 `internal/substrate` (new): the client

- Stubs generated from `ateapi.proto` at tag v1.0.1, only the RPCs used:
  `CreateActorTemplate`, `GetActorTemplate`, `CreateActor`, `GetActor`, `ListActors`,
  `ResumeActor`, `DeleteActor`, `CreateActorEgressPolicy`, `GetActorEgressPolicy`,
  `UpdateActorEgressPolicy`. The proto file is copied with its Apache-2.0
  header and the tag noted. This adds `google.golang.org/grpc`.
- Auth: reads the projected token file on every call (it rotates) and trusts only the
  CA it reads from the cluster (§6.6).
- `Runner` implements `AgentRunner` (§6.2).

### 6.2 `AgentRunner` interface in `internal/engine`

The engine keeps `Launcher *kube.Launcher` for scan, graph and fetch. Review and
security calls go through a new interface. `*kube.Launcher` satisfies it unchanged.

```go
type AgentRunner interface {
    Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error
    LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error
    Inspect(ctx context.Context, name string, now time.Time) (kube.Observation, error)
    Delete(ctx context.Context, name string) error
    DeleteFiles(ctx context.Context, name string) error
    Logs(ctx context.Context, name string, keepBytes int) (string, error)
    CheckoutLog(ctx context.Context, name string, keepBytes int) (string, error)
    PodState(ctx context.Context, name string) (text string, eventsForbidden bool, err error)
    JobSecrets(ctx context.Context, name string) (kube.Secrets, error)
    LinkedClones(ctx context.Context, name string) ([]kube.LinkedClone, error)
    CheckoutRepoURL(ctx context.Context, name string) (string, error)
    SecurityFailure(ctx context.Context, name string) (string, error)
}
```

`dispatch.go` checks `apierrors.IsAlreadyExists` on a launch error. Both runners return
an error that wraps a new `kube.ErrAlreadyExists`, and dispatch checks that instead.

**Which runner a run uses is stored with it.** A migration adds `runner text not null
default 'kubernetes'` to the runs, review members and security scans tables. Dispatch
writes the backend it resolved (§6.8) at launch. Watch, logs and delete pick the runner
by the stored value, so changing a setting or the admin switch never strands a run in
flight. A judge and its reviewers always use their run's backend.

### 6.3 Per-run objects, in the Jobs namespace

The same 3 objects a review Job gets today, built by the existing `BuildSecret`,
`BuildConfigMap` and `BuildFilesSecret`: the credential Secret (plus key `git-basic` and
annotation `pergent.sh/deadline`, launch time + `kube.Deadline`), the inputs ConfigMap,
and for an API review the files Secret. Kept apart, so a large API review stays under
the 1 MiB limit per object as today. A security scan gets its credential Secret and its
prior-state object, as its Job does. Only the credential Secret is referenced by the
egress policy. No owner reference; `Delete` removes them, and a sweep deletes any with
the managed-by label and no live run.

`BuildSecret` names stay as today, so `ate-secret://` URIs read
`ate-secret://k8s.io/default/<jobs.namespace>/<name>-secrets/<key>`.

They live in `jobs.namespace`, where the same Secrets of a Job live today, so the chart's
Role already covers them. The operator grants that namespace to the atespace. The install
guide already keeps it apart from pergent.sh's own namespace, which holds the database
password and the secretbox key. When both are the same namespace, Substrate can't be
turned on, so a grant can never reach those two.

### 6.4 Templates

One template per (kind, image digest, CPU and memory limits). Name:
`pergent-<review|security>-<first 10 hex of sha256 of the template spec>`. Create, and
treat `ALREADY_EXISTS` as success. Spec:

- image: the configured image, which must have the form `repo:vX.Y.Z@sha256:<digest>`.
  The tag keeps the existing `imageGate` version check working; the digest is what
  Substrate requires. The default images of each pergent.sh release carry their digest,
  so an install on the default images has nothing to set. It is checked when the admin
  turns Substrate on and at each launch, never at startup;
- command: `pergent actor-run --base-url=<callback_url>`;
- env, literal only: the placeholders of §5, and `SSL_CERT_FILE`, `GIT_SSL_CAINFO`,
  `NODE_EXTRA_CA_CERTS` pointing at the projected gateway CA;
- `systemInfo` volumes: `actorMetadata` NAME at `/run/pergent/actor/actor-name`, and
  the trust bundles `egress-mitm.ate.dev` and `system-roots.ate.dev` at
  `/run/pergent/certs/ca.pem` (planner's call: the public roots too, so a host that
  is ever passed through unchanged still verifies);
- golden snapshots disabled (`GOLDEN_SNAPSHOT_MODE_DISABLED`): each actor starts a new
  process. This matches the non-goal and needs no snapshot store for these templates;
- limits: the run's resource limits. Per-repo memory sizes make a new template the
  first time a size is used.

### 6.5 New endpoints in pergent.sh

Both take `Authorization: Bearer <result-token>` (injected) and look the run up by job
name. The bundle is refused once the run is no longer running. Status is accepted until
the actor is deleted, so a passing run still stores its final exit code and log tail
after its result moved it to `reported`. If the run's job name is not recorded yet, the
bundle answers 409 and `actor-run` retries for up to 60 s.

- `GET /actors/{name}/bundle`: JSON with kind, args, non-secret env, and the files
  (`/in/*`, the import stream, the code graph, the reviewer results for a judge). It
  never contains a secret value; a test pins that.
- `POST /actors/{name}/status`: `{step, exit_code, log_tail}`. Stored in a new table
  `actor_status (name, step, exit_code, log_tail, updated_at)`, `log_tail` capped as
  the Job log is today. It never sets a verdict.

### 6.6 Settings in the dashboard

Everything is on **Global settings**, card **Substrate**, admin only, stored in
`repo_defaults`:

| Field | Default | Meaning |
|---|---|---|
| **Atespace** | none, required | the atespace pergent.sh is editor of. One pergent.sh install per atespace: the sweep deletes any `pergent-*` actor in it that has no open run |
| **Address** | `api.ate-system.svc:443` | the Substrate API |
| **Callback URL** | `callback_url` | the pergent.sh URL actors call; its scheme picks an `http` or `https` egress rule |
| **Worker labels** | none | a map of labels, passed to `CreateActor` as `match_labels` |
| **Turn on Substrate** | off | the install switch (§6.8) |

The card also shows the Jobs namespace as read-only text, because the operator grants it
to the atespace.

**The switch refuses to turn on** and lists every reason when: a required field is empty or
a value does not parse; `jobs.image` or `jobs.security_image` is not
`repo:vX.Y.Z@sha256:<digest>` or is older than v0.16.0 (the first with `actor-run`); the
token file is missing; the cluster has no Substrate CA; or the Jobs namespace is
pergent.sh's own. pergent.sh always starts.
If an image loses its digest later, a Substrate run fails at launch with that reason; it
does not become a Job.

**Changing a field while runs are active** affects new runs only. Each actor run stores
the address and atespace it was launched with, and is watched and deleted there.

**The CA is never typed.** pergent.sh reads the ClusterTrustBundle of signer
`servicedns.podcert.ate.dev/identity` with label `podcert.ate.dev/canarying=live` through
the Kubernetes API. Default Kubernetes RBAC lets every ServiceAccount read it. pergent.sh
reads it again when a TLS check fails and at least every hour, so a renewed CA just works.

**Chart.** No new value. The Deployment always mounts a projected ServiceAccount token
with audience `api.ate-system.svc` at `/var/run/secrets/substrate/token`. Only the
Substrate API accepts that audience, so the token does nothing on an install without
Substrate. pergent.sh sends it only over TLS to a server this CA signed.

**Same cluster only.** Substrate and pergent.sh must run in one cluster. The credential
provider reads Secrets only from its own cluster, so it can't see a run Secret that
pergent.sh writes in another one. Two clusters would need pergent.sh to write Secrets in
the Substrate cluster, which is out of scope.

Operator prerequisites on the Substrate side, written in `docs/concepts/substrate.md`: an
atespace, the editor role for pergent.sh's ServiceAccount, label `ate.dev/api-access=true`
on pergent.sh's namespace, the credential-provider grant of the Jobs namespace to the
atespace, and a WorkerPool with room for `MaxRunning` actors.

### 6.7 `pergent actor-run` (in the pergent repo, released first)

Go, not shell: the security image has no curl on purpose. It reads `NAME` from the
systemInfo file, fetches the bundle, writes the files, runs the checkout script with
`sh -ec` for a review (the review image has sh and git), then runs the same pergent
command and env the Job runs today. It posts status after checkout and at exit, with the
last part of its own output. It exits with the inner command's code.

### 6.7.1 The actor protocol (planner's call; both repos follow it exactly)

`actor-run` takes `--base-url` (required, `http` or `https`) and `--name-file`
(default `/run/pergent/actor/actor-name`). Every call sends
`Authorization: Bearer $PERGENT_RESULT_TOKEN`; the value is the placeholder, and the
gateway injects the real token.

`GET {base}/actors/{name}/bundle` answers 200 with:

```json
{
  "version": 1,
  "args": ["agent", "--skills-dir", "/in/skills"],
  "env": {"OPENCODE_PROVIDER": "openai"},
  "files": [{"path": "/in/instructions.md", "mode": 420, "data": "<base64>"}],
  "downloads": [{"url": "https://pergent.example.com/runs/<id>/graph", "path": "/in/graph.json", "optional": true}],
  "checkout": {"script": "<checkout.sh>", "env": {"BASE_SHA": "..."}, "dir": "/workspace"}
}
```

- `args` is the argv after `pergent`. `checkout` is null for a security scan.
- `downloads` replaces the init containers that fetch the graph and the reviewer
  results: `actor-run` GETs each URL with the same bearer header and writes the body. It
  tries 3 times on a network error, 429 or 5xx. A 404 with the header
  `Pergent-Result: none` (a reviewer with no result) writes no file and the run goes on,
  as in the judge Job. With `"optional": true` (the graph only) any failure is logged and
  skipped. Any other failure ends the run, so a lost reviewer result is never a pass.
- A scan needs an existing empty `/work/repo`. The Job mounts it; in an actor it comes
  from the security image, from v0.16.0.
- An actor runs as root, so the model could change the skill folder. `pergent scan` reads
  the skill's `report-schema.json` before the model starts and never again.
- 409 means the job name is not recorded yet: retry every 2 s for up to 60 s. Any other
  non-200 ends the run.
- `version` other than 1 ends the run.
- `actor-run` never lets `env` replace a variable already in its own environment, so
  the template's placeholders and CA paths always stand.

`POST {base}/actors/{name}/status` with `{"step": "bundle"|"checkout"|"exit",
"exit_code": N, "log_tail": "..."}` answers 200 with `{"wait_seconds": N}`.
`actor-run` posts `bundle` (exit code 70) when it can't set up, `checkout` after the
script, and `exit` after the inner command, then exits with that code. A non-zero
checkout is posted as `checkout` and `actor-run` exits without running the agent.
`log_tail` is the last 32768 bytes of combined output. A failed status post is retried
like a result post and never changes the exit code, with one exception: when the
`checkout` status (exit 0) is not delivered, the git rule may still be in place, so
`actor-run` exits 70 and never runs the agent.

### 6.8 Choosing the backend for a run

| Layer | Where | Who changes it | Values |
|---|---|---|---|
| Connection | admin **Global settings**, card **Substrate** (§6.6) | an admin | the fields of §6.6 |
| Install switch | admin **Global settings**, `repo_defaults.substrate_enabled` | an admin | on or off (NULL is off); can't be turned on while §6.6 lists a reason |
| Repository | repository **Settings** tab, `dashboard_repos.run_backend` | its maintainers, as for other non-admin repository settings | `kubernetes` (NULL) or `substrate`; offered only while the switch is on |
| API client | the client's **Settings** tab, `api_clients.run_backend` | an admin | `kubernetes` (NULL) or `substrate`; offered only while the switch is on |

At launch, dispatch reads the repository's value (an API review reads its client's; a
security scan reads its repository's). It uses Substrate only when that value is
`substrate` **and** the switch is on. Otherwise the run is a Job. With the dashboard off there is no switch, so every run is a Job.

**The admin turns the switch off.** New runs of repositories set to `substrate` become
Jobs. Runs that already started finish on Substrate. The repository keeps its value, so
turning the switch back on restores it, and its Settings tab shows
`Substrate (turned off by an admin)`. Each switch change and each repository or client
change is written to the audit log, as other setting changes are.

## 7. Failures and logs

| Seen | Observation |
|---|---|
| status step `bundle`, with no `checkout` status | `Failure{Step: StepStarting}`, the log tail in `Detail` |
| status `exit_code != 0` at checkout | `Failure{Step: StepClone}`, the log tail in `Detail` |
| status `exit_code` 4, or other non-zero at review | the same mapping `inspect.go` uses for the container exit |
| status `exit_code 0` and no result | failure "finished without a result", as today |
| actor `crashed` | failure "the actor crashed", with the status message in `Detail` (may be an OOM) |
| now past `pergent.sh/deadline` | `kube.DeadlineFailure(checkout)`, checkout from the last status |
| actor not found | `Exists: false`, as for a deleted Job |
| `RESOURCE_EXHAUSTED` on resume | cleanup, then `postpone` after `waitDelay`: no attempt counted, as a pending Job waits today. There is no time limit and no fall back to a Job: the run shows as queued until a worker is free |
| git rule removal fails after checkout (tried again for 15 s) | delete the actor, failure "couldn't remove the git credential" at `StepClone` |
| any other gRPC error at launch (unavailable, permission denied) | cleanup, then `d.retry`, as a Kubernetes API error at launch is today |

`Logs` and `CheckoutLog` return the stored tail, so logs show after each step, not live.
`PodState` returns the actor state. `LinkedClones` and `CheckoutRepoURL` read the bundle
Secret. A gVisor OOM without PSI, or a process that dies with no
`exit` status, shows as a deadline failure: a known gap.

A log tail is never in `Reason`: the reason is posted on the merge request with no
redaction. The first status of a step stays, so an agent can't post again to change a
result or to look as if it just ended. The sweep deletes an actor 5 minutes past its
deadline whatever its statuses say.

The open `actor_runs` row is the lock of a run name: it is written first and closed last,
so every object of a run has an open row and a second launch changes nothing.

## 8. Testing

- Unit tests with a fake gRPC server (bufconn) for every RPC path, including
  `ALREADY_EXISTS`, `RESOURCE_EXHAUSTED`, crashed and not found.
- Table tests for the failure mapping in §7.
- Bundle endpoint: no secret value in any response; a finished run is refused; a wrong
  token is refused.
- Egress policy builder: each Job shape gets exactly the rules of §5; `anthropic` with
  no `base_url` gets `x-api-key`; `anthropic` with one, and any other provider, gets
  `Authorization: Bearer `.
- Backend choice: a table test over repository value, API client value and switch, as in
  §6.8; the switch can't be turned on for each reason in §6.6; a maintainer can change a
  repository's value and a viewer can't.
- Settings change: an actor launched before the atespace changed is still watched and
  deleted in its old atespace.
- Only focused test files run locally; the full suite runs in CI. No local containers.
- A manual check on the owner's Substrate after merge: one review and one security scan
  end to end. It uses a paid model, so it runs only when the owner starts it.

## 9. Left to the builder

- Task order inside each PR.
- The status post interval and tail size, within today's log caps.
- How the sweep finds orphaned bundle Secrets and actors.

## 10. Open, for the first real run

1. Does git clone and opencode streaming work through the gateway with injected headers?
   Does opencode, which runs on Bun, trust the gateway CA through `NODE_EXTRA_CA_CERTS`?
2. Cold start time of a 1 GB image actor compared to a Job pod.
3. What an OOM looks like on the owner's install: crashed, or running with no process.
4. Is there any disk limit on the actor's work directory? Today `WorkSize` caps the
   checkout; if Substrate has none, a large change can fill a worker's disk.

## 11. Delivery

1. **pergent v0.16.0**: `pergent actor-run` (§6.7). Released first, because the image
   must carry it.
2. **pergent.sh PR A**: the `AgentRunner` interface, `kube.ErrAlreadyExists` and the
   `runner` columns. No change in behaviour: every run is still a Job.
3. **pergent.sh PR B**: the Substrate client and runner, the 2 endpoints, the backend
   settings of §6.6 and §6.8 (migration, API, dashboard), the token mount in the chart and
   `docs/concepts/substrate.md`.
4. A pergent.sh minor release.
5. The first real run on the owner's install: one repository set to Substrate, one
   review and one security scan. It uses a paid model, so the owner starts it. Every
   other repository stays on Jobs.
