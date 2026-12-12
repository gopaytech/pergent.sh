import { Badge } from "@/components/ui/badge";

// Source is where the value in effect comes from: this page's own level
// ("here"), the global level, the config file, a team, or (for a scan list)
// the review models.
export type Source = "here" | "global" | "config" | { team: string } | "review";

function words(source: Source): string {
  if (typeof source === "object") return `team ${source.team}`;
  switch (source) {
    case "here":
      return "custom";
    case "global":
      return "";
    case "config":
      return "config file";
    case "review":
      return "same as review models";
  }
}

// hasBadge says whether a source shows a badge. A value that comes from the
// global level is the normal case, so it shows none.
export const hasBadge = (source: Source) => words(source) !== "";

// SourceBadge is the one badge every settings page uses to say where a value
// comes from, when it is not the global level: "custom" for a value set on
// this page, "config file", the team, or the review models. "badge", "cfg"
// and "source" stay as names the tests read; "cfg" marks every source except
// "here".
export default function SourceBadge({ source }: { source: Source }) {
  if (!hasBadge(source)) return null;
  if (source === "here") {
    return <Badge className="badge source bg-primary/10 text-primary ml-0">{words(source)}</Badge>;
  }
  return (
    <Badge variant="grey" className="badge cfg source ml-0">
      {words(source)}
    </Badge>
  );
}
