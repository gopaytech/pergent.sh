import type { ChainView } from "./api";

// modelHelp is the help line every model card starts with.
export const modelHelp = "Tried in order. If one fails or hits its limit, the next one is used.";

// modelNames is a list's folded summary: its entry names in order joined by
// an arrow, "No models" when it is empty, and "" while it is still loading.
export function modelNames(c: ChainView | undefined): string {
  if (!c) return "";
  if (c.entries.length === 0) return "No models";
  return c.entries.map((e) => e.name).join(" → ");
}

// sourceBadge says where a list in effect comes from.
export function sourceBadge(c: ChainView): string {
  switch (c.source) {
    case "repository":
      return "overridden here";
    case "team":
      return `team ${c.team}`;
    case "global":
      return "default";
    case "chain":
      return "same as review models";
  }
}
