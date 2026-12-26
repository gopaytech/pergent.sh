# Context compaction, part 2: pergent.sh

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A checkbox on a model entry turns compaction on for every review and scan that runs on that entry.

**Architecture:** One new boolean on the model entry takes the same path as the context window: database or config file, `config.LLM`, then a Job variable that is sent only to a new enough image. A scan stores and shows its compaction count. A review shows it through the notes it already has.

**Tech Stack:** Go, Postgres (pgx), React and TypeScript, `openapi.yaml`.

**Spec:** `docs/superpowers/specs/2026-12-25-context-compaction-design.md`, sections 6 and 7.

**Repo:** pergent.sh, branch `feat/context-compaction`.

**Needs first:** the pergent release from `2026-12-25-context-compaction-pergent.md`. This plan writes it as **v0.18.0**. If the release has another number, use that one everywhere. Tasks 1 to 5 can be built before the release. Task 6 can't.

## Global Constraints

- Off by default, for existing and new entries.
- Names: column, YAML key and JSON field are all `compaction`. The Job variable is `PERGENT_COMPACTION`, sent as `true` or not at all. Never send a flag: an old image exits 2 on an unknown flag.
- The entry is never refused because Context window or Max output is empty.
- Checkbox label: `Compact when the context is full`.
- Help text: `The model writes a summary and continues, instead of failing. Turn this on for a model with a small context window. If opencode does not know this model, also set Context window and Max output.`
- Migrations only add. The number is `0073`: an open branch uses `0071` and `0072`, and the runner skips a number that was applied before. A gap is fine. Check `origin/main` and the open branches again before the PR.
- Run only the named tests locally. Start no container and no database: tests that need Postgres run in CI.
- Commit with `git commit -s`. Push, PR and release only when the owner says so. Never merge.
- The repo is public: easy English, no em dashes, no employer or internal names. Never write "chosen" in UI text.

## Review Focus

1. A client that sends a PUT without `compaction`, such as an old browser tab: the stored value stays (Task 2).
2. An entry with it on and an old custom `jobs.image`: the Job starts as today, with no variable (Task 3).
3. A fallback from an entry with it on to one with it off: the second Job has no variable (Task 3).
4. A scan result from an older pergent, with no `compaction`: the scan is stored, and the page shows no line (Task 5).
5. A scan result with a negative count: it is refused like other bad numbers, and does not fail in Postgres (Task 5).

---

### Task 1: Store the setting, and the image check

**Files:**
- Create: `internal/store/migrations/0073_compaction.sql`, `internal/store/compaction_test.go`, `internal/config/compaction.go`, `internal/config/compaction_test.go`
- Modify: `internal/store/models.go`, `internal/store/team_models.go`, `internal/config/config.go`, `internal/instances/instances.go`
- Test: `internal/config/config_test.go`, `internal/instances/instances_test.go`
- Docs: `docs/reference/configuration.md`

**Interfaces:**
- Produces:
  - `config.LLM.Compaction bool` with `yaml:"compaction"`. `llm.fallbacks` is a list of `LLM`, so it gets the key too.
  - `store.LLMModel.Compaction bool`, `store.TeamModel.Compaction bool`
  - `(s *Store) SetLLMModelCompaction(ctx context.Context, id string, on bool, at time.Time) (found bool, err error)`
  - `(s *Store) SetTeamModelCompaction(ctx context.Context, teamID int64, id string, on bool, at time.Time) (found bool, err error)`
  - `config.CompactionMinVersion = "v0.18.0"` (a `var`, as tests change it) and `config.CompactionImage(image string) (ok bool, reason string)` through `imageGate`

Migration, with a comment that says it only adds and that the previous release does not read the columns:

```sql
ALTER TABLE llm_models ADD COLUMN compaction boolean NOT NULL DEFAULT false;
ALTER TABLE team_models ADD COLUMN compaction boolean NOT NULL DEFAULT false;
-- NULL: the scan did not report it (compaction off, or an older pergent).
ALTER TABLE security_scans ADD COLUMN compactions integer CHECK (compactions >= 0);
ALTER TABLE security_scans ADD COLUMN compaction_unread boolean NOT NULL DEFAULT false;
```

- [ ] **Step 1: Write the failing tests**
  - `TestModelCompaction` (Postgres, runs in CI): for a global and a team entry, the default is false, create with true reads back true, the setter changes it and `updated_at`, another team's entry is not found, and `Set...Window` leaves it as it is.
  - `TestLLMCompactionKey`: `llm.compaction: true` and the same key in one fallback load as true; a missing key is false; `compaction: "maybe"` is an error; `compaction: true` with no `context_window` is valid.
  - `TestCompactionImage`: `v0.17.0` no, `v0.18.0` yes, `v0.19.0` yes, `main` no, digest only no, floor `""` no.
  - `TestInstancesCompaction`: a global row, a team row and a config entry each give `Model.LLM.Compaction`.
- [ ] **Step 2: Run** `go test ./internal/config ./internal/instances -run 'Compaction' -count=1` and `go vet ./internal/store`. Expected: FAIL to build.
- [ ] **Step 3: Implement**, and add the key to the 2 `llm.*` rows of `docs/reference/configuration.md`.
- [ ] **Step 4: Run** Step 2 again. Expected: PASS.
- [ ] **Step 5: Commit** `feat: store compaction on a model entry`

---

### Task 2: API and audit

**Files:**
- Create: `internal/dashboard/model_compaction_test.go`
- Modify: `internal/dashboard/api_models.go`, `internal/dashboard/api_team_models.go`, `internal/dashboard/view.go`, `internal/dashboard/model_window.go`, `openapi.yaml`

**Interfaces:**
- Consumes: the store setters, the `Compaction` fields and `config.CompactionImage` of Task 1.
- Produces:
  - Create and edit bodies: optional `compaction`, a boolean. On an edit, absent keeps the stored value. `null` counts as absent.
  - `ModelAdminView.Compaction bool` and `TeamModelView.Compaction bool`, `json:"compaction"`, always present. A viewer sees it.
  - `ModelsAdminView.CompactionOff string` and `TeamModelsView.CompactionOff string`, `json:"compactionOff"`.
  - `modelCompactionOff(reviewImage, scanImage string) string`: `""`, or `Jobs do not compact for now: <reason>.`, or the same with `Reviews` or `Security scans`. Share the switch with `modelWindowOff`.

- [ ] **Step 1: Write the failing tests**, for global and team entries:
  - `TestModelCompactionAPI`: create without it gives false; create with true gives true; an edit without it keeps true; an edit with false clears it; `"yes"` is a 400; a viewer or a maintainer of another team can't change it, with the same answer as for the context window.
  - `TestModelCompactionAudit`: the `model_updated` detail has `compaction off to on`; an edit that changes nothing adds no entry.
  - `TestModelCompactionOff`: both images new, both old, only the review image old, only the scan image old.
- [ ] **Step 2: Run** `go test ./internal/dashboard -run 'ModelCompaction' -count=1`. Expected: FAIL to build. Tests that need Postgres skip locally and run in CI.
- [ ] **Step 3: Implement.** Add the field to the 4 "the body must be" messages and to the 6 schemas in `openapi.yaml` that have `contextWindow`, plus `compactionOff` next to `windowOff`.
- [ ] **Step 4: Run** Step 2 and `go test ./internal/dashboard -run 'OpenAPI' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat: read and change compaction in the API`

---

### Task 3: Send it to Jobs

**Files:**
- Modify: `internal/kube/job.go`, `internal/kube/actor.go`
- Test: `internal/kube/job_test.go`, `internal/kube/security_test.go`, `internal/kube/actor_test.go`, `internal/engine/chain_test.go`

**Interfaces:**
- Consumes: `config.LLM.Compaction` and `config.CompactionImage` of Task 1.
- Produces: `compactionEnv(llm config.LLM, image string) []corev1.EnvVar`.

`compactionEnv` does not look at the context window: opencode knows the size of many models. Call it after `windowEnv` in `reviewEnv` and `securityEnv`. The actor gets the same list.

- [ ] **Step 1: Write the failing tests**
  - `TestBuildJobCompaction`: for a review, a reviewer, the judge, a scan and an actor run: on with a new image gives `PERGENT_COMPACTION=true` once; off, or an older image, gives none; on with no context window still gives it.
  - `TestFallbackCompaction` in the engine: entry 1 on and entry 2 off. After a quota failure, the second Job has no variable.
  - The Job golden files do not change.
- [ ] **Step 2: Run** `go test ./internal/kube ./internal/engine -run 'Compaction' -count=1`. Expected: FAIL to build.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2 and `go test ./internal/kube -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat: send compaction to review and scan Jobs`

---

### Task 4: The checkbox

**Files:**
- Modify: `web/src/ModelForms.tsx`, `web/src/api.ts`, `web/src/pages/AdminSettings.tsx`, `web/src/pages/TeamModels.tsx`, `web/src/test/fixtures.ts`
- Test: `web/src/ModelForms.test.tsx`, `web/src/pages/AdminSettings.test.tsx`, `web/src/pages/TeamModels.test.tsx`
- Docs: `docs/concepts/models.md`

**Interfaces:**
- Consumes: `compaction` and `compactionOff` of Task 2.
- Produces: `CompactionBox({ id, checked, onChange, off })`, built like `NoKeyBox`, placed right after `WindowFields` in the add and edit forms. `off` is the `compactionOff` text, shown under the help and in the problem style when the box is ticked, as `windowOff` is.

- [ ] **Step 1: Write the failing tests**
  - Add form: the box is not ticked; an unticked box sends no `compaction`; a ticked one sends `compaction: true`; the box resets after an add.
  - Edit form: it shows the stored value; only a change is sent, `true` or `false`; the entry saves with empty size fields.
  - The help text is exact, and the `compactionOff` line shows on both pages.
  - A config file entry stays read-only, as today.
- [ ] **Step 2: Run** `npm test -- --run src/ModelForms.test.tsx src/pages/AdminSettings.test.tsx src/pages/TeamModels.test.tsx` in `web/`. Expected: FAIL.
- [ ] **Step 3: Implement.** In `docs/concepts/models.md`, replace "It does not make opencode compact: pergent keeps compaction off." and add a short section `Compact when the context is full`: what happens, the default, when both sizes are needed, the image version, that reviews and scans share the setting, and that details can be lost.
- [ ] **Step 4: Run** Step 2 and `npx tsc --noEmit`. Expected: PASS.
- [ ] **Step 5: Commit** `feat: add the compaction checkbox to the model forms`

---

### Task 5: Show it on a scan

**Files:**
- Modify: `internal/security/envelope.go`, `internal/engine/security.go`, `internal/store/security.go`, `internal/store/security_findings.go`, `internal/dashboard/view.go`, `internal/dashboard/api_security.go`, `openapi.yaml`, `web/src/api.ts`, `web/src/pages/SecurityScan.tsx`, `web/src/test/fixtures.ts`
- Test: the test files next to them

**Interfaces:**
- Consumes: the envelope's optional `"compaction": {"count": 2, "unread": false}` from pergent, and the `security_scans` columns of Task 1.
- Produces:
  - `security.Compaction{Count int; Unread bool}` and `security.Envelope.Compaction *Compaction`
  - `store.SecurityResult` and `store.SecurityScan`: `Compactions *int`, `CompactionUnread bool`
  - `SecurityScanView.Compaction *SecurityCompactionView`, `json:"compaction"`, with `count` and `unread`; null when the scan did not report it

The line on the scan's page:

| Value | Text |
|---|---|
| null, or count 0 and read | no line |
| count 1 | `Compacted 1 time: the context was full, so the model continued from a summary` |
| count 2 | `Compacted 2 times: the context was full, so the model continued from a summary` |
| unread | `Could not check for compaction` |

- [ ] **Step 1: Write the failing tests**
  - `TestParseEnvelopeCompaction`: absent is nil; an object is read; a count below 0 or above 10000 is an error with the text `compaction.count must be from 0 to 10000`.
  - `TestSecurityResultCompaction`: a complete, a partial and a failed envelope each pass the value to the store result.
  - `TestFinishSecurityScanCompaction` (Postgres, runs in CI): stored and read back; nil stays NULL; a result for another commit stores none.
  - `TestSecurityScanViewCompaction`: null and set.
  - `SecurityScan.test.tsx`: the 4 rows of the table.
- [ ] **Step 2: Run** `go test ./internal/security ./internal/engine ./internal/dashboard -run 'Compaction' -count=1` and the web test. Expected: FAIL.
- [ ] **Step 3: Implement**, with the view in `openapi.yaml`.
- [ ] **Step 4: Run** Step 2 and the `OpenAPI` tests. Expected: PASS.
- [ ] **Step 5: Check that a review needs no code:** add `TestReviewShowsCompactionNote`, a result whose skill has the note `The context was full 2 times, so the model continued from a summary.` The note is in the dashboard's review view and in the posted comment. Expected: PASS without a change. If it fails, fix the place that drops it.
- [ ] **Step 6: Commit** `feat: show compactions on a scan`

---

### Task 6: Images, upgrade notes and the PR

Do this only after the pergent release exists.

**Files:**
- Modify: `internal/config/config.go` (`defaultImage`, `defaultSecurityImage`), every other place that names the old default image, `docs/upgrading.md`

- [ ] **Step 1: Get both digests** of the release from ghcr.io, for `pergent` and `pergent-security`. Check that each lists amd64 and arm64.
- [ ] **Step 2: Find the old values** with `git grep -n 'v0.17.0'`. Move the default images only. `KnowledgeBaseMinVersion` stays `v0.17.0`.
- [ ] **Step 3: Check** that `CompactionMinVersion` is the released version, and that `config.CompactionImage` accepts both default images: add this to `TestCompactionImage`.
- [ ] **Step 4: Write the `docs/upgrading.md` entry** under `Unreleased`:
  - what the checkbox does, and that it is off by default;
  - the pergent version it needs in `jobs.image` and `jobs.security_image`;
  - migration `0073` only adds, so a rollback is safe;
  - **`llm.compaction` in the config file breaks a rollback:** the previous release refuses unknown keys, so remove it first.
- [ ] **Step 5: Run** `go test ./internal/config ./internal/kube -count=1`, `go vet ./...`, the prose check on the changed docs, and the name scan. Expected: PASS, and the scan prints nothing.
- [ ] **Step 6: Commit** `feat: default to the pergent release that compacts`
- [ ] **Step 7: Stop and ask the owner** before the push and the PR. The PR also carries the spec and both plans.
- [ ] **Step 8: After the merge**, the owner starts the first real run, on one model with a small context window. Look at whether it completes, the note, and the token count.
