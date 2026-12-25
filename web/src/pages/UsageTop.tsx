import type { ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { cn } from "@/lib/utils";

import type { UsageDayView, UsageTokensView } from "../api";
import { count } from "../ui";
import { type Kind, KINDS, shareText, sumKinds } from "../usageKinds";
import { UsageChart } from "./UsageChart";
import { cachedPercent, reviewsText, skillRunsText, TestsLine } from "./usageParts";

// UsageTop is the top of the 3 Usage pages: the Totals card (the total of the
// kinds that are on, the reviews, children such as the split by key, a line
// for the Tests of knowledge sources, a button for each token kind and the
// unknown line), then the daily chart. tests is a part of tokens, for a page
// whose tokens can hold such Tests.
export function UsageTop({
  tokens,
  tests,
  reviews,
  daily,
  kinds,
  onToggle,
  onAll,
  children,
}: {
  tokens: UsageTokensView;
  tests?: UsageTokensView;
  reviews: number;
  daily: UsageDayView[];
  kinds: readonly Kind[];
  onToggle: (k: Kind) => void;
  onAll: () => void;
  children?: ReactNode;
}) {
  const allOn = kinds.length === KINDS.length;
  const about = allOn
    ? `tokens · ${reviewsText(reviews)}`
    : `of ${count(tokens.total)} tokens · ${kinds.length} of ${KINDS.length} kinds · ${reviewsText(reviews)}`;
  // The line of the Tests says how many of them are unknown.
  const unknownRuns = tokens.unknown - (tests?.unknown ?? 0);
  return (
    <div className="flex flex-col gap-4">
      <Card role="region" aria-label="Totals" className="gap-3 px-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-baseline gap-x-2">
            <span className="text-3xl font-semibold tracking-tight tabular-nums">{count(sumKinds(tokens, kinds))}</span>
            <span className="text-muted-foreground text-sm">{about}</span>
          </div>
          {allOn ? (
            <span className="text-muted-foreground text-sm">Click a kind to turn it off</span>
          ) : (
            <Button variant="outline" size="sm" onClick={onAll}>
              Show all
            </Button>
          )}
        </div>
        {children}
        {tests && <TestsLine tests={tests} kinds={kinds} />}
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-5">
          {KINDS.map((k) => (
            <KindButton
              key={k.key}
              kind={k}
              tokens={tokens}
              on={kinds.includes(k.key)}
              last={kinds.length === 1 && kinds[0] === k.key}
              onToggle={onToggle}
            />
          ))}
        </div>
        {unknownRuns > 0 && <p className="text-muted-foreground text-sm">cache and reasoning unknown for {skillRunsText(unknownRuns)}</p>}
      </Card>
      <UsageChart daily={daily} kinds={kinds} />
    </div>
  );
}

// KindButton turns one kind on or off. It shows the kind's tokens and its
// share of all tokens, on or off; Cache read also shows its share of the
// prompt. The last kind that is on stays on: its button is aria-disabled, not
// disabled, so it can still be reached with Tab.
function KindButton({
  kind,
  tokens,
  on,
  last,
  onToggle,
}: {
  kind: (typeof KINDS)[number];
  tokens: UsageTokensView;
  on: boolean;
  last: boolean;
  onToggle: (k: Kind) => void;
}) {
  const v = tokens[kind.key];
  return (
    <button
      type="button"
      aria-pressed={on}
      aria-disabled={last || undefined}
      onClick={() => {
        if (!last) onToggle(kind.key);
      }}
      className={cn(
        "focus-visible:ring-ring/50 rounded-lg border px-3 py-2 text-left transition-colors outline-none focus-visible:ring-[3px]",
        on ? "bg-card border-input hover:border-muted-foreground" : "bg-muted text-muted-foreground border-input border-dashed",
        last && "cursor-default",
      )}
    >
      <span className="flex items-center gap-1.5 text-sm">
        <span aria-hidden="true" className={cn("size-2.5 shrink-0 rounded-[3px]", on ? kind.dot : "bg-card border-muted-foreground border")} />
        {kind.label}
      </span>
      <span className={cn("block text-lg tabular-nums", on ? "font-semibold" : "font-normal")}>{count(v)}</span>
      <span className="text-muted-foreground block text-xs">
        {shareText(v, tokens.total)} of all
        {kind.key === "cacheRead" && `, ${cachedPercent(tokens)} of the prompt`}
      </span>
    </button>
  );
}
