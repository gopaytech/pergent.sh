# Test a Model Entry Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A **Test** button for model entries, in the add and edit forms and on saved entries, that sends one fixed request and shows the HTTP status, the time and (for admins) the body.

**Architecture:** A small package `internal/modelcheck` builds the fixed request from provider, model, base URL and key, sends it, and returns status, time and a short redacted body. Four dashboard routes call it for global and team entries, in a form or saved. The web gets one `ModelTest` part used in both forms and on both lists. Save gains the "type the key again" rule.

**Tech Stack:** Go (net/http, httptest), React + TanStack Query + Tailwind, Vitest.

**Spec:** `docs/superpowers/specs/2026-12-18-model-test-design.md`

## Global Constraints

- Only base URL, model and key come from the entry. Method, path, headers and body are fixed.
- OpenAI-compatible body: `{"model": "<model>", "messages": [{"role": "user", "content": "Reply with OK"}]}`, no token limit. Anthropic body: same message and `"max_tokens": 16`, headers `x-api-key` and `anthropic-version: 2023-06-01`.
- Provider table: `openai` `https://api.openai.com/v1`, `google` `https://generativelanguage.googleapis.com/v1beta/openai`, `deepseek` `https://api.deepseek.com/v1`, `openrouter` `https://openrouter.ai/api/v1`, `groq` `https://api.groq.com/openai/v1`, `mistral` `https://api.mistral.ai/v1`, `xai` `https://api.x.ai/v1`. `anthropic` with no base URL: `https://api.anthropic.com/v1/messages`.
- Time limit 30 seconds. No redirects followed. Body at most 4 KiB, every copy of the key replaced by `[REDACTED]`.
- Texts, verbatim: `pergent cannot test this provider without a base URL`, `type the key again to test with a new base URL`, `type the key again to use a new base URL`, `a test is already running`, `apiKey is required`, `cannot reach the host`, `no answer in 30 seconds`, `Sent from the pergent.sh server. Review Jobs may reach the provider by another network path.`
- Page results by status: 2xx `Passed`, 429 `Key accepted, rate-limited`, 401/403 `Key rejected`, 404 `Model or URL not found`, 5xx `Provider error, try again later`, 0 the reason, other `Failed`. Line form: `<result> · <status> · <s> s`.
- A team maintainer never gets a body, and for status 0 only the bare reason (`cannot reach the host` or `no answer in 30 seconds`), never the Go error text. Admins get both.
- Global entries: admins only, also with **Teams may use it**. Team entries: admins and that team's maintainers.
- Audit action `model_tested` (snake_case like `sign_in_tested`; the spec's `model.test` is renamed to fit), detail = entry name or `provider / model`, plus `status=<n>`. Never key, never body.
- A test has no side effects: no mark set or cleared, no usage counted, nothing stored.
- No `style` attribute in the web (CSP). No new dependency. The repository is public: made-up hosts only (`llm.example.com`), no real usage numbers.
- Easy English in docs; `docs/concepts/models.md` and `docs/upgrading.md` (`## Unreleased`) pass `prose-slop-check`.

## Review Focus

1. A base URL with a trailing `/` or a path like `/compatible-mode/v1` must give `<base>/chat/completions`, never `//chat/completions` or a lost path segment. Task 1 tests both.
2. A key that appears in the response body, in a header echo, or in a Go error text (URL with the key in a query) must never come back unredacted, also for status 0. Task 1 tests the body and the error text.
3. A provider that answers a 302 to a login page must show `302`, not the login page's 200. Task 1 tests it.
4. An edit-form test with a changed base URL and no key must send nothing. Task 2 tests that the fake server got 0 requests.
5. Two clicks at once by one person: the second gets 429 and the first still finishes. Task 2 tests it with a server that blocks until released.

---

### Task 1: The request and its result

**Files:**
- Create: `internal/modelcheck/modelcheck.go`, `internal/modelcheck/modelcheck_test.go`

**Interfaces:**
- Produces:
  - `var ErrNoAddress = errors.New("pergent cannot test this provider without a base URL")`
  - `func NewRequest(ctx context.Context, provider, model, baseURL, key string) (*http.Request, error)`
  - `type Result struct { OK bool; Status int; MS int64; Body string; Reason string }`. `Reason` is set only when `Status == 0`: `"cannot reach the host"` or `"no answer in 30 seconds"`. `Body` then holds the redacted Go error text.
  - `func Run(ctx context.Context, client *http.Client, req *http.Request, key string) Result`
  - `func Client(base *http.Client) *http.Client`: a copy with `Timeout: 30 * time.Second` and `CheckRedirect` returning `http.ErrUseLastResponse`.

- [ ] **Step 1: Write the failing tests** in `modelcheck_test.go`:
  - `TestNewRequestOpenAICompatible`: base `https://llm.example.com/compatible-mode/v1/` gives `POST https://llm.example.com/compatible-mode/v1/chat/completions`, `Authorization: Bearer k`, `Content-Type: application/json`, body equal to the Global Constraints JSON for model `m`.
  - `TestNewRequestAnthropic`: `anthropic`, no base URL: URL `https://api.anthropic.com/v1/messages`, `x-api-key: k`, `anthropic-version: 2023-06-01`, no `Authorization`, body has `"max_tokens":16`.
  - `TestNewRequestAnthropicWithBaseURL`: `anthropic` with a base URL uses the OpenAI-compatible request (Bearer).
  - `TestNewRequestTable`: each of the 7 table providers with no base URL gives `<table URL>/chat/completions`.
  - `TestNewRequestNoAddress`: provider `custom` with no base URL returns `ErrNoAddress`.
  - `TestRun` against `httptest.Server` cases: 200 gives `OK true`; 401 whose body holds the key gives `Body` with `[REDACTED]` and no key; a 6 KiB body is cut to 4096 bytes; a 302 to another handler gives `Status 302` and the other handler is never hit; a closed server gives `Status 0, Reason "cannot reach the host"`; a handler that sleeps past a 50 ms context deadline gives `Reason "no answer in 30 seconds"`; `MS` is above 0.
- [ ] **Step 2:** `go test ./internal/modelcheck -run '^Test(NewRequest|Run)'` fails (package missing).
- [ ] **Step 3: Implement** in `modelcheck.go`. The provider table is one unexported map here. Trim the trailing `/` of a base URL before adding `/chat/completions`. Read the body with `io.LimitReader(resp.Body, 4096)`. Redact with `strings.ReplaceAll(text, key, "[REDACTED]")` when the key is not empty, on the body and on the error text. A context deadline or a client timeout is the timeout reason; any other transport error is `cannot reach the host`.
- [ ] **Step 4:** The same command passes. `go vet ./internal/modelcheck` is clean.
- [ ] **Step 5:** Commit `feat(modelcheck): one fixed request to test a model entry`.

### Task 2: The test routes

**Files:**
- Create: `internal/dashboard/api_model_test_routes.go`, `internal/dashboard/api_model_test_routes_test.go`
- Modify: `internal/dashboard/api_operator.go` (2 admin routes), `internal/dashboard/api_team_models.go` (2 team routes), `internal/dashboard/dashboard.go` (a `modelClient *http.Client` built with `modelcheck.Client(o.HTTPClient)`, and the per-person lock), `openapi.yaml`

**Interfaces:**
- Consumes: Task 1.
- Produces: `POST /api/admin/models/test`, `POST /api/admin/models/{id}/test`, `POST /api/teams/{id}/models/test`, `POST /api/teams/{id}/models/{model}/test`, each answering `200 {"ok": bool, "status": int, "ms": int, "body": string, "reason": string}`.
  - Form body: `{"id"?: string, "provider": string, "model": string, "baseURL": string, "apiKey"?: string}`. With `id`, provider and model come from the stored entry and the body's are ignored.
  - Saved routes take no body.

- [ ] **Step 1: Write the failing tests** (they need the test database; CI runs them). Use an `httptest.Server` as the entry's base URL and count its requests.
  - `TestModelTestSaved`: an admin tests a saved global entry: the fake server sees `Authorization: Bearer <stored key>` and the answer has `ok true`, `status 200`, the body.
  - `TestModelTestForm`: the form with a new entry's values works; with no `apiKey` and no `id`: `400 apiKey is required`; with a bad base URL: the add form's 400 text.
  - `TestModelTestStoredKeyNewURL`: form with `id`, a different `baseURL`, no `apiKey`: `400 type the key again to test with a new base URL`, and the fake server got 0 requests. Same `baseURL` with a trailing `/` added counts as the same.
  - `TestModelTestTeam`: a team maintainer tests a team entry: `body ""`, `status` set. An admin on the same route gets the body. A viewer gets the team routes' 403/404. A maintainer of another team gets 403.
  - `TestModelTestGlobalAdminsOnly`: a maintainer calling `/api/admin/models/{id}/test` is refused like any admin route.
  - `TestModelTestReasonForMaintainer`: a closed server: a maintainer gets `reason "cannot reach the host"` and `body ""`; an admin gets the error text in `body`.
  - `TestModelTestConfigEntries`: `config` and `config-1` can be tested with their env keys.
  - `TestModelTestNoAddress`: provider `custom`, no base URL: `400 pergent cannot test this provider without a base URL`.
  - `TestModelTestOneAtATime`: the fake server blocks until a channel is closed; a second call by the same person gets `429 a test is already running`; after release the first answers 200 and a third call works.
  - `TestModelTestAudit`: the audit log has `model_tested` with `status=200`, and neither the key nor the body.
  - `TestModelTestNoSideEffects`: a 401 test leaves the entry unmarked; a 200 test on a marked entry leaves the mark.
- [ ] **Step 2:** `go test ./internal/dashboard -run '^TestModelTest'` fails to compile.
- [ ] **Step 3: Implement.** The form route checks fields with the same rules and texts as add (`checkBaseURL`, `msgLLMRequired`, `msgKeyRequired`, `msgBadKey`). A stored key comes from `d.registry.ModelByID` (global) or `d.registry.TeamModels(teamID)` (team); compare base URLs after `strings.TrimSpace` and trimming one trailing `/`. The lock is a `map[string]bool` keyed by the session's user, under a mutex, released with `defer`. For a non-admin, blank `body` before writing. Use the `teamFor(w, r, RoleMaintainer)` check for team routes. Add the 4 routes and the answer schema to `openapi.yaml`.
- [ ] **Step 4:** `go vet ./internal/dashboard` is clean; `go test ./internal/dashboard -run '^TestOpenAPI'` passes. The database tests run on CI.
- [ ] **Step 5:** Commit `feat(dashboard): test a model entry from a form or the list`.

### Task 3: Save asks for the key with a new base URL

**Files:**
- Modify: `internal/dashboard/api_models.go` (`updateModel`), `internal/dashboard/api_team_models.go` (`updateTeamModel`), their tests, `openapi.yaml`, `docs/concepts/models.md`, `docs/upgrading.md`

**Interfaces:**
- Produces: `PUT /api/admin/models/{id}` and `PUT /api/teams/{id}/models/{model}` with a `baseURL` that differs from the stored one (same comparison as Task 2) and no `apiKey`: `400 type the key again to use a new base URL`, nothing stored.

- [ ] **Step 1: Write the failing tests** `TestUpdateModelNewURLNeedsKey` and `TestUpdateTeamModelNewURLNeedsKey`: a new base URL with no key is 400 and the stored base URL is unchanged; with a key it saves; the same base URL with no key still saves; clearing the base URL (to `""`) with no key is also 400.
- [ ] **Step 2:** `go test ./internal/dashboard -run '^TestUpdate(Team)?ModelNewURLNeedsKey$'` fails to compile or fails.
- [ ] **Step 3: Implement** after `storedModel` / `storedTeamModel` reads `before`. Share one helper with Task 2 for "same base URL". Update `openapi.yaml`. In `models.md` replace "Nothing is tested when you add an entry. A review that can't use it fails and says why." with a short **Test** section (what is sent, results by status, who sees the body, the server-network note) and add the key rule to the edit bullet. Add the API change and the Test button to `## Unreleased` in `upgrading.md`.
- [ ] **Step 4:** `go vet ./internal/dashboard` clean; the prose check (`prose-slop-check`) exits 0 on `docs/concepts/models.md` and `docs/upgrading.md`.
- [ ] **Step 5:** Commit `feat(dashboard): a new base URL needs the key again` and `docs: the model Test button`.

### Task 4: The Test button on the page

**Files:**
- Create: `web/src/ModelTest.tsx`, `web/src/ModelTest.test.tsx`
- Modify: `web/src/api.ts` (paths and `ModelTestView`), `web/src/ModelForms.tsx` (`AddModelForm`, `EditModelForm`), `web/src/pages/AdminSettings.tsx`, `web/src/pages/TeamModels.tsx`, `web/src/ModelForms.test.tsx`, `web/src/pages/AdminSettings.test.tsx`, `web/src/pages/TeamModels.test.tsx`, `web/src/test/fixtures.ts`

**Interfaces:**
- Consumes: Task 2 routes.
- Produces:
  - `type ModelTestView = { ok: boolean; status: number; ms: number; body: string; reason: string }`
  - `paths.apiModelsTest`, `paths.apiModelTest(id)`, `paths.apiTeamModelsTest(team)`, `paths.apiTeamModelTest(team, model)`
  - `function testVerdict(r: ModelTestView): { tone: "ok" | "warn" | "bad"; text: string }` with the Global Constraints table.
  - `function ModelTestResult({ r }: { r: ModelTestView })`: the result line, the body in a `<pre>` when not empty, and the server-network note.
  - `function ModelTestButton({ path, body }: { path: string; body?: () => Record<string, unknown> | string })`: posts, shows `Testing…` while pending, then `ModelTestResult`. When `body()` returns a string, it shows that string as an error and posts nothing.

- [ ] **Step 1: Write the failing tests:**
  - `testVerdict` for 200, 204, 429, 401, 403, 404, 500, 503, 0 with reason `cannot reach the host`, 418.
  - `ModelTestResult` with `{ok:true,status:200,ms:1180,body:"{}",reason:""}` reads `Passed · 200 · 1.2 s` and shows the body; with `body:""` shows no `<pre>`; always shows the server-network note; no `[style]` in the container.
  - Edit form: Test posts to the test path with `id`, `baseURL` and no `apiKey`; after changing the base URL and pressing Test, nothing is posted, the key input opens and `Type the key again to test with a new base URL.` shows; Save with a changed URL and no key shows `Type the key again to use a new base URL.` and puts nothing. With the key typed, both post the key.
  - Add form: Test posts provider, model, base URL and key; with no key it shows the add form's key message and posts nothing.
  - Admin list: each entry, the `config` entry too, has a `Test` button that posts to `paths.apiModelTest(id)`.
  - Team list: a maintainer and an admin see `Test` on a team entry; a viewer does not.
- [ ] **Step 2:** `npx vitest run src/ModelTest.test.tsx src/ModelForms.test.tsx src/pages/AdminSettings.test.tsx src/pages/TeamModels.test.tsx` fails.
- [ ] **Step 3: Implement.** Test sits on the left of the form's button row, Cancel and Save on the right. On a saved entry, Test is the first button, before Edit. A changed base URL is compared trimmed and without one trailing `/`, like the server. The mutation keeps `gcTime: 0`, as the edit form does, so a typed key is not kept.
- [ ] **Step 4:** The same command passes; `npm run typecheck` and `npm run lint` are clean.
- [ ] **Step 5:** Commit `feat(web): Test button for model entries`.

### Task 5: Look at it

- [ ] **Step 1:** Build (`npm run build`) and serve the dashboard with made-up answers, outside the repository, with the real CSP header, and a fake provider that can answer 200, 401, 404, 429, 503, a redirect and no answer.
- [ ] **Step 2:** At 1280 px and 375 px, as an admin and as a team maintainer: the saved-entry Test, the edit form with a key rotation and with a changed base URL, the add form. No CSP error, nothing wider than the page, no key in any shown text.
- [ ] **Step 3:** Run the private-name scan on the branch. It prints nothing.
