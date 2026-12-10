import { useMutation, useQueryClient } from "@tanstack/react-query";

import { paths, type MemberRole, type TeamMemberAdd, type TeamPageView } from "../api";
import { useWrite } from "../layout/write";

// MemberChange is one change of a team's members.
export type MemberChange =
  | ({ kind: "add" } & TeamMemberAdd)
  | { kind: "role"; accountId: number; role: MemberRole }
  | { kind: "remove"; accountId: number };

// useMemberWrite makes one change of the team's members through the member
// routes (add by email, change a role, remove), then reads again what it
// moves: the page, the lists of teams and accounts, and the session.
export function useMemberWrite(v: TeamPageView) {
  const client = useQueryClient();
  const write = useWrite();
  return useMutation({
    mutationFn: (change: MemberChange) => {
      switch (change.kind) {
        case "add":
          return write<unknown>("POST", paths.apiTeamMembers(v.team.id), { email: change.email, role: change.role });
        case "role":
          return write<unknown>("PUT", paths.apiTeamMember(v.team.id, change.accountId), { role: change.role });
        case "remove":
          return write<unknown>("DELETE", paths.apiTeamMember(v.team.id, change.accountId));
      }
    },
    onSuccess: () => {
      client.invalidateQueries({ queryKey: ["team", v.team.id] });
      client.invalidateQueries({ queryKey: ["my-teams"] });
      client.invalidateQueries({ queryKey: ["teams"] });
      client.invalidateQueries({ queryKey: ["users"] });
    },
  });
}
