# Several JWT Providers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** JWT sign-in takes a list of up to 10 providers, each with its own header, issuer, audience, JWKS URL and email claim, behind one shared allowlist.

**Architecture:** The config file gains `sign_in.providers`; the flat JWT fields still load as one provider. The store gains a `sign_in_jwt_providers` table and a `providers_saved_at` stamp that decides whether the table or the old columns are the truth. The dashboard's header check loops over the providers, picks one by header and `iss`, and keeps a session alive on a valid token from any provider for the same email.

**Tech Stack:** Go 1.24 (net/http, pgx, Postgres migrations), React + TanStack Query + Vitest.

**Spec:** `docs/superpowers/specs/2026-12-11-jwt-providers-design.md`

## Global Constraints

- At most 10 providers; at least 1 in jwt mode.
- Each `issuer` once across the list. Header names may repeat.
- `email_claim` defaults to `email`; an empty `label` defaults to `JWT N` (N = 1-based position).
- Flat fields (`header`, `audience`, `jwks_url`, `email_claim`, and `issuer`/`label` in jwt mode) load as one provider, with no warning.
- One allowlist (`allowed_domains`, `allowed_emails`, admin-added emails) for every provider.
- OIDC is unchanged: one provider, its own mode.
- A token that fails the provider its `iss` matched is never tried on another provider.
- `PUT /api/admin/sign-in` with the old flat JWT fields in jwt mode answers 400.
- Error messages name the entry: `providers[N].<field> ...` with N 1-based.
- Tests: `go test` only with exact `-run` names; DB-backed tests skip without `PERGENT_SH_TEST_DATABASE_URL` and run on CI. Never start Postgres, never run `npm ci`/`npm install`; web tests run on CI only.
- Docs pass the prose slop check (the controller gives the command). Easy English. No private names; examples use `example.com`.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. Header name differs in case between providers (`x-gateway-jwt` vs `X-Gateway-Jwt`): Go canonicalises header names, so both read the same header; the shared-header path must handle it. Test in Task 3.
2. A provider removed while its people are signed in on another host: their next request ends the session (401), other providers' sessions stay. Test in Task 4.
3. An admin edits only the audience of provider 2: no session ends on save, and the next request is checked with the new audience. Test in Task 4.
4. A config file that sets `providers` with one entry and `mode: oidc`: load error, not a silent ignore. Test in Task 1.
5. The read-only config list shows each provider's own **Test** result, not provider 1's. Test in Task 5.

---

### Task 1: Config `providers`

**Files:**
- Modify: `internal/config/signin.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `type JWTProvider struct { Label, Header, Issuer, Audience, JWKSURL, EmailClaim string }` with yaml tags `label`, `header`, `issuer`, `audience`, `jwks_url`, `email_claim`.
  - `SignIn.Providers []JWTProvider` (yaml `providers`).
  - `func (s SignIn) JWTProviders() []JWTProvider`: in jwt mode, `Providers` with defaults filled (`EmailClaim` "email", `Label` "JWT N"), or one provider from the flat fields (label from `s.Label`, else "JWT 1"); nil when the mode is not jwt.
  - `func (p JWTProvider) Problems(n int) []string`: the per-provider checks, each message starting `providers[n].`. Task 4 calls it for the API.
  - `const MaxJWTProviders = 10`.

- [ ] **Step 1: Write the failing tests** in `config_test.go`:
  - `TestSignInProvidersLoad`: two providers parse; `JWTProviders()` returns both with `EmailClaim == "email"` filled and label `"JWT 2"` for an empty second label.
  - `TestSignInFlatFieldsAreOneProvider`: today's flat jwt config gives `JWTProviders()` of length 1 equal to the flat values, label from `sign_in.label`.
  - `TestSignInProvidersProblems`, table-driven, each case wants the message substring:
    - `providers` with `mode: oidc` gives `providers is only for jwt`
    - `providers` plus flat `header` gives `set providers or the single-provider fields, not both`
    - 11 providers gives `providers takes 1 to 10 entries`
    - `mode: jwt`, `providers: []` and no flat fields gives `providers takes 1 to 10 entries`
    - two providers with issuer `a` gives `providers[2].issuer is also used by providers[1]`
    - provider 2 without `jwks_url` gives `providers[2].jwks_url is required`
    - provider 1 `jwks_url: http://x` gives `providers[1].jwks_url must be an https URL`
    - two providers with the same header and different issuers gives no problem.

- [ ] **Step 2:** `go test ./internal/config -run 'TestSignInProvidersLoad$|TestSignInFlatFieldsAreOneProvider$|TestSignInProvidersProblems$'` gives FAIL (undefined).

- [ ] **Step 3: Implement.** Move today's per-field jwt checks (header regex, claim regex, URL, plain-value rules, required fields) into `JWTProvider.Problems(n)`; `SignIn.Problems` calls it for each entry of `Providers`, and keeps today's flat checks for flat configs. `empty()` counts `Providers`.

- [ ] **Step 4:** Same command gives PASS. Also run `go test ./internal/config -run 'TestSignIn'` (all existing sign-in config tests) gives PASS.

- [ ] **Step 5: Commit** `feat(config): sign_in.providers for several JWT providers`.

---

### Task 2: Store table, rollback stamp, session helpers

**Files:**
- Create: `internal/store/migrations/0061_jwt_providers.sql`
- Modify: `internal/store/signin.go`, `internal/store/sessions.go`
- Test: `internal/store/signin_test.go`, `internal/store/sessions_test.go`, `internal/store/jwt_providers_migration_test.go`

**Interfaces:**
- Produces:
  - `type JWTProvider struct { Label, Header, Issuer, Audience, JWKSURL, EmailClaim string }` in `store`.
  - `SignInSettings.JWTProviders []JWTProvider`: already resolved by the rollback rule (below).
  - `ChangeSignInSettings(ctx, in SignInSettings, endSSOSessions bool)` keeps its signature. It now also writes the list.
  - `func (s *Store) DeleteStaleSSOSessions(ctx context.Context, mode string, issuers []string) (int, error)`: a session stays only if `sign_in = mode AND issuer = ANY(issuers)`.
  - `func (s *Store) SetSessionIssuer(ctx context.Context, idHash []byte, issuer string) error`.

Migration (exact):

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
ALTER TABLE sign_in_settings ADD COLUMN providers_saved_at timestamptz;
INSERT INTO sign_in_jwt_providers (position, label, header, issuer, audience, jwks_url, email_claim)
    SELECT 1, CASE WHEN label = '' THEN 'JWT 1' ELSE label END, header, issuer, audience, jwks_url,
           CASE WHEN email_claim = '' THEN 'email' ELSE email_claim END
    FROM sign_in_settings WHERE id = 1 AND mode = 'jwt' AND header <> '';
UPDATE sign_in_settings SET providers_saved_at = updated_at WHERE id = 1;
```

Rules for `ChangeSignInSettings`, in its one transaction:
- Always replace the table with `in.JWTProviders` (positions 1..n) when `in.Mode == "jwt"`; leave the table as it is otherwise.
- In jwt mode, write provider 1 into the old `header`, `issuer`, `audience`, `jwks_url`, `email_claim`, `label` columns.
- Set `providers_saved_at = updated_at`.

Rule for `SignInSettings` reads: when `providers_saved_at` equals `updated_at`, `JWTProviders` is the table in position order. Otherwise, `JWTProviders` is one provider from the old columns (empty when `header = ''`).

- [ ] **Step 1: Write the failing tests:**
  - `TestSignInJWTProvidersRoundTrip`: put mode jwt with 2 providers, read back both in order; the old columns hold provider 1.
  - `TestSignInJWTProvidersKeptOnOIDCSave`: put jwt with 2, then put oidc with none; the read still returns the 2 providers (`JWTProviders` is filled whatever the mode).
  - `TestSignInJWTProvidersStaleStampUsesColumns`: put jwt with 2, then `UPDATE sign_in_settings SET updated_at = updated_at + interval '1 second', issuer = 'b'` directly; read returns 1 provider with issuer `b`.
  - `TestSignInJWTProvidersIssuerUnique`: a put with 2 equal issuers returns an error and changes nothing.
  - `TestDeleteStaleSSOSessionsIssuers`: jwt sessions with issuers `a`, `b`, `c`; `DeleteStaleSSOSessions(ctx, "jwt", []string{"a","c"})` returns 1 and leaves `a` and `c`; a password session stays.
  - `TestSetSessionIssuer`: the session's issuer reads back as the new value.
  - In a new `internal/store/jwt_providers_migration_test.go`, following `panel_migration_test.go`: `TestMigration0061CopiesJWTRow`: a jwt row with flat fields before 0061 gives provider 1 equal to them; an oidc row with a leftover header gives no provider.

- [ ] **Step 2:** `go test ./internal/store -run 'TestSignInJWTProviders|TestDeleteStaleSSOSessionsIssuers$|TestSetSessionIssuer$|TestMigration0061CopiesJWTRow$'` gives skips locally (no DB). `go vet ./internal/store` must fail to compile the tests (undefined) before Step 3.

- [ ] **Step 3: Implement** the migration, the store type, the read rule, the write rule, `DeleteStaleSSOSessions` with `issuer = ANY($2::text[])`, and `SetSessionIssuer`. Update every caller of `DeleteStaleSSOSessions` to pass `[]string{issuer}` for now (Task 3 passes the list).

- [ ] **Step 4:** `go build ./... && go vet ./internal/store ./internal/dashboard` gives clean. The DB tests run on CI.

- [ ] **Step 5: Commit** `feat(store): JWT providers table with a rollback stamp`.

---

### Task 3: Header check over a provider list

**Files:**
- Modify: `internal/dashboard/signin.go` (`signIn`, `readSignIn`, `EndStaleSSOSessions`), `internal/dashboard/jwt.go`, `internal/dashboard/oidc.go` (`beginSession` audit detail)
- Test: `internal/dashboard/signin_jwt_test.go`

**Interfaces:**
- Consumes: `config.SignIn.JWTProviders()`, `store.SignInSettings.JWTProviders`, `store.SetSessionIssuer`, `store.DeleteStaleSSOSessions(mode, issuers)`.
- Produces:
  - `type jwtProvider struct { label, header, issuer, audience, jwksURL, emailClaim string }`; `signIn.providers []jwtProvider` (filled in jwt mode only). The flat `header`, `audience`, `jwksURL`, `emailClaim` fields of `signIn` are removed; `issuer` and `label` stay for OIDC.
  - `func (a *Auth) readHeader(r *http.Request) (s signIn, p jwtProvider, email string, claims map[string]any, st headerStatus)`: the provider loop. `fromHeader` keeps its signature.
  - `jwtVerifier` becomes a map keyed by `issuer+"\x00"+audience+"\x00"+jwksURL`, reset when the HTTP client changes; `jwtVerifierFor(p jwtProvider) *tokenVerifier`.
  - `beginSession` records `Issuer: p.issuer` for JWT and audits detail `jwt: <label>`.

The loop (the one algorithm the tests do not fully pin):

```
unavailable := false
for each provider p in order:
    values := r.Header.Values(p.header)
    if len(values) == 0: continue
    if len(values) > 1: log once; continue          // invalid for p only
    raw := headerToken(values[0]); if raw == "": continue
    if !claimsFit(raw, p.issuer, p.audience, now): continue   // not p's token
    email, claims, st := checkToken(r, p, raw)
    switch st:
      valid:       return p, email, claims, headerValid
      unavailable: unavailable = true
      invalid:     return headerInvalid    // its iss matched p; issuers are unique
if unavailable: return headerUnavailable
if any header was present: return headerInvalid
return headerNone
```

`jwtSessionHolds` keeps a session when the loop returns `headerValid` with `email == accountEmail`, whatever provider it is; when `p.issuer != se.Issuer` it calls `SetSessionIssuer` (a failure is logged, the request goes on). The mode check stays.

- [ ] **Step 1: Write the failing tests** (add `e.useJWTProviders(providers ...jwtTestProvider)` and `e.jwtDoHeaders(method, path string, headers map[string]string)` to the test helpers; each `jwtTestProvider` has its own `fakeIssuer`):
  - `TestJWTProvidersSecondHeaderStarts`: token for provider 2 in its header only gives 200, session issuer = provider 2's.
  - `TestJWTProvidersFirstWins`: valid tokens in both headers gives session issuer = provider 1's.
  - `TestJWTProvidersWrongHeader`: provider 2's token in provider 1's header (different names) gives 401.
  - `TestJWTProvidersSharedHeader`: both providers on `Teleport-Jwt-Assertion`; a token from each starts a session with its own issuer.
  - `TestJWTProvidersSharedHeaderCase`: provider 1 header `x-gateway-jwt`, provider 2 `X-Gateway-Jwt` (different issuers); each token works.
  - `TestJWTProvidersDuplicateHeaderSkipsOne`: provider 1's header sent twice, valid provider 2 token gives 200 through provider 2.
  - `TestJWTProvidersJunkHeaderWhileKeysDown`: provider 1's JWKS returns 500; header holds `junk` gives 401, not 503.
  - `TestJWTProvidersKeysDownIs503`: provider 1's JWKS returns 500; a token whose `iss` is provider 1's gives 503.
  - `TestJWTProvidersSessionMovesProvider`: start with provider 1; next request carries only provider 2's token, same email gives 200, session issuer now provider 2's.
  - `TestJWTProvidersSessionOtherEmailEnds`: same, provider 2's token for another email gives 401, session gone.
  - `TestJWTProvidersAuditLabel`: the `sign_in` audit detail is `jwt: Gateway`.
  - `TestEndStaleSSOSessionsKeepsListedIssuers`: sessions for issuers of providers 1 and 2 stay, a session for a removed issuer ends.
  - All existing `TestJWT*` tests still pass with one provider.

- [ ] **Step 2:** `go vet ./internal/dashboard` gives fails (undefined helpers).

- [ ] **Step 3: Implement** as in Interfaces. `readSignIn` fills `providers` from `c.JWTProviders()` (config) or `row.JWTProviders` (store); `EndStaleSSOSessions` passes every provider's issuer in jwt mode, `[]string{s.issuer}` otherwise.

- [ ] **Step 4:** `go build ./... && go vet ./...`; `go test ./internal/dashboard -run 'TestClaimsFit$|TestIsPagePath$'` gives PASS (no DB). DB tests run on CI.

- [ ] **Step 5: Commit** `feat(dashboard): check JWT sign-in against several providers`.

---

### Task 4: Admin API and OpenAPI

**Files:**
- Modify: `internal/dashboard/signin.go` (`signInView`, `putSignInBody`, `putSignIn`, `changedSignIn`, `signInTest`, `msgBadSignIn`, `msgBadTestBody`), `internal/dashboard/view.go` (`SignInAdminView`), `openapi.yaml`
- Test: `internal/dashboard/signin_test.go`

**Interfaces:**
- Consumes: `config.JWTProvider.Problems(n)`, `config.MaxJWTProviders`, `store.JWTProvider`.
- Produces (JSON, used by Task 5):
  - `SignInAdminView` loses `header`, `audience`, `jwksURL`, `emailClaim`; gains `providers: JWTProviderView[]` with `JWTProviderView { label, header, issuer, audience, jwksURL, emailClaim }`. In jwt mode `issuer` and `label` at the top level are `""`.
  - PUT body: `mode`, `label`, `issuer`, `clientID`, `clientSecret`, `providers`, `allowedDomains`, `allowedEmails`.
  - `msgBadSignIn` = `` the body must be {"mode": "oidc" or "jwt" or "", "label", "issuer", "clientID", "clientSecret", "providers", "allowedDomains", "allowedEmails"} ``.
  - Test body: `{}` or `{"mode": "oidc", "issuer"}` or `{"mode": "jwt", "jwksURL"}`; jwt mode with no `jwksURL` gives 400 `in jwt mode the test needs the jwksURL of one provider`.

PUT rules:
- An unknown field (`header`, `audience`, `jwksURL`, `emailClaim`) gives 400 `msgBadSignIn`: `decodeStrict` already refuses unknown fields once they leave `putSignInBody`.
- In jwt mode the top-level `label` and `issuer` are ignored and stored as provider 1's.
- jwt mode: run `Problems(n)` on each entry plus the list rules from Task 1 (count, unique issuer); the first problem gives 400. Fill defaults (`email`, `JWT N`).
- Ending sessions: `prev.Mode != row.Mode` ends all SSO sessions (today); in jwt mode on both sides, end the JWT sessions whose issuer is not in the new list (`DeleteStaleSSOSessions("jwt", newIssuers)` after the save). A label, header, audience, JWKS URL or email-claim change ends nothing.
- `changedSignIn` reports `providers` when the list differs, and drops `header`, `audience`, `jwks_url`, `email_claim`.

- [ ] **Step 1: Write the failing tests:**
  - `TestPutSignInProviders`: put 2 providers gives 200; GET returns both, defaults filled.
  - `TestPutSignInOldFlatBody`: body with `header` gives 400 `msgBadSignIn`.
  - `TestPutSignInProviderProblems`: 11 providers; repeated issuer; provider 2 without `jwksURL` gives 400 with `providers[2].issuer is also used by providers[1]` / `providers[2].jwks_url is required`.
  - `TestPutSignInRemovedProviderEndsItsSessions`: sessions on issuers `a` and `b`; save without `b` gives `b` gone, `a` stays; audit detail lists `providers`.
  - `TestPutSignInAudienceChangeEndsNothing`: change provider 2's audience gives both sessions stay.
  - `TestSignInTestNeedsJWKSURLInJWT`: `{"mode":"jwt"}` gives 400; `{"mode":"jwt","jwksURL":"https://..."}` gives fetches that URL.
  - `TestGetSignInFromConfigProviders`: config with 2 providers gives `source: config`, `editable: false`, both in `providers`.

- [ ] **Step 2:** `go vet ./internal/dashboard` gives fails.

- [ ] **Step 3: Implement.** Update `openapi.yaml`: the `SignInAdminView`, PUT body and test body schemas, and the two message literals.

- [ ] **Step 4:** `go build ./... && go vet ./...`; `go test ./internal/dashboard -run 'TestOpenAPI'` (the spec-vs-code test, if it needs no DB) gives PASS.

- [ ] **Step 5: Commit** `feat(dashboard): sign-in API takes a JWT provider list`.

---

### Task 5: Integrations provider list

**Files:**
- Modify: `web/src/api.ts`, `web/src/pages/Integrations.tsx`, `web/src/test/fixtures.ts`
- Test: `web/src/pages/Integrations.test.tsx`

**Interfaces:**
- Consumes: Task 4's JSON.
- Produces: `type JWTProviderView = { label: string; header: string; issuer: string; audience: string; jwksURL: string; emailClaim: string }`; `SignInAdminView.providers: JWTProviderView[]`; `SignInBody` follows.

UI (JWT mode, editable):
- Heading **Providers** with **Add provider** (disabled at 10).
- One row per provider: label, issuer, header, then **Test**, **Edit**, **Remove**. **Remove** is disabled when one provider is left.
- **Add provider** and **Edit** open today's JWT fields (label, header, issuer, audience, JWKS URL, email claim) inline in the row, with **Done** and **Cancel**.
- Below: **Who may sign in (all providers)** with today's domains and emails fields.
- Changes stay in the form until **Save**; the unsaved guard the settings pages use (`useUnsavedGuard`) covers the form.
- **Test** sends `{"mode":"jwt","jwksURL": <that row's URL>}` and shows the result on that row.
- Read-only (config file): the same rows without Edit, Remove or Add, each with its own **Test**.
- No reorder control. The Users page does not change.

- [ ] **Step 1: Write the failing tests:**
  - `shows each provider as a row`: 2 providers in the fixture gives 2 rows with label, issuer, header.
  - `adds a provider and saves the list`: Add, fill fields, Done, Save gives PUT body `providers` has 2 entries in order, no `header` key at the top.
  - `edits and removes a provider`: Edit row 2's audience, Remove row 1, Save gives body has 1 provider with the new audience.
  - `disables add at 10 and remove at 1`.
  - `tests one row`: Test on row 2 gives POST body `jwksURL` equals row 2's; the result shows on row 2 only.
  - `read-only list from the config file`: no Add, Edit or Remove; Test per row.
  - `keeps the list when switching to OIDC and back` (form state only).

- [ ] **Step 2:** No local run (web tests run on CI). Check that `tsc` errors are expected by reading the diff.

- [ ] **Step 3: Implement.**

- [ ] **Step 4:** Push the branch; CI `web` job (typecheck, lint, vitest, build) gives green.

- [ ] **Step 5: Commit** `feat(web): JWT provider list on Integrations`.

---

### Task 6: Docs

**Files:**
- Modify: `docs/concepts/dashboard.md` (Sign-in), `docs/reference/configuration.md`, `docs/reference/limits.md`, `docs/upgrading.md`

- [ ] **Step 1: Write:**
  - `dashboard.md` **Sign-in**: several providers; the shared allowlist; the two-host example (`pergent.teleport.example.com` with Teleport, `pergent.gateway.example.com` with a gateway); a shared header picked by issuer; a session kept by any provider for the same email; what ends a session on save.
  - `configuration.md`: rows for `dashboard.sign_in.providers` and each field (`label`, `header`, `issuer`, `audience`, `jwks_url`, `email_claim`); the flat fields marked "one provider, still read".
  - `limits.md`: "a JWT checked behind up to 10 proxies".
  - `upgrading.md` `## Unreleased`: nothing to change for one provider; how to add a second; a rollback keeps provider 1 and loses providers 2 and up, which come back only after a new save.

- [ ] **Step 2:** the prose slop check on each file gives exit 0.

- [ ] **Step 3: Commit** `docs: several JWT providers`.
