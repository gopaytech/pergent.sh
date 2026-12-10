import { useQuery } from "@tanstack/react-query";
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
