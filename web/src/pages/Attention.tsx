import { type AttentionView } from "../api";
import { Pill, type Tone } from "../ui";

const kinds: Record<string, [Tone, string]> = {
  single_approval: ["warn", "Setup"],
  approver_unreachable: ["warn", "Setup"],
  webhook_disabled: ["warn", "Setup"],
  out_of_memory: ["bad", "Failing"],
  clone_failing: ["bad", "Failing"],
  token_expiry: ["draft", "Token"],
  no_skill_coverage: ["warn", "Skills"],
  inputs_over_budget: ["bad", "Failing"],
  no_project_context: ["warn", "Context"],
  callback_failing: ["bad", "Failing"],
};

const everyHour = "Checked again every hour, or when the repository is scanned.";
const fixThenScan = "Fix it on the default branch, then scan.";
const nextReview = "Checked again by the next review.";
const fewerFailures = "Goes away when fewer than 2 reviews fail this way in 7 days.";

// clears says how each kind goes away. A kind not here has no line.
const clears: Record<string, string> = {
  single_approval: everyHour,
  approver_unreachable: everyHour,
  no_skill_coverage: fixThenScan,
  inputs_over_budget: fixThenScan,
  no_project_context: fixThenScan,
  skill_missing: nextReview,
  no_skills: nextReview,
  rules_invalid: nextReview,
  out_of_memory: fewerFailures,
  clone_failing: fewerFailures,
};

// howItClears is the fixed line under a row: when the problem goes away. A
// viewer cannot scan, so the lines that need a scan say who can.
export function howItClears(kind: string, viewer: boolean): string | null {
  const line = clears[kind];
  if (line === undefined) return null;
  return viewer && (line === everyHour || line === fixThenScan) ? `${line} A maintainer or an admin can scan.` : line;
}

// AttentionRows lists a repository's setup problems, on its Setup tab.
export default function AttentionRows({ items, viewer = false }: { items: AttentionView[]; viewer?: boolean }) {
  if (items.length === 0) return <div className="text-muted-foreground border-t px-4 py-6 text-sm">Nothing needs attention.</div>;
  return (
    <>
      {items.map((a) => {
        const [tone, label] = kinds[a.kind] ?? ["warn", "Setup"];
        const clear = howItClears(a.kind, viewer);
        return (
          <div className="flex items-start gap-3 border-t px-4 py-3" key={`${a.instance}/${a.project}/${a.kind}`}>
            <div className="flex min-w-20 shrink-0 pt-0.5">
              <Pill tone={tone}>{label}</Pill>
            </div>
            <div className="min-w-0 grow">
              <div className="truncate text-sm font-medium">{a.project}</div>
              <div className="prose text-muted-foreground mt-0.5 text-sm">{a.message}</div>
              {clear !== null && <div className="text-muted-foreground mt-0.5 text-xs">{clear}</div>}
            </div>
          </div>
        );
      })}
    </>
  );
}
