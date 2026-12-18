# Test a model entry

## Why

A model entry holds a provider, a model, an optional base URL and a key. Nothing checks them when they are saved. The first check is a real review: when the provider rejects the key, the entry is marked and reviews fall back or fail. A key rotation that goes wrong is found by failed reviews.

The owner wants a **Test** button that proves the key, the model and the URL work together, before a new key is saved and on a saved entry.

## Goals

- A **Test** button in the add and edit forms. It tests the values in the form, before **Save**.
- A **Test** button on each saved entry.
- The result shows the HTTP status and the time. Admins also see the response body.

## Non-goals

- No parsing of the response body. The HTTP status decides pass or fail.
- No test of the Job's network path. The server sends the request.
- The test goes out from the pergent.sh server Pod, outside the review Jobs' egress policy (`jobEgress`).
- No change to how reviews call the model.

## Anti-goals

- A test must not be a way to send any request. Method, path, headers and body are fixed by pergent.
- A test must not let a team maintainer read an internal service.
- The key must never reach the browser, the audit log or the shown body.

## Approaches

| | Approach | Trade-off |
| --- | --- | --- |
| **Picked** | The pergent.sh server sends the request | Answers in a second or two. Proves key, model and URL, but from the server's network, not the Job's. |
| | A short Kubernetes Job with the pergent image | Tests the real review path, but takes 20 to 60 seconds and fails for reasons that are not about the key. |
| | The browser calls the provider | The key would reach the browser. Ruled out. |

## The request

Only 3 values come from the entry: the base URL, the model and the key. Nobody can change anything else.

| Entry | Request |
| --- | --- |
| Has a base URL, any provider | `POST <base URL>/chat/completions` with `Authorization: Bearer <key>` |
| `anthropic`, no base URL | `POST https://api.anthropic.com/v1/messages` with `x-api-key: <key>` and `anthropic-version: 2023-06-01` |
| A provider of the table below, no base URL | `POST <table URL>/chat/completions` with `Authorization: Bearer <key>` |
| Any other provider, no base URL | Nothing is sent. The answer says `pergent cannot test this provider without a base URL`. |

The OpenAI-compatible body is `{"model": "<model>", "messages": [{"role": "user", "content": "Reply with OK"}]}`, with no token limit, because newer OpenAI models reject `max_tokens`. The Anthropic body has the same message and `"max_tokens": 16`.

| Provider | URL |
| --- | --- |
| `openai` | `https://api.openai.com/v1` |
| `google` | `https://generativelanguage.googleapis.com/v1beta/openai` |
| `deepseek` | `https://api.deepseek.com/v1` |
| `openrouter` | `https://openrouter.ai/api/v1` |
| `groq` | `https://api.groq.com/openai/v1` |
| `mistral` | `https://api.mistral.ai/v1` |
| `xai` | `https://api.x.ai/v1` |

A base URL that ends in `/` loses it before `/chat/completions` is added.

## The answer

`200 {"ok": bool, "status": int, "ms": int, "body": string, "reason": string}`. `ok` is true for a 2xx status. `status` is 0 when no answer came, and then `reason` is `cannot reach the host`, `no answer in 30 seconds` or `not a public address` (see [Limits for team maintainers](#limits-for-team-maintainers)), and `body` holds the error text (for admins only).

The page reads the result from the status alone, never from the body:

| Status | Result |
| --- | --- |
| 2xx | **Passed** |
| 429 | **Key accepted, rate-limited** |
| 401, 403 | **Key rejected** |
| 404 | **Model or URL not found** |
| 5xx | **Provider error, try again later** |
| 0 | The reason, such as **Cannot reach the host** |
| Any other | **Failed** |

A gateway that answers 2xx with an error inside shows **Passed**. Admins see the body and can tell. This is accepted: the body is never parsed.

- The time limit is 30 seconds. A model that cannot answer "Reply with OK" in 30 seconds is worth knowing about. Redirects are not followed: a 3xx is shown as it is.
- `body` is at most 4 KiB of the response, as text, with every copy of the key replaced by `[REDACTED]`.
- For a team maintainer `body` is always empty. A maintainer sees the status, the time and the bare no-answer reason, never the error text. The reason is that the error text holds details of the server's network, such as resolved addresses.

## Routes

| Route | Who | Tests |
| --- | --- | --- |
| `POST /api/admin/models/test` | Admins | The values sent: `provider`, `model`, `baseURL`, `apiKey`, and `id` of the entry being edited |
| `POST /api/admin/models/{id}/test` | Admins | A saved global entry, also the config file's entry |
| `POST /api/teams/{id}/models/test` | Admins and the team's maintainers | The values sent, as above, for a team entry |
| `POST /api/teams/{id}/models/{model}/test` | Admins and the team's maintainers | A saved team entry |

- In a form, an empty `apiKey` with an `id` means "keep the current key": the test uses the stored key. An empty `apiKey` with no `id` is `400 apiKey is required`.
- A stored key is never sent to a new place. When `baseURL` differs from the stored entry's, an empty `apiKey` is `400 type the key again to test with a new base URL`.
- A global entry is tested by admins only, also when **Teams may use it** is on. Its key and base URL are the admins'.
- Every config file entry can be tested: `config` and `config-1` to `config-4`, each with its env key.
- The form test checks the fields with the rules of add and edit and answers with the same 400 texts.
- One test at a time per person: a second one while the first runs gets `429 a test is already running`.
- Each test is in the audit log as `model_tested` (the same form as `sign_in_tested`), with the entry or the provider and model, and the status. Never the key or the body.
- Test tokens are not counted in usage or in any limit.
- A test changes nothing. A failed test does not mark the entry, and a pass does not clear a mark. Only reviews and **Save** do.
- Nothing about a test is stored but its audit line. The result lives on the page until it is left.

## Limits for team maintainers

The server Pod sends the test, and the review Jobs' egress policy does not apply to it. So a maintainer could use Test to reach any host and port that the Pod reaches. A test by anyone but an admin is limited. Admins have no limit on any route.

- **Port.** Only 80 and 443. A URL with no port uses its scheme's: 80 for `http`, 443 for `https`. The check is on the final request URL. Any other port is `400 a team maintainer can test only ports 80 and 443`. Nothing is sent and nothing is audited.
- **Address.** The check runs when the test connects, on each IP the dialer tries, so a name that resolves to a new address cannot get around it. Refused: loopback, private (10/8, 172.16/12, 192.168/16, fc00::/7), link-local (169.254/16, fe80::/10), unspecified, multicast (all scopes), broadcast, 0.0.0.0/8, 100.64.0.0/10, 192.0.0.0/24, 198.18.0.0/15, 240.0.0.0/4, ::/96, fec0::/10 (old site-local), 64:ff9b::/96 and 64:ff9b:1::/48 (NAT64), and 2002::/16 (6to4). An IPv4-mapped IPv6 address is judged by its IPv4 address. A refused address answers status 0 with reason `not a public address` and an empty `body`. It is audited as `model_tested` with status 0, because the test started.
- **Port at connect time.** The same check also refuses a port other than 80 or 443, behind the 400 above. It answers status 0 with reason `not port 80 or 443` and an empty `body`.
- **Own HTTP/2 pool.** The maintainer's client does not share HTTP/2 connections with the open client's transport.
- **No proxy.** A proxy would connect for the test, and the check would see only the proxy. So the maintainer's client never uses one. Redirects stay off and the time limit stays 30 seconds.
- Nothing else changes: the answer, the key redaction, the one-test lock and the texts.

## Save gets the same key rule

**Save** on an edited entry, global or team, with a new `baseURL` and an empty `apiKey` gets `400 type the key again to use a new base URL`. Before, the stored key went to the new URL at the next Job, so a maintainer could change a team entry's URL, wait for one review, and change it back. This changes an existing API, so it goes in `docs/upgrading.md`. `docs/concepts/models.md` loses "Nothing is tested when you add an entry".

## The page

- The add and edit forms of the **Model list** and of a team's **Models** tab get **Test** next to **Save**.
- A saved entry gets **Test** next to **Edit**, for admins and for maintainers of a team entry. Viewers have no button.
- The result is a line under the buttons, such as `Passed · 200 · 1.2 s` or `Key rejected · 401 · 0.3 s`, then the body in a box for admins.
- **Save** never waits for a test, and no warning asks for one. A provider outage, or a model server the pergent.sh server cannot reach, must not block a key change.
- Under the result, one line: `Sent from the pergent.sh server. Review Jobs may reach the provider by another network path.`

## Left to the builder

- The HTTP client and its transport. Reuse what the sign-in test uses.
- Where the provider table lives, as long as one place holds it. `internal/substrate/egress.go` has its own host table (only `anthropic` and `openai`, since Substrate needs a base URL for the rest). Do not change Substrate's rule here.
- How the "one test at a time" lock is kept, as long as a crash cannot hold it forever.
