# Security scans: a list for all repositories, categories, and Continue

**Status:** design, agreed in brainstorming on 2026-11-30.
**Repos:** pergent (CLI, `master`) and pergent.sh (service, dashboard, chart, `main`). One release each.
**Builds on:** `2026-11-27-security-scan-design.md` and `docs/concepts/security-scan.md`.

## Why

1. A scan shows only on its repository's Security tab. Nobody can see which repositories ran a scan, or how much they spent.
2. A full scan of a big repository costs a lot. A real scan used 205.9M tokens and ended partial. People want to scan only the kinds of problems they care about.
3. After a partial scan, the next scan starts from zero. It gets only the last **complete** scan's state, so the tokens spent on the partial run are lost.

## Goals

- A **Security scans** page that lists the scans of every repository the person can see, and a card on Overview.
- **Categories:** a scan can cover some of 18 categories instead of all of them.
- **Continue:** a scan can build on the newest scan, even a partial one, and skip work whose files did not change. **Fresh** scans from zero.
- **Fixed stays honest:** a finding is marked fixed only by a complete scan that covered its category.

## Non-goals

- No schedule, webhook or automatic start. A person still starts every scan.
- No new skill, and no way for users to pick a skill. Categories come from the pinned Cloudflare skill.
- No scope by folder or path. Categories only.
- Scans stay out of the review counts, the review lists and the review metrics.

## Anti-goals

- **A finding marked fixed by a scan that never looked at it.** That is a false pass, the worst result.
- A Continue that skips a unit whose files changed.
- A scan of an old image that silently ignores the categories and reports a full scan as scoped, or a scoped scan as full.

## Approaches

| | What | Cost |
|---|---|---|
| **A (picked)** | Both repositories in one go: pergent adds categories and the Continue prompt; pergent.sh adds the page, the picker, the modes, the fixed rule and a version gate. | 1 review cycle, 2 releases. |
| B | A pergent.sh release first (page, Overview, Continue with partial state), then both repos for categories. | The first Continue saves little: without the skip line the skill may hunt covered units again. 3 releases. |
| C | pergent.sh only. | Not possible: the prompt `Full audit mode` is fixed in the image (`security-skills/security-audit/pergent-scan.yaml`). |

## The 18 categories

A finding's **rule** is already its ledger unit's attack class, written `FILE.md#Class name` (`ruleFor` in pergent `internal/scan/cloudflare.go`). The category comes from the rule:

| Key | Label | Rule |
|---|---|---|
| `injection` | Injection | `ATTACK-CLASSES.md#Injection` |
| `access-control` | Access control | `ATTACK-CLASSES.md#Access control` |
| `resource-file` | Resource and file handling | `ATTACK-CLASSES.md#Resource and file handling` |
| `crypto-secrets` | Cryptography and secrets | `ATTACK-CLASSES.md#Cryptography and secrets` |
| `business-logic` | Business logic | `ATTACK-CLASSES.md#Business logic` |
| `feature-abuse` | Feature abuse and data leakage | `ATTACK-CLASSES.md#Feature abuse and data leakage` |
| `chained` | Chained vulnerabilities | `ATTACK-CLASSES.md#Chained vulnerabilities and trust boundaries` |
| `obvious` | Obvious things | `ATTACK-CLASSES.md#Obvious things` |
| `web-auth` | Web and auth | `WEB-PROTOCOL-AND-AUTH.md#*` |
| `client-side` | Client-side | `CLIENT-SIDE.md#*` |
| `cloud-deployment` | Cloud and deployment | `CLOUD-AND-DEPLOYMENT.md#*` |
| `supply-chain` | Supply chain | `SUPPLY-CHAIN-AND-RELEASE.md#*` |
| `ai-llm` | AI and LLM | `AI-AND-LLM.md#*` |
| `data-isolation` | Data isolation | `DATA-ISOLATION-AND-LIFECYCLE.md#*` |
| `protocols-rpc` | Protocols and RPC | `PROTOCOLS-RPC-AND-MESSAGING.md#*` |
| `resource-exhaustion` | Resource exhaustion | `RESOURCE-EXHAUSTION-AND-AVAILABILITY.md#*` |
| `memory-safety` | Memory safety | `MEMORY-SAFETY-AND-BINARY.md#*` |
| `desktop-mobile` | Desktop and mobile | `DESKTOP-MOBILE-AND-LOCAL-IPC.md#*` |

- The model writes the rule itself. Matching ignores case and spaces at the ends. A rule that matches none, `ATTACK-CLASSES.md#Wildcard` and `security-audit` (pergent's default) included, is **Other** (`other`). Other is not in the picker.
- The map lives in pergent.sh, in one Go file, so a finding of any image gets a category. Old findings get theirs from their stored rule in the migration.
- The keys are a contract between pergent and pergent.sh. pergent holds the same 18 keys, each with the skill text it puts in the prompt.

## Part 1: starting a scan, and what the Job gets

**The Start scan box** gets:
- **Categories:** one checkbox per category, none ticked by default. None ticked means a **full** scan.
- **Mode:** **Continue** or **Fresh**. Continue builds on the **newest partial or complete scan that still has its state** (the last 10 scans keep it). It is the default when that scan is the newest scan and is partial. After a complete scan, Fresh is the default and Continue is still offered, as a cheap re-check after a small change. When no such scan exists, only Fresh is offered. Continue may build on a scan that was itself a Continue, with no limit on the chain: each run's state holds everything before it.

**The scan row** stores `categories` (empty = full), `mode` (`fresh` or `continue`) and `continued_from` (the scan id, or null).

**The prior file** (`security.BuildPrior`, read by pergent `internal/scan/prior.go`):
- **Fresh:** the same as today: the last complete scan's state and the dismissed findings. The skill hunts every unit again; covered units only set the order. The prior `findings.json` is kept on purpose: the model writes the fingerprints, and the prior findings are what keep a fingerprint the same from one scan to the next. Without them a full scan could give an old finding a new fingerprint, mark the old one fixed and open a copy.
- **Continue:** the dismissed findings, the `continued_from` scan's state (`findings.json`, `coverage-ledger.json`) and its skill commit, and a new key `changed_files`.
- **Continue merges the findings.** A partial run writes to `findings.json` only the records it finished checking; old confirmed findings it was still re-checking are only fingerprints in its ledger. So the prior `findings.json` is the `continued_from` scan's records plus every record of the last complete scan that it does not list (by fingerprint). Without the merge, a complete Continue could not carry those findings and would mark them fixed. When the merged prior file would go over 800 KiB, the scan runs as Fresh and the scan page says so. Fresh leaves the new keys out completely (an image older than v0.15.0 refuses unknown keys).
- `changed_files` is the list of paths that differ between the `continued_from` scan's commit and the new commit, from `forge.Inline.ChangedSince` (GitLab and GitHub, both sides of a rename) with the bot the instance already has. Same commit: an empty list. The archive has no `.git`, so this list is the only way the skill can know a file did not change.
- The list is **unknown** when the compare has any error (failed, partial, not an ancestor), or when the prior file would go over pergent's 800 KiB limit with it. The state is then kept and pergent treats every prior unit as changed: the scan runs, and saves nothing.
- **A skill change.** pergent compares the prior's skill commit with its own pinned commit. When they differ, it drops the ledger, the list and the skip line, keeps `findings.json` as the fingerprint anchor, and runs as Fresh. The envelope says `continue ignored: the skill changed`, and the scan page shows it. No tokens are lost to a refusal at the end.

**pergent v0.15.0:**
- Reads `PERGENT_SCAN_CATEGORIES`: a comma list of the keys above. An unknown key is a usage error. Empty means a full scan.
- With categories, the prompt says it is a **scoped run** of those attack classes and companion files, and that every other unit is recorded `out_of_scope`, as the skill's own scoped-run rule says.
- With a known `changed_files`, the prompt adds: "A prior covered unit none of whose reviewed paths is in changed-files.txt stays covered with `prior_covered_same_source`: copy its owner and evidence, and do not hunt it again." Only checks of the source method are copied: the ledger checker needs a `local` check to point at an artifact path the new run owns. pergent writes the list as `changed-files.txt` beside the prior run folder.
- The prior file's strict decoder accepts the new key. pergent's envelope reports back the categories it used, so pergent.sh can check them.

**The version gate.** `SecurityScopeMinVersion = "v0.15.0"`, the same pattern as `ModelWindowMinVersion`. With an older scan image, the box shows no categories and no Continue, and one line says why. pergent.sh refuses a start with categories or Continue for such an image. When the envelope's categories differ from the scan's, the scan fails with `the scan image ignored the categories`.

## Part 2: the page, Overview, findings and fixed

**The Security scans page** is at `/security-scans`, in the sidebar after **Reviews**.
- It shows one row per scan, across every repository the person can see, with the same visibility rule as the Reviews list.
- Columns: repository, state, mode, categories (or `Full`), tokens, open findings by severity, who started it, and when. Newest first, paged.
- Filters: state, a repository search, a period and a team, as on the Reviews list. No category filter; the categories show in each row.
- A row opens the scan's page on its repository's Security tab (`?tab=security&scan=<id>`).
- A new API route lists the scans across repositories from the same table. It is added to openapi.yaml.

**Overview** gets a **Recent security scans** card under **Recent reviews**: the last 5 scans and **See all**. The number cards stay review-only.

**Findings:** each finding has a `category` column, filled from its rule each time a scan reports it. The findings list gets a category filter. A scoped scan may report a finding outside its categories: it is stored and open like any other, but the scan still marks fixed only findings in its own categories.

**The fixed rule** (only a **complete** scan marks findings fixed, as today):

| The complete scan | Marks fixed |
|---|---|
| Full (no categories) | Every open finding it did not find, Other included. |
| Scoped | Only open findings whose category is in its categories and that it did not find. Other is never in a scoped scan. |

- A Continue scan is full or scoped by its own categories. The skill carries prior confirmed findings forward, so a complete Continue scan lists them.
- The skill-update rule now compares with the last complete **full** scan. A complete scan whose skill differs from that scan's fixes nothing, and a scoped scan never becomes the new baseline. Without this, a scoped scan of one category after a skill update would let the next full scan fix findings in categories the new skill never scanned.
- A dismissed finding is never fixed, as today.

**The scan page** shows `Categories: …` (or `Full`) and `Continued from scan #N` with a link. The **Last scan** card shows the categories too.

**The audit entry** `security_scan_started` gets the categories and the mode.

**Metrics:** `pergent_security_scans_total` gets one new label, `scope` (`full` or `scoped`). No label per category.

## Release order

1. pergent v0.15.0: the images `pergent` and `pergent-security`.
2. pergent.sh v0.28.0: default images `v0.15.0`, `SecurityScopeMinVersion = "v0.15.0"`.

Each release only when the owner says so.

## Errors and edge cases

- Continue from a scan that lost its state between opening the box and pressing Start: refused with a clear reason.
- Continue when the newest scan is complete: allowed. It skips unchanged covered units, which makes a cheap re-check after a small change.
- A scoped Continue: the prior ledger's out-of-scope units stay out of scope unless their category is picked now. The skill already turns prior `out_of_scope` units into current work when they are in scope.
- The secret withholding on texts, the 5000-finding cap, the token budget and the timeout work as today.

## Testing

- pergent: unit tests for the key map, the prompt with categories and with Continue, `changed-files.txt`, the prior file with and without `changed_files`, and the envelope categories.
- pergent.sh: store tests for the new columns, the cross-repository list and its visibility, the fixed rule (full, scoped, Other, Continue), the compare cases (same commit, failed, partial, not ancestor), the gate, and the refusals. Web tests for the page, the Overview card, the picker, the mode and the filter.
- Full test runs only on CI.
- **A paid test at the end**, only with the owner's OK at that time: 2 runs on the owner's public test repository, each held to 10M tokens by the repository's monthly quota. Run 1 is Fresh, scoped to Obvious things. Run 2 is Continue on the same commit and must skip every covered unit and cost much less. It proves that the skill's ledger checker (`validate-coverage-ledger.cjs`) accepts carried covered units with copied evidence. The checker requires an owner, `reviewed_paths` and `local_checks` on a covered unit.

## Left to the builder

- The column and route names, the migration number (next is `0057`), and the page layout, following the existing Reviews and Security pages.
- How the 18 checkboxes are grouped (core classes and domains) in the box.
- The exact prompt words, as long as they keep the skill's scoped-run and prior-run rules.
- Docs: `docs/concepts/security-scan.md`, `docs/upgrading.md`, the openapi file and the chart version, in the usual release flow.

## Appendix: the contract between the 2 repositories

### 1. The 18 category keys (same order everywhere)

injection, access-control, resource-file, crypto-secrets, business-logic, feature-abuse, chained, obvious,
web-auth, client-side, cloud-deployment, supply-chain, ai-llm, data-isolation, protocols-rpc,
resource-exhaustion, memory-safety, desktop-mobile

`other` is a derived value only (pergent.sh, from a rule that maps to no key). It is never sent to pergent and is not in the picker.

- pergent.sh owns the rule -> category map (spec table "The 18 categories"). Matching: trim spaces, ignore case; `FILE.md#Class` for the 8 core keys must match the class name exactly (after trim/case); for the 10 domain keys only the FILE part matters. Anything else -> `other`.
- pergent owns the key -> prompt text map (which ATTACK-CLASSES.md class, or which companion file, the scoped run covers).

### 2. Job input: categories

- Env `PERGENT_SCAN_CATEGORIES`, flag `--categories` on `pergent scan` (flag wins, same pattern as other scan inputs).
- Value: comma list of keys, no spaces needed (trim each). Empty or unset = full scan.
- An unknown key, `other`, or a duplicate key is a usage error (exit as other usage errors do).
- pergent.sh sets the env only when the scan has categories AND the scan image passes the gate.

### 3. Prior file (`--prior`, `PERGENT_SCAN_PRIOR`)

Today: `{"state": {name: text}, "dismissed": [ ... ]}`. New optional top-level key, present ONLY on a Continue scan:

```json
{
  "state": {"findings.json": "...", "coverage-ledger.json": "..."},
  "dismissed": [],
  "continue": {
    "skill_commit": "c1c8a8c1471069fb0e188eeaff69b8e8db6564a8",
    "changed_files": ["src/a.go", "src/b.go"]
  }
}
```

- `continue.skill_commit`: the skill commit of the `continued_from` scan (string, required inside `continue`).
- `continue.changed_files`: array of repository-relative paths, or JSON `null` = unknown. `[]` = same commit, nothing changed.
- A Fresh scan's prior file has NO `continue` key at all (not null, not empty): pergent < v0.15.0 refuses unknown keys.
- pergent validates each path like other repo paths (relative, no `..`, no NUL, no backslash). An invalid path makes the list unknown (log a warning), not an error.

pergent behaviour:
- No `continue` key: today's behaviour (Fresh).
- `continue` and `skill_commit` == the manifest's pinned commit:
  - `changed_files` known: write it as `changed-files.txt` (one path per line) beside the prior run folder, and add the skip line to the prompt (spec Part 1).
  - `changed_files` null: keep the state, add no skip line.
- `continue` and `skill_commit` differs: drop `coverage-ledger.json` from the prior state, keep `findings.json`, no skip line, and set envelope `continue_ignored` = `"the skill changed"`.

### 4. Envelope (pergent -> pergent.sh POST result)

Two new fields on `Envelope` (pergent `internal/scan/envelope.go`; pergent.sh `internal/security/envelope.go` reads them, unknown fields already ignored):

- `categories`: array of keys pergent used, in the order of section 1; `[]` for a full scan. Always present from v0.15.0.
- `continue_ignored`: string, `""` or `"the skill changed"`.

pergent.sh: when the scan has categories and the envelope's `categories` (as a set) differ from the scan's, the scan fails with reason `the scan image ignored the categories`.

### 5. pergent.sh-only parts (no pergent change)

- Merge of findings for Continue: prior `findings.json` = the `continued_from` scan's records + every record of the last complete scan whose `fingerprint` is not among them. The skill's `findings.json` is a JSON array of objects with a `fingerprint` string.
- Size order (pergent limit MaxPrior 800 KiB; pergent.sh constant MaxPriorBytes): try with the list; if too big, `changed_files: null`; if still too big, fall back to the Fresh prior and store the note `Continue was too big: the scan ran as Fresh`. Never silently drop `coverage-ledger.json` from a Continue prior.
- Notes on the scan row (`continue_note`, shown on the scan page): `the changed files are unknown: nothing was skipped`, `Continue was too big: the scan ran as Fresh`, or the envelope's `continue ignored: the skill changed`.
- Gate: `SecurityScopeMinVersion = "v0.15.0"`.
