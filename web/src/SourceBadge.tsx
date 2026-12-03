import { Badge } from "@/components/ui/badge";

// Source is where the value in effect comes from: this page's own level
// ("here"), the global level, the config file, a team, or (for a scan list)
// the review models.
export type Source = "here" | "global" | "config" | { team: string } | "review";

function words(source: Source): string {
  if (typeof source === "object") return `team ${source.team}`;
  switch (source) {
    case "here":
      return "set here";
    case "global":
      return "global";
    case "config":
      return "config file";
    case "review":
      return "same as review models";
  }
}

// SourceBadge is the one badge every settings page uses to say where a value
// comes from. "badge", "cfg" and "source" stay as names the tests read; "cfg"
// marks every source except "here".
export default function SourceBadge({ source }: { source: Source }) {
  if (source === "here") {
    return <Badge className="badge source bg-primary/10 text-primary ml-0">{words(source)}</Badge>;
  }
  return (
    <Badge variant="grey" className="badge cfg source ml-0">
      {words(source)}
    </Badge>
  );
}
