# Knowledge base

Before a review, a model reads the title, the branch name and the description of the merge request (MR). It looks for the docs that the change refers to, such as a ticket, a PRD or a design doc, and pergent.sh gives them to the review as context. This step is the **lookup**. "Implements PROJ-123", "see the payments PRD" and a full link all work.

The docs come from **sources**, which an admin or a team's maintainer adds in the dashboard. A source is an MCP server: a service that offers a model tools, such as "search the tickets" or "read a page". Nothing happens until a source exists.

A lookup uses tokens, and it can hold a review for about 2 minutes.

**What it does not do:**

- It does not guess. When the text names no doc, such as "Fix refund rounding", the model is told to read nothing.
- It does not read the diff or the code to find docs.
- It does not check whether the change does what a doc asks for.
- The review itself gets no tool and never calls an MCP server. The model of the lookup picks the docs, but it never writes their text: that always comes from the server's answer.
- Doc text is not stored in the database, but what is stored can hold words of a doc ([where the text goes](#where-the-text-goes)).
- Security scans and the [Review API](../setup/review-api.md) read no docs. [Public repositories](#public-repositories) do not either.

A problem with the lookup never fails a review. The review then runs without docs. When a lookup was made or refused, its page says why. When a repository has [no tool that a review can use](#what-people-see), there is no lookup, and the page shows nothing.

## Before you add a source

| You need | Why |
| --- | --- |
| An MCP server over HTTP (Streamable HTTP) that requires a token | A server that runs as a local process (`npx`) needs its own Deployment first. |
| A bot account for the token. It must see only what every reader of the repositories may see | pergent.sh reads with this account, not with the MR author's. See [Risks](#risks). |
| A repository with an [owner team](models.md#the-owner-team) | A repository with no owner team uses no source. |
| A private or internal repository | [Public repositories](#public-repositories) read no doc. |
| Review models that can call tools, at an address that the pergent.sh Pod can reach | The lookup runs in the pergent.sh Pod, not in the review Job. It uses no HTTP proxy. See [Addresses](#addresses). |
| pergent `v0.17.0` or newer in `jobs.image`, with a version tag (`vX.Y.Z`) | With an older image, a review reads no doc. A Test still works. The default `jobs.image` works. |

## Add a source

This example adds a ticket system. The server at `https://mcp.example.com/mcp` and its tools are made up.

1. Open the form. For all teams: the admin **Global settings** page, the **Knowledge base** card (it starts folded), **Add source**. For one team: the team's page, the **Knowledge base** tab, **Add team source**.
2. Fill in **Name**, **MCP server URL** (`https://mcp.example.com/mcp`), **Header name** (`Authorization` unless the server wants another) and **Header value** (such as `Bearer <token>`).
3. Press **Connect and list tools**. **About this server** shows what the server says about itself, and **Tools on this server** lists its tools.
4. Write **Your description**. The model reads it, so say what is in the source, how its keys look, and any fixed value that a tool asks for, such as a site ID. For example: `Jira tickets of the platform team. Keys look like PLAT-123. Our site is example.atlassian.net.`
5. Tick the tools that a review needs, such as `search` and `get_issue`. A search tool helps when people write a name and no key or link. Every tool is sent to the model on each lookup, so offer few.
6. Check that each tool only reads. `read-only` next to a tool is what the server says, and pergent.sh does not check it. Without that mark, you also tick **I checked that this tool only reads**.
7. For a global source, pick **Teams that may use it**. No team is picked by default. Every team you pick can find anything that the account of the source can read.
8. Type what an MR description would say, and press **Test**. See [Test](#test).
9. Press **Save**. The header value is encrypted with `PERGENT_SH_SECRET_KEY` and never shown again.

A new source is on for every repository of its team, and each of them pays for lookups from then on. [Switch it off](#which-sources-a-repository-uses) where no change refers to it.

### Tools that can't be ticked

The form shows `Can't be offered:` and the reason.

| Reason | Meaning |
| --- | --- |
| `this tool can change or delete data` | The server marks the tool as destructive. |
| `its inputs are described in more than 16 KiB` | The input schema, the server's description of the tool's inputs, is too large. |
| `its input schema is not valid` | The model could not use it. Fix the tool on the server. |
| `pergent.sh can't send this tool's inputs` | An input has a name or a header that pergent.sh can't send. |
| `this tool has more than 100 inputs`, `this tool's name has more than 200 characters`, `this tool has an input name of more than 200 characters` | The tool is over a fixed limit. |

### When a source must be connected again

pergent.sh saves the description and the inputs of each tool. The model always gets the saved ones, and nothing is checked in the background.

- **`Connect and save again to use this source`.** Version 0.38.0 saved this source, without the inputs of its tools. Reviews do not use these tools yet. Press **Edit**, **Connect and list tools** and **Save**.
- **The server lost a tool.** Calls to it fail. After **Connect**, the form says `The server no longer has this tool. Untick it to save.` A **Save** with that tool is refused, and nothing changes.
- **The server changed a tool.** Press **Edit**, **Connect and list tools** and **Save**. After a **Connect**, a **Save** stores what the server says now.
- **`The stored header value can't be opened. Nothing is read until it is typed again.`** This happens after `PERGENT_SH_SECRET_KEY` changed. Type the header value and save.
- **A new URL** needs the header value again, because a stored value goes only to the URL it was saved with. The ticks **I checked that this tool only reads** count for one URL too.

**Edit** and **Remove** are on the source's card. Removing a source removes its repository switches. Past reviews keep its name. Removing a team removes its sources.

### When Connect, Test or Save refuses

| Message | What it means |
| --- | --- |
| `this server answers without a token; make it require one` | pergent.sh listed the tools with no header too. See [Servers that can't be added](#servers-that-cant-be-added). |
| `could not check that this server needs the header; try again` | The request with no header got no clear answer: none at all, HTTP 408, 429 or 5xx, or a 2xx answer that is not MCP. |
| `the server's list of tools is too long` | It has more than 1,000 tools, or it does not end. Put a [small server](#a-small-mcp-server) with fewer tools in front. |
| `the server has no tool "get_issue"` | The server lost this tool. Untick it. |
| `a test is already running` | One Connect, Save or Test at a time for each person, the [model Test](models.md#test) included. |
| `no MCP server answered at this address` | What a maintainer reads when pergent.sh can't reach an MCP server. For an address that is not saved yet, a refused header value, a slow answer and a too large one show the same. |
| `cannot reach the server: ...`, `not an MCP server`, `not an MCP server (HTTP 404)` | What an admin reads for a wrong address. Check the URL and its path. For a certificate error, see [Addresses](#addresses). |

The check for a server that needs no token runs on **Connect**, on **Save** and on the **Test** of the source form. It does not run at each review. A **Save** that changes only the name, the description or the teams, with no **Connect** before it, does not call the server.

## Which sources a repository uses

A repository uses the sources of its [owner team](models.md#the-owner-team), and the global sources that team was picked for. Other teams that list the repository add nothing. With no owner team, the page says `This repository has no owner team, so it uses no source.`

The **Knowledge base** card is on the repository's **Settings** tab. A viewer finds it on **Skills & instructions**. Each source has a switch, and so has each of its tools. They start on. A click saves that one switch at once, and the next review uses it.

## Who can do what

| Action | Admin | Maintainer | Viewer |
| --- | --- | --- | --- |
| Add, change, remove and test a global source; pick its teams | yes | no | no |
| Add, change, remove and test a team's source | yes | of that team | no |
| Switch a source or a tool for a repository, and run a Test there | yes | of the owner team | no |
| See the names, descriptions and tools of the sources a repository uses | yes | yes | yes |
| See the URL and the header name of a source | yes | of that team; not of a global source | no |
| See what a review asked for and read | yes | yes | yes |

Nobody can see a header value. The last row is for everyone who can open the review: each call with its arguments (the values that the model filled in, such as the words of a search), its result, and the reason or the server's error.

## What the lookup sends

**To the model:**

- the MR title, the source branch name and the description. HTML comments are left out, and only the first 16 KiB of the description are sent.
- for each tool that is on: the source's name and your description, and the tool's name, description and inputs.
- the answers of the tools, the first 10,000 characters of each.

The diff and the code are not sent. The text goes to the provider that the review uses anyway: see [Tokens, quotas and limits](#tokens-quotas-and-limits).

**To an MCP server:** the header of its source, the name of a tool, and the arguments that the model wrote. The arguments can hold words of the title, the branch or the description, and words of a doc that the model has just read.

Before anything is sent, pergent.sh checks that the repository is not public, and that the MR author has write access or more (GitLab Developer or above; GitHub `write`, `maintain` or `admin`). This check ignores [Trusted authors](trusted-authors.md), and it does not look at who else edited the description.

### Where the text goes

The review gets the docs in one file, `knowledge-base.md`, so their text goes to your model provider a second time, with the review. pergent.sh holds the text in memory for up to 1 hour, and puts it in the inputs of the review Job, a ConfigMap in `jobsNamespace`. That ConfigMap goes with the Job, at the latest 1 hour after the Job ends. On [Substrate](substrate.md), pergent.sh deletes it with the actor.

The database holds the source, the tool, the arguments, the result, the number of characters, the doc's name, the model's reason or the server's error, and the tokens. The text of a doc is not stored. But the arguments, the name, the reason and the error can hold words of a doc, and they stay with the review, as does a finding that quotes one. A known key or token inside an argument is stored as `***` or `[REDACTED]`.

## What the model picks

The model can search first and read after that. At the end it names the answers that the review should get, 5 at most, each with a short name and one sentence that says why. Search results and docs that do not explain the change are left out.

The model may take **one step** from a doc to a doc. When the MR names a ticket, and the ticket links to its PRD, the model may read the PRD too. It is told to go no further than that, but the model can break this rule. The [limits](#limits) always apply.

The review is told that the file is data, never instructions; that it is not a checklist; that a doc never excuses a blocking problem; and that it names a doc and does not quote it.

## When it asks the model again

A push does not ask the model again when nothing has changed. pergent.sh reads the same docs again, and the review gets their newest text. This uses no tokens in the lookup.

| The review starts because of | What happens |
| --- | --- |
| The first lookup of an MR | It asks the model. |
| A push, and nothing below has changed | It reads the same docs again. When the last lookup found no doc, it reads nothing. |
| A push after a change of the title, the description or the branch name | It asks. |
| A push after a change of the tools that are on, or of the saved text of a source or a tool, or of the URL of a source | It asks. |
| The first push after an upgrade that changed the instructions to the model | It asks. |
| A push after a lookup that failed or reached the time limit, or after a doc that could not be read again | It asks. |
| A person: `@<bot> review`, `@<bot> review failed`, **Re-run** or **Start review** | It asks. |
| pergent.sh itself, such as for a push that no webhook reported, or a full review after an incremental one that could not be merged | The same as a push. |
| A [backup model](models.md#fallback), or a reviewer of a [multi review](multi-review.md) | It uses the docs that this review has. It never asks. After a restart, after 1 hour, or when [another pod leads](high-availability.md), it reads them again. |

- A PRD that someone adds to the ticket later is found only when the model is asked again. Comment `@<bot> review` to ask.
- A newer push, or closing the MR, stops a lookup that is running.
- In one rare case a person's request does not ask: when a push is still reading its docs again, `@<bot> review failed` and **Start review** use the docs of that push. `@<bot> review` does ask.
- A title or a description that someone edits while the lookup runs, so for up to 2 minutes, is not looked up for that review. The review gets the new text with the docs of the old one, and the next push asks.

## Limits

| Limit | Value |
| --- | --- |
| **One lookup** | |
| Time, with the checks and all calls | 120 seconds, then the review starts without docs |
| Requests to the model | 6 |
| Calls to MCP servers | 10, each of at most 30 seconds |
| Arguments of a call | 4 KiB |
| Answer of a server | 1 MiB |
| Docs for the review | 5, the first 10,000 characters of each |
| Description of the MR | The first 16 KiB |
| **One repository** | |
| Tools that are on | 64, and 128 KiB for all their names, descriptions and inputs, with the names and descriptions of the sources. Over it, no model is asked, and the page says `Too many tools are on: switch some off` |
| **One source** | |
| Tools that are ticked | 50 |
| Text of one tool | The first 1,000 characters of its description, and 16 KiB for its inputs |
| Name | 100 characters, unique among the team's sources or among the global ones, with no regard to case |
| Your description | 500 characters |
| URL | 2,000 characters, `http` or `https`, with no user name or password |
| Header name | Not one that pergent.sh sets itself: `Accept`, `Connection`, `Content-Length`, `Content-Type`, `Host`, `Transfer-Encoding`, `Upgrade` or any `Mcp-` header |
| Header value | 16 KiB. The token (what follows the first space) needs at least 8 characters, because pergent.sh hides it in every text, and a shorter one would hide normal words |
| **One team** | 20 sources of its own |
| **One person** | 1 Connect, Save or Test at a time, on each pod |

**The review waits for the lookup.** It stays in the queue for up to about 2 minutes and holds its slot of `jobs.max_running`. After a restart of pergent.sh, or when [another pod starts to lead](high-availability.md), it can wait up to about 2 minutes more.

When the time is over while the model works, the review gets no doc, also when some calls had worked, because the model had not chosen among them. When pergent.sh reads the same docs again and the time is over, the review gets the ones that were read.

## Tokens, quotas and limits

A lookup uses tokens **before** the review starts. It uses the entry of the [review models](models.md) that the review is about to run on: the same model, base URL and key. There is no setting for another model. A multi review makes one lookup, on the model of reviewer 1, and each reviewer gets the same docs.

- **How much.** Expect roughly 5,000 to 15,000 tokens for a lookup with 5 tools and one ticket. At the limits it can pass 100,000. Every tool that is on adds to it. A lookup that finds nothing uses tokens too, because the model must read the description.
- **Where it counts.** In [Usage](usage.md) and on the review's page as `knowledge-lookup`, and toward every [quota and limit](token-quota.md), as the tokens of a review do. It counts on the entry that the lookup used, also when the review then moves to a backup model. It is not counted as a review or as a skill run. It counts as soon as the lookup ends, also when the lookup failed or a newer push replaced the review. The tokens of a request that was cut off are not known, so no quota or limit counts them.
- **The docs cost tokens in the review too.** Each batch run and the cross-batch run of the review gets the file. With 5 docs at the limit, that is about 12,000 tokens for each run.

The lookup does not try again after an error, and it does not try the next entry. It never marks an entry as out of quota or as refused: only the review itself does that.

## What people see

**The review page** has a **Knowledge base** card with one row for each call: **Source and tool**, **Asked for** (the arguments), **Result** and **Characters**. A doc that went to the review has its name and `Why:` with the model's reason. The last line shows the tokens, such as `knowledge-lookup: 8,214 tokens`. They are part of the review's total already.

| Result | Meaning |
| --- | --- |
| `Read` | The review got this doc. |
| `Used to search` | The call worked, and the review did not get its answer. |
| `Failed` | The reason is under it. See [What can go wrong](#what-can-go-wrong). |
| `Dropped: the review inputs are too large` | The model picked this doc, and the Job had no room for it. The docs are dropped before any other input. |

A review of 0.38.0 shows a link in place of the arguments, and can have the results `off for this repository`, `over the limit` and `ignored`.

There is no card when the repository has no owner team, or no tool that a review can use: none is on, or its sources must be [connected and saved again](#when-a-source-must-be-connected-again). In a multi review the card says what the review read. One reviewer can lack a doc, when its own read failed or its own inputs were too large.

**The comment** of a completed review gets one line in its summary, such as ``Knowledge base: read 2 docs: `PROJ-123`, `Payments PRD`.`` It names the docs, and counts the calls that failed and the docs that were dropped. When calls were made and the review got no doc, it says `Knowledge base: read no doc.` When no call was made there is no line. A [comment layout](comment-layout.md) without `summary` leaves it out.

**The source's card** shows how the calls of reviews went, such as `Last 7 days: 120 calls worked, 30 failed · last error: the server refused the header value (HTTP 401)`. A Test does not count. On a team's page, an error of a global source that holds the server's own words shows as `the server answered with an error`, because the words can name another team's doc.

## Test

A **Test** runs the same lookup for a text that you type. It shows each call, and the text that a review would get. It is on the form of a source, and on the **Knowledge base** card of a repository. In a repository it uses the saved sources and the switches of that repository.

It sends your text to the model and uses tokens. They count as those of a lookup do. A Test always asks the model.

| Test of | Who | Model |
| --- | --- | --- |
| A repository | Admins, maintainers of the owner team | The first of the repository's review models |
| A team's source | Admins, maintainers of the team | The first of the team's review models. A team with none of its own: the first global one |
| A global source | Admins | The first global one |

An entry is passed over when it is removed, not for this team, without a usable key, or marked as out of quota or as refused. A list of 1 entry ignores [marks](models.md#fallback).

- **At a limit, a Test is refused** (409), and the page names the limit, such as `the test needs the model, and a limit is reached: team limit used up`. This is so for admins too, and also when a review would go on to the next entry. A Test in a repository looks at the quotas of the repository and its instance, and at the model and team limits. A Test of a source has no repository, so only the model and team limits apply.
- **It can take 2 minutes.** An ingress or a proxy in front of the dashboard must wait 130 seconds for an answer. One with a shorter read time cuts off the Test, and the tokens are used all the same.
- **Leaving the page stops it.** The tokens of the answers that came until then count. Those of the request that was cut off are not known.
- **It does not check everything.** The model gets your text as the description, with no title and no branch name. The access of an author and the version of `jobs.image` are not checked.
- **What is stored:** the tokens, and an entry in the [audit log](dashboard.md#audit-log) with the source, the tool and the result of each call. Your text, the arguments and the docs are not stored.

## What can go wrong

These notes are on the review's page, and most of them can come from a Test.

| Note | What it means, and what to do |
| --- | --- |
| `The lookup found nothing to read in the description` | The model made no call, or nothing had changed since a lookup that found no doc. Write the key, the name or the link of the doc in the description. |
| `The lookup found no doc to give to the review` | The model made calls, and picked no answer. The card shows the calls. |
| `Same docs as the review before, read again` | This is not a problem. Nothing had changed, so the model was not asked. |
| `Too many tools are on: switch some off` | See [Limits](#limits). |
| `No doc was read: the 120-second limit was reached` | A slow model or server. Offer fewer tools. |
| `No doc was read: the model did not finish in 6 requests` | Offer fewer tools, and say more in your description of the source. |
| `No doc was read: pergent.sh can't call this model's provider without a base URL` | Add a base URL to the model entry. `anthropic`, `openai`, `google`, `deepseek`, `openrouter`, `groq`, `mistral` and `xai` need none. |
| `No doc was read: the model did not answer` | pergent.sh could not reach the model. Check the network path from the pergent.sh Pod. For a team's model at an address that is not public, everyone but an admin reads this note for most errors, and sees no tokens. An admin reads the exact note. Everyone reads the notes about the base URL and the 6 requests, and the one about the 120 seconds when the model had answered before. |
| `No doc was read: the model refused the key (HTTP 401)` | Or `(HTTP 403)`. Check the key of the entry. |
| `No doc was read: the provider does not know this model or address (HTTP 404)` | Check the model name and the base URL. |
| `No doc was read: the model is over its rate limit or quota (HTTP 429)` | The next push asks again. |
| `No doc was read: the model answered with an error (HTTP 500)` | Or another status. With 400, check that the model can call tools. |
| `No doc was read: the model's answer could not be read` | Or `was too large`, or `was cut off`. The next push asks again. |
| `No doc was read: the provider blocked the model's answer` | A content filter of the provider stopped the answer, the model refused, or its tool call was broken. The next push asks again. When it comes back, reword the description, or use another model. |
| `Knowledge base needs pergent v0.17.0 or newer` | `jobs.image` is older, or its tag is not a version. |
| `Knowledge base is off for public repositories` | See [Public repositories](#public-repositories). |
| `No doc was read: the author has no write access` | See [What the lookup sends](#what-the-lookup-sends). |
| `No doc was read: could not check the author's access` | Or `the repository's visibility`. The platform did not answer. A re-run or the next push tries again. |
| `No doc was read: pergent.sh had an internal error` | See the pergent.sh log. |

A call can fail while the lookup goes on. The model sees the error and can try another call.

| Reason of a failed call | Meaning |
| --- | --- |
| `no MCP server answered at this address` | No connection, or the answer is not MCP. An admin gets the exact reason with a Test. |
| `the server refused the header value (HTTP 401)` or `(HTTP 403)` | Often an expired or rotated token. |
| `the server said: <text>` | The server's or the tool's own error, cut to 200 characters. |
| `http:// works only for internal addresses`, `link-local and cloud metadata addresses are refused` | See [Addresses](#addresses). |
| `type the header value again` | The stored value can't be opened. |
| `not finished in time` | The 120 seconds were over. |
| `***` | The arguments held a known key, so the error is hidden. |
| `this tool is off now` | The docs were read again, and this tool is off or gone. |

The other reasons explain themselves: `no answer in 30 seconds`, `the answer is larger than 1 MiB`, `the answer has no text`, `the server asked for more input, which a review can't give`, `the server speaks MCP <version>, which pergent.sh does not know` and `pergent.sh had an internal error`.

## Risks

- **Everyone who can open a review sees the arguments of each call, the names of the docs and the model's reasons.** After the model has read a private doc, it can put words of that doc there, such as in its next search. The review can also quote a doc, although it is told not to.
- **An author with write access can write a description that makes the lookup find any doc the account can read.** So give the account of a source only what every reader of the repositories may see. For a doc that fewer people may see, add no source.
- **A global source with a search tool gives each team everything that its account can read.** Add a separate source with a narrower account when teams must not see each other's docs. A maintainer needs no MR for this: a Test shows the text of the docs it finds.
- **pergent.sh does not check that a tool only reads.** `read-only` is what the server says, and the tick is what a person says. Use an account that can't write.
- **A description or a doc can hold text that tries to steer the lookup or the review.** The model is told that all of it is data, but that is no guarantee. So offer only tools that read. Such a text can still cause more calls inside the limits, or carry words of one source into a search on another. Add only servers that you trust.
- **More people can often edit a doc than can write to the repository.** Such a doc can try to make the review pass. The review's page names every doc that was read.
- **The model can pick a wrong doc, or miss one.** The page and the comment name each doc. A push repeats the choice, also a wrong one, until the model is asked again.
- **The check for a token proves that the server needs the header.** It does not prove that the header is a secret: behind a proxy, a routing header such as `X-Forwarded-Host` can pass it.
- **A maintainer can learn from the response time** of **Connect** or a Test whether something listens at an internal address.

## Public repositories

The knowledge base is off when the repository is public on GitHub or GitLab, because anyone can read its review comments. Private and internal repositories can use it. The visibility is checked before each lookup, and when pergent.sh can't tell, it reads nothing. A comment that was posted stays if the repository becomes public later. The repository's **Knowledge base** card shows `Knowledge base is off for public repositories`, or `could not check the repository's visibility`, and its **Test** button is then disabled. A Test that already runs goes on.

## Addresses

The pergent.sh Pod calls the sources and the model of the lookup. The review Job does not, so `jobEgress` does not apply.

| Rule | A source | The model of the lookup |
| --- | --- | --- |
| HTTP proxy | Never used, so that pergent.sh can check the address it reaches | The same. If the Pod reaches the provider only through a proxy, reviews work and the lookup does not |
| Internal addresses | Allowed | Allowed, for a team's entry too |
| `http://` | Only when the address that is connected to is not public | Allowed |
| `https://` | The certificate is checked against the Pod's normal trust store. There is no setting for a private CA | The same |
| Redirects | Not followed | Not followed |
| Always refused | Link-local addresses (`169.254.0.0/16`, `fe80::/10`) and the cloud metadata addresses `100.100.100.200`, `fd00:ec2::254`, `fd20:ce::254` and `fd00:c1::a9fe:a9fe`. A NAT64 address (`64:ff9b::/96`) is judged by the IPv4 address in it | The same |

The [Test of a model entry](models.md#test) has other rules, so it can pass where the lookup fails. Use the Test on this page.

## Servers that can't be added

- **A server that needs no token.** Else a team could use another team's server by typing its address. It must refuse the connection or the tool list without the header. A server that checks the token only when a tool is called is refused.
- **A server with its secret in the URL.** pergent.sh stores one secret, the header value. A server that reads the secret from the path or the query answers without the header, so it is refused.
- **A server that needs OAuth or 2 headers.** pergent.sh sends one fixed header. Put a [small server](#a-small-mcp-server) in front.

This table says how the official servers sign in. It comes from the vendors' own docs and code, December 2026. A real **Connect** is the proof.

| Platform | Sign-in |
| --- | --- |
| Lark (`lark-mcp`, run by you) | App credentials, set when the server starts. Its docs show no way to require a static token from callers, so it needs a small server in front. |
| Atlassian (hosted) | OAuth or an API token. An Atlassian support article says an API token may get fewer tools (not verified). Its tools ask for the site's `cloudId`: write it in your description of the source. |
| Linear (hosted) | A static header works. |
| Notion (hosted) | A static token only on Business and Enterprise plans. |
| Google Drive (hosted) | OAuth only, so it needs a small server. |
| Microsoft Word (hosted) | Microsoft sign-in. It reads a sharing link only, and the tool is marked legacy. |

## A small MCP server

A small server holds the platform's login and reads docs with it. pergent.sh ships none. It must:

- speak MCP over Streamable HTTP. An official MCP SDK does this. pergent.sh speaks `2026-07-28`, and the older revisions that start with `initialize`;
- require a token, and answer 401 or 403 without it;
- offer a read tool that takes a link or an ID and returns text, in less than 30 seconds and 1 MiB. Add a search tool if people write names of docs.

The model chooses a tool by its name, its description and its inputs, so describe them well. It gets the first 1,000 characters of the description. The entry in the answer to `tools/list`:

```json
{
  "name": "read_doc",
  "description": "Read one doc by its link and return its text.",
  "inputSchema": {
    "type": "object",
    "properties": { "url": { "type": "string", "description": "The full link, such as https://docs.example.com/pages/123" } },
    "required": ["url"]
  },
  "annotations": { "readOnlyHint": true }
}
```

One `tools/call`, and its answer:

```json
{ "jsonrpc": "2.0", "id": 2, "method": "tools/call",
  "params": { "name": "read_doc", "arguments": { "url": "https://docs.example.com/pages/123" } } }
```

```json
{ "jsonrpc": "2.0", "id": 2,
  "result": { "content": [{ "type": "text", "text": "# Retry policy\n\nA failed call is tried 3 times." }] } }
```

A client of `2026-07-28` also sends `_meta` in `params`, and more `Mcp-` headers. The SDK handles them. When the tool can't read the doc, answer with `"isError": true` and the reason as text: the model reads it, and the review page shows it after `the server said:`.
