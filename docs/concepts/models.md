# Models

Reviews run on a model from the **review models**: a list of up to 5 entries, tried in order. An entry is a model with the key it uses. When the provider says an entry is out of quota, out of credit, or rejects its key, the review starts again on the next entry. There are review models at 3 levels: global, a team's, and a repository's.

Nothing changes on upgrade. Every review runs on the model it used before, and nothing falls back until someone puts a second entry in the review models.

## Entries

An entry has a **name**, a provider, a model, a base URL (optional), a context window and a max output (both optional), the [Compact when the context is full](#compact-when-the-context-is-full) setting and an API key.

- The name is 1 to 64 characters: letters, digits, spaces and `. _ : / + -`, starting with a letter or digit. It is unique among the global entries, and unique in its team, with no regard to case. After a fallback the merge request comment names the entry, so a name can hold no markdown.
- The same model can be added more than once, each time with its own key. The names tell them apart.
- The key is write-only. A page shows whether one is set, never the key. A Job gets only the key of the entry it runs.
- The provider and model can't be changed. Add another entry instead. The name, the base URL, the context window, the max output, the compaction setting and the key can be changed, and the change applies from the next Job.
- A new base URL needs the key typed again. A saved key goes only to the base URL it was saved with, so Save refuses a changed base URL with no key (`type the key again to use a new base URL`) and stores nothing. The same base URL, with or without a trailing `/`, needs no key.
- **An entry can need no API key**, for a model server of your own that takes none. Tick **This model needs no API key** on the add or edit form. The key field goes away, and the base URL is then required (`a model with no API key needs a base URL`). A provider with no base URL always needs a key. The list shows `No key` for such an entry. Reviews run on it with no key: the Job gets `OPENCODE_API_KEY` as an empty value. Ticking the box on a saved entry deletes its key. Typing a key on an entry with no key gives it that key. In the API, send `noKey: true` in place of `apiKey`; both together is 400 (`send apiKey or noKey, not both`). The config file's entries always need `api_key_env`.

There are 2 kinds of entries:

| | Global entries | Team entries |
| --- | --- | --- |
| Where | **Model list**, on the admin **Global settings** page | The **Models** tab of the team's page under **Teams** (`/teams/<id>?tab=models`) |
| Who adds, changes and removes them | Admins | Admins and the maintainers of the team |
| Who sees them | Admins see the list. Others see an entry's name, provider and model in the review models they can see. | Every member of the team. A viewer sees no base URL. |
| Review models that can name them | The global review models and the review models of any repository. A team's review models only while **Teams may use it** is on. | The team's own review models, and those of the repositories the team owns |

**Teams may use it** is a switch on each global entry, off by default. With it on, a team's maintainers can put the entry in their review models, and its key pays for those reviews. Turning it off makes those review models skip the entry. The config file's entries are never for teams.

| Removing | What happens |
| --- | --- |
| A global entry | Allowed while review models name it. The confirm lists them. They keep naming it, show it as `removed` and skip it. The default can't be removed: `this is the default model: make another one the default first`. |
| A team entry | The confirm lists the review models it is in. It is taken out of them, and its key is deleted. |
| A team | Its entries, its keys and its review models are deleted. Its repositories use the next review models in [Which review models a review uses](#which-chain-a-review-uses). |

### Test

The **Test** button on an entry checks that its key and base URL work. It is on the add and edit forms and on each row of the list. An admin tests any entry. A maintainer tests the entries of the team.

- **What is sent.** One fixed message, `Reply with OK`, to the model of the entry. It goes to `<base URL>/chat/completions`. For `anthropic` with no base URL it goes to `https://api.anthropic.com/v1/messages`. Only the base URL, the model and the key come from the entry.
- **`anthropic` with a base URL.** It gets the OpenAI-compatible request, with `Authorization: Bearer <key>`, as reviews do.
- **A base URL with a query or a fragment.** It can't be tested, because a `?` or a `#` would change the path that is sent. Test says `a base URL with a query or a fragment cannot be tested`.
- **Where it is sent from.** The pergent.sh server Pod sends the test to the host and port in the entry. The review Jobs' egress policy (`jobEgress`) does not apply to it, so a test can reach places that a review Job cannot.
- **Limits for a maintainer.** A team maintainer's test goes only to ports 80 and 443. A base URL with no port uses 80 for `http` and 443 for `https`. Any other port is refused with `a team maintainer can test only ports 80 and 443`, and nothing is sent. The test also goes only to public addresses. pergent checks each address it connects to. A private, loopback or link-local address, and other addresses that are not public, get the reason `not a public address`. The test never uses an HTTP proxy. To test a model server on an internal address, ask an admin. An admin's test has no limit.
- **Providers with no base URL.** `openai`, `google`, `deepseek`, `openrouter`, `groq`, `mistral` and `xai` have a known address, so they can be tested with no base URL. For any other provider with no base URL, Test says `pergent cannot test this provider without a base URL`.
- **Time and redirects.** A test waits 30 seconds at most. Each test opens its own HTTP/1.1 connection and closes it at the end. It does not follow a redirect, so you see the status of the first answer. Only one test runs at a time for each person. A **Connect**, a **Test**, and a **Save** that asks the server of a [knowledge base](knowledge-base.md) source count too.
- **The knowledge base lookup is another request.** Before a review, pergent.sh can ask the same entry which docs to read. It uses no HTTP proxy, so a model that passes this Test can fail there. See [Addresses](knowledge-base.md#addresses).
- **A form with a new base URL.** The stored key is never sent to a new place. Type the key again to test or save with a new base URL.
- **An entry with no API key.** The test sends no key header at all. It has no stored key, so it can go to a new base URL.

| Result | Status |
| --- | --- |
| Passed | 200 to 299 |
| Key accepted, rate-limited | 429 |
| Key rejected | 401 or 403 |
| Model or URL not found | 404 |
| Provider error, try again later | 500 to 599 |
| The reason (`cannot reach the host`, `no answer in 30 seconds` or `not a public address`) | no answer |
| Failed | any other status |

Admins also see the first 4 KiB of the answer, with the key replaced by `[REDACTED]`. When no answer came, admins see the error text in its place. Maintainers see the result, the status and the time, and never the answer. When no answer came, they see the reason and the time only. The page says that the message is sent from the pergent.sh server, and that Review Jobs may reach the provider by another network path. A host that works here can still fail in a Job, and the other way round.

A test changes nothing. It sets or clears no mark, counts no usage and stores nothing. Each test that was sent is in the audit log as `model_tested`, with the entry and the status, and never the key or the answer.

### Context window and max output

These 2 optional fields tell a Job how big the model is. They are on global entries, on team entries, and in the config file (`llm.context_window` and `llm.max_output`, also in each `llm.fallbacks` item: see [Configuration](../reference/configuration.md)).

| Field | What it is | Range |
| --- | --- | --- |
| **Context window** | The most tokens the model can hold, input and output together. | 4,096 to 10,000,000 |
| **Max output** | The most tokens one reply may need, thinking included. | 1,024 to the context window |

- Both are whole numbers. **Set both, or neither.** An entry with only one is refused: `Set both Context window and Max output, or neither.` The reason is that opencode puts pergent's values over its own catalog, so a missing one would replace the catalog value.
- Empty means opencode's own values, as before. Opencode takes them from its catalog.
- Set them for a model id that opencode does not know, such as one on a custom base URL or one spelled another way. Take the context window from the provider's page.
- A model id that opencode does not know gets a context window of 0 and a max output of 32,000.
- For max output, 64,000 is enough for reviews and scans. A provider that counts the asked amount against a per-minute rate limit throttles a higher value.
- A declared window sizes each reply to the room left. It does not turn on compaction. For that, see [Compact when the context is full](#compact-when-the-context-is-full).
- Whoever may change the entry's base URL and key may change these. A change is in the audit, in the same entry as other edits to the entry, with the old and the new values. It applies from the next Job.
- Every Job that runs the entry gets them: reviews, the reviewers and the judge of a multi-review, and security scans. After a fallback, the next entry's values apply.

**The pergent image.** A Job gets `PERGENT_CONTEXT_LIMIT` and `PERGENT_OUTPUT_LIMIT` only when both fields are set and the Job's image is a pergent at or above the version that reads them. A review Job is checked against `jobs.image`, a scan Job against `jobs.security_image`. An image with a digest only, a tag such as `main`, or no tag never gets them. Older pergent versions read only the context window and also size the diff batches from it, so a large window would make batches too big. That version is pergent v0.14.0, the default since pergent.sh 0.27.0. With an older image the model form says in one line that Jobs do not use the values, and Jobs run as if both fields were empty.

### Compact when the context is full

A long review or scan can fill the model's context. With this setting off, the run then fails. With it on, the model writes a summary of the conversation and continues the same run from that summary.

- **Default.** Off, for new entries and for entries that exist already. Tick **Compact when the context is full** on the add or edit form. In the config file, set `llm.compaction`, or `compaction` on a `llm.fallbacks` item. In the API, send `compaction`.
- **When to use it.** For a model with a small context window.
- **Sizes.** Opencode can write the summary before the context is full only when it knows the context window. For a model id that opencode does not know, also set [Context window and Max output](#context-window-and-max-output). Without them, opencode writes a summary only after the provider refuses a request as too long. The entry is saved with or without them.
- **Reviews and scans** share the setting: reviews, the reviewers and the judge of a multi-review, and security scans. After a fallback, the next entry's setting applies.
- **A summary can lose details.** The model may miss something that it read before the summary. A review says in a note when the model continued from a summary. The note is in the comment and on the review's page, under the skill.
- **A summary can fail.** A review whose summary fails is a failed run. A scan is `failed`, or `partial` when it already wrote a valid report. One cause is a Max output that is too low. Set [Context window and Max output](#context-window-and-max-output) to the real values from the provider's page, or use another model.
- **Cost.** Each summary is one more model call, and its tokens are in the usage. They count toward the quotas and limits when the review or scan ends. A scan's token budget does not count them while the scan runs, so a scan can pass it. The summaries of a scan's sub-agents are not counted. The tokens of summaries are also missing from the usage when pergent can't read the session, or when a signal stops the run and pergent skips the read. A run with summaries can also take longer.
- **The pergent image.** A Job gets `PERGENT_COMPACTION` only when its image is pergent v0.18.0 or later. A review Job is checked against `jobs.image`, a scan Job against `jobs.security_image`. With an older image, a digest only, `main` or no tag, the model form says in one line that Jobs do not compact. For an entry of the config file, check the image tag yourself.
- Whoever may change the entry's context window may change this setting. A change is in the audit, in the same entry as other edits to the entry.

## The config file

An `llm:` block in the config file adds one read-only global entry, `config`. `llm.fallbacks` adds up to 4 more after it, `config-1` to `config-4`. Each is named `provider/model` and shows the badge `config file`. Change them in the file.

- They are first in the global review models, in the file's order, and can't be moved there. Entries an admin adds to the global review models come after them.
- `config` is the default while it exists, so **Set as default** is unavailable. The dashboard's own default is on hold meanwhile, so that entry can be removed.
- Without the dashboard, they are the whole global review models.

```yaml
llm:
  provider: anthropic
  model: claude-sonnet-4
  api_key_env: OPENCODE_API_KEY
  fallbacks:
    - provider: openrouter
      model: qwen/qwen3.5
      api_key_env: OPENROUTER_BACKUP_KEY
fallback:
  quota_cooldown: 30m
```

Each backup needs its own `api_key_env`, in the Secret like the main key. See [Config reference](../reference/configuration.md).

## The global review models and the default

Admins change the global review models on the admin **Global settings** page, under **Review models**. They hold global entries only.

- Until an admin saves them, the global review models are the default entry alone, or the config file's entries when the file has an `llm:` block. The first entry added to the list becomes the default.
- Saving the review models makes the first entry the default.
- Once they are saved, they decide what reviews try first. **Set as default** then also moves the entry to position 1, and the other entries move down in their order. An entry that is not in the review models is added at position 1. When they already have 5 entries and the entry is not one of them, the dashboard refuses with 409 `the global review models hold 5 models and this model is not one of them: remove one first`.
- Saving them with no entries makes the default entry the only one again.

## Which chain a review uses

1. The repository's own review models, if it has them.
2. Else the review models of the repository's owner team, if that team has them.
3. Else the global review models.

### The owner team

An admin ticks **owner** on a team's entry for a repository, or for a whole instance, on the **Repositories** tab of the team's page (`/teams/<id>`). The repository page's **Teams** section does not set owners. An admin can also pick an **Owner team** when switching a repository on with **Add repository**. The repository page shows `Owner team: <team>` under its name.

- Each level has one owner at most. A second one is refused: `payments/api already has owner Payments`, or `main (whole instance) already has owner Payments` for an instance.
- The most specific owner wins: a repository's own entry, then its instance's.
- A repository with no owner team uses the global review models. Only an admin can give it review models of its own, from global entries.
- When the owner changes, the repository uses the new owner's review models. A repository's own review models keep the old team's entries and skip them, with the state `team no longer owns this repository`.

### A team's review models

On the **Models** tab of the team's page, under **Review models**. A maintainer of the team, or an admin, changes them. They can hold the team's own entries and the global entries teams may use, mixed, in any order.

A team with no models of its own shows the global review models and says `This team has no models of its own: its repositories use the global review models.` **Set team models** starts an empty list. **Clear** drops the team's models, after a confirm that says the repositories then use the global review models, unless a repository has its own.

Security scans have their own models, in the **Security scan** card. It follows **Review models** on the admin **Global settings** page, the team's **Models** tab and the repository's **Settings** tab. See [Security scan](security-scan.md).

### A repository's own chain

On the repository's **Settings** tab, under **Review models**, in the part **Reviewer 1**. A viewer has no Settings tab and sees the same card, read-only, on **Skills & instructions**. The card shows the models in effect and a badge for where they come from: `custom` for the repository's own models, or `team <name>`. The global review models show no badge, because they are the normal case. **Edit** starts from the models in effect. **Clear** drops the repository's own models, after a confirm. Reviewer 1 then uses the team's models, or the global review models when no team owns the repository. Reviewers 2 to 5 and the judge stay.

| Who | May put in it |
| --- | --- |
| An admin | Any global entry, and the owner team's entries |
| A maintainer of the owner team | The team's entries, and the global entries teams may use |
| Anyone else | Nothing: the card is read-only |

- **Models an admin saved** keep their global entries usable, even when a team owns the repository and **Teams may use it** is off for them. The card says `An admin saved these models.` A maintainer who saves them again can keep only what teams may use. The editor marks the other entries `You can't keep this entry here. Remove it to save.` After the save, they count as saved by the team.
- A repository in the config file can have its own review models too.
- A repository's review models need a model: `a repository's review models need a model: clear them to use its owner team's or the global review models`.
- **Clear all settings** on Settings leaves the review models as they are.
- The upgrade gives every repository that picked a model before review models of that one entry, saved by an admin, so it runs as before.

### What a chain may hold

A save that breaks a rule is refused with 400 and the reason. These are the rules for the review models at any level:

| Rule | Refusal |
| --- | --- |
| At most 5 entries, the config file's included | `a model list holds at most 5 models` |
| Each entry once | `a model is in the list twice` |
| A team entry only in its own team's models and in those of the repositories that team owns | `a team's model can be in its own team's models and in those of the repositories the team owns, nowhere else` |
| A global entry in a team's models only when teams may use it | `teams may not use this global entry: an admin can turn on teams may use` |
| The global review models hold global entries only | `the global review models hold global models only` |

## Fallback

When a review's Job ends, pergent.sh reads `provider_error` in pergent's result:

| Class | Means | pergent.sh |
| --- | --- | --- |
| `quota` | The account is out of quota | Marks the entry for `fallback.quota_cooldown` (default `1h`), closes this attempt and starts the next one |
| `billing` | The account is out of credit | The same |
| `auth` | The provider rejected the key | Marks the entry until someone enters a new key for it, closes this attempt and starts the next one |
| `rate_limit`, or none | A plain rate limit, a server error, a timeout | As before: the review fails, with no fallback |

- **A list of 1 entry never falls back.** It runs on its entry and fails as before. It is never marked, and it ignores marks that other lists set.
- **Each attempt reads the review models again** and takes the first entry that is not skipped and that this review has not tried. A list edited during a fallback is used as it is now.
- **When no entry is left**, the review fails with `all models exhausted:` and each entry with why it was skipped, such as `all models exhausted: main (out of quota), backup (key rejected)`. It is never approved and never `success`. A repository's own review models of 1 entry still fail with `the model chosen for this repository can't be used: an admin can change it on the repository's Settings tab`.
- **An empty list** makes the review wait, as before.
- **When only the token quotas and the model limits stop the entries this review has not tried**, the review is held as for a used-up quota ([Model and team limits](token-quota.md#model-and-team-limits)).
- After a fallback to a different model, the review of the next push is a full review on the next push ([A change of model](#a-change-of-model)).

Why an entry is skipped, as the failure text and the pages say it: `out of quota`, `out of credit`, `key rejected` (a mark), `already tried`, `removed` (`a removed model` in place of its name), `teams may not use it`, `its team doesn't own this repository`, `no usable key`, `instance token quota used up`, `model limit used up`, `team limit used up`.

### The pergent image

Fallback needs a pergent image that reports `provider_error` in its result. pergent v0.11.0, the default `jobs.image`, is the first release that does. With an older `jobs.image`, nothing falls back and no entry is marked: a review fails as before.

### Marks

A mark is on the entry, so every list that names it skips it.

- A `quota` or `billing` mark ends after `fallback.quota_cooldown`. An `auth` mark ends when someone enters a new key for the entry.
- **Clear mark** ends one now. An admin can clear any mark, and a maintainer of a team can clear the marks of the team's own entries.
- While any entry has a mark, the admin **Model list** and the team's page show the banner `Reviews skip these entries until the mark ends or someone clears it.`, with each marked entry.
- Setting a mark is audited as `model_marked`, by `pergent`, with the detail `model=<name> class=<class>`. Clearing one is `model_mark_cleared`.
- Prometheus shows marked entries as `pergent_model_entry_exhausted` ([Metrics](metrics.md)).

Each entry of the review models shows its state:

| State | Means |
| --- | --- |
| `ready` | Reviews can use it |
| `exhausted until 2026-11-21 14:00 UTC (quota)` | Marked out of quota, or `(billing)` for out of credit |
| `key rejected (auth)` | Marked until its key is changed |
| `removed` | An admin removed the entry |
| `not allowed for teams any more` | A global entry teams may no longer use |
| `team no longer owns this repository` | A team entry in the review models of a repository its team doesn't own now |
| `key can't be read` | No key, or `PERGENT_SH_SECRET_KEY` changed. Enter the key again. An entry that needs no API key never shows this. |
| `model limit used up` | Its model limit is used up this month ([Model and team limits](token-quota.md#model-and-team-limits)) |
| `team limit used up` | The owner team's limit on it is used up this month. On a team's review models, it is that team's limit. |

### Review API

An API review with a pinned model runs on that model, as before. One with no pinned model uses the global review models and skips marked entries when it starts. It does not fall back within the review. When the global review models have 2 or more entries and the provider gives a quota, billing or auth error, the entry is marked and the review fails.

## Attempts

Each attempt is a run of its own, with its own Job, result, log and tokens.

- An attempt that is dropped for the next entry ends as `fell_back`, shown as **Retried on backup**. It posts nothing: no comment, no threads, no approval and no final status.
- All attempts of a review share one `pergent` status. While a backup runs, its text is `retrying on backup model (2 of 3)`. On GitHub the same Check Run is changed.
- The review page shows the entry of the run, `<name> · entry 2 of 3 · team <team>` (or `global`), and an **Attempts** list. It links each attempt and says why an earlier one was dropped, such as `out of quota, so the review started again on the next model`.
- The **Reviews** list and the overview's recent reviews show one row per change, for its newest review. When that review fell back, the row says how many attempts it took, such as `2 attempts`.
- The tokens of a dropped attempt count in [Usage](usage.md) and in the [token quotas](token-quota.md), on the entry that used them. Dropped attempts are left out of the review counts in [Metrics](metrics.md).
- An attempt doesn't count against the re-run caps. A push during a fallback replaces it as usual, and the new head starts again at the first entry. **Re-run** starts a new review from the first entry, and marks still apply.

## The comment

The comment names the model only when the review used an entry that is not the first of the review models. A completed review then gets one footer line, `Reviewed with <name> (backup model, <reason>)`:

| Why the first entry was not used | Reason |
| --- | --- |
| Out of quota | `the main model was out of quota` |
| Out of credit | `the main model was out of credit` |
| Its key was rejected | `the main model's key was rejected` |
| Anything else (removed, not allowed, no usable key) | `the main model could not be used` |

A review that failed after a fallback has no such line. A review with no entry left lists the entries by name in its failure text, as above.

An error from the provider that names the model, the provider or the base URL says "the model" or "the provider" in the comment instead. The review's page keeps the full text.

## A change of model

The first review after a change of model is a full review, not an incremental one. It happens once per open merge request.

| Change | Full review next? |
| --- | --- |
| A different provider or model, also after a fallback to one | Yes |
| Another entry of the same provider and model, with another key | No |
| A new key or base URL | No |
| The upgrade to the release with fallback | No |

A re-run of only the failed skills uses the model set at the time, so one published review can combine results from two models, and the review after it can carry files over from that combined result.

## Where you see the model

- A review's page shows the provider and model it used, or the one it tried when it couldn't start, and its place in the list.
- [Usage](usage.md) shows the provider next to each model, and every model a merge request used.
- The [audit log](dashboard.md#audit-log) records every change to entries, keys, review models, **Teams may use it** and owner ticks, and every mark set or cleared. It names the entry, never the key.

## A new provider needs network access

Jobs reach only the addresses in `jobEgress.cidrs`. Before you add a model from a new provider, put the provider's address, or your gateway's, in `jobEgress.cidrs` ([Install](../setup/install.md)).

pergent.sh can't check this for you. A review that can't connect fails, and its log shows the connection error.

## Reviewers 2 to 5 and the judge

A repository's review models are **reviewer 1**. Reviewers 2 to 5 and a judge have their own models, for [multi review](multi-review.md). It is experimental, and it needs pergent v0.12.0 or newer in `jobs.image`, the default. They are on the repository's **Review models** card and follow the same rights as reviewer 1.

## Rolling back

See [Upgrading](../upgrading.md). Under the previous release, a repository whose review models start with a team entry, and every repository that follows a team's review models, runs on the global default.
