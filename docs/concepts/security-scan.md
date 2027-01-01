# 🛡️ Security scan

A review looks at one change. A **security scan** looks at a whole repository for security problems, such as an API with no auth check, an injection in old code, or a secret written to a log. A full audit costs a lot of tokens, so it never runs by itself.

## What a scan is, and is not

- It scans the **default branch** of one repository, at its newest commit.
- **A person starts it by hand.** A maintainer of the repository or an admin presses **Start scan** on the repository's **Security** tab ([The Security tab](#the-security-tab)). A webhook, a push, a schedule or a comment never starts a scan.
- It never reviews a merge request, never posts a comment, never sets a status and never approves. A finding **never blocks a merge**.
- It does not scan other branches, and it does not upload to GitHub code scanning. pergent.sh sends no message when a scan ends.
- A paused repository, and one that is not switched on, cannot start a scan. One repository runs one scan at a time.

## Who can do what

| Action | Viewer | Maintainer | Admin |
| --- | --- | --- | --- |
| See the scans, the findings and the SARIF | yes | yes | yes |
| Start or cancel a scan | no | yes | yes |
| Dismiss or restore a finding | no | yes | yes |
| Change the scan settings | no | yes | yes |
| Change the scan models of the repository | no | yes, if of the owner team | yes |

A viewer is anyone who can see the repository. The scan models follow the rule of the review models at the same level ([Who may edit a list](#who-may-edit-a-list)). Everyone else gets 403.

An admin may start a scan past a used-up quota, as for a review. The audit log records `security_scan_started`, `security_scan_cancelled`, `security_finding_dismissed` and `security_finding_restored`. A change of the scan settings is a `settings_updated` entry, and a change of a scan list is a `chain_changed` entry that starts with `security scan`: `security scan:` for a repository, `security scan team <name>:` for a team and `security scan global:` for the admin's list.

## The image and the skill

The scan Job runs `jobs.security_image` (`ghcr.io/gopaytech/pergent-security`), which pergent releases with the review image. It holds one built-in skill, pinned to one commit, with its licence. The pergent developers choose the skill: **users cannot choose one**, and pergent.sh has no security prompt of its own. A new skill version is a new image release. Each scan stores the skill's name and commit.

## How the code reaches the scan pod

The scan pod **never talks to the git host and never holds a git token**. A NetworkPolicy covers the whole pod, so a clone step would need the git host in the egress rule, and injected code could then send data to the attacker's own repository on that host.

1. When a person presses **Start scan**, pergent.sh asks the platform for the default branch's newest commit, with the review bot or App it already has, and stores the commit on the scan.
2. The scan Job has no clone container. `pergent scan` downloads the code from pergent.sh: `GET /security-scans/{id}/source`, with the scan's own token. The route answers only while that scan runs, one download at a time, and 3 downloads per scan in all (done or failed), since pergent tries at most 3 times. Another download gets 409.
3. pergent.sh passes the platform's archive of that commit on as a stream. It stores nothing.
4. pergent unpacks it into the work folder and refuses absolute paths, `..`, links that point outside, device files, and too many files or bytes. There is no `.git` folder.

**What is not in the archive:** Git LFS files (you get the pointer text) and submodules. A scan does not see them.

**Size.** `security.max_source_bytes` (default 500 MiB, range 1 MiB to 500 MiB) is the most pergent.sh passes on. Above it the scan fails with `the source is over the size limit`. The range stops at 500 MiB because pergent itself refuses a bigger archive.

## The network rule

A scan runs shell commands and sub-agents, so its pod can read its own environment, including the model key. Removing `curl` is not enough. The real guard is the network:

- A scan Job has **its own NetworkPolicy**, built from `securityJobEgress.cidrs`. The default is `0.0.0.0/0` on 443 and 80, like `jobEgress` for review Jobs, so scans work out of the box. **Narrow it** to the LLM provider's addresses: the scan's shell can then send the model key nowhere else. A scan never needs the GitLab or GitHub host: the code comes from pergent.sh.
- With an empty list, **Start scan** is off and the tab says why. A scan never falls back to `jobEgress.cidrs`, and the review Jobs' policy leaves scan pods out.
- `networkPolicy.enabled: false` creates **no** NetworkPolicy at all, for review Jobs or scan Jobs. **Start scan** is then on with no `securityJobEgress` setting, and a scan Job may reach any address. Its shell can then send the model key anywhere a scanned repository's text tells it to. Use it only when something else limits the Jobs' egress, or when you accept that risk.
- The pod can reach DNS (the cluster DNS, or `securityJobEgress.dns`) and the pergent.sh pods on port 8080. That is why a scan needs `callback_url` to be the chart's in-cluster Service address.
- A scan Job gets **no proxy variables**, unless an admin sets `security.proxy` on purpose. A proxy is an allowed address that can reach any other, so it undoes the rule: its address goes in `securityJobEgress.cidrs` and its port in `securityJobEgress.ports`.

**Remaining risk.** DNS queries through a recursive resolver can still carry data out in the names they ask for. And a prompt injection in the scanned code can make the model post **its own result** for the scan, such as "no findings", using the result token it reads from its environment. That is accepted: the token is tied to that one scan, pergent.sh takes one result per scan, and the next scan finds the problems again.

pergent.sh withholds every text of a result or an [early result](#the-security-tab) that holds a secret it knows: the finding texts, the reason, the state and the SARIF.

## Findings

One row per repository and fingerprint, stored in a SARIF 2.1.0 shape. A finding has a rule (the attack class the skill gave, with a CWE beside it when there is one), a severity (critical, high, medium or low), a title, a description, an exploit scenario, a fix hint, a file and lines, and the first, last and fixed scan. A finding the skill marks `needs_validation` is open, with a **Needs validation** label. At most 5000 findings of one scan are kept.

| State | How |
| --- | --- |
| **Open** | The first scan that finds it. A fixed finding that a scan finds again is open again. |
| **Dismissed** | A maintainer or an admin, with a reason: false positive, won't fix, used in tests, mitigated or acceptable risk, and an optional comment. Only an open finding can be dismissed. A later scan keeps it dismissed. Restore opens it again. |
| **Fixed** | A **complete** scan does not find it. A partial or failed scan never sets it. A dismissed finding is never fixed. |

**A skill update.** A complete scan, full or scoped, counts as a skill change when its skill name or commit differs from one of 2 earlier complete scans that name a skill: the last **full** scan, or the last scan of any scope. A skill change **fixes nothing**, and the page says `Skill updated: some findings may show as new`, because a new version may build fingerprints in a new way. Both baselines are needed. A scoped scan did not look at every category, so the full scan is the true baseline. The last scan of any scope catches a skill change that only scoped scans saw, and a return to the full scan's skill after a scoped scan with another skill. A complete scan that names no skill also fixes nothing, and later scans do not compare with it.

**What a complete scan fixes.** Only a complete scan fixes a finding, and a dismissed finding is never fixed.

| The complete scan | Fixes |
| --- | --- |
| Full (no categories) | Every open finding it did not find, `other` included. |
| Scoped | Only the open findings it did not find whose category is one of its categories. A finding of another category was not looked at, so it stays open. |

A scoped scan may report a finding outside its categories. pergent.sh stores it and it is open like any other.

The next **Fresh** scan gets the skill's state from the last **complete** scan, with the findings of the last complete **full** scan added, and the repository's dismissed findings with the person's reason, so the skill does not report them again. A **Continue** scan gets more: see [Fresh and Continue](#fresh-and-continue).

## Categories

A scan can cover some of 18 categories instead of the whole repository. No category picked is a **full** scan. A scan stores its categories. The API takes the keys below.

| Key | Label |
| --- | --- |
| `injection` | Injection |
| `access-control` | Access control |
| `resource-file` | Resource and file handling |
| `crypto-secrets` | Cryptography and secrets |
| `business-logic` | Business logic |
| `feature-abuse` | Feature abuse and data leakage |
| `chained` | Chained vulnerabilities |
| `obvious` | Obvious things |
| `web-auth` | Web and auth |
| `client-side` | Client-side |
| `cloud-deployment` | Cloud and deployment |
| `supply-chain` | Supply chain |
| `ai-llm` | AI and LLM |
| `data-isolation` | Data isolation |
| `protocols-rpc` | Protocols and RPC |
| `resource-exhaustion` | Resource exhaustion |
| `memory-safety` | Memory safety |
| `desktop-mobile` | Desktop and mobile |

**The category of a finding** comes from its rule, each time a scan reports it. pergent.sh trims spaces at both ends of the rule and lowers its ASCII letters. The first 8 keys (the attack classes) match the whole rule, for example `ATTACK-CLASSES.md#Injection`. The last 10 keys (the domains) match the part before the first `#`, which is the skill's file, for example `CLIENT-SIDE.md`. A rule that matches none, such as `security-audit`, is **Other** (`other`). Other is only a label for findings. A scan cannot pick it. A finding that exists before this release gets its category from its stored rule when the database is migrated.

**The scan image gate.** Categories need a scan image of pergent v0.15.0 or newer. With an older `jobs.security_image`, pergent.sh refuses a start with categories. A scan that is queued when the image changes fails with the same reason. pergent.sh sends the keys to the Job as `PERGENT_SCAN_CATEGORIES`, only when the scan has categories and the image passes the gate.

**The scan image must say it used them.** pergent v0.15.0 reports the categories it used. This is checked only on a complete or partial result: a failed result keeps its own reason.

- A scoped scan whose result lists different categories, or none, fails with `the scan image ignored the categories`.
- A full scan whose result lists categories fails with `the scan image ran a scoped scan, but this scan is a full one`.

A scan that fails this way keeps its tokens and keeps no findings, SARIF or state.

## Fresh and Continue

Every scan has a mode. **Fresh** scans from the start. **Continue** builds on an earlier scan and skips work on files that did not change.

| | Fresh | Continue |
| --- | --- | --- |
| Builds on | The last **complete** scan. | The newest **complete or partial** scan that still keeps its state (the last 10 scans, and the last complete one). This is the scan it continues from. |
| The prior file holds | That scan's state, the findings of the last complete full scan, and the dismissed findings. No `continue` key. | The dismissed findings, the base scan's state, its skill commit and `changed_files`. |
| Needs | Nothing. | A base scan, and a scan image of v0.15.0 or newer. |

A Continue may build on a scan that was itself a Continue, with no limit on how many times you continue. The prior file also gets the findings of the scans before the base scan (see **The merge** below). Both modes can have categories.

**The merge.** A partial scan writes to `findings.json` only the findings it finished checking, so it may not list a finding the last complete scan had. A scoped scan may list only the findings of its categories. A later scan with no fingerprint for a finding would mark it fixed and open a copy. To stop this, the findings of earlier scans are merged into the prior `findings.json`, matched by fingerprint:

- **Continue.** The base scan's findings, then every finding of the scans before it that is not there yet, then every finding of the last complete scan that is not there yet, then every finding of the last complete **full** scan that is not there yet. The scans before it are the scan that the base scan continued from, the scan that one continued from, and so on. A base scan that is a complete full scan has none. pergent.sh stops at a complete full scan, or before a scan that no longer keeps its state. It leaves out one whose `findings.json` is not a JSON list.
- **Fresh.** The last complete scan's findings, then every finding of the last complete **full** scan that is not there yet. That full scan looked at every category, so it has the fingerprints of the categories a later scoped scan did not cover. When its `findings.json` is not a JSON list, the Fresh prior has the last complete scan's state only.

**`changed_files`.** This is the list of paths that differ between the base scan's commit and the new commit, from the platform's compare (both sides of a rename). The code archive has no git history, so this list is the only way the scan can know that a file did not change. The scan skips a covered unit only when none of its reviewed paths is a changed file or a folder that holds one, and no changed file is a new file in its area. With the same commit the list is empty. A successful compare that lists no file also gives an empty list: nothing changed. The list is **unknown** when the platform cannot compare the 2 commits, the compare fails, the list may be partial, or the base commit is not an ancestor. The scan then keeps the state and skips nothing.

**The size order.** The prior file has a max size of 800 KiB. When it is over the max, pergent.sh uses the first of these that fits:

1. The Continue prior with the list.
2. The Continue prior with `changed_files` unknown.
3. The Fresh prior.

pergent.sh never drops the base scan's coverage ledger from a Continue prior.

**A skill change.** pergent compares the base scan's skill commit with the skill in the scan image. When they differ, the scan drops the ledger and the list, keeps the findings, and runs as Fresh.

**The 4 notes.** The scan page shows one note when a Continue did not run as asked.

| Note | Meaning |
| --- | --- |
| `the changed files are unknown: nothing was skipped` | `changed_files` was unknown, or too big to send. The scan ran, but it did all the work again. |
| `Continue was too big: the scan ran as Fresh` | The prior file was over the max even with no list. |
| `the earlier findings could not be read: the scan ran as Fresh` | The `findings.json` of the base scan, of the last complete scan or of the last complete full scan is not a JSON list. |
| `continue ignored: the skill changed` | The skill in the scan image is not the base scan's skill. The text after `continue ignored: ` comes from the scan image. |

**A Continue whose base lost its state** fails with `the scan to continue from no longer keeps its state; start the scan again`. This happens when the base scan was deleted or lost its state between the start and the launch. At the start, pergent.sh refuses a Continue when there is no scan to continue from, or when a newer scan keeps its state now.

## The Security tab

The **Security** tab is on the repository's page, right after **Reviews**. Everyone who can see the repository sees it. The page is the tab with a part in the address:

| Address | Page |
| --- | --- |
| `?tab=security` | The summary, the findings list and the scans list |
| `?tab=security&finding=<id>` | One finding |
| `?tab=security&scan=<id>` | One scan |
| `?tab=security&start=1` | Start scan |

The filters of the findings list (state, severity, rule and the search text) stay in the address, so **Back to findings** returns to the same list. A finding wins over a scan when the address has both, and both win over `start=1`.

**The summary** has the **Last scan** card: its state, how long it took, the tokens, the branch, the short commit and the skill. It shows the open findings by severity and the **Needs validation** count. A maintainer or an admin sees **Start scan**. It opens the Start scan page ([The Start scan page](#the-start-scan-page)). While a scan is queued or running the button reads **Running** and **Cancel** appears. The tab asks again every 10 seconds then, and not at all when no scan is active.

**The findings list** has a state filter (Open, Dismissed, Fixed, All; Open is the default), a severity filter, a rule filter, a **Category** filter (**All categories**, the 18 labels and **Other**) and a search of the file and the title. The table has a **Category** column. The filters stay in the address, `category=<key>` for the category. It shows at most the first 1000, and says so.

**A finding's page** shows its texts, a link to the code, its history and, for a maintainer or an admin, **Dismiss** (a reason is needed, a comment is not) or **Restore**.

**A scan's page** shows its state and reason, what it covered, its tokens, its log, and the findings it added and fixed. Three lines say how the scan was scoped:

- `Categories: ` and the labels, or `Full` for a scan with no categories.
- `Continued from scan #N`, for a Continue scan. It links to that scan.
- The note, as plain text, when a Continue did not run as asked ([the 4 notes](#fresh-and-continue)).

When the model [continued from a summary](models.md#compact-when-the-context-is-full), one more line says how many times. It also says when pergent could not check.

**Early results.** A scan can run for hours. While it runs, its Job can send the findings it has so far. The scan's page then shows them in the card **Early results**, above the log. The card says when the last update came, and shows the severity, the title, the file and the line of each finding. Click a title to read the description. The page asks again every 10 seconds.

- The model decides if and when it sends findings, so there may be none. Without an update there is no card. An update with no finding shows `No findings so far.`
- An early finding can still change or go away. pergent.sh keeps only the newest update, and deletes it when the scan ends.
- The card shows at most 1000 findings, the most severe first.
- Early findings are not in the findings list, the counts or the reviews, and nobody can dismiss them yet.
- When the scan ends, the card goes away, and **New findings** shows what the scan added. When its Job sent no result, the scan keeps the findings of its last update. A result that is over 12 MiB or can't be used fails the scan, and the last update is dropped ([Why a scan ends partial or failed](#why-a-scan-ends-partial-or-failed)).
- It needs pergent v0.19.0 or newer in `jobs.security_image`. There is no setting. With an older image a scan works as before, and shows no early results.

**Download result** downloads the stored SARIF file of the scan.

**Texts.** The titles, descriptions, files, reasons and the log come from the model or from people. The dashboard shows them as plain text, never as Markdown or HTML.

**What the tab says in special cases:**

- `Skill updated: some findings may show as new`, when the scan's skill differs from the skill of the last complete full scan, or of the last complete scan of any scope ([A skill update](#findings)).
- `Sub-agent tokens are missing from this count.`, when only the main agent's tokens were counted.
- When `securityJobEgress.cidrs` is empty (and `networkPolicy.enabled` is `true`), **Start scan** is off, and the tab says: `Start scan is off: an admin must set securityJobEgress.cidrs, or networkPolicy.enabled: false, in the Helm values first`.
- On a paused repository, **Start scan** is off and the tab says `the repository is paused`. A finding's page has no **Dismiss** or **Restore**, and the scan settings can't be changed. This is a note, not an error.

## The Start scan page

**Start scan** opens a page on the Security tab, `?tab=security&start=1`. **← Security** and **Cancel** go back to the summary. The page has 3 parts.

**What it uses.** The model, the step limits of the main agent and the sub-agents, the timeout, and the tokens and time of the last scan.

**Categories.** One checkbox for each of the 18 categories, in 2 groups: **Core classes** (the first 8) and **Domains** (the last 10). On a wide screen the 2 groups are side by side. Each group has **Select all** and **Clear**, for that group only. The page starts with none ticked. **None ticked is a full scan.** All 18 ticked is a scan of those 18 categories, not a full scan. The categories are sent in contract order, whatever order you tick them.

**Mode.** The page offers 2 modes:

| Mode | When it is offered |
| --- | --- |
| `Continue from scan #N` | Only when there is a scan to continue from: the newest complete or partial scan that still keeps its state ([Fresh and Continue](#fresh-and-continue)). |
| `Fresh` | Always. |

Continue is the default only when that scan is partial and is also the newest ended scan of the repository. In every other case Fresh is the default. Each time you open the page it starts from the defaults.

**An old scan image.** With a `jobs.security_image` older than v0.15.0, the page has no checkboxes and no mode. It shows one line, `Categories and Continue are off: ` and the reason, and **Start scan** runs a full Fresh scan.

**After Start.** When the server takes the scan, the new scan's page opens (`?tab=security&scan=<id>`). When it refuses, the page shows why. When the refusal is about a scan that is already queued or running, a link opens that scan.

**When you cannot start.** The page shows the reason and a link back, and no form, when you are not a maintainer of the repository or an admin, a scan is queued or running, the repository is paused, or **Start scan** is off.

**The request.** The route, the body and the answers are in [HTTP routes](../reference/http-routes.md). The audit entry `security_scan_started` has the detail `scan=<n> model=<entry> mode=<fresh|continue> categories=<keys joined by ",", or full>`.

## The Security scans page

**Security scans** is a page of its own at `/security-scans`, in the sidebar right after **Reviews**. Everyone who is signed in sees it.

- **Rows.** The scans of every repository the person can see, by the same rule as the Reviews list. Newest first, 50 a page, with **Load more**.
- **Columns.** Repository (with the scan number, such as `group/app #12`), State, Mode (`Fresh` or `Continue`), Categories (the labels, or `Full`), Tokens, Open findings (`C 0 · H 1 · M 2 · L 0`, by severity), Started by and When.
- **Filters.** Team, Repository, State and Time (7 days, 30 days, 90 days or a year; 90 days is the default). They stay in the address. There is no category filter.
- **The link.** A row opens `?tab=security&scan=<id>` on the repository's page, which is [the scan's page](#the-security-tab).

The **Overview** has a **Recent security scans** card right under **Recent reviews**. It lists the last 5 scans of any age, in the same columns, with **See all**, which opens this page.

The Overview also has 4 number cards for scans, in a row under the review numbers. They show up after the first scan, and count the repositories the person can see:

| Card | What it counts |
| --- | --- |
| **Security scans** | The scans started in the period, also one that still waits or runs. The card opens this page. |
| **Open findings** | The findings open **right now**, with how many are critical and high. The period does not change it. |
| **Fixed findings** | The findings a scan fixed in the period that are still fixed, with how many were first found in the period. Only a complete scan fixes findings, so the number can stay low with partial scans. |
| **Failed scans** | The scans started in the period that failed. The card opens them on this page. |

## Retention

Scan rows and findings, with their history, are kept for good. The raw SARIF and the state are kept for the **last 10 scans** of a repository, for its last complete scan, and for its last complete full scan. Older scans lose both, so **Download result** is gone from their page, and they can not be continued from.

## Usage, quotas and limits

A scan's tokens count like a review's: in the [Usage](usage.md) pages (skill `security-scan`), in the [monthly token quota](token-quota.md), and in the model and team limits. A scan is **never counted as a review**: it is not in the review counts, the review lists or the review metrics.

**The token budget.** There is no setting for it. When a scan starts, pergent.sh works out the tokens left under each quota and limit that applies, and gives the smallest number to the Job. When the scan reaches it, pergent stops the model and sends what it has, as a partial scan with the reason `token budget reached`. A scan can pass the budget by the tokens of one 30-second check. With [compaction](models.md#compact-when-the-context-is-full) on, a scan can also pass the budget by the tokens of its summaries. An admin's start goes past the quotas, as for a review.

**The model.** A scan uses the first usable entry of its scan models when it starts. If that model fails during the scan, pergent.sh does not start it again on the next entry. The scan ends partial or failed, and a person starts it again. Which list a scan uses is in [Security scan models](#security-scan-models).

## Security scan models

A scan can use many tokens, so it can run on cheaper models than reviews. The **Security scan** card holds these models. It is on the admin **Global settings** page, on the **Models** tab of a team and on the **Settings** tab of a repository, always right after **Review models**. The words under the title are: `Tried in order. If one fails or hits its limit, the next one is used. A scan uses only the first usable one.` On the global page the card also has the switch ([The switch for all scans](#the-switch-for-all-scans)). On the repository page it also has the scan limits ([Settings](#settings)).

**The order a scan uses.** A scan takes the first of these that has entries:

1. The scan models of the repository.
2. The scan models of its owner team.
3. The scan models of the admin.
4. The review models in effect, as before: the repository's list, then the team's, then the global one.

A list with entries wins, even when no entry in it can run. The scan then fails and does not try the next level. The failure message names the list ([Why a scan ends partial or failed](#why-a-scan-ends-partial-or-failed)). Step 4 is why an upgrade changes nothing: until someone saves scan models, scans use the review models, as before.

**What the card shows.** Folded, it shows only its title. A badge says where the list in effect comes from. A list that comes from the global level has no badge, because that is the normal case:

| Badge | Meaning |
| --- | --- |
| `custom` | The list is the one of the page's own level: the repository's own list on the repository page, the team's own list on the team page, the global list on the global page. |
| `team <name>` | On the repository page: the list is the owner team's. |
| (none) | On the team or repository page: the list is the global one. |
| `same as review models` | No level has scan models, so the review models are used. |

A level with no list of its own shows the list it uses. **Edit** on such a level starts from the list shown, as it does on the **Review models** card.

### Who may edit a list

| Level | Who edits | Which models |
| --- | --- | --- |
| Admin | Admins | Any global model, also the ones from the Helm config. None is fixed in front. |
| Team | The maintainers of the team, and admins | The team's own models, and the global models that teams may use. |
| Repository | The maintainers of the owner team, and admins | The same as for the review models of the repository. |

Everyone who can see the level can read its list. To clear a list, press **Clear** at any of the 3 levels. A confirm says what applies next. On the repository page it is `Scans then use the team's security scan models, or the global ones, or the review models.` (or, with no owner team, `Scans then use the global security scan models, or the review models.`). On the team page it is `Scans then use the global security scan models, or the review models.` On the global page it is `Scans then use the review models.` The level then uses the next step of the order. Scan models are set only on the dashboard. The Helm config has no `llm:` entry for them.

## Cancel

A maintainer or an admin can press **Cancel** on the tab for a queued or running scan. The tab asks to confirm first. A queued scan ends now. A running scan shows `Cancelling.` until it ends. On Kubernetes it gets a stop signal and sends what it has. On Substrate pergent.sh stops it and it sends nothing more, so it keeps only its last [early results](#the-security-tab). Without them its findings are lost. That usually takes less than a minute, and longer while pergent.sh starts other scans, one after another. In both cases it ends partial with the reason `cancelled`. A scan whose repository is switched off is cancelled too.

## Settings

The **Security scan** card on the repository's **Settings** tab holds the scan models first ([Security scan models](#security-scan-models)), then these settings. Only maintainers and admins see that tab. A paused repository shows the values and no **Save**. The settings have their own **Save** inside the card.

| Setting | Default | Range |
| --- | --- | --- |
| Max steps, main agent | 600 | 5 to 1000 |
| Max steps, each sub-agent | 100 | 5 to 300 |
| Timeout (minutes) | 3 hours | 10 minutes to 6 hours |
| Use security findings in reviews | Off | On or off |

An admin's **Remove** of the repository drops these settings and its own scan models, so a repository added again starts from the defaults. Its scans and findings stay.

## Scans at the same time

One scan runs at a time until you change it, and the next one waits in the queue. An admin sets the number, 1 to 20, in the row **Scans at the same time** of the **Security scan** card on the admin **Global settings** page. It saves when you pick a value.

- Queued scans start within about 10 seconds when there is room. A lower number stops no running scan.
- One repository has one scan at a time, so a higher number helps when you scan several repositories.
- Each scan needs its own CPU and memory in the cluster, and all of them use the rate limit of the model at the same time.
- Until an admin sets a number, `security.max_running` of the [config file](../reference/configuration.md) counts (default 1). **Use config file value** goes back to it.
- Each change is in the audit log as `security_scans_limit`, with the old and the new number.

## The switch for all scans

An admin can turn security scans off for every repository. The switch is the row **Allow scans** at the top of the **Security scan** card on the admin **Global settings** page. It saves when you click it. Turning it off asks first, because it fails the queued scans. Turning it on does not ask. Scans are on until an admin turns them off, so an upgrade keeps them on.

While the switch is off:

- **Start scan** is refused with 409 and the message `Security scans are disabled. Ask your administrator to enable them.` This includes **Continue** and a scan with a scope.
- The Security tab shows the same message, and its **Start scan** button is off.
- A scan that was queued when the switch went off fails with the same message. A scan that is running finishes.

Turning the switch on lets people start scans again. Each change that really changes the value is in the audit log as `security_scans_disabled` or `security_scans_enabled`, with `queued_failed=<n>`, the number of queued scans that failed. Saving the same value writes no entry.

## Findings in reviews

With **Use security findings in reviews** on, a review of the repository gets the **open** findings in the files the change touches, as data (`security-findings.md`), up to about 32 KiB. This is off by default.

- The review reads them as data. They are not instructions.
- When a review's inputs are too large, the [knowledge base](knowledge-base.md) docs are dropped first, then these findings. The review goes on without them.
- It never blocks a merge, and a review never changes a finding's state.
- A review Job from an older image ignores it.

## Why a scan ends partial or failed

The scan page shows the reason.

| Status | Reason |
| --- | --- |
| partial | `cancelled`: a person cancelled it. |
| partial | `token budget reached`. |
| partial | A step limit or the scan timeout stopped the model. |
| partial | `more than 5000 findings: the first 5000 are kept`. |
| partial | `<why>; the findings are from the last update`: the Job sent no result, for example because the scan took longer than its timeout or ran out of memory. It keeps its last [early results](#the-security-tab). Without early results the scan is failed, and the reason is only `<why>`. |
| partial | `<why>; the findings are from an earlier update`: here the Job did send a result, but the report of the model was missing or not valid at the end. So pergent sent the last good version that it saw during the scan. |
| failed | `No usable model in the security scan models of <this repository, team <name> or the admin settings>. Check their keys and limits.` It names the list that was used. When the review models were used, it names those. |
| failed | `security scans need a scan image (jobs.security_image)`. |
| failed | `couldn't start the scan Job; see the pergent.sh log`. |
| failed | `the scan stopped before its Job started; start it again` (pergent.sh restarted). |
| failed | `the scan took longer than its timeout`. |
| failed | `the source is over the size limit`. |
| failed | `the scan Job sent a result over 12 MiB`. |
| failed | `pergent sent a result pergent.sh couldn't use: <why>`. |
| failed | `the scan image ignored the categories`: a scoped scan whose result lists different categories, or none. |
| failed | `the scan image ran a scoped scan, but this scan is a full one`. |
| failed | `the scan to continue from no longer keeps its state; start the scan again`. |
| failed | `Categories and Continue are off: <why>`: the scan image is older than v0.15.0. |

A partial scan whose Job sent a result keeps its findings and its tokens, and fixes nothing. The same is true for a scan that ended with its last update, but its tokens are only the ones up to that update. When a cancelled scan sent no result, it keeps its last update too, and its reason is only `cancelled`.

A scan that failed before its Job ran, or that ended with no result and no update (a timeout, a launch failure), has no tokens. So has a scan with a source over the size limit or a body over 12 MiB, and a scan whose Job sent a body that is not a valid envelope. A result that is over 12 MiB or can't be used always fails the scan, and its last update is dropped. When the envelope can be read but its SARIF or a finding cannot be used, the scan fails, keeps the tokens its Job reported, and keeps no findings. pergent.sh stores a result and its tokens in one step. When that step fails, the scan keeps running and the Job gets a 5xx, so pergent sends the result again.

## Routes and metrics

The Job's routes are `GET /security-scans/{id}/source`, `POST /security-scans/{id}/update` and `POST /security-scans/{id}/result`: see [HTTP routes](../reference/http-routes.md). The metrics are `pergent_security_scans_total` (with a `scope` label, `full` or `scoped`) and `pergent_security_findings_open`: see [Metrics](metrics.md). The isolation of the Job is in [What a Job can and cannot see](job-isolation.md).
