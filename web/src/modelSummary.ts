import type { ChainView } from "./api";
import type { Source } from "./SourceBadge";

// modelHelp is the help line every model card starts with.
export const modelHelp = "Tried in order. If one fails or hits its limit, the next one is used.";

// ownSource is the source a list has when it is the list of its own level:
// the repository's, the team's, or the global one.
export const ownSource = { repo: "repository", team: "team", global: "global" } as const;

// chainSource says where a list in effect comes from, as a badge source. A
// list of the level that shows it is "here": a repository's own list on the
// repository page, a team's own list on the team page, the global list on
// the global page. A team's list seen from a repository names the team, the
// global list seen from below is "global" (which shows no badge), and a scan
// list with none of its own anywhere shows the review models ("review").
export function chainSource(c: ChainView): Source {
  if (c.source === ownSource[c.scope]) return "here";
  switch (c.source) {
    case "team":
      return { team: c.team };
    case "chain":
      return "review";
    default:
      return "global";
  }
}
