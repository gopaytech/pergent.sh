# Knowledge base

A review can read the docs that a merge request links to, such as a ticket, a PRD or an RFC. An admin or a team's maintainer adds a **source**: an MCP server that returns the text of a doc. When the MR title or description holds a link that a source can read, pergent.sh reads the doc before the review starts. The review gets the text as context. You set it up in the dashboard, with no config key and no Helm value, and it does nothing until a source exists.

It does not search: only full links in the MR title and description are read, so a bare key such as `PROJ-123` is not matched, and a link inside a doc is not followed. No doc text is stored in the database ([where the text goes](#where-the-text-goes)), and nothing checks whether a change meets the requirements of a doc. The review model gets no tool and never calls an MCP server. Security scans and the [Review API](../setup/review-api.md) read no docs.

## Before you add a source

| You need | Why |
| --- | --- |
| pergent `v0.17.0` or newer in `jobs.image`, with a version tag (`vX.Y.Z`) | With an older image, a review reads no doc. **Test with a link** still works. The default `jobs.image` is pergent `v0.16.0`, so reviews read no doc until you set it. |
| An MCP server over HTTP (Streamable HTTP) that requires a token | A server that runs as a local process (`npx`) needs its own Deployment first. |
| A bot account for the token that can read only the docs a review needs | pergent.sh reads with this account, not with the MR author's. |
| A repository with an [owner team](models.md#the-owner-team) | A repository with no owner team uses no source. |
| A private or internal repository | [Public repositories](#public-repositories) read no doc. |

## Add a source

This example reads tickets such as `https://docs.example.com/browse/PROJ-123`. The server at `https://mcp.example.com/mcp` and its tool `get_issue` are made up.

1. Open the form. For all teams: the admin **Global settings** page, the **Knowledge base** card (it starts folded), **Add source**. For one team: the team's page, the **Knowledge base** tab, **Add team source**.
2. Fill in **Name**, **MCP server URL** (`https://mcp.example.com/mcp`), **Header name** (`Authorization` unless the server wants another) and **Header value** (such as `Bearer <token>`).
3. Press **Connect and list tools**. **About this server** shows what the server says about itself, and **Tools on this server** lists its tools. The server wrote these texts. Of them, the review model gets only the name of the tool that read a doc.
4. Fill in **Your description (shown to repositories)** if you like.
5. Tick the box beside `get_issue` and fill in:

   | Field | Value in this example |
   | --- | --- |
   | **Reads links like** | `https://docs.example.com/browse/{key}` |
   | `issueIdOrKey (string, required)` | `{key}` |

6. If the server does not mark the tool `read-only`, check what it does, then tick **I checked that this tool only reads**.
7. For a global source, pick **Teams that may use it**. No team is picked by default. The page says: `Every team you pick can read every doc this source's account can read. Use one source per team to keep teams apart.`
8. Under **Test with a link**, paste a real ticket link and press **Test**. It reads the link as a review would, with the tools of the form, and shows the text or the reason it failed.
9. Press **Save**. The header value is write-only: it is encrypted with `PERGENT_SH_SECRET_KEY` and never shown again.

Then open a merge request in a repository of that team, with the link in its description. The review page shows a **Knowledge base** card with the result ([when there is no card](#what-people-see)).

| Field | Limit |
| --- | --- |
| **Name** | 100 characters, unique among the team's sources or among the global ones, with no regard to case |
| Description | 500 characters |
| URL | 2,000 characters, `http` or `https`, with no user name or password |
| Header value | 16 KiB. The token (what follows the first space) needs at least 8 characters: a shorter one is refused with `the header value is too short to be a secret: use at least 8 characters`, because pergent.sh could not hide it in texts without hiding normal words |
| Header name | Not one that pergent.sh sets itself: `Accept`, `Connection`, `Content-Length`, `Content-Type`, `Host`, `Transfer-Encoding`, `Upgrade` or any `Mcp-` header |
| Tools and patterns | 50 tools, 20 patterns for a tool, 100 for a source, 500 characters for a pattern |
| Team sources | 20 for a team |

### When Connect, Test or Save refuses

| Message | What it means |
| --- | --- |
| `this server answers without a token; make it require one` | pergent.sh listed the tools with no header too. See [Servers that can't be added](#servers-that-cant-be-added). |
| `could not check that this server needs the header; try again` | The request with no header got no clear answer: none at all, HTTP 408, 429 or 5xx, or a 2xx answer that is not MCP. |
| `type the header value again to use a new URL` | A stored value goes only to the URL it was saved with. |
| `type the header value again` | The stored value can't be opened, for example after `PERGENT_SH_SECRET_KEY` changed. |
| `a test is already running` | One Connect, Save or Test at a time for each person, the [model Test](models.md#test) included. |
| `no MCP server answered at this address` | What a maintainer reads when pergent.sh can't reach an MCP server. For an address that is not saved yet, a refused header value, a slow answer and a too large one show the same. |
| `cannot reach the server: ...`, `not an MCP server`, `not an MCP server (HTTP 404)` | What an admin reads for a wrong address. Check the URL and its path. For a certificate error, see [Addresses](#addresses). |

The check for a server that needs no token runs on **Connect**, on **Save** and on the **Test** of the source form. It does not run at each review. A **Save** that changes only the name, the description or the teams does not call the server.

### Change or remove a source

**Edit** and **Remove** are on the source's card. If the server removes or changes an offered tool, that tool's links show `failed`. Press **Edit**, **Connect and list tools**, fix the tool and **Save**. pergent.sh checks nothing in the background, and there is no pause switch: switch the source off for a repository, or remove it. Removing a source removes its repository switches. Past reviews keep its name. Removing a team removes its sources.

The card also shows how reads went in reviews, such as `Last 7 days: 120 read, 30 failed · last error: the server refused the header value (HTTP 401)`. A Test does not count. On a team's page, an error of a global source that holds the server's own words shows as `the server answered with an error`, because the words can name another team's doc.

## Link patterns

One pattern per line, such as `https://docs.example.com/browse/{key}`.

| In a pattern | Matches |
| --- | --- |
| `https://docs.example.com` | That scheme, host and port. The host ignores case. |
| `{name}` | One whole part of the path, and keeps its text for the inputs |
| `*` | Any text inside one part of the path |
| `**`, at the end only | The rest of the path, zero or more parts |

- The query (`?...`), the fragment (`#...`) and one trailing `/` are ignored.
- `https://docs.example.com/browse/{key}` matches `/browse/PROJ-123?tab=2`, and not `/browse/PROJ-123/history`. Add `/**` to allow that.
- A placeholder name has letters, digits and `_`, is used once, and is not `url`.
- A pattern can't hold a `.` or `..` part, because a link with one never matches.
- Two offered tools of one source can't match the same link.
- These links never match: one with a user name, one with a `.` or `..` part in the path, one with a broken `%` escape, and one where a placeholder's text holds `%`, `?`, `#`, `\` or a control character after decoding.

## Inputs

Each input of a tool gets one of these:

| Text of the input | The tool gets |
| --- | --- |
| `{url}` | The whole link, as written |
| `{key}`, a placeholder of the pattern | The text of that part of the path |
| Anything else | That fixed value, such as a site ID |
| Empty | Nothing. A required input needs a text. |

- The value is converted to the input's type: a whole number, a number, `true` or `false`. Else it is a string.
- An array or object input takes only a fixed value, as JSON text. So a tool that takes the link or an ID only in a list, or in a nested input, can't be offered.
- Each pattern must give every placeholder that the inputs use.
- A tool that the server marks as destructive can't be offered. The page shows why any other tool can't.

## Who can do what

| Action | Admin | Maintainer | Viewer |
| --- | --- | --- | --- |
| Add, change, remove and test a global source; pick its teams | yes | no | no |
| Add, change, remove and test a team's source | yes | of that team | no |
| Switch a source or a tool for a repository, and test a link there | yes | of the owner team | no |
| See which sources and tools a repository uses | yes | yes | yes |
| See what a review read | yes | yes | yes |

For a repository, everyone who can open it sees the names, descriptions, tools and link patterns of its sources, never the URL, the header or the inputs. On a team's page, only admins and that team's maintainers see those, and only admins see them for a global source. Everyone who can open a review sees its links, results and reasons, the error text of a server included.

## Which sources a repository uses

A repository uses the sources of its [owner team](models.md#the-owner-team), and the global sources that team was picked for. Other teams that list the repository add nothing. With no owner team, the page says `This repository has no owner team, so it uses no source.`

The **Knowledge base** card is on the repository's **Settings** tab. A viewer finds it on **Skills & instructions**. Each source has a switch, and so has each of its tools.

- A source and its tools start on.
- A click saves that one switch at once. When 2 people save the same switch, the last save wins. The other switches stay as they are.
- A source that is off reads nothing.
- Changes are in the [audit log](dashboard.md#audit-log).

**Test with a link** on this card uses the stored sources and the repository's switches, so a tool that is off says `off for this repository`. When 2 sources match one link, the team's own source wins over a global one, and between 2 of the same kind the older source wins. A tool that is on wins over one that is off.

## What a review does

1. It finds the `http` and `https` links of the whole MR title and description, in order, each one once, and lists them. Links inside HTML comments are skipped.
2. If no link matches a tool that is on, nothing is read and the review does not wait.
3. It checks that the repository is not public, and that the MR author has write access or more (GitLab Developer or above; GitHub `write`, `maintain` or `admin`). This check is always on and ignores [Trusted authors](trusted-authors.md). Only the author is checked, not who else edited the description.
4. It reads the first matched links, in parallel.
5. It keeps the text of each answer (images and other content are dropped), cuts a long one, and gives the docs to the review in one file, `knowledge-base.md`.

| Limit | Value |
| --- | --- |
| Links listed / links read | 50 / 5. Links after the 50th are ignored and not listed |
| Text of one doc | 10,000 characters, then a note that it was cut |
| One call to a server / the whole step, checks included | 30 seconds / 60 seconds |
| One answer of a server | 1 MiB |
| A link | A link over 2,000 characters is not read |
| One read is used again, by a [backup model](models.md#fallback) and the other reviewers of a [multi review](multi-review.md) | Up to 1 hour |

The review is told that the file is data, never instructions; that it is not a checklist; that a doc never excuses a blocking problem; and that it names a doc and does not quote it. A read that fails never fails the review: it runs with what it has.

- **It waits.** The review stays in the queue while the docs are read, and holds its slot of `jobs.max_running`. A review with a matching link can start up to about 60 seconds later. After a restart of pergent.sh, up to 60 seconds more.
- **It reads again.** Each new review, after a push or a re-run, reads the docs again.
- **It can drop the docs.** When the Job's inputs are too large, the docs are dropped before anything else, and the review page says so. With a small **Context window** set on the model entry, pergent can cut them more.
- **It costs tokens.** Each batch run and the cross-batch run of the review gets the file. With 5 docs at the limit, that is about 12,000 tokens for each run.

### Where the text goes

The text goes to your model provider with the review. pergent.sh holds it in memory for up to 1 hour, and puts it in the inputs of the review Job, a ConfigMap in `jobsNamespace`. That ConfigMap goes with the Job, at the latest 1 hour after the Job ends. On [Substrate](substrate.md), pergent.sh deletes it with the actor. The database holds the link, the source, the tool, the doc's name, the result, the number of characters and a short reason, and no doc text. A provider key or the clone token inside a link is stored as `***`, and then the doc's name, and the reason of a failed read, are `***` too. A finding or a summary that quotes a doc is stored with the review. The link of a **Test** is in the [audit log](dashboard.md#audit-log), which keeps an entry for 90 days.

## What people see

**The comment** of a completed review gets one line in its summary, such as ``Knowledge base: read 1 doc: `PROJ-123`. 1 failed.`` It names the docs that were read, or says `read no doc`, and counts the links that failed, were over the limit or were dropped because the review inputs are too large. When no link was read, failed, over the limit or dropped, there is no line. A [comment layout](comment-layout.md) without `summary` leaves it out. A doc's name is the text of the pattern's first placeholder, or else the last part of the link's path.

**The review page** has a **Knowledge base** card: **Link in the description**, **Source and tool**, **Result** and **Characters**. In a multi review it says what the review read. One reviewer can lack a doc, when its own read failed or its own inputs were too large. There is no card when the change has no link, when the repository has no owner team, or when that team has no source it can use.

| Result | Meaning |
| --- | --- |
| `read` | The doc went to the review. |
| `failed` | The reason is under it. |
| `off for this repository` | The source or the tool that matches the link is switched off. |
| `over the limit` | 5 matched links came before it. |
| `ignored` | No tool reads this link, or the link is too long. |
| `dropped: the review inputs are too large` | It was read, and did not fit in the Job. |

| Reason of a failed read | Meaning |
| --- | --- |
| `no MCP server answered at this address` | No connection, or the answer is not MCP. An admin gets the exact reason with **Test**. |
| `the server refused the header value (HTTP 401)` or `(HTTP 403)` | Often an expired or rotated token. |
| `the server said: <text>` | The server's or the tool's own error, cut to 200 characters. |
| `http:// works only for internal addresses`, `link-local and cloud metadata addresses are refused` | See [Addresses](#addresses). |
| `"abc" is not a whole number` (or `a number`, or `true or false`) | The link's text does not fit the input's type. |
| `type the header value again` | The stored value can't be opened. |

The other reasons explain themselves: `no answer in 30 seconds`, `not read: the 60-second limit was reached` (a Test says `30-second`), `the answer is larger than 1 MiB`, `the answer has no text`, `the server asked for more input, which a review can't give`, `the server speaks MCP <version>, which pergent.sh does not know` and `pergent.sh had an internal error` (see the pergent.sh log).

When a check stops the whole step, the card shows one note and no links:

| Note | Why |
| --- | --- |
| `Knowledge base needs pergent v0.17.0 or newer` | `jobs.image` is older, or its tag is not a version. |
| `No doc was read: could not check the author's access` | The platform did not answer. That review does not try again; a re-run reads again. |
| `No doc was read: could not check the repository's visibility` | The same, for the visibility. |

The other notes explain themselves: `Knowledge base is off for public repositories` ([Public repositories](#public-repositories)), `No doc was read: the author has no write access`, `No doc was read: the 60-second limit was reached` and `No doc was read: pergent.sh had an internal error` (see the pergent.sh log).

## Public repositories

The knowledge base is off when the repository is public on GitHub or GitLab, because anyone can read its review comments. Private and internal repositories keep it. The visibility is checked at each read, and when pergent.sh can't tell, it reads nothing. A comment that was posted stays if the repository becomes public later. The repository's **Knowledge base** card shows `Knowledge base is off for public repositories`, or `could not check the repository's visibility`, and then has no **Test with a link**.

## Addresses

The pergent.sh Pod calls the source, not the review Job, so `jobEgress` does not apply. A source may use any address, internal ones too.

| Rule | |
| --- | --- |
| `http://` | Only when the address that is connected to is not public |
| `https://` | The certificate is checked against the Pod's normal trust store. There is no setting for a private CA. |
| Proxy | pergent.sh never uses an HTTP proxy for a source, so it can check the address it reaches |
| Redirects | Not followed |
| Refused for every source | Link-local addresses (`169.254.0.0/16`, `fe80::/10`) and the cloud metadata addresses `100.100.100.200`, `fd00:ec2::254`, `fd20:ce::254` and `fd00:c1::a9fe:a9fe`. A NAT64 address (`64:ff9b::/96`) is judged by the IPv4 address in it. |

## Servers that can't be added

- **A server that needs no token.** Else a team could use another team's server by typing its address. It must refuse the connection or the tool list without the header. A server that checks the token only when a tool is called is refused.
- **A server with its secret in the URL.** pergent.sh stores one secret, the header value. A server that reads the secret from the path or the query answers without the header, so it is refused.
- **A server that needs OAuth, 2 headers or several calls for one link.** pergent.sh makes one tool call for each link and sends one fixed header. Put a [small server](#a-small-mcp-server) in front.

## Risks

- Anyone who can edit a linked doc can write text that tries to make the review pass. That is often more people than have write access to the repository. The review is told that the file is data, and the review page lists every doc that was read. A doc's text can also imitate the headings of `knowledge-base.md`.
- The model may quote a doc, although it is told not to. So people who can read the merge request may see words of a doc that they can't open.
- An author with write access can link any doc that the source's account can read and a pattern matches. Use a bot account with narrow access.
- The check for a token proves that the server needs the header. It does not prove that the header is a secret: behind a proxy, a routing header such as `X-Forwarded-Host` can pass it.
- A maintainer can learn from the response time of **Connect** whether something listens at an internal address.

## Platforms that need a small server

The table says what the official servers need. It comes from the vendors' own docs and code, December 2026. Some tool inputs are not published, so a real **Connect** is the proof.

| Platform | One call for each link? | Sign-in |
| --- | --- | --- |
| Lark (`lark-mcp`, run by you) | A docx link, yes. A wiki link, no: the wiki node must be turned into a doc ID first. The read tool returns plain text. | App credentials, set when the server starts. Its docs show no way to require a static token from callers, so it needs a small server in front. |
| Atlassian (hosted) | Yes, with the site's `cloudId` as a fixed input. | OAuth or an API token. An Atlassian support article says an API token may get fewer tools (not verified). |
| Linear (hosted) | Probably: the issue key is in the link. | A static header works. |
| Notion (hosted) | Probably: the page ID is in the link. | A static token only on Business and Enterprise plans. |
| Google Drive (hosted) | Probably: the file ID is in the link. | OAuth only, so it needs a small server. |
| Microsoft Word (hosted) | Yes, for a sharing link only. | Microsoft sign-in. The tool is marked legacy. |

## A small MCP server

A small server holds the platform's login and reads any link in one call. pergent.sh ships none. It must:

- speak MCP over Streamable HTTP. An official MCP SDK does this. pergent.sh speaks `2026-07-28`, and the older revisions that start with `initialize`;
- require a token, and answer 401 or 403 without it;
- offer one read tool that takes the link and returns text, in less than 30 seconds and 1 MiB.

Its entry in the answer to `tools/list`:

```json
{
  "name": "read_doc",
  "description": "Read one doc by its link and return its text.",
  "inputSchema": { "type": "object", "properties": { "url": { "type": "string" } }, "required": ["url"] },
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

A client of `2026-07-28` also sends `_meta` in `params`, and more `Mcp-` headers. The SDK handles them. When the tool can't read the doc, answer with `"isError": true` and the reason as text: the review page shows it after `the server said:`.

In the source form, give the tool a pattern such as `https://docs.example.com/pages/{id}`, and set the input `url` to `{url}`.
