# Team skills: design

## Why

A team that wants its own review skills has two ways today, and both are poor:

- **`.pergent/skills/` in each repository.** It needs no admin, but a team with 20 repositories keeps 20
  copies.
- **The global skill library.** One copy, but only admins write it, and every user with a team reads every
  skill in it.

A team skill is a skill in a library that the team's maintainers write, that the team's repositories use,
and that other teams don't see.

## Goals

- A team has its own skills. Its maintainers create, edit, copy, delete and install them; its members read
  them.
- A repository the team owns names a team skill as `team:<name>` in its `skills` list.
- A team installs skills from a repository it owns, or from a public `https` URL.
- Same rules as the global library: versions, the secret check, size limits, no edit of installed skills.

## Non-goals

- No team default skill list. A repository with no list of its own still uses the global default list.
  It can be added later on top of this.
- No use of a team's skills by repositories the team only covers.
- No sharing of a team skill with another team. Copy the text instead.
- No change to repository skills (`.pergent/skills/` and the three detected folders) or to path rules.

## Anti-goals

- **Never a false pass.** A `team:` skill that doesn't resolve fails the run. It never falls back to a
  global skill, another team's skill, or no skill.
- **No leak across teams.** A team never reads, lists, changes or deletes another team's skills, and no
  global query returns a team row.
- **No read past the team's access.** A team's install never reads a repository the team doesn't own, even
  though the review bot can reach it.
- **No silent change.** Creating a team skill never changes what a repository already reviews with.

## Decisions

| Question | Decision |
| --- | --- |
| Which repositories use a team's skills | Only the repositories the team **owns**: `Store.OwnerTeam` (owner tick on the repository's own entry, else on its instance entry). A repository has at most one owner, so a name resolves to one team. |
| How a repository names one | A fixed prefix, `team:security-go`, resolved against the current owner team. The team's name is not in it, so a rename breaks nothing. `lint` and `team:lint` are different skills. |
| Install from git | Allowed from a repository the team owns on pergent.sh, or a public `https` URL. |
| Storage | New tables `team_skills` and `team_skill_versions`, keyed by `(team_id, name)`. `skill_fetches` gets a `team_id` column. |
| A repository names both `x` and `team:x` | Refused (400). A review knows a skill by its name, in runs, usage, results and dismissals. |

## Approaches (storage)

| | Approach | Trade-off |
| --- | --- | --- |
| | `team_id` column on `library_skills` and `library_skill_versions` | One table, but it drops the `name` primary key. pergent.sh's rule is that the previous release must still work on the migrated database, and the previous release reads `library_skills` with no filter: after a rollback it lists and edits team skills as global ones. That is a leak across teams. |
| **Chosen** | Separate `team_skills` and `team_skill_versions` tables | Nothing is dropped; the previous release never sees a team row. The store functions take a scope and pick the table, so save, versions, install and update stay one code path. |
| | Team skills are only a git source the team points at | No editor, no versions; a review depends on a live read of that repository |

`skill_fetches` gets a nullable `team_id` instead of its own table: the Job posts its result by fetch id, and
on the previous release only the person who started a read can see it, behind an admin route.

## Schema (migration `0060`)

| Table | Columns |
| --- | --- |
| `team_skills` | `team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE`, then the columns of `library_skills`. Primary key `(team_id, name)`. |
| `team_skill_versions` | `team_id bigint NOT NULL REFERENCES teams(id) ON DELETE CASCADE`, then the columns of `library_skill_versions`. Primary key `(team_id, name, version)`, so each team numbers its own versions. No key to `team_skills`: a version outlives a skill delete, as in the library. |
| `skill_fetches` | Add `team_id bigint NULL REFERENCES teams(id) ON DELETE CASCADE`. A team's read belongs to that team: another team, or the global install, can't install from it. |

A team delete removes its skills, versions and reads through the foreign keys.

Every function in `internal/store/library.go` and `internal/store/skillfetch.go` takes a scope,
`store.SkillScope` (`Team == 0` is the global library). No function lists across scopes.

## How a review resolves team skills

Step 1 of "How a review picks its skills" (`docs/concepts/skills.md`) changes:

- A plain name is looked up in the global library, as today.
- A `team:` name is looked up in the skills of `Store.OwnerTeam(instance, project)`. The owner and the team's
  skills are read once when the review starts, together with the global library, so a review gets one
  consistent set.
- The merge order by name stays: `.pergent/skills`, `.agents/skills`, `.claude/skills`, `.github/skills`,
  then the library. A repository skill `security-go` replaces `team:security-go`, as it replaces a global
  `security-go`.
- Inside the review a team skill is known by its plain name, as a library skill is: the Job, results, usage,
  skill results and dismissals are unchanged. A repository can't name both `x` and `team:x` (400 on save;
  the run fails with the same text if it ever happens). `runs.skill_sources` records `team` for it and
  `runs.skill_versions` its version. The run page shows `team v3`.
- An incremental review compares sources as well as versions, so a move from `lint` to `team:lint` at the
  same version number is a change.

A team skill's name follows the global pattern, `[A-Za-z0-9][A-Za-z0-9._-]*`, and is stored without the
prefix. The prefix exists only in a repository's `skills` list. The global default list and a config file's
`skills` refuse `team:` entries (no owner to resolve against).

## Routes

Session routes, checked with `teamFor`: 404 for a person not on the team, 403 on a write for a viewer of the
team or a maintainer of another team. An admin may do everything.

| Route | Who |
| --- | --- |
| `GET /api/teams/{id}/skills`, `GET /api/teams/{id}/skills/{name}` (with versions), `GET .../skills/{name}/versions/{v}` | members, admins |
| `POST /api/teams/{id}/skills`, `PUT .../skills/{name}`, `DELETE .../skills/{name}` | maintainers, admins |
| `POST .../skills/{name}/copy` (inside the team) | maintainers, admins |
| `POST /api/teams/{id}/library-skills/{name}/copy`: copy a global skill into the team, under a new name | maintainers, admins |
| `POST /api/teams/{id}/skill-fetches`, `GET .../skill-fetches/{fid}`, `POST .../{fid}/install`, `POST .../{fid}/update` | maintainers, admins |

The handlers are the global ones with a team scope, so they keep: the 409 when another person saved since
you opened, `the skill contains a secret pergent.sh holds`, 128 KiB per skill, the frontmatter check,
`an installed skill can't be edited; copy it`, and at most 200 skills per team.

**Install source check.** The source is a repository whose `OwnerTeam` is this team, or a public `https`
URL. Anything else is 403 `a team installs only from repositories it owns, or a public URL`. It is checked
when the read starts and again on **Install** and **Update**. URL reads use the existing skill fetch Job. A
team has at most 2 reads running at once (429 `this team has 2 skill reads running: try again when one is
done`); the pod's own limit of 2 running reads still holds for all reads. Team maintainers can now start URL
reads, so `jobEgress.cidrs` limits them too.

**Delete in use.** 409 while a repository the team owns names `team:<name>`, listing those repositories.

**Audit.** The existing actions (`skill_created`, `skill_updated`, `skill_copied`, `skill_deleted`,
`skill_installed`, `skill_source_updated`) with `team=<name>` in the detail.

## Repository settings

- **Settings → Skills** lists the global skills and the owner team's skills, the latter as `team:<name>`.
  The repository detail carries the owner team's skill names, versions and sizes (no text), so everyone who
  can read the repository sees the `team:` entries, and the picker can count their size.
- Only a maintainer of the owner team, or an admin, adds or removes `team:` entries. Others see them
  read-only. The server checks it: a `PUT .../settings` or `POST .../settings/reset` that changes `team:`
  entries is 403 `only maintainers of the owner team and admins can do this` for anyone else.
- With **no owner team**, the `team:` entries can't resolve, so anyone who may edit the settings may remove
  them (a switch turns off, not on). Adding one is 400 `skill "team:x" needs an owner team: this repository
  has none`, for everyone.
- A save checks and locks only the `team:` entries it adds. One the row holds already is not checked again,
  so after a release, an owner move or a team delete the rest of the settings can still be saved, and a paused
  repository can still be switched on. A review resolves the list again and fails on such an entry.
- The **Skills & instructions** view shows a team skill's text only to admins and members (any role) of the
  owner team. Other readers of the repository get the name and version with the text empty. Every owner
  change clears the view's 5-minute cache.
- The 900 KiB budget counts team skills. The picker's running total includes them.

## Team page

A **Skills** tab next to **Models**: the list, **New skill**, **Copy from library**, **Install from git** and
**Check for updates**. It reuses the existing skill pages (`Skills`, `SkillEditor`, `SkillInstall`,
`SkillUpdates`) with a team scope. A viewer sees it read-only.

## Errors

| Case | What happens |
| --- | --- |
| A repository names `team:x` and has no owner | The run fails: `skill "team:x" needs an owner team: this repository has none`. "Needs attention" lists it. |
| The owner team has no skill `x` (after an owner change, a release, a delete, a team delete) | The run fails: `skill "team:x" is not in the owner team's skills`. "Needs attention" lists it. |
| Release, remove, or an admin clearing the owner tick, on a repository that names `team:` skills | The confirmation says `this repository uses N skills of <team>: its reviews will fail until they are removed from its list`. The action is allowed. |
| Team delete | The confirmation lists the repositories the team owns that name its skills. The team's skills and versions are deleted. |
| A team install whose repository the team lost after the read started | **Install** or **Update** is 403. Nothing is saved. |
| A `team:` entry in the global default list or in a config `skills` list | 400; a startup error in the config. |
| A `team:` entry in the switch-on request | 400. Team skills are added in Settings once the repository is on and has an owner. |
| A repository list with both `x` and `team:x` | 400 `skill "x" and "team:x" can't both be on: a review knows a skill by its name`. |
| The same name globally and in a team | Allowed. They are different skills. |
| The named library skills, global and team, come to over 900 KiB | 400, as today; the message counts both. |

## Docs

- `docs/concepts/skills.md`: a **Team skills** section, and step 1 of how a review picks its skills.
- `docs/concepts/roles.md`: the new rows. `docs/reference/http-routes.md`: the new routes.
- `docs/upgrading.md`: a note for the next version (2 new tables and a nullable column; a rollback keeps working
  and ignores team skills).

## Tests

Go:

- **Store.** For each function in `library.go` and `skillfetch.go`: team A never sees, changes or deletes
  team B's skills, versions or reads; a global query never returns a team row. This is the main guard
  against a leak.
- **Migration.** Existing global skills keep their names and versions; a team and the library can hold the
  same name; a team delete removes its skills, versions and reads.
- **Resolution.** Through a repository-level owner and an instance-level owner; fails with no owner and
  with no skill, never falls back; `.pergent/skills` still wins; `skill_versions` records `team:` names.
- **Handlers.** A viewer is 403 on writes, a person not on the team is 404; a maintainer of a team that only
  covers the repository is 403 when changing `team:` entries; an install from a repository the team doesn't
  own is 403, at the start and on update; delete while in use is 409; the global default list and the config
  refuse `team:`.

Vitest: the team **Skills** tab as a maintainer and as a viewer; the repository skill picker with `team:`
entries read-only for a maintainer of a covering team.

Full test runs are in CI only. Locally, run the named `-run` tests and the named Vitest files.

## Delivery

After the member-management change ([2026-12-09-team-members-design.md](2026-12-09-team-members-design.md)),
as its own PR.
