# Knowledge base Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A review gets the docs linked in its MR description as one data file, read through MCP servers that admins and team maintainers add.

**Architecture:** Two small packages with no database: `internal/mcp` (the client, its address rules, its error texts) and `internal/knowledge` (links, patterns, tool inputs, matching, the reads, the file). The engine reads in the background while the review waits in the queue, so a slow server never holds the loop. The dashboard has one set of handlers for global and team sources, and switches per repository. The Job gets one more input file.

**Tech Stack:** Go (`net/http`, `net/netip`; no new module), Postgres, React + TanStack Query + Tailwind, Vitest.

**Spec:** `docs/superpowers/specs/2026-12-22-knowledge-base-design.md`

**First half:** `docs/superpowers/plans/2026-12-24-knowledge-base-input.md` in the pergent repository (`gopaytech/pergent`). The contract: `PERGENT_KNOWLEDGE_BASE=/in/knowledge-base.md`, `render.Options.SummaryNote`, first release `v0.17.0`. Only Task 11 needs its code.

## Findings (checked on `origin/main` c182d2ac)

| # | Fact | Where |
|---|---|---|
| 1 | The security findings are the pattern for an input that never fails a review: added before `Fit`, dropped first, never given to the judge, and passed by environment, so an older image ignores it. | `internal/engine/security_review.go`, `internal/inputs/inputs.go:340`, `internal/kube/job.go:455`, `internal/kube/actor.go:165`, `:237`, `:299`, `internal/kube/judge.go:87` |
| 2 | One loop dispatches runs one by one, every 2 seconds or on `Wake()`. A 60-second read inside it would hold every other review. | `internal/engine/engine.go` (`pass`), `internal/engine/dispatch.go:92` (`DispatchOnce`) |
| 3 | A postponed run is `queued` and takes no slot of `jobs.max_running`. A younger run can take its place. | `dispatch.go:1604`, `internal/store/runs.go:966` |
| 4 | A multi review goes through `dispatch()` once as a run (`stageReview`), then once per reviewer (`stageMember`), then as the judge (`stageJudge`). | `dispatch.go:870`, `internal/engine/multi_review.go` |
| 5 | `forge.Forge` has `Visibility` and `AccessLevel`. A visibility that can't be read is an error, never "public". | `internal/forge/forge.go:174`, `:186` |
| 6 | `modelcheck.IsPublic` is the public-address check, `publicControl` shows how to check the connected IP, and `redact` is not exported. The package imports only the standard library. | `internal/modelcheck/public.go:67`, `:85`, `modelcheck.go:180` |
| 7 | "An admin, or a maintainer of the owner team", also for repositories of the config file: `repoChainTarget`. One test at a time per account: `startModelTest`. | `internal/dashboard/api_chains.go:599`, `api_model_test_routes.go:152` |
| 8 | The dashboard's server ends an answer after 60 seconds. | `cmd/pergent-sh/main.go:80` |
| 9 | The current MCP revision is `2026-07-28`. It has no `initialize` and no session: each POST carries the version. Older servers still need `initialize`. | modelcontextprotocol.io, `/specification/2026-07-28/` |

## Global Constraints

- Limits: first 5 matched links; 10,000 characters per doc; 30 seconds per MCP call and per Test; 60 seconds for the whole read of a review; 1 MiB per answer; 1,000 tools; error texts of a server cut to 200 characters; one Test at a time per account. A link over 2,000 characters is not read. A review page lists at most 50 links.
- The review model never sees a tool, a token, a URL of a source or a server's own text about itself. A read problem never fails a review.
- Never store, log or audit doc text or a header value. The text lives in memory and in the Job's inputs only.
- Address rules, checked on the IP the client connects to, never through an HTTP proxy, no redirects, HTTP/1.1 only: link-local (`169.254.0.0/16`, `fe80::/10`) and the metadata addresses `100.100.100.200`, `fd00:ec2::254`, `fd20:ce::254` and `fd00:c1::a9fe:a9fe` are refused for every source. A NAT64 address (`64:ff9b::/96`) is judged by the IPv4 address in it. `http://` works only when the IP is not public (`modelcheck.IsPublic`). `https://` uses the pod's normal trust store.
- Page texts, exact:
  - under each heading: `The review reads the docs linked in the MR description from these sources. Nothing is searched or stored.`
  - `This repository has no owner team, so it uses no source.` · `Knowledge base is off for public repositories`
  - team picker: `Every team you pick can read every doc this source's account can read. Use one source per team to keep teams apart.`
  - tick: `I checked that this tool only reads`
- Refusal texts, exact: `this server answers without a token; make it require one` · `could not check that this server needs the header; try again` · `type the header value again to use a new URL` · `type the header value again` · `a test is already running`
- Notes on a review, exact: `Knowledge base is off for public repositories` · `Knowledge base needs pergent v0.17.0 or newer` · `No doc was read: the author has no write access` · `No doc was read: could not check the author's access` · `No doc was read: could not check the repository's visibility` · `No doc was read: the 60-second limit was reached` · `No doc was read: pergent.sh had an internal error`
- Results of a link, as stored: `read`, `failed`, `off`, `over_limit`, `ignored`, `dropped`. As shown: `read`, `failed`, `off for this repository`, `over the limit`, `ignored`, `dropped: the review inputs are too large`.
- Audit actions: `knowledge_source_added`, `knowledge_source_changed`, `knowledge_source_removed`, `knowledge_repo_changed`, `knowledge_tested`.
- The migration only adds. No config key, no chart change, no version bump, no change of the default Job image. Upgrade notes go under `## Unreleased`.
- Local tests: `go test ./<pkg> -count=1 -run '^(TestA|TestB)$'` and `npx vitest run <files>` with exact names only. Tests that need the database (`internal/store`, `internal/engine`, `internal/dashboard`, `internal/instances`) run on CI; locally `go vet ./<pkg>` compiles them. No containers, no `npm install`. Tests are parallel, use `storetest` copies and never sleep.
- No `style` attribute in the web (CSP) and no new dependency. Public repository: made-up hosts only (`docs.example.com`), no internal names, emails or local paths. Run the private-name scan before each commit.
- Commit with the owner's personal identity as the agent memory says; last line `Co-Authored-By: Claude <model that wrote it> <noreply@anthropic.com>`. Easy English in texts, comments and docs.

## Review Focus

1. **A server that fails during the no-token check.** A 503, a 429 or a cut connection must not count as "it needs the token", or an open server gets saved. Pinned in Task 7 (`TestKnowledgeSaveProbeFlake`).
2. **A busy install.** A review that waits for its docs must keep its slot and not lose its turn to a younger review. Pinned in Task 6 (`TestKnowledgeWaitHoldsTheSlot`).
3. **A stuck or crashing read.** The review goes on after 60 seconds, and a panic in a read never stops pergent.sh. Pinned in Task 3 (`TestReadPanics`) and Task 6 (`TestKnowledgeStuckRead`, `TestKnowledgeReadPanics`).
4. **A tool that wants a number.** An issue number from the link must reach the tool as a JSON number, or the server refuses every read. Pinned in Task 3 (`TestInputValue`).
5. **Links as people write them:** in bold, in a table, in brackets, with a trailing slash, before a full-width mark. Pinned in Task 1 (`TestLinks`, `TestPatternMatch`).

---

### Task 1: Links and link patterns

**Files:**
- Create: `internal/knowledge/links.go`, `internal/knowledge/pattern.go`, `internal/knowledge/links_test.go`, `internal/knowledge/pattern_test.go`

**Interfaces:**
- Produces:
  - `func Links(title, description string) []string`: every link as written, in order, once.
  - `type Pattern struct` (no exported field); `func ParsePattern(s string) (Pattern, error)`; `func (p Pattern) Match(link string) (values map[string]string, ok bool)`; `func (p Pattern) Names() []string`; `func (p Pattern) Overlaps(q Pattern) bool`; `func (p Pattern) String() string`.

- [ ] **Step 1: Write the failing tests**

```go
func TestLinks(t *testing.T) {
	const a = "https://a.example/x"
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"sentence":           {"See " + a + ". Also " + a + "2, " + a + "3; " + a + "4:", []string{a, a + "2", a + "3", a + "4"}},
		"markdown":           {"[t](" + a + ") <" + a + "2> **" + a + "3** |" + a + "4|", []string{a, a + "2", a + "3", a + "4"}},
		"own brackets":       {"(" + a + "_(y))", []string{a + "_(y)"}},
		"text after markdown": {"[t](" + a + ")的 [t](" + a + "2)/[t](" + a + "3)'s", []string{a, a + "2", a + "3"}},
		"quotes and joiners":  {"“" + a + "” " + a + "2… " + a + "3\u200b", []string{a, a + "2", a + "3"}},
		"code":               {"`" + a + "`", []string{a}},
		"full-width marks":   {"见" + a + "。（" + a + "2）", []string{a, a + "2"}},
		"query and fragment": {a + "?q=1&r=2#top", []string{a + "?q=1&r=2#top"}},
		"twice":              {a + " " + a, []string{a}},
		"hidden":             {"<!-- " + a + " -->" + a + "2 <!-- " + a + "3", []string{a + "2"}},
		"inside a word":      {"xhttps://a.example/x", nil},
		"capitals":           {"HTTPS://a.example/x", []string{"HTTPS://a.example/x"}},
		"control character":  {a + "\x00y", []string{a}},
	} {
		if got := Links("", c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := Links(a+"1", a+"2 "+a+"1"); !slices.Equal(got, []string{a + "1", a + "2"}) {
		t.Errorf("title first: %q", got)
	}
}
```

`TestPatternMatch`, one row each (`K` is `https://a.example/browse/{key}`):

| Pattern | Link | Result |
|---|---|---|
| K | `https://A.example/browse/PROJ-1?x=1#c`, `https://a.example/browse/PROJ-1/` | `key=PROJ-1` |
| K | `https://a.example/browse/`, `…/browse/PROJ-1/more`, `…/Browse/PROJ-1`, `http://a.example/browse/PROJ-1`, `https://a.example:8443/browse/PROJ-1`, `https://u:p@a.example/browse/PROJ-1` | no match |
| `https://a.example/pages/{id}/**` | `…/pages/12`, `…/pages/12/Payment+PRD`, `…/pages/12/a/b` | `id=12` |
| `https://a.example/docs/*-rfc/{id}` | `…/docs/pay-rfc/7` | `id=7` |
| `https://a.example/d/{id}?tab=1` | `…/d/a%2Fb` | `id=a/b` |
| `https://a.example/d/{id}` | `…/d/..`, `…/d/%2E%2E`, `…/d/a%2F..%2Fb`, `…/d/.` | no match |
| `https://a.example/d/{id}` | `…/d/%252E%252E%2Fx`, `…/d/.%09.`, `…/d/a%3Fx`, `…/d/a%23x`, `…/d/a%5Cb`, `…/d/a%00` | no match |
| `https://a.example/d/**`, `https://a.example/d/{id}/**` | `…/d/../x`, `…/d/12/%2e%2e/99` | no match |

`TestParsePatternErrors`, exact texts: `a.example/{key}` gives `a link pattern starts with https:// or http://`; `https:///x` gives `a link pattern needs a host`; `https://u@a.example/x` gives `a link pattern can't hold a user name`; `https://*.example/x` and `https://{h}/x` give `the host of a link pattern can't hold * or {...}`; `https://a.example/x-{key}` gives `a placeholder must be a whole part of the path`; `https://a.example/{my key}` gives `a placeholder name has only letters, digits and _`; `https://a.example/{key}/{key}` gives `the placeholder {key} is used twice`; `https://a.example/{url}` gives `{url} is the whole link; give the placeholder another name`; `https://a.example/**/x` gives `** can only be the last part of a link pattern`.

`TestPatternOverlaps`, both ways round: `/browse/{key}` with `/browse/PROJ-1`, `/d/**` with `/d`, `/d/**` with `/d/{id}/edit`, `/a*c` with `/ab*` overlap. `/browse/{key}` with `/issues/{key}`, `/a*c` with `/b*`, and equal paths on another host, port or scheme do not.

- [ ] **Step 2:** `go test ./internal/knowledge -count=1 -run '^(TestLinks|TestPatternMatch|TestParsePatternErrors|TestPatternOverlaps)$'` fails: the package does not exist.
- [ ] **Step 3: Implement.** A link starts at `http://` or `https://` (any case) that no letter or digit precedes. It ends at white space, a control character, `<`, `>`, `"`, a backtick, `[`, `]`, `|`, a zero-width space (U+200B), one of `，。、；：！？（）「」『』【】《》“”‘’…`, or the first `)` that no `(` in the link opens. Then trailing `.`, `,`, `;`, `:`, `!`, `?`, `*` and `'` are cut, as often as they come. A link with a `.` or `..` part anywhere in its path matches nothing, and neither does one whose placeholder value holds `%`, `?`, `#`, `\` or a control character after it is unescaped: a server could build another path from it. The host is compared without case, the port and the scheme as written. The path is split on `/` before each part is unescaped; one trailing slash is ignored. The query and fragment of a pattern are ignored. `Overlaps` compares part by part: inside a part, a table over both parts' characters, with `*` as any text and `{name}` as one or more characters.
- [ ] **Step 4:** The command of Step 2 prints `ok`.
- [ ] **Step 5:** Commit `feat(knowledge): find links and match them with patterns`.

### Task 2: The MCP client

**Files:**
- Create: `internal/mcp/client.go` (sessions, both revisions), `internal/mcp/tools.go`, `internal/mcp/transport.go` (address rules), `internal/mcp/errors.go`, `internal/mcp/mcptest/server.go` (a fake server for every later task), and their tests
- Modify: `internal/modelcheck/modelcheck.go` (`redact` becomes `Redact`)

**Interfaces:**
- Produces:
  - `type Endpoint struct{ URL, HeaderName, HeaderValue string }`; an empty `HeaderValue` sends no header.
  - `func NewClient(version string) *Client`; `func (c *Client) Open(ctx context.Context, e Endpoint) (*Session, error)`
  - `func (s *Session) Server() ServerInfo` with `ServerInfo{Name, Version, Instructions string}`
  - `func (s *Session) Tools(ctx context.Context) ([]Tool, error)`
  - `func (s *Session) Call(ctx context.Context, tool string, args map[string]json.RawMessage, headers map[string]string) (string, error)`; `headers` holds `x-mcp-header` names and values
  - `func (s *Session) Close()`: ends an older session, best effort, 2 seconds
  - `type Tool struct{ Name, Description string; ReadOnly, Destructive bool; Inputs []Input; Problem string }`; the hints are true only when the server says so; `Problem` is why it can't be offered
  - `type Input struct{ Name, Type, Description string; Required bool; Header string }`
  - `func Reason(err error, v View) string` with `ViewSaved` (the zero value), `ViewAdmin`, `ViewNew`
  - `func NeedsHeader(err error) (needs, sure bool)`: what an error of a request without the header says
  - `mcptest.Server{Token, HeaderName string; Current, Older, SSE bool; Tools []Tool; Answer func(http.ResponseWriter, *http.Request) bool}`, an `http.Handler`; `Start(t testing.TB) (url string)`; `Requests() []Request{Method, Tool string; Header http.Header; Params json.RawMessage}`. An empty `Token` needs none. `Answer` can take over any request. `mcptest.Tool{Name, Description, Schema string; ReadOnly, Destructive *bool; Text func(args map[string]any) (text string, isError bool)}`.

**The protocol, as this client speaks it:**
1. `Open` sends `server/discover` in the `2026-07-28` form. Each request of that form has the headers `Content-Type: application/json`, `Accept: application/json, text/event-stream`, `MCP-Protocol-Version: 2026-07-28`, `Mcp-Method: <method>`, for a call `Mcp-Name: <tool>` and one `Mcp-Param-<name>` per mirrored input (a value that is not visible ASCII goes as `=?base64?<base64>?=`). Its `params._meta` has `io.modelcontextprotocol/protocolVersion`, `/clientInfo` (`pergent.sh` and its version) and `/clientCapabilities` (`{}`).
2. A result whose `supportedVersions` has `2026-07-28` is a current server. No session, nothing to close.
3. A network error, a timeout, a refused address or an answer over 1 MiB ends `Open`. Anything else, a 401 too, falls back to `initialize` with `2025-11-25`, and the error of `initialize` is the one that counts. The versions `2025-11-25`, `2025-06-18`, `2025-03-26` and `2024-11-05` are accepted. Then `notifications/initialized`. Later requests carry the server's `Mcp-Session-Id` and the agreed version.
4. An answer is JSON or an event stream. In a stream, everything but the answer to this request's id is skipped, empty events too.
5. A `resultType` other than `complete` (or none) is an error: a review can't answer a server's question.
6. Each request has 30 seconds of its own, inside the caller's context.
7. `Call` joins the text parts (`text` content and the `text` of embedded resources) with a blank line and drops the rest.

**Error texts** (`Error()` is the admin text; `ViewSaved` is also what a review stores):

| Kind | Admin | Saved source | New address, for a maintainer |
|---|---|---|---|
| no connection | `cannot reach the server: <network error>` | `no MCP server answered at this address` | the same |
| no MCP answer | `not an MCP server`, with ` (HTTP 503)` when the status is not 2xx | `no MCP server answered at this address` | the same |
| 401, 403 | `the server refused the header value (HTTP 401)` | the same | `no MCP server answered at this address` |
| timeout | `no answer in 30 seconds` | the same | `no MCP server answered at this address` |
| too large | `the answer is larger than 1 MiB` | the same | `no MCP server answered at this address` |
| address | `link-local and cloud metadata addresses are refused`, `http:// works only for internal addresses` | the same | the same |
| the server's error, or `isError` | `the server said: <200 characters>` | the same | the same |
| unknown version | `the server speaks MCP <version>, which pergent.sh does not know` | the same | the same |
| asks for input | `the server asked for more input, which a review can't give` | the same | the same |
| no text | `the answer has no text` | the same | the same |

- [ ] **Step 1: Write the failing tests**

| Test | Asserts |
|---|---|
| `TestOpenCurrent` | exactly one POST before the call, with every header and `_meta` value of point 1; name, version and instructions; `Call` sends `Mcp-Name`; no `initialize`, no session header |
| `TestOpenOlder` | a server that answers `server/discover` with 400 and `-32600`, 404 and `-32601`, 200 and `-32601`, 400 and plain text, or 405: each time `initialize`, `notifications/initialized`, then the call with the session id and the agreed version; `Close` sends DELETE |
| `TestOpenVersion` | `initialize` answered with `2025-06-18` works; `2031-01-01` gives the unknown version text |
| `TestEventStream` | an empty event, a notification, a request of the server, then the answer: the answer's text |
| `TestCallText` | text, image and embedded text resource give the two texts; only an image gives `the answer has no text`; `isError` gives `the server said: …`; `input_required` gives its text |
| `TestAddressRules` | the check on `169.254.169.254:80`, `[fe80::1]:443`, `[::ffff:169.254.1.1]:443`, `100.100.100.200:80`, `[fd00:ec2::254]:80`, `[fd20:ce::254]:80`, `[fd00:c1::a9fe:a9fe]:80`, `[64:ff9b::a9fe:a9fe]:80` refuses for both schemes; `93.184.216.34:80` and `[64:ff9b::5db8:d822]:80` only for `http`; `10.0.0.5:8080` and `127.0.0.1:1234` pass |
| `TestNoRedirect` | a 302 is `not an MCP server (HTTP 302)`; the target gets no request |
| `TestNoProxy` | the `Proxy` of both transports is nil (Go reads the proxy environment once per process, so a test that sets it proves nothing) |
| `TestLimits` | an answer of 1 MiB + 1 byte gives the too large text; a context deadline gives `no answer in 30 seconds`; a server error of 300 characters is cut to 200 |
| `TestHeaderValueNeverShown` | a server that repeats `Bearer s3cret` and `s3cret` in its name, a tool description, a text and an error: no answer or error holds `s3cret` |
| `TestTools` | three pages; it stops at 1,000 tools and when a cursor comes back twice; types from `type`, a list with `null`, and `anyOf`; required inputs; hints; `x-mcp-header` read; a nested or badly named one sets `Problem` to `pergent.sh can't send this tool's inputs (x-mcp-header)`; `destructiveHint: true` sets it to `this tool can change or delete data` |
| `TestReason` | every cell of the table above |
| `TestNeedsHeader` | 401, 403, 302, 307, 400, 404, 405 with any body, a JSON-RPC error: `true, true`; 408, 429, 500 and 503 (also with a JSON-RPC body), and every other kind: `false, false` |

- [ ] **Step 2:** `go test ./internal/mcp -count=1 -run '^(TestOpenCurrent|TestOpenOlder|TestOpenVersion|TestEventStream|TestCallText|TestAddressRules|TestNoRedirect|TestNoProxy|TestLimits|TestHeaderValueNeverShown|TestTools|TestReason|TestNeedsHeader)$'` fails: the package does not exist.
- [ ] **Step 3: Implement.** One transport per scheme, each a copy of `http.DefaultTransport` with no proxy and a dialer whose `Control` checks the connected IP. Redact the whole header value and its part after the first space with `modelcheck.Redact`, on every text that leaves the package, and before any cut: a cut can leave half a value that no redaction finds.
- [ ] **Step 4:** The command of Step 2 prints `ok`; `go vet ./internal/mcp ./internal/modelcheck` is clean.
- [ ] **Step 5:** Commit `feat(mcp): a small client that reads through an MCP server`.

### Task 3: Tool inputs, matching and the reads

**Files:**
- Create: `internal/knowledge/tool.go`, `internal/knowledge/plan.go`, `internal/knowledge/read.go`, and their tests

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces:

```go
// Input is what one input of a tool gets.
type Input struct {
	Text   string `json:"text"`             // as typed: {url}, {name} or a fixed value
	Type   string `json:"type"`             // the input's JSON Schema type when it was saved
	Header string `json:"header,omitempty"` // its x-mcp-header name
}
func (i Input) Value(link string, values map[string]string) (json.RawMessage, error)

type Tool struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Patterns    []string         `json:"patterns"`
	Inputs      map[string]Input `json:"inputs"`
	Checked     bool             `json:"checked,omitempty"`
}
// Offer checks t against the server's tool and returns it as it is stored,
// with the description, the types and the header names the server gave.
func Offer(t Tool, server mcp.Tool) (Tool, error)
// Distinct is an error that names two tools whose patterns can match one link.
func Distinct(tools []Tool) error

type Source struct {
	ID, Name                     string
	URL, HeaderName, HeaderValue string
	HeaderBroken                 bool // the stored value can't be opened
	Tools                        []Tool
}
type Switch struct{ Source, Tool string } // Tool "" is the whole source
type Off map[Switch]bool

// Result is one of the six stored results of Global Constraints: ResultRead,
// ResultFailed, ResultOff, ResultOverLimit, ResultIgnored, ResultDropped.
type Result string
type Row struct {
	Link, SourceID, Source, Tool, Name string
	Result                             Result
	Chars                              int
	Reason                             string
	ReadAt                             time.Time
}
// NewPlan matches links with sources, which are in the order they win.
func NewPlan(links []string, sources []Source, off Off) *Plan
func (p *Plan) Rows() []Row // only after Read returned, or when Reads() is 0
func (p *Plan) Reads() int // how many links Read will read

// View is whose error texts the rows get; a review uses the zero value.
// Limit is for all links together; zero is 60 seconds. The timeout reason names it.
type Reader struct { MCP *mcp.Client; Now func() time.Time; View mcp.View; Limit time.Duration }
// Read reads the plan's links in parallel and sets their rows' results.
func (r *Reader) Read(ctx context.Context, p *Plan) []Doc
type Doc struct { Row Row; Text string }
// File is knowledge-base.md, nil without a doc.
func File(docs []Doc) []byte
```

- [ ] **Step 1: Write the failing tests**

`TestInputValue`, for the link `https://a.example/browse/PROJ-1` with `key=PROJ-1` and `id=42`:

| Text | Type | JSON or error |
|---|---|---|
| `{url}` | string | `"https://a.example/browse/PROJ-1"` |
| `{key}` | string | `"PROJ-1"` |
| `{id}` | integer | `42` |
| `{key}` | integer | `"PROJ-1" is not a whole number` |
| `true` / `yes` | boolean | `true` / `"yes" is not true or false` |
| `1.5` | number | `1.5` |
| `["a"]`, `{"a":1}` | array, object | as written |
| `a, b` | array | `this input needs JSON text, such as ["a", "b"]` |
| `{"a":1}` | string | `"{\"a\":1}"` |
| `{url}`, `{key}` | array, object | the "needs JSON text" error: a link never gives the shape of an argument, and `Offer` refuses it on Save |

| Test | Asserts |
|---|---|
| `TestOffer` | types and header names come from the server; errors, exact: `add a link pattern`, `the input "cloudId" needs a value`, `the link pattern <pattern> has no {key}`, `the server has no input "x"`, `this tool can change or delete data`, `tick "I checked that this tool only reads"` (no read-only hint, no tick); an empty optional input is left out |
| `TestDistinct` | two tools: `"getIssue" and "getPage" can read the same link`; two patterns of one tool may overlap, and the first wins |
| `TestNewPlan` | the first source wins; a tool that is on wins over an earlier one that is off; a link that only switched-off tools match is `off`; one that nothing matches is `ignored`; the 6th match is `over_limit`; the 51st link is not listed; a link of 2,001 characters is `ignored` with `the link is longer than 2,000 characters`; an input that can't be converted is `failed` and is not read |
| `TestDocName` | the first placeholder's value; without one the last path part; `%00` and other control characters are dropped; over 80 characters it is cut and ends with `…` |
| `TestRead` | two docs of one source open one session; one source's 401 fails only its own rows; a text of 10,001 characters is cut to 10,000 and ends with `[The rest of this document was cut.]`; `HeaderBroken` fails with `type the header value again` and sends nothing; `ReadAt` is `Now()` |
| `TestReadDeadline` | a server that never answers and a context of 50 ms: `Read` returns, and the rows are `failed` with `not read: the 60-second limit was reached` |
| `TestReadPanics` | a `Now` that panics: `Read` returns, and that row is `failed` with `pergent.sh had an internal error` |

```go
func TestFile(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	got := string(File([]Doc{{Row: Row{Name: "PROJ-1", Source: "Jira", Tool: "getIssue",
		Link: "https://a.example/browse/PROJ-1", ReadAt: at}, Text: "Retry 3 times."}}))
	want := `# Documents linked from this change's description

## PROJ-1

Source: Jira
Tool: getIssue
Link: https://a.example/browse/PROJ-1
Read: 2026-12-24 09:30 UTC

Retry 3 times.
`
	if got != want || File(nil) != nil {
		t.Errorf("File =\n%s", got)
	}
}
```

- [ ] **Step 2:** `go test ./internal/knowledge -count=1 -run '^(TestInputValue|TestOffer|TestDistinct|TestNewPlan|TestDocName|TestRead|TestReadDeadline|TestReadPanics|TestFile)$'` fails to build: `undefined: Input`.
- [ ] **Step 3: Implement.** A text that is exactly `{name}` is a placeholder; anything else is a fixed value. Characters are runes. Every text of a row and a doc is valid UTF-8 without NUL, or the database refuses the row. Reasons come from `mcp.Reason(err, r.View)`. Each parallel read recovers its own panic: a `recover` in the caller does not catch it.
- [ ] **Step 4:** The command of Step 2 prints `ok`.
- [ ] **Step 5:** Commit `feat(knowledge): read the linked docs through their sources`.

### Task 4: Tables and store

**Files:**
- Create: `internal/store/migrations/0067_knowledge_base.sql` (or the next free number), `internal/store/knowledge.go`, `internal/store/knowledge_test.go`
- Modify: `internal/store/dashboard.go:744` (`RemoveDashboardRepo`), `internal/store/instances.go:260` (`DeleteInstanceData`), `internal/instances/instances.go:418` (`HeldSecrets`) and its test

**Interfaces:**
- Consumes: `knowledge.Tool`, `Row`, `Off`, `Source` (Task 3).
- Produces: `store.KnowledgeSource{ID string; TeamID int64 /* 0: global */; Name, Description, URL, HeaderName string; HeaderSealed []byte; ServerName, ServerVersion string; Tools []knowledge.Tool; Teams []int64; CreatedAt, UpdatedAt time.Time}`, `func (k KnowledgeSource) Open(open func([]byte) ([]byte, error)) knowledge.Source` (a value that can't be opened sets `HeaderBroken`), and on `*Store`:

| Function | What it does |
|---|---|
| `KnowledgeSources(ctx, teamID int64) ([]KnowledgeSource, error)` | the team's own, or with 0 every global one; oldest first |
| `KnowledgeSourcesFor(ctx, teamID int64) ([]KnowledgeSource, error)` | what the team's repositories use: its own, then the global ones assigned to it; oldest first in each |
| `KnowledgeSource(ctx, id string) (KnowledgeSource, bool, error)` | one source |
| `CreateKnowledgeSource(ctx, k KnowledgeSource) (id string, err error)`, `UpdateKnowledgeSource(ctx, k KnowledgeSource) (bool, error)` | with its teams; `ErrNameTaken`; an update with no `HeaderSealed` leaves the stored value |
| `DeleteKnowledgeSource(ctx, id string) (bool, error)` | removes it and its switches |
| `KnowledgeOff(ctx, instance, project string) (knowledge.Off, error)`, `SetKnowledgeOff(ctx, instance, project string, sources []string, off knowledge.Off) error` | the set replaces the switches of `sources` only |
| `SetRunKnowledge(ctx, runID string, rows []knowledge.Row, note string) error`, `RunKnowledge(ctx, runID string) ([]knowledge.Row, string, error)` | the set replaces the run's rows and note |
| `DropRunKnowledge(ctx, runID string) error` | the `read` rows become `dropped` |
| `KnowledgeHealth(ctx, ids []string, since time.Time) (map[string]KnowledgeHealth, error)` | `KnowledgeHealth{Read, Failed int; LastError string}`; `dropped` counts as read |
| `ReleaseKnowledgeWait(ctx, runIDs []string, now time.Time) error` | sets `not_before` to `now` for these queued runs and their queued reviewers, when it is later |
| `KnowledgeHeaders(ctx) ([][]byte, error)` | every sealed header value |

```sql
-- First: after the foreign key to runs it would upgrade a lock during a rollout.
ALTER TABLE runs ADD COLUMN knowledge_note text NOT NULL DEFAULT '';

CREATE TABLE knowledge_sources (
    id             text        PRIMARY KEY DEFAULT gen_random_uuid()::text,
    team_id        bigint      REFERENCES teams (id) ON DELETE CASCADE, -- NULL: a global source
    name           text        NOT NULL,
    description    text        NOT NULL DEFAULT '',
    url            text        NOT NULL,
    header_name    text        NOT NULL,
    header_sealed  bytea       NOT NULL,
    server_name    text        NOT NULL DEFAULT '',
    server_version text        NOT NULL DEFAULT '',
    tools          jsonb       NOT NULL,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL
);
CREATE UNIQUE INDEX knowledge_sources_name_idx ON knowledge_sources (COALESCE(team_id, 0), lower(name));

CREATE TABLE knowledge_source_teams (
    source_id text   NOT NULL REFERENCES knowledge_sources (id) ON DELETE CASCADE,
    team_id   bigint NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
    PRIMARY KEY (source_id, team_id)
);

CREATE TABLE knowledge_repo_off (
    instance  text NOT NULL,
    project   text NOT NULL,
    source_id text NOT NULL REFERENCES knowledge_sources (id) ON DELETE CASCADE,
    tool      text NOT NULL DEFAULT '' -- '': the whole source
);
CREATE UNIQUE INDEX knowledge_repo_off_key ON knowledge_repo_off (instance, lower(project), source_id, tool);

CREATE TABLE run_knowledge (
    run_id    uuid    NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    position  integer NOT NULL,
    link      text    NOT NULL,
    source_id text    REFERENCES knowledge_sources (id) ON DELETE SET NULL,
    source    text    NOT NULL DEFAULT '', -- the source's name, kept after it is removed
    tool      text    NOT NULL DEFAULT '',
    name      text    NOT NULL DEFAULT '',
    result    text    NOT NULL CHECK (result IN ('read', 'failed', 'off', 'over_limit', 'ignored', 'dropped')),
    chars     integer NOT NULL DEFAULT 0,
    reason    text    NOT NULL DEFAULT '',
    read_at   timestamptz,
    PRIMARY KEY (run_id, position)
);
CREATE INDEX run_knowledge_source_idx ON run_knowledge (source_id, read_at);
```

- [ ] **Step 1: Write the failing tests** (CI runs them)

| Test | Asserts |
|---|---|
| `TestKnowledgeSourceCRUD` | create, read, list, change, delete; a name differing only in case is `ErrNameTaken` in one team and fine in another; an update without `HeaderSealed` leaves the old value |
| `TestKnowledgeSourcesFor` | own first, then assigned global ones, oldest first; not another team's, not an unassigned global one |
| `TestKnowledgeOff` | set and read, project in another case; a set for source A leaves the switches of source B |
| `TestKnowledgeRemovals` | removing a source removes its switches and leaves the rows' `source` text; removing a team removes its sources; `RemoveDashboardRepo` removes the repository's switches, and `DeleteInstanceData` those of every repository of the instance |
| `TestSetRunKnowledge` | a second set replaces the first; a row whose source was just removed is stored with no source id; an unknown run is an error |
| `TestDropRunKnowledge` | only `read` rows change |
| `TestKnowledgeHealth` | counts since a time, the newest failed reason, nothing for a source with no rows |
| `TestReleaseKnowledgeWait` | a queued run and a queued reviewer of a waiting run become due; a running run, an earlier `not_before` and other runs do not change |
| `TestHeldSecretsKnowledge` (`internal/instances`) | the value and its part after the first space are in the list; a value that can't be opened is an error |

- [ ] **Step 2:** `go vet ./internal/store ./internal/instances` fails: `undefined: KnowledgeSource`.
- [ ] **Step 3: Implement.** The comment on top of the migration says that it only adds and that the previous release reads none of it.
- [ ] **Step 4:** `go vet ./internal/store ./internal/instances` is clean. The tests run on CI.
- [ ] **Step 5:** Commit `feat(store): knowledge base sources, switches and read records`.

### Task 5: The file in the Job

**Files:**
- Create: `internal/config/knowledge_base.go` and its test
- Modify: `internal/inputs/inputs.go`, `internal/kube/job.go`, `internal/kube/actor.go`, `internal/kube/judge.go`, and their tests

**Interfaces:**
- Produces: `inputs.Inputs.KnowledgeBase []byte`; `config.KnowledgeBaseMinVersion = "v0.17.0"`; `func KnowledgeBaseImage(image string) (ok bool, reason string)`.

- [ ] **Step 1: Write the failing tests**, twins of the security findings tests:
  - `TestFitDropsKnowledgeBaseFirst`: over the limit the knowledge base goes first and alone when that is enough; then the security findings; under the limit nothing goes.
  - `TestBuildJobKnowledgeBase`: `PERGENT_KNOWLEDGE_BASE` is `/in/knowledge-base.md`, the ConfigMap and the volume have `knowledge-base.md`, no argument names it; without the input none of them is there; the judge's Job and ConfigMap never have it, and the caller's inputs are not changed.
  - `TestKnowledgeBaseImage`: `v0.17.0` and `v0.18.1` pass; `v0.16.0`, `latest` and no tag do not.
- [ ] **Step 2:** `go vet ./internal/inputs ./internal/kube ./internal/config` fails: `in.KnowledgeBase undefined`.
- [ ] **Step 3: Implement** at each place of finding 1. `Size` counts it. `KnowledgeBaseImage` uses `imageGate`. The Substrate runner takes its files and environment from the same functions, so it needs no code of its own.
- [ ] **Step 4:** `go test ./internal/inputs ./internal/kube ./internal/config -count=1 -run '^(TestFitDropsKnowledgeBaseFirst|TestFitDropsSecurityFindingsFirst|TestBuildJobKnowledgeBase|TestBuildJobSecurityFindings|TestKnowledgeBaseImage)$'` prints `ok`. No golden file changed.
- [ ] **Step 5:** Commit `feat(kube): pass the linked docs to a review Job`.

### Task 6: A review reads its docs

**Files:**
- Create: `internal/engine/knowledge.go`, `internal/engine/knowledge_test.go`
- Modify: `internal/engine/engine.go` (`Engine.Knowledge`, the new first step of `pass`), `internal/engine/dispatch.go` (`DispatchOnce`, `dispatch`), `internal/engine/term.go` (`forgetLastTerm`, `EndTerm`), `cmd/pergent-sh/main.go`

**Interfaces:**
- Consumes: Tasks 1 to 5.
- Produces: `func (d *dispatcher) knowledge(ctx context.Context, plat Platform, repo settings.Effective, mr forge.Change) (file []byte, waiting bool, err error)`; `func (e *Engine) releaseKnowledge(ctx context.Context) error`; `Engine.knowledgeLimit time.Duration`, where zero means 60 seconds (a field and not a package variable, because the tests run in parallel). `Engine.Knowledge` is an interface with the method `Read(ctx context.Context, p *knowledge.Plan) []knowledge.Doc`, so a test can pass one that blocks or panics. Nil turns the step off.

**The rules:**
1. `knowledge` runs in `dispatch` right after the clone-token check, for `stageReview` and `stageMember`. Never for the judge, an API review or a scan.
2. It looks for links, then the owner team, then the team's sources. At the first of these with nothing, it stops and records nothing. A store error logs a warning, and the review goes on without docs.
3. No link to read: a run records its `off` and `ignored` rows and goes on at once.
4. An image that `KnowledgeBaseImage` refuses: a run records only the note, and goes on at once.
5. Otherwise the run or reviewer is postponed first, to now + `knowledgeLimit` + 5 seconds. Then one goroutine for the run, with `knowledgeLimit` in all, checks the visibility (`private` or `internal`), then the author's access (`AuthorID` not 0, `AccessWrite` or more), then reads. A check that fails gives its note and no rows. The goroutine writes nothing to the database. At the end, after a panic too, it marks its entry in the engine's map (by run ID) as done and calls `Wake()`.
6. A run or reviewer that waits holds its slot: each entry counts the ones put back for it, and `DispatchOnce` takes these counts off `limit` until the entry is released or its deadline passed.
7. `releaseKnowledge` calls `ReleaseKnowledgeWait` once for each entry that is done, and drops entries that were done 1 hour ago. Until then later attempts, backup models and the reviewers of a multi review use the same entry.
8. The next dispatch takes the file, the rows and the note from the entry. A run writes them with `SetRunKnowledge` before its Job starts; a reviewer writes nothing. If the write fails, the file is left out and a warning is logged.
9. An entry that is not done: before its deadline the run waits on, to the same deadline. After it, the review goes on with the 60-second note.
10. No entry for a run that waited: pergent.sh restarted, and the docs are read again.
11. The file goes in next to `AddDescription`, through `d.redact(d.e.redact(…))`. When `Fit` or the linked repositories' size check drops it, the run's rows become `dropped`. That size check drops it before the security findings.
12. `forgetLastTerm` empties the map. `EndTerm` waits for the goroutines, whose context ends with the term.

- [ ] **Step 1: Write the failing tests** (CI runs them). A helper `docsReview(t, env, iid, head, description)` enqueues, dispatches, waits for the goroutines, runs `releaseKnowledge` and dispatches again. The server is `mcptest`; `internal` visibility and Developer access come from the fake GitLab. The tests set `jobs.image` to a `v0.17.0` image, because the default one is older.

| Test | Asserts |
|---|---|
| `TestKnowledgeReview` | after the first dispatch the run is `queued` with no Job; then the Job has the file with the doc; the rows say `read`; the store and the logs hold neither the text nor the header value |
| `TestKnowledgeNothingToRead` | no link, no owner team, or no source: a Job at the first dispatch, no rows, no request to the server. A link that matches nothing, or only a switched-off tool: a Job at the first dispatch and the row |
| `TestKnowledgeGates` | table: public, visibility error, author with Reporter access, access error, image `v0.16.0`: the exact note, no rows, a Job without the file, no request to the server |
| `TestKnowledgeFailedRead` | a 401: the row's reason, a Job without the file |
| `TestKnowledgeStuckRead` | a server that never answers, `knowledgeLimit` 50 ms: the rows say the 60-second limit, and the Job starts. With the goroutine held and the clock past the deadline: the note, and the Job starts |
| `TestKnowledgeReadPanics` | a reader that panics: the internal error note, and the Job starts |
| `TestKnowledgeWaitHoldsTheSlot` | `max_running` 1, an older run that waits and a younger one without links: the younger gets no Job; after the release the older gets it |
| `TestKnowledgeRestart` | the map emptied while the run waits: the docs are read again |
| `TestKnowledgeMultiReview` | one read for the run; both reviewers' Jobs have the file, the judge's has none |
| `TestKnowledgeRowsNotWritten` | the rows can't be written: a Job without the file and a warning |
| `TestKnowledgeDropped` | inputs over the limit: a Job without the file, the rows `dropped` |
| `TestKnowledgeEndTerm` | `EndTerm` returns after the term's context ends, with a read in progress |

- [ ] **Step 2:** `go vet ./internal/engine` fails: `env.Engine.Knowledge undefined`.
- [ ] **Step 3: Implement** the rules in `knowledge.go`. `main.go` builds one `mcp.Client` for the engine's `knowledge.Reader` and the dashboard.
- [ ] **Step 4:** `go vet ./internal/engine ./cmd/pergent-sh` is clean. The tests run on CI.
- [ ] **Step 5:** Commit `feat(engine): give a review the docs its description links to`.

### Task 7: Routes for sources

**Files:**
- Create: `internal/dashboard/api_knowledge.go`, `internal/dashboard/api_knowledge_test.go`
- Modify: `internal/dashboard/api_operator.go` (admin routes), `api_team_models.go` (`teamAPIRoutes`), `dashboard.go` (`Options.MCP *mcp.Client`), `view.go` (views, the list of audit actions), `openapi.yaml`

**Interfaces:**
- Consumes: Tasks 2, 3, 4.
- Produces: `GET`, `POST /api/admin/knowledge`; `PUT`, `DELETE /api/admin/knowledge/{id}`; `POST /api/admin/knowledge/connect`; `POST /api/admin/knowledge/test`; and the same six under `/api/teams/{id}/knowledge`, with `{source}` for the source.

```ts
// Connect takes {id?, url, headerName, headerValue?}. Save takes the fields of KnowledgeSourceInput. Test takes them and link.
type KnowledgeSourceInput = { id?: string; name: string; description: string; url: string; headerName: string; headerValue?: string;
  tools: { name: string; patterns: string[]; inputs: Record<string, string>; checked: boolean }[]; teams?: number[] };
type KnowledgeSourcesView = { canEdit: boolean; sources: KnowledgeSourceView[]; global: KnowledgeSourceView[] }; // global: on a team, those assigned to it
type KnowledgeSourceView = { id: string; name: string; description: string; url: string; headerName: string; headerBroken: boolean;
  serverName: string; serverVersion: string; tools: KnowledgeToolView[]; teams: TeamRef[];
  health: { read: number; failed: number; lastError: string } };
type KnowledgeToolView = { name: string; description: string; patterns: string[]; inputs: Record<string, string>; checked: boolean };
type KnowledgeConnectView = { name: string; version: string; description: string; tools: { name: string; description: string;
  readOnly: boolean; problem: string; inputs: { name: string; type: string; description: string; required: boolean }[] }[] };
type KnowledgeTestView = { result: string; reason: string; source: string; tool: string; name: string; chars: number; text: string; ms: number };
```

Who does not manage a source gets `url`, `headerName` as `""`, `inputs` as `{}` and `teams` as `[]`.

**One check for Connect, Test and Save, in this order:** the fields; the new URL rule (a URL that differs from the stored one and no `headerValue`: nothing is sent); a stored value that can't be opened; then the server: connect and list the tools with the header, then the same two steps without it. When both work without it, the request is refused. When `NeedsHeader` is not sure, it is refused too. Test needs this as much as Save: without it, Test would read another team's open server.

After it, Test and Save run `Offer` on each tool and `Distinct`. Save then seals, stores and audits. A Save that changes only the name, the description or the teams skips the server.

- [ ] **Step 1: Write the failing tests** (CI runs them), with `mcptest` servers that count requests

| Test | Asserts |
|---|---|
| `TestKnowledgeConnect` | the server's name, version, description, tools, inputs, hints and `problem`; no tool is called |
| `TestKnowledgeSave` | the value is sealed in the row and in no answer; the tools have the server's types; `knowledge_source_added` has the name and the host, not the value |
| `TestKnowledgeOpenServer` | a server that needs no token: Connect, Test and Save give the refusal, no tool is called, nothing is stored. One that answers `initialize` but refuses `tools/list` without the token is saved |
| `TestKnowledgeSaveProbeFlake` | without the header the server answers 503, then 429, then cuts the connection: each time `could not check that this server needs the header; try again`, nothing stored |
| `TestKnowledgeNewURLNeedsHeader` | Connect, Test and Save with another URL and no value: the refusal, and the new server gets 0 requests; with the value they work |
| `TestKnowledgeSaveWithoutServer` | with the server stopped, a new name, description or team list is saved; a new pattern is not |
| `TestKnowledgeSaveRefusals` | each error of `Offer` and `Distinct`; `the server has no tool "x"`; a bad pattern's text; a header name that pergent.sh sets itself (`Accept`, `Connection`, `Content-Length`, `Content-Type`, `Host`, `Transfer-Encoding`, `Upgrade`, `Mcp-*`): `pergent.sh sets the header "Accept" itself`; a name that is not a header name; a value with a line break or another control character; a URL with a user name or password: `the URL can't hold a user name or password`; a taken name is 409; an unknown team |
| `TestKnowledgeTeamRoles` | a maintainer adds, changes, removes and tests on their team; a viewer reads without URL, header name and inputs and gets 403 on a write; another team's maintainer is refused like on the team's models; a global source's id on a team route is 404 |
| `TestKnowledgeReasonByRole` | a closed port and an HTML page: the admin's exact text, the maintainer's single text; a 401 on the saved URL: the same text for both |
| `TestKnowledgeFormTest` | the text, name and characters, with the tools of the form; a link that matches nothing is `ignored`; `knowledge_tested` has the source, tool, link and result, not the text; text that is not one link is 400 `paste one http or https link` |
| `TestKnowledgeOneAtATime` | a second Connect, Test or Save by one person while the first waits: 429 |
| `TestKnowledgeHealthShown` | the counts and the last error of the last 7 days. On a team, a global source's last error that starts with `the server said:` shows as `the server answered with an error`: it can name another team's doc |

- [ ] **Step 2:** `go vet ./internal/dashboard` fails: `undefined: KnowledgeSourceView`.
- [ ] **Step 3: Implement.** One set of handlers takes a scope: global, or a team with the caller's role. Connect and Save get 45 seconds in all, Test 30. All three share `startModelTest`'s lock. A server problem on Connect or Save is a 400 with its text. The view for errors is `ViewAdmin` for an admin, `ViewSaved` for a maintainer on the stored URL, else `ViewNew`. Limits: name 100, description 500, URL and input text 2,000 characters; 50 tools; 20 patterns per tool, 100 per source, 500 characters each (`Distinct` compares every pair); the value `maxSecretBytes`.
- [ ] **Step 4:** `go vet ./internal/dashboard` is clean; `go test ./internal/dashboard -count=1 -run '^TestOpenAPI'` prints `ok`. The other tests run on CI.
- [ ] **Step 5:** Commit `feat(dashboard): add knowledge base sources for all teams or one`.

### Task 8: Repository switches and the review page's data

**Files:**
- Create: `internal/dashboard/api_repo_knowledge.go`, `internal/dashboard/api_repo_knowledge_test.go`
- Modify: `internal/dashboard/api_read.go` (`repository`, `run`), `api_write.go` (`repositoryPut`, `repositoryPost`), `view.go`, `openapi.yaml`

**Interfaces:**
- Produces: `GET`, `PUT /api/repositories/{instance}/{project}/knowledge`, `POST …/knowledge/test` (`{link}`, answers `KnowledgeTestView`); `RunDetailView.knowledge: RunKnowledgeView | null`.

```ts
type RepoKnowledgeView = { team: TeamRef | null; note: string; canEdit: boolean; sources: RepoKnowledgeSourceView[] }; // note: why nothing is read here
type RepoKnowledgeSourceView = { id: string; name: string; description: string; global: boolean; on: boolean;
  tools: { name: string; description: string; patterns: string[]; on: boolean }[] };
type RepoKnowledgeInput = { off: { source: string; tool: string }[] }; // tool "": the whole source
type RunKnowledgeView = { note: string; links: { link: string; source: string; tool: string; name: string; result: string; chars: number; reason: string }[] };
```

- [ ] **Step 1: Write the failing tests** (CI runs them)

| Test | Asserts |
|---|---|
| `TestRepoKnowledge` | the owner team's sources first, then the assigned global ones, on by default; not the sources of another team the repository is in; no owner team: `team` null and no source |
| `TestRepoKnowledgePublic` | public: `note` is `Knowledge base is off for public repositories`, and a Test answers `off` with that reason and calls no server; a visibility that can't be read: the same with `could not check the repository's visibility` |
| `TestRepoKnowledgeSwitch` | a switch is stored and shown, for a repository of the config file too; the switches of a source that does not apply now stay; an unknown source or tool is 400 `reload the page: this source or tool is gone`; `knowledge_repo_changed` names what went off and on |
| `TestRepoKnowledgeRoles` | an admin and a maintainer of the owner team write; a maintainer of another team of the repository and a viewer get 403; who can't see the repository gets 404 |
| `TestRepoKnowledgeTest` | uses the repository's switches: a tool that is off answers `off` and the server gets no call |
| `TestRunKnowledge` | the rows in order and the note; null for a run without either |

- [ ] **Step 2:** `go vet ./internal/dashboard` fails: `undefined: RepoKnowledgeView`.
- [ ] **Step 3: Implement.** Writes and Test follow the rule of `repoChainTarget`. The visibility comes from the instance's `RepoSource` when it also has `Visibility(ctx, repo)`, with 5 seconds.
- [ ] **Step 4:** As in Task 7.
- [ ] **Step 5:** Commit `feat(dashboard): switch knowledge base tools per repository`.

### Task 9: The page for sources

**Files:**
- Create: `web/src/KnowledgeSources.tsx`, `web/src/KnowledgeForm.tsx`, `web/src/KnowledgeTest.tsx`, and a test for each
- Modify: `web/src/api.ts` (the types of Tasks 7 and 8, paths, `TeamTab` with `"knowledge"`), `web/src/pages/AdminSettings.tsx` (a `FoldCard` after Review models), `web/src/pages/Team.tsx` (a tab after Skills), their tests, `web/src/test/fixtures.ts`

**Interfaces:**
- Consumes: Task 7.
- Produces: `KnowledgeSources({ scope }: { scope: "global" | { team: number } })`; `KnowledgeTest({ path, body }: { path: string; body?: () => Record<string, unknown> | string })`; `resultText(result: string): string` with the shown results of Global Constraints.

- [ ] **Step 1: Write the failing tests**
  - The line under the heading of Global Constraints shows on both pages.
  - List: name, description, server name and version, tools with their patterns, `Last 7 days: 120 read, 30 failed · last error: …`, or `Last 7 days: no docs read`. A viewer sees no URL and no Add, Edit or Remove. On a team, the global sources are a second list with no buttons. Remove asks first.
  - Form: the header name starts as `Authorization`, and the value is a `secretFill` input. Before Connect there is no tool list. After it: the server's own description with the line `The server wrote this text. The review model never sees it.`, a filter box, and each tool with its hints. A tool with a `problem` can't be ticked, and the text says why. A ticked tool shows `Reads links like` (a text box, one pattern per line), one field per input with `required` marked, and the read-only tick only when the server gives no read-only hint.
  - Edit: the saved tools show without Connect. A new URL with no value posts nothing and shows `Type the header value again to use a new URL.` for Connect, Test and Save. With `headerBroken`, the form says `Type the header value again.`
  - The team picker and its warning show only for a global source.
  - Test posts the form's values with the link. It shows `Testing…`, then the result, the name, the characters and the text in a `<pre>`.
  - No element has a `style` attribute.
- [ ] **Step 2:** `npx vitest run src/KnowledgeSources.test.tsx src/KnowledgeForm.test.tsx src/KnowledgeTest.test.tsx src/pages/AdminSettings.test.tsx src/pages/Team.test.tsx` fails: the modules do not exist.
- [ ] **Step 3: Implement** with the parts in `ui.tsx`. The mutations that send a header value use `gcTime: 0`, as the model forms do.
- [ ] **Step 4:** The command of Step 2 passes; `npm run typecheck` and `npm run lint` are clean.
- [ ] **Step 5:** Commit `feat(web): knowledge base sources`.

### Task 10: The repository section and the review page

**Files:**
- Create: `web/src/RepoKnowledge.tsx`, `web/src/RunKnowledge.tsx`, and a test for each
- Modify: `web/src/pages/RepositorySettings.tsx` (a `FoldCard` after the model chain), `web/src/pages/ReviewDetail.tsx` (a card after CI jobs), their tests

**Interfaces:**
- Consumes: Task 8, `KnowledgeTest` and `resultText` (Task 9).

- [ ] **Step 1: Write the failing tests**
  - Repository: the line under the heading; each source with a switch, each tool with a switch, its description and its patterns. A switch saves at once with the full `off` list. With the source off, its tool switches are disabled. A viewer sees the same with disabled switches and no Test box. The no owner team text, and the `note`, show in place of the Test box.
  - Review page: a table with link, source and tool, result and characters. Links are shown as text that opens in a new tab with `rel="noreferrer noopener"`. A failed row shows its reason. The note shows above the table, or alone. `knowledge: null` shows no card.
- [ ] **Step 2:** `npx vitest run src/RepoKnowledge.test.tsx src/RunKnowledge.test.tsx src/pages/RepositorySettings.test.tsx src/pages/ReviewDetail.test.tsx` fails: the modules do not exist.
- [ ] **Step 3: Implement.** On a phone the table becomes a list, as the CI jobs card does.
- [ ] **Step 4:** As in Task 9, with the command of Step 2.
- [ ] **Step 5:** Commit `feat(web): knowledge base on repositories and reviews`.

### Task 11: The line in the MR comment

Needs pergent's `render.Options.SummaryNote` on its default branch. If it is not merged yet, do Tasks 12 and 13 first.

**Files:**
- Modify: `go.mod`, `go.sum` (pergent at `v0.17.0`, or the pseudo-version of the merge commit while there is no tag), `internal/policy/policy.go` (`Outcome.KnowledgeNote`, `renderOptions`), `internal/engine/publish.go`, `internal/knowledge/plan.go`, their tests

**Interfaces:**
- Produces: `func CommentLine(rows []Row) string`; `policy.Outcome.KnowledgeNote string`.

- [ ] **Step 1: Write the failing tests**
  - `TestCommentLine`: 1 read and 1 failed: ``Knowledge base: read 1 doc: `PROJ-123`. 1 failed.``; 2 read: ``Knowledge base: read 2 docs: `PROJ-123`, `Payments PRD`.``; each name is a code span without backticks and `$`, and `doc` when nothing is left; none read, 2 failed, 1 over the limit: `Knowledge base: read no doc. 2 failed. 1 over the limit.`; dropped: `Knowledge base: read no doc. 2 dropped: the review inputs are too large.`; only `off` or `ignored`, or no rows: `""`.
  - `TestRenderOptionsKnowledge`: the note becomes `SummaryNote`; an empty note leaves the comment byte for byte as it was. For the names `#12`, `cost $5`, `a_b_c` and `` x`y ``, the text of `render.Comment` holds each name in its code span: pergent drops every span of a line with a `$`, an odd backtick or a span right after `(`.
  - `TestPublishKnowledgeLine` (CI): a published review with rows has the line once; rows that can't be read give a comment without it and a warning.
- [ ] **Step 2:** `go vet ./internal/knowledge ./internal/policy ./internal/engine` fails: `undefined: CommentLine`.
- [ ] **Step 3: Implement.** Check first that only the new option changes between the old pin and the new one: `git -C <pergent> diff v0.12.0 <commit> -- render scope graph rule go.mod`.
- [ ] **Step 4:** `go test ./internal/knowledge ./internal/policy -count=1 -run '^(TestCommentLine|TestRenderOptionsKnowledge)$'` prints `ok`; `go vet ./internal/engine` is clean.
- [ ] **Step 5:** Commit `feat(engine): say in the comment which docs a review read`.

### Task 12: Docs

**Files:**
- Create: `docs/concepts/knowledge-base.md`
- Modify: `docs/README.md`, `README.md`, `docs/upgrading.md` (`## Unreleased`), `docs/concepts/dashboard.md` (audit actions, pages), `docs/concepts/roles.md`, `docs/concepts/multi-review.md`, `docs/concepts/how-it-works.md`, `docs/reference/limits.md`, `docs/reference/http-routes.md`, `docs/reference/configuration.md` (what `PERGENT_SH_SECRET_KEY` seals)

- [ ] **Step 1:** `knowledge-base.md` has these sections: what it does and does not do; add a source, step by step, with one Jira-like example on `docs.example.com`; link patterns; inputs; who can do what; which sources a repository uses; what a review does, with the limits; results and their reasons; public repositories; addresses, including no HTTP proxy, no private CA and the refused addresses; servers that can't be added (no token needed, or the secret in the URL); the risks of the spec's "Risks accepted"; platforms that need a small server in front, with the spec's table and its date; and **A small MCP server**: one read-only tool `read_doc` with the input `url`, a required token, Streamable HTTP, shown as the JSON of its `tools/list` entry and of one `tools/call` with its answer.
- [ ] **Step 2:** The upgrade note says: what is new; migration `0067` only adds, so going back to the previous release works; nothing happens until someone adds a source; it needs pergent `v0.17.0` in `jobs.image`; a review with a matching link can start up to 60 seconds later.
- [ ] **Step 3:** The prose check (`prose-slop-check`) exits 0 on the new page and shows no new line on the others. Every link between pages works.
- [ ] **Step 4:** Commit `docs: the knowledge base`.

### Task 13: Look at it

- [ ] **Step 1:** Build the web (`npm run build`) and serve the dashboard with made-up answers, outside the repository, with the real CSP header.
- [ ] **Step 2:** At 1280 px and 375 px, as an admin, a maintainer and a viewer: the source list and form (Connect, a tool with a problem, a required input, a new URL, Test), the team tab, the repository section with a switch off, the no owner team and public texts, and a review page with every result. No CSP error, nothing wider than the page, no header value in any text.
- [ ] **Step 3:** Write a scratch `main` in this plan's git-ignored workspace folder (a program outside the module can't import `internal/`). Point it at `mcptest.Server`, once as a current and once as an older server, and read one link through `internal/mcp` and `internal/knowledge` with a token, without one, and with a wrong one.
- [ ] **Step 4:** Run the private-name scan on the branch. It prints nothing.

## After this plan

- The pull request says that nothing changes for an install until a source is added and `jobs.image` is pergent `v0.17.0` or newer.
- Making `v0.17.0` the default Job image is a separate change, after the owner releases pergent.
- A small MCP server in front of Lark is a separate task.
