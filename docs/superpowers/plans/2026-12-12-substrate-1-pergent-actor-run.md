# pergent `actor-run` Implementation Plan (Substrate, part 1 of 3)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `pergent actor-run` to the pergent CLI, so a Substrate actor that has no env or args of its own can fetch its inputs from pergent.sh, clone, run the same `pergent` command a Job runs, and report its exit.

**Architecture:** A new package `internal/actor` holds the HTTP client (bundle, downloads, status) and the local steps (write files, run the checkout script, run the inner command and keep a log tail). `cmd/actor_run.go` wires them in the style of `cmd/scan.go`: a `*Main` wrapper that calls `os.Exit`, and a testable `run*` function with injected dependencies. The inner command is a child process of the same binary (`os.Executable()`), so its exit code and output are captured without touching `runAgent` or `runScan`.

**Tech Stack:** Go 1.24.8, standard library only (`net/http`, `os/exec`, `encoding/json`). No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-11-substrate-backend-design.md` in the pergent.sh repo, §5, §6.7 and §6.7.1 (the actor protocol). §6.7.1 is binding: field names, status codes, paths and numbers are copied from it.

**Where this runs:** the **pergent** repo (`github.com/gopaytech/pergent`, branch `master`), in a worktree of its own (`superpowers:using-git-worktrees`). The local checkout was 44 commits behind `origin/master` on 2026-12-12: branch from `origin/master`, never from the local `master`.

## Global Constraints

- Module `github.com/gopaytech/pergent`, `go 1.24.8`; no new module dependency.
- Subcommands are dispatched by hand in `cmd/main.go:33-48` (`if os.Args[1] == "..."`); no cobra.
- `--base-url` is required and must be an `http` or `https` URL with a host and no user info; `--name-file` defaults to `/run/pergent/actor/actor-name`.
- Every request sends `Authorization: Bearer <PERGENT_RESULT_TOKEN>`; the value is used as read, never logged, never written to a file, and `scrub`bed from errors as `internal/result/deliver.go` does.
- Bundle: 200 is used, 409 is retried every 2 s for up to 60 s, any other status ends the run; `version != 1` ends the run.
- Bundle `env` never replaces a variable already in the process environment.
- Status bodies: `{"step":"bundle"|"checkout"|"exit","exit_code":N,"log_tail":"..."}`; `log_tail` is the last 32768 bytes of combined output; setup failure posts step `bundle` with exit code 70.
- A failed status post never changes the exit code. Status posts retry with `internal/result`'s delays (2 s, 4 s, 8 s; 30 s per request; 429 and >= 500 and network errors retried; other 4xx not).
- The HTTP client never follows redirects (same `CheckRedirect` as `internal/result/deliver.go:31`).
- File paths in `files` and `downloads` must be absolute and clean (`filepath.Clean(p) == p`, no `..` segment); anything else ends the run before any file is written.
- The checkout script runs as `sh -ec <script>` in `checkout.dir`, with the process env plus `checkout.env` (same no-replace rule).
- Public repo: no employer, product, team, colleague or internal cluster names anywhere (code, tests, docs, commits). Run the private-name scan from the pergent-developer memory before every push.
- Only focused test packages run locally (`go test ./internal/actor/` and `go test ./cmd/ -run ActorRun`); the full suite runs in CI. No containers.
- Commits: `git commit -s`, message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Commit only inside this plan's tasks; push, PR, tag and release only on the owner's word.

## Review Focus

1. **The placeholder token must survive.** The bundle's `env` carrying `PERGENT_RESULT_TOKEN`, `OPENCODE_API_KEY` or `GIT_TOKEN` must not replace the template's value; a test sends all three and asserts the inner command sees the process values (Task 2).
2. **A hostile path in `files` or `downloads`** (`../etc/passwd`, `in/x`, `/in/../x`) must stop the run with status `bundle` / 70 before anything is written (Task 2).
3. **pergent.sh slow to record the job name**: 409 for 10 s then 200 must succeed; 409 for longer than 60 s must end with `bundle` / 70 (Task 1).
4. **A huge or binary inner output** must not grow memory without limit: the tail keeps exactly the last 32768 bytes, and multi-byte UTF-8 cut at the start is still sent as valid JSON (Task 2).
5. **pergent.sh unreachable for the final status** must not turn a passing review (inner exit 0) into a failure: exit code stays 0 (Task 3).

---

### Task 1: `internal/actor` client: bundle, downloads, status

**Files:**
- Create: `internal/actor/client.go`
- Test: `internal/actor/client_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces:
  - `type Bundle struct { Version int `json:"version"`; Args []string `json:"args"`; Env map[string]string `json:"env"`; Files []File `json:"files"`; Downloads []Download `json:"downloads"`; Checkout *Checkout `json:"checkout"` }`
  - `type File struct { Path string `json:"path"`; Mode uint32 `json:"mode"`; Data []byte `json:"data"` }` (`[]byte` so `encoding/json` decodes the base64)
  - `type Download struct { URL string `json:"url"`; Path string `json:"path"` }`
  - `type Checkout struct { Script string `json:"script"`; Env map[string]string `json:"env"`; Dir string `json:"dir"` }`
  - `type Status struct { Step string `json:"step"`; ExitCode int `json:"exit_code"`; LogTail string `json:"log_tail"` }`; constants `StepBundle = "bundle"`, `StepCheckout = "checkout"`, `StepExit = "exit"`, `ExitSetup = 70`.
  - `type Client struct { BaseURL, Name, Token string; HTTP *http.Client; Sleep func(time.Duration) }` (nil `HTTP` = the no-redirect client; nil `Sleep` = `time.Sleep`)
  - `func (c *Client) Bundle(ctx context.Context) (Bundle, error)`
  - `func (c *Client) Download(ctx context.Context, d Download) ([]byte, error)`
  - `func (c *Client) PostStatus(ctx context.Context, s Status) (waitSeconds int, err error)`

- [ ] **Step 1: Write the failing tests** with `httptest.NewServer` and a recording `Sleep`:

| Test | Server | Assert |
|---|---|---|
| `TestBundleOK` | 200 with a v1 body, one file `data` = base64 of `hi` | fields decoded; `File.Data == []byte("hi")`; request path `/actors/pergent-review-abc/bundle`; header `Authorization: Bearer tok` |
| `TestBundleRetries409` | 409 five times, then 200 | no error; `Sleep` called 5 times with `2*time.Second` |
| `TestBundleGivesUpAfter60s` | always 409 | error; `Sleep` total == 60 s (30 calls) |
| `TestBundleOtherStatusFails` | 401 | error at once; `Sleep` not called; error text has no `tok` |
| `TestBundleVersion` | 200 with `"version": 2` | error mentioning `version 2` |
| `TestBundleNoRedirect` | 302 to another server | error; other server got no request |
| `TestDownload` | 200 body `graph` at `/runs/r1/graph` | returns `graph`; bearer header sent |
| `TestPostStatus` | 200 `{"wait_seconds":12}` | returns 12; body JSON equals the `Status` sent; path `/actors/<name>/status` |
| `TestPostStatusRetries` | 503, 503, 200 | returns no error after 2 retries (shrink the retry delays in the test as `deliver_test.go` does) |

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/actor/ -run 'Bundle|Download|PostStatus' -v`
Expected: FAIL (package does not compile: `undefined: Client`).

- [ ] **Step 3: Implement `client.go`.** Mirror `internal/result/deliver.go` for the no-redirect client, the per-request 30 s timeout, the retry delays and `scrub(err, token)` (copy the small helpers rather than export them from `internal/result`). `Bundle` loops on 409 with `Sleep(2*time.Second)` until 60 s of sleeps have passed. `Download` and `Bundle` do not retry other statuses.

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/actor/ -run 'Bundle|Download|PostStatus' -v`
Expected: PASS.

- [ ] **Step 5: Commit**: `feat(actor): add the bundle and status client`

---

### Task 2: `internal/actor` local steps: files, env, checkout, inner command

**Files:**
- Create: `internal/actor/steps.go`, `internal/actor/tail.go`
- Test: `internal/actor/steps_test.go`, `internal/actor/tail_test.go`

**Interfaces:**
- Consumes: `Bundle`, `File`, `Download`, `Checkout` from Task 1.
- Produces:
  - `func CheckPaths(b Bundle) error`: every `Files[i].Path` and `Downloads[i].Path` absolute and clean.
  - `func WriteFiles(files []File) error`: `MkdirAll(dir, 0o755)`, write with `fs.FileMode(f.Mode)` (0 means `0o644`).
  - `func MergeEnv(base []string, add map[string]string) []string`: `base` plus each `add` key not already in `base`; sorted additions for a stable result.
  - `type Tail struct` with `func NewTail(max int) *Tail`, `Write(p []byte) (int, error)`, `String() string` (valid UTF-8: drop a broken leading rune).
  - `const TailBytes = 32768`
  - `func RunCheckout(ctx context.Context, c Checkout, env []string, out io.Writer) (exitCode int, err error)`: `sh -ec c.Script`, `Dir = c.Dir` (created if missing), stdout and stderr to `out`.
  - `func RunInner(ctx context.Context, exe string, args, env []string, out io.Writer) (exitCode int, err error)`: `err` only when the process could not start; a non-zero exit is `exitCode`, `err == nil`.

- [ ] **Step 1: Write the failing tests**

```go
func TestCheckPathsRefuses(t *testing.T) // each of "in/x", "/in/../x", "/in//x", "" in Files, then in Downloads gives error naming the path
func TestCheckPathsAccepts(t *testing.T) // "/in/instructions.md", "/workspace/.pergent/graph.json" gives nil
func TestWriteFiles(t *testing.T)        // t.TempDir()-rooted absolute paths; nested dir created; mode 0o600 kept; mode 0 gives 0o644
func TestMergeEnvKeepsBase(t *testing.T) // base has PERGENT_RESULT_TOKEN=PLACEHOLDER, OPENCODE_API_KEY=PLACEHOLDER, GIT_TOKEN=PLACEHOLDER;
                                         // add has the same 3 keys with "real" values plus OPENCODE_MODEL=m
                                         // gives the 3 keep PLACEHOLDER; OPENCODE_MODEL=m appended
func TestTailKeepsLast(t *testing.T)     // NewTail(8); write "0123456789abc" in 3 writes gives String() == "56789abc"
func TestTailValidUTF8(t *testing.T)     // NewTail(4); write "xé€" gives utf8.ValidString(String())
func TestRunCheckout(t *testing.T)       // script "echo out; echo err >&2; exit 3" gives exitCode 3, err nil, out has both lines
func TestRunCheckoutSetsDir(t *testing.T)// script "pwd" with Dir in t.TempDir() gives out contains Dir; env FOO from add visible
func TestRunInnerExitCode(t *testing.T)  // exe "/bin/sh", args ["-c","exit 7"] gives 7, nil
func TestRunInnerNoBinary(t *testing.T)  // exe "/nope" gives err != nil
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/actor/ -run 'CheckPaths|WriteFiles|MergeEnv|Tail|RunCheckout|RunInner' -v`
Expected: FAIL (undefined names).

- [ ] **Step 3: Implement `steps.go` and `tail.go`.** `Tail` is a fixed-size ring or a slice trimmed after each write; memory never exceeds `max` plus one write.

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/actor/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**: `feat(actor): add file, env, checkout and inner command steps`

---

### Task 3: `pergent actor-run` command

**Files:**
- Create: `cmd/actor_run.go`
- Modify: `cmd/main.go:33-48` (one more `if` block: `actor-run` gives `actorRunMain(os.Args[2:])`)
- Modify: the usage text that lists subcommands (find it next to the `scan` usage in `cmd/main.go`)
- Create: `docs/concepts/actor-run.md`; link it from the docs index that lists `agent-mode.md`
- Test: `cmd/actor_run_test.go`

**Interfaces:**
- Consumes: everything Tasks 1 and 2 produce.
- Produces:
  - `func actorRunMain(args []string)` gives `os.Exit(runActorRun(context.Background(), args, actorRunDeps{}))`
  - `func runActorRun(ctx context.Context, args []string, d actorRunDeps) int`
  - `type actorRunDeps struct { Getenv func(string) string; Environ func() []string; Stderr io.Writer; Executable func() (string, error); HTTP *http.Client; Sleep func(time.Duration) }` (nil = real)
  - `func parseActorRun(args []string) (baseURL, nameFile string, usageErr string)`

Flow of `runActorRun` (the order is the spec's):

```text
parse flags; read and TrimSpace the name file             -> usage error: exit 2, no status
token := Getenv("PERGENT_RESULT_TOKEN")                   -> empty: exit 2, no status
bundle; CheckPaths; WriteFiles; each download -> file     -> any error: post {bundle, 70, tail}; exit 70
env := MergeEnv(Environ(), bundle.Env)
if bundle.Checkout != nil:
    code := RunCheckout(...); wait := post {checkout, code, tail}
    if code != 0: exit code
    Sleep(wait seconds)
code := RunInner(Executable(), bundle.Args, env, out)     -> start error: post {exit, 70, tail}; exit 70
post {exit, code, tail}; exit code
```

`out` is an `io.MultiWriter(Stderr, tail)`, so the worker log still has everything.

- [ ] **Step 1: Write the failing tests** with a fake pergent.sh (`httptest.NewServer`) that records requests, a temp name file, `Executable` returning `/bin/sh`, and `Sleep` recording:

| Test | Setup | Assert |
|---|---|---|
| `TestActorRunReview` | bundle with checkout script `exit 0`, args `["-c","echo hi; exit 0"]`, status answers `wait_seconds: 12` | exit 0; status posts in order `checkout/0`, `exit/0`; `Sleep(12s)` called once; exit tail contains `hi` |
| `TestActorRunSecurity` | `checkout: null`, args exit 4 | exit 4; one status post `exit/4`; no `Sleep` |
| `TestActorRunCheckoutFails` | checkout script `exit 5` | exit 5; one post `checkout/5`; inner never ran (a marker file it would write is absent) |
| `TestActorRunBadPath` | a file path `in/x` | exit 70; one post `bundle/70`; nothing written under the temp root |
| `TestActorRunBundle401` | bundle answers 401 | exit 70; post `bundle/70` attempted |
| `TestActorRunStatusDown` | status always 503, inner exit 0 | exit 0 (Review Focus 5) |
| `TestActorRunUsage` | no `--base-url`; then `--base-url=ftp://x`; then `--base-url=https://u:p@x` | exit 2 each, no request made |
| `TestActorRunNoToken` | `PERGENT_RESULT_TOKEN` empty | exit 2, no request made |
| `TestActorRunEnvKept` | process env `OPENCODE_API_KEY=PLACEHOLDER`, bundle env `OPENCODE_API_KEY=real`, args `["-c","printf %s \"$OPENCODE_API_KEY\""]` | exit tail is exactly `PLACEHOLDER` |

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./cmd/ -run ActorRun -v`
Expected: FAIL (`undefined: runActorRun`).

- [ ] **Step 3: Implement `cmd/actor_run.go` and the `main.go` dispatch.** The inner args are passed as is: the bundle's `args[0]` is the subcommand (`agent` or `scan`).

- [ ] **Step 4: Run the tests**

Run: `go test ./cmd/ -run ActorRun -v && go test ./internal/actor/ && go vet ./cmd/ ./internal/actor/`
Expected: PASS, vet clean.

- [ ] **Step 5: Write `docs/concepts/actor-run.md`** in easy English: what it is for (a pergent.sh run on Agent Substrate), the 2 flags, the protocol table from spec §6.7.1, the exit codes (inner code, 2 usage, 70 setup), and that it holds no secret: the token values are placeholders the egress gateway replaces. Gate: `python3 ~/Documents/personal/github/workflow/skills/prose-slop-check/check.py docs/concepts/actor-run.md` exits 0.

- [ ] **Step 6: Commit**: `feat: add pergent actor-run for Agent Substrate actors`

---

### Task 4: Open the PR (owner's word only), then release v0.16.0 (owner's word only)

- [ ] **Step 1:** The private-name scan and the local-path and email scan from the pergent-developer memory, on the tree and on `git diff --name-only origin/master`. Both print nothing.
- [ ] **Step 2:** When the owner says so: push the branch, open a PR to `master` with the `mattpocock-skills:pr` body. Never merge it.
- [ ] **Step 3:** After the owner merges and asks for the release: annotated tag `v0.16.0` on the merge commit, push the tag, check the `release.yml` run is green and both images (`ghcr.io/gopaytech/pergent:v0.16.0` and `pergent-security:v0.16.0`) list amd64 and arm64. Record both image digests: part 3 needs them in the form `repo:v0.16.0@sha256:<digest>`.
