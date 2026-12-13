# pergent.sh Substrate Backend Implementation Plan (Substrate, part 3 of 3: PR B)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run reviews and security scans as Agent Substrate actors for repositories and API clients that choose it, when an admin has set up Substrate and turned it on in Global settings. No new Helm value and no new config key.

**Architecture:** `internal/substrate` holds a gRPC client generated from the pinned Substrate proto, pure builders for templates and egress policies, and `Runner`, which implements `engine.AgentRunner` (part 2). The runner writes the same per-run objects a Job gets, in the Jobs namespace, plus a non-secret `actor-bundle.json`; the actor fetches its inputs from 2 new pergent.sh endpoints and reports its steps. The backend for each run is resolved at launch from the repository or API client setting, and the admin switch, and stored in the `runner` column from part 2.

**Tech Stack:** Go 1.24.8, `google.golang.org/grpc` and `google.golang.org/protobuf` (new), client-go, pgx, React + TypeScript (web), Helm.

**Spec:** `docs/superpowers/specs/2026-12-11-substrate-backend-design.md` (all of it; §6.7.1 is the actor protocol, §6.8 the backend choice, §7 the failure table).

**Where this runs:** worktree `pergent.sh-substrate`, branch `feat/substrate-backend`, stacked on part 2 (`feat/agent-runner-seam`, PR A) and rebased on `origin/main` once PR A is merged. Only Task 12 needs part 1 (pergent v0.16.0) released: it pins the image digests as the defaults. Until then the switch refuses the default images, which is right.

## Global Constraints

- Substrate API v1.0.1, `api/ateapi/v1/ateapi.proto`, copied with its Apache-2.0 header and the tag noted; generated Go package `github.com/gopaytech/pergent.sh/internal/substrate/ateapi` (override `go_package` with `--go_opt=M...`). The proto imports only `google/protobuf/descriptor.proto` and `timestamp.proto`.
- Only these RPCs are called: `CreateActorTemplate`, `GetActorTemplate`, `CreateActor`, `GetActor`, `ListActors`, `ResumeActor`, `DeleteActor`, `CreateActorEgressPolicy`, `GetActorEgressPolicy`, `UpdateActorEgressPolicy`.
- Auth: read `/var/run/secrets/substrate/token` on every call (it rotates) as `authorization: Bearer <token>`; TLS 1.2 or later with roots only from the Substrate CA, and server name = the host of the address. The CA is the ClusterTrustBundle of signer `servicedns.podcert.ate.dev/identity` with label `podcert.ate.dev/canarying=live`, read through the Kubernetes API (client-go dynamic client, `certificates.k8s.io` `v1`, then `v1beta1`). Same cluster only (spec §6.6).
- Settings (spec §6.6), set on the **Substrate** card of Global settings and stored in `repo_defaults`: atespace (required), address (default `api.ate-system.svc:443`), callback URL (default `callback_url`), worker labels (map, optional), the switch. **No new Helm value and no new config key, in any task.** Per-run objects go to `jobs.namespace`, under the Role the chart already creates.
- The switch refuses to turn on, with every reason, when: a required field is empty or does not parse; `jobs.image` or `jobs.security_image` is not `repo:vX.Y.Z@sha256:<64 hex>` or is older than `v0.16.0` (`ActorRunMinVersion = "v0.16.0"`, checked with `imageGate`); the token file is missing; the cluster has no Substrate CA; or `jobs.namespace` is pergent.sh's own namespace. Startup never checks any of this. A launch checks the image again and fails with the same reason.
- Template name `pergent-<review|security>-<first 10 hex of sha256 of the marshalled template spec>`; `ALREADY_EXISTS` is success; golden snapshots `GOLDEN_SNAPSHOT_MODE_DISABLED`; command `["/usr/local/bin/pergent", "actor-run", "--base-url=<callback URL>"]`.
- Template literal env: `PERGENT_RESULT_TOKEN`, `OPENCODE_API_KEY` and (review only) `GIT_TOKEN` = `substrate.Placeholder` (`"pergent-substrate-placeholder"`); `SSL_CERT_FILE`, `GIT_SSL_CAINFO`, `NODE_EXTRA_CA_CERTS` = `/run/pergent/certs/ca.pem`. systemInfo: NAME at `/run/pergent/actor/actor-name`; trust bundles `egress-mitm.ate.dev` and `system-roots.ate.dev` at `/run/pergent/certs/ca.pem`.
- Actor name = the Job name the engine already picks (`kube.JobName`, `kube.SecurityJobName`, member names).
- Egress rules (spec §5): callback host (`http` or `https` by the URL scheme, port from the URL) gives `Authorization`, prefix `Bearer `, key `result-token`; model host gives `anthropic`: `x-api-key`, no prefix; any other provider: `Authorization`, prefix `Bearer `; key `llm-api-key`; git host and each linked-repo host (review only) gives `Authorization`, prefix `Basic `, key `git-basic` (= base64 of `user:token`, written by pergent.sh). URIs `ate-secret://k8s.io/default/<jobs.namespace>/<name>-secrets/<key>`. No model rule when the Job gets no model key.
- **Model host when `base_url` is empty (planner's call):** a fixed table, `anthropic` gives `api.anthropic.com`, `openai` gives `api.openai.com`; any other provider with no `base_url` fails the launch with `this model has no base URL; set one to run it on Substrate`. This is the only launch-time refusal for a model.
- After the checkout status, remove every git rule with `UpdateActorEgressPolicy` (Get for uid and version first), then answer `{"wait_seconds": 12}`. If the update fails: delete the actor, failure `couldn't remove the git credential` at `StepClone`, answer 409 so the actor stops.
- Actor protocol: spec §6.7.1 exactly (paths, 409, `version: 1`, steps, 32768-byte tail).
- Backend choice: spec §6.8 exactly. Settings key `runBackend`, values `"kubernetes"`, `"substrate"`, `null`; maintainers change it on repositories; admins on API clients; the switch is admin only and answers 400 with every reason when it refuses. UI label for the choice: **Run on**, options **Jobs** and **Substrate**; off-switch hint `Substrate (turned off by an admin)`. Never the word "chosen" in UI copy.
- `RESOURCE_EXHAUSTED` on resume gives `kube.ErrNoCapacity` gives a review or member is postponed by `waitDelay` (30 s) with no attempt counted; a security scan goes back to `queued`.
- Migration `0063_substrate.sql`, additive only.
- Focused tests only locally; DB-gated tests run in CI. No local containers, no DB, no paid model. Public repo name scan before every push. Easy English. `git commit -s` + `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Push and PR on the owner's word; never merge.

## Review Focus

1. **A secret value in the bundle response.** The bundle endpoint must never return a credential key, even for a judge, an API review or a security scan; a test decodes every response shape and checks no byte sequence equal to the test git token, model key or result token appears (Task 7).
2. **The git rule still present when the agent starts.** A failed `UpdateActorEgressPolicy` must delete the actor and never answer a `wait_seconds`; a test makes Update fail and asserts DeleteActor was called and the response was 409 (Task 7).
3. **A repository set to Substrate while the switch is off** must run as a Job, and its stored runner must read `kubernetes` (Task 10).
4. **The final exit status after a passing result**: the run is already `reported`, but the status post must still be stored (the actor is not closed yet) (Task 7).
5. **A per-repo memory size never seen before** creates a second template, and a repeated launch with the same size reuses the first (`ALREADY_EXISTS` path) (Task 3 and Task 5).

---

### Task 1: Settings type and checks

**Files:**
- Create: `internal/store/substrate_settings.go` (the type and `Check`; no SQL yet, Task 4 adds it)
- Create: `internal/config/substrate.go` (`ActorRunMinVersion`, `SubstrateImage`)
- Test: `internal/store/substrate_settings_test.go`, `internal/config/substrate_test.go`

**Interfaces:**
- Produces:
  - `type SubstrateSettings struct { Enabled bool; Address, Atespace, CallbackURL string; WorkerLabels map[string]string }` in package `store`
  - `const DefaultSubstrateAddress = "api.ate-system.svc:443"`
  - `func (s SubstrateSettings) WithDefaults(callbackURL string) SubstrateSettings` (fills an empty address and callback URL)
  - `func (s SubstrateSettings) Check() []string`: one reason per bad field, empty when good. It checks fields only.
  - `func SubstrateImage(key, image string) string` in package `config`: `""`, or the reason, naming `key`.

- [ ] **Step 1: Write the failing tests** (no DB)

| Test | Input | Expect |
|---|---|---|
| `TestSubstrateWithDefaults` | empty address and callback URL | the default address; the given callback URL; set values stay |
| `TestSubstrateCheck` (table) | empty atespace; address without a port; callback URL `ftp://x` or with user info; all good | one reason naming the field; none when good |
| `TestSubstrateImage` (table) | tag only; digest only; `v0.15.0@sha256:...`; `ghcr.io/gopaytech/pergent:v0.16.0@sha256:<64 hex>` | a reason naming `jobs.image`; `""` for the last |

- [ ] **Step 2:** Run `go test ./internal/config/ ./internal/store/ -run 'Substrate' -v`. Expected: FAIL (undefined).
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command, then `go test ./internal/config/`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat: add the Substrate settings type and checks`

---

### Task 2: Generated stubs and the gRPC client

**Files:**
- Create: `internal/substrate/proto/ateapi.proto` (copied, header kept, a top comment `Copied from agent-substrate/substrate v1.0.1`)
- Create: `internal/substrate/ateapi/*.pb.go`, `*_grpc.pb.go` (generated, committed)
- Modify: `Makefile` (target `substrate-proto`: `protoc` with `protoc-gen-go v1.36.6` and `protoc-gen-go-grpc v1.5.1`, both installed with `go install ...@version` into `./bin`)
- Modify: `go.mod`, `go.sum` (`google.golang.org/grpc`, `google.golang.org/protobuf`; pick versions whose `go` directive is <= 1.24)
- Create: `internal/substrate/client.go`
- Test: `internal/substrate/client_test.go`

**Interfaces:**
- Produces:
  - `type API interface` with exactly the 10 RPCs of the Global Constraints, signatures as generated (`ateapi.ControlClient` satisfies it).
  - `type Clients struct { TokenFile string; CA func(ctx context.Context) ([]byte, error); Now func() time.Time }` with `func (c *Clients) For(ctx context.Context, address string) (API, error)`: one connection per address, opened on first use and kept. The CA is read again after 1 hour or after a TLS verification error, and a changed CA opens a new connection.
  - `func ClusterCA(dyn dynamic.Interface) func(ctx context.Context) ([]byte, error)`: reads the bundle of the Global Constraints; none found gives `Substrate is not installed in this cluster: its CA was not found`.
  - `const TokenFile = "/var/run/secrets/substrate/token"`
  - `type tokenCreds struct{ file string }` implementing `credentials.PerRPCCredentials` (`RequireTransportSecurity() == true`).

- [ ] **Step 1: Write the failing tests** over `bufconn` with a fake `ateapi.ControlServer`:
  - `TestTokenReadEachCall`: token file `a`, call, rewrite to `b`, call gives the fake saw `Bearer a` then `Bearer b`.
  - `TestClusterCA` (fake dynamic client): the `live` bundle of the right signer is picked out of 3; no bundle gives the error above; only `v1beta1` served still works.
  - `TestClientsReuse`: the same address twice gives the same connection, and the CA is read once.
  - `TestClientsRenewedCA`: the server certificate moves to a new CA: the next call after the TLS error works.
- [ ] **Step 2:** `make substrate-proto` (needs a local `protoc`; install with the OS package manager if missing: a dev tool, not a container), then `go test ./internal/substrate/ -run 'Token|ClusterCA|Clients' -v`. Expected: FAIL (client missing).
- [ ] **Step 3:** Implement `client.go`.
- [ ] **Step 4:** `go build ./... && go test ./internal/substrate/ -v`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(substrate): add the generated ateapi client`

---

### Task 3: Template and egress policy builders

**Files:**
- Create: `internal/substrate/template.go`, `internal/substrate/egress.go`
- Test: `internal/substrate/template_test.go`, `internal/substrate/egress_test.go`

**Interfaces:**
- Consumes: `ateapi` types (Task 2), `store.SubstrateSettings` (Task 1), `kube.JobParams`, `kube.SecurityJobParams`.
- Produces:
  - `const Placeholder = "pergent-substrate-placeholder"`, `const KeyGitBasic = "git-basic"`
  - `type Kind string` with `KindReview = "review"`, `KindSecurity = "security"`
  - `func Template(kind Kind, image string, res corev1.ResourceRequirements, callbackURL string) *ateapi.ActorTemplate` (name set as in Global Constraints)
  - `type EgressInput struct { CallbackURL, Namespace, SecretName string; Provider, BaseURL string; HasModelKey bool; GitURLs []string }`
  - `func EgressRules(in EgressInput) ([]*ateapi.EgressRule, error)`
  - `func WithoutGit(rules []*ateapi.EgressRule, gitHosts []string) []*ateapi.EgressRule`

- [ ] **Step 1: Write the failing tests**
  - `TestTemplateNameStable`: same inputs twice gives same name; memory `2Gi` vs `4Gi` gives different names; the name matches `^pergent-review-[0-9a-f]{10}$`.
  - `TestTemplateEnv`: review has the 3 placeholders and the 3 CA vars; security has no `GIT_TOKEN`; no env value equals anything but the placeholder or the CA path; golden mode disabled; command as in Global Constraints, exactly 3 elements and no `--name-file` (actor-run defaults it to `/run/pergent/actor/actor-name`).
  - `TestEgressReview` (table over providers `anthropic`, `openai`, `openai-compatible` with `BaseURL https://llm.example.com/v1`): exact rules: callback host `https` `Bearer `/`result-token`; model host with the right header; git host `Basic `/`git-basic`; linked host `git.example.org` too.
  - `TestEgressHTTPCallback`: `http://pergent-sh.pergent.svc:8080` gives an `http` rule on port 8080.
  - `TestEgressNoModelKey`: `HasModelKey false` gives no model rule.
  - `TestEgressUnknownProviderNoBaseURL`: provider `mistral`, no `BaseURL` gives error text from the Global Constraints.
  - `TestWithoutGit`: removes the git and linked rules, keeps the rest, same order.
- [ ] **Step 2:** `go test ./internal/substrate/ -run 'Template|Egress|WithoutGit' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement. Hash `proto.MarshalOptions{Deterministic: true}` of the spec without its name.
- [ ] **Step 4:** Same command. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(substrate): build actor templates and egress rules`

---

### Task 4: Migration and store for actors, the switch and the setting columns

**Files:**
- Create: `internal/store/migrations/0063_substrate.sql`
- Create: `internal/store/actors.go`
- Modify: `internal/store/dashboard.go` (`DashboardRepo.RunBackend *string`; the column list :195-199, the scan :201-206, and every insert and update at :342-373, :445-455, :688-700)
- Modify: `internal/store/apiclients.go` (`APIClient.RunBackend string`, `""` = kubernetes; columns :64, scan :70, params :90, create :140, update :194)
- Modify: `internal/store/substrate_settings.go` (the SQL, modelled on `security_switch.go`)
- Modify: `internal/store/security.go` (`UnclaimSecurityScan`)
- Test: `internal/store/actors_test.go`, `internal/store/substrate_settings_test.go`, additions to `dashboard_test.go`, `apiclients_test.go`, `security_test.go`

Migration content:

```sql
CREATE TABLE actor_runs (
    name       text        PRIMARY KEY,
    kind       text        NOT NULL CHECK (kind IN ('review', 'security')),
    token_hash bytea       NOT NULL,
    address    text        NOT NULL,
    atespace   text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    closed_at  timestamptz
);
CREATE TABLE actor_status (
    name       text        NOT NULL REFERENCES actor_runs (name) ON DELETE CASCADE,
    step       text        NOT NULL CHECK (step IN ('bundle', 'checkout', 'exit')),
    exit_code  integer     NOT NULL,
    log_tail   text        NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (name, step)
);
ALTER TABLE repo_defaults
    ADD COLUMN substrate_enabled       boolean,
    ADD COLUMN substrate_address       text,
    ADD COLUMN substrate_atespace      text,
    ADD COLUMN substrate_callback_url  text,
    ADD COLUMN substrate_worker_labels jsonb;
ALTER TABLE dashboard_repos ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));
ALTER TABLE api_clients ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));
```

**Interfaces:**
- Produces:
  - `func (s *Store) OpenActor(ctx context.Context, a ActorRun, now time.Time) error` (upsert: a relaunch with the same name replaces every field and clears `closed_at`)
  - `func (s *Store) CloseActor(ctx context.Context, name string, now time.Time) error`
  - `type ActorRun struct { Name, Kind, Address, Atespace string; TokenHash []byte; Closed bool }`; `func (s *Store) ActorRun(ctx context.Context, name string) (ActorRun, bool, error)`
  - `type ActorOwner struct { Recorded, Running bool; RunID, ScanID string }`; `func (s *Store) ActorOwner(ctx context.Context, name string) (ActorOwner, error)` (looks up `job_name` in `runs`, `review_members`, `security_scans`)
  - `type ActorStatus struct { Step string; ExitCode int; LogTail string; UpdatedAt time.Time }`; `func (s *Store) PutActorStatus(ctx context.Context, name string, st ActorStatus) error` (refuses with `ErrActorClosed` when closed); `func (s *Store) ActorStatuses(ctx context.Context, name string) (map[string]ActorStatus, error)`
  - `func (s *Store) OpenActorsOlderThan(ctx context.Context, before time.Time) ([]string, error)`
  - `func (s *Store) SubstrateSettings(ctx context.Context) (SubstrateSettings, error)` (NULL = the zero value, switch off); `func (s *Store) SaveSubstrateSettings(ctx context.Context, v SubstrateSettings, now time.Time) (before SubstrateSettings, err error)` (one transaction; writes only its own 5 columns, as the security switch does)
  - `func (s *Store) UnclaimSecurityScan(ctx context.Context, id string) error` (`running` gives `queued`, clearing what `ClaimSecurityScan` and `StartSecurityJob` set; read both to list the columns)
- [ ] **Step 1: Write the failing tests** (DB-gated): open, status put and read, close then put gives `ErrActorClosed`; reopen clears `closed_at`; `ActorOwner` for a run, a member, a scan, an unknown name (`Recorded false`) and a finished run (`Running false`); the settings default to empty and off; a save and read round trip with worker labels, and `before` holds the old values; another `repo_defaults` writer (the admin defaults save) leaves the 5 Substrate columns alone, and the reverse; `RunBackend` round trip on a repo row and an API client; `UnclaimSecurityScan` puts a claimed scan back and `ClaimSecurityScan` takes it again.
- [ ] **Step 2:** `go vet ./internal/store/`. Expected: FAIL (undefined).
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go build ./... && go vet ./internal/store/ && go test ./internal/store/ -run 'Actor|Substrate|RunBackend|Unclaim' -v`. Expected: clean; tests PASS in CI.
- [ ] **Step 5: Commit**: `feat(store): add actor runs, actor status and the Substrate settings`

---

### Task 5: `Runner` launch: per-run objects, template, actor, policy

**Files:**
- Create: `internal/kube/actor.go` (the actor spec extracted from the Job builders)
- Modify: `internal/kube/job.go`, `internal/kube/security.go`, `internal/kube/judge.go` (`BuildJob` / `BuildSecurityJob` build their containers from the extracted spec; output unchanged)
- Modify: `internal/kube/launcher.go` (`var ErrNoCapacity = errors.New("no free worker")` next to `ErrAlreadyExists`)
- Create: `internal/substrate/runner.go`, `internal/substrate/objects.go`
- Test: `internal/kube/actor_test.go`, `internal/substrate/runner_launch_test.go`

**Interfaces:**
- Consumes: Tasks 1 to 4; `kube.BuildSecret`, `BuildConfigMap`, `BuildFilesSecret`, `BuildSecuritySecret` (pass `owner == nil`; make them nil-safe).
- Produces:
  - `type ActorSpec struct { Args []string; Env map[string]string; Checkout *ActorCheckout; Mounts []ActorMount; Downloads []ActorDownload }`; `ActorCheckout{Script string; Env map[string]string; Dir string}`; `ActorMount{Path, Object, Key string}` (Object `"configmap"` or `"files"`, the key the Job mounts at Path); `ActorDownload{URL, Path string; Optional bool}` (`Optional` for the graph only). Non-secret only: env that the Job takes from a Secret is left out.
  - `func ReviewActorSpec(p JobParams) ActorSpec`, `func SecurityActorSpec(p SecurityJobParams) ActorSpec`
  - `type Runner struct { Clients func(ctx context.Context, address string) (API, error); Kube kubernetes.Interface; Namespace, CallbackURL string; Store ActorStore; Now func() time.Time }`, where `ActorStore` is the subset of store methods from Task 4 it uses. `Namespace` is `jobs.namespace`. A launch reads `SubstrateSettings` with its defaults once. Every later call on an actor uses the address and atespace of its `actor_runs` row.
  - `func (r *Runner) Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error`
  - `func (r *Runner) LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error`
- **Leftovers:** the credential Secret is created first and is the lock. `AlreadyExists` on it returns an error wrapping `kube.ErrAlreadyExists` with no other write and no cleanup, so a second launch never replaces the token of a live actor; the engine then calls `Delete` and tries again, as for a Job. `Delete` works with no `actor_runs` row: it uses the address and atespace of the settings.
- **Callback URL:** the engine builds the run's URLs (result, source, graph, judge) from `callback_url`. The Runner replaces the `Runner.CallbackURL` prefix with the callback URL of the settings in a copy of the params, and fails the launch when a URL does not start with that prefix.
- Launch order (any failure after this launch made an object runs the same cleanup `Delete` does):
  1. Check the image with `config.SubstrateImage` (a reason fails the launch). Then: credential Secret `<name>-secrets` in `jobs.namespace` with the extra key `git-basic` and annotation `pergent.sh/deadline` (RFC 3339, launch time + `kube.Deadline`); inputs ConfigMap with an extra key `actor-bundle.json` (the `ActorSpec` as JSON); the files Secret for an API review; for a security scan its secret and prior-state object.
  2. `OpenActor` with the address, atespace and `sha256(resultToken)` (hash the way `callback.go` checks tokens).
  3. `CreateActorTemplate`, `ALREADY_EXISTS` is fine.
  4. `CreateActor` (worker labels from the settings), `ALREADY_EXISTS` gives `kube.ErrAlreadyExists`.
  5. `CreateActorEgressPolicy` from `EgressRules`.
  6. `ResumeActor`; `RESOURCE_EXHAUSTED` gives cleanup, then return an error wrapping `kube.ErrNoCapacity`.

- [ ] **Step 1: Write the failing tests**
  - `TestBuildJobUnchanged` (kube): a JSON golden of `BuildJob`, `BuildSecurityJob` and a judge Job for 4 fixed `JobParams` shapes, taken **before** the refactor (commit the golden first), still equal after.
  - `TestReviewActorSpecNoSecrets` (kube): no `Env` key is `GIT_TOKEN`, `OPENCODE_API_KEY` or `PERGENT_RESULT_TOKEN`; `Args[0] == "agent"`; the judge's reviewer fetches appear as `Downloads`. `TestSecurityActorSpecNoProxy`: with `p.Proxy` set, `Env` has no `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, their lower-case forms or `PERGENT_SCAN_KEEP_PROXY` (spec §5: the gateway is the only way out).
  - `TestLaunchOrder` (substrate, fake `API` + fake clientset + fake store): calls in the order above; the Secret is in `jobs.namespace`; `git-basic` = base64 of `user:token`; deadline annotation set; `actor-bundle.json` contains no secret value.
  - `TestLaunchNoCapacity`: Resume returns `RESOURCE_EXHAUSTED` gives `errors.Is(err, kube.ErrNoCapacity)`; actor deleted; objects deleted; actor run closed.
  - `TestLaunchSecretExists`: the Secret is there gives `errors.Is(err, kube.ErrAlreadyExists)`; nothing else is created, deleted or stored.
  - `TestLaunchAlreadyExists`: CreateActor returns `ALREADY_EXISTS` gives `errors.Is(err, kube.ErrAlreadyExists)`.
  - `TestLaunchImageNotPinned`: an image with no digest fails with the `SubstrateImage` reason; nothing is created.
  - `TestLaunchTemplateReused`: CreateActorTemplate returns `ALREADY_EXISTS` gives the launch goes on.
- [ ] **Step 2:** `go test ./internal/kube/ -run 'BuildJobUnchanged|ActorSpec' -v && go test ./internal/substrate/ -run Launch -v`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command plus `go test ./internal/kube/`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(substrate): launch reviews and security scans as actors`

---

### Task 6: `Runner` watch side, logs and the sweep

**Files:**
- Create: `internal/substrate/inspect.go`, `internal/substrate/sweep.go`
- Modify: `internal/substrate/runner.go`
- Test: `internal/substrate/inspect_test.go`, `internal/substrate/sweep_test.go`

**Interfaces:**
- Produces the rest of `AgentRunner` on `*Runner` (`var _ engine.AgentRunner` cannot be written here without an import cycle: put the assertion in `internal/engine/runner.go` in Task 10):
  - `Inspect(ctx, name, now) (kube.Observation, error)` per the spec §7 table:

| Seen | Observation |
|---|---|
| actor not found | `Exists: false` |
| status `bundle` | `Finished`, `Failure{Step: StepStarting, Reason: <tail>}` |
| status `checkout` exit != 0 | `Finished`, `Failure{Step: StepClone, Reason: <tail>}` |
| status `exit` | `Finished`; failure from the same exit-code mapping the Job path uses (extract it from `kube/inspect.go` into `func ExitFailure(code int, tail string) Failure` if it is not a function yet) |
| actor `CRASHED` | `Finished`, `Failure{Step: StepReview or StepClone by checkout state, Reason: "the actor crashed: " + crash message}` |
| `now` past `pergent.sh/deadline` | `Failure: kube.DeadlineFailure(checkout)` |
| otherwise | `Exists: true`, running |

  `Checkout` is 2 after a `checkout` status with exit 0, 1 while the actor runs with none, 0 before. `PodName` stays empty.
  - `Delete`: `DeleteActor` (NotFound is fine), delete the objects, `CloseActor`. `DeleteFiles`: delete the files Secret.
  - `Logs` / `CheckoutLog`: the `exit` / `checkout` status tail, cut to `keepBytes`. `PodState`: `"actor " + lower-case state`, `false`. `JobSecrets`: from the credential Secret. `LinkedClones` / `CheckoutRepoURL`: from `actor-bundle.json`. `SecurityFailure`: the `exit` tail, the way `kube.(*Launcher).SecurityFailure` words it.
  - `func (r *Runner) Sweep(ctx context.Context, now time.Time) error`: for each `OpenActorsOlderThan(now - 15m)` whose `ActorOwner` is not running, `Delete`; for each actor from `ListActors` in the current atespace named `pergent-*` with no open actor run, `DeleteActor`.
- [ ] **Step 1: Write the failing tests**: one table test row per line of the table above; `TestDeleteNotFoundOK`; `TestLogsCut`; `TestOldAtespace` (the atespace setting changes after a launch: Inspect and Delete still use the old one); `TestSweepDeletesOrphans` (an open actor run whose scan finished is deleted; a young one is kept; a stray `pergent-x` actor is deleted; an actor named `other-x` is left).
- [ ] **Step 2:** `go test ./internal/substrate/ -run 'Inspect|Delete|Logs|Sweep' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/substrate/ -v`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(substrate): inspect, log and clean up actors`

---

### Task 7: The actor endpoints

**Files:**
- Create: `internal/server/actors.go`
- Modify: `internal/server/server.go` (register `GET /actors/{name}/bundle` and `POST /actors/{name}/status` next to the `/runs/{id}/...` callback routes)
- Test: `internal/server/actors_test.go`

**Interfaces:**
- Consumes: the store methods of Task 4; `bearer` (`internal/server/callback.go:371`); a new server dependency `Actors ActorBackend` with `Bundle(ctx, name) ([]byte, error)` (reads the ConfigMap and files Secret and renders the §6.7.1 JSON, `files` from `ActorSpec.Mounts`) and `RemoveGit(ctx, name) error` (Get + `WithoutGit` + Update). `*substrate.Runner` implements both (add them in this task).
- Rules:
  - Both: no bearer, or a hash that does not match `actor_runs.token_hash` gives 401. Unknown actor name gives 404.
  - Bundle: closed gives 410; `ActorOwner` not recorded gives 409; recorded and not running gives 410; else 200 with the JSON.
  - Status: closed gives 410 (`ErrActorClosed`); body must be one of the 3 steps, `log_tail` cut to 32768 bytes; store it; for `checkout` with exit 0 call `RemoveGit`: success gives `{"wait_seconds":12}`; failure gives `Runner.Delete`, record the failure on the run (the watch loop sees the actor gone and the stored failure; reuse the engine's existing "fail this run" store call), answer 409; for anything else `{"wait_seconds":0}`.
- [ ] **Step 1: Write the failing tests**: `TestBundleNoSecrets` (review, judge, API review, security; scan every response for the 3 test secret strings); `TestBundle409BeforeRecorded`; `TestBundle410AfterFinish`; `TestBundleWrongToken`; `TestStatusCheckoutRemovesGit` (answer 12, Update called without the git rule); `TestStatusRemoveGitFails` (Delete called, 409); `TestStatusAfterResult` (run `reported`, actor open gives 200 and stored); `TestStatusAfterClose` (410); `TestStatusBadStep` (400).
- [ ] **Step 2:** `go test ./internal/server/ -run 'Bundle|Status' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command. Expected: PASS (DB-gated ones in CI).
- [ ] **Step 5: Commit**: `feat(server): add the actor bundle and status endpoints`

---

### Task 8: Backend choice, server side

**Files:**
- Modify: `internal/settings/settings.go` (`KeyRunBackend = "run_backend"` in the key block :31-61; `Effective.RunBackend string`; `fromDashboard` :613 copies `row.RunBackend`; Overridden seed :354)
- Modify: `internal/dashboard/api_write.go` (`parseSettings` :1301 case `runBackend` with a validator like `blockingStatusSetting`, message `runBackend must be "kubernetes", "substrate" or null`; `msgBadSettings` list :67; maintainer may write it (no admin gate); while the switch is off a `"substrate"` value is refused with 409 `Substrate is turned off: an admin turns it on in Global settings.`; `resetSettings` :1163 clears it; audit detail `runBackend=<value>` like `statusDetail`)
- Modify: `internal/dashboard/api_read.go:1511` (`"runBackend"` view, plus a top-level `substrateAvailable bool` in the repository settings view = the switch is on)
- Create: `internal/dashboard/api_substrate.go` (GET and PUT `/api/admin/substrate`, admin only). Body: `enabled`, `address`, `atespace`, `callbackUrl`, `workerLabels`. GET adds the read-only `jobsNamespace`, the 2 defaults and `problems` (a list of reasons, spec §6.6). PUT with `enabled: true` and any problem gives 400 with the list and stores nothing; with `enabled: false` the fields are stored even when incomplete, but a value that does not parse gives 400. Audit, only when changed: `substrate_enabled`, `substrate_disabled`, `substrate_settings` (names the changed fields). Register in `api_operator.go` next to `:96-97`
- Modify: `internal/dashboard/api_clients.go` (`APIClientEdit.runBackend`, `APIClientView.runBackend`; validated in `checkAPIClientFields`; same switch-off refusal)
- Modify: `internal/dashboard/view.go`, `openapi.yaml` (the switch path and 2 schemas near `:6041`/`:7784`/`:8149`; `runBackend` in the repo settings schemas and the API client schemas; the key list prose at `:1709`), `internal/dashboard/openapi_test.go` (:940, :1145 entries)
- Test: `internal/dashboard/api_substrate_test.go`, additions to `api_write_test.go`, `api_read_test.go`, `api_clients_test.go`
- [ ] **Step 1: Write the failing tests**: maintainer PUT `{"runBackend":"substrate"}` with the switch on gives 200 and stored, audit detail `runBackend=substrate`; viewer gives 403 as for other keys; switch off gives 409 with the text above; `{"runBackend":"docker"}` gives 400; reset clears it; GET shows `runBackend` and `substrateAvailable`; switch PUT as non-admin gives 404 (admin route); switch on gives 400 and stores nothing for each problem (no atespace, no Substrate CA in the cluster, image with no digest, no token file, Jobs namespace equal to pergent.sh's own); saving with the switch off and no atespace gives 200; API client edit with `runBackend` round trip; openapi test passes with the new schemas.
- [ ] **Step 2:** `go test ./internal/dashboard/ -run 'RunBackend|Substrate|APIClient|OpenAPI' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement. `main.go` passes the dashboard a `SubstrateProblems func(ctx context.Context, v store.SubstrateSettings) []string`: `Check`, `config.SubstrateImage` on both images, the token file, `ClusterCA`, and the pod's own namespace (`/var/run/secrets/kubernetes.io/serviceaccount/namespace`; skipped when the file is absent).
- [ ] **Step 4:** Same command. Expected: PASS (DB-gated in CI).
- [ ] **Step 5: Commit**: `feat(dashboard): let maintainers pick Substrate per repository`

---

### Task 9: Backend choice, web

**Files:**
- Modify: `web/src/api.ts` (`RepoSettings.runBackend: SettingView<"kubernetes" | "substrate" | null>`, `substrateAvailable: boolean`; `SubstrateView` with the fields of Task 8; `APIClientView.runBackend`)
- Modify: `web/src/pages/RepositorySettings.tsx` (a **Run on** `NativeSelect` with **Jobs** / **Substrate**, modelled on the `blockingStatus` select at :836-854 but without the admin gate; shown only when `substrateAvailable` or the stored value is `substrate`; when the value is `substrate` and `substrateAvailable` is false, the select is disabled with the hint `Substrate (turned off by an admin)`)
- Modify: `web/src/pages/AdminSettings.tsx` (a **Substrate** card next to the security scans switch :145-185: **Atespace**, then **Address**, **Callback URL** and **Worker labels** under **Advanced** with their defaults shown, the Jobs namespace as read-only text, and the switch **Turn on Substrate**; a refused save lists the problems; turning it off asks `Repositories set to Substrate will run as Jobs until you turn this back on.` with `window.confirm`)
- Modify: `web/src/pages/ApiClientFields.tsx`, `ApiClient.tsx`, `ApiClients.tsx` (the same **Run on** select in `ClientFields`)
- Modify: `web/src/test/fixtures.ts` (:351, :617, :637 and every `RepoSettings` / `APIClientView` fixture)
- Test: `RepositorySettings.test.tsx`, `AdminSettings.test.tsx`, `ApiClient.test.tsx` (:53 body gains `runBackend`), `ApiClients.test.tsx`
- [ ] **Step 1: Write the failing tests**: a maintainer picks **Substrate** gives the PUT body is exactly `{ runBackend: "substrate" }`; the select is absent when `substrateAvailable` is false and the value is null; disabled with the hint when the value is `substrate` and unavailable; the admin fills the atespace, turns the switch on and the PUT body holds both; a 400 shows every problem; turning off asks first; the API client form sends `runBackend`.
- [ ] **Step 2:** `cd web && npx vitest run src/pages/RepositorySettings.test.tsx src/pages/AdminSettings.test.tsx src/pages/ApiClient.test.tsx src/pages/ApiClients.test.tsx`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command, then `npx tsc --noEmit`. Expected: PASS, no type errors.
- [ ] **Step 5: Commit**: `feat(web): add the Run on setting and the Substrate card`

---

### Task 10: Engine wiring

**Files:**
- Modify: `internal/engine/runner.go` (`Engine.Substrate AgentRunner` field, always set by `main.go`, `nil` only in tests; `agentRunner("substrate")` gives `e.Substrate` or `nil, errNoSubstrate`; `var _ AgentRunner = (*substrate.Runner)(nil)`; `func resolveRunner(value string, switchOn bool) string`)
- Modify: `internal/engine/dispatch.go` (set `d.runner` from `resolveRunner(repo.RunBackend, ...)`; on `errors.Is(err, kube.ErrNoCapacity)` gives `d.postpone(ctx, e.now().Add(waitDelay))`, no attempt; the Runner swaps the callback URL itself, see Task 5)
- Modify: `internal/engine/apireview.go` (`client.RunBackend`), `internal/engine/multi_review.go` (members and the judge take the run's runner), `internal/engine/security.go` (the repo's value; `ErrNoCapacity` gives `Store.UnclaimSecurityScan`; `ErrAlreadyExists` deletes the leftover and requeues the scan the same way)
- Modify: the periodic loop that calls `watch` (`internal/engine/watch.go`): call `Substrate.(*substrate.Runner).Sweep` at most every 5 minutes when `e.Substrate != nil`; with no atespace set and no open actor it makes no call
- Modify: `cmd/pergent-sh/main.go` (always: build `substrate.Clients` and the `Runner`, set `Engine.Substrate`, `Server.Actors`; `Dashboard.SubstrateProblems` is there since Task 8; nothing connects until the first launch)
- Modify: `internal/engine/runner_test.go` (part 2's `TestWatchUnknownRunnerWaits` becomes `TestWatchSubstrateNotConfiguredWaits`: runner `substrate`, `e.Substrate == nil` gives watch waits while the token is valid; keep part 2's expired-token failure tests passing with `e.Substrate == nil`; `Engine.DeleteAgentJob` from part 2 gets the substrate case through `agentRunner`, so removing an API client deletes its actors)
- Test: `internal/engine/runner_test.go`, `dispatch_test.go`, `security_test.go`
- [ ] **Step 1: Write the failing tests**
  - `TestResolveRunner` (table): `("substrate", true)` gives `substrate`; `("substrate", false)`, `("", true)`, `("kubernetes", true)` gives `kubernetes`.
  - `TestDispatchSubstrateStoresRunner`: a fake `AgentRunner` as `e.Substrate`, repo set to `substrate`, switch on gives the fake's `Launch` was called, not the Job path; the run reads back `Runner == "substrate"`.
  - `TestDispatchSwitchOffRunsJob`: same repo, switch off gives a Job exists in the fake clientset; `Runner == "kubernetes"`.
  - `TestDispatchNoCapacityPostpones`: the fake returns `kube.ErrNoCapacity` gives the run is postponed by 30 s and its attempt count is unchanged.
  - `TestSecurityNoCapacityRequeues`: the scan is `queued` again.
  - `TestJudgeUsesRunRunner`: a multi-review on `substrate` launches every member and the judge through the fake.
- [ ] **Step 2:** `go test ./internal/engine/ -run 'ResolveRunner|Substrate|NoCapacity|JudgeUsesRunRunner|NotConfigured' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go build ./... && go vet ./...` and the same test command. Expected: clean; `TestResolveRunner` PASS locally, the rest in CI.
- [ ] **Step 5: Commit**: `feat(engine): run chosen repositories on Substrate`

---

### Task 11: Chart and docs

**Files:**
- Modify: `charts/pergent-sh/templates/deployment.yaml` (always: a projected volume with one `serviceAccountToken`, audience `api.ate-system.svc`, path `token`, mounted read-only at `/var/run/secrets/substrate`). `values.yaml`, `rbac.yaml` and `_helpers.tpl` do not change.
- Modify: `.github/workflows/ci.yml` (chart checks :97-126: the default render holds the token audience)
- Create: `docs/concepts/substrate.md` (what it is, what changes for secrets, the operator prerequisites and the card fields from spec §6.6, the **Run on** setting and the switch, what logs look like, the known gaps from spec §10, including no disk limit on the work directory, and the rule of one pergent.sh install per atespace)
- Modify: `docs/upgrading.md` `## Unreleased` (no new Helm value or config key; an install that sets its own images adds a digest before it turns Substrate on; migration 0063 only adds; rollback: turn Substrate off and let its runs finish first), `docs/setup/install.md` (the token mount), `README.md` docs index
- Then `make readme` for the chart README (helm-docs 1.14.2).
- [ ] **Step 1:** `helm lint charts/pergent-sh -f charts/pergent-sh/ci-values.yaml` and `helm template` render; `git diff --stat charts/pergent-sh/values.yaml` is empty; the new CI greps pass when run by hand.
- [ ] **Step 2:** `prose-slop-check` exits 0 on every changed doc.
- [ ] **Step 3:** The private-name scan and the local-path and email scan from the pergent-developer memory, on the tree and on the changed files. Both print nothing.
- [ ] **Step 4: Commit**: `docs: add the Substrate guide and mount its token`
- [ ] **Step 5:** When the owner says so: push, open the PR with the `mattpocock-skills:pr` body. Do not merge. The first real run (spec §11 step 5) is the owner's.

---

### Task 12: Pin the default images (after pergent v0.16.0 is released)

**Files:**
- Modify: `internal/config/config.go:34-37` (`defaultImage` and `defaultSecurityImage` become `...:v0.16.0@sha256:<digest>`, the digests of the 2 released multi-arch indexes)
- Modify: `internal/config/config_test.go`, `docs/reference/configuration.md`, `docs/upgrading.md` `## Unreleased` (the default images now carry a digest)
- [ ] **Step 1:** Add `TestDefaultImagesRunOnSubstrate`: `SubstrateImage` gives `""` for both defaults and the 2 tags are equal. Expected: FAIL.
- [ ] **Step 2:** Pin, then `go test ./internal/config/`. Expected: PASS.
- [ ] **Step 3: Commit**: `feat: pin the default images to pergent v0.16.0`
