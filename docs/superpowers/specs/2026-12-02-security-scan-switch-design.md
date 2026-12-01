# Security scan switch: design

## Why

A security scan uses many tokens: one category can take more than 100 million. An admin needs a fast way
to stop new scans for the whole of pergent.sh, with no redeploy, and switch them back on later.

## Goals

- A switch on the admin **Settings** page turns security scans on or off for every repository.
- While it is off, **Start scan** is refused with the message
  `Security scans are disabled. Ask your administrator to enable them.`
- The Security tab, the scan lists, findings, SARIF download and Cancel stay as they are.
- Turning it off fails the queued scans. Running scans finish, and their findings are kept.

## Non-goals

- No switch per repository or per team. The team token limits already do that.
- No change to how scan findings are used in MR reviews. That costs no scan tokens.
- No change to each repository's scan settings (max steps, timeout).

## Anti-goals

- An upgrade must never turn scans off. A missing value means on.
- A scan must never start while the switch is off, even when it was queued as the switch turned off.

## Approaches

| | Approach | Trade-off |
|---|---|---|
| **A (picked)** | A switch on the Settings page, stored in `repo_defaults` | Takes effect on save, audited, reuses the existing Start scan off path |
| B | A Helm value `security.enabled` | Simpler, but each change needs a redeploy |
| C | Set the team token limit for scans to 0 | No code, but the wrong message ("limit used up") and one change per team |

A was picked because the reason for the switch is to stop token spend fast, from the dashboard.

## Design

### Storage

A migration adds `repo_defaults.security_scans_enabled boolean`. NULL means on. The store gets a read
(`SecurityScansEnabled`) and a write (`PutSecurityScansEnabled`) of this column.

### API

- `GET /api/admin/security-scans` returns `{"enabled": bool}`.
- `PUT /api/admin/security-scans` with `{"enabled": bool}` saves it.
- Both are admin routes (`adminRoute`), like the comment footer.
- A change is audited as `security_scans_enabled` or `security_scans_disabled`. Saving the same value
  writes no audit entry.
- A `PUT` that turns the switch off also fails every queued scan, in the same transaction, with the
  message as its reason. The audit detail says how many queued scans failed.

### The refusal

- A new error `security.ErrDisabled` holds the message.
- `Engine.StartOff()` becomes `StartOff(ctx) (string, error)`. It reads the switch first and returns the
  message when it is off, then the existing scan network check (`security.ErrOff`).
- `RequestSecurityScan` returns `security.ErrDisabled` while the switch is off, before any other check
  except the scope check. The dashboard answers 409 with the message, like `ErrOff`.
- The Security tab and the Start scan page already show `startOff` and turn the button off, so they
  need no new code.

### Guard at launch

`startSecurityScan` reads the switch and fails a claimed scan with the message while it is off. This
covers a scan that was queued while the switch was turning off.

### Settings page

A new card between the comment footer and Models:

```
Security scans                                    [ on ]
Let maintainers and admins start security scans.
Turning this off fails the queued scans; running scans finish.
                                                  [Save]
```

It uses the page's existing `Switch` and save bar. An admin's own Start scan is refused too; the admin
switches scans on to scan.

## Tests

- store: the switch is read and written, and NULL reads as on.
- store: turning off fails the queued scans and leaves the running ones.
- dashboard: the route is admin only; Start scan answers 409 with the message; `GET .../security` has
  the message in `startOff` and `canStart` false; the audit entry is written once.
- engine: a claimed scan fails with the message while the switch is off.
- web: the Settings card shows the state, can be switched and saved.

## Docs

`docs/concepts/security-scan.md` (how to switch scans off) and an `## Unreleased` note in
`docs/upgrading.md` (one migration, scans stay on after the upgrade).

## Left to the builder

- Names of the Go functions, the view type and the test names.
- The exact store query that fails the queued scans.
