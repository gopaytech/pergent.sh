# pergent.sh Substrate Backend Implementation Plan (Substrate, part 3 of 3: PR B)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run reviews and security scans as Agent Substrate actors for repositories and API clients that choose it, when an admin has switched Substrate on and the config has a `substrate` block.

**Architecture:** `internal/substrate` holds a gRPC client generated from the pinned Substrate proto, pure builders for templates and egress policies, and `Runner`, which implements `engine.AgentRunner` (part 2). The runner writes the same per-run objects a Job gets, in `substrate.secret_namespace`, plus a non-secret `actor-bundle.json`; the actor fetches its inputs from 2 new pergent.sh endpoints and reports its steps. The backend for each run is resolved at launch from the repository or API client setting, the admin switch and the config block, and stored in the `runner` column from part 2.

**Tech Stack:** Go 1.24.8, `google.golang.org/grpc` and `google.golang.org/protobuf` (new), client-go, pgx, React + TypeScript (web), Helm.

**Spec:** `docs/superpowers/specs/2026-12-11-substrate-backend-design.md` (all of it; §6.7.1 is the actor protocol, §6.8 the backend choice, §7 the failure table).

**Where this runs:** worktree `pergent.sh-substrate`, branch `feat/substrate-backend`, rebased on `origin/main` after part 2 (PR A) is merged. Part 1 (pergent v0.16.0) must be released: Task 1's version gate and Task 11's docs name it.

## Global Constraints

- Substrate API v1.0.1, `api/ateapi/v1/ateapi.proto`, copied with its Apache-2.0 header and the tag noted; generated Go package `github.com/gopaytech/pergent.sh/internal/substrate/ateapi` (override `go_package` with `--go_opt=M...`). The proto imports only `google/protobuf/descriptor.proto` and `timestamp.proto`.
- Only these RPCs are called: `CreateActorTemplate`, `GetActorTemplate`, `CreateActor`, `GetActor`, `ListActors`, `ResumeActor`, `DeleteActor`, `CreateActorEgressPolicy`, `GetActorEgressPolicy`, `UpdateActorEgressPolicy`.
- Auth: read `substrate.token_file` on every call (it rotates) as `authorization: Bearer <token>`; TLS with roots from `substrate.ca_file` and server name = the host of `substrate.address`.
- Config keys (spec §6.6), all under an optional `substrate` block: `address` (default `api.ate-system.svc:443`), `token_audience` (default `api.ate-system.svc`), `actor_callback_url` (default `callback_url`), `atespace` (required), `secret_namespace` (required, must differ from `jobs.namespace`), `worker_selector` (map, optional), `token_file` (default `/var/run/secrets/substrate/token`), `ca_file` (default `/var/run/secrets/substrate/ca.crt`).
- With the block present: `jobs.image` and `jobs.security_image` must be `repo:vX.Y.Z@sha256:<64 hex>` and at least `v0.16.0` (`ActorRunMinVersion = "v0.16.0"`, checked with `imageGate`). Without the block nothing new is checked.
- Template name `pergent-<review|security>-<first 10 hex of sha256 of the marshalled template spec>`; `ALREADY_EXISTS` is success; golden snapshots `GOLDEN_SNAPSHOT_MODE_DISABLED`; command `["/usr/local/bin/pergent", "actor-run", "--base-url=<actor_callback_url>"]`.
- Template literal env: `PERGENT_RESULT_TOKEN`, `OPENCODE_API_KEY` and (review only) `GIT_TOKEN` = `substrate.Placeholder` (`"pergent-substrate-placeholder"`); `SSL_CERT_FILE`, `GIT_SSL_CAINFO`, `NODE_EXTRA_CA_CERTS` = `/run/pergent/certs/ca.pem`. systemInfo: NAME at `/run/pergent/actor/actor-name`; trust bundles `egress-mitm.ate.dev` and `system-roots.ate.dev` at `/run/pergent/certs/ca.pem`.
- Actor name = the Job name the engine already picks (`kube.JobName`, `kube.SecurityJobName`, member names).
- Egress rules (spec §5): callback host (`http` or `https` by the URL scheme, port from the URL) gives `Authorization`, prefix `Bearer `, key `result-token`; model host gives `anthropic`: `x-api-key`, no prefix; any other provider: `Authorization`, prefix `Bearer `; key `llm-api-key`; git host and each linked-repo host (review only) gives `Authorization`, prefix `Basic `, key `git-basic` (= base64 of `user:token`, written by pergent.sh). URIs `ate-secret://k8s.io/default/<secret_namespace>/<name>-secrets/<key>`. No model rule when the Job gets no model key.
- **Model host when `base_url` is empty (planner's call):** a fixed table, `anthropic` gives `api.anthropic.com`, `openai` gives `api.openai.com`; any other provider with no `base_url` fails the launch with `this model has no base URL; set one to run it on Substrate`. This is the only launch-time refusal for a model.
- After the checkout status, remove every git rule with `UpdateActorEgressPolicy` (Get for uid and version first), then answer `{"wait_seconds": 12}`. If the update fails: delete the actor, failure `couldn't remove the git credential` at `StepClone`, answer 409 so the actor stops.
- Actor protocol: spec §6.7.1 exactly (paths, 409, `version: 1`, steps, 32768-byte tail).
- Backend choice: spec §6.8 exactly. Settings key `runBackend`, values `"kubernetes"`, `"substrate"`, `null`; maintainers change it on repositories; admins on API clients; the switch is admin only and refuses to turn on without the config block (400 `Substrate isn't configured: add the substrate block to the config file first.`). UI label for the choice: **Run on**, options **Jobs** and **Substrate**; off-switch hint `Substrate (turned off by an admin)`. Never the word "chosen" in UI copy.
- `RESOURCE_EXHAUSTED` on resume gives `kube.ErrNoCapacity` gives a review or member is postponed by `waitDelay` (30 s) with no attempt counted; a security scan goes back to `queued`.
- Migration `0063_substrate.sql`, additive only.
- Focused tests only locally; DB-gated tests run in CI. No local containers, no DB, no paid model. Public repo name scan before every push. Easy English. `git commit -s` + `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Push and PR on the owner's word; never merge.

## Review Focus

1. **A secret value in the bundle response.** The bundle endpoint must never return a credential key, even for a judge, an API review or a security scan; a test decodes every response shape and checks no byte sequence equal to the test git token, model key or result token appears (Task 7).
2. **The git rule still present when the agent starts.** A failed `UpdateActorEgressPolicy` must delete the actor and never answer a `wait_seconds`; a test makes Update fail and asserts DeleteActor was called and the response was 409 (Task 7).
3. **A repository set to Substrate while the switch is off or the block is missing** must run as a Job, and its stored runner must read `kubernetes` (Task 10).
4. **The final exit status after a passing result**: the run is already `reported`, but the status post must still be stored (the actor is not closed yet) (Task 7).
5. **A per-repo memory size never seen before** creates a second template, and a repeated launch with the same size reuses the first (`ALREADY_EXISTS` path) (Task 3 and Task 5).

---

### Task 1: The `substrate` config block

**Files:**
- Modify: `internal/config/config.go` (`fileConfig` :492-508: `Substrate *fileSubstrate`; `Config.Substrate *Substrate`; defaults in `Load`; `Validate` :914 calls `c.Substrate.check(c)`)
- Create: `internal/config/substrate.go` (`type Substrate`, `fileSubstrate`, `check`, `ActorRunMinVersion`, `checkImageTagAndDigest`)
- Test: `internal/config/substrate_test.go`, testdata files under `internal/config/testdata/`

**Interfaces:**
- Produces: `type Substrate struct { Address, TokenAudience, ActorCallbackURL, Atespace, SecretNamespace, TokenFile, CAFile string; WorkerSelector map[string]string }`; `Config.Substrate *Substrate` (nil = no block); `const ActorRunMinVersion = "v0.16.0"`.

- [ ] **Step 1: Write the failing tests**

| Test | Input | Expect |
|---|---|---|
| `TestSubstrateAbsent` | no block | `cfg.Substrate == nil`; images with plain tags still valid |
| `TestSubstrateDefaults` | block with `atespace`, `secret_namespace`, pinned images | `Address == "api.ate-system.svc:443"`, `TokenAudience == "api.ate-system.svc"`, `ActorCallbackURL == cfg.CallbackURL`, the 2 file defaults |
| `TestSubstrateRejects` (table) | missing atespace; missing secret_namespace; secret_namespace == jobs.namespace; `jobs.image` tag only; digest only; `v0.15.0@sha256:...`; `actor_callback_url` `ftp://x`; unknown key in the block | one error each, naming the key (`substrate.atespace`, `jobs.image`, ...) |
| `TestImageTagAndDigest` | `ghcr.io/gopaytech/pergent:v0.16.0@sha256:<64 hex>` | ok; and `ImageTag` of it is `v0.16.0` |

- [ ] **Step 2:** Run `go test ./internal/config/ -run 'Substrate|TagAndDigest' -v`. Expected: FAIL (undefined).
- [ ] **Step 3:** Implement. `checkImageTagAndDigest(key, image string) error` checks the `@sha256:` part (64 lowercase hex) and a tag, then `imageGate(image, ActorRunMinVersion)`; errors name `key`.
- [ ] **Step 4:** Run `go test ./internal/config/ -v`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(config): add the optional substrate block`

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
  - `func Dial(cfg config.Substrate) (*grpc.ClientConn, API, error)`
  - `type tokenCreds struct{ file string }` implementing `credentials.PerRPCCredentials` (`RequireTransportSecurity() == true`).

- [ ] **Step 1: Write the failing tests** over `bufconn` with a fake `ateapi.ControlServer`:
  - `TestTokenReadEachCall`: token file `a`, call, rewrite to `b`, call gives the fake saw `Bearer a` then `Bearer b`.
  - `TestDialRefusesBadCA`: `ca_file` with no PEM gives `Dial` error naming `substrate.ca_file`.
- [ ] **Step 2:** `make substrate-proto` (needs a local `protoc`; install with the OS package manager if missing: a dev tool, not a container), then `go test ./internal/substrate/ -run 'Token|BadCA' -v`. Expected: FAIL (client missing).
- [ ] **Step 3:** Implement `client.go`.
- [ ] **Step 4:** `go build ./... && go test ./internal/substrate/ -v`. Expected: PASS.
- [ ] **Step 5: Commit**: `feat(substrate): add the generated ateapi client`

---

### Task 3: Template and egress policy builders

**Files:**
- Create: `internal/substrate/template.go`, `internal/substrate/egress.go`
- Test: `internal/substrate/template_test.go`, `internal/substrate/egress_test.go`

**Interfaces:**
- Consumes: `ateapi` types (Task 2), `config.Substrate` (Task 1), `kube.JobParams`, `kube.SecurityJobParams`.
- Produces:
  - `const Placeholder = "pergent-substrate-placeholder"`, `const KeyGitBasic = "git-basic"`
  - `type Kind string` with `KindReview = "review"`, `KindSecurity = "security"`
  - `func Template(kind Kind, image string, res corev1.ResourceRequirements, callbackURL string) *ateapi.ActorTemplate` (name set as in Global Constraints)
  - `type EgressInput struct { CallbackURL, SecretNamespace, SecretName string; Provider, BaseURL string; HasModelKey bool; GitURLs []string }`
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
- Create: `internal/store/substrate_switch.go` (modelled on `security_switch.go`)
- Modify: `internal/store/security.go` (`UnclaimSecurityScan`)
- Test: `internal/store/actors_test.go`, `internal/store/substrate_switch_test.go`, additions to `dashboard_test.go`, `apiclients_test.go`, `security_test.go`

Migration content:

```sql
CREATE TABLE actor_runs (
    name       text        PRIMARY KEY,
    kind       text        NOT NULL CHECK (kind IN ('review', 'security')),
    token_hash bytea       NOT NULL,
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
ALTER TABLE repo_defaults ADD COLUMN substrate_enabled boolean;
ALTER TABLE dashboard_repos ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));
ALTER TABLE api_clients ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));
```

**Interfaces:**
- Produces:
  - `func (s *Store) OpenActor(ctx context.Context, name, kind string, tokenHash []byte, now time.Time) error` (upsert: a relaunch with the same name replaces the hash and clears `closed_at`)
  - `func (s *Store) CloseActor(ctx context.Context, name string, now time.Time) error`
  - `type ActorRun struct { Name, Kind string; TokenHash []byte; Closed bool }`; `func (s *Store) ActorRun(ctx context.Context, name string) (ActorRun, bool, error)`
  - `type ActorOwner struct { Recorded, Running bool; RunID, ScanID string }`; `func (s *Store) ActorOwner(ctx context.Context, name string) (ActorOwner, error)` (looks up `job_name` in `runs`, `review_members`, `security_scans`)
  - `type ActorStatus struct { Step string; ExitCode int; LogTail string; UpdatedAt time.Time }`; `func (s *Store) PutActorStatus(ctx context.Context, name string, st ActorStatus) error` (refuses with `ErrActorClosed` when closed); `func (s *Store) ActorStatuses(ctx context.Context, name string) (map[string]ActorStatus, error)`
  - `func (s *Store) OpenActorsOlderThan(ctx context.Context, before time.Time) ([]string, error)`
  - `func (s *Store) SubstrateEnabled(ctx context.Context) (bool, error)` (NULL = false); `func (s *Store) SetSubstrateEnabled(ctx context.Context, on bool, now time.Time) (changed bool, err error)` (writes only its own column, as the security switch does)
  - `func (s *Store) UnclaimSecurityScan(ctx context.Context, id string) error` (`running` gives `queued`, clearing what `ClaimSecurityScan` and `StartSecurityJob` set; read both to list the columns)
- [ ] **Step 1: Write the failing tests** (DB-gated): open, status put and read, close then put gives `ErrActorClosed`; reopen clears `closed_at`; `ActorOwner` for a run, a member, a scan, an unknown name (`Recorded false`) and a finished run (`Running false`); the switch default false and `changed` semantics; another `repo_defaults` writer (the admin defaults save) leaves `substrate_enabled` alone; `RunBackend` round trip on a repo row and an API client; `UnclaimSecurityScan` puts a claimed scan back and `ClaimSecurityScan` takes it again.
- [ ] **Step 2:** `go vet ./internal/store/`. Expected: FAIL (undefined).
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go build ./... && go vet ./internal/store/ && go test ./internal/store/ -run 'Actor|Substrate|RunBackend|Unclaim' -v`. Expected: clean; tests PASS in CI.
- [ ] **Step 5: Commit**: `feat(store): add actor runs, actor status and the Substrate switch`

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
  - `type ActorSpec struct { Args []string; Env map[string]string; Checkout *ActorCheckout; Mounts []ActorMount; Downloads []ActorDownload }`; `ActorCheckout{Script string; Env map[string]string; Dir string}`; `ActorMount{Path, Object, Key string}` (Object `"configmap"` or `"files"`, the key the Job mounts at Path); `ActorDownload{URL, Path string}`. Non-secret only: env that the Job takes from a Secret is left out.
  - `func ReviewActorSpec(p JobParams) ActorSpec`, `func SecurityActorSpec(p SecurityJobParams) ActorSpec`
  - `type Runner struct { API API; Kube kubernetes.Interface; Store ActorStore; Cfg config.Substrate; Now func() time.Time }`, where `ActorStore` is the subset of store methods from Task 4 it uses.
  - `func (r *Runner) Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error`
  - `func (r *Runner) LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error`
- Launch order (any failure after an object exists runs the same cleanup `Delete` does):
  1. Credential Secret `<name>-secrets` in `secret_namespace` with the extra key `git-basic` and annotation `pergent.sh/deadline` (RFC 3339, launch time + `kube.Deadline`); inputs ConfigMap with an extra key `actor-bundle.json` (the `ActorSpec` as JSON); the files Secret for an API review; for a security scan its secret and prior-state object.
  2. `OpenActor(name, kind, sha256(resultToken))` (hash the way `callback.go` checks tokens).
  3. `CreateActorTemplate`, `ALREADY_EXISTS` is fine.
  4. `CreateActor` (worker selector from config), `ALREADY_EXISTS` gives `kube.ErrAlreadyExists`.
  5. `CreateActorEgressPolicy` from `EgressRules`.
  6. `ResumeActor`; `RESOURCE_EXHAUSTED` gives cleanup, then return an error wrapping `kube.ErrNoCapacity`.

- [ ] **Step 1: Write the failing tests**
  - `TestBuildJobUnchanged` (kube): a JSON golden of `BuildJob`, `BuildSecurityJob` and a judge Job for 4 fixed `JobParams` shapes, taken **before** the refactor (commit the golden first), still equal after.
  - `TestReviewActorSpecNoSecrets` (kube): no `Env` key is `GIT_TOKEN`, `OPENCODE_API_KEY` or `PERGENT_RESULT_TOKEN`; `Args[0] == "agent"`; the judge's reviewer fetches appear as `Downloads`. `TestSecurityActorSpecNoProxy`: with `p.Proxy` set, `Env` has no `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, their lower-case forms or `PERGENT_SCAN_KEEP_PROXY` (spec §5: the gateway is the only way out).
  - `TestLaunchOrder` (substrate, fake `API` + fake clientset + fake store): calls in the order above; the Secret is in `secret_namespace`; `git-basic` = base64 of `user:token`; deadline annotation set; `actor-bundle.json` contains no secret value.
  - `TestLaunchNoCapacity`: Resume returns `RESOURCE_EXHAUSTED` gives `errors.Is(err, kube.ErrNoCapacity)`; actor deleted; objects deleted; actor run closed.
  - `TestLaunchAlreadyExists`: CreateActor returns `ALREADY_EXISTS` gives `errors.Is(err, kube.ErrAlreadyExists)`.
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
  - `func (r *Runner) Sweep(ctx context.Context, now time.Time) error`: for each `OpenActorsOlderThan(now - 15m)` whose `ActorOwner` is not running, `Delete`; for each actor from `ListActors` named `pergent-*` with no open actor run, `DeleteActor`.
- [ ] **Step 1: Write the failing tests**: one table test row per line of the table above; `TestDeleteNotFoundOK`; `TestLogsCut`; `TestSweepDeletesOrphans` (an open actor run whose scan finished is deleted; a young one is kept; a stray `pergent-x` actor is deleted; an actor named `other-x` is left).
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
- Modify: `internal/dashboard/api_read.go:1511` (`"runBackend"` view, plus a top-level `substrateAvailable bool` in the repository settings view = switch on and block present)
- Create: `internal/dashboard/api_substrate_switch.go` (GET and PUT `/api/admin/substrate`, body `{"enabled": bool}`, audit `substrate_enabled` / `substrate_disabled` only when changed; PUT on with no block gives 400 with the Global Constraints text); register in `api_operator.go` next to `:96-97`
- Modify: `internal/dashboard/api_clients.go` (`APIClientEdit.runBackend`, `APIClientView.runBackend`; validated in `checkAPIClientFields`; same switch-off refusal)
- Modify: `internal/dashboard/view.go`, `openapi.yaml` (the switch path and 2 schemas near `:6041`/`:7784`/`:8149`; `runBackend` in the repo settings schemas and the API client schemas; the key list prose at `:1709`), `internal/dashboard/openapi_test.go` (:940, :1145 entries)
- Test: `internal/dashboard/api_substrate_switch_test.go`, additions to `api_write_test.go`, `api_read_test.go`, `api_clients_test.go`
- [ ] **Step 1: Write the failing tests**: maintainer PUT `{"runBackend":"substrate"}` with the switch on gives 200 and stored, audit detail `runBackend=substrate`; viewer gives 403 as for other keys; switch off gives 409 with the text above; `{"runBackend":"docker"}` gives 400; reset clears it; GET shows `runBackend` and `substrateAvailable`; switch PUT as non-admin gives 404 (admin route); switch on without the block gives 400; API client edit with `runBackend` round trip; openapi test passes with the new schemas.
- [ ] **Step 2:** `go test ./internal/dashboard/ -run 'RunBackend|SubstrateSwitch|APIClient|OpenAPI' -v`. Expected: FAIL.
- [ ] **Step 3:** Implement. The dashboard needs to know whether the block is present: pass `SubstrateConfigured bool` into the dashboard struct from `main.go`.
- [ ] **Step 4:** Same command. Expected: PASS (DB-gated in CI).
- [ ] **Step 5: Commit**: `feat(dashboard): let maintainers pick Substrate per repository`

---

### Task 9: Backend choice, web

**Files:**
- Modify: `web/src/api.ts` (`RepoSettings.runBackend: SettingView<"kubernetes" | "substrate" | null>`, `substrateAvailable: boolean`; `SubstrateSwitchView = { enabled: boolean }`; `APIClientView.runBackend`)
- Modify: `web/src/pages/RepositorySettings.tsx` (a **Run on** `NativeSelect` with **Jobs** / **Substrate**, modelled on the `blockingStatus` select at :836-854 but without the admin gate; shown only when `substrateAvailable` or the stored value is `substrate`; when the value is `substrate` and `substrateAvailable` is false, the select is disabled with the hint `Substrate (turned off by an admin)`)
- Modify: `web/src/pages/AdminSettings.tsx` (a **Substrate** switch next to the security scans switch :145-185; turning it off asks `Repositories set to Substrate will run as Jobs until you turn this back on.` with `window.confirm`)
- Modify: `web/src/pages/ApiClientFields.tsx`, `ApiClient.tsx`, `ApiClients.tsx` (the same **Run on** select in `ClientFields`)
- Modify: `web/src/test/fixtures.ts` (:351, :617, :637 and every `RepoSettings` / `APIClientView` fixture)
- Test: `RepositorySettings.test.tsx`, `AdminSettings.test.tsx`, `ApiClient.test.tsx` (:53 body gains `runBackend`), `ApiClients.test.tsx`
- [ ] **Step 1: Write the failing tests**: a maintainer picks **Substrate** gives the PUT body is exactly `{ runBackend: "substrate" }`; the select is absent when `substrateAvailable` is false and the value is null; disabled with the hint when the value is `substrate` and unavailable; the admin switch PUTs `{enabled: true}` and asks before turning off; the API client form sends `runBackend`.
- [ ] **Step 2:** `cd web && npx vitest run src/pages/RepositorySettings.test.tsx src/pages/AdminSettings.test.tsx src/pages/ApiClient.test.tsx src/pages/ApiClients.test.tsx`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command, then `npx tsc --noEmit`. Expected: PASS, no type errors.
- [ ] **Step 5: Commit**: `feat(web): add the Run on setting and the Substrate switch`

---

### Task 10: Engine wiring

**Files:**
- Modify: `internal/engine/runner.go` (`Engine.Substrate AgentRunner` field, `nil` without the block; `agentRunner("substrate")` gives `e.Substrate` or `nil, errNoSubstrate`; `var _ AgentRunner = (*substrate.Runner)(nil)`; `func resolveRunner(value string, switchOn, configured bool) string`)
- Modify: `internal/engine/dispatch.go` (set `d.runner` from `resolveRunner(repo.RunBackend, ...)`; on `errors.Is(err, kube.ErrNoCapacity)` gives `d.postpone(ctx, e.now().Add(waitDelay))`, no attempt; on Substrate, `JobParams.ResultURL`, `GraphURL` and the judge's reviewer URLs use `actor_callback_url` instead of `callback_url`)
- Modify: `internal/engine/apireview.go` (`client.RunBackend`), `internal/engine/multi_review.go` (members and the judge take the run's runner), `internal/engine/security.go` (the repo's value; `ErrNoCapacity` gives `Store.UnclaimSecurityScan`; `SourceURL` and `ResultURL` from `actor_callback_url`)
- Modify: the periodic loop that calls `watch` (`internal/engine/watch.go`): call `Substrate.(*substrate.Runner).Sweep` at most every 5 minutes when `e.Substrate != nil`
- Modify: `cmd/pergent-sh/main.go` (when `cfg.Substrate != nil`: `substrate.Dial`, build the `Runner`, set `Engine.Substrate`, `Server.Actors`, `Dashboard.SubstrateConfigured`)
- Modify: `internal/engine/runner_test.go` (part 2's `TestWatchUnknownRunnerWaits` becomes `TestWatchSubstrateNotConfiguredWaits`: runner `substrate`, `e.Substrate == nil` gives watch waits while the token is valid; keep part 2's expired-token failure tests passing with `e.Substrate == nil`; `Engine.DeleteAgentJob` from part 2 gets the substrate case through `agentRunner`, so removing an API client deletes its actors)
- Test: `internal/engine/runner_test.go`, `dispatch_test.go`, `security_test.go`
- [ ] **Step 1: Write the failing tests**
  - `TestResolveRunner` (table): `("substrate", true, true)` gives `substrate`; `("substrate", false, true)`, `("substrate", true, false)`, `("", true, true)`, `("kubernetes", true, true)` gives `kubernetes`.
  - `TestDispatchSubstrateStoresRunner`: a fake `AgentRunner` as `e.Substrate`, repo set to `substrate`, switch on gives the fake's `Launch` was called, not the Job path; the run reads back `Runner == "substrate"`; `ResultURL` starts with the actor callback URL.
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
- Modify: `charts/pergent-sh/values.yaml` (a `substrate:` section: `enabled: false`, `tokenAudience: api.ate-system.svc`, `caConfigMap: ""`, `secretNamespace: ""`; helm-docs comments; a commented `config.substrate` example near :95-105)
- Modify: `charts/pergent-sh/templates/deployment.yaml` (when enabled: a projected volume with a `serviceAccountToken` (audience `tokenAudience`, path `token`) and either a `clusterTrustBundle` (signerName `servicedns.podcert.ate.dev/identity`, path `ca.crt`) or the `caConfigMap` key `ca.crt`, mounted at `/var/run/secrets/substrate`)
- Modify: `charts/pergent-sh/templates/rbac.yaml` (when enabled: Role + RoleBinding in `secretNamespace` for secrets and configmaps `create,get,list,delete`)
- Modify: `charts/pergent-sh/templates/_helpers.tpl` (`pergent-sh.validate`: enabled needs `config.substrate`, `secretNamespace` equal to `config.substrate.secret_namespace` and different from `.Release.Namespace`)
- Modify: `.github/workflows/ci.yml` (chart checks :97-126: render with `substrate.enabled=true` and grep for the projected token audience and the Role in the secret namespace)
- Create: `docs/concepts/substrate.md` (what it is, what changes for secrets, operator prerequisites from spec §6.6, the config block, the chart values, the **Run on** setting and the switch, what logs look like, the known gaps from spec §10, including no disk limit on the work directory, and the rule of one pergent.sh install per atespace)
- Modify: `docs/upgrading.md` `## Unreleased` (new config block and chart values; migration 0063 only adds; rollback: remove the `substrate` block first because the previous release refuses unknown keys), the config reference page, `README.md` docs index
- Then `make readme` for the chart README (helm-docs 1.14.2).
- [ ] **Step 1:** `helm lint charts/pergent-sh -f charts/pergent-sh/ci-values.yaml` and `helm template` with `--set substrate.enabled=true,...` render; the new CI greps pass when run by hand.
- [ ] **Step 2:** `prose-slop-check` exits 0 on every changed doc.
- [ ] **Step 3:** The private-name scan and the local-path and email scan from the pergent-developer memory, on the tree and on the changed files. Both print nothing.
- [ ] **Step 4: Commit**: `docs: add the Substrate backend guide and chart values`
- [ ] **Step 5:** When the owner says so: push, open the PR with the `mattpocock-skills:pr` body. Do not merge. The first real run (spec §11 step 5) is the owner's.
