# Maintainers manage their team's members: design

## Why

Only an admin can add, change or remove a team's members today. The one write route, `PUT /api/teams/{id}`,
is admin-only and saves the name, the members and the repositories in one body. A team that wants a new
member waits for an admin, even though its maintainers already manage its models, limits and review models.

## Goals

- A maintainer adds people to their own team, changes any member's role, and removes any member, other
  maintainers too.
- A maintainer adds by email. An existing SSO account is added. An email with no account is invited, but
  only when the sign-in allowlist already lets it in.
- The team always keeps at least one maintainer when a maintainer makes the change.

## Non-goals

- No search over all accounts for maintainers. Admins keep theirs.
- No change to who creates, renames or deletes a team, or sets its repositories and owner ticks. That stays
  admin-only on `PUT /api/teams/{id}`.
- No change to the Users page or to the waiting list. A person on no team still goes to an admin, unless a
  maintainer knows their email.

## Anti-goals

- A maintainer must never let in an email the allowlist does not allow. Only an admin's invite sets
  `Added`.
- A maintainer must never learn the user directory: who exists, their usernames and emails, on other teams.
- Two maintainers editing at the same time must never undo each other's change.

## Approaches

| | Approach | Trade-off |
| --- | --- | --- |
| **Chosen** | Per-member routes; maintainers add by email | No user directory for maintainers; one change per call, so no lost update |
| | The same routes plus a search over all accounts | Easier to use, but every maintainer sees every user's name and email |
| | Open `PUT /api/teams/{id}` to maintainers for `members` only | Least code, but a whole-list save can undo another maintainer's change, and needs field guards |

## Routes

All three are session routes that check the team with `teamFor(..., RoleMaintainer)`, as the team models
routes do: 404 for a person not on the team, 403 for a viewer or a maintainer of another team. An admin
may do everything.

| Route | Body | Does |
| --- | --- | --- |
| `POST /api/teams/{id}/members` | `{"email": ..., "role": "viewer" or "maintainer"}` (role empty is viewer) | Adds or invites |
| `PUT /api/teams/{id}/members/{accountId}` | `{"role": ...}` (role required; empty is 400) | Changes a member's role |
| `DELETE /api/teams/{id}/members/{accountId}` | none | Removes a member |

Each answers the team's members as the Members tab reads them.

## Add by email

The email is normalised with `store.NormalizeEmail`.

| Case | Admin | Maintainer |
| --- | --- | --- |
| An SSO account has this email | Added | Added |
| A local password account has this email | 400 `members must be accounts that sign in with SSO` | same |
| Already a member of this team | 409 `this person is on the team already` | same |
| No account; the allowlist lets the email in | Invited with `Added` set (as `POST /api/admin/users`) | Invited **without** `Added` |
| No account; the allowlist does not | Invited with `Added` set | 403 `this email may not sign in: ask an admin` |
| The allowlist is empty | as above | Only existing accounts can be added |

"The allowlist" is the live sign-in setting: `allowed_domains` and `allowed_emails`, from the config file or
from **Sign-in** in the admin area, whichever is in force. It is matched the same way sign-in matches it.

An invite by a maintainer is an SSO account with no sign-in yet, as an admin's invite is, but without
`Added`. If an admin later makes the allowlist stricter, that person can't sign in, which is the point.

## Rules

| Rule | What happens |
| --- | --- |
| Last maintainer | A change by a non-admin that leaves the team with no maintainer is 409 `the team needs a maintainer`. Only a maintainer's own demote or remove can do that. An admin has no such limit. |
| One change, one transaction | Each route changes one member inside `Store.UpdateTeam`, so concurrent changes don't overwrite each other. |
| Unknown member | `PUT` or `DELETE` of an account not on the team is 404. |
| Session | The role is read on every request, so a removed member loses access on their next one. |
| Audit | `team_updated` with the same detail as today (`alice: +bob:viewer`, `-bob`, `bob:maintainer`). An invite also writes `user_added`, as an admin's does. |

## UI

The team page's **Members** tab ([TeamMembers.tsx](../../../web/src/pages/TeamMembers.tsx)):

- `TeamPageView` gets `canManageMembers`: an admin, or a maintainer of the team. `canEdit` stays admin-only
  (name and repositories).
- With `canManageMembers`: the role select, **Remove**, and **Add by email** (email and role). The tab uses
  the new routes, for admins too.
- An admin also keeps **Add member**, the search over existing accounts.
- A maintainer sees members' emails, as an admin does on this tab: they are the team's own members.

## Docs

- `docs/concepts/roles.md`: members move out of **Admin only**; a new row in the settings table.
- `docs/reference/http-routes.md`: the 3 routes.
- `docs/concepts/dashboard.md`: the Members tab for maintainers.

## Tests

Go handler tests:

- each row of the add table, for an admin and for a maintainer
- the last-maintainer rule (self demote, self remove; an admin may)
- a viewer is 403, a person not on the team is 404, a maintainer of another team is 403
- `PUT` and `DELETE` of an account not on the team is 404
- the audit entries

Vitest: `TeamMembers` as a maintainer (Add by email, no search) and as a viewer (read-only).

Full test runs are in CI only. Locally, run the named `-run` tests and the named Vitest files.
