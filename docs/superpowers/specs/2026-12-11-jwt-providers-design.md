# Several JWT providers for dashboard sign-in

## Why

JWT sign-in takes one proxy today: one header, one issuer, one audience, one JWKS URL. An admin whose people reach pergent.sh through two proxies (for example Teleport and an in-house gateway) can only pick one. The second proxy has nowhere to go.

Each proxy usually sits on its own host:

| Host | Proxy | Header |
| --- | --- | --- |
| `pergent.teleport.example.com` | Teleport | `Teleport-Jwt-Assertion` |
| `pergent.gateway.example.com` | An in-house gateway | `X-Gateway-Jwt` |

The same person may come in through either one.

## Goals

- JWT mode holds a list of providers. Each one has its own label, header, issuer, audience, JWKS URL and email claim.
- One allowlist for all providers. A provider only proves who the person is; the allowlist decides who may come in.
- The same email through any provider is the same account, with the same teams and role.
- Set from the config file or from the dashboard, the same as sign-in today.
- A setup with one JWT provider keeps working with no change, in the config file and in the database.

## Non-goals

- Mixing OIDC and JWT, or several OIDC providers. OIDC stays its own mode with one provider.
- Programs that call `/api/` with their own token, with no browser. That is a separate design.
- A per-provider allowlist, or a per-provider host setting. The audience already ties a token to its own app.
- Changing `dashboard.url`. JWT mode does not read it.

## Anti-goals

- A token from one provider must never pass the checks of another: issuer, audience and keys are always those of one provider.
- A config that worked before must not start refusing people, and must not start letting in more people.

## Approaches

| | What | Trade-off |
| --- | --- | --- |
| **1. Provider list in config and dashboard (chosen)** | `providers:` in the config file; a list editor on **Integrations** | A new table and a list editor. Both places behave the same, as sign-in does today. |
| 2. Provider list in the config file only | The dashboard keeps one provider and shows a config list read-only | No table and no editor, but an admin who uses only the dashboard cannot add a second proxy. The two places behave differently. |
| 3. One provider with several issuers | One header, one list of issuers and JWKS URLs | Smallest. Fails because each proxy sends its own header name. |

The owner picked 1.

## Config

```yaml
dashboard:
  sign_in:
    mode: jwt
    allowed_domains: [example.com]
    allowed_emails: [someone@partner.example]
    providers:
      - label: Teleport
        header: Teleport-Jwt-Assertion
        issuer: my-cluster
        audience: https://pergent.teleport.example.com
        jwks_url: https://teleport.example.com/.well-known/jwks.json
      - label: Gateway
        header: X-Gateway-Jwt
        issuer: https://gateway.example.com
        audience: pergent
        jwks_url: https://gateway.example.com/jwks
        email_claim: preferred_username
```

Rules, checked at load time:

| Rule | Message (end of sentence) |
| --- | --- |
| `providers` only with `mode: jwt` | `providers is only for jwt` |
| `providers` and the old flat JWT fields (`header`, `audience`, `jwks_url`, `email_claim`, or `issuer` in jwt mode) are not both set | `set providers or the single-provider fields, not both` |
| 1 to 10 providers | `providers takes 1 to 10 entries` |
| Each provider: `header`, `issuer`, `audience`, `jwks_url` required; the same checks as today's flat fields | `providers[N].<field> ...` |
| `label` 1 to 64 characters; defaults to `JWT N` when empty | as today |
| Each `issuer` appears once | `providers[N].issuer is also used by providers[M]` |
| Two providers may share a header name (two Teleport clusters both send `Teleport-Jwt-Assertion`) | |
| `email_claim` defaults to `email` | |

The old flat fields still load as one provider (label from `sign_in.label`, else `JWT 1`), with no warning and no plan to remove them. The docs show `providers:` first. The allowlist stays at `sign_in.allowed_domains` and `sign_in.allowed_emails`.

The issuer is unique because a session stores the issuer of the token that last vouched for it, and that issuer must name exactly one provider. It is also how a token finds its provider when two providers share a header.

## Request flow

**No session yet** (`GET /api/me`, or a page navigation, as today):

1. Go through the providers in list order. Skip one whose header is absent. A header sent twice counts as invalid for that provider only (as `rawHeader` refuses it today), and the loop goes on.
2. For a present header, read the token's `iss` without checking it. Skip the provider when `iss` is not its issuer (`claimsFit`, as today). This is how a shared header reaches the right provider.
3. Check the token fully: signature against that provider's JWKS, issuer, audience, expiry, and its email claim.
4. The first token that passes goes on to the allowlist (`allowed` as today, with the admin-added rule). Passing starts the session with `issuer` = that provider's issuer.
5. If no token passed and a provider whose issuer matched could not fetch its keys, answer 503 (`headerUnavailable`). Otherwise 401, the same codes as today.

A token whose `iss` matched a provider and then failed is not tried on another one: issuers are unique, so no other provider could take it. A junk header with a wrong `iss` never fetches keys, so it gives 401, not 503. A forged token that copies the right `iss` while that provider's keys are down gives 503, the same as today with one provider.

**Every later request** of a JWT session:

1. Go through the providers the same way. The first valid token wins.
2. The session holds if that token's email equals the account's email. It does not have to be the provider that started the session.
3. If the winning provider's issuer differs from the session's `issuer`, update the session's `issuer` (one `UPDATE`, only on a change).
4. No valid token: the session ends (401). A provider that could not fetch keys and no valid token: 503, nothing ends.

Sessions are host-only cookies, so two hosts give the same person two sessions on one account. Rule 2 matters when two proxies share one host.

A local admin's password session skips all of this, as today.

## Ending sessions

- Saving sign-in settings ends every OIDC and JWT session when the mode changes (as today).
- In jwt mode, saving ends the JWT sessions whose `issuer` is no longer in the provider list. A label, header or audience change ends nothing. The next request checks the new values.
- `DeleteStaleSSOSessions(mode, issuer)` becomes `DeleteStaleSSOSessions(mode, issuers []string)`: a session stays only if its sign-in is `mode` and its issuer is in `issuers`. The start-up sweep calls it with the providers in force.

## Storage

Migration `0061_jwt_providers.sql`:

```sql
CREATE TABLE sign_in_jwt_providers (
    position    integer PRIMARY KEY CHECK (position BETWEEN 1 AND 10),
    label       text NOT NULL,
    header      text NOT NULL,
    issuer      text NOT NULL UNIQUE,
    audience    text NOT NULL,
    jwks_url    text NOT NULL,
    email_claim text NOT NULL DEFAULT 'email'
);
```

It copies the row's `header`, `issuer`, `audience`, `jwks_url`, `email_claim` and `label` into position 1, only when `sign_in_settings.mode = 'jwt'`. It also adds `sign_in_settings.providers_saved_at timestamptz` and sets it to the row's `updated_at`.

The old columns stay for rollback. These rules keep the table and the columns from telling different stories:

| Event | Rule |
| --- | --- |
| A save on this release, jwt mode | Writes the list, writes provider 1 into the old columns, and sets `providers_saved_at = updated_at` |
| A save on this release, OIDC or empty mode | Keeps the list as it is (switching back to JWT shows it again) and sets `providers_saved_at = updated_at` |
| A read in jwt mode, `providers_saved_at = updated_at` | The table is the truth |
| A read in jwt mode, `providers_saved_at` differs | An older release saved after this one (a rollback, then forward again). The old columns are the truth, as the single provider. The table is ignored until the next save replaces it |

So a rollback still signs people in through provider 1, and a change made on the older release is never undone by a stale table. A rollback loses providers 2 and up. `docs/upgrading.md` says so. pergent.sh runs one replica with `Recreate`, so two releases never save at the same time.

`Store.SignInSettings` returns `JWTProviders []JWTProvider`. `ChangeSignInSettings` replaces the whole list in the same transaction as the row.

## API

`GET` and `PUT /api/admin/sign-in`: the body drops `header`, `audience`, `jwksURL`, `emailClaim` and, in jwt mode, `issuer` and `label`. It gains:

```json
"providers": [
  {"label": "Teleport", "header": "Teleport-Jwt-Assertion", "issuer": "my-cluster",
   "audience": "https://pergent.teleport.example.com", "jwksURL": "https://...", "emailClaim": "email"}
]
```

A request with the old flat JWT fields gets 400 with the new `msgBadSignIn`. Errors name the entry: `providers[2].issuer ...`. `POST /api/admin/sign-in/test` keeps its body. In jwt mode `jwksURL` is now required (`{}` can no longer pick one provider): each row's **Test**, read-only config rows included, sends its own `jwksURL`, which the GET view already has. `{}` still tests OIDC in OIDC mode. `openapi.yaml` follows.

The audit `sign_in` detail becomes `jwt: <label>`. `sign_in_updated` lists `providers` when the list changed.

## Dashboard

The **Sign-in** section of **Integrations**, mode JWT:

```
Providers                                      [Add provider]
  Teleport   my-cluster                   Teleport-Jwt-Assertion  [Test] [Edit] [Remove]
  Gateway    https://gateway.example.com  X-Gateway-Jwt           [Test] [Edit] [Remove]
Who may sign in (all providers)
  Domains [example.com]   Emails [someone@partner.example]
                                                          [Save]
```

- **Add provider** and **Edit** open the same fields as today's JWT form, in the list row. **Add provider** is disabled at 10.
- Changes are kept in the form until **Save**, with the unsaved guard the settings pages use.
- **Remove** on the last provider is disabled: jwt mode needs one.
- No reorder control. The list keeps the order the providers were added in; the config file keeps its own order. Order matters only when one request carries valid tokens for two providers.
- Switching the mode to OIDC keeps the list stored; switching back shows it again.
- The Users page does not change: the provider name shows on **Integrations** and in the audit log only.
- Set in the config file: the list is read-only, with **Test** per row, as `SignInFacts` does today.

## Docs

- `docs/concepts/dashboard.md` **Sign-in**: several providers, the shared allowlist, the two-host example, and what ends a session.
- `docs/reference/configuration.md`: `dashboard.sign_in.providers` and its fields; the flat fields marked "one provider, still read".
- `docs/reference/limits.md`: "a JWT checked behind up to 10 proxies".
- `docs/upgrading.md` `## Unreleased`: nothing to change for one provider; how to add a second; the rollback note.

## Tests

| Case | Expect |
| --- | --- |
| Two providers, a valid token in the second header only | Session starts, issuer = provider 2 |
| Valid tokens in both headers | Provider 1 wins |
| Provider 2's token placed in provider 1's header (different header names) | 401: no provider reads it there |
| Two providers on one header name, a token for each | Each token starts a session through its own provider |
| Header sent twice for provider 1, valid token for provider 2 | Session starts through provider 2 |
| Junk value in a header whose provider's keys are down | 401, not 503 |
| Rollback simulation: `providers_saved_at` older than `updated_at` | Old columns used as the single provider |
| Session from provider 1, next request carries only provider 2's token, same email | Holds; session issuer updated |
| Same, different email | Session ends |
| Provider 2's keys unreachable, only its header present | 503, session not ended |
| Provider removed on save | Its sessions end; others stay |
| Old flat config | Loads as one provider; sign-in unchanged |
| Flat fields and `providers` both set; 11 providers; repeated issuer | Config errors above |
| Migration on a database with a JWT row | Provider 1 equals the old fields |
| Integrations: add, edit, remove, save; read-only from config | Body sent, list shown |

## Left to the builder

- The Go type names and where the provider loop lives (one helper used by both start and hold).
- Whether the per-provider token verifiers are cached in a map keyed by issuer, audience and JWKS URL, like today's single cache.
- The exact layout of the edit row.

## Decisions the owner confirmed

Shared header names picked by issuer; each issuer once; at most 10 providers; any provider keeps a session; only a removed or changed issuer ends sessions on save; flat fields kept with no warning; the old flat API body gets 400; the list survives a switch to OIDC; no reorder control; the provider name in the audit log only; the rollback rule above.
