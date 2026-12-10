import { useQuery, type QueryClient } from "@tanstack/react-query";
import { useParams } from "react-router";

import { api, paths, type SkillScope, type TeamPageView } from "./api";
import { useMe } from "./layout/me";

export type { SkillScope };

// skillsKey is the query key of a scope's skill list. A team's keys carry its
// id, so the global and team caches never mix.
export const skillsKey = (scope: SkillScope): unknown[] => (scope.team === undefined ? ["skills"] : ["team-skills", scope.team]);
// skillKey is one skill's key (its versions are under it).
export const skillKey = (scope: SkillScope, name: string): unknown[] =>
  scope.team === undefined ? ["skill", name] : ["team-skill", scope.team, name];
// skillKeyAll is the prefix of every skill of a scope.
export const skillKeyAll = (scope: SkillScope): unknown[] => (scope.team === undefined ? ["skill"] : ["team-skill", scope.team]);
// skillFetchKey is a read of a git source.
export const skillFetchKey = (scope: SkillScope, id: string | undefined): unknown[] =>
  scope.team === undefined ? ["skill-fetch", id] : ["team-skill-fetch", scope.team, id];

// refreshTeamSkillUsers makes the repository pages read again after a write to a
// team's skills: a repository's skill picker lists the owner team's skills.
// The global library has nothing to refresh here.
export const refreshTeamSkillUsers = (client: QueryClient, scope: SkillScope) =>
  scope.team === undefined ? Promise.resolve() : client.invalidateQueries({ queryKey: ["repo"] });

// teamSkillPrefix starts a team skill's name in a repository's skill list.
export const teamSkillPrefix = "team:";
export const isTeamSkill = (name: string) => name.startsWith(teamSkillPrefix);

// teamSkillsWarning is the sentence a repository confirm adds when the
// repository names skills of its owner team (team: entries): a release, a
// removal or a change of owner makes its reviews fail until they are removed.
// "" when it names none, or has no owner team.
export function teamSkillsWarning(skills: string[] | null, team: string | undefined): string {
  const n = skills === null ? 0 : skills.filter(isTeamSkill).length;
  if (n === 0 || team === undefined) return "";
  return ` This repository uses ${n} skills of ${team}: its reviews will fail until they are removed from its list.`;
}

// skillUsersWarning is the sentence a team page confirm adds for the
// repositories the team owns that name its skills ("instance/path"). "" when
// none is named.
export function skillUsersWarning(users: string[]): string {
  if (users.length === 0) return "";
  return ` These repositories this team owns use its skills: ${users.join(", ")}. Their reviews will fail until the skills are removed from their lists.`;
}

// skillPath is the page of one skill in a scope.
export const skillPath = (scope: SkillScope, name: string) => (scope.team === undefined ? paths.skill(name) : paths.teamSkill(scope.team, name));
// skillUpdatesPath is the page that checks one installed skill for updates.
export const skillUpdatesPath = (scope: SkillScope, name: string) =>
  scope.team === undefined ? paths.skillUpdates(name) : paths.teamSkillUpdates(scope.team, name);

// useSkillScope says where the skill page is: a team's (its :id is in the
// route) or the global library. canWrite is whether the session may change
// skills there: an admin for the library; a maintainer of the team or an admin
// for a team (from the team page). home is the skill list.
export function useSkillScope(): { scope: SkillScope; canWrite: boolean; home: string } {
  const me = useMe();
  const params = useParams();
  const team = /^[1-9]\d{0,15}$/.test(params.id ?? "") ? Number(params.id) : undefined;
  const page = useQuery({
    queryKey: ["team", team],
    queryFn: () => api.get<TeamPageView>(paths.apiTeam(team!)),
    enabled: team !== undefined,
  });
  if (team === undefined) return { scope: {}, canWrite: me.admin, home: "/skills" };
  return { scope: { team }, canWrite: page.data !== undefined && page.data.role !== "viewer", home: paths.team(team, "skills") };
}
