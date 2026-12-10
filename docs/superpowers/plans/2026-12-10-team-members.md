# Maintainers Manage Team Members Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A team's maintainers add (by email), re-role and remove their own team's members, without an admin.

**Architecture:** Three new per-member session routes under `/api/teams/{id}/members`, guarded by the existing
`teamFor(..., RoleMaintainer)`. Each change runs one `Store.UpdateTeam` transaction and is audited with the
existing `teamChanges` detail. A maintainer's invite is checked against the live sign-in allowlist and never
sets `Added`. The Members tab moves to these routes for everyone.

**Tech Stack:** Go 1.24 (`net/http` mux, pgx), React 18 + TanStack Query, Vitest, `openapi.yaml`.

**Spec:** `docs/superpowers/specs/2026-12-09-team-members-design.md`

## Global Constraints

- Error texts, exact: `this person is on the team already` (409), `this email may not sign in: ask an admin` (403),
  `the team needs a maintainer` (409), `members must be accounts that sign in with SSO` (400, existing `msgMembers`),
  `that is not an email address` (400, existing `msgBadEmail`), `a member's role must be "viewer" or "maintainer"`
  (400, existing `msgBadMemberRole`).
- Access, exact: a person not on the team 404; a viewer of the team or a maintainer of another team 403 on every
  write (`teamFor` already answers this); an admin may do everything.
- Only an admin's invite sets `Added`. A maintainer's invite is an SSO account with `added = false`.
- A maintainer never gets a list of accounts. `GET /api/users` stays admin-only.
- The last-maintainer rule binds non-admins only.
- Audit: `team_updated` with the `teamChanges` detail (`Payments: +bob@example.com:viewer`); an invite also
  writes `user_added` with the new account's username.
- Public repo: no internal names, no emails other than `@example.com` / `.test`, no local paths, in code,
  tests, docs or commits.
- Full test runs are CI only. Locally run only the named `go test -run` tests and named Vitest files. DB tests
  skip without `PERGENT_SH_TEST_DATABASE_URL`; do not start a container for them.
- Commits use the repository's existing `feat:` / `docs:` / `test:` style.

## Review Focus

1. **Email case and spacing.** `  Bob@Example.COM ` must find the account `bob@example.com` and must match the
   allowlist domain `example.com`. Test in Task 1 (`mayInvite`) and Task 2 (add of an existing account).
2. **Google domain rule.** With Google as issuer, sign-in also needs the `hd` claim. The invite check has no token,
   so it matches the lists only; the sign-in still checks `hd`. Test in Task 1.
3. **No sign-in mode set.** With no OIDC/JWT sign-in in force, a maintainer can't invite anyone (an invite could
   never sign in). Test in Task 1.
4. **Self-removal by a maintainer** when another maintainer remains is allowed and answers 200; the next request
   by that person to the team is 404. Test in Task 2.
5. **Two adds of the same new email at once** must not make two accounts or fail with 500. `upsertSSO` already
   retries the fold; the invite uses it. Test in Task 1 (store: inviting twice returns the same account).

---

### Task 1: The invite check and the invite store write

**Files:**
- Modify: `internal/dashboard/signin.go` (add `mayInvite` next to `allowed`, line ~64)
- Modify: `internal/store/accounts.go` (add `InviteSSOAccount` next to `AddSSOAccount`, line ~221)
- Test: `internal/dashboard/signin_test.go`, `internal/store/accounts_test.go`

**Interfaces:**
- Produces: `func (s signIn) mayInvite(email string) bool`
- Produces: `func (s *Store) InviteSSOAccount(ctx context.Context, email string, at time.Time) (Account, error)`

- [ ] **Step 1: Write the failing tests**

`TestMayInvite` (table, no DB) in `signin_test.go`. `s := signIn{mode: config.SignInOIDC, domains: []string{"example.com"}, emails: []string{"guest@outside.test"}}`:

| email | want |
| --- | --- |
| `bob@example.com` | true |
| `Bob@Example.COM` | true |
| `guest@outside.test` | true |
| `eve@evil.test` | false |
| `bob@sub.example.com` | false |
| `not-an-email` | false |
| `bob@example.com` with `s.issuer = googleIssuer` | true (no `hd` here; sign-in checks it) |
| `bob@example.com` with `s.mode = ""` | false |
| `bob@example.com` with both lists empty | false |

`TestInviteSSOAccount` in `store/accounts_test.go`: inviting `Carol@Example.com` returns an account with
`Kind == AccountSSO`, `Email == "carol@example.com"`, `Added == false`, `LastSignInAt == nil`, `Role == RoleUser`;
inviting it again returns the same `ID` and still `Added == false`; inviting an email an admin added keeps
`Added == true`; `not-an-email` is an error.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/dashboard -run 'TestMayInvite$' && go test ./internal/store -run 'TestInviteSSOAccount$'`
Expected: FAIL, `s.mayInvite undefined` / `InviteSSOAccount undefined` (the store test skips without a DB).

- [ ] **Step 3: Implement**

`mayInvite`: false when `s.mode == ""`; otherwise `s.allowed(email, nil, false)` without the Google `hd` branch.
Factor the list match out of `allowed` into `func (s signIn) onLists(email string) bool` and call it from both,
so the two can't drift. `InviteSSOAccount`: `upsertSSO` with
`INSERT INTO accounts (kind, username, email, created_at) VALUES ('sso', $1, $1, $2) ON CONFLICT (email) DO UPDATE SET email = accounts.email RETURNING ...`
(a no-op update, so an existing row comes back unchanged).

- [ ] **Step 4: Run them to see them pass**

Same command. Expected: PASS (store test PASS in CI; SKIP locally without a DB).

- [ ] **Step 5: Commit**

`git commit -m "feat(teams): allowlist check and store write for a maintainer's invite"`

---

### Task 2: The member routes

**Files:**
- Create: `internal/dashboard/api_team_members.go`
- Modify: `internal/dashboard/api_team_models.go` (`teamAPIRoutes`: register 3 routes)
- Modify: `openapi.yaml` (3 operations under tag `Organization`, request schemas `TeamMemberAdd`, `TeamMemberRole`)
- Modify: `docs/reference/http-routes.md` (one row for the 3 routes, next to `GET /api/teams/{id}`)
- Modify: `docs/concepts/roles.md` (team members move out of **Admin only**; a row in "What a repository's settings let each role do" style table for the member routes)
- Test: `internal/dashboard/api_team_members_test.go`

**Interfaces:**
- Consumes: `signIn.mayInvite`, `Store.InviteSSOAccount` (Task 1); `teamFor`, `teamChanges`, `accountsByID`,
  `Store.UpdateTeam`, `Store.SSOAccountByEmail`, `Store.AddSSOAccount` (existing).
- Produces:
  - `POST /api/teams/{id}/members` body `{"email": string, "role": "viewer"|"maintainer"|""}` → 201, `[]TeamMemberView`
  - `PUT /api/teams/{id}/members/{accountId}` body `{"role": ...}` → 200, `[]TeamMemberView`
  - `DELETE /api/teams/{id}/members/{accountId}` → 200, `[]TeamMemberView`
  - The answer's `email` is filled for every member (the caller is a maintainer or an admin).
  - `func (d *Dashboard) changeMembers(ctx context.Context, se Session, teamID int64, apply func(*store.Team) error) (store.Team, error)`:
    one `UpdateTeam`, then the `team_updated` audit with `teamChanges`. `errNeedsMaintainer`, `errMemberThere`,
    `errNotMember` are sentinel errors `apply` returns; the handlers map them to 409 / 409 / 404.

- [ ] **Step 1: Write the failing tests**

Add `newTeamsEnvWith(t, mutate func(*config.Config))` in `api_team_models_test.go` (and make `newTeamsEnv` call it
with `nil`). The members tests use it with
`c.Dashboard.SignIn = config.SignIn{Mode: config.SignInOIDC, AllowedDomains: []string{"example.com"}}`.
Every account the teams env makes is `@example.com`; use `@outside.test` for an email the allowlist refuses.

| Test | Asserts |
| --- | --- |
| `TestTeamMembersAccess` | POST/PUT/DELETE as viewer 403, as other maintainer 403, as other viewer 404, unknown team 404, missing CSRF 403 |
| `TestTeamMemberAddExisting` | maintainer adds `  Bob@Example.COM ` (an `e.sso` account) → 201, bob is a viewer; again → 409 `this person is on the team already`; `team_updated` detail `Payments: +bob@example.com:viewer` |
| `TestTeamMemberInviteByMaintainer` | `new@example.com`, role `maintainer` → 201; the account has `Added == false`, `LastSignInAt == nil`; audits `user_added` and `team_updated` |
| `TestTeamMemberInviteRefused` | maintainer, `eve@outside.test` → 403 `this email may not sign in: ask an admin`; no account made (`SSOAccountByEmail` not found); no audit entry. Same with `SignIn.Mode` unset → 403 |
| `TestTeamMemberInviteByAdmin` | admin, `eve@outside.test` → 201; account `Added == true` |
| `TestTeamMemberBadBody` | `{"email":"x"}` → 400 `that is not an email address`; role `owner` → 400 `msgBadMemberRole`; unknown field → 400 |
| `TestTeamMemberRole` | maintainer makes the viewer a maintainer → 200; PUT of an account not on the team → 404 |
| `TestTeamMemberRemove` | maintainer removes the viewer → 200; DELETE of an account not on the team → 404 |
| `TestTeamLastMaintainer` | sole maintainer demotes self → 409 `the team needs a maintainer`; removes self → 409; nothing changed; admin demotes/removes that maintainer → 200 |
| `TestTeamMaintainerLeaves` | with a second maintainer added, the first removes self → 200; then `GET /api/teams/{id}` as them → 404 |

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/dashboard -run 'TestTeamMember|TestTeamLastMaintainer|TestTeamMaintainerLeaves'`
Expected: FAIL (404 for the unregistered routes), or SKIP locally without a DB.

- [ ] **Step 3: Implement the handlers in `api_team_members.go`**

`addTeamMember` order: `teamFor(w, r, RoleMaintainer)` → `decodeStrict` → `NormalizeEmail` → role (empty is viewer)
→ `SSOAccountByEmail`. Not found: admin → `AddSSOAccount`; maintainer → `signInSettings` then `mayInvite`, refused
→ 403 before anything is written, allowed → `InviteSSOAccount`; then audit `user_added`. Then `changeMembers`
appending the member (`errMemberThere` if present). `setTeamMemberRole` / `removeTeamMember` parse `{accountId}`
like `pathID` (bad → 404) and use `changeMembers`.

Ruling: the spec's "a local password account has this email" row can't happen. `accounts_email_only_sso` (migration
0028) keeps `email` NULL for every non-SSO account, so `SSOAccountByEmail` and the invite only ever meet SSO accounts.
No code or test for that row. The last-maintainer check is inside `apply`: when
`!se.Admin` and no member of the result has `RoleMaintainer`, return `errNeedsMaintainer`.

- [ ] **Step 4: Register the routes, update `openapi.yaml`, `http-routes.md` and `roles.md`**

Run: `go test ./internal/dashboard -run 'TestTeamMember|TestTeamLastMaintainer|TestTeamMaintainerLeaves|TestOpenAPI'`
Expected: PASS (`TestOpenAPIRoutesMatchCode` and `TestOpenAPISchemasMatchGoTypes` run without a DB).

- [ ] **Step 5: Commit**

`git commit -m "feat(teams): maintainers add, re-role and remove their team's members"`

---

### Task 3: The team page tells the UI who manages members

**Files:**
- Modify: `internal/dashboard/view.go` (`TeamPageView`: add `CanManageMembers bool \`json:"canManageMembers"\``)
- Modify: `internal/dashboard/api_team_models.go` (`teamPage`: set it; fill `Email` for it, not only for an admin)
- Modify: `openapi.yaml` (`TeamPageView` schema), `docs/reference/http-routes.md` (the `GET /api/teams/{id}` row)
- Test: `internal/dashboard/api_team_models_test.go` (`TestTeamPage`)

**Interfaces:**
- Produces: `TeamPageView.canManageMembers` (JSON) = admin, or maintainer of the team. `canEdit` stays admin-only.

- [ ] **Step 1: Extend `TestTeamPage`**: admin → `CanEdit` and `CanManageMembers` true, emails set; maintainer →
  `CanEdit` false, `CanManageMembers` true, emails set; viewer → both false, every `Email == ""`.
- [ ] **Step 2: Run** `go test ./internal/dashboard -run 'TestTeamPage$|TestOpenAPI'`. Expected: FAIL (no field).
- [ ] **Step 3: Implement** in `teamPage`: `manage := se.Admin || role >= RoleMaintainer`.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "feat(teams): team page says whether the session manages members"`

---

### Task 4: The Members tab uses the member routes

**Files:**
- Modify: `web/src/api.ts` (`TeamPageView.canManageMembers: boolean`; `TeamMemberAdd = { email: string; role: MemberRole }`; `paths.apiTeamMembers(id)`, `paths.apiTeamMember(id, accountId)`)
- Create: `web/src/pages/teamMembersWrite.ts` (`useMemberWrite`)
- Modify: `web/src/pages/TeamMembers.tsx`
- Modify: `web/src/test/fixtures.ts` (every `TeamPageView` fixture gets `canManageMembers`: `false` where `canEdit` is `false`, `true` where it is `true`)
- Modify: `docs/concepts/dashboard.md` (Members tab: maintainers add by email, change roles, remove)
- Test: `web/src/pages/TeamMembers.test.tsx`

**Interfaces:**
- Consumes: the 3 routes (Task 2), `canManageMembers` (Task 3).
- Produces: `useMemberWrite(view: TeamPageView)` → a mutation taking
  `{ kind: "add"; email: string; role: MemberRole } | { kind: "role"; accountId: number; role: MemberRole } | { kind: "remove"; accountId: number }`,
  which on success invalidates `["team", id]`, `["my-teams"]`, `["teams"]`, `["users"]`.

- [ ] **Step 1: Write the failing tests** (add to `TeamMembers.test.tsx`; keep the existing ones, updated to the new routes)

| Test | Asserts |
| --- | --- |
| `a maintainer adds by email, with a role, and no account list is read` | `canManageMembers: true, canEdit: false`; types `bob@example.com`, picks `maintainer`, submits → one `POST /api/teams/2/members` with `{"email":"bob@example.com","role":"maintainer"}`; no `GET /api/users`; no **Add member** search button |
| `a maintainer changes a role and removes a member` | role select → `PUT /api/teams/2/members/11` `{"role":"maintainer"}`; Remove (confirm yes) → `DELETE /api/teams/2/members/11`; no `PUT /api/teams/2` |
| `the server's refusal is shown` | POST answers 403 `this email may not sign in: ask an admin` → that text is on screen and the box keeps the email |
| `an admin's search adds through the member route` | admin, search `ana`, **Add** → `POST /api/teams/2/members` `{"email":"ana@example.com","role":"viewer"}` |
| `a viewer sees no controls` | existing test, still passes |

- [ ] **Step 2: Run** `cd web && npx vitest run src/pages/TeamMembers.test.tsx`. Expected: FAIL.
- [ ] **Step 3: Implement.** Gate the role select, Remove and **Add by email** on `view.canManageMembers`; keep
  **Add member** (the search) on `view.canEdit`. **Add by email** gets a role select (viewer first) and posts
  through `useMemberWrite`; drop its 409-then-lookup path (the server now answers 409 only for "already on the
  team", shown as the error). The tab no longer calls `useTeamSave`.
- [ ] **Step 4: Run** the same command, plus `npm run typecheck`. Expected: PASS, no type errors.
- [ ] **Step 5: Commit** `git commit -m "feat(web): maintainers manage members on the team page"`

---

### Task 5: Upgrade note and the scan

**Files:**
- Modify: `docs/upgrading.md` (next version: maintainers manage their team's members; invites by maintainers
  only for emails the allowlist accepts; no config change)

- [ ] **Step 1: Write the note.**
- [ ] **Step 2: Run the private-name scan** (from the developer memory) on the branch and on
  `git diff --name-only origin/main`. Expected: no output.
- [ ] **Step 3: Commit** `git commit -m "docs: upgrade note for maintainer-managed members"`
